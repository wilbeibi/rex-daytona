//go:build live

package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wilbeibi/rex-daytona/internal/daytona"
	"github.com/wilbeibi/rex-daytona/internal/rexctl"
	"github.com/wilbeibi/rex-daytona/internal/sshcfg"
)

func runRexWithHome(ctx context.Context, rexBin, tmpHome string, args ...string) (string, error) {
	// OpenSSH on macOS reads getpwuid()->pw_dir rather than $HOME for ~/.ssh/config.
	// Prepend a tiny ssh wrapper in tmpHome/bin so stock `rex -S ssh://...` uses
	// tmpHome/.ssh/config without touching the user's real ~/.ssh/config.
	binDir := filepath.Join(tmpHome, "bin")
	if err := os.MkdirAll(binDir, 0700); err != nil {
		return "", err
	}
	sshWrapper := filepath.Join(binDir, "ssh")
	wrapperScript := fmt.Sprintf("#!/bin/sh\nexec /usr/bin/ssh -F %q \"$@\"\n", filepath.Join(tmpHome, ".ssh", "config"))
	if err := os.WriteFile(sshWrapper, []byte(wrapperScript), 0700); err != nil {
		return "", err
	}

	// Never let this test start a local Rex server: it would outlive the test run.
	cmd := exec.CommandContext(ctx, rexBin, append([]string{"--autostart=false"}, args...)...)
	env := make([]string, 0, len(os.Environ())+2)
	origPath := os.Getenv("PATH")
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "PATH=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "HOME="+tmpHome, "PATH="+binDir+":"+origPath)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// runSSH runs plain OpenSSH against the temporary ssh config, the way a user would
// type `ssh daytona-NAME`. Nothing from rex-daytona runs first, except what the ssh
// entry itself makes ssh run.
func runSSH(ctx context.Context, tmpHome, alias string, remote ...string) (string, error) {
	args := append([]string{"-F", filepath.Join(tmpHome, ".ssh", "config"), "-o", "BatchMode=yes", alias}, remote...)
	out, err := exec.CommandContext(ctx, "/usr/bin/ssh", args...).CombinedOutput()
	return string(out), err
}

func TestLiveEndToEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	rexBin, err := rexctl.ResolveBinary()
	if err != nil {
		t.Fatalf("ResolveBinary: %v", err)
	}

	client, err := daytona.NewClient()
	if err != nil {
		t.Fatalf("daytona.NewClient: %v", err)
	}
	// Not a defer: deferred calls run before t.Cleanup, and the cleanup that deletes
	// the sandboxes needs this client. Cleanups run last-registered first.
	t.Cleanup(func() { _ = client.Close() })

	tmpHome := t.TempDir()
	sshDir := filepath.Join(tmpHome, ".ssh", sshcfg.ManagedDirName)
	sshCfgPath := filepath.Join(tmpHome, ".ssh", "config")
	knownHosts := filepath.Join(tmpHome, ".ssh", "known_hosts")

	// ssh renews tokens by running the real CLI, so the entries must name a real build
	// of it: under `go test` the running executable is the test binary.
	cliBin := filepath.Join(tmpHome, "bin", "rex-daytona")
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", cliBin, "../../cmd/rex-daytona").CombinedOutput(); err != nil {
		t.Fatalf("build rex-daytona: %v\n%s", err, out)
	}
	store := &sshcfg.Store{Dir: sshDir, RefreshBin: cliBin}

	a := &App{
		Provider:      client,
		SSH:           store,
		SSHConfigPath: sshCfgPath,
		KnownHosts:    knownHosts,
	}

	changed, err := a.InitSSH()
	if err != nil {
		t.Fatalf("InitSSH: %v", err)
	}
	if !changed {
		t.Fatalf("expected InitSSH to create %s", sshCfgPath)
	}
	// ssh resolves the relative Include that InitSSH writes against the real ~/.ssh,
	// whatever -F says, so this test config also includes its own directory by full path.
	initCfg, err := os.ReadFile(sshCfgPath)
	if err != nil {
		t.Fatalf("read ssh config: %v", err)
	}
	if err := os.WriteFile(sshCfgPath, []byte("Include "+sshDir+"/*.conf\n"+string(initCfg)), 0600); err != nil {
		t.Fatalf("write ssh config: %v", err)
	}

	suffix := fmt.Sprintf("%d", time.Now().Unix()%100000)
	name := "rex-e2e-" + suffix
	forkName := name + "-fork"

	// A sandbox this test leaves behind bills until its lifetime ends, so a cleanup
	// that fails must say so. One run on 2026-12-19 failed mid-test and left its
	// sandbox running while this cleanup discarded the error.
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer ccancel()
		for _, n := range []string{forkName, name} {
			if _, err := a.Remove(cctx, RemoveOptions{NameOrID: n, KeepHost: true, Yes: true}); err != nil {
				t.Errorf("cleanup: sandbox %s may still be running (%v); delete it with: rex-daytona rm %s --yes", n, err, n)
			}
		}
	})

	// 1. Up: create persistent sandbox + bootstrap Rex + write SSH config.
	t.Logf("1. Up(%s)...", name)
	upRes, err := a.Up(ctx, UpOptions{
		Name:       name,
		Timeout:    20 * time.Minute,
		NoRegister: true,
	})
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	t.Logf("   created id=%s endpoint=%s", upRes.Sandbox.ID, upRes.Endpoint)
	// No idle limit unless asked: Daytona's would pause a job left running alone.
	created, err := client.Resolve(ctx, name)
	if err != nil {
		t.Fatalf("Resolve after Up: %v", err)
	}
	if !created.IdleTimeoutAt.IsZero() || created.OnIdleTimeout != "" || !created.WakeOnRequest || created.TimeoutAt.IsZero() {
		t.Fatalf("policy after Up: idle_at=%v on_idle=%q wake=%v timeout_at=%v; want no idle limit, wake on request, a lifetime",
			created.IdleTimeoutAt, created.OnIdleTimeout, created.WakeOnRequest, created.TimeoutAt)
	}

	// 2. Verify stock `rex -S ssh://daytona-<name> server status --json`.
	t.Logf("2. Verifying stock rex -S %s server status --json...", upRes.Endpoint)
	out, err := runRexWithHome(ctx, rexBin, tmpHome, "-S", upRes.Endpoint, "server", "status", "--json")
	if err != nil {
		t.Fatalf("rex server status failed: %v\nout:\n%s", err, out)
	}
	if !strings.Contains(out, `"rex_version"`) {
		t.Fatalf("unexpected rex server status output:\n%s", out)
	}

	// 3. Real Rex session: new -> run -> capture.
	t.Log("3. Testing real Rex session (new / run / capture)...")
	if out, err := runRexWithHome(ctx, rexBin, tmpHome, "-S", upRes.Endpoint, "new", "smoke"); err != nil {
		t.Fatalf("rex new: %v\n%s", err, out)
	}
	if out, err := runRexWithHome(ctx, rexBin, tmpHome, "-S", upRes.Endpoint, "send", "-s", "smoke", "echo REX_DAYTONA_OK > /tmp/ok && cat /tmp/ok\n"); err != nil {
		t.Fatalf("rex send: %v\n%s", err, out)
	}
	var captured string
	for i := 0; i < 10; i++ {
		captured, err = runRexWithHome(ctx, rexBin, tmpHome, "-S", upRes.Endpoint, "capture", "-s", "smoke")
		if err == nil && strings.Contains(captured, "REX_DAYTONA_OK") {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !strings.Contains(captured, "REX_DAYTONA_OK") {
		// Verify file via Exec as diagnostic and fail.
		t.Fatalf("rex capture did not contain REX_DAYTONA_OK; err=%v output:\n%s", err, captured)
	}

	// 3b. The ssh entry keeps working when its token is dead: ssh renews it by itself.
	t.Log("3b. Planting an expired, invalid token; plain ssh must renew it and connect...")
	alias := upRes.Host
	plantDeadToken := func() {
		t.Helper()
		if _, err := store.WriteHost(sshcfg.HostEntry{
			Alias:       alias,
			GatewayHost: created.SSHGatewayHost,
			GatewayPort: created.SSHGatewayPort,
			SandboxID:   created.ID,
			Token:       "not-a-real-token",
			ExpiresAt:   time.Now().Add(-time.Hour),
			KnownHosts:  knownHosts,
		}); err != nil {
			t.Fatalf("plant dead token: %v", err)
		}
	}
	plantDeadToken()
	if out, err := runSSH(ctx, tmpHome, alias, "cat", "/tmp/ok"); err != nil || !strings.Contains(out, "REX_DAYTONA_OK") {
		t.Fatalf("ssh with a dead token did not renew it and connect: %v\n%s", err, out)
	}
	if !store.Fresh(alias, created.ID, time.Now()) {
		t.Fatal("the token file is still stale after ssh connected")
	}

	// 3c. The next morning: the sandbox is paused and the stored token is long dead.
	// One plain ssh must mint a token for the paused sandbox and wake it; nothing
	// from rex-daytona runs first.
	t.Log("3c. Pausing and planting a dead token; one plain ssh must renew, wake and connect...")
	if err := a.Pause(ctx, name); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if sb, err := client.Resolve(ctx, name); err != nil || sb.State != daytona.StatePaused {
		t.Fatalf("state after Pause = %q (%v), want paused", sb.State, err)
	}
	plantDeadToken()
	wakeStart := time.Now()
	if out, err := runSSH(ctx, tmpHome, alias, "cat", "/tmp/ok"); err != nil || !strings.Contains(out, "REX_DAYTONA_OK") {
		t.Fatalf("ssh to a paused sandbox with a dead token: %v\n%s", err, out)
	}
	t.Logf("   ssh renewed the token, woke it and connected in %s", time.Since(wakeStart).Round(10*time.Millisecond))
	// ssh ran a command in it, so it is awake. Daytona's status can trail that by a
	// moment (it said "creating" once, 2026-12-19), so only "still paused" is a failure.
	woke, err := client.Resolve(ctx, name)
	if err != nil || woke.State == daytona.StatePaused || woke.State == daytona.StateStopped {
		t.Fatalf("state after ssh = %q (%v), want it awake", woke.State, err)
	}
	t.Logf("   Daytona reports it %s", woke.State)
	if lsOut, err := runRexWithHome(ctx, rexBin, tmpHome, "-S", upRes.Endpoint, "ls"); err != nil || !strings.Contains(lsOut, "smoke") {
		t.Fatalf("rex session did not survive pause and wake-on-connect: %v\n%s", err, lsOut)
	}

	// 4. Pause -> Resume persistence.
	t.Log("4. Testing Pause -> Resume persistence...")
	if err := a.Pause(ctx, name); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	sbPaused, err := client.Resolve(ctx, name)
	if err != nil {
		t.Fatalf("Resolve after pause: %v", err)
	}
	if sbPaused.State != daytona.StatePaused {
		t.Fatalf("state after Pause = %q, want paused", sbPaused.State)
	}

	if _, err := a.Open(ctx, OpenOptions{NameOrID: name, NoRegister: true}); err != nil {
		t.Fatalf("Open (resume): %v", err)
	}
	lsOut, err := runRexWithHome(ctx, rexBin, tmpHome, "-S", upRes.Endpoint, "ls")
	if err != nil {
		t.Fatalf("rex ls after resume: %v\n%s", err, lsOut)
	}
	if !strings.Contains(lsOut, "smoke") {
		t.Fatalf("expected smoke session to survive pause/resume, got:\n%s", lsOut)
	}
	okOut, code, err := client.Exec(ctx, upRes.Sandbox.ID, "cat /tmp/ok")
	if err != nil || code != 0 || !strings.Contains(okOut, "REX_DAYTONA_OK") {
		t.Fatalf("/tmp/ok after resume: err=%v code=%d out=%q", err, code, okOut)
	}

	// 5. Fork with memory & verify isolation.
	t.Logf("5. Testing Fork(%s -> %s)...", name, forkName)
	forkRes, err := a.Fork(ctx, ForkOptions{
		Source:     name,
		NewName:    forkName,
		CopyMemory: true,
		NoRegister: true,
	})
	if err != nil {
		t.Fatalf("Fork: %v", err)
	}
	if out, err := runRexWithHome(ctx, rexBin, tmpHome, "-S", forkRes.Endpoint, "server", "status", "--json"); err != nil {
		t.Fatalf("fork rex server status: %v\n%s", err, out)
	}
	forkOk, code, err := client.Exec(ctx, forkRes.Sandbox.ID, "cat /tmp/ok && echo FORK_ONLY > /tmp/fork-only")
	if err != nil || code != 0 || !strings.Contains(forkOk, "REX_DAYTONA_OK") {
		t.Fatalf("fork /tmp/ok check: err=%v code=%d out=%q", err, code, forkOk)
	}
	_, srcCode, _ := client.Exec(ctx, upRes.Sandbox.ID, "test -f /tmp/fork-only")
	if srcCode == 0 {
		t.Fatal("mutation in fork leaked into source sandbox")
	}
	// A fork carries none of its source's labels; without ours, `ls` hides it and
	// every command that changes a sandbox refuses it.
	managed, err := a.List(ctx, false)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	listed := map[string]ListItem{}
	for _, it := range managed {
		listed[it.Name] = it
	}
	for _, n := range []string{name, forkName} {
		if it, ok := listed[n]; !ok || !it.SSHReady {
			t.Fatalf("`ls` entry for %s: listed=%v ssh_ready=%v, want both true", n, ok, it.SSHReady)
		}
	}
	if got := listed[forkName].RexHost; got != forkRes.Host {
		t.Fatalf("fork's rex-host label = %q, want %q", got, forkRes.Host)
	}

	// 6. Preview URL.
	t.Log("6. Testing Preview URL...")
	prev, err := a.Preview(ctx, name, 8080, 10*time.Minute, false)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if !strings.HasPrefix(prev.URL, "https://") {
		t.Fatalf("unexpected preview URL: %q", prev.URL)
	}
	t.Logf("   preview URL ok (len=%d)", len(prev.URL))

	// 7. Cleanup & leak check.
	t.Log("7. Cleaning up sandboxes and checking for leaks...")
	if _, err := a.Remove(ctx, RemoveOptions{NameOrID: forkName, KeepHost: true, Yes: true}); err != nil {
		t.Fatalf("Remove fork: %v", err)
	}
	if _, err := a.Remove(ctx, RemoveOptions{NameOrID: name, KeepHost: true, Yes: true}); err != nil {
		t.Fatalf("Remove source: %v", err)
	}
	if _, err := os.Stat(upRes.SSHFile); !os.IsNotExist(err) {
		t.Fatalf("expected source SSH file removed, err=%v", err)
	}
	if _, err := os.Stat(forkRes.SSHFile); !os.IsNotExist(err) {
		t.Fatalf("expected fork SSH file removed, err=%v", err)
	}
	if left, _ := os.ReadDir(sshDir); len(left) != 0 {
		t.Fatalf("rm left %d files in %s, first %q", len(left), sshDir, left[0].Name())
	}

	// Read each sandbox by ID. List reads Daytona's search index, which still showed a
	// deleted sandbox as started for some seconds after rm (seen live, 2026-12-19).
	for _, id := range []string{upRes.Sandbox.ID, forkRes.Sandbox.ID} {
		sb, err := client.Resolve(ctx, id)
		if errors.Is(err, daytona.ErrNotFound) {
			continue
		}
		if err != nil {
			t.Fatalf("leak check for %s: %v", id, err)
		}
		if !sb.State.IsGone() {
			t.Fatalf("leaked sandbox %s (%s) is %s", sb.Name, id, sb.State)
		}
	}
}
