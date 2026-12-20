package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/wilbeibi/rex-daytona/internal/daytona"
	"github.com/wilbeibi/rex-daytona/internal/rexctl"
	"github.com/wilbeibi/rex-daytona/internal/sshcfg"
)

type fakeProvider struct {
	sandboxes     map[string]daytona.SandboxSummary
	templateReady bool
	createCount   int
	lastCreate    daytona.CreateSpec
	lastForkMem   *bool
	tokenErr      error
	resolveErr    error
	execErr       error
	deletedIDs    []string
	wokeIDs       []string
	pausedIDs     []string
	extendedBy    time.Duration
}

func newFakeProvider() *fakeProvider {
	return &fakeProvider{sandboxes: map[string]daytona.SandboxSummary{}}
}

// managedLabels are the labels the real client puts on every sandbox it creates or forks.
func managedLabels(rexHost string) map[string]string {
	return map[string]string{daytona.LabelManagedBy: daytona.LabelManagedVal, daytona.LabelRexHost: rexHost}
}

func (f *fakeProvider) Create(_ context.Context, spec daytona.CreateSpec) (daytona.SandboxSummary, error) {
	f.createCount++
	f.lastCreate = spec
	sb := daytona.SandboxSummary{
		ID:             "sbx_" + spec.Name,
		Name:           spec.Name,
		State:          daytona.StateStarted,
		Region:         "us-east",
		RexHost:        spec.RexHost,
		SSHGatewayHost: "ssh.us.daytona.com",
		SSHGatewayPort: 2222,
		TimeoutAt:      time.Now().Add(24 * time.Hour),
		OnTimeout:      "pause",
		Labels:         managedLabels(spec.RexHost),
	}
	f.sandboxes[sb.ID] = sb
	return sb, nil
}

func (f *fakeProvider) Resolve(_ context.Context, nameOrID string) (daytona.SandboxSummary, error) {
	if f.resolveErr != nil {
		return daytona.SandboxSummary{}, f.resolveErr
	}
	if sb, ok := f.sandboxes[nameOrID]; ok {
		return sb, nil
	}
	for _, sb := range f.sandboxes {
		if sb.Name == nameOrID {
			return sb, nil
		}
	}
	return daytona.SandboxSummary{}, daytona.ErrNotFound
}

func (f *fakeProvider) List(_ context.Context, _ daytona.ListOptions) ([]daytona.SandboxSummary, error) {
	out := make([]daytona.SandboxSummary, 0, len(f.sandboxes))
	for _, sb := range f.sandboxes {
		out = append(out, sb)
	}
	return out, nil
}

func (f *fakeProvider) EnsureRunning(_ context.Context, id string) (daytona.SandboxSummary, error) {
	sb, ok := f.sandboxes[id]
	if !ok {
		return daytona.SandboxSummary{}, daytona.ErrNotFound
	}
	switch sb.State {
	case daytona.StateStarted:
		return sb, nil
	case daytona.StatePaused, daytona.StateStopped:
		f.wokeIDs = append(f.wokeIDs, id)
		sb.State = daytona.StateStarted
		f.sandboxes[id] = sb
		return sb, nil
	case daytona.StateError, daytona.StateDestroyed:
		return daytona.SandboxSummary{}, daytona.ErrTerminalState
	default:
		return daytona.SandboxSummary{}, errors.New("unexpected state")
	}
}

func (f *fakeProvider) Pause(_ context.Context, id string) error {
	sb, ok := f.sandboxes[id]
	if !ok {
		return daytona.ErrNotFound
	}
	sb.State = daytona.StatePaused
	f.sandboxes[id] = sb
	f.pausedIDs = append(f.pausedIDs, id)
	return nil
}

func (f *fakeProvider) Extend(_ context.Context, id string, add time.Duration) (daytona.SandboxSummary, error) {
	sb, ok := f.sandboxes[id]
	if !ok {
		return daytona.SandboxSummary{}, daytona.ErrNotFound
	}
	if !sb.State.IsRunning() {
		return daytona.SandboxSummary{}, daytona.ErrNotRunning
	}
	f.extendedBy = add
	sb.TimeoutAt = sb.TimeoutAt.Add(add)
	f.sandboxes[id] = sb
	return sb, nil
}

