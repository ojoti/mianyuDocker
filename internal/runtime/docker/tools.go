package docker

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ojoti/mianyuDocker/internal/model"
)

var envIDPattern = regexp.MustCompile(`^env_[A-Za-z0-9_-]{1,50}$`)
var ErrTerminalDisabled = errors.New("terminal disabled")

func localID(id string) bool { return envIDPattern.MatchString(id) }

type terminalKey struct{}
type exchangeFunc func([]byte) (model.TerminalFrame, error)

func WithTerminal(ctx context.Context, exchange func([]byte) (model.TerminalFrame, error)) context.Context {
	return context.WithValue(ctx, terminalKey{}, exchangeFunc(exchange))
}

func (c *Client) RunTool(ctx context.Context, t model.AgentTask) (*model.ToolResult, error) {
	q := t.Tool
	if q == nil || q.Validate() != nil || q.EnvironmentID != t.EnvironmentID || q.NodeID != t.NodeID {
		return nil, errors.New("invalid tool request")
	}
	if strings.HasPrefix(q.Kind, "IMAGE_") {
		return c.imageTool(ctx, *q)
	}
	if !localID(t.EnvironmentID) || !localID(q.ArchiveEnvironment()) {
		return nil, errors.New("invalid environment id")
	}
	if q.Kind == "DROP_BACKUP" {
		return c.dropBackup(ctx, *q)
	}
	if q.Kind == "VERIFY_BACKUP" {
		return c.readBackup(ctx, c.backupFile(*q), *q, nil)
	}
	cur, err := c.managed(ctx, t.EnvironmentID)
	if err != nil {
		return nil, err
	}
	root := t.Spec.VolumePath
	if err := c.checkWorkspace(ctx, cur, t.EnvironmentID, root); err != nil {
		return nil, err
	}
	if root == "" {
		root = "/tmp"
	}
	user, err := runAs(t.Spec)
	if err != nil {
		return nil, err
	}
	if q.Kind == "BACKUP" || q.Kind == "RESTORE" {
		if t.Spec.VolumePath == "" || (q.Kind == "RESTORE" && cur.State.Running) {
			return nil, errors.New("restore requires stopped persistent environment")
		}
		result, err := c.backup(ctx, cur.ID, root, user, *q)
		if err == nil && q.Kind == "BACKUP" && !cur.State.Running && cur.State.Status == "exited" && !cur.State.StartedAt.IsZero() {
			// A start followed by another stop during the archive changes StartedAt.
			// Keep a successful archive usable for recovery even if reinspection fails.
			after, inspectErr := c.managed(ctx, t.EnvironmentID)
			result.Cold = inspectErr == nil && cur.ID == after.ID && !after.State.Running &&
				after.State.Status == "exited" && cur.State.StartedAt.Equal(after.State.StartedAt)
		}
		return result, err
	}
	if !cur.State.Running {
		return nil, errors.New("container not running")
	}
	exec := containerExec{c, cur.ID, user, root}
	if q.Kind == "TERMINAL" || q.Kind == "PTY" {
		if os.Getenv("MIANYU_TERMINAL_ENABLED") != "true" {
			return nil, ErrTerminalDisabled
		}
		if q.Kind == "PTY" {
			return exec.terminal(ctx)
		}
		output, code, err := exec.run(ctx, nil, 256<<10, []string{"timeout", "-s", "KILL", "15", "/bin/sh", "-c", q.Command})
		if err != nil {
			return nil, err
		}
		return &model.ToolResult{Output: string(output), ExitCode: code}, nil
	}
	return exec.files(ctx, *q)
}

type containerExec struct {
	c              *Client
	id, user, root string
}

