// Package sshcfg manages per-sandbox SSH config stanzas under ~/.ssh/rex-daytona.d
// and owns the canonical <name>.rbox host alias and ssh://<name>.rbox endpoint conventions.
//
// Each sandbox has two files. <alias>.conf is the ssh entry; it holds no secret and
// tells ssh to run `rex-daytona ssh-refresh` before every connection. <alias>.auth
// holds the gateway address and a short-lived token; Refresh renews it. The token is
// the ssh user name, so a fixed entry would stop working when the token expires.
package sshcfg

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// ManagedDirName is the subdirectory under ~/.ssh holding managed host stanzas.
	ManagedDirName = "rex-daytona.d"
	// IncludeLine is the directive prepended to ~/.ssh/config by init-ssh.
	IncludeLine = "Include rex-daytona.d/*.conf"
	// AliasSuffix ends the Rex/SSH host alias of each new box: work.rbox. rbox is
	// not a top-level domain (IANA list, 2026-12-20), so the name never means a
	// public host.
	AliasSuffix = ".rbox"
	// LegacyAliasPrefix is how v0.1.0 named hosts: daytona-work. A sandbox keeps
	// the alias stored in its rex-host label, so those hosts stay managed.
	LegacyAliasPrefix = "daytona-"

	// TokenTTL is the lifetime of each ssh token. The gateway checks a token when a
	// connection opens: on 2026-12-19 a session stayed up for 3.7 minutes after the
	// gateway began refusing its token for new connections, when the test was stopped.
	// Hours-long sessions past expiry are not tested; if the gateway ever cuts one,
	// the client's reconnect renews the token, so the cost is a reconnect.
	TokenTTL = 15 * time.Minute
	// RefreshMargin is how much life a token must have left to be used for a new connection.
	RefreshMargin = 2 * time.Minute
)

const redacted = "[REDACTED]"

// HostEntry describes one managed Daytona SSH host: its entry and its current token.
// Token is always redacted in fmt, slog, and JSON output.
type HostEntry struct {
	Alias       string
	GatewayHost string
	GatewayPort int
	SandboxID   string
	Token       string
	ExpiresAt   time.Time // when Token expires; zero makes the next connection renew it
	KnownHosts  string    // optional; defaults to standard known_hosts when empty
}

// String returns a redacted representation of HostEntry.
func (h HostEntry) String() string {
	return fmt.Sprintf("HostEntry{Alias:%q Gateway:%s:%d SandboxID:%q Token:%s}",
		h.Alias, h.GatewayHost, h.GatewayPort, h.SandboxID, redacted)
}

// GoString implements fmt.GoStringer with Token redacted.
func (h HostEntry) GoString() string { return h.String() }

// LogValue implements slog.LogValuer with Token redacted.
func (h HostEntry) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("alias", h.Alias),
		slog.String("gateway_host", h.GatewayHost),
		slog.Int("gateway_port", h.GatewayPort),
		slog.String("sandbox_id", h.SandboxID),
		slog.String("token", redacted),
	)
}

// MarshalJSON marshals HostEntry with Token redacted.
func (h HostEntry) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Alias       string `json:"alias"`
		GatewayHost string `json:"gateway_host"`
		GatewayPort int    `json:"gateway_port"`
		SandboxID   string `json:"sandbox_id"`
		Token       string `json:"token"`
		KnownHosts  string `json:"known_hosts,omitempty"`
	}{
		Alias:       h.Alias,
		GatewayHost: h.GatewayHost,
		GatewayPort: h.GatewayPort,
		SandboxID:   h.SandboxID,
		Token:       redacted,
		KnownHosts:  h.KnownHosts,
	})
}

// Store manages per-sandbox SSH config files under Dir (typically ~/.ssh/rex-daytona.d).
type Store struct {
	Dir string
	// RefreshBin is the rex-daytona binary that ssh runs to renew a token.
	// Empty means the running executable.
	RefreshBin string
}

// DefaultStore returns the default ~/.ssh/rex-daytona.d store.
func DefaultStore() (*Store, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return &Store{Dir: filepath.Join(home, ".ssh", ManagedDirName)}, nil
}

