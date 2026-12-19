package main

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wilbeibi/rex-daytona/internal/app"
	"github.com/wilbeibi/rex-daytona/internal/daytona"
	"github.com/wilbeibi/rex-daytona/internal/sshcfg"
)

// createOnlyProvider is a Daytona project with no sandboxes that records what `up`
// asks it to create. Any other Provider method panics on the nil embedded interface.
type createOnlyProvider struct {
	daytona.Provider
	created []daytona.CreateSpec
	minted  int
	mintErr error
}

func (p *createOnlyProvider) Resolve(context.Context, string) (daytona.SandboxSummary, error) {
	return daytona.SandboxSummary{}, daytona.ErrNotFound
}

func (p *createOnlyProvider) ImageReady(context.Context, string) (bool, error) { return false, nil }

func (p *createOnlyProvider) Create(_ context.Context, spec daytona.CreateSpec) (daytona.SandboxSummary, error) {
	p.created = append(p.created, spec)
	return daytona.SandboxSummary{ID: "sbx_" + spec.Name, Name: spec.Name, State: daytona.StateStarted}, nil
}

func (p *createOnlyProvider) Exec(context.Context, string, string) (string, int, error) {
	return "{}", 0, nil
}

func (p *createOnlyProvider) CreateSSHToken(_ context.Context, id string, ttl time.Duration) (daytona.SSHAccess, error) {
	if p.mintErr != nil {
		return daytona.SSHAccess{}, p.mintErr
	}
	p.minted++
	return daytona.SSHAccess{
		SandboxID: id, GatewayHost: "ssh.us.daytona.com", GatewayPort: 2222,
		Token: "tok_minted", ExpiresAt: time.Now().Add(ttl),
	}, nil
}

type testCLI struct {
	env            *cliEnv
	stdout, stderr bytes.Buffer
	provider       *createOnlyProvider
	appsBuilt      int
}

func newTestCLI(t *testing.T) *testCLI {
	t.Helper()
	c := &testCLI{provider: &createOnlyProvider{}}
	store := &sshcfg.Store{Dir: t.TempDir()}
	c.env = &cliEnv{
		stdout: &c.stdout,
		stderr: &c.stderr,
		now:    time.Now,
		newApp: func(bool, bool) (*app.App, func(), error) {
			c.appsBuilt++
			return &app.App{Provider: c.provider, SSH: store}, func() {}, nil
		},
	}
	return c
}

// Daytona's idle limit counts client traffic, not work inside the sandbox, so a
// default limit pauses an agent left running alone (seen live, 2026-12-19). The
// default is therefore no idle limit; the lifetime limit still bounds the cost.
func TestUpSetsAnIdleLimitOnlyWhenAsked(t *testing.T) {
	for _, tc := range []struct {
		args     []string
		wantIdle time.Duration
	}{
		{args: []string{"up", "dev1", "--no-register"}, wantIdle: 0},
		{args: []string{"up", "dev1", "--no-register", "--idle", "30m"}, wantIdle: 30 * time.Minute},
	} {
		c := newTestCLI(t)
		if err := c.env.run(context.Background(), tc.args); err != nil {
			t.Fatalf("%v: %v\n%s", tc.args, err, c.stderr.String())
		}
		if len(c.provider.created) != 1 {
			t.Fatalf("%v: created %d sandboxes, want 1", tc.args, len(c.provider.created))
		}
		spec := c.provider.created[0]
		if spec.IdleExpiry != tc.wantIdle || spec.Timeout != 24*time.Hour || !spec.WakeOnRequest {
			t.Errorf("%v: idle=%v lifetime=%v wake=%v, want idle=%v lifetime=24h wake=true",
				tc.args, spec.IdleExpiry, spec.Timeout, spec.WakeOnRequest, tc.wantIdle)
		}
	}
}

// Daytona bills by the region a create requests: earth is 1.0x and a named site
// 2.0x (daytona.com/docs/regions, billing). `up` therefore asks for earth unless
// told otherwise, rather than inheriting whatever default the project might pin.
func TestUpRequestsTheCheapestRegionUnlessToldOtherwise(t *testing.T) {
	for _, tc := range []struct {
		args       []string
		wantRegion string
	}{
		{args: []string{"up", "dev1", "--no-register"}, wantRegion: "earth"},
		{args: []string{"up", "dev1", "--no-register", "--region", "us-east-ash-1"}, wantRegion: "us-east-ash-1"},
	} {
		c := newTestCLI(t)
		if err := c.env.run(context.Background(), tc.args); err != nil {
			t.Fatalf("%v: %v\n%s", tc.args, err, c.stderr.String())
		}
		if len(c.provider.created) != 1 {
			t.Fatalf("%v: created %d sandboxes, want 1", tc.args, len(c.provider.created))
		}
		if got := c.provider.created[0].Region; got != tc.wantRegion {
			t.Errorf("%v: region=%q, want %q", tc.args, got, tc.wantRegion)
		}
	}
}

