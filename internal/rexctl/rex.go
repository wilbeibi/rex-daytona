// Package rexctl wraps local Rex CLI host management and server status queries.
package rexctl

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/wilbeibi/rex-daytona/internal/sshcfg"
)

// DefaultMacOSRexBin is the bundled Rex CLI inside Rex.app on macOS.
const DefaultMacOSRexBin = "/Applications/Rex.app/Contents/Helpers/Rex Server.rex/Contents/MacOS/rex"

// Host represents a Rex host entry from `rex hosts list --json`.
type Host struct {
	ID        string   `json:"id"`
	Label     string   `json:"label"`
	Endpoints []string `json:"endpoints"`
	Icon      string   `json:"icon,omitempty"`
}

// HostRegistration reports the non-destructive outcome of RegisterHost.
type HostRegistration string

const (
	HostAdded    HostRegistration = "added"
	HostUpdated  HostRegistration = "updated"
	HostCurrent  HostRegistration = "current"
	HostConflict HostRegistration = "conflict"
)

// Runner executes rex CLI commands and returns stdout bytes.
type Runner interface {
	Run(ctx context.Context, args ...string) ([]byte, error)
}

type execRunner struct {
	bin string
}

func (r execRunner) Run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, r.bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		return stdout.Bytes(), fmt.Errorf("rex %s: %w: %s", strings.Join(args, " "), err, msg)
	}
	return stdout.Bytes(), nil
}

// Client wraps local Rex CLI operations.
type Client struct {
	runner Runner
}

// ResolveBinary locates the rex CLI: REX_BIN -> PATH -> Rex.app bundle.
func ResolveBinary() (string, error) {
	if envBin := strings.TrimSpace(os.Getenv("REX_BIN")); envBin != "" {
		return envBin, nil
	}
	if p, err := exec.LookPath("rex"); err == nil {
		return p, nil
	}
	if st, err := os.Stat(DefaultMacOSRexBin); err == nil && !st.IsDir() {
		return DefaultMacOSRexBin, nil
	}
	return "", fmt.Errorf("rex CLI not found (set REX_BIN or install Rex.app)")
}

// NewClient creates a Rex CLI client using the resolved local binary.
func NewClient() (*Client, error) {
	bin, err := ResolveBinary()
	if err != nil {
		return nil, err
	}
	return &Client{runner: execRunner{bin: bin}}, nil
}

// NewClientWithRunner creates a Client backed by a custom Runner (for tests).
func NewClientWithRunner(r Runner) *Client {
	return &Client{runner: r}
}

// ShellCommand returns what to type in a shell to run the rex CLI: "rex" when it is
// on PATH, else the quoted path ResolveBinary finds, else "" when Rex is not installed.
func ShellCommand() string {
	if strings.TrimSpace(os.Getenv("REX_BIN")) == "" {
		if _, err := exec.LookPath("rex"); err == nil {
			return "rex"
		}
	}
	bin, err := ResolveBinary()
	if err != nil {
		return ""
	}
	return "'" + strings.ReplaceAll(bin, "'", `'\''`) + "'"
}

// ListHosts returns all hosts registered in local Rex.
func (c *Client) ListHosts(ctx context.Context) ([]Host, error) {
	out, err := c.runner.Run(ctx, "hosts", "list", "--json")
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(out))
	if trimmed == "" {
		return nil, nil
	}
	// Handle {"hosts": [{"host": {...}}]} (rex 1.0.1 CLI shape), {"hosts": [{...}]}, and plain [{...}].
	var wrapped struct {
		Hosts []struct {
			Host      *Host    `json:"host"`
			ID        string   `json:"id"`
			Label     string   `json:"label"`
			Endpoints []string `json:"endpoints"`
			Icon      string   `json:"icon"`
		} `json:"hosts"`
	}
	if err := json.Unmarshal([]byte(trimmed), &wrapped); err == nil && wrapped.Hosts != nil {
		out := make([]Host, 0, len(wrapped.Hosts))
		for _, item := range wrapped.Hosts {
			if item.Host != nil {
				out = append(out, *item.Host)
			} else if item.Label != "" {
				out = append(out, Host{
					ID:        item.ID,
					Label:     item.Label,
					Endpoints: item.Endpoints,
					Icon:      item.Icon,
				})
			}
		}
		return out, nil
	}
	var list []Host
	if err := json.Unmarshal([]byte(trimmed), &list); err != nil {
		return nil, fmt.Errorf("parse rex hosts list: %w", err)
	}
	return list, nil
}

func allManagedEndpoints(endpoints []string) bool {
	if len(endpoints) == 0 {
		return false
	}
	for _, ep := range endpoints {
		if !sshcfg.IsManagedEndpoint(ep) {
			return false
		}
	}
	return true
}

// RegisterHost non-destructively registers label -> endpoint in local Rex.
// It recognizes renamed hosts by endpoint, edits managed hosts in place via
// `rex hosts edit`, and refuses to overwrite non-daytona hosts.
func (c *Client) RegisterHost(ctx context.Context, label, endpoint string) (HostRegistration, error) {
	hosts, err := c.ListHosts(ctx)
	if err != nil {
		return "", err
	}
	for _, h := range hosts {
		for _, ep := range h.Endpoints {
			if ep == endpoint {
				return HostCurrent, nil
			}
		}
	}
	for _, h := range hosts {
		if strings.EqualFold(h.Label, label) {
			if !allManagedEndpoints(h.Endpoints) {
				return HostConflict, nil
			}
			if _, err := c.runner.Run(ctx, "hosts", "edit", h.Label, "--endpoint", endpoint, "--icon", "cloud"); err != nil {
				return "", err
			}
			return HostUpdated, nil
		}
	}
	if _, err := c.runner.Run(ctx, "hosts", "add", label, endpoint, "--icon", "cloud"); err != nil {
		return "", err
	}
	return HostAdded, nil
}

// RemoveHost removes a managed rex-daytona host from local Rex (idempotent if absent).
// It refuses to remove any host that has non-daytona endpoints.
func (c *Client) RemoveHost(ctx context.Context, label string) error {
	hosts, err := c.ListHosts(ctx)
	if err != nil {
		return err
	}
	for _, h := range hosts {
		if strings.EqualFold(h.Label, label) {
			if !allManagedEndpoints(h.Endpoints) {
				return nil
			}
			_, err = c.runner.Run(ctx, "hosts", "remove", h.Label)
			return err
		}
	}
	return nil
}

// ServerStatus queries `rex -S <server> server status --json`.
// The first Rex call to a new host is the slow one (4.3 s on 2026-12-19, 8.6 s on
// 2026-11-28), which is too close to Rex's default 10 s limit to leave it in place.
func (c *Client) ServerStatus(ctx context.Context, server string) ([]byte, error) {
	return c.runner.Run(ctx, "--timeout", "60s", "-S", server, "server", "status", "--json")
}
