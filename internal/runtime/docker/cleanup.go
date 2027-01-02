package docker

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/ojoti/mianyuDocker/internal/model"
)

var issuedEnvironment = regexp.MustCompile(`^env_[0-9a-f]{32}$`)

type managedResource struct {
	Name   string
	Names  []string
	Labels map[string]string
}

func (c *Client) ManagedIDs(ctx context.Context) ([]string, error) {
	filters := url.Values{"filters": {`{"label":["com.mianyu.managed=true"]}`}}.Encode()
	var containers, networks []managedResource
	var volumes struct{ Volumes []managedResource }
	if err := c.doJSON(ctx, "GET", "/containers/json?all=1&"+filters, nil, &containers); err != nil {
		return nil, err
	}
	if err := c.doJSON(ctx, "GET", "/networks?"+filters, nil, &networks); err != nil {
		return nil, err
	}
	if err := c.doJSON(ctx, "GET", "/volumes?"+filters, nil, &volumes); err != nil {
		return nil, err
	}
	var ids []string
	for _, item := range append(append(containers, networks...), volumes.Volumes...) {
		id := item.Labels["com.mianyu.environment.id"]
		if !issuedEnvironment.MatchString(id) || !owns(item.Labels, id) {
			continue
		}
		name := resourceName(id)
		if item.Name == name || item.Name == dataVolumeName(id) || slices.Contains(item.Names, "/"+name) ||
			slices.Contains(item.Names, "/"+name+"-previous") {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// Background cleanup never forces a stop or removes anonymous volumes.
// Docker rejects non-forced removal if a resource becomes active after inspection.
func (c *Client) CleanDeleted(ctx context.Context, target model.CleanupTarget) error {
	id := target.EnvironmentID
	if !issuedEnvironment.MatchString(id) {
		return errors.New("invalid cleanup target")
	}
	var stopped []string
	for _, name := range []string{resourceName(id), resourceName(id) + "-previous"} {
		item, err := c.inspect(ctx, name)
		if isNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !owns(item.Config.Labels, id) || item.ID == "" || strings.TrimPrefix(item.Name, "/") != name ||
			item.State.Running || (item.State.Status != "exited" && item.State.Status != "created" && item.State.Status != "dead") {
			return errors.New("refusing to remove unexpected or running container")
		}
		stopped = append(stopped, item.ID)
	}
	for _, cid := range stopped {
		if err := c.doJSON(ctx, "DELETE", "/containers/"+url.PathEscape(cid), nil, nil); err != nil && !isNotFound(err) {
			return err
		}
	}
	network, err := c.network(ctx, resourceName(id), id)
	if err == nil {
		err = c.doJSON(ctx, "DELETE", "/networks/"+url.PathEscape(network), nil, nil)
	}
	if err != nil && !isNotFound(err) {
		return err
	}
	if target.Volume {
		if err := c.checkDataVolume(ctx, id); isNotFound(err) {
			return nil
		} else if err != nil {
			return err
		}
		return c.DeleteData(ctx, id)
	}
	return nil
}