// `up` can take most of a minute. Each slow step must be announced on stderr as it
// starts, and stdout must stay the result alone so `--json` output still parses.
func TestUpAnnouncesEachStepOnStderr(t *testing.T) {
	c := newTestCLI(t)
	if err := c.env.run(context.Background(), []string{"up", "dev1", "--no-register"}); err != nil {
		t.Fatalf("up: %v", err)
	}
	var steps []string
	for _, line := range strings.Split(strings.TrimSpace(c.stderr.String()), "\n") {
		_, step, ok := strings.Cut(line, "] ")
		if !ok || !strings.HasPrefix(line, "[") {
			t.Fatalf("stderr line %q is not a timed step", line)
		}
		steps = append(steps, step)
	}
	want := []string{"creating sandbox dev1", "starting rex server", "writing ssh entry daytona-dev1", "ready"}
	if strings.Join(steps, "|") != strings.Join(want, "|") {
		t.Errorf("steps = %q, want %q", steps, want)
	}
	if strings.Contains(c.stdout.String(), "creating sandbox") {
		t.Errorf("progress leaked into stdout:\n%s", c.stdout.String())
	}
}

func TestHelpForACommandIsNotAnError(t *testing.T) {
	for _, args := range [][]string{
		{"up", "--help"}, {"up", "dev1", "-h"}, {"pause", "--help"}, {"rm", "--help"}, {"template", "build", "--help"},
		{"template", "--help"}, {"template", "-h"},
	} {
		c := newTestCLI(t)
		if err := c.env.run(context.Background(), args); err != nil {
			t.Errorf("%v: err = %v, want nil", args, err)
		}
		out := c.stdout.String()
		if !strings.HasPrefix(out, "Usage: rex-daytona "+args[0]) {
			t.Errorf("%v: stdout does not start with the usage line:\n%s", args, out)
		}
		if c.stderr.Len() != 0 {
			t.Errorf("%v: help wrote to stderr: %s", args, c.stderr.String())
		}
		if c.appsBuilt != 0 || len(c.provider.created) != 0 {
			t.Errorf("%v: help reached Daytona", args)
		}
	}

	// Flags are shown the way the README writes them, and a wrong flag is still an error.
	c := newTestCLI(t)
	_ = c.env.run(context.Background(), []string{"up", "--help"})
	if !strings.Contains(c.stdout.String(), "  --idle duration") {
		t.Errorf("up --help does not list --idle with two dashes:\n%s", c.stdout.String())
	}
	c = newTestCLI(t)
	if err := c.env.run(context.Background(), []string{"up", "--no-such-flag"}); err == nil {
		t.Error("an unknown flag was accepted")
	}
}

// ssh runs ssh-refresh before every connection, several times per Rex call. With a
// usable token it must not build a Daytona client, let alone call the API.
func TestSSHRefreshCallsDaytonaOnlyForAStaleToken(t *testing.T) {
	const alias, id = "daytona-dev1", "sbx_dev1"
	entry := func(token string, left time.Duration) sshcfg.HostEntry {
		return sshcfg.HostEntry{
			Alias: alias, GatewayHost: "ssh.us.daytona.com", GatewayPort: 2222,
			SandboxID: id, Token: token, ExpiresAt: time.Now().Add(left),
		}
	}
	for _, tc := range []struct {
		name      string
		left      time.Duration
		wantMints int
	}{
		{name: "usable token", left: 10 * time.Minute, wantMints: 0},
		{name: "token about to expire", left: 30 * time.Second, wantMints: 1},
		{name: "expired token", left: -time.Hour, wantMints: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCLI(t)
			store := &sshcfg.Store{Dir: t.TempDir(), RefreshBin: "/usr/local/bin/rex-daytona"}
			if _, err := store.WriteHost(entry("tok_old", tc.left)); err != nil {
				t.Fatalf("WriteHost: %v", err)
			}
			auth, _ := store.AuthPathFor(alias)

			if err := c.env.run(context.Background(), []string{"ssh-refresh", auth, id}); err != nil {
				t.Fatalf("ssh-refresh: %v", err)
			}
			if c.provider.minted != tc.wantMints || c.appsBuilt != tc.wantMints {
				t.Errorf("minted %d tokens and built %d clients, want %d of each", c.provider.minted, c.appsBuilt, tc.wantMints)
			}
			if got := store.Fresh(alias, id, time.Now()); !got && tc.wantMints > 0 {
				t.Error("the token is still stale after ssh-refresh")
			}
			if c.stdout.Len()+c.stderr.Len() != 0 {
				t.Errorf("ssh-refresh printed on success: %q %q", c.stdout.String(), c.stderr.String())
			}
		})
	}

	t.Run("failure says how to repair the entry", func(t *testing.T) {
		c := newTestCLI(t)
		c.provider.mintErr = errors.New("sandbox was deleted")
		err := c.env.run(context.Background(), []string{"ssh-refresh", filepath.Join(t.TempDir(), alias+".auth"), id})
		if err == nil {
			t.Fatal("ssh-refresh succeeded without a token")
		}
		for _, want := range []string{"sandbox was deleted", "rex-daytona up dev1"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err, want)
			}
		}
	})
}
