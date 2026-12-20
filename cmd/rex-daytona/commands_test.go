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

// createOnlyProvider is a Daytona project with no sandboxes that records what `new`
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

func (p *createOnlyProvider) List(context.Context, daytona.ListOptions) ([]daytona.SandboxSummary, error) {
	return nil, nil
}

type testCLI struct {
	env            *cliEnv
	stdout, stderr bytes.Buffer
	provider       *createOnlyProvider
	appsBuilt      int
	tty            bool       // what env.interactive reports
	ssh            [][]string // each env.execSSH call
	store          *sshcfg.Store
}

func newTestCLI(t *testing.T) *testCLI {
	t.Helper()
	c := &testCLI{provider: &createOnlyProvider{}}
	store := &sshcfg.Store{Dir: t.TempDir()}
	c.store = store
	c.env = &cliEnv{
		stdin:  strings.NewReader(""),
		stdout: &c.stdout,
		stderr: &c.stderr,
		now:    time.Now,
		newApp: func(bool, bool) (*app.App, func(), error) {
			c.appsBuilt++
			return &app.App{Provider: c.provider, SSH: store}, func() {}, nil
		},
		interactive: func() bool { return c.tty },
		execSSH: func(args []string) error {
			c.ssh = append(c.ssh, args)
			return nil
		},
	}
	return c
}

