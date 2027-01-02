package docker

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/ojoti/mianyuDocker/internal/model"
)

const revisionLabel = "com.mianyu.environment.revision"

func (c *Client) previous(ctx context.Context, id string) (containerInspect, error) {
	old, err := c.inspect(ctx, resourceName(id)+"-previous")
	if err == nil && (old.ID == "" || !owns(old.Config.Labels, id)) {
		return containerInspect{}, errors.New("refusing to operate on an unmanaged rollback container")
	}
	return old, err
}

func (c *Client) rename(ctx context.Context, id, name string) error {
	return c.doJSON(ctx, "POST", "/containers/"+url.PathEscape(id)+"/rename?name="+url.QueryEscape(name), nil, nil)
}

func olderContainer(cur containerInspect, revision int64) bool {
	// A CPU or memory update increments the control-plane revision without
	// changing the immutable label on the previous Docker container.
	v, err := strconv.ParseInt(cur.Config.Labels[revisionLabel], 10, 64)
	return err == nil && v > 0 && v < revision
}

// Rebuild parks the stopped original by name. The names and immutable revision
// labels are also the recovery journal if the agent exits before reporting.
func (c *Client) Rebuild(ctx context.Context, task model.AgentTask) ([]model.Endpoint, bool, error) {
	id, spec := task.EnvironmentID, task.Spec
	if task.PreviousSpec == nil || task.PreviousSpec.VolumePath != spec.VolumePath || task.PreviousSpec.VolumeGiB != spec.VolumeGiB ||
		task.Revision < 2 || (task.DesiredState != model.DesiredRunning && task.DesiredState != model.DesiredStopped) {
		return nil, false, errors.New("missing or incompatible rollback specification")
	}
	current, err := c.managed(ctx, id)
	if err != nil && !isNotFound(err) {
		return nil, false, err
	}
	old, err := c.previous(ctx, id)
	if err != nil && !isNotFound(err) {
		return nil, false, err
	}
	candidate := current.ID != "" && current.Config.Labels[revisionLabel] == strconv.FormatInt(task.Revision, 10)
	if old.ID != "" && (!olderContainer(old, task.Revision) || old.State.Running || (current.ID != "" && !candidate)) {
		return nil, false, errors.New("unexpected rollback container state")
	}
	if !candidate && old.ID == "" && !olderContainer(current, task.Revision) {
		return nil, false, errors.New("original container missing or newer than task")
	}
	rollback := func(cause error) ([]model.Endpoint, bool, error) {
		// Reserve enough of the ten-minute operation lease for recovery even
		// when the eight-minute candidate deadline has expired.
		recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 80*time.Second)
		defer cancel()
		endpoints, restoreErr := c.restorePrevious(recovery, task)
		return endpoints, restoreErr == nil, errors.Join(cause, restoreErr)
	}
	if !candidate {
		if err := c.checkCapabilities(spec); err != nil {
			return rollback(err)
		}
		if _, err := buildCreateRequest(id, task.Revision, resourceName(id), spec, c.diskQuota); err != nil {
			return rollback(err)
		}
		if err := c.PullImage(ctx, spec.ResolvedImage, spec.PullPolicy); err != nil {
			return rollback(fmt.Errorf("pull image: %w", err))
		}
		if old.ID == "" {
			if current.State.Running {
				if err := c.Stop(ctx, id, task.PreviousSpec.Lifecycle.StopGracePeriodSeconds); err != nil {
					return rollback(err)
				}
			}
			if err := c.rename(ctx, current.ID, resourceName(id)+"-previous"); err != nil {
				return rollback(err)
			}
			old = current
		}
	}
	endpoints, err := c.CreateAndStart(ctx, id, task.Revision, spec)
	if err == nil && task.DesiredState == model.DesiredStopped {
		err = c.Stop(ctx, id, spec.Lifecycle.StopGracePeriodSeconds)
		endpoints = nil
	}
	if err != nil {
		return rollback(err)
	}
	if old.ID != "" {
		if err := c.removeContainer(ctx, old.ID); err != nil && !isNotFound(err) {
			// Retrying this operation will verify the candidate and retry cleanup.
			return nil, false, fmt.Errorf("discard previous container: %w", err)
		}
	}
	return endpoints, false, nil
}

func (c *Client) restorePrevious(ctx context.Context, task model.AgentTask) ([]model.Endpoint, error) {
	id := task.EnvironmentID
	old, err := c.previous(ctx, id)
	if err != nil && !isNotFound(err) {
		return nil, err
	}
	current, err := c.managed(ctx, id)
	if err != nil && !isNotFound(err) {
		return nil, err
	}
	if old.ID != "" {
		if !olderContainer(old, task.Revision) || old.State.Running {
			return nil, errors.New("rollback source does not match task")
		}
		if current.ID != "" {
			if current.Config.Labels[revisionLabel] != strconv.FormatInt(task.Revision, 10) {
				return nil, errors.New("unexpected container during rollback")
			}
			if err := c.removeContainer(ctx, current.ID); err != nil && !isNotFound(err) {
				return nil, err
			}
		}
		if err := c.rename(ctx, old.ID, resourceName(id)); err != nil {
			return nil, err
		}
		current = old
	}
	if !olderContainer(current, task.Revision) {
		return nil, errors.New("no matching original container to restore")
	}
	if task.DesiredState == model.DesiredStopped {
		if current.State.Running {
			return nil, c.Stop(ctx, id, task.PreviousSpec.Lifecycle.StopGracePeriodSeconds)
		}
		return nil, nil
	}
	return c.Start(ctx, id, *task.PreviousSpec)
}
