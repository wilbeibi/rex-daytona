// Package daytona wraps the Daytona v2 Go SDK behind a narrow Provider seam
// with typed lifecycle states, redacted SSH credentials, and Rex bootstrapping.
package daytona

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

var (
	// ErrNotFound indicates the requested sandbox or image does not exist.
	ErrNotFound = errors.New("not found")
	// ErrTerminalState indicates the sandbox is in a terminal state (error/destroyed).
	ErrTerminalState = errors.New("sandbox is in a terminal state")
	// ErrNotRunning indicates an operation requires a running sandbox (e.g. extend).
	ErrNotRunning = errors.New("sandbox is not running")
)

const (
	LabelManagedBy      = "managed-by"
	LabelManagedVal     = "rex-daytona"
	LabelRexHost        = "rex-host"
	DefaultTemplateName = "rex-daytona-dev"

	// DefaultRegion is requested explicitly because Daytona bills by the region a
	// create requests, not where it lands: earth is 1.0x, a named site is 2.0x.
	// Naming no region would follow a project default if one were ever pinned.
	DefaultRegion = "earth"
)

const redacted = "[REDACTED]"

// SandboxState is the normalized lifecycle state of a Daytona sandbox.
type SandboxState string

const (
	StateQueued     SandboxState = "queued"
	StateCreating   SandboxState = "creating"
	StateStarting   SandboxState = "starting"
	StateStarted    SandboxState = "started"
	StatePausing    SandboxState = "pausing"
	StatePaused     SandboxState = "paused"
	StateStopping   SandboxState = "stopping"
	StateStopped    SandboxState = "stopped"
	StateDestroying SandboxState = "destroying"
	StateDestroyed  SandboxState = "destroyed"
	StateError      SandboxState = "error"
	StateNotFound   SandboxState = "not_found"
)

// IsRunning reports whether the sandbox is currently accepting connections.
func (s SandboxState) IsRunning() bool { return s == StateStarted }

// IsGone reports whether the sandbox is being deleted or has been deleted.
func (s SandboxState) IsGone() bool { return s == StateDestroying || s == StateDestroyed }

// IsTerminal reports whether the sandbox cannot be resumed or started.
func (s SandboxState) IsTerminal() bool { return s == StateError || s.IsGone() }

// SandboxSummary is the provider-agnostic metadata view of a sandbox.
type SandboxSummary struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	State          SandboxState      `json:"state"`
	Region         string            `json:"region,omitempty"`
	RexHost        string            `json:"rex_host,omitempty"`
	SSHGatewayHost string            `json:"ssh_gateway_host,omitempty"`
	SSHGatewayPort int               `json:"ssh_gateway_port,omitempty"`
	TimeoutAt      time.Time         `json:"timeout_at,omitempty"`
	IdleTimeoutAt  time.Time         `json:"idle_timeout_at,omitempty"`
	OnTimeout      string            `json:"on_timeout,omitempty"`
	OnIdleTimeout  string            `json:"on_idle_timeout,omitempty"`
	WakeOnRequest  bool              `json:"wake_on_request,omitempty"`
	Labels         map[string]string `json:"labels,omitempty"`
	// CPU and MemoryGiB are the guarantee, which Daytona bills as a minimum while
	// the sandbox runs. CPUMax and MemoryMaxGiB are the limits it can use and be
	// billed for; zero means Daytona reported none.
	CPU          float64 `json:"cpu,omitempty"`
	CPUMax       float64 `json:"cpu_max,omitempty"`
	MemoryGiB    float64 `json:"memory_gib,omitempty"`
	MemoryMaxGiB float64 `json:"memory_max_gib,omitempty"`
	DiskGiB      float64 `json:"disk_gib,omitempty"`
}

// Managed reports whether rex-daytona created the sandbox.
func (s SandboxSummary) Managed() bool { return s.Labels[LabelManagedBy] == LabelManagedVal }