// Daytona's idle limit counts client traffic, not work inside the sandbox, so a
// default limit pauses an agent left running alone (seen live, 2026-12-19). The
// default is therefore no idle limit; the lifetime limit still bounds the cost.
func TestNewSetsAnIdleLimitOnlyWhenAsked(t *testing.T) {
	for _, tc := range []struct {
		args     []string
		wantIdle time.Duration
	}{
		{args: []string{"new", "dev1", "--no-register"}, wantIdle: 0},
		{args: []string{"new", "dev1", "--no-register", "--idle", "30m"}, wantIdle: 30 * time.Minute},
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
// 2.0x (daytona.com/docs/regions, billing). `new` therefore asks for earth unless
// told otherwise, rather than inheriting whatever default the project might pin.
func TestNewRequestsTheCheapestRegionUnlessToldOtherwise(t *testing.T) {
	for _, tc := range []struct {
		args       []string
		wantRegion string
	}{
		{args: []string{"new", "dev1", "--no-register"}, wantRegion: "earth"},
		{args: []string{"new", "dev1", "--no-register", "--region", "us-east-ash-1"}, wantRegion: "us-east-ash-1"},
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

// Daytona bills the CPU and memory a sandbox uses above its guarantee, up to its
// limit (daytona.com/docs/billing). `--cpu-max` and `--memory-max` set that limit;
// without them `new` sends none and the sandbox keeps Daytona's default.
func TestNewCapsCPUAndMemoryOnlyWhenAsked(t *testing.T) {
	for _, tc := range []struct {
		args             []string
		wantCPU, wantMem float64
	}{
		{args: []string{"new", "dev1", "--no-register"}},
		{args: []string{"new", "dev1", "--no-register", "--cpu-max", "2", "--memory-max", "4"}, wantCPU: 2, wantMem: 4},
		{args: []string{"new", "dev1", "--no-register", "--cpu", "2", "--cpu-max", "2"}, wantCPU: 2},
	} {
		c := newTestCLI(t)
		if err := c.env.run(context.Background(), tc.args); err != nil {
			t.Fatalf("%v: %v\n%s", tc.args, err, c.stderr.String())
		}
		if len(c.provider.created) != 1 {
			t.Fatalf("%v: created %d sandboxes, want 1", tc.args, len(c.provider.created))
		}
		if spec := c.provider.created[0]; spec.CPUMax != tc.wantCPU || spec.MemoryMax != tc.wantMem {
			t.Errorf("%v: cpu max=%v memory max=%v, want %v and %v", tc.args, spec.CPUMax, spec.MemoryMax, tc.wantCPU, tc.wantMem)
		}
	}

	// A cap Daytona could not apply as asked is refused before anything is created.
	for _, args := range [][]string{
		{"new", "dev1", "--no-register", "--cpu", "4", "--cpu-max", "2"},
		{"new", "dev1", "--no-register", "--memory", "8", "--memory-max", "4"},
		{"new", "dev1", "--no-register", "--snapshot", "snap1", "--cpu-max", "2"},
		{"new", "dev1", "--no-register", "--memory-max", "-1"},
	} {
		c := newTestCLI(t)
		if err := c.env.run(context.Background(), args); err == nil {
			t.Errorf("%v: accepted", args)
		}
		if len(c.provider.created) != 0 {
			t.Errorf("%v: created a sandbox before refusing", args)
		}
	}
}

// `new` can take most of a minute. Each slow step must be announced on stderr as it
// starts, and stdout must stay the result alone so `--json` output still parses.
func TestNewAnnouncesEachStepOnStderr(t *testing.T) {
	c := newTestCLI(t)
	if err := c.env.run(context.Background(), []string{"new", "dev1", "--no-register"}); err != nil {
		t.Fatalf("new: %v", err)
	}
	var steps []string
	for _, line := range strings.Split(strings.TrimSpace(c.stderr.String()), "\n") {
		_, step, ok := strings.Cut(line, "] ")
		if !ok || !strings.HasPrefix(line, "[") {
			t.Fatalf("stderr line %q is not a timed step", line)
		}
		steps = append(steps, step)
	}
	want := []string{"creating sandbox dev1", "starting rex server", "writing ssh entry dev1.rbox", "ready"}
	if strings.Join(steps, "|") != strings.Join(want, "|") {
		t.Errorf("steps = %q, want %q", steps, want)
	}
	if strings.Contains(c.stdout.String(), "creating sandbox") {
		t.Errorf("progress leaked into stdout:\n%s", c.stdout.String())
	}
}

func TestHelpForACommandIsNotAnError(t *testing.T) {
	for _, args := range [][]string{
		{"new", "--help"}, {"new", "dev1", "-h"}, {"pause", "--help"}, {"rm", "--help"}, {"template", "build", "--help"},
		{"template", "--help"}, {"template", "-h"},
	} {
		c := newTestCLI(t)
		if err := c.env.run(context.Background(), args); err != nil {
			t.Errorf("%v: err = %v, want nil", args, err)
		}
		out := c.stdout.String()
		if !strings.HasPrefix(out, "Usage: rbox "+args[0]) {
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
	_ = c.env.run(context.Background(), []string{"new", "--help"})
	if !strings.Contains(c.stdout.String(), "  --idle duration") {
		t.Errorf("new --help does not list --idle with two dashes:\n%s", c.stdout.String())
	}
	c = newTestCLI(t)
	if err := c.env.run(context.Background(), []string{"new", "--no-such-flag"}); err == nil {
		t.Error("an unknown flag was accepted")
	}
}

// ssh runs ssh-refresh before every connection, several times per Rex call. With a
// usable token it must not build a Daytona client, let alone call the API.
func TestSSHRefreshCallsDaytonaOnlyForAStaleToken(t *testing.T) {
	const alias, id = "dev1.rbox", "sbx_dev1"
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
		for _, want := range []string{"sandbox was deleted", "rbox dev1"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err, want)
			}
		}
	})
}

// oneSandboxProvider is a Daytona project holding a single sandbox, for the
// commands that only read it.
type oneSandboxProvider struct {
	daytona.Provider
	sb daytona.SandboxSummary
}

func (p *oneSandboxProvider) Resolve(context.Context, string) (daytona.SandboxSummary, error) {
	return p.sb, nil
}

func (p *oneSandboxProvider) List(context.Context, daytona.ListOptions) ([]daytona.SandboxSummary, error) {
	return []daytona.SandboxSummary{p.sb}, nil
}

// Daytona bills the guarantee as a minimum and usage up to the limit, so `status`
// and `ls` must show both: the guarantee alone understates what a box can cost.
func TestLsShowsTheGuaranteeAndTheLimit(t *testing.T) {
	for _, tc := range []struct {
		name               string
		sb                 daytona.SandboxSummary
		wantStatus, wantLs string
	}{
		{
			name:       "limit above the guarantee",
			sb:         daytona.SandboxSummary{CPU: 0.5, CPUMax: 16, MemoryGiB: 1, MemoryMaxGiB: 128, DiskGiB: 10},
			wantStatus: "Size:     0.5-16 cores, 1-128 GiB RAM, 10 GiB disk\n",
			wantLs:     "0.5-16 cores, 1-128 GiB RAM",
		},
		{
			name:       "limit equal to the guarantee",
			sb:         daytona.SandboxSummary{CPU: 4, CPUMax: 4, MemoryGiB: 8, MemoryMaxGiB: 8, DiskGiB: 20},
			wantStatus: "Size:     4 cores, 8 GiB RAM, 20 GiB disk\n",
			wantLs:     "4 cores, 8 GiB RAM",
		},
		{
			name:       "no limit reported",
			sb:         daytona.SandboxSummary{CPU: 2, MemoryGiB: 4},
			wantStatus: "Size:     2 cores, 4 GiB RAM\n",
			wantLs:     "2 cores, 4 GiB RAM",
		},
	} {
		tc.sb.ID, tc.sb.Name, tc.sb.State = "sbx_dev1", "dev1", daytona.StateStarted
		for _, cmd := range []struct {
			args []string
			want string
		}{
			{[]string{"ls", "dev1"}, tc.wantStatus},
			{[]string{"ls"}, tc.wantLs},
		} {
			var stdout, stderr bytes.Buffer
			env := &cliEnv{
				stdout: &stdout, stderr: &stderr, now: time.Now,
				newApp: func(bool, bool) (*app.App, func(), error) {
					return &app.App{Provider: &oneSandboxProvider{sb: tc.sb}, SSH: &sshcfg.Store{Dir: t.TempDir()}}, func() {}, nil
				},
			}
			if err := env.run(context.Background(), cmd.args); err != nil {
				t.Fatalf("%s: %v: %v", tc.name, cmd.args, err)
			}
			if !strings.Contains(stdout.String(), cmd.want) {
				t.Errorf("%s: %v: output lacks %q:\n%s", tc.name, cmd.args, cmd.want, stdout.String())
			}
		}
	}

	// A sandbox whose size Daytona did not report gets no Size line, not a zero one.
	var stdout, stderr bytes.Buffer
	env := &cliEnv{
		stdout: &stdout, stderr: &stderr, now: time.Now,
		newApp: func(bool, bool) (*app.App, func(), error) {
			sb := daytona.SandboxSummary{ID: "sbx_dev1", Name: "dev1", State: daytona.StateStarted}
			return &app.App{Provider: &oneSandboxProvider{sb: sb}, SSH: &sshcfg.Store{Dir: t.TempDir()}}, func() {}, nil
		},
	}
	if err := env.run(context.Background(), []string{"ls", "dev1"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout.String(), "Size:") {
		t.Errorf("ls NAME printed a Size line for a sandbox with no reported size:\n%s", stdout.String())
	}
}