// isValidHostAlias checks ^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$ without regexp allocation.
func isValidHostAlias(s string) bool {
	if len(s) == 0 || len(s) > 63 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 {
			if !isAlnum {
				return false
			}
			continue
		}
		if !isAlnum && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// boxName returns the box name inside a managed alias, if s is one: "work" for
// work.rbox or daytona-work.
func boxName(s string) (string, bool) {
	if name, ok := strings.CutSuffix(s, AliasSuffix); ok && name != "" {
		return name, true
	}
	if name, ok := strings.CutPrefix(s, LegacyAliasPrefix); ok && name != "" {
		return name, true
	}
	return "", false
}

// IsManagedAlias reports whether s is a valid rex-daytona host alias.
func IsManagedAlias(s string) bool {
	_, ok := boxName(s)
	return ok && isValidHostAlias(s)
}

// IsManagedEndpoint reports whether ep is a rex-daytona managed SSH endpoint.
func IsManagedEndpoint(ep string) bool {
	rest, ok := strings.CutPrefix(ep, "ssh://")
	if !ok {
		return false
	}
	_, ok = boxName(rest)
	return ok
}

// NameOf returns the box name in a managed alias: "work" for work.rbox or daytona-work.
func NameOf(alias string) string {
	if name, ok := boxName(alias); ok {
		return name
	}
	return alias
}

// AliasFor returns the canonical Rex/SSH host alias for a sandbox name. A name that
// already is a managed alias is its own alias.
func AliasFor(name string) (string, error) {
	clean := strings.TrimSpace(name)
	if _, ok := boxName(clean); !ok {
		clean += AliasSuffix
	}
	if !isValidHostAlias(clean) {
		return "", fmt.Errorf("invalid sandbox host alias %q", name)
	}
	return clean, nil
}

// EndpointFor returns the ssh:// endpoint Rex uses to reach the alias.
func EndpointFor(alias string) string {
	return "ssh://" + alias
}

// PathFor returns the managed config file path for an alias.
func (s *Store) PathFor(alias string) (string, error) {
	if !isValidHostAlias(alias) {
		return "", fmt.Errorf("invalid host alias %q", alias)
	}
	return filepath.Join(s.Dir, alias+".conf"), nil
}

// AuthPathFor returns the token file path for an alias. Its name must never match
// IncludeLine's *.conf glob: ssh parses every included file for every host, and this
// file has no Host line.
func (s *Store) AuthPathFor(alias string) (string, error) {
	if !isValidHostAlias(alias) {
		return "", fmt.Errorf("invalid host alias %q", alias)
	}
	return filepath.Join(s.Dir, alias+".auth"), nil
}

// onlyChars reports whether s is non-empty, at most max bytes, and made of ASCII
// letters, digits, and the bytes in extra.
func onlyChars(s, extra string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		if strings.IndexByte(extra, c) < 0 {
			return false
		}
	}
	return true
}

// safePathChars are the non-alphanumeric bytes allowed in a path that is written
// unquoted into an ssh config line and into the command ssh hands to the user's
// shell. None of them is special to sh, zsh, or fish.
const safePathChars = "/._+@,-"

// isSafePath reports whether p is an absolute path made of letters, digits, and safePathChars.
func isSafePath(p string) bool {
	return filepath.IsAbs(p) && onlyChars(p, safePathChars, 1024)
}

// Every value below ends up in a file that ssh parses for every host, so one stray
// quote or newline there breaks all of ssh. Values pass an allowlist, not a denylist.
func checkEntry(entry HostEntry) error {
	switch {
	case !isValidHostAlias(entry.Alias):
		return fmt.Errorf("invalid host alias %q", entry.Alias)
	case !onlyChars(entry.GatewayHost, ".-", 253) || entry.GatewayPort <= 0 || entry.GatewayPort > 65535:
		return fmt.Errorf("missing or unsafe gateway host/port for %s", entry.Alias)
	case !onlyChars(entry.SandboxID, "._-", 128):
		return fmt.Errorf("missing or unsafe sandbox ID for %s", entry.Alias)
	case !onlyChars(entry.Token, "._~+/=-", 8192):
		return fmt.Errorf("missing or unsafe token for %s", entry.Alias)
	case entry.KnownHosts != "" && !isSafePath(entry.KnownHosts):
		return fmt.Errorf("unsafe known_hosts path for %s", entry.Alias)
	}
	return nil
}

func (s *Store) refreshBin() (string, error) {
	bin := s.RefreshBin
	if bin == "" {
		exe, err := os.Executable()
		if err != nil {
			return "", fmt.Errorf("locate rex-daytona binary: %w", err)
		}
		// Run as the `rbox` symlink, os.Executable may name the link. The entry must
		// name the binary itself, which stays put if the link is removed or renamed.
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		bin = exe
	}
	if !isSafePath(bin) {
		return "", fmt.Errorf("rex-daytona is at %q; ssh must run it from an absolute path made of letters, digits and %s only. Install it at such a path and run the command again", bin, safePathChars)
	}
	return bin, nil
}

