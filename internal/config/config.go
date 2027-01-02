package config

import (
	"encoding/base32"
	"errors"
	"fmt"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type ControlPlane struct {
	HTTPAddr                                             string
	DatabaseURL                                          string
	JWTSecret                                            string
	APIClientID                                          string
	APIClientSecret                                      string
	ConsolePassword                                      string
	ConsoleTOTP                                          string
	ClientNetworks                                       string
	ClientRPM                                            int
	SMTPHost, SMTPUser, SMTPPassword, AlertFrom, AlertTo string
	WecomKey, DingTalkKey                                string
	APITenantID                                          string
	APIProjectID                                         string
	AgentToken                                           string
	AgentID                                              string
	AllowPublicPorts                                     bool
	WebhookID                                            string
	WebhookURL                                           string
	WebhookSecret                                        string
	MigrationsDir                                        string
	PublicBaseURL                                        string
	SchedulerInterval                                    time.Duration
	NodeOfflineAfter                                     time.Duration
}

type Agent struct {
	ID                 string
	Name               string
	ControlPlaneURL    string
	AgentToken         string
	DockerHost         string
	AdvertiseAddress   string
	PollInterval       time.Duration
	HeartbeatInterval  time.Duration
	CPUCapacityMilli   int64
	MemoryCapacityMiB  int64
	DiskCapacityGiB    int64
	DiskQuotaSupported bool
	Workers            int
	BandwidthSupported bool
	QuotaVolumeDriver  string
}

func LoadControlPlane() (ControlPlane, error) {
	c := ControlPlane{
		HTTPAddr:        env("HTTP_ADDR", ":8080"),
		DatabaseURL:     strings.TrimSpace(os.Getenv("DATABASE_URL")),
		JWTSecret:       strings.TrimSpace(os.Getenv("JWT_SECRET")),
		APIClientID:     env("API_CLIENT_ID", "mianyu-admin"),
		APIClientSecret: strings.TrimSpace(os.Getenv("API_CLIENT_SECRET")),
		ConsolePassword: env("CONSOLE_PASSWORD", ""),
		ConsoleTOTP:     strings.ToUpper(env("CONSOLE_TOTP_SECRET", "")),
		ClientNetworks:  env("API_CLIENT_CIDRS", ""),
		ClientRPM:       int(integer("API_CLIENT_RPM", 600)),
		SMTPHost:        env("ALERT_SMTP_HOST", ""), SMTPUser: env("ALERT_SMTP_USER", ""), SMTPPassword: env("ALERT_SMTP_PASSWORD", ""),
		AlertFrom: env("ALERT_FROM", ""), AlertTo: env("ALERT_TO", ""), WecomKey: env("ALERT_WECOM_KEY", ""), DingTalkKey: env("ALERT_DINGTALK_TOKEN", ""),
		APITenantID:       env("API_TENANT_ID", "tnt_demo"),
		AgentID:           env("AGENT_ID", "local-node-1"),
		AllowPublicPorts:  boolean("ALLOW_PUBLIC_PORTS", false),
		WebhookID:         env("WEBHOOK_ID", ""),
		WebhookURL:        env("WEBHOOK_URL", ""),
		WebhookSecret:     env("WEBHOOK_SECRET", ""),
		APIProjectID:      env("API_PROJECT_ID", "prj_demo"),
		AgentToken:        strings.TrimSpace(os.Getenv("AGENT_TOKEN")),
		MigrationsDir:     env("MIGRATIONS_DIR", "migrations"),
		PublicBaseURL:     strings.TrimRight(env("PUBLIC_BASE_URL", "http://localhost:8080"), "/"),
		SchedulerInterval: duration("SCHEDULER_INTERVAL", time.Second),
		NodeOfflineAfter:  duration("NODE_OFFLINE_AFTER", 30*time.Second),
	}

	if !boolean("CONSOLE_ENABLED", true) {
		c.ConsolePassword = ""
	}
	if c.ConsoleTOTP != "" {
		raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(c.ConsoleTOTP)
		if err != nil || len(raw) < 20 {
			return ControlPlane{}, errors.New("CONSOLE_TOTP_SECRET needs a Base32 secret of at least 20 bytes (without padding)")
		}
	}
	if _, err := strconv.Atoi(env("API_CLIENT_RPM", "600")); err != nil || c.ClientRPM < 1 || c.ClientRPM > 60000 {
		return ControlPlane{}, errors.New("API_CLIENT_RPM must be 1-60000")
	}
	if c.ClientNetworks != "" {
		for _, cidr := range strings.Split(c.ClientNetworks, ",") {
			if _, err := netip.ParsePrefix(strings.TrimSpace(cidr)); err != nil {
				return ControlPlane{}, errors.New("API_CLIENT_CIDRS must contain comma-separated CIDR networks")
			}
		}
	}
	if c.SMTPHost != "" {
		if strings.ContainsAny(c.SMTPHost, ":/@ \r\n") || (c.SMTPUser == "") != (c.SMTPPassword == "") {
			return ControlPlane{}, errors.New("invalid SMTP configuration")
		}
		for _, addr := range []string{c.AlertFrom, c.AlertTo} {
			a, err := mail.ParseAddress(addr)
			if err != nil || a.Address != addr || strings.ContainsAny(addr, "\r\n") {
				return ControlPlane{}, errors.New("ALERT_FROM and ALERT_TO must each be a single mailbox")
			}
		}
	}
	var missing []string
	for name, value := range map[string]string{
		"DATABASE_URL":      c.DatabaseURL,
		"JWT_SECRET":        c.JWTSecret,
		"API_CLIENT_SECRET": c.APIClientSecret,
		"AGENT_TOKEN":       c.AgentToken,
	} {
		if value == "" || strings.HasPrefix(value, "change-me") {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return ControlPlane{}, fmt.Errorf("missing required environment variables: %s", strings.Join(missing, ", "))
	}
	if len(c.JWTSecret) < 32 {
		return ControlPlane{}, errors.New("JWT_SECRET must contain at least 32 characters")
	}
	if len(c.APIClientSecret) < 24 {
		return ControlPlane{}, errors.New("API_CLIENT_SECRET must contain at least 24 characters")
	}
	if c.ConsolePassword != "" && (len(c.ConsolePassword) < 16 || strings.HasPrefix(c.ConsolePassword, "change-me") ||
		c.ConsolePassword == c.APIClientSecret || c.ConsolePassword == c.AgentToken || c.ConsolePassword == c.JWTSecret || c.ConsolePassword == c.WebhookSecret) {
		return ControlPlane{}, errors.New("CONSOLE_PASSWORD must be a separate password of at least 16 characters")
	}
	if len(c.AgentToken) < 24 {
		return ControlPlane{}, errors.New("AGENT_TOKEN must contain at least 24 characters")
	}
	if c.WebhookID != "" || c.WebhookURL != "" || c.WebhookSecret != "" {
		u, err := url.Parse(c.WebhookURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || c.WebhookID == "" || len(c.WebhookSecret) < 32 {
			return ControlPlane{}, errors.New("configure WEBHOOK_ID, an HTTPS WEBHOOK_URL and a 32+ character WEBHOOK_SECRET together")
		}
	}
	return c, nil
}

func LoadAgent() (Agent, error) {
	hostname, _ := os.Hostname()
	id := env("AGENT_ID", hostname)
	if id == "" {
		id = "node-agent"
	}
	cpuDefault := int64(runtime.NumCPU() * 1000)
	a := Agent{
		ID:                 id,
		Name:               env("AGENT_NAME", id),
		ControlPlaneURL:    strings.TrimRight(env("CONTROL_PLANE_URL", "http://control-plane:8080"), "/"),
		AgentToken:         strings.TrimSpace(os.Getenv("AGENT_TOKEN")),
		DockerHost:         env("DOCKER_HOST", "unix:///var/run/docker.sock"),
		AdvertiseAddress:   env("ADVERTISE_ADDRESS", "localhost"),
		PollInterval:       duration("AGENT_POLL_INTERVAL", 2*time.Second),
		HeartbeatInterval:  duration("AGENT_HEARTBEAT_INTERVAL", 10*time.Second),
		CPUCapacityMilli:   integer("AGENT_CPU_MILLI", cpuDefault),
		MemoryCapacityMiB:  integer("AGENT_MEMORY_MIB", detectMemoryMiB()),
		DiskCapacityGiB:    integer("AGENT_DISK_GIB", 0),
		DiskQuotaSupported: boolean("AGENT_DISK_QUOTA_SUPPORTED", false),
		BandwidthSupported: boolean("AGENT_BANDWIDTH_SUPPORTED", false),
		QuotaVolumeDriver:  env("AGENT_QUOTA_VOLUME_DRIVER", ""),
	}
	workers, err := strconv.Atoi(env("AGENT_WORKERS", "4"))
	if err != nil || workers < 1 || workers > 32 {
		return Agent{}, errors.New("AGENT_WORKERS must be between 1 and 32")
	}
	a.Workers = workers
	if !strings.HasPrefix(a.DockerHost, "unix:///") {
		return Agent{}, errors.New("the agent requires a local Docker Unix socket")
	}
	if a.AgentToken == "" || strings.HasPrefix(a.AgentToken, "change-me") {
		return Agent{}, errors.New("AGENT_TOKEN is required")
	}
	if len(a.AgentToken) < 24 {
		return Agent{}, errors.New("AGENT_TOKEN must contain at least 24 characters")
	}
	if a.CPUCapacityMilli <= 0 || a.MemoryCapacityMiB <= 0 {
		return Agent{}, errors.New("agent CPU and memory capacity must be positive")
	}
	return a, nil
}

func env(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func duration(name string, fallback time.Duration) time.Duration {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

func integer(name string, fallback int64) int64 {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return fallback
	}
	return parsed
}

func boolean(name string, fallback bool) bool {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func detectMemoryMiB() int64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 1024
	}
	for _, line := range strings.Split(string(data), "\n") {
		var kib int64
		if _, err := fmt.Sscanf(line, "MemTotal: %d kB", &kib); err == nil && kib > 0 {
			return kib / 1024
		}
	}
	return 1024
}
