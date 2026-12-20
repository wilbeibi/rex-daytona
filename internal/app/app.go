// Package app orchestrates Daytona v2 sandboxes, managed SSH configs, and local Rex hosts.
package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/wilbeibi/rex-daytona/internal/daytona"
	"github.com/wilbeibi/rex-daytona/internal/rexctl"
	"github.com/wilbeibi/rex-daytona/internal/sshcfg"
)

// Action describes the lifecycle action performed by Up, Open, or Fork.
type Action string

const (
	ActionCreated   Action = "created"
	ActionResumed   Action = "resumed"
	ActionConnected Action = "connected"
	ActionForked    Action = "forked"
)

// RexClient is the narrow seam for local Rex host operations.
type RexClient interface {
	RegisterHost(ctx context.Context, label, endpoint string) (rexctl.HostRegistration, error)
	RemoveHost(ctx context.Context, label string) error
	ServerStatus(ctx context.Context, server string) ([]byte, error)
}

// App wires Daytona, managed SSH configs, and local Rex together.
type App struct {
	Provider      daytona.Provider
	SSH           *sshcfg.Store
	Rex           RexClient
	SSHConfigPath string           // e.g. ~/.ssh/config
	KnownHosts    string           // optional override for tests
	Clock         func() time.Time // optional; defaults to time.Now
	// Progress, when set, is called at the start of each slow step of Up, Open, and Fork.
	Progress func(step string)
}

// ErrNotManaged means the sandbox exists but rex-daytona did not create it.
var ErrNotManaged = errors.New("sandbox was not created by rex-daytona")

// notFoundError names the sandbox that is missing and says how to see the ones that exist.
type notFoundError struct{ name string }

func (e notFoundError) Error() string {
	return fmt.Sprintf("no box named %q; run `rbox ls` to list boxes, or `rbox new %s` to create it", e.name, e.name)
}

func (e notFoundError) Unwrap() error { return daytona.ErrNotFound }

func (a *App) step(format string, args ...any) {
	if a.Progress != nil {
		a.Progress(fmt.Sprintf(format, args...))
	}
}

// find resolves a sandbox for a command that only reads it.
func (a *App) find(ctx context.Context, nameOrID string) (daytona.SandboxSummary, error) {
	sb, err := a.Provider.Resolve(ctx, nameOrID)
	if errors.Is(err, daytona.ErrNotFound) {
		return daytona.SandboxSummary{}, notFoundError{name: nameOrID}
	}
	return sb, err
}

func checkManaged(sb daytona.SandboxSummary) error {
	if sb.Managed() {
		return nil
	}
	return fmt.Errorf("%w: %q has no %s=%s label, so rex-daytona will not change it; use the Daytona dashboard for that sandbox",
		ErrNotManaged, sb.Name, daytona.LabelManagedBy, daytona.LabelManagedVal)
}

// findManaged resolves a sandbox for a command that changes it. Every such command
// refuses a sandbox that rex-daytona did not create.
func (a *App) findManaged(ctx context.Context, nameOrID string) (daytona.SandboxSummary, error) {
	sb, err := a.find(ctx, nameOrID)
	if err != nil {
		return daytona.SandboxSummary{}, err
	}
	if err := checkManaged(sb); err != nil {
		return daytona.SandboxSummary{}, err
	}
	return sb, nil
}

func (a *App) now() time.Time {
	if a.Clock != nil {
		return a.Clock()
	}
	return time.Now()
}

func (a *App) hostAliasFor(sb daytona.SandboxSummary) (string, error) {
	if sshcfg.IsManagedAlias(sb.RexHost) {
		return sb.RexHost, nil
	}
	if sb.Name != "" {
		if alias, err := sshcfg.AliasFor(sb.Name); err == nil {
			return alias, nil
		}
	}
	return sshcfg.AliasFor(sb.ID)
}

func (a *App) deleteBestEffort(ctx context.Context, id string) {
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_ = a.Provider.Delete(dctx, id)
}