// Docker's non-TTY exec protocol uses eight-byte multiplex headers. For file
// uploads only, upgrade the daemon connection and send raw bytes on stdin.
func (e containerExec) run(ctx context.Context, input []byte, limit int, cmd []string) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	upload := len(input) > 0
	req := map[string]any{"Cmd": cmd, "User": e.user, "WorkingDir": e.root, "Privileged": false,
		"AttachStdout": true, "AttachStderr": true, "AttachStdin": upload, "Tty": false}
	var started struct {
		ID string `json:"Id"`
	}
	if err := e.c.doJSON(ctx, "POST", "/containers/"+url.PathEscape(e.id)+"/exec", req, &started); err != nil {
		return nil, -1, err
	}
	if started.ID == "" {
		return nil, -1, errors.New("invalid exec ID")
	}
	base := "/exec/" + url.PathEscape(started.ID)
	var body io.ReadCloser
	if upload {
		minor := e.c.apiMinor.Load()
		if minor == 0 {
			minor = 44
		}
		url := fmt.Sprintf("%s/v1.%d%s/start", e.c.baseURL, minor, base)
		r, err := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader(`{"Detach":false,"Tty":false}`))
		if err != nil {
			return nil, -1, err
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "tcp")
		res, err := e.c.httpClient.Transport.RoundTrip(r)
		if err != nil {
			return nil, -1, err
		}
		defer res.Body.Close()
		conn, ok := res.Body.(io.ReadWriteCloser)
		if !ok || res.StatusCode != http.StatusSwitchingProtocols {
			return nil, -1, errors.New("docker exec stdin unavailable")
		}
		stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
		defer stop()
		if _, err := io.Copy(conn, bytes.NewReader(input)); err != nil {
			return nil, -1, err
		}
		body = conn
	} else {
		res, err := e.c.do(ctx, "POST", base+"/start", map[string]bool{"Detach": false, "Tty": false}, map[string]string{"Content-Type": "application/json"})
		if err != nil {
			return nil, -1, err
		}
		defer res.Body.Close()
		body = res.Body
	}
	var out bytes.Buffer
	for {
		var hdr [8]byte
		_, err := io.ReadFull(body, hdr[:])
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, -1, err
		}
		if hdr[0] != 1 && hdr[0] != 2 {
			return nil, -1, errors.New("unexpected docker stream")
		}
		n := int64(binary.BigEndian.Uint32(hdr[4:]))
		if n > int64(limit-out.Len()) {
			return nil, -1, errors.New("exec output too large")
		}
		if _, err := io.CopyN(&out, body, n); err != nil {
			return nil, -1, err
		}
	}
	var status struct {
		Running     bool
		ExitCode    *int
		ContainerID string
	}
	if err := e.c.doJSON(ctx, "GET", base+"/json", nil, &status); err != nil {
		return nil, -1, err
	}
	if status.Running || status.ExitCode == nil || status.ContainerID != e.id {
		return nil, -1, errors.New("unknown command result")
	}
	return out.Bytes(), *status.ExitCode, nil
}

// File names are positional parameters, never shell source. Descend one real
// directory at a time and refuse links, pipes and devices.
const fileScript = `set -eu
umask 077
[ "$(pwd -P)" = "$1" ] || exit 11
op=$2; file=$3; mode=$4; count=$5
shift 5
for part do
  [ ! -L "./$part" ] || exit 12
  if [ "$op" = WRITE ] && [ ! -d "./$part" ]; then mkdir "./$part"; fi
  cd -P "./$part"
done
target=./$file
[ ! -L "$target" ] || exit 13
case "$op" in
  FILES)
    for f in ./* ./.[!.]* ./..?*; do
      [ ! -L "$f" ] || continue
      if [ -d "$f" ]; then kind=d; elif [ -f "$f" ]; then kind=f; else continue; fi
      printf '%s\000%s\000%s\000' "$kind" "$(stat -c '%s %a' "$f")" "${f#./}"
    done ;;
  CHMOD) [ -f "$target" ] || [ -d "$target" ]; chmod "$mode" "$target" ;;
  READ) [ -f "$target" ]; cat "$target" ;;
  WRITE)
    [ ! -e "$target" ] || [ -f "$target" ]
    tmp=$(mktemp ./.upload-XXXXXXXX)
    trap 'rm -f "$tmp"' EXIT
    if [ "$count" -gt 0 ]; then head -c "$count" > "$tmp"; fi
    [ "$(stat -c '%s' "$tmp")" = "$count" ]
    if [ -f "$target" ]; then
      mode=$(stat -c '%a' "$target")
      if [ "${#mode}" -le 3 ]; then chmod "$mode" "$tmp"; fi
    fi
    mv -f "$tmp" "$target";;
esac`

