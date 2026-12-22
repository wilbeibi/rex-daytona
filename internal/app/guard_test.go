package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/wilbeibi/rex-daytona/internal/daytona"
	"github.com/wilbeibi/rex-daytona/internal/sshcfg"
)

// Every command that changes a sandbox must refuse one that rex-daytona did not
// create: the Daytona project can hold sandboxes of other tools, and `rm` on the
// wrong one loses its disk. Status only reads, so it still answers.
func TestCommandsRefuseSandboxesTheyDidNotCreate(t *testing.T) {
	ctx := context.Background()
	commands := []struct {
		name string
		run  func(a *App) error
	}{
		{"open", func(a *App) error { _, err := a.Open(ctx, OpenOptions{NameOrID: "theirs"}); return err }},
		{"fork", func(a *App) error {
			_, err := a.Fork(ctx, ForkOptions{Source: "theirs", NewName: "mine", CopyMemory: true})
			return err
		}},
		{"pause", func(a *App) error { return a.Pause(ctx, "theirs") }},
		{"extend", func(a *App) error { _, err := a.Extend(ctx, "theirs", time.Hour); return err }},
		{"preview", func(a *App) error { _, err := a.Preview(ctx, "theirs", 8080, time.Hour, true); return err }},
		{"rm dry-run", func(a *App) error { _, err := a.Remove(ctx, RemoveOptions{NameOrID: "theirs"}); return err }},
		{"rm --yes", func(a *App) error { _, err := a.Remove(ctx, RemoveOptions{NameOrID: "theirs", Yes: true}); return err }},
		{"rm --yes by id", func(a *App) error {
			_, err := a.Remove(ctx, RemoveOptions{NameOrID: "sbx_theirs", Yes: true})
			return err
		}},
	}
	for _, state := range []daytona.SandboxState{daytona.StateStarted, daytona.StatePaused} {
		for _, cmd := range commands {
			t.Run(cmd.name+"/"+string(state), func(t *testing.T) {
				fp := newFakeProvider()
				fp.sandboxes["sbx_theirs"] = daytona.SandboxSummary{
					ID: "sbx_theirs", Name: "theirs", State: state,
					SSHGatewayHost: "ssh.us.daytona.com", SSHGatewayPort: 2222,
					Labels: map[string]string{"owner": "another-tool"},
				}
				fr := newFakeRex()
				a := &App{Provider: fp, SSH: &sshcfg.Store{Dir: t.TempDir()}, Rex: fr}

				err := cmd.run(a)
				if !errors.Is(err, ErrNotManaged) {
					t.Fatalf("err = %v, want ErrNotManaged", err)
				}
				if !strings.Contains(err.Error(), `"theirs"`) {
					t.Errorf("error does not name the sandbox: %v", err)
				}
				if got := fp.sandboxes["sbx_theirs"].State; got != state {
					t.Errorf("state changed from %s to %s", state, got)
				}
				if len(fp.sandboxes) != 1 || fp.createCount != 0 || len(fp.deletedIDs) != 0 || fp.extendedBy != 0 {
					t.Errorf("provider was changed: sandboxes=%d created=%d deleted=%v extended=%v",
						len(fp.sandboxes), fp.createCount, fp.deletedIDs, fp.extendedBy)
				}
				if len(fr.registered) != 0 {
					t.Errorf("registered a Rex host: %v", fr.registered)
				}
			})
		}
	}

	t.Run("status still reads it", func(t *testing.T) {
		fp := newFakeProvider()
		fp.sandboxes["sbx_theirs"] = daytona.SandboxSummary{ID: "sbx_theirs", Name: "theirs", State: daytona.StateStarted}
		a := &App{Provider: fp, SSH: &sshcfg.Store{Dir: t.TempDir()}}
		st, err := a.Status(ctx, "theirs")
		if err != nil || st.Sandbox.ID != "sbx_theirs" || st.SSHReady {
			t.Fatalf("Status = %+v, %v; want the sandbox, not ssh-ready", st, err)
		}
	})
}