// discard undoes a sandbox that this run created and could not finish attaching:
// the sandbox, its ssh entry, and its Rex host. A failed Up or Fork then leaves
// nothing running, and a rerun starts from the same state as the first run.
func (a *App) discard(ctx context.Context, sb daytona.SandboxSummary, alias string, noRegister bool, cause error) error {
	a.deleteBestEffort(ctx, sb.ID)
	_ = a.SSH.RemoveHost(alias)
	if !noRegister && a.Rex != nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = a.Rex.RemoveHost(rctx, alias)
	}
	return fmt.Errorf("%w (the new sandbox %q was deleted again)", cause, sb.Name)
}

// UpOptions configures creating or reconnecting to a Daytona sandbox.
type UpOptions struct {
	Name       string
	Image      string
	Snapshot   string
	Region     string
	CPU        float64
	Memory     float64
	Disk       float64
	CPUMax     float64
	MemoryMax  float64
	Timeout    time.Duration
	IdleExpiry time.Duration
	Secrets    []string
	Channel    string
	NoTemplate bool
	NoRegister bool
	SkipVerify bool
	// CreateOnly makes Up refuse a name already in use instead of connecting to that
	// sandbox. `rbox new` sets it; the legacy `up` does not.
	CreateOnly bool
}

// checkLimits rejects a cap that Daytona could not apply as asked.
func checkLimits(opts UpOptions) error {
	if opts.CPUMax < 0 || opts.MemoryMax < 0 {
		return fmt.Errorf("--cpu-max and --memory-max must not be negative")
	}
	if opts.CPUMax == 0 && opts.MemoryMax == 0 {
		return nil
	}
	if opts.Snapshot != "" {
		return fmt.Errorf("--cpu-max and --memory-max do not apply with --snapshot: a sandbox created from a snapshot keeps the snapshot's size")
	}
	if opts.CPUMax > 0 && opts.CPU > opts.CPUMax {
		return fmt.Errorf("--cpu-max %g is below --cpu %g", opts.CPUMax, opts.CPU)
	}
	if opts.MemoryMax > 0 && opts.Memory > opts.MemoryMax {
		return fmt.Errorf("--memory-max %g is below --memory %g", opts.MemoryMax, opts.Memory)
	}
	return nil
}

// UpResult summarizes a provisioned or reconnected Rex-ready sandbox.
type UpResult struct {
	Action     Action                  `json:"action"`
	Sandbox    daytona.SandboxSummary  `json:"sandbox"`
	Host       string                  `json:"host"`
	Endpoint   string                  `json:"endpoint"`
	HostStatus rexctl.HostRegistration `json:"host_status,omitempty"`
	SSHFile    string                  `json:"ssh_file"`
	Template   string                  `json:"template,omitempty"`
}