func (e containerExec) files(ctx context.Context, q model.ToolRequest) (*model.ToolResult, error) {
	if q.Kind == "ZIP" {
		return e.zipDirectory(ctx, q.Path)
	}
	if q.Kind == "UNZIP" {
		entries, err := unpack(q.Data, q.Path)
		if err != nil {
			return nil, err
		}
		for _, file := range entries {
			if _, err = e.files(ctx, file); err != nil {
				return nil, err
			}
		}
		return &model.ToolResult{Size: int64(len(entries))}, nil
	}
	dir, file := path.Split(q.Path)
	if q.Kind == "FILES" {
		dir, file = q.Path, "."
	}
	cmd := []string{"timeout", "-s", "KILL", "20", "/bin/sh", "-c", fileScript, "files", e.root, q.Kind, file, q.Mode, strconv.Itoa(len(q.Data))}
	if dir != "" {
		cmd = append(cmd, strings.Split(strings.TrimSuffix(dir, "/"), "/")...)
	}
	raw, code, err := e.run(ctx, q.Data, model.ToolFileLimit, cmd)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, errors.New("workspace access failed")
	}
	out := &model.ToolResult{}
	switch q.Kind {
	case "READ":
		out.Data = raw
	case "FILES":
		fields := bytes.Split(raw, []byte{0})
		if len(fields)%3 != 1 || len(fields) > 3001 {
			return nil, errors.New("invalid or oversized file listing")
		}
		for i := 0; i+2 < len(fields); i += 3 {
			name := string(fields[i+2])
			if !model.ToolPathValid(name) || strings.Contains(name, "/") {
				continue
			}
			size, mode, ok := strings.Cut(string(fields[i+1]), " ")
			n, err := strconv.ParseInt(size, 10, 64)
			if !ok || err != nil {
				return nil, errors.New("invalid file information")
			}
			out.Files = append(out.Files, model.ToolFile{Name: name, Dir: string(fields[i]) == "d", Mode: mode, Size: n})
		}
	}
	return out, nil
}

func unpack(data []byte, dir string) ([]model.ToolRequest, error) {
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	if len(reader.File) > 128 {
		return nil, errors.New("too many ZIP entries")
	}
	left := 8 << 20
	var out []model.ToolRequest
	for _, entry := range reader.File {
		name := strings.TrimSuffix(entry.Name, "/")
		if !model.ToolPathValid(name) || !model.ToolPathValid(path.Join(dir, name)) {
			return nil, errors.New("invalid ZIP path")
		}
		if entry.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("unsupported ZIP link")
		}
		if entry.FileInfo().IsDir() {
			continue
		}
		if !entry.Mode().IsRegular() || entry.UncompressedSize64 > uint64(min(left, model.ToolFileLimit)) {
			return nil, errors.New("unsupported ZIP entry")
		}
		f, err := entry.Open()
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(f, int64(entry.UncompressedSize64)+1))
		f.Close()
		if err != nil || uint64(len(body)) != entry.UncompressedSize64 {
			return nil, errors.New("corrupt ZIP")
		}
		left -= len(body)
		out = append(out, model.ToolRequest{Kind: "WRITE", Path: path.Join(dir, name), Data: body})
	}
	if len(out) == 0 {
		return nil, errors.New("empty ZIP")
	}
	return out, nil
}
