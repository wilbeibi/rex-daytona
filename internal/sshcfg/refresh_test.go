package sshcfg

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testAlias   = "dev1.rbox"
	testSandbox = "sbx_abc123"
)

func entryWith(token string, expires time.Time) HostEntry {
	return HostEntry{
		Alias:       testAlias,
		GatewayHost: "ssh.us.daytona.com",
		GatewayPort: 2222,
		SandboxID:   testSandbox,
		Token:       token,
		ExpiresAt:   expires,
	}
}

// storedToken returns the token ssh would send for alias, or "" when there is no auth file.
func storedToken(t *testing.T, s *Store, alias string) string {
	t.Helper()
	path, err := s.AuthPathFor(alias)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(raw), "#")       // header comment
	_, rest, ok2 := strings.Cut(rest, testSandbox+"#") // User "<id>#<token>"
	token, _, ok3 := strings.Cut(rest, "\"")
	if !ok || !ok2 || !ok3 {
		return "unparsed"
	}
	return token
}

// The transition table of the token file. Refresh is its only writer after WriteHost.
// Oracle: the Refresh doc comment, which restates the rule the earlier rexdt design
// ran live: renew under RefreshMargin, keep a still-valid token when the mint fails,
// and never let a value that could break ssh's parser reach the file.
func TestRefreshTokenTable(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	fresh := entryWith("tok_new", now.Add(TokenTTL))
	errAPI := errors.New("daytona unreachable")

	cases := []struct {
		name      string
		stored    *HostEntry // nil: no auth file
		mint      HostEntry
		mintErr   error
		wantMint  bool
		wantErr   bool
		wantToken string
	}{
		{name: "no token yet", mint: fresh, wantMint: true, wantToken: "tok_new"},
		{name: "plenty of life left", stored: ptr(entryWith("tok_old", now.Add(10*time.Minute))), mint: fresh, wantMint: false, wantToken: "tok_old"},
		{name: "just over the margin", stored: ptr(entryWith("tok_old", now.Add(RefreshMargin+time.Second))), mint: fresh, wantMint: false, wantToken: "tok_old"},
		{name: "at the margin", stored: ptr(entryWith("tok_old", now.Add(RefreshMargin))), mint: fresh, wantMint: true, wantToken: "tok_new"},
		{name: "expired", stored: ptr(entryWith("tok_old", now.Add(-time.Hour))), mint: fresh, wantMint: true, wantToken: "tok_new"},
		{name: "expiry unknown", stored: ptr(entryWith("tok_old", time.Time{})), mint: fresh, wantMint: true, wantToken: "tok_new"},
		{name: "token of an earlier sandbox with this name", stored: ptr(HostEntry{
			Alias: testAlias, GatewayHost: "ssh.us.daytona.com", GatewayPort: 2222,
			SandboxID: "sbx_earlier", Token: "tok_old", ExpiresAt: now.Add(10 * time.Minute),
		}), mint: fresh, wantMint: true, wantToken: "tok_new"},
		{name: "mint fails, token still valid", stored: ptr(entryWith("tok_old", now.Add(time.Minute))), mintErr: errAPI, wantMint: true, wantToken: "tok_old"},
		{name: "mint fails, token expired", stored: ptr(entryWith("tok_old", now.Add(-time.Second))), mintErr: errAPI, wantMint: true, wantErr: true, wantToken: "tok_old"},
		{name: "mint fails, no token", mintErr: errAPI, wantMint: true, wantErr: true, wantToken: ""},
		{name: "mint answers for another sandbox", stored: ptr(entryWith("tok_old", now.Add(-time.Second))), mint: HostEntry{
			GatewayHost: "ssh.us.daytona.com", GatewayPort: 2222, SandboxID: "sbx_other", Token: "tok_new", ExpiresAt: now.Add(TokenTTL),
		}, wantMint: true, wantErr: true, wantToken: "tok_old"},
		{name: "minted token would break the ssh parser", stored: ptr(entryWith("tok_old", now.Add(-time.Second))),
			mint: entryWith("tok\"\nProxyCommand evil", now.Add(TokenTTL)), wantMint: true, wantErr: true, wantToken: "tok_old"},
		{name: "minted gateway would break the ssh parser", mint: HostEntry{
			GatewayHost: "ssh.us.daytona.com\nProxyCommand evil", GatewayPort: 2222, SandboxID: testSandbox, Token: "tok_new", ExpiresAt: now.Add(TokenTTL),
		}, wantMint: true, wantErr: true, wantToken: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &Store{Dir: t.TempDir()}
			if tc.stored != nil {
				if err := s.writeAuth(*tc.stored); err != nil {
					t.Fatalf("seed token: %v", err)
				}
			}
			minted := false
			err := s.Refresh(testAlias, testSandbox, now, func() (HostEntry, error) {
				minted = true
				return tc.mint, tc.mintErr
			})
			if minted != tc.wantMint {
				t.Errorf("minted = %v, want %v", minted, tc.wantMint)
			}
			if (err != nil) != tc.wantErr {
				t.Errorf("Refresh error = %v, want error %v", err, tc.wantErr)
			}
			if got := storedToken(t, s, testAlias); got != tc.wantToken {
				t.Errorf("stored token = %q, want %q", got, tc.wantToken)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// Rex starts several ssh processes for one call. With a stale token they must not
// each mint one.
func TestRefreshSharesOneMintBetweenConcurrentRuns(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := &Store{Dir: t.TempDir()}
	var mints atomic.Int32
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < cap(errs); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- s.Refresh(testAlias, testSandbox, now, func() (HostEntry, error) {
				mints.Add(1)
				time.Sleep(20 * time.Millisecond) // a mint is a network call; give the others time to arrive
				return entryWith("tok_new", now.Add(TokenTTL)), nil
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("Refresh: %v", err)
		}
	}
	if got := mints.Load(); got != 1 {
		t.Fatalf("%d concurrent Refresh calls minted %d tokens, want 1", cap(errs), got)
	}
}

// The real boundary: OpenSSH itself must read the gateway and the token through the
// entry, run the refresh only for this alias, and fall back to a name that says what
// to do when the refresh fails. A fake refresh command stands in for rex-daytona.
func TestSSHResolvesHostThroughRefresh(t *testing.T) {
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("ssh is not installed")
	}
	sshG := func(t *testing.T, conf, host string) map[string]string {
		t.Helper()
		out, err := exec.Command(ssh, "-G", "-F", conf, host).CombinedOutput()
		if err != nil {
			t.Fatalf("ssh -G %s: %v\n%s", host, err, out)
		}
		got := map[string]string{}
		for _, line := range strings.Split(string(out), "\n") {
			if k, v, ok := strings.Cut(line, " "); ok {
				got[k] = v
			}
		}
		return got
	}

	for _, tc := range []struct {
		name         string
		refreshExit  int
		wantHostname string
		wantUser     string
	}{
		{name: "refresh succeeds", refreshExit: 0, wantHostname: "ssh.us.daytona.com", wantUser: testSandbox + "#tok_secret"},
		{name: "refresh fails", refreshExit: 1, wantHostname: "run-rbox-dev1.invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			calls := filepath.Join(root, "calls")
			refresh := filepath.Join(root, "fake-rex-daytona")
			script := fmt.Sprintf("#!/bin/sh\necho \"$@\" >> %s\nexit %d\n", calls, tc.refreshExit)
			if err := os.WriteFile(refresh, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			s := &Store{Dir: filepath.Join(root, ManagedDirName), RefreshBin: refresh}
			conf, err := s.WriteHost(entryWith("tok_secret", time.Now().Add(TokenTTL)))
			if err != nil {
				t.Fatalf("WriteHost: %v", err)
			}
			if !s.Installed(testAlias, testSandbox) || s.Installed(testAlias, "sbx_other") {
				t.Errorf("Installed must be true for %s and false for another sandbox", testSandbox)
			}

			// The form Rex passes is an ssh:// URI; ssh matches the entry on its host part.
			for _, dest := range []string{testAlias, "ssh://" + testAlias} {
				got := sshG(t, conf, dest)
				if got["hostname"] != tc.wantHostname {
					t.Errorf("ssh -G %s: hostname = %q, want %q", dest, got["hostname"], tc.wantHostname)
				}
				if tc.wantUser != "" && got["user"] != tc.wantUser {
					t.Errorf("ssh -G %s: user = %q, want %q", dest, got["user"], tc.wantUser)
				}
				if tc.wantUser == "" && strings.Contains(got["user"], "tok_secret") {
					t.Errorf("ssh -G %s: used the token although the refresh failed", dest)
				}
				if got["port"] != "2222" && tc.wantUser != "" {
					t.Errorf("ssh -G %s: port = %q, want 2222", dest, got["port"])
				}
			}
			if other := sshG(t, conf, "some-other-host"); other["hostname"] != "some-other-host" {
				t.Errorf("entry changed an unrelated host: hostname = %q", other["hostname"])
			}

			raw, err := os.ReadFile(calls)
			if err != nil {
				t.Fatalf("the refresh command never ran: %v", err)
			}
			auth, _ := s.AuthPathFor(testAlias)
			want := fmt.Sprintf("ssh-refresh %s %s", auth, testSandbox)
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			if len(lines) != 2 {
				t.Errorf("refresh ran %d times for 2 connections to the alias and 1 to another host, want 2", len(lines))
			}
			for _, line := range lines {
				if line != want {
					t.Errorf("refresh ran with %q, want %q", line, want)
				}
			}
		})
	}
}

func TestWriteHostRefusesPathsSSHCouldMisread(t *testing.T) {
	entry := entryWith("tok", time.Now().Add(TokenTTL))
	for _, tc := range []struct {
		name  string
		store Store
	}{
		{name: "space in the refresh binary path", store: Store{Dir: t.TempDir(), RefreshBin: "/Applications/My Tools/rex-daytona"}},
		{name: "quote in the refresh binary path", store: Store{Dir: t.TempDir(), RefreshBin: `/opt/rex"daytona`}},
		{name: "relative refresh binary path", store: Store{Dir: t.TempDir(), RefreshBin: "bin/rex-daytona"}},
		{name: "space in the config directory", store: Store{Dir: filepath.Join(t.TempDir(), "my ssh"), RefreshBin: "/usr/local/bin/rex-daytona"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.store.WriteHost(entry); err == nil {
				t.Fatal("WriteHost accepted a path that ssh or the shell could split")
			}
			if conf, _ := tc.store.PathFor(entry.Alias); fileExists(conf) {
				t.Fatal("WriteHost left an ssh entry behind after refusing")
			}
		})
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// An entry that names a binary which has since moved cannot renew its token. It
// must not count as installed, or `rbox NAME` would skip rewriting it.
func TestInstalledRequiresTheCurrentBinary(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ManagedDirName)
	old := &Store{Dir: dir, RefreshBin: "/opt/old/rex-daytona"}
	if _, err := old.WriteHost(entryWith("tok", time.Now().Add(TokenTTL))); err != nil {
		t.Fatal(err)
	}
	if !old.Installed(testAlias, testSandbox) {
		t.Fatal("entry is not installed for the binary that wrote it")
	}
	moved := &Store{Dir: dir, RefreshBin: "/opt/new/rex-daytona"}
	if moved.Installed(testAlias, testSandbox) {
		t.Error("entry naming /opt/old counts as installed for /opt/new")
	}
}