// WriteHost installs the ssh entry for a sandbox and its first token.
// It writes <alias>.auth, then <alias>.conf, each atomically and 0600, and returns
// the .conf path. The .conf is tried with `ssh -G` before it is renamed into place.
func (s *Store) WriteHost(entry HostEntry) (string, error) {
	if err := checkEntry(entry); err != nil {
		return "", err
	}
	bin, err := s.refreshBin()
	if err != nil {
		return "", err
	}
	target, err := s.PathFor(entry.Alias)
	if err != nil {
		return "", err
	}
	auth, err := s.AuthPathFor(entry.Alias)
	if err != nil {
		return "", err
	}
	if !isSafePath(auth) {
		return "", fmt.Errorf("ssh config directory %q must be an absolute path made of letters, digits and %s only", s.Dir, safePathChars)
	}
	if err := s.writeAuth(entry); err != nil {
		return "", err
	}

	var b strings.Builder
	b.WriteString("# Managed by rex-daytona. Do not edit; `rbox <name>` rewrites it.\n")
	b.WriteString("# ssh runs the command below before each connection. It renews the token in the included file.\n")
	b.WriteString(matchLine(entry.Alias, bin, auth, entry.SandboxID) + "\n")
	fmt.Fprintf(&b, "  Include %s\n", auth)
	fmt.Fprintf(&b, "Host %s\n", entry.Alias)
	// Reached only when the refresh fails; the name is the error message ssh shows.
	fmt.Fprintf(&b, "  HostName run-rbox-%s.invalid\n", NameOf(entry.Alias))
	b.WriteString("  PreferredAuthentications none\n")
	b.WriteString("  PubkeyAuthentication no\n")
	b.WriteString("  IdentitiesOnly yes\n")
	b.WriteString("  StrictHostKeyChecking accept-new\n")
	if entry.KnownHosts != "" {
		fmt.Fprintf(&b, "  UserKnownHostsFile %s\n", entry.KnownHosts)
	}
	// The ssh user name holds the token, and %r in a control path would put it in a socket name.
	b.WriteString("  ControlMaster no\n")
	b.WriteString("  ControlPath none\n")
	b.WriteString("  ServerAliveInterval 15\n")
	b.WriteString("  ServerAliveCountMax 3\n")

	if err := atomicWriteFile(target, []byte(b.String()), 0600, sshAccepts); err != nil {
		return "", err
	}
	return target, nil
}

