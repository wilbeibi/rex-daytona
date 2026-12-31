package daytona

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	sdk "go.daytona.com/sdk/v2"
)

// Daytona's own deadlines, each a little shorter than the wait here (180 s for a
// create, 90 s for a wake). From 2027-01-06 its default is a day in the queue, and giving
// up here does not cancel the request, so a box could start, and bill, long after the
// command failed.
var (
	createDeadline = 170 * time.Second
	wakeDeadline   = 80 * time.Second
)

// Client wraps go.daytona.com/sdk/v2 behind the Provider interface.
type Client struct {
	sdk *sdk.Client
}

// NewClient constructs a Daytona v2 client using DAYTONA_API_KEY from the environment,
// falling back to ~/.config/env.conf when launched from GUI apps without shell init.
func NewClient(opts ...sdk.Option) (*Client, error) {
	if len(opts) == 0 && os.Getenv("DAYTONA_API_KEY") == "" && os.Getenv("DAYTONA_JWT_TOKEN") == "" {
		if key := loadAPIKeyFromEnvFile(defaultEnvConfPath()); key != "" {
			opts = append(opts, sdk.WithAPIKey(key))
		}
	}
	c, err := sdk.New(opts...)
	if err != nil {
		return nil, err
	}
	return &Client{sdk: c}, nil
}

func (c *Client) Close() error {
	if c == nil || c.sdk == nil {
		return nil
	}
	return c.sdk.Close()
}

func boolPtr(b bool) *bool { return &b }

func summaryFromSandbox(sb *sdk.Sandbox) SandboxSummary {
	info := sb.Info()
	rexHost := ""
	if info.Labels != nil {
		rexHost = info.Labels[LabelRexHost]
	}
	s := SandboxSummary{
		ID:             info.ID,
		Name:           info.Name,
		State:          SandboxState(info.State),
		Region:         info.Region,
		RexHost:        rexHost,
		SSHGatewayHost: info.SSHGatewayHost,
		SSHGatewayPort: info.SSHGatewayPort,
		Labels:         info.Labels,
		CPU:            info.Resources.CPU,
		MemoryGiB:      float64(info.Resources.MemoryMiB) / 1024,
		DiskGiB:        float64(info.Resources.DiskMiB) / 1024,
	}
	if max := info.Resources.CPUMax; max != nil {
		s.CPUMax = *max
	}
	if max := info.Resources.MemoryMaxMiB; max != nil {
		s.MemoryMaxGiB = float64(*max) / 1024
	}
	if lp := info.LifecyclePolicy; lp != nil {
		s.TimeoutAt = lp.TimeoutAt
		s.IdleTimeoutAt = lp.IdleTimeoutAt
		s.OnTimeout = string(lp.OnTimeout)
		s.OnIdleTimeout = string(lp.OnIdleTimeout)
		s.WakeOnRequest = lp.WakeOnRequest
	}
	return s
}