// Up converges a named sandbox to running and attached:
//   - not found -> creates a new persistent sandbox (auto-using rex-daytona-dev if ready)
//   - running   -> refreshes SSH token & Rex host without altering timeout
//   - paused/stopped -> wakes, ensures Rex server, and refreshes SSH & Rex host
//
// Waking gives the sandbox a full lifetime again; Daytona does that on every wake
// (seen live, 2026-12-19). If a sandbox Up created cannot be attached, Up deletes it.
// Up refuses an existing sandbox that rex-daytona did not create.
func (a *App) Up(ctx context.Context, opts UpOptions) (UpResult, error) {
	explicitName := opts.Name != ""
	if err := checkLimits(opts); err != nil {
		return UpResult{}, err
	}
	if explicitName {
		if _, err := sshcfg.AliasFor(opts.Name); err != nil {
			return UpResult{}, err
		}
	}
	if !opts.NoRegister && a.SSHConfigPath != "" && !sshcfg.HasSSHInclude(a.SSHConfigPath) {
		return UpResult{}, fmt.Errorf("%s is missing %q; run `rbox init-ssh` first", a.SSHConfigPath, sshcfg.IncludeLine)
	}
	if !explicitName {
		name, err := a.freeName(ctx)
		if err != nil {
			return UpResult{}, err
		}
		opts.Name = name
	}
	alias, err := sshcfg.AliasFor(opts.Name)
	if err != nil {
		return UpResult{}, err
	}

	if explicitName && opts.CreateOnly {
		if err := a.checkNameFree(ctx, opts.Name); err != nil {
			return UpResult{}, err
		}
	} else if explicitName {
		existing, rerr := a.Provider.Resolve(ctx, opts.Name)
		if rerr != nil && !errors.Is(rerr, daytona.ErrNotFound) {
			return UpResult{}, rerr
		}
		if rerr == nil && !existing.State.IsGone() {
			if err := checkManaged(existing); err != nil {
				return UpResult{}, err
			}
			hostAlias, err := a.hostAliasFor(existing)
			if err != nil {
				hostAlias = alias
			}
			if existing.State.IsRunning() {
				res, err := a.attach(ctx, existing, hostAlias, opts.NoRegister, opts.SkipVerify)
				if err != nil {
					return UpResult{}, err
				}
				res.Action = ActionConnected
				return res, nil
			}
			a.step("waking sandbox %s (%s)", existing.Name, existing.State)
			woke, err := a.Provider.EnsureRunning(ctx, existing.ID)
			if err != nil {
				return UpResult{}, err
			}
			a.step("starting rex server")
			if _, err := daytona.BootstrapRex(ctx, a.Provider, woke.ID, opts.Channel, woke.Name); err != nil {
				return UpResult{}, err
			}
			res, err := a.attach(ctx, woke, hostAlias, opts.NoRegister, opts.SkipVerify)
			if err != nil {
				return UpResult{}, err
			}
			res.Action = ActionResumed
			return res, nil
		}
	}

	image := opts.Image
	usedTemplate := ""
	if image == "" && opts.Snapshot == "" && !opts.NoTemplate {
		if ready, err := a.Provider.ImageReady(ctx, daytona.DefaultTemplateName); err == nil && ready {
			image = daytona.DefaultTemplateName
			usedTemplate = daytona.DefaultTemplateName
		}
	}

	a.step("creating sandbox %s", opts.Name)
	sb, err := a.Provider.Create(ctx, daytona.CreateSpec{
		Name:          opts.Name,
		RexHost:       alias,
		Image:         image,
		Snapshot:      opts.Snapshot,
		Region:        opts.Region,
		CPU:           opts.CPU,
		Memory:        opts.Memory,
		Disk:          opts.Disk,
		CPUMax:        opts.CPUMax,
		MemoryMax:     opts.MemoryMax,
		Timeout:       opts.Timeout,
		IdleExpiry:    opts.IdleExpiry,
		Secrets:       opts.Secrets,
		WakeOnRequest: true,
	})
	if err != nil {
		return UpResult{}, err
	}

	a.step("starting rex server")
	if _, err := daytona.BootstrapRex(ctx, a.Provider, sb.ID, opts.Channel, sb.Name); err != nil {
		return UpResult{}, a.discard(ctx, sb, alias, opts.NoRegister, err)
	}

	res, err := a.attach(ctx, sb, alias, opts.NoRegister, opts.SkipVerify)
	if err != nil {
		return UpResult{}, a.discard(ctx, sb, alias, opts.NoRegister, err)
	}
	res.Action = ActionCreated
	res.Template = usedTemplate
	return res, nil
}

// ListItem is one sandbox in List, with what this machine knows about it.
type ListItem struct {
	daytona.SandboxSummary
	// SSHReady reports whether this machine has the ssh entry for the sandbox.
	// With it, ssh and Rex can connect, and wake a paused sandbox, without rex-daytona.
	SSHReady bool `json:"ssh_ready"`
	// Host is the ssh and Rex host this tool uses for the sandbox.
	Host string `json:"host"`
}

// List returns Daytona sandboxes (managed by rex-daytona by default, or all). Never wakes paused sandboxes.
func (a *App) List(ctx context.Context, all bool) ([]ListItem, error) {
	sandboxes, err := a.Provider.List(ctx, daytona.ListOptions{All: all})
	if err != nil {
		return nil, err
	}
	items := make([]ListItem, 0, len(sandboxes))
	for _, sb := range sandboxes {
		alias, _ := a.hostAliasFor(sb)
		items = append(items, ListItem{SandboxSummary: sb, SSHReady: a.SSH.Installed(alias, sb.ID), Host: alias})
	}
	return items, nil
}

// StatusResult holds non-waking inspection details for a sandbox.
type StatusResult struct {
	Sandbox  daytona.SandboxSummary `json:"sandbox"`
	Host     string                 `json:"host"`
	Endpoint string                 `json:"endpoint"`
	SSHFile  string                 `json:"ssh_file"`
	SSHReady bool                   `json:"ssh_ready"`
}

