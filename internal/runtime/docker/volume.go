package docker

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ojoti/mianyuDocker/internal/model"
)

func runAs(spec model.EnvironmentSpec) (string, error) {
	if spec.RunAs == "" {
		return "101:101", nil
	}
	uid, gid, ok := strings.Cut(spec.RunAs, ":")
	u, ue := strconv.ParseUint(uid, 10, 31)
	g, ge := strconv.ParseUint(gid, 10, 31)
	if !ok || ue != nil || ge != nil || u == 0 || g == 0 {
		return "", errors.New("non-root numeric UID:GID required")
	}
	return spec.RunAs, nil
}

func volumePathValid(dir string) bool {
	if dir == "/" || !path.IsAbs(dir) || !model.ToolPathValid(dir[1:]) {
		return false
	}
	switch strings.Split(dir[1:], "/")[0] {
	case "bin", "boot", "dev", "etc", "lib", "lib64", "proc", "run", "sbin", "sys", "tmp":
		return false
	}
	return true
}

func dataVolumeName(id string) string { return resourceName(id) + "-data" }

func (c *Client) checkWorkspace(ctx context.Context, cur containerInspect, id, root string, expectedGiB ...int64) error {
	if cur.HostConfig.Privileged || cur.HostConfig.NetworkMode == "host" {
		return errors.New("unsafe container")
	}
	found := false
	for _, m := range cur.Mounts {
		if m.Type == "bind" || (root != "" && strings.HasPrefix(m.Destination, root+"/")) {
			return errors.New("unexpected host or nested mount")
		}
		if root != "" && m.Destination == root {
			if found || m.Type != "volume" || m.Name != dataVolumeName(id) {
				return errors.New("unexpected workspace mount")
			}
			found = true
		}
	}
	if root == "" {
		return nil
	}
	if !found || !volumePathValid(root) {
		return errors.New("invalid volume mount")
	}
	return c.checkDataVolume(ctx, id, expectedGiB...)
}

func (c *Client) checkDataVolume(ctx context.Context, id string, expectedGiB ...int64) error {
	var v struct {
		Name    string
		Labels  map[string]string
		Driver  string
		Options map[string]string
	}
	name := dataVolumeName(id)
	if err := c.doJSON(ctx, "GET", "/volumes/"+url.PathEscape(name), nil, &v); err != nil {
		return err
	}
	if v.Name != name || !owns(v.Labels, id) {
		return errors.New("refusing to access unmanaged volume")
	}
	var size int64
	if s := v.Labels["com.mianyu.volume.gib"]; s != "" {
		num, err := strconv.ParseInt(s, 10, 64)
		if err != nil || num < 1 || num > 200 || c.quotaDriver == "" || v.Driver != c.quotaDriver ||
			len(v.Options) != 1 || v.Options["size"] != strconv.FormatInt(num, 10)+"G" {
			return errors.New("quota volume driver or size mismatch")
		}
		size = num
	} else if v.Driver != "local" || len(v.Options) != 0 {
		return errors.New("unexpected volume driver or options")
	}
	if len(expectedGiB) > 0 && size != expectedGiB[0] {
		return errors.New("volume capacity differs from requested size")
	}
	return nil
}

func (c *Client) ensureDataVolume(ctx context.Context, id string, size int64) error {
	return c.prepareDataVolume(ctx, id, size, false)
}

func (c *Client) prepareDataVolume(ctx context.Context, id string, size int64, fresh bool) error {
	if err := c.checkDataVolume(ctx, id, size); !isNotFound(err) {
		if fresh && err == nil {
			return errors.New("refusing initial restore over a pre-existing volume")
		}
		return err
	}
	labels := map[string]string{"com.mianyu.managed": "true", "com.mianyu.environment.id": id}
	body := map[string]any{"Name": dataVolumeName(id), "Driver": "local", "Labels": labels}
	if size > 0 {
		if c.quotaDriver == "" || size > 200 {
			return ErrPolicyUnsupported
		}
		labels["com.mianyu.volume.gib"] = strconv.FormatInt(size, 10)
		body["Driver"] = c.quotaDriver
		body["DriverOpts"] = map[string]string{"size": strconv.FormatInt(size, 10) + "G"}
	}
	if fresh {
		// Docker can return an existing volume on a concurrent create. Only
		// populate the volume when the daemon echoes this request's label.
		const createdBy = "com.mianyu.volume.created-by"
		labels[createdBy] = rand.Text()
		var created struct{ Labels map[string]string }
		if err := c.doJSON(ctx, "POST", "/volumes/create", body, &created); err != nil {
			return err
		}
		if created.Labels[createdBy] != labels[createdBy] {
			return errors.New("cannot confirm new restore volume")
		}
	} else if err := c.doJSON(ctx, "POST", "/volumes/create", body, nil); err != nil {
		return err
	}
	return c.checkDataVolume(ctx, id, size)
}