func (f *fakeProvider) Fork(_ context.Context, srcID, newName, rexHost string, copyMemory bool) (daytona.SandboxSummary, error) {
	if _, ok := f.sandboxes[srcID]; !ok {
		return daytona.SandboxSummary{}, daytona.ErrNotFound
	}
	f.lastForkMem = &copyMemory
	sb := daytona.SandboxSummary{
		ID:             "sbx_" + newName,
		Name:           newName,
		State:          daytona.StateStarted,
		Region:         "us-east",
		RexHost:        rexHost,
		SSHGatewayHost: "ssh.us.daytona.com",
		SSHGatewayPort: 2222,
		Labels:         managedLabels(rexHost),
	}
	f.sandboxes[sb.ID] = sb
	return sb, nil
}

func (f *fakeProvider) Delete(_ context.Context, id string) error {
	if _, ok := f.sandboxes[id]; !ok {
		return daytona.ErrNotFound
	}
	delete(f.sandboxes, id)
	f.deletedIDs = append(f.deletedIDs, id)
	return nil
}

func (f *fakeProvider) Exec(_ context.Context, _, _ string) (string, int, error) {
	if f.execErr != nil {
		return "", 1, f.execErr
	}
	return `{"rex_version":"1.0.1"}`, 0, nil
}

func (f *fakeProvider) CreateSSHToken(_ context.Context, id string, _ time.Duration) (daytona.SSHAccess, error) {
	if f.tokenErr != nil {
		return daytona.SSHAccess{}, f.tokenErr
	}
	sb, ok := f.sandboxes[id]
	if !ok {
		return daytona.SSHAccess{}, daytona.ErrNotFound
	}
	return daytona.SSHAccess{
		SandboxID:   sb.ID,
		GatewayHost: sb.SSHGatewayHost,
		GatewayPort: sb.SSHGatewayPort,
		Token:       "tok_" + sb.ID,
	}, nil
}

func (f *fakeProvider) Preview(_ context.Context, _ string, port int, _ time.Duration, public bool) (daytona.PreviewInfo, error) {
	return daytona.PreviewInfo{Port: port, URL: "https://preview.example", Public: public}, nil
}

func (f *fakeProvider) ImageReady(_ context.Context, name string) (bool, error) {
	return f.templateReady && name == daytona.DefaultTemplateName, nil
}

func (f *fakeProvider) GetImage(_ context.Context, name string) (daytona.ImageInfo, error) {
	if !f.templateReady {
		return daytona.ImageInfo{}, daytona.ErrNotFound
	}
	return daytona.ImageInfo{ID: "img_1", Name: name, Status: "ready"}, nil
}

func (f *fakeProvider) BuildTemplate(_ context.Context, spec daytona.TemplateSpec) (daytona.ImageInfo, error) {
	f.templateReady = true
	return daytona.ImageInfo{ID: "img_1", Name: spec.Name, Status: "ready"}, nil
}

func (f *fakeProvider) Close() error { return nil }

type fakeRex struct {
	registered map[string]string
	removed    []string
	verified   []string
	statusErr  error
}

func newFakeRex() *fakeRex {
	return &fakeRex{registered: map[string]string{}}
}

func (r *fakeRex) RegisterHost(_ context.Context, label, endpoint string) (rexctl.HostRegistration, error) {
	if cur, ok := r.registered[label]; ok && cur == endpoint {
		return rexctl.HostCurrent, nil
	}
	r.registered[label] = endpoint
	return rexctl.HostAdded, nil
}

func (r *fakeRex) RemoveHost(_ context.Context, label string) error {
	delete(r.registered, label)
	r.removed = append(r.removed, label)
	return nil
}

func (r *fakeRex) ServerStatus(_ context.Context, server string) ([]byte, error) {
	if r.statusErr != nil {
		return nil, r.statusErr
	}
	r.verified = append(r.verified, server)
	return []byte(`{"rex_version":"1.0.1"}`), nil
}