// Status inspects a sandbox without waking it.
func (a *App) Status(ctx context.Context, nameOrID string) (StatusResult, error) {
	sb, err := a.find(ctx, nameOrID)
	if err != nil {
		return StatusResult{}, err
	}
	alias, _ := a.hostAliasFor(sb)
	sshFile, _ := a.SSH.PathFor(alias)
	return StatusResult{
		Sandbox:  sb,
		Host:     alias,
		Endpoint: sshcfg.EndpointFor(alias),
		SSHFile:  sshFile,
		SSHReady: a.SSH.Installed(alias, sb.ID),
	}, nil
}

// RefreshSSH renews the ssh token of a sandbox when a new connection could not use
// the stored one. ssh runs it before every connection; see sshcfg.Store.Refresh.
func (a *App) RefreshSSH(ctx context.Context, alias, sandboxID string) error {
	return a.SSH.Refresh(alias, sandboxID, a.now(), func() (sshcfg.HostEntry, error) {
		access, err := a.Provider.CreateSSHToken(ctx, sandboxID, sshcfg.TokenTTL)
		if err != nil {
			return sshcfg.HostEntry{}, err
		}
		return sshcfg.HostEntry{
			GatewayHost: access.GatewayHost,
			GatewayPort: access.GatewayPort,
			SandboxID:   access.SandboxID,
			Token:       access.Token,
			ExpiresAt:   access.ExpiresAt,
		}, nil
	})
}

// Extend extends a running sandbox's lifetime in place without waking paused sandboxes.
func (a *App) Extend(ctx context.Context, nameOrID string, add time.Duration) (daytona.SandboxSummary, error) {
	sb, err := a.findManaged(ctx, nameOrID)
	if err != nil {
		return daytona.SandboxSummary{}, err
	}
	return a.Provider.Extend(ctx, sb.ID, add)
}

// OpenOptions configures waking and refreshing an existing sandbox (never creates).
type OpenOptions struct {
	NameOrID   string
	NoRegister bool
	SkipVerify bool
}

// Open strictly opens an existing sandbox: wakes if paused/stopped, refreshes SSH token, registers Rex host.
func (a *App) Open(ctx context.Context, opts OpenOptions) (UpResult, error) {
	sb, err := a.findManaged(ctx, opts.NameOrID)
	if err != nil {
		return UpResult{}, err
	}
	wasStarted := sb.State.IsRunning()
	if !wasStarted {
		a.step("waking sandbox %s (%s)", sb.Name, sb.State)
	}
	sb, err = a.Provider.EnsureRunning(ctx, sb.ID)
	if err != nil {
		return UpResult{}, err
	}
	alias, err := a.hostAliasFor(sb)
	if err != nil {
		return UpResult{}, err
	}
	res, err := a.attach(ctx, sb, alias, opts.NoRegister, opts.SkipVerify)
	if err != nil {
		return UpResult{}, err
	}
	if wasStarted {
		res.Action = ActionConnected
	} else {
		res.Action = ActionResumed
	}
	return res, nil
}

// Connect prepares a box for an interactive ssh session and returns its host alias.
// When the box is running and this machine has its ssh entry, it changes nothing:
// ssh renews the token itself. Otherwise it wakes the box and rewrites the entry
// and Rex host, skipping the slow Rex check because ssh follows right away.
func (a *App) Connect(ctx context.Context, nameOrID string) (UpResult, error) {
	sb, err := a.findManaged(ctx, nameOrID)
	if err != nil {
		return UpResult{}, err
	}
	alias, err := a.hostAliasFor(sb)
	if err != nil {
		return UpResult{}, err
	}
	if sb.State.IsRunning() && a.SSH.Installed(alias, sb.ID) {
		return UpResult{Action: ActionConnected, Sandbox: sb, Host: alias, Endpoint: sshcfg.EndpointFor(alias)}, nil
	}
	return a.Open(ctx, OpenOptions{NameOrID: sb.ID, SkipVerify: true})
}

// ForkOptions configures forking an existing persistent sandbox.
type ForkOptions struct {
	Source     string
	NewName    string
	CopyMemory bool
	NoRegister bool
	SkipVerify bool
}