// sshAccepts asks ssh to parse a candidate config file. Without ssh there is nothing to break.
func sshAccepts(path string) error {
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// The probe name matches no entry, so ssh parses the file and its Include without running the refresh.
	out, err := exec.CommandContext(ctx, ssh, "-G", "-F", path, "rex-daytona-config-check").CombinedOutput()
	if err != nil {
		return fmt.Errorf("ssh does not accept the generated config, so it was not installed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (s *Store) writeAuth(entry HostEntry) error {
	if err := checkEntry(entry); err != nil {
		return err
	}
	auth, err := s.AuthPathFor(entry.Alias)
	if err != nil {
		return err
	}
	var expires int64
	if !entry.ExpiresAt.IsZero() {
		expires = entry.ExpiresAt.Unix()
	}
	text := fmt.Sprintf("%s sandbox=%s expires=%d\nHostName %s\nPort %d\nUser \"%s#%s\"\n",
		authHeader, entry.SandboxID, expires, entry.GatewayHost, entry.GatewayPort, entry.SandboxID, entry.Token)
	return atomicWriteFile(auth, []byte(text), 0600, nil)
}

const authHeader = "# rex-daytona"

// tokenExpiry returns when the token in <alias>.auth expires, if that file holds a
// token for sandboxID. ok is false for a missing, foreign, or unreadable file.
func (s *Store) tokenExpiry(alias, sandboxID string) (expires time.Time, ok bool) {
	auth, err := s.AuthPathFor(alias)
	if err != nil {
		return time.Time{}, false
	}
	f, err := os.Open(auth)
	if err != nil {
		return time.Time{}, false
	}
	defer f.Close()
	line, _ := bufio.NewReader(f).ReadString('\n')
	fields := strings.Fields(strings.TrimPrefix(line, authHeader))
	if !strings.HasPrefix(line, authHeader) || len(fields) != 2 || fields[0] != "sandbox="+sandboxID {
		return time.Time{}, false
	}
	unix, err := strconv.ParseInt(strings.TrimPrefix(fields[1], "expires="), 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(unix, 0), true // an unknown expiry is stored as 0: long past, so never used
}

// Fresh reports whether <alias>.auth holds a token for sandboxID with more than
// RefreshMargin left. It reads one file and never uses the network.
func (s *Store) Fresh(alias, sandboxID string, now time.Time) bool {
	expires, ok := s.tokenExpiry(alias, sandboxID)
	return ok && expires.Sub(now) > RefreshMargin
}

// Refresh makes <alias>.auth hold a token for sandboxID that a new connection can use.
// ssh runs it before every connection, through `rex-daytona ssh-refresh`. It calls mint
// only when the stored token is not Fresh, under a file lock, so ssh runs that start
// together share one mint. If mint fails and the stored token has not expired yet,
// Refresh keeps it and returns nil. Refresh never creates, wakes, or deletes a sandbox.
func (s *Store) Refresh(alias, sandboxID string, now time.Time, mint func() (HostEntry, error)) error {
	if !isValidHostAlias(alias) {
		return fmt.Errorf("invalid host alias %q", alias)
	}
	if s.Fresh(alias, sandboxID, now) {
		return nil
	}
	lock, err := os.OpenFile(filepath.Join(s.Dir, alias+".lock"), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return fmt.Errorf("lock ssh token for %s: %w", alias, err)
	}
	defer lock.Close() // closing the file releases the lock, as does a crash
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock ssh token for %s: %w", alias, err)
	}
	if s.Fresh(alias, sandboxID, now) {
		return nil // another ssh run renewed it while this one waited
	}
	entry, err := mint()
	if err == nil {
		entry.Alias = alias
		if entry.SandboxID != sandboxID {
			err = fmt.Errorf("token is for sandbox %q, want %q", entry.SandboxID, sandboxID)
		} else {
			err = s.writeAuth(entry)
		}
	}
	if err != nil {
		if expires, ok := s.tokenExpiry(alias, sandboxID); ok && expires.After(now) {
			return nil
		}
		return fmt.Errorf("renew ssh token for %s: %w", alias, err)
	}
	return nil
}

// matchLine is the line of an entry that makes ssh run the refresh before connecting.
func matchLine(alias, bin, auth, sandboxID string) string {
	return fmt.Sprintf("Match originalhost %s exec \"%s ssh-refresh %s %s\"", alias, bin, auth, sandboxID)
}

// Installed reports whether the ssh entry for alias exists and renews tokens for
// sandboxID through this binary. An entry naming a binary that has since moved
// cannot renew anything, so it counts as missing and the next connect rewrites it.
func (s *Store) Installed(alias, sandboxID string) bool {
	path, err := s.PathFor(alias)
	if err != nil || sandboxID == "" {
		return false
	}
	bin, err := s.refreshBin()
	if err != nil {
		return false
	}
	auth, err := s.AuthPathFor(alias)
	if err != nil {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	want := matchLine(alias, bin, auth, sandboxID)
	for _, line := range strings.Split(string(data), "\n") {
		if line == want {
			return true
		}
	}
	return false
}

// RemoveHost deletes the managed ssh entry, token, and lock for an alias. Missing files are not an error.
func (s *Store) RemoveHost(alias string) error {
	if !isValidHostAlias(alias) {
		return fmt.Errorf("invalid host alias %q", alias)
	}
	// The entry goes first, so ssh never reads an entry whose token file is gone.
	for _, ext := range []string{".conf", ".auth", ".lock"} {
		if err := os.Remove(filepath.Join(s.Dir, alias+ext)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove ssh config: %w", err)
		}
	}
	return nil
}

// HasSSHInclude reports whether sshConfigPath contains IncludeLine.
func HasSSHInclude(sshConfigPath string) bool {
	if sshConfigPath == "" {
		return false
	}
	data, err := os.ReadFile(sshConfigPath)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == IncludeLine {
			return true
		}
	}
	return false
}

// EnsureSSHInclude idempotently prepends IncludeLine to sshConfigPath.
// If sshConfigPath is a symlink, it updates the resolved target in place so dotfiles links are preserved.
// Returns true if the file was modified.
func EnsureSSHInclude(sshConfigPath string) (bool, error) {
	targetPath := sshConfigPath
	if fi, err := os.Lstat(sshConfigPath); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		resolved, rerr := filepath.EvalSymlinks(sshConfigPath)
		if rerr != nil {
			return false, fmt.Errorf("resolve symlink %s: %w", sshConfigPath, rerr)
		}
		targetPath = resolved
	}

	var existing string
	data, err := os.ReadFile(targetPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("read ssh config: %w", err)
	}
	if err == nil {
		existing = string(data)
		for _, line := range strings.Split(existing, "\n") {
			if strings.TrimSpace(line) == IncludeLine {
				return false, nil
			}
		}
	}

	var updated string
	if strings.TrimSpace(existing) == "" {
		updated = IncludeLine + "\n"
	} else {
		updated = IncludeLine + "\n\n" + existing
	}

	if err := atomicWriteFile(targetPath, []byte(updated), 0600, nil); err != nil {
		return false, err
	}
	return true, nil
}

// atomicWriteFile writes data to a temporary file in path's directory, fsyncs it,
// sets perm, and atomically renames it over path. The temporary name never matches
// *.conf. If accept is not nil, it sees the temporary file first and can refuse it.
func atomicWriteFile(path string, data []byte, perm os.FileMode, accept func(tmpPath string) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-rex-daytona-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if accept != nil {
		if err := accept(tmpPath); err != nil {
			return err
		}
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename temp file: %w", err)
	}
	cleanup = false
	return nil
}