func TestUpConvergentStates(t *testing.T) {
	ctx := context.Background()

	t.Run("creates with ready template, then reconnects without creating, then resumes when paused", func(t *testing.T) {
		fp := newFakeProvider()
		fp.templateReady = true
		fr := newFakeRex()
		a := &App{Provider: fp, SSH: &sshcfg.Store{Dir: t.TempDir()}, Rex: fr}

		// 1. New -> created with auto-selected template
		res1, err := a.Up(ctx, UpOptions{Name: "dev1"})
		if err != nil {
			t.Fatalf("Up 1: %v", err)
		}
		if res1.Action != "created" || res1.Template != daytona.DefaultTemplateName {
			t.Fatalf("Up 1 got action=%q template=%q, want created/%s", res1.Action, res1.Template, daytona.DefaultTemplateName)
		}
		if fp.lastCreate.Image != daytona.DefaultTemplateName {
			t.Fatalf("expected CreateSpec.Image=%s, got %q", daytona.DefaultTemplateName, fp.lastCreate.Image)
		}

		// 2. Running -> connected without creating a second sandbox
		res2, err := a.Up(ctx, UpOptions{Name: "dev1"})
		if err != nil {
			t.Fatalf("Up 2: %v", err)
		}
		if res2.Action != "connected" || fp.createCount != 1 {
			t.Fatalf("Up 2 got action=%q createCount=%d, want connected/1", res2.Action, fp.createCount)
		}

		// 3. Paused -> resumed without creating
		_ = a.Pause(ctx, "dev1")
		res3, err := a.Up(ctx, UpOptions{Name: "dev1"})
		if err != nil {
			t.Fatalf("Up 3: %v", err)
		}
		if res3.Action != "resumed" || fp.createCount != 1 || len(fp.wokeIDs) != 1 {
			t.Fatalf("Up 3 got action=%q createCount=%d woke=%v", res3.Action, fp.createCount, fp.wokeIDs)
		}
	})

	t.Run("bootstrap failure deletes newly created sandbox", func(t *testing.T) {
		fp := newFakeProvider()
		fp.execErr = errors.New("install failed")
		a := &App{Provider: fp, SSH: &sshcfg.Store{Dir: t.TempDir()}, Rex: newFakeRex()}

		if _, err := a.Up(ctx, UpOptions{Name: "broken"}); err == nil {
			t.Fatal("expected error from Up when bootstrap fails")
		}
		if len(fp.deletedIDs) != 1 || fp.deletedIDs[0] != "sbx_broken" {
			t.Fatalf("expected rollback delete of sbx_broken, got %v", fp.deletedIDs)
		}
	})
}

func TestUpRejectsMissingSSHIncludeAndResolveErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("missing ssh include fails before Create", func(t *testing.T) {
		fp := newFakeProvider()
		cfgPath := filepath.Join(t.TempDir(), "config")
		_ = os.WriteFile(cfgPath, []byte("Host joi\n"), 0600)
		a := &App{Provider: fp, SSH: &sshcfg.Store{Dir: t.TempDir()}, Rex: newFakeRex(), SSHConfigPath: cfgPath}

		if _, err := a.Up(ctx, UpOptions{Name: "dev1"}); err == nil {
			t.Fatal("expected error when SSHConfigPath is missing Include")
		}
		if fp.createCount != 0 {
			t.Fatalf("Up called Create (%d times) despite missing SSH include", fp.createCount)
		}
	})

	t.Run("non-404 Resolve error aborts Up without Create and Remove without deleting local files", func(t *testing.T) {
		fp := newFakeProvider()
		fp.resolveErr = errors.New("transient 503")
		sshDir := t.TempDir()
		a := &App{Provider: fp, SSH: &sshcfg.Store{Dir: sshDir}, Rex: newFakeRex()}

		if _, err := a.Up(ctx, UpOptions{Name: "dev1"}); err == nil {
			t.Fatal("expected Up to propagate Resolve error")
		}
		if fp.createCount != 0 {
			t.Fatalf("Up must not call Create on Resolve error, got %d", fp.createCount)
		}

		confPath, _ := a.SSH.WriteHost(sshcfg.HostEntry{
			Alias: "daytona-dev1", GatewayHost: "ssh.us.daytona.com", GatewayPort: 2222, SandboxID: "sbx_1", Token: "tok",
		})
		if _, err := a.Remove(ctx, RemoveOptions{NameOrID: "dev1", Yes: true}); err == nil {
			t.Fatal("expected Remove to propagate Resolve error")
		}
		if _, err := os.Stat(confPath); err != nil {
			t.Fatalf("Remove must not delete SSH config on Resolve error: %v", err)
		}
	})
}

func TestExtendNeverWakes(t *testing.T) {
	ctx := context.Background()
	fp := newFakeProvider()
	fp.sandboxes["sbx_p"] = daytona.SandboxSummary{ID: "sbx_p", Name: "p", State: daytona.StatePaused, Labels: managedLabels("daytona-p")}
	fp.sandboxes["sbx_r"] = daytona.SandboxSummary{ID: "sbx_r", Name: "r", State: daytona.StateStarted, TimeoutAt: time.Now().Add(time.Hour), Labels: managedLabels("daytona-r")}
	a := &App{Provider: fp, SSH: &sshcfg.Store{Dir: t.TempDir()}}

	if _, err := a.Extend(ctx, "p", 2*time.Hour); !errors.Is(err, daytona.ErrNotRunning) {
		t.Fatalf("Extend(paused) err = %v, want ErrNotRunning", err)
	}
	if len(fp.wokeIDs) != 0 {
		t.Fatalf("Extend must never wake paused sandbox, woke=%v", fp.wokeIDs)
	}

	if _, err := a.Extend(ctx, "r", 2*time.Hour); err != nil {
		t.Fatalf("Extend(started): %v", err)
	}
	if fp.extendedBy != 2*time.Hour {
		t.Fatalf("extendedBy = %v, want 2h", fp.extendedBy)
	}
}