// Fork clones a persistent sandbox (including live memory by default) and registers it in Rex.
func (a *App) Fork(ctx context.Context, opts ForkOptions) (UpResult, error) {
	if opts.NewName != "" {
		if _, err := sshcfg.AliasFor(opts.NewName); err != nil {
			return UpResult{}, err
		}
	}
	src, err := a.findManaged(ctx, opts.Source)
	if err != nil {
		return UpResult{}, err
	}
	// Daytona does not keep names unique, while the ssh entry and the Rex host are
	// keyed by name. A second sandbox with this name would take over the entry of the
	// first, and discard would remove that entry if the fork then failed to attach.
	if opts.NewName == "" {
		if opts.NewName, err = a.freeName(ctx); err != nil {
			return UpResult{}, err
		}
	} else if err := a.checkNameFree(ctx, opts.NewName); err != nil {
		return UpResult{}, err
	}
	alias, err := sshcfg.AliasFor(opts.NewName)
	if err != nil {
		return UpResult{}, err
	}
	a.step("forking %s as %s", src.Name, opts.NewName)
	forked, err := a.Provider.Fork(ctx, src.ID, opts.NewName, alias, opts.CopyMemory)
	if err != nil {
		return UpResult{}, err
	}
	// Ensure rex server is running in the fork (no-op if memory-forked while running).
	a.step("starting rex server")
	if _, err := daytona.BootstrapRex(ctx, a.Provider, forked.ID, "", forked.Name); err != nil {
		return UpResult{}, a.discard(ctx, forked, alias, opts.NoRegister, err)
	}
	res, err := a.attach(ctx, forked, alias, opts.NoRegister, opts.SkipVerify)
	if err != nil {
		return UpResult{}, a.discard(ctx, forked, alias, opts.NoRegister, err)
	}
	res.Action = ActionForked
	return res, nil
}

// Pause pauses a persistent sandbox.
func (a *App) Pause(ctx context.Context, nameOrID string) error {
	sb, err := a.findManaged(ctx, nameOrID)
	if err != nil {
		return err
	}
	return a.Provider.Pause(ctx, sb.ID)
}

// Resume resumes a paused sandbox and refreshes its SSH token/config.
func (a *App) Resume(ctx context.Context, nameOrID string, noRegister bool) (UpResult, error) {
	return a.Open(ctx, OpenOptions{
		NameOrID:   nameOrID,
		NoRegister: noRegister,
		SkipVerify: true,
	})
}

// Preview returns a signed (or public) preview URL for a port on the sandbox.
func (a *App) Preview(ctx context.Context, nameOrID string, port int, ttl time.Duration, public bool) (daytona.PreviewInfo, error) {
	if port < 1 || port > 65535 {
		return daytona.PreviewInfo{}, fmt.Errorf("invalid port %d", port)
	}
	sb, err := a.findManaged(ctx, nameOrID)
	if err != nil {
		return daytona.PreviewInfo{}, err
	}
	return a.Provider.Preview(ctx, sb.ID, port, ttl, public)
}

// RemoveOptions controls sandbox deletion and dry-run protection.
type RemoveOptions struct {
	NameOrID string
	KeepHost bool
	Yes      bool
}

// RemoveResult reports what was (or would be) removed.
type RemoveResult struct {
	DryRun  bool                   `json:"dry_run"`
	Sandbox daytona.SandboxSummary `json:"sandbox"`
	Host    string                 `json:"host"`
	SSHFile string                 `json:"ssh_file"`
}