func deleteBestEffort(ctx context.Context, sb *sdk.Sandbox) {
	if sb == nil {
		return
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_ = sb.Delete(dctx, nil)
}

func (c *Client) Create(ctx context.Context, spec CreateSpec) (SandboxSummary, error) {
	timeout := spec.Timeout
	if timeout <= 0 {
		timeout = 24 * time.Hour
	}
	timeout = timeout.Truncate(time.Second)

	labels := map[string]string{
		LabelManagedBy: LabelManagedVal,
	}
	if spec.RexHost != "" {
		labels[LabelRexHost] = spec.RexHost
	}

	policy := &sdk.LifecyclePolicyOptions{
		Timeout:   timeout,
		OnTimeout: sdk.LifecycleActionPause,
		// An omitted idle expiry can inherit a project default, so "off" is sent explicitly.
		IdleExpiry:    sdk.NoTimeout,
		WakeOnRequest: boolPtr(spec.WakeOnRequest),
	}
	if idle := spec.IdleExpiry.Truncate(time.Second); idle > 0 {
		policy.IdleExpiry = idle
		policy.OnIdleTimeout = sdk.LifecycleActionPause
	}

	// The SDK derives the key from Name when none is given, and the server keeps that
	// binding after the sandbox is deleted. Up already refuses a taken name, so each
	// create gets its own key; otherwise recreating a name with different options
	// fails with a 409 CONFLICT. The SDK's own retries within this call reuse it.
	key := "rbox-" + rand.Text()

	var (
		sb  *sdk.Sandbox
		err error
	)

	if spec.Snapshot != "" {
		sb, err = c.sdk.CreateFromSnapshot(ctx, spec.Snapshot, &sdk.CreateFromSnapshotOptions{
			Name:            spec.Name,
			IdempotencyKey:  key,
			Labels:          labels,
			LifecyclePolicy: policy,
			Region:          spec.Region,
			Wait:            90 * time.Second,
			CreateTimeout:   &createDeadline,
		})
	} else {
		opts := &sdk.CreateOptions{
			Name:            spec.Name,
			IdempotencyKey:  key,
			Labels:          labels,
			LifecyclePolicy: policy,
			Region:          spec.Region,
			Persistent:      boolPtr(true),
			Secrets:         spec.Secrets,
			Wait:            90 * time.Second,
			CreateTimeout:   &createDeadline,
		}
		if spec.CPU > 0 || spec.Memory > 0 || spec.Disk > 0 || spec.CPUMax > 0 || spec.MemoryMax > 0 {
			opts.Resources = &sdk.Resources{
				CPU:       spec.CPU,
				MemoryMiB: int64(spec.Memory * 1024),
				DiskMiB:   int64(spec.Disk * 1024),
			}
			if spec.CPUMax > 0 {
				opts.Resources.CPUMax = &spec.CPUMax
			}
			if spec.MemoryMax > 0 {
				maxMiB := int64(spec.MemoryMax * 1024)
				opts.Resources.MemoryMaxMiB = &maxMiB
			}
		}
		sb, err = c.sdk.Create(ctx, spec.Image, opts)
	}

	if err != nil {
		deleteBestEffort(ctx, sb)
		return SandboxSummary{}, fmt.Errorf("create sandbox: %w", err)
	}

	if sb.State() != sdk.SandboxStateStarted {
		if err := sb.Wait(ctx, &sdk.WaitOptions{Until: []sdk.SandboxState{sdk.SandboxStateStarted}, Timeout: 90 * time.Second}); err != nil {
			deleteBestEffort(ctx, sb)
			return SandboxSummary{}, fmt.Errorf("wait sandbox started: %w", err)
		}
	}

	// Refresh populates SSHGatewayHost and SSHGatewayPort, which Create omits.
	if err := sb.Refresh(ctx); err != nil {
		deleteBestEffort(ctx, sb)
		return SandboxSummary{}, fmt.Errorf("refresh sandbox: %w", err)
	}
	return summaryFromSandbox(sb), nil
}

func (c *Client) Resolve(ctx context.Context, nameOrID string) (SandboxSummary, error) {
	nameOrID = strings.TrimSpace(nameOrID)
	if nameOrID == "" {
		return SandboxSummary{}, ErrNotFound
	}
	if strings.HasPrefix(nameOrID, "sbx_") {
		sb, err := c.sdk.Get(ctx, nameOrID, nil)
		if err != nil {
			if errors.Is(err, sdk.ErrNotFound) {
				return SandboxSummary{}, ErrNotFound
			}
			return SandboxSummary{}, err
		}
		return summaryFromSandbox(sb), nil
	}

	// Try FindByName first (fast), propagating non-404 errors instead of masking them as ErrNotFound.
	found, err := c.sdk.FindByName(ctx, nameOrID, nil)
	if err != nil && !errors.Is(err, sdk.ErrNotFound) {
		return SandboxSummary{}, fmt.Errorf("find sandbox %q: %w", nameOrID, err)
	}
	if len(found) > 0 {
		sb, gerr := c.sdk.Get(ctx, found[0].ID(), nil)
		if gerr != nil {
			if errors.Is(gerr, sdk.ErrNotFound) {
				return SandboxSummary{}, ErrNotFound
			}
			return SandboxSummary{}, fmt.Errorf("get sandbox %s: %w", found[0].ID(), gerr)
		}
		return summaryFromSandbox(sb), nil
	}

	// Fall back to strongly-consistent paginated List because Search/FindByName
	// read an eventually consistent index.
	var cursor string
	for {
		page, lerr := c.sdk.List(ctx, &sdk.ListSandboxesOptions{Limit: 100, Cursor: cursor})
		if lerr != nil {
			return SandboxSummary{}, fmt.Errorf("list sandboxes: %w", lerr)
		}
		for _, item := range page.Items {
			if item.Info().Name == nameOrID {
				sb, gerr := c.sdk.Get(ctx, item.ID(), nil)
				if gerr != nil {
					if errors.Is(gerr, sdk.ErrNotFound) {
						return SandboxSummary{}, ErrNotFound
					}
					return SandboxSummary{}, fmt.Errorf("get sandbox %s: %w", item.ID(), gerr)
				}
				return summaryFromSandbox(sb), nil
			}
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}

	sb, gerr := c.sdk.Get(ctx, nameOrID, nil)
	if gerr == nil {
		return summaryFromSandbox(sb), nil
	}
	if errors.Is(gerr, sdk.ErrNotFound) {
		return SandboxSummary{}, ErrNotFound
	}
	return SandboxSummary{}, gerr
}

func (c *Client) List(ctx context.Context, opts ListOptions) ([]SandboxSummary, error) {
	var (
		out    []SandboxSummary
		cursor string
	)
	for {
		searchOpts := &sdk.SearchSandboxesOptions{
			Limit:  100,
			Cursor: cursor,
		}
		if !opts.All {
			searchOpts.Labels = map[string]string{LabelManagedBy: LabelManagedVal}
		}
		page, err := c.sdk.Search(ctx, searchOpts)
		if err != nil {
			return nil, fmt.Errorf("search sandboxes: %w", err)
		}
		for _, sb := range page.Items {
			out = append(out, summaryFromSandbox(sb))
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	return out, nil
}

func (c *Client) EnsureRunning(ctx context.Context, id string) (SandboxSummary, error) {
	sb, err := c.sdk.Get(ctx, id, nil)
	if err != nil {
		if errors.Is(err, sdk.ErrNotFound) {
			return SandboxSummary{}, ErrNotFound
		}
		return SandboxSummary{}, err
	}

	switch sb.State() {
	case sdk.SandboxStateStarted:
		return summaryFromSandbox(sb), nil
	case sdk.SandboxStatePaused, sdk.SandboxStatePausing:
		if sb.State() == sdk.SandboxStatePausing {
			if err := sb.Wait(ctx, &sdk.WaitOptions{Until: []sdk.SandboxState{sdk.SandboxStatePaused}, Timeout: 60 * time.Second}); err != nil {
				return SandboxSummary{}, err
			}
		}
		if err := sb.Resume(ctx, &sdk.LifecycleWaitOptions{Timeout: 90 * time.Second, QueueTimeout: &wakeDeadline}); err != nil {
			return SandboxSummary{}, fmt.Errorf("resume sandbox: %w", err)
		}
	case sdk.SandboxStateStopped, sdk.SandboxStateStopping:
		if sb.State() == sdk.SandboxStateStopping {
			if err := sb.Wait(ctx, &sdk.WaitOptions{Until: []sdk.SandboxState{sdk.SandboxStateStopped}, Timeout: 60 * time.Second}); err != nil {
				return SandboxSummary{}, err
			}
		}
		if err := sb.Start(ctx, &sdk.LifecycleWaitOptions{Timeout: 90 * time.Second, QueueTimeout: &wakeDeadline}); err != nil {
			return SandboxSummary{}, fmt.Errorf("start sandbox: %w", err)
		}
	case sdk.SandboxStateQueued, sdk.SandboxStateCreating, sdk.SandboxStateStarting:
		if err := sb.Wait(ctx, &sdk.WaitOptions{Until: []sdk.SandboxState{sdk.SandboxStateStarted}, Timeout: 90 * time.Second}); err != nil {
			return SandboxSummary{}, fmt.Errorf("wait sandbox started: %w", err)
		}
	case sdk.SandboxStateError, sdk.SandboxStateDestroying, sdk.SandboxStateDestroyed:
		return SandboxSummary{}, fmt.Errorf("%w: %s", ErrTerminalState, sb.State())
	default:
		return SandboxSummary{}, fmt.Errorf("unexpected sandbox state: %s", sb.State())
	}

	if err := sb.Refresh(ctx); err != nil {
		return SandboxSummary{}, fmt.Errorf("refresh sandbox after wake: %w", err)
	}
	return summaryFromSandbox(sb), nil
}

func (c *Client) Pause(ctx context.Context, id string) error {
	if err := c.sdk.Pause(ctx, id, &sdk.LifecycleWaitOptions{Timeout: 90 * time.Second}); err != nil {
		if errors.Is(err, sdk.ErrNotFound) {
			return ErrNotFound
		}
		return fmt.Errorf("pause sandbox: %w", err)
	}
	return nil
}

func (c *Client) Fork(ctx context.Context, srcID, newName, rexHost string, copyMemory bool) (SandboxSummary, error) {
	sb, err := c.sdk.Get(ctx, srcID, nil)
	if err != nil {
		if errors.Is(err, sdk.ErrNotFound) {
			return SandboxSummary{}, ErrNotFound
		}
		return SandboxSummary{}, err
	}
	forked, err := sb.Fork(ctx, &sdk.ForkOptions{
		Name:   newName,
		Memory: boolPtr(copyMemory),
		Wait:   90 * time.Second,
	})
	if err != nil {
		// The SDK returns the new sandbox with the error once Daytona accepted the
		// fork. It has no labels yet, so ls would hide it and rm would refuse it
		// while it stays billed.
		deleteBestEffort(ctx, forked)
		return SandboxSummary{}, fmt.Errorf("fork sandbox: %w", err)
	}
	// A fork carries none of its source's labels (seen live, 2026-12-19). Without
	// these, List would hide it and the managed-only commands would refuse it.
	labels := map[string]string{LabelManagedBy: LabelManagedVal}
	if rexHost != "" {
		labels[LabelRexHost] = rexHost
	}
	if _, err := forked.SetLabels(ctx, labels); err != nil {
		deleteBestEffort(ctx, forked)
		return SandboxSummary{}, fmt.Errorf("label forked sandbox: %w", err)
	}
	if err := forked.Refresh(ctx); err != nil {
		deleteBestEffort(ctx, forked)
		return SandboxSummary{}, fmt.Errorf("refresh forked sandbox: %w", err)
	}
	return summaryFromSandbox(forked), nil
}

func (c *Client) Delete(ctx context.Context, id string) error {
	err := c.sdk.Delete(ctx, id, &sdk.LifecycleWaitOptions{Timeout: 60 * time.Second})
	if err != nil {
		if errors.Is(err, sdk.ErrNotFound) {
			return ErrNotFound
		}
		return fmt.Errorf("delete sandbox: %w", err)
	}
	return nil
}

func (c *Client) Exec(ctx context.Context, id, command string) (string, int, error) {
	sb, err := c.sdk.Get(ctx, id, nil)
	if err != nil {
		return "", -1, err
	}
	res, err := sb.Exec(ctx, command, nil)
	if err != nil {
		return "", -1, err
	}
	code := 0
	if res.ExitCode != nil {
		code = *res.ExitCode
	}
	return res.Output, code, nil
}

func (c *Client) CreateSSHToken(ctx context.Context, id string, ttl time.Duration) (SSHAccess, error) {
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	ttl = ttl.Truncate(time.Second)

	sb, err := c.sdk.Get(ctx, id, nil)
	if err != nil {
		if errors.Is(err, sdk.ErrNotFound) {
			return SSHAccess{}, ErrNotFound
		}
		return SSHAccess{}, err
	}
	info := sb.Info()
	if info.SSHGatewayHost == "" || info.SSHGatewayPort <= 0 {
		return SSHAccess{}, fmt.Errorf("sandbox %s has no SSH gateway endpoint", id)
	}
	tok, err := sb.CreateAccessToken(ctx, &sdk.CreateAccessTokenOptions{
		Operations: []string{"ssh"},
		Ports:      []int{},
		TTL:        ttl,
	})
	if err != nil {
		return SSHAccess{}, fmt.Errorf("create ssh token: %w", err)
	}
	expires := time.Now().Add(ttl)
	if !tok.ExpiresAt.IsZero() && tok.ExpiresAt.Before(expires) {
		expires = tok.ExpiresAt
	}
	return SSHAccess{
		SandboxID:   info.ID,
		GatewayHost: info.SSHGatewayHost,
		GatewayPort: info.SSHGatewayPort,
		Token:       tok.AccessToken,
		ExpiresAt:   expires,
	}, nil
}

func (c *Client) Preview(ctx context.Context, id string, port int, ttl time.Duration, public bool) (PreviewInfo, error) {
	sb, err := c.sdk.Get(ctx, id, nil)
	if err != nil {
		if errors.Is(err, sdk.ErrNotFound) {
			return PreviewInfo{}, ErrNotFound
		}
		return PreviewInfo{}, err
	}
	if public {
		ep, err := sb.Ports().Expose(ctx, port, &sdk.ExposePortOptions{Public: true})
		if err != nil {
			return PreviewInfo{}, fmt.Errorf("expose port %d: %w", port, err)
		}
		return PreviewInfo{Port: port, URL: ep.URL, Public: true}, nil
	}
	if ttl <= 0 {
		ttl = time.Hour
	}
	ttl = ttl.Truncate(time.Second)
	link, err := sb.Ports().SignedPreviewLink(ctx, port, &sdk.SignedPreviewLinkOptions{ExpiresIn: ttl})
	if err != nil {
		return PreviewInfo{}, fmt.Errorf("signed preview link for port %d: %w", port, err)
	}
	return PreviewInfo{
		Port:      port,
		URL:       link.URL,
		Public:    false,
		ExpiresAt: time.Now().Add(ttl),
	}, nil
}

func (c *Client) Extend(ctx context.Context, id string, add time.Duration) (SandboxSummary, error) {
	if add <= 0 {
		return SandboxSummary{}, fmt.Errorf("extend duration must be positive")
	}
	sb, err := c.sdk.Get(ctx, id, nil)
	if err != nil {
		if errors.Is(err, sdk.ErrNotFound) {
			return SandboxSummary{}, ErrNotFound
		}
		return SandboxSummary{}, err
	}
	if sb.State() != sdk.SandboxStateStarted {
		return SandboxSummary{}, fmt.Errorf("%w (state=%s): run `rbox %s` to wake it first", ErrNotRunning, sb.State(), sb.Info().Name)
	}

	info := sb.Info()
	var remaining time.Duration
	onTimeout := sdk.LifecycleActionPause
	if lp := info.LifecyclePolicy; lp != nil {
		if !lp.TimeoutAt.IsZero() {
			remaining = time.Until(lp.TimeoutAt)
			if remaining < 0 {
				remaining = 0
			}
		}
		if lp.OnTimeout != "" {
			onTimeout = lp.OnTimeout
		}
	}
	newTimeout := (remaining + add).Truncate(time.Second)
	if newTimeout < time.Second {
		newTimeout = time.Second
	}

	if _, err := sb.UpdateLifecyclePolicy(ctx, &sdk.LifecyclePolicyOptions{
		Timeout:   newTimeout,
		OnTimeout: onTimeout,
	}); err != nil {
		return SandboxSummary{}, fmt.Errorf("extend sandbox: %w", err)
	}
	if err := sb.Refresh(ctx); err != nil {
		return SandboxSummary{}, fmt.Errorf("refresh sandbox after extend: %w", err)
	}
	return summaryFromSandbox(sb), nil
}

func (c *Client) GetImage(ctx context.Context, name string) (ImageInfo, error) {
	img, err := c.sdk.Images().Get(ctx, name, nil)
	if err != nil {
		if errors.Is(err, sdk.ErrNotFound) {
			return ImageInfo{}, ErrNotFound
		}
		return ImageInfo{}, err
	}
	return ImageInfo{
		ID:     img.ID,
		Name:   img.Name,
		Status: string(img.Status),
		Region: img.Region,
	}, nil
}

func (c *Client) ImageReady(ctx context.Context, name string) (bool, error) {
	img, err := c.GetImage(ctx, name)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return strings.EqualFold(img.Status, "ready"), nil
}

func (c *Client) BuildTemplate(ctx context.Context, spec TemplateSpec) (ImageInfo, error) {
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		name = DefaultTemplateName
	}
	channel := strings.TrimSpace(spec.RexChannel)
	if channel == "" {
		channel = "stable"
	}

	builder := sdk.NewImageBuilder("debian:bookworm-slim").
		RunCommands(
			"apt-get update && apt-get install -y --no-install-recommends curl ca-certificates git ripgrep jq openssh-client tmux procps gnupg && rm -rf /var/lib/apt/lists/*",
			"curl -fsSL https://deb.nodesource.com/setup_22.x | bash - && apt-get install -y --no-install-recommends nodejs && rm -rf /var/lib/apt/lists/*",
			"npm install -g @anthropic-ai/claude-code @openai/codex",
			"curl -LsSf https://astral.sh/uv/install.sh | env UV_INSTALL_DIR=/usr/local/bin sh",
			fmt.Sprintf("curl -fsSL https://pkgs.superlogical.com/rex/install.sh | sh -s -- --tarball --channel %s", channel),
		)

	img, err := c.sdk.Images().BuildAndWait(ctx, builder, &sdk.BuildImageWaitOptions{
		BuildImageOptions: sdk.BuildImageOptions{
			Name:   name,
			Region: spec.Region,
		},
		Timeout: 10 * time.Minute,
	})
	if err != nil {
		return ImageInfo{}, fmt.Errorf("build template %s: %w", name, err)
	}
	return ImageInfo{
		ID:     img.ID,
		Name:   img.Name,
		Status: string(img.Status),
		Region: img.Region,
	}, nil
}