// CreateSpec defines parameters for creating a persistent Daytona sandbox.
type CreateSpec struct {
	Name     string
	RexHost  string
	Image    string
	Snapshot string
	Region   string
	CPU      float64
	Memory   float64
	Disk     float64
	// CPUMax (cores) and MemoryMax (GiB) cap what the sandbox may use, and so what
	// Daytona bills above the guarantee. Zero leaves Daytona's default limit.
	CPUMax    float64
	MemoryMax float64
	Timeout   time.Duration
	// IdleExpiry pauses the sandbox after this long without client traffic.
	// Zero means never: Daytona does not count work inside the sandbox, so an
	// idle limit pauses a job left running alone (seen live, 2026-12-19).
	IdleExpiry    time.Duration
	Secrets       []string
	WakeOnRequest bool
}

// ImageInfo describes a built Daytona image.
type ImageInfo struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Region string `json:"region,omitempty"`
}

// TemplateSpec defines parameters for building the reusable rex-daytona template image.
type TemplateSpec struct {
	Name       string
	Region     string
	RexChannel string
}

// SSHAccess holds everything needed to write an SSH config stanza.
// Token is always redacted in fmt, slog, and JSON output.
type SSHAccess struct {
	SandboxID   string
	GatewayHost string
	GatewayPort int
	Token       string
	ExpiresAt   time.Time
}

// String returns a redacted representation of SSHAccess.
func (a SSHAccess) String() string {
	return fmt.Sprintf("SSHAccess{SandboxID:%q Gateway:%s:%d Token:%s ExpiresAt:%s}",
		a.SandboxID, a.GatewayHost, a.GatewayPort, redacted, a.ExpiresAt.Format(time.RFC3339))
}

// GoString implements fmt.GoStringer with Token redacted.
func (a SSHAccess) GoString() string { return a.String() }

// LogValue implements slog.LogValuer with Token redacted.
func (a SSHAccess) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("sandbox_id", a.SandboxID),
		slog.String("gateway_host", a.GatewayHost),
		slog.Int("gateway_port", a.GatewayPort),
		slog.String("token", redacted),
		slog.Time("expires_at", a.ExpiresAt),
	)
}

// MarshalJSON marshals SSHAccess with Token redacted.
func (a SSHAccess) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		SandboxID   string    `json:"sandbox_id"`
		GatewayHost string    `json:"gateway_host"`
		GatewayPort int       `json:"gateway_port"`
		Token       string    `json:"token"`
		ExpiresAt   time.Time `json:"expires_at,omitempty"`
	}{
		SandboxID:   a.SandboxID,
		GatewayHost: a.GatewayHost,
		GatewayPort: a.GatewayPort,
		Token:       redacted,
		ExpiresAt:   a.ExpiresAt,
	})
}

// PreviewInfo describes a preview URL for a sandbox port.
type PreviewInfo struct {
	Port      int       `json:"port"`
	URL       string    `json:"url"`
	Public    bool      `json:"public"`
	ExpiresAt time.Time `json:"expires_at,omitempty"`
}

// ListOptions controls sandbox listing.
type ListOptions struct {
	All bool
}

// Provider is the narrow seam over Daytona v2 so app orchestration stays testable.
type Provider interface {
	Create(ctx context.Context, spec CreateSpec) (SandboxSummary, error)
	Resolve(ctx context.Context, nameOrID string) (SandboxSummary, error)
	List(ctx context.Context, opts ListOptions) ([]SandboxSummary, error)
	EnsureRunning(ctx context.Context, id string) (SandboxSummary, error)
	Pause(ctx context.Context, id string) error
	Extend(ctx context.Context, id string, add time.Duration) (SandboxSummary, error)
	// Fork clones srcID as newName and labels the clone as managed, with rexHost as its host alias.
	Fork(ctx context.Context, srcID, newName, rexHost string, copyMemory bool) (SandboxSummary, error)
	Delete(ctx context.Context, id string) error
	Exec(ctx context.Context, id, command string) (string, int, error)
	CreateSSHToken(ctx context.Context, id string, ttl time.Duration) (SSHAccess, error)
	Preview(ctx context.Context, id string, port int, ttl time.Duration, public bool) (PreviewInfo, error)
	ImageReady(ctx context.Context, name string) (bool, error)
	GetImage(ctx context.Context, name string) (ImageInfo, error)
	BuildTemplate(ctx context.Context, spec TemplateSpec) (ImageInfo, error)
	Close() error
}