// A sandbox that Up or Fork created but could not attach must not stay behind:
// it bills until its lifetime ends, and for an auto-named Up a rerun would add another.
func TestFailedAttachLeavesNothingBehind(t *testing.T) {
	ctx := context.Background()
	failures := []struct {
		name string
		arm  func(fp *fakeProvider, fr *fakeRex)
	}{
		{"rex cannot be installed", func(fp *fakeProvider, _ *fakeRex) { fp.execErr = errors.New("install failed") }},
		{"token cannot be minted", func(fp *fakeProvider, _ *fakeRex) { fp.tokenErr = errors.New("gateway down") }},
		{"rex does not answer over ssh", func(_ *fakeProvider, fr *fakeRex) { fr.statusErr = errors.New("ssh: connection refused") }},
	}
	for _, f := range failures {
		t.Run("up/"+f.name, func(t *testing.T) {
			fp, fr := newFakeProvider(), newFakeRex()
			store := &sshcfg.Store{Dir: t.TempDir()}
			a := &App{Provider: fp, SSH: store, Rex: fr}
			f.arm(fp, fr)

			_, err := a.Up(ctx, UpOptions{}) // auto-named: the case a rerun cannot repair
			if err == nil {
				t.Fatal("Up succeeded although attach failed")
			}
			if !strings.Contains(err.Error(), "deleted") {
				t.Errorf("error does not say the sandbox was deleted: %v", err)
			}
			assertNothingLeft(t, fp, fr, store, 0)
		})
		t.Run("fork/"+f.name, func(t *testing.T) {
			fp, fr := newFakeProvider(), newFakeRex()
			store := &sshcfg.Store{Dir: t.TempDir()}
			a := &App{Provider: fp, SSH: store, Rex: fr}
			if _, err := a.Up(ctx, UpOptions{Name: "src"}); err != nil {
				t.Fatalf("Up: %v", err)
			}
			f.arm(fp, fr)

			if _, err := a.Fork(ctx, ForkOptions{Source: "src", NewName: "branch", CopyMemory: true}); err == nil {
				t.Fatal("Fork succeeded although attach failed")
			}
			if _, ok := fp.sandboxes["sbx_branch"]; ok {
				t.Error("the fork is still there")
			}
			if store.Installed("branch.rbox", "sbx_branch") {
				t.Error("the fork's ssh entry is still there")
			}
			if _, ok := fr.registered["branch.rbox"]; ok {
				t.Error("the fork's Rex host is still there")
			}
			if _, ok := fp.sandboxes["sbx_src"]; !ok || !store.Installed("src.rbox", "sbx_src") {
				t.Error("the source sandbox or its ssh entry was removed")
			}
		})
	}
}

func assertNothingLeft(t *testing.T, fp *fakeProvider, fr *fakeRex, store *sshcfg.Store, wantSandboxes int) {
	t.Helper()
	if len(fp.sandboxes) != wantSandboxes {
		t.Errorf("%d sandboxes left, want %d", len(fp.sandboxes), wantSandboxes)
	}
	if left, _ := os.ReadDir(store.Dir); len(left) != 0 {
		t.Errorf("%d ssh files left, first %q", len(left), left[0].Name())
	}
	if len(fr.registered) != 0 {
		t.Errorf("Rex hosts left: %v", fr.registered)
	}
}

func TestMissingSandboxErrorNamesItAndTheNextStep(t *testing.T) {
	ctx := context.Background()
	a := &App{Provider: newFakeProvider(), SSH: &sshcfg.Store{Dir: t.TempDir()}}
	for name, run := range map[string]func() error{
		"status": func() error { _, err := a.Status(ctx, "nope"); return err },
		"open":   func() error { _, err := a.Open(ctx, OpenOptions{NameOrID: "nope"}); return err },
		"pause":  func() error { return a.Pause(ctx, "nope") },
	} {
		err := run()
		if !errors.Is(err, daytona.ErrNotFound) {
			t.Errorf("%s: err = %v, want ErrNotFound", name, err)
			continue
		}
		for _, want := range []string{`"nope"`, "rbox ls"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error %q does not contain %q", name, err, want)
			}
		}
	}
}

// The picker reads `ls --json`. It connects straight to a sandbox whose ssh_ready is
// true, and an older picker must keep finding the sandbox fields at the top level.
func TestListReportsWhichSandboxesThisMachineCanReach(t *testing.T) {
	ctx := context.Background()
	fp := newFakeProvider()
	a := &App{Provider: fp, SSH: &sshcfg.Store{Dir: t.TempDir()}, Rex: newFakeRex()}
	if _, err := a.Up(ctx, UpOptions{Name: "here"}); err != nil {
		t.Fatalf("Up: %v", err)
	}
	fp.sandboxes["sbx_elsewhere"] = daytona.SandboxSummary{
		ID: "sbx_elsewhere", Name: "elsewhere", State: daytona.StatePaused, Labels: managedLabels("elsewhere.rbox"),
	}

	items, err := a.List(ctx, false)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	raw, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("ls --json is not an array of objects: %v\n%s", err, raw)
	}
	ready := map[string]any{}
	for _, item := range decoded {
		name, _ := item["name"].(string)
		ready[name] = item["ssh_ready"]
		if item["id"] == nil || item["state"] == nil {
			t.Errorf("item %q lost its top-level id or state: %s", name, raw)
		}
	}
	if ready["here"] != true || ready["elsewhere"] != false {
		t.Fatalf("ssh_ready = %v, want here:true elsewhere:false", ready)
	}
}
