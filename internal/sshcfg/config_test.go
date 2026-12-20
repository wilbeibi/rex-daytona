package sshcfg

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAliasForAndManagedChecks(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "dev1", want: "dev1.rbox"},
		{in: "dev1.rbox", want: "dev1.rbox"},
		// Releases before `box` named hosts daytona-<name>; such a sandbox keeps its alias.
		{in: "daytona-dev1", want: "daytona-dev1"},
		{in: "feat.auth_2", want: "feat.auth_2.rbox"},
		{in: strings.Repeat("a", 58), want: strings.Repeat("a", 58) + ".rbox"}, // 63 chars
		{in: strings.Repeat("a", 59), wantErr: true},                           // 64 chars
		{in: "bad name", wantErr: true},
		{in: "../escape", wantErr: true},
		{in: "bad\ninject", wantErr: true},
	}
	for _, tc := range cases {
		got, err := AliasFor(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("AliasFor(%q): got %q, want error", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("AliasFor(%q): unexpected err: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("AliasFor(%q): got %q, want %q", tc.in, got, tc.want)
		}
		if !IsManagedAlias(got) {
			t.Errorf("IsManagedAlias(%q) = false, want true", got)
		}
		if !IsManagedEndpoint(EndpointFor(got)) {
			t.Errorf("IsManagedEndpoint(%q) = false, want true", EndpointFor(got))
		}
	}

	if IsManagedAlias("prod") || IsManagedAlias(".rbox") || IsManagedAlias("daytona-") || IsManagedAlias("-bad") {
		t.Fatal("IsManagedAlias accepted unmanaged or invalid alias")
	}
	if IsManagedEndpoint("ssh://prod") || IsManagedEndpoint("ssh://.rbox") || IsManagedEndpoint("ssh://work.rbox.example.com") || IsManagedEndpoint("ssh://daytona-") || IsManagedEndpoint("dev1.rbox") {
		t.Fatal("IsManagedEndpoint accepted unmanaged endpoint")
	}
}

func TestHostEntryRedactsToken(t *testing.T) {
	secret := "super_secret_jwt_token_12345"
	entry := HostEntry{
		Alias:       "daytona-dev1",
		GatewayHost: "ssh.us.daytona.com",
		GatewayPort: 2222,
		SandboxID:   "sbx_abc",
		Token:       secret,
	}
	for _, rendered := range []string{
		fmt.Sprintf("%v", entry),
		fmt.Sprintf("%+v", entry),
		fmt.Sprintf("%#v", entry),
		entry.LogValue().String(),
	} {
		if strings.Contains(rendered, secret) {
			t.Fatalf("HostEntry leaked token in formatted output: %s", rendered)
		}
	}
	b, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(b), secret) {
		t.Fatalf("HostEntry leaked token in JSON: %s", string(b))
	}
}