func TestOpenStateMachine(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		state    daytona.SandboxState
		wantWake bool
		wantErr  error
	}{
		{state: daytona.StateStarted, wantWake: false},
		{state: daytona.StatePaused, wantWake: true},
		{state: daytona.StateStopped, wantWake: true},
		{state: daytona.StateError, wantErr: daytona.ErrTerminalState},
		{state: daytona.StateDestroyed, wantErr: daytona.ErrTerminalState},
	}

	for _, tc := range cases {
		t.Run(string(tc.state), func(t *testing.T) {
			fp := newFakeProvider()
			fp.sandboxes["sbx_1"] = daytona.SandboxSummary{
				ID:             "sbx_1",
				Name:           "box1",
				State:          tc.state,
				RexHost:        "daytona-box1",
				SSHGatewayHost: "ssh.us.daytona.com",
				SSHGatewayPort: 2222,
				Labels:         managedLabels("daytona-box1"),
			}
			fr := newFakeRex()
			a := &App{Provider: fp, SSH: &sshcfg.Store{Dir: t.TempDir()}, Rex: fr}

			_, err := a.Open(ctx, OpenOptions{NameOrID: "box1"})
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Open(%s) err = %v, want %v", tc.state, err, tc.wantErr)
				}
				if len(fr.registered) != 0 {
					t.Fatalf("should not register Rex host on terminal state")
				}
				return
			}
			if err != nil {
				t.Fatalf("Open(%s): %v", tc.state, err)
			}
			gotWake := len(fp.wokeIDs) > 0
			if gotWake != tc.wantWake {
				t.Fatalf("woke = %v, want %v", gotWake, tc.wantWake)
			}
		})
	}
}

func TestRemoveDryRunRequiresYesAndConvergesOn404(t *testing.T) {
	ctx := context.Background()
	fp := newFakeProvider()
	fr := newFakeRex()
	sshDir := t.TempDir()
	a := &App{Provider: fp, SSH: &sshcfg.Store{Dir: sshDir}, Rex: fr}

	if _, err := a.Up(ctx, UpOptions{Name: "src"}); err != nil {
		t.Fatalf("Up: %v", err)
	}

	// Dry-run (Yes: false) must delete nothing.
	dry, err := a.Remove(ctx, RemoveOptions{NameOrID: "src", Yes: false})
	if err != nil {
		t.Fatalf("Remove dry-run: %v", err)
	}
	if !dry.DryRun {
		t.Fatal("expected DryRun=true when Yes=false")
	}
	if len(fp.deletedIDs) != 0 {
		t.Fatalf("dry-run deleted sandbox: %v", fp.deletedIDs)
	}
	if _, err := os.Stat(filepath.Join(sshDir, "src.rbox.conf")); err != nil {
		t.Fatalf("dry-run removed SSH config: %v", err)
	}

	// Fork & then remove with Yes: true after 404 still cleans SSH + Rex host.
	res, err := a.Fork(ctx, ForkOptions{Source: "src", NewName: "branch1", CopyMemory: true})
	if err != nil {
		t.Fatalf("Fork: %v", err)
	}
	if fp.lastForkMem == nil || !*fp.lastForkMem || res.Host != "branch1.rbox" {
		t.Fatalf("unexpected fork result: %+v", res)
	}
	delete(fp.sandboxes, "sbx_branch1")
	if _, err := a.Remove(ctx, RemoveOptions{NameOrID: "branch1", Yes: true}); err != nil {
		t.Fatalf("Remove 404 sandbox: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sshDir, "branch1.rbox.conf")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected SSH config removed on 404 convergence, err=%v", err)
	}
	if _, stillReg := fr.registered["branch1.rbox"]; stillReg {
		t.Fatal("expected Rex host removed on 404 convergence")
	}
}

