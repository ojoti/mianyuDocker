package docker

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/mianyu-cloud/mianyu-docker/internal/model"
)

const backupDirectory = "/var/lib/mianyu/backups"
const backupLimit = 1 << 30

type boundedWriter struct {
	dst  io.Writer
	left int64
}

func (w *boundedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.left {
		return 0, errors.New("backup exceeds size limit")
	}
	n, err := w.dst.Write(p)
	w.left -= int64(n)
	return n, err
}

// The Docker archive includes the mount's basename. Strip that one component,
// and rebuild each header so metadata cannot recreate links, devices or xattrs.
func filterArchive(src io.Reader, dst io.Writer, root, user string) error {
	uid, gid, _ := strings.Cut(user, ":")
	u, _ := strconv.Atoi(uid)
	g, _ := strconv.Atoi(gid)
	basename := path.Base(root)
	limited := &io.LimitedReader{R: src, N: backupLimit + 1}
	r := tar.NewReader(limited)
	w := tar.NewWriter(&boundedWriter{dst, backupLimit})
	seen := map[string]bool{}
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(h.Name, "/")
		if !model.ToolPathValid(name) || seen[name] || len(seen) >= 50000 || (h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeReg) {
			return errors.New("unsupported backup entry")
		}
		seen[name] = true
		if name == basename && h.Typeflag == tar.TypeDir {
			continue
		}
		rel, ok := strings.CutPrefix(name, basename+"/")
		if !ok || !model.ToolPathValid(rel) {
			return errors.New("unexpected backup root")
		}
		header := tar.Header{Name: rel, Mode: h.Mode & 0777, Size: h.Size, ModTime: h.ModTime, Typeflag: h.Typeflag, Uid: u, Gid: g}
		if err = w.WriteHeader(&header); err != nil {
			return err
		}
		if _, err = io.CopyN(w, r, h.Size); err != nil {
			return err
		}
	}
	if !seen[basename] {
		return errors.New("missing backup root")
	}
	if limited.N <= 0 {
		return errors.New("backup source exceeds size limit")
	}
	return w.Close()
}

func backupFile(q model.ToolRequest) string {
	return filepath.Join(backupDirectory, q.EnvironmentID, q.BackupID+".tar")
}

func (c *Client) backup(ctx context.Context, id, root, user string, q model.ToolRequest) (*model.ToolResult, error) {
	file := backupFile(q)
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	apiPath := "/containers/" + url.PathEscape(id) + "/archive?path=" + url.QueryEscape(root)
	if q.Kind == "RESTORE" {
		return c.restore(ctx, apiPath, file, root, user, q)
	}
	res, err := c.do(ctx, "GET", apiPath, nil, nil)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	f, err := os.CreateTemp(dir, ".pending-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	hash := sha256.New()
	filterErr := filterArchive(res.Body, io.MultiWriter(f, hash), root, user)
	stat, statErr := f.Stat()
	if err = errors.Join(filterErr, statErr, f.Sync(), f.Close()); err != nil {
		return nil, err
	}
	if q.Remote {
		if err = transferS3(ctx, q, "upload", f.Name(), nil); err != nil {
			return nil, err
		}
	} else if err = os.Rename(f.Name(), file); err != nil {
		return nil, err
	}
	return &model.ToolResult{BackupID: q.BackupID, Digest: hex.EncodeToString(hash.Sum(nil)), Size: stat.Size()}, nil
}

func (c *Client) restore(ctx context.Context, apiPath, file, root, user string, q model.ToolRequest) (*model.ToolResult, error) {
	var f *os.File
	var err error
	if q.Remote {
		f, err = os.CreateTemp(filepath.Dir(file), ".restore-")
		if err != nil {
			return nil, err
		}
		defer os.Remove(f.Name())
		defer f.Close()
		if err = transferS3(ctx, q, "download", "", &boundedWriter{f, backupLimit}); err != nil {
			return nil, err
		}
		if _, err = f.Seek(0, 0); err != nil {
			return nil, err
		}
	} else {
		f, err = os.Open(file)
		if err != nil {
			return nil, err
		}
		defer f.Close()
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(f, backupLimit+1))
	if err != nil || n > backupLimit || hex.EncodeToString(hash.Sum(nil)) != q.Digest {
		return nil, errors.New("backup checksum mismatch")
	}
	if _, err = f.Seek(0, 0); err != nil {
		return nil, err
	}
	// Reject existing symlink targets before extracting an overlay into a stopped volume.
	res, err := c.do(ctx, "GET", apiPath, nil, nil)
	if err != nil {
		return nil, err
	}
	err = filterArchive(res.Body, io.Discard, root, user)
	res.Body.Close()
	if err != nil {
		return nil, err
	}
	res, err = c.do(ctx, "PUT", apiPath+"&copyUIDGID=true&noOverwriteDirNonDir=true", io.LimitReader(f, n), map[string]string{"Content-Type": "application/x-tar"})
	if err != nil {
		return nil, err
	}
	res.Body.Close()
	return &model.ToolResult{BackupID: q.BackupID, Size: n, Digest: q.Digest}, nil
}

func (c *Client) dropBackup(ctx context.Context, q model.ToolRequest) (*model.ToolResult, error) {
	var err error
	if q.Remote {
		err = transferS3(ctx, q, "delete", "", nil)
	} else {
		err = os.Remove(backupFile(q))
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	}
	return &model.ToolResult{BackupID: q.BackupID}, err
}

var bucketPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

func transferS3(ctx context.Context, q model.ToolRequest, op, file string, out io.Writer) error {
	bucket := os.Getenv("MIANYU_S3_BUCKET")
	region := os.Getenv("MIANYU_S3_REGION")
	key, secret := os.Getenv("MIANYU_S3_ACCESS_KEY"), os.Getenv("MIANYU_S3_SECRET_KEY")
	if !bucketPattern.MatchString(bucket) || strings.Contains(bucket, "..") || region == "" || key == "" || secret == "" {
		return errors.New("S3 is not configured")
	}
	var args []string
	if endpoint := os.Getenv("MIANYU_S3_ENDPOINT"); endpoint != "" {
		u, err := url.Parse(endpoint)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("invalid S3 endpoint")
		}
		args = append(args, "--endpoint-url", endpoint)
	}
	target := "s3://" + bucket + "/mianyu/" + q.EnvironmentID + "/" + q.BackupID + ".tar"
	switch op {
	case "upload":
		args = append(args, "s3", "cp", file, target, "--only-show-errors")
	case "download":
		args = append(args, "s3", "cp", target, "-", "--only-show-errors")
	case "delete":
		args = append(args, "s3", "rm", target, "--only-show-errors")
	default:
		return errors.New("invalid transfer action")
	}
	cmd := exec.CommandContext(ctx, "aws", args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/tmp", "AWS_DEFAULT_REGION=" + region,
		"AWS_ACCESS_KEY_ID=" + key, "AWS_SECRET_ACCESS_KEY=" + secret, "AWS_EC2_METADATA_DISABLED=true",
		"AWS_CONFIG_FILE=/dev/null", "AWS_SHARED_CREDENTIALS_FILE=/dev/null", "AWS_PAGER="}
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		return errors.New("S3 transfer failed")
	}
	return nil
}