func TestWriteAndRemoveHostContract(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ManagedDirName)
	store := &Store{Dir: dir}

	entry := HostEntry{
		Alias:       "daytona-dev1",
		GatewayHost: "ssh.us.daytona.com",
		GatewayPort: 2222,
		SandboxID:   "sbx_abc123",
		Token:       "tok_secret",
	}

	path, err := store.WriteHost(entry)
	if err != nil {
		t.Fatalf("WriteHost: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(%s): %v", path, err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Fatalf("file perms = %o, want 0600", perm)
	}

	// The entry holds no secret: ssh reads the gateway and the token from the .auth
	// file, whose name the *.conf Include glob in ~/.ssh/config must never match.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	got := string(raw)
	authPath := filepath.Join(dir, "daytona-dev1.auth")
	for _, want := range []string{
		"Match originalhost daytona-dev1 exec ",
		"Include " + authPath,
		"Host daytona-dev1",
		"PreferredAuthentications none",
		"ControlMaster no",
		"ControlPath none",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("config missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "tok_secret") {
		t.Errorf("config holds the token:\n%s", got)
	}
	readAuth := func() string {
		t.Helper()
		info, err := os.Stat(authPath)
		if err != nil {
			t.Fatalf("Stat(%s): %v", authPath, err)
		}
		if perm := info.Mode().Perm(); perm != 0600 {
			t.Fatalf("auth file perms = %o, want 0600", perm)
		}
		raw, err := os.ReadFile(authPath)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		return string(raw)
	}
	auth := readAuth()
	for _, want := range []string{
		"HostName ssh.us.daytona.com",
		"Port 2222",
		`User "sbx_abc123#tok_secret"`,
	} {
		if !strings.Contains(auth, want) {
			t.Errorf("auth file missing %q", want)
		}
	}

	// Overwrite with a rotated token must replace atomically.
	entry.Token = "tok_rotated"
	if _, err := store.WriteHost(entry); err != nil {
		t.Fatalf("WriteHost rotate: %v", err)
	}
	if auth := readAuth(); !strings.Contains(auth, `User "sbx_abc123#tok_rotated"`) || strings.Contains(auth, "tok_secret") {
		t.Fatal("rotated token not written to the auth file")
	}

	// RemoveHost is idempotent.
	if err := store.RemoveHost(entry.Alias); err != nil {
		t.Fatalf("RemoveHost 1st: %v", err)
	}
	if err := store.RemoveHost(entry.Alias); err != nil {
		t.Fatalf("RemoveHost 2nd (missing): %v", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("RemoveHost left %d files behind, first %q", len(left), left[0].Name())
	}
}

func TestWriteHostRejectsHeaderInjection(t *testing.T) {
	store := &Store{Dir: t.TempDir()}
	if _, err := store.WriteHost(HostEntry{
		Alias:       "daytona-dev1",
		GatewayHost: "ssh.us.daytona.com\nProxyCommand evil",
		GatewayPort: 2222,
		SandboxID:   "sbx_1",
		Token:       "tok",
	}); err == nil {
		t.Fatal("expected error for newline injection in GatewayHost, got nil")
	}
	if _, err := store.WriteHost(HostEntry{
		Alias:       "daytona-dev1",
		GatewayHost: "ssh.us.daytona.com",
		GatewayPort: 2222,
		SandboxID:   "sbx_1",
		Token:       "tok",
		KnownHosts:  "/tmp/known hosts\nProxyCommand evil",
	}); err == nil {
		t.Fatal("expected error for whitespace/newline injection in KnownHosts, got nil")
	}
}

func TestEnsureSSHIncludePreservesSymlink(t *testing.T) {
	root := t.TempDir()
	realCfg := filepath.Join(root, "dotfiles", "ssh_config")
	if err := os.MkdirAll(filepath.Dir(realCfg), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realCfg, []byte("Host joi\n  HostName 10.0.0.1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	linkCfg := filepath.Join(root, "config")
	if err := os.Symlink(realCfg, linkCfg); err != nil {
		t.Fatal(err)
	}

	if HasSSHInclude(linkCfg) {
		t.Fatal("expected HasSSHInclude=false before EnsureSSHInclude")
	}
	changed, err := EnsureSSHInclude(linkCfg)
	if err != nil {
		t.Fatalf("EnsureSSHInclude(symlink): %v", err)
	}
	if !changed {
		t.Fatal("expected changed=true")
	}
	fi, err := os.Lstat(linkCfg)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("EnsureSSHInclude replaced symlink with a regular file")
	}
	if !HasSSHInclude(linkCfg) {
		t.Fatal("expected HasSSHInclude=true after EnsureSSHInclude")
	}
}

func TestEnsureSSHIncludeIdempotent(t *testing.T) {
	cases := []struct {
		name        string
		initial     string
		wantChanged bool
	}{
		{name: "missing file", initial: "", wantChanged: true},
		{name: "existing hosts", initial: "Host joi\n  HostName 10.0.0.1\n", wantChanged: true},
		{name: "already included", initial: IncludeLine + "\n\nHost joi\n", wantChanged: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), ".ssh", "config")
			if tc.initial != "" {
				if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(tc.initial), 0600); err != nil {
					t.Fatal(err)
				}
			}

			changed, err := EnsureSSHInclude(p)
			if err != nil {
				t.Fatalf("EnsureSSHInclude 1st: %v", err)
			}
			if changed != tc.wantChanged {
				t.Fatalf("changed = %v, want %v", changed, tc.wantChanged)
			}

			changed2, err := EnsureSSHInclude(p)
			if err != nil {
				t.Fatalf("EnsureSSHInclude 2nd: %v", err)
			}
			if changed2 {
				t.Fatal("second EnsureSSHInclude should be idempotent (changed=false)")
			}

			data, _ := os.ReadFile(p)
			if !strings.HasPrefix(string(data), IncludeLine) {
				t.Fatalf("expected IncludeLine at top, got:\n%s", string(data))
			}
		})
	}
}