func TestForkRollsBackOnBootstrapFailureAndUsesClock(t *testing.T) {
	ctx := context.Background()
	fp := newFakeProvider()
	fixed := time.Unix(1700012345, 0)
	a := &App{
		Provider: fp,
		SSH:      &sshcfg.Store{Dir: t.TempDir()},
		Clock:    func() time.Time { return fixed },
	}

	res, err := a.Up(ctx, UpOptions{})
	if err != nil {
		t.Fatalf("Up(auto-name): %v", err)
	}
	if !regexp.MustCompile(`^[a-z]+-[a-z]+$`).MatchString(res.Sandbox.Name) || res.Host != res.Sandbox.Name+".rbox" {
		t.Fatalf("auto-name = %q on %q, want two words on <name>.rbox", res.Sandbox.Name, res.Host)
	}

	fp.execErr = errors.New("bootstrap failed")
	if _, err := a.Fork(ctx, ForkOptions{Source: res.Sandbox.Name, NewName: "badfork", CopyMemory: true}); err == nil {
		t.Fatal("expected Fork error when bootstrap fails")
	}
	if len(fp.deletedIDs) != 1 || fp.deletedIDs[0] != "sbx_badfork" {
		t.Fatalf("expected Fork rollback delete of sbx_badfork, got %v", fp.deletedIDs)
	}
}

// Daytona does not keep sandbox names unique, and the ssh entry and the Rex host are
// keyed by name. A fork onto a name in use would repoint that sandbox's entry at the
// fork, and a fork that then failed to attach would remove the entry. Fork must refuse
// before it asks Daytona for anything.
func TestForkRefusesANameThatIsInUse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		labels func(alias string) map[string]string
	}{
		{"a sandbox rex-daytona created", managedLabels},
		{"a sandbox it did not create", func(string) map[string]string { return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			fp, fr := newFakeProvider(), newFakeRex()
			sshDir := t.TempDir()
			a := &App{Provider: fp, SSH: &sshcfg.Store{Dir: sshDir}, Rex: fr}

			if _, err := a.Up(ctx, UpOptions{Name: "src"}); err != nil {
				t.Fatalf("Up(src): %v", err)
			}
			taken := daytona.SandboxSummary{
				ID: "sbx_original", Name: "taken", State: daytona.StateStarted,
				Labels: tc.labels("daytona-taken"),
			}
			fp.sandboxes[taken.ID] = taken
			entry := filepath.Join(sshDir, "daytona-taken.conf")
			if err := os.WriteFile(entry, []byte("# entry of sbx_original\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			fr.registered["daytona-taken"] = "ssh://daytona-taken"

			_, err := a.Fork(ctx, ForkOptions{Source: "src", NewName: "taken", CopyMemory: true})
			if err == nil || !strings.Contains(err.Error(), `"taken"`) {
				t.Fatalf("Fork onto a name in use: err = %v, want an error naming it", err)
			}
			if fp.lastForkMem != nil {
				t.Error("Fork asked Daytona to fork before refusing")
			}
			if _, ok := fp.sandboxes[taken.ID]; !ok || len(fp.deletedIDs) != 0 {
				t.Errorf("the sandbox that holds the name was deleted: deleted=%v", fp.deletedIDs)
			}
			if got, err := os.ReadFile(entry); err != nil || string(got) != "# entry of sbx_original\n" {
				t.Errorf("its ssh entry changed: %q, err=%v", got, err)
			}
			if fr.registered["daytona-taken"] != "ssh://daytona-taken" || len(fr.removed) != 0 {
				t.Errorf("its Rex host changed: registered=%v removed=%v", fr.registered, fr.removed)
			}
		})
	}
}

// Daytona lists a deleted sandbox as destroying for some seconds after rm (seen live,
// 2026-12-19). Its name is free again: `rm NAME` followed by `fork SRC NAME` must work.
func TestForkReusesTheNameOfADeletedSandbox(t *testing.T) {
	for _, state := range []daytona.SandboxState{daytona.StateDestroying, daytona.StateDestroyed} {
		ctx := context.Background()
		fp := newFakeProvider()
		a := &App{Provider: fp, SSH: &sshcfg.Store{Dir: t.TempDir()}}
		if _, err := a.Up(ctx, UpOptions{Name: "src"}); err != nil {
			t.Fatalf("Up(src): %v", err)
		}
		fp.sandboxes["sbx_gone"] = daytona.SandboxSummary{ID: "sbx_gone", Name: "again", State: state, Labels: managedLabels("daytona-again")}

		res, err := a.Fork(ctx, ForkOptions{Source: "src", NewName: "again", CopyMemory: true})
		if err != nil {
			t.Fatalf("holder %s: Fork: %v", state, err)
		}
		if res.Sandbox.ID != "sbx_again" || res.Host != "again.rbox" {
			t.Errorf("holder %s: fork = %s on %s, want sbx_again on again.rbox", state, res.Sandbox.ID, res.Host)
		}
	}
}