func (c *Client) DeleteData(ctx context.Context, id string) error {
	err := c.checkDataVolume(ctx, id)
	if err == nil {
		err = c.doJSON(ctx, "DELETE", "/volumes/"+url.PathEscape(dataVolumeName(id)), nil, nil)
	}
	if err != nil && !isNotFound(err) {
		return err
	}
	if !localID(id) {
		return errors.New("invalid environment ID")
	}
	err = os.Remove(filepath.Join(backupDirectory, ".initial", id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func configureDatabase(req map[string]any, spec model.EnvironmentSpec, id string) error {
	var key, dir string
	repo, _, _ := strings.Cut(spec.ResolvedImage, "@")
	repo, _, _ = strings.Cut(strings.TrimPrefix(repo, "docker.io/library/"), ":")
	switch {
	case repo == "mysql" && spec.VolumePath == "/var/lib/mysql":
		key, dir = "MYSQL_ROOT_PASSWORD", "/var/run/mysqld"
	case repo == "postgres" && spec.VolumePath == "/var/lib/postgresql/data":
		key, dir = "POSTGRES_PASSWORD", "/var/run/postgresql"
	case spec.TemplateID == "tpl_mysql" || spec.TemplateID == "tpl_postgres":
		return errors.New("unexpected database image or data path")
	default:
		return nil
	}
	if !localID(id) || spec.VolumePath == "" {
		return errors.New("database requires persistent volume")
	}
	user, err := runAs(spec)
	if err != nil {
		return err
	}
	uid, gid, _ := strings.Cut(user, ":")
	host := req["HostConfig"].(map[string]any)
	tmpfs, _ := host["Tmpfs"].(map[string]string)
	if tmpfs == nil {
		tmpfs = map[string]string{}
	}
	delete(tmpfs, "/run")
	tmpfs[dir] = "rw,noexec,nosuid,size=16m,uid=" + uid + ",gid=" + gid
	host["Tmpfs"] = tmpfs
	initial := filepath.Join(backupDirectory, ".initial")
	if err := os.MkdirAll(initial, 0700); err != nil {
		return err
	}
	name := filepath.Join(initial, id)
	secret, err := os.ReadFile(name)
	if errors.Is(err, os.ErrNotExist) {
		v, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		secret = []byte(rand.Text() + rand.Text())
		_, writeErr := v.Write(secret)
		if err = errors.Join(writeErr, v.Sync(), v.Close()); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if len(secret) < 32 {
		return errors.New("invalid database initialization secret")
	}
	env := req["Env"].([]string)
	for _, value := range env {
		if strings.HasPrefix(value, "MYSQL_") || strings.HasPrefix(value, "POSTGRES_") || strings.HasPrefix(value, "PGDATA=") {
			return errors.New("database bootstrap variables are reserved")
		}
	}
	req["Env"] = append(env, key+"="+string(secret))
	return nil
}

// Registry credentials are read only on the node and only for the exact target host.
func registryHeaders(image string) (map[string]string, error) {
	headers := map[string]string{"Content-Type": "application/json"}
	config := os.Getenv("MIANYU_REGISTRY_CONFIG")
	if config == "" {
		return headers, nil
	}
	host, _, hasSlash := strings.Cut(image, "/")
	if !hasSlash || (!strings.ContainsAny(host, ".:") && host != "localhost") {
		host = "docker.io"
	}
	file, err := os.Open(config)
	if err != nil {
		return nil, errors.New("cannot open registry configuration")
	}
	defer file.Close()
	var cfg struct {
		Auths map[string]struct {
			Auth string `json:"auth"`
		} `json:"auths"`
	}
	if json.NewDecoder(io.LimitReader(file, 1<<20)).Decode(&cfg) != nil {
		return nil, errors.New("invalid registry configuration")
	}
	auth := cfg.Auths[host].Auth
	if auth == "" && host == "docker.io" {
		auth = cfg.Auths["https://index.docker.io/v1/"].Auth
	}
	if auth == "" {
		return headers, nil
	}
	raw, err := base64.StdEncoding.DecodeString(auth)
	user, password, ok := strings.Cut(string(raw), ":")
	if err != nil || !ok || user == "" || password == "" {
		return nil, errors.New("invalid registry credentials")
	}
	encoded, _ := json.Marshal(map[string]string{"serveraddress": host, "username": user, "password": password})
	headers["X-Registry-Auth"] = base64.URLEncoding.EncodeToString(encoded)
	return headers, nil
}

func (c *Client) imageTool(ctx context.Context, q model.ToolRequest) (*model.ToolResult, error) {
	out := &model.ToolResult{}
	switch q.Kind {
	case "IMAGE_PULL":
		return out, c.PullImage(ctx, q.Image, "ALWAYS")
	case "IMAGE_REMOVE":
		// Never force removal of an image used by a container.
		return out, c.doJSON(ctx, http.MethodDelete, "/images/"+q.Image+"?force=false&noprune=true", nil, nil)
	case "IMAGE_LIST":
		var images []struct {
			ID       string `json:"Id"`
			RepoTags []string
			Size     int64
			Created  int64
		}
		if err := c.doJSON(ctx, http.MethodGet, "/images/json", nil, &images); err != nil {
			return nil, err
		}
		for _, img := range images {
			for _, ref := range img.RepoTags {
				if model.ToolImageValid(ref) && len(out.Images) < 1000 {
					out.Images = append(out.Images, model.ToolImage{ID: img.ID, Ref: ref, Size: img.Size, Created: img.Created})
				}
			}
		}
		return out, nil
	}
	return nil, errors.New("unknown image tool")
}
