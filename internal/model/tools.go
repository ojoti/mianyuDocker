package model

import (
	"errors"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const ToolFileLimit = 2 << 20
const MaxArchiveSize = 64 << 30

type TerminalFrame struct {
	Data  []byte `json:"data,omitempty"`
	Cols  int    `json:"cols,omitempty"`
	Rows  int    `json:"rows,omitempty"`
	Close bool   `json:"close,omitempty"`
}

type TerminalExchange struct {
	TerminalFrame
	Lease string `json:"lease,omitempty"`
}

// A job describes one platform action, never a Docker method or socket path.
type ToolRequest struct {
	Kind                string `json:"kind"`
	NodeID              string `json:"nodeId,omitempty"`
	EnvironmentID       string `json:"environmentId,omitempty"`
	SourceEnvironmentID string `json:"sourceEnvironmentId,omitempty"`
	Image               string `json:"image,omitempty"`
	Path                string `json:"path,omitempty"`
	Data                []byte `json:"data,omitempty"`
	Mode                string `json:"mode,omitempty"`
	Command             string `json:"command,omitempty"`
	BackupID            string `json:"backupId,omitempty"`
	Digest              string `json:"digest,omitempty"`
	Remote              bool   `json:"remote,omitempty"`
}

type ToolFile struct {
	Name string `json:"name"`
	Dir  bool   `json:"dir"`
	Mode string `json:"mode"`
	Size int64  `json:"size"`
}

type ToolImage struct {
	Ref     string `json:"ref"`
	ID      string `json:"id"`
	Size    int64  `json:"size"`
	Created int64  `json:"created"`
}

type ToolResult struct {
	Images   []ToolImage `json:"images,omitempty"`
	Files    []ToolFile  `json:"files,omitempty"`
	Data     []byte      `json:"data,omitempty"`
	Output   string      `json:"output,omitempty"`
	ExitCode int         `json:"exitCode,omitempty"`
	BackupID string      `json:"backupId,omitempty"`
	Size     int64       `json:"size,omitempty"`
	Digest   string      `json:"digest,omitempty"`
	Cold     bool        `json:"cold,omitempty"`
}

var (
	imagePattern  = regexp.MustCompile(`^(?:[a-z0-9][a-z0-9.-]*(?::[0-9]{1,5})?/)?[a-z0-9]+(?:[._-]+[a-z0-9]+)*(?:/[a-z0-9]+(?:[._-]+[a-z0-9]+)*)*(?::[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127})?(?:@sha256:[a-f0-9]{64})?$`)
	backupPattern = regexp.MustCompile(`^bak_[0-9a-f]{32}$`)
	modePattern   = regexp.MustCompile(`^[0-7]{3}$`)
)

func ToolImageValid(ref string) bool {
	return len(ref) <= 512 && imagePattern.MatchString(ref)
}

func ToolPathValid(p string) bool {
	return len(p) > 0 && len(p) <= 512 && utf8.ValidString(p) && !path.IsAbs(p) &&
		path.Clean(p) == p && p != "." && p != ".." && !strings.HasPrefix(p, "../") && !strings.ContainsAny(p, "\\:") &&
		strings.IndexFunc(p, unicode.IsControl) < 0
}

func (q ToolRequest) Validate() error {
	if q.SourceEnvironmentID != "" && (q.Kind != "RESTORE" || !ToolPathValid(q.SourceEnvironmentID) ||
		!strings.HasPrefix(q.SourceEnvironmentID, "env_") || strings.Contains(q.SourceEnvironmentID, "/") || len(q.SourceEnvironmentID) > 128) {
		return errors.New("invalid archive source")
	}
	if len(q.NodeID) > 128 || len(q.EnvironmentID) > 128 || len(q.Data) > ToolFileLimit || len(q.Command) > 4096 ||
		strings.ContainsRune(q.Command+q.NodeID+q.EnvironmentID, 0) || (q.Path != "" && !ToolPathValid(q.Path)) ||
		(len(q.Data) > 0 && q.Kind != "WRITE" && q.Kind != "UNZIP") || (q.Mode != "" && q.Kind != "CHMOD") ||
		(q.Command != "" && q.Kind != "TERMINAL") ||
		(q.Image != "" && q.Kind != "IMAGE_PULL" && q.Kind != "IMAGE_REMOVE") ||
		((q.BackupID != "" || q.Remote || q.Digest != "") && q.Kind != "BACKUP" && q.Kind != "RESTORE" && q.Kind != "DROP_BACKUP" && q.Kind != "VERIFY_BACKUP") ||
		(q.Path != "" && q.Kind != "READ" && q.Kind != "WRITE" && q.Kind != "FILES" && q.Kind != "ZIP" && q.Kind != "UNZIP" && q.Kind != "CHMOD") {
		return errors.New("invalid tool input")
	}
	switch q.Kind {
	case "IMAGE_LIST", "IMAGE_PULL", "IMAGE_REMOVE":
		if q.NodeID != "" && q.EnvironmentID == "" && (q.Kind == "IMAGE_LIST" || ToolImageValid(q.Image)) {
			return nil
		}
	case "FILES", "READ", "WRITE", "ZIP", "UNZIP", "CHMOD", "TERMINAL", "PTY", "BACKUP", "RESTORE", "DROP_BACKUP", "VERIFY_BACKUP":
		if q.EnvironmentID == "" {
			break
		}
		switch q.Kind {
		case "READ", "WRITE":
			if q.Path == "" {
				return errors.New("file path required")
			}
		case "UNZIP":
			if len(q.Data) == 0 {
				return errors.New("ZIP data required")
			}
		case "CHMOD":
			if q.Path == "" || !modePattern.MatchString(q.Mode) {
				return errors.New("file mode required")
			}
		case "TERMINAL":
			if strings.TrimSpace(q.Command) == "" {
				return errors.New("command required")
			}
		case "BACKUP", "RESTORE", "DROP_BACKUP", "VERIFY_BACKUP":
			if !backupPattern.MatchString(q.BackupID) {
				return errors.New("invalid backup identifier")
			}
		}
		return nil
	}
	return errors.New("invalid tool or target")
}

func (q ToolRequest) ArchiveEnvironment() string {
	if q.Kind == "RESTORE" && q.SourceEnvironmentID != "" {
		return q.SourceEnvironmentID
	}
	return q.EnvironmentID
}