// Remove deletes the sandbox (idempotent if already 404) and cleans up SSH config + Rex host.
// When opts.Yes is false, it performs a dry-run and modifies nothing.
func (a *App) Remove(ctx context.Context, opts RemoveOptions) (RemoveResult, error) {
	var (
		sb    daytona.SandboxSummary
		found bool
		alias string
	)
	resolved, err := a.Provider.Resolve(ctx, opts.NameOrID)
	if err != nil && !errors.Is(err, daytona.ErrNotFound) {
		return RemoveResult{}, err
	}
	if err == nil {
		if err := checkManaged(resolved); err != nil {
			return RemoveResult{}, err
		}
		sb = resolved
		found = true
		alias, _ = a.hostAliasFor(sb)
	} else {
		sb = daytona.SandboxSummary{Name: opts.NameOrID, State: daytona.StateNotFound}
		alias, _ = sshcfg.AliasFor(opts.NameOrID)
	}

	sshFile, _ := a.SSH.PathFor(alias)
	// With no sandbox behind the name, only a leftover ssh entry shows that this
	// tool made the Rex host. A Rex host the user added under <name>.rbox, or a
	// added under it must survive `rm` of a name that does not exist.
	keepHost := opts.KeepHost
	if !found {
		if _, err := os.Stat(sshFile); err != nil {
			keepHost = true
		}
	}
	res := RemoveResult{
		DryRun:  !opts.Yes,
		Sandbox: sb,
		Host:    alias,
		SSHFile: sshFile,
	}
	if !opts.Yes {
		return res, nil
	}

	if found {
		if derr := a.Provider.Delete(ctx, sb.ID); derr != nil && !errors.Is(derr, daytona.ErrNotFound) {
			return RemoveResult{}, derr
		}
	}

	if alias != "" {
		if err := a.SSH.RemoveHost(alias); err != nil {
			return RemoveResult{}, err
		}
		if !keepHost && a.Rex != nil {
			if err := a.Rex.RemoveHost(ctx, alias); err != nil {
				return RemoveResult{}, err
			}
		}
	}
	return res, nil
}

// BuildTemplate builds the reusable rex-daytona template image.
func (a *App) BuildTemplate(ctx context.Context, spec daytona.TemplateSpec) (daytona.ImageInfo, error) {
	return a.Provider.BuildTemplate(ctx, spec)
}

// TemplateStatus returns the status of the named template image (defaults to rex-daytona-dev).
func (a *App) TemplateStatus(ctx context.Context, name string) (daytona.ImageInfo, error) {
	if name == "" {
		name = daytona.DefaultTemplateName
	}
	return a.Provider.GetImage(ctx, name)
}

// InitSSH ensures ~/.ssh/config includes rex-daytona.d/*.conf.
func (a *App) InitSSH() (bool, error) {
	if a.SSHConfigPath == "" {
		return false, fmt.Errorf("SSHConfigPath is not set")
	}
	return sshcfg.EnsureSSHInclude(a.SSHConfigPath)
}

// attach makes ssh://alias reach the sandbox: it installs the ssh entry with a first
// token, registers the Rex host, and checks that Rex answers through it. After that,
// ssh renews the token by itself (see RefreshSSH), so the entry keeps working.
func (a *App) attach(ctx context.Context, sb daytona.SandboxSummary, alias string, noRegister, skipVerify bool) (UpResult, error) {
	a.step("writing ssh entry %s", alias)
	access, err := a.Provider.CreateSSHToken(ctx, sb.ID, sshcfg.TokenTTL)
	if err != nil {
		return UpResult{}, err
	}
	sshFile, err := a.SSH.WriteHost(sshcfg.HostEntry{
		Alias:       alias,
		GatewayHost: access.GatewayHost,
		GatewayPort: access.GatewayPort,
		SandboxID:   access.SandboxID,
		Token:       access.Token,
		ExpiresAt:   access.ExpiresAt,
		KnownHosts:  a.KnownHosts,
	})
	if err != nil {
		return UpResult{}, err
	}

	endpoint := sshcfg.EndpointFor(alias)
	var hostStatus rexctl.HostRegistration
	if !noRegister && a.Rex != nil {
		a.step("registering rex host %s", alias)
		st, err := a.Rex.RegisterHost(ctx, alias, endpoint)
		if err != nil {
			return UpResult{}, fmt.Errorf("register rex host %s: %w", alias, err)
		}
		hostStatus = st
		if !skipVerify && st != rexctl.HostConflict {
			a.step("checking rex over ssh")
			if _, err := a.Rex.ServerStatus(ctx, endpoint); err != nil {
				return UpResult{}, fmt.Errorf("verify rex host %s: %w", alias, err)
			}
		}
	}

	return UpResult{
		Sandbox:    sb,
		Host:       alias,
		Endpoint:   endpoint,
		HostStatus: hostStatus,
		SSHFile:    sshFile,
	}, nil
}

// Ensure *rexctl.Client implements RexClient.
var _ RexClient = (*rexctl.Client)(nil)
