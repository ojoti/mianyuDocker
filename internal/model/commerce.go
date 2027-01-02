package model

import (
	"math"
	"regexp"
	"strings"
	"time"
)

var commerceID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,95}$`)

func CommerceID(s string) bool { return commerceID.MatchString(s) }

type Product struct {
	ProductID     string  `json:"productId"`
	Name          string  `json:"name"`
	TemplateID    string  `json:"templateId"`
	CPU           float64 `json:"cpu"`
	MemoryMiB     int64   `json:"memoryMiB"`
	DiskGiB       int64   `json:"diskGiB"`
	VolumeGiB     int64   `json:"volumeGiB"`
	UploadMbps    int64   `json:"uploadMbps"`
	DownloadMbps  int64   `json:"downloadMbps"`
	BandwidthMbps int64   `json:"bandwidthMbps"`
	TrafficGiB    int64   `json:"trafficGiB"`
	PortCount     int     `json:"portCount"`
	DurationDays  int     `json:"durationDays"`
	GraceDays     int     `json:"graceDays"`
	Enabled       bool    `json:"enabled"`
}

func validDisplayName(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= 200 && !strings.ContainsRune(s, 0)
}

func (p Product) Valid() bool {
	return CommerceID(p.ProductID) && validDisplayName(p.Name) && p.TemplateID != "" &&
		len(p.TemplateID) <= 128 && !strings.ContainsRune(p.TemplateID, 0) &&
		p.CPU >= 0.1 && p.CPU <= 8 && math.Round(p.CPU*10)/10 == p.CPU &&
		p.VolumeGiB >= 0 && p.VolumeGiB <= 200 && p.UploadMbps >= 0 && p.UploadMbps <= 1000000 && p.DownloadMbps >= 0 && p.DownloadMbps <= 1000000 &&
		p.BandwidthMbps >= 0 && p.BandwidthMbps <= 1000000 && p.TrafficGiB >= 0 && p.TrafficGiB <= 1000000000 &&
		p.DurationDays >= 1 && p.DurationDays <= 3650 && p.GraceDays >= 0 && p.GraceDays <= 365
}

func (p Product) EnvironmentRequest(name string) CreateEnvironmentRequest {
	r := ResourceValues{CPUMilli: int64(math.Round(p.CPU * 1000)), MemoryMiB: p.MemoryMiB, EphemeralDiskGiB: p.DiskGiB}
	return CreateEnvironmentRequest{Name: name, TemplateID: p.TemplateID, PortCount: p.PortCount,
		UploadMbps: p.UploadMbps, DownloadMbps: p.DownloadMbps, VolumeGiB: p.VolumeGiB,
		Resources: Resources{Requests: r, Limits: r}, Lifecycle: Lifecycle{TTLSeconds: int64(min(p.DurationDays, 30)) * 86400}}
}

type Customer struct {
	UserID  string `json:"userId"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Quota   Quota  `json:"quota"`
}

func (c Customer) Valid() bool {
	q := c.Quota
	return CommerceID(c.UserID) && validDisplayName(c.Name) && q.CPUMilli >= 0 && q.MemoryMiB >= 0 &&
		q.EphemeralDiskGiB >= 0 && q.Environments >= 0
}

type Order struct {
	OrderID         string     `json:"orderId"`
	UserID          string     `json:"userId"`
	Product         Product    `json:"product"`
	EnvironmentID   string     `json:"environmentId"`
	Name            string     `json:"name"`
	NodeID          string     `json:"nodeId,omitempty"`
	Phase           string     `json:"phase"`
	Suspension      string     `json:"suspension"`
	Frozen          bool       `json:"frozen"`
	PendingProduct  *Product   `json:"pendingProduct,omitempty"`
	ExtraGiB        int64      `json:"extraGiB"`
	TrafficLimitGiB int64      `json:"trafficLimitGiB"`
	Revision        int64      `json:"revision"`
	HasVolume       bool       `json:"hasVolume"`
	CreatedAt       time.Time  `json:"createdAt"`
	ExpiresAt       time.Time  `json:"expiresAt"`
	PurgeAt         time.Time  `json:"purgeAt"`
	RXBytes         int64      `json:"rxBytes"`
	TXBytes         int64      `json:"txBytes"`
	Endpoints       []Endpoint `json:"endpoints"`
}
