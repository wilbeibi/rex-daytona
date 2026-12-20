package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/wilbeibi/rex-daytona/internal/daytona"
	"github.com/wilbeibi/rex-daytona/internal/sshcfg"
)

// `box new work` must never attach to, or take the ssh entry of, a box that already
// has the name: Daytona does not keep names unique.
func TestNewRefusesANameInUse(t *testing.T) {
	fp := newFakeProvider()
	fp.sandboxes["sbx_work"] = daytona.SandboxSummary{ID: "sbx_work", Name: "work", State: daytona.StateStarted, Labels: managedLabels("box-work")}
	a := &App{Provider: fp, SSH: &sshcfg.Store{Dir: t.TempDir()}}

	_, err := a.Up(context.Background(), UpOptions{Name: "work", CreateOnly: true})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err = %v, want a name-in-use error", err)
	}
	if fp.createCount != 0 || a.SSH.Installed("box-work", "sbx_work") {
		t.Errorf("created %d sandboxes or wrote an entry for the existing box", fp.createCount)
	}
}

func TestConnectWakesOnlyWhatNeedsIt(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		state     daytona.SandboxState
		label     string // rex-host label; a legacy box keeps its daytona- alias
		installed bool
		wantHost  string
		wantWoke  bool
	}{
		// The common case: ssh renews the token itself, so Connect must not mint one.
		{name: "running with entry", state: daytona.StateStarted, label: "box-work", installed: true, wantHost: "box-work"},
		{name: "paused with entry", state: daytona.StatePaused, label: "box-work", installed: true, wantHost: "box-work", wantWoke: true},
		{name: "running without entry", state: daytona.StateStarted, label: "box-work", wantHost: "box-work"},
		{name: "legacy alias", state: daytona.StatePaused, label: "daytona-work", installed: true, wantHost: "daytona-work", wantWoke: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fp := newFakeProvider()
			sb := daytona.SandboxSummary{ID: "sbx_work", Name: "work", State: tc.state, RexHost: tc.label,
				SSHGatewayHost: "ssh.us.daytona.com", SSHGatewayPort: 2222, Labels: managedLabels(tc.label)}
			fp.sandboxes[sb.ID] = sb
			store := &sshcfg.Store{Dir: t.TempDir()}
			if tc.installed {
				if _, err := store.WriteHost(sshcfg.HostEntry{Alias: tc.label, GatewayHost: "ssh.us.daytona.com", GatewayPort: 2222, SandboxID: sb.ID, Token: "tok"}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.state.IsRunning() && tc.installed {
				fp.tokenErr = errors.New("Connect minted a token it did not need")
			}
			a := &App{Provider: fp, SSH: store}

			res, err := a.Connect(ctx, "work")
			if err != nil {
				t.Fatalf("Connect: %v", err)
			}
			if res.Host != tc.wantHost || !store.Installed(tc.wantHost, sb.ID) {
				t.Errorf("host = %q (installed=%v), want %q with its entry", res.Host, store.Installed(tc.wantHost, sb.ID), tc.wantHost)
			}
			if woke := len(fp.wokeIDs) > 0; woke != tc.wantWoke {
				t.Errorf("woke = %v, want %v", woke, tc.wantWoke)
			}
		})
	}

	a := &App{Provider: newFakeProvider(), SSH: &sshcfg.Store{Dir: t.TempDir()}}
	if _, err := a.Connect(ctx, "nope"); !errors.Is(err, daytona.ErrNotFound) || !strings.Contains(err.Error(), "box new nope") {
		t.Errorf("unknown box: err = %v, want not-found naming `box new nope`", err)
	}
}

// box-<name> is a shape people use for their own hosts. `rm` of a name with no
// sandbox and no ssh entry from this tool must leave such a Rex host alone.
func TestRemoveOfAMissingBoxKeepsAForeignRexHost(t *testing.T) {
	fr := newFakeRex()
	fr.registered["box-ghost"] = "ssh://box-ghost"
	a := &App{Provider: newFakeProvider(), SSH: &sshcfg.Store{Dir: t.TempDir()}, Rex: fr}

	if _, err := a.Remove(context.Background(), RemoveOptions{NameOrID: "ghost", Yes: true}); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if len(fr.removed) != 0 {
		t.Errorf("removed Rex hosts %v, want none", fr.removed)
	}
}
