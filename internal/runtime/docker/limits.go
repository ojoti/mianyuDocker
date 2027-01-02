package docker

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ojoti/mianyuDocker/internal/model"
)

var (
	ErrPolicyUnsupported = errors.New("node cannot enforce requested resource policy")
	driverName           = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$`)
	networkID            = regexp.MustCompile(`^[0-9a-f]{64}$`)
	vethName             = regexp.MustCompile(`^veth[a-zA-Z0-9_-]{1,11}$`)
)

// ConfigureLimits is called once, before registration. Only the operator
// chooses a volume driver; no driver name, options or device is supplied by API clients.
func (c *Client) ConfigureLimits(bandwidth bool, driver string) error {
	if driver != "" && (driver == "local" || !driverName.MatchString(driver) || strings.Contains(driver, "..")) {
		return errors.New("AGENT_QUOTA_VOLUME_DRIVER needs a quota-capable plugin, not the local driver")
	}
	if bandwidth {
		if runtime.GOOS != "linux" {
			return errors.New("bandwidth shaping requires a Linux host agent")
		}
		status, err := os.ReadFile("/proc/self/status")
		if err != nil {
			return err
		}
		var caps uint64
		for line := range strings.Lines(string(status)) {
			if raw, ok := strings.CutPrefix(line, "CapEff:"); ok {
				caps, _ = strconv.ParseUint(strings.TrimSpace(raw), 16, 64)
			}
		}
		if caps&(1<<12) == 0 {
			return errors.New("bandwidth shaping requires CAP_NET_ADMIN on the Linux host")
		}
		c.tcPath, err = exec.LookPath("tc")
		if err != nil {
			return errors.New("bandwidth shaping requires iproute2 tc")
		}
	}
	c.quotaDriver = driver
	return nil
}

func (c *Client) checkDriver(ctx context.Context) error {
	if c.quotaDriver == "" {
		return nil
	}
	var info struct {
		Plugins struct{ Volume []string }
	}
	if err := c.doJSON(ctx, "GET", "/info", nil, &info); err != nil {
		return err
	}
	if !slices.Contains(info.Plugins.Volume, c.quotaDriver) {
		return errors.New("configured quota volume driver is not active in Docker")
	}
	return nil
}

func (c *Client) checkCapabilities(s model.EnvironmentSpec) error {
	if s.Resources.Limits.EphemeralDiskGiB > 0 && !c.diskQuota {
		return ErrDiskQuotaUnsupported
	}
	if s.UploadMbps < 0 || s.DownloadMbps < 0 || s.UploadMbps > 1_000_000 || s.DownloadMbps > 1_000_000 ||
		((s.UploadMbps != 0 || s.DownloadMbps != 0) && c.tcPath == "") ||
		s.VolumeGiB < 0 || s.VolumeGiB > 200 || (s.VolumeGiB != 0 && (c.quotaDriver == "" || !volumePathValid(s.VolumePath))) {
		return ErrPolicyUnsupported
	}
	return nil
}

func (c *Client) readyEndpoints(ctx context.Context, id, container string, spec model.EnvironmentSpec) ([]model.Endpoint, error) {
	// A Docker restart creates a new veth. Apply the policy before waiting
	// for the application probe, including retry paths for an existing container.
	if err := c.enforcePolicy(ctx, id, container, spec); err != nil {
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		stopErr := c.doJSON(stop, "POST", "/containers/"+url.PathEscape(container)+"/stop?t=0", nil, nil)
		if isNotModified(stopErr) || isNotFound(stopErr) {
			stopErr = nil
		}
		return nil, errors.Join(ErrPolicyUnsupported, err, stopErr)
	}
	current, err := c.waitUntilReady(ctx, container, probeTimeout(spec))
	if err != nil {
		return nil, err
	}
	if err := verifyLimits(current, spec); err != nil {
		return nil, err
	}
	return c.endpoints(spec, current), nil
}

func (c *Client) enforcePolicy(ctx context.Context, id, container string, spec model.EnvironmentSpec) error {
	if spec.UploadMbps != 0 || spec.DownloadMbps != 0 {
		if err := c.shape(ctx, id, container, spec.UploadMbps, spec.DownloadMbps); err != nil {
			return err
		}
	}
	if spec.VolumeGiB == 0 {
		return nil
	}
	if err := c.checkDataVolume(ctx, id, spec.VolumeGiB); err != nil {
		return err
	}
	user, err := runAs(spec)
	if err != nil {
		return err
	}
	// A driver accepting "size" isn't enough: also check the capacity of
	// the mounted filesystem as seen by the workload.
	exe := containerExec{c, container, user, spec.VolumePath}
	out, exit, err := exe.run(ctx, nil, 4096, []string{"df", "-kP", spec.VolumePath})
	if err != nil || exit != 0 || !volumeCapacityOK(string(out), spec.VolumePath, spec.VolumeGiB) {
		return errors.New("cannot verify requested filesystem quota")
	}
	return nil
}

func volumeCapacityOK(output, dir string, gib int64) bool {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) != 2 {
		return false
	}
	fields := strings.Fields(lines[1])
	if len(fields) != 6 || fields[5] != dir {
		return false
	}
	kib, err := strconv.ParseInt(fields[1], 10, 64)
	return err == nil && kib > 0 && kib <= gib*(1<<20)
}

func (c *Client) shape(ctx context.Context, id, container string, upload, download int64) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var net struct {
		ID         string `json:"Id"`
		Labels     map[string]string
		Driver     string
		Containers map[string]struct{}
		Options    map[string]string
	}
	if err := c.doJSON(ctx, "GET", "/networks/"+url.PathEscape(resourceName(id)), nil, &net); err != nil {
		return err
	}
	_, attached := net.Containers[container]
	if !attached || len(net.Containers) != 1 || !owns(net.Labels, id) || net.Driver != "bridge" ||
		!networkID.MatchString(net.ID) || net.Options["com.docker.network.bridge.name"] != "" {
		return errors.New("expected dedicated Docker bridge for bandwidth shaping")
	}
	members, err := os.ReadDir(filepath.Join("/sys/class/net", "br-"+net.ID[:12], "brif"))
	if err != nil || len(members) != 1 || !vethName.MatchString(members[0].Name()) {
		return errors.New("could not identify a unique host veth")
	}
	for _, args := range trafficRules(members[0].Name(), upload, download) {
		if err := exec.CommandContext(ctx, c.tcPath, args...).Run(); err != nil {
			return fmt.Errorf("apply traffic policy: %w", err)
		}
	}
	return nil
}

func trafficRules(device string, upload, download int64) [][]string {
	rate := func(mbps int64) string { return strconv.FormatInt(mbps, 10) + "mbit" }
	// Allow a 10 ms burst and at least one full GRO packet.
	burst := func(mbps int64) string { return strconv.FormatInt(max(65536, mbps*1250), 10) + "b" }
	var rules [][]string
	if download > 0 {
		rules = append(rules, []string{"qdisc", "replace", "dev", device, "root", "tbf",
			"rate", rate(download), "burst", burst(download), "latency", "50ms"})
	}
	if upload > 0 {
		rules = append(rules, []string{"qdisc", "replace", "dev", device, "clsact"},
			[]string{"filter", "replace", "dev", device, "ingress", "protocol", "all", "pref", "1",
				"matchall", "action", "police", "rate", rate(upload), "burst", burst(upload), "conform-exceed", "drop/ok"})
	}
	return rules
}
