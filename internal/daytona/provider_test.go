package daytona

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestSSHAccessRedactsToken(t *testing.T) {
	secret := "eyJhbGciOiJFUzI1NiJ9.super_secret_payload"
	access := SSHAccess{
		SandboxID:   "sbx_123",
		GatewayHost: "ssh.us.daytona.com",
		GatewayPort: 2222,
		Token:       secret,
		ExpiresAt:   time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC),
	}
	for _, rendered := range []string{
		fmt.Sprintf("%v", access),
		fmt.Sprintf("%+v", access),
		fmt.Sprintf("%#v", access),
		access.LogValue().String(),
	} {
		if strings.Contains(rendered, secret) {
			t.Fatalf("SSHAccess leaked token: %s", rendered)
		}
	}
	b, err := json.Marshal(access)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(b), secret) {
		t.Fatalf("SSHAccess leaked token in JSON: %s", string(b))
	}
}

func TestSandboxStateHelpers(t *testing.T) {
	if !StateStarted.IsRunning() || StatePaused.IsRunning() {
		t.Fatal("IsRunning mismatch")
	}
	if !StateDestroyed.IsGone() || !StateDestroying.IsGone() || StatePaused.IsGone() {
		t.Fatal("IsGone mismatch")
	}
	if !StateError.IsTerminal() || !StateDestroyed.IsTerminal() || StateStopped.IsTerminal() {
		t.Fatal("IsTerminal mismatch")
	}
}
