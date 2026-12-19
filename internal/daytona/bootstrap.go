package daytona

import (
	"context"
	_ "embed"
	"fmt"
	"strings"
)

//go:embed bootstrap-rex.sh
var BootstrapScript string

// BootstrapRex installs rex inside the sandbox if missing, sets an optional cloud prompt,
// and starts the rex server.
func BootstrapRex(ctx context.Context, p Provider, sandboxID, channel, sandboxName string) (string, error) {
	var prefix strings.Builder
	if strings.TrimSpace(channel) != "" {
		fmt.Fprintf(&prefix, "REX_CHANNEL=%q\n", channel)
	}
	if strings.TrimSpace(sandboxName) != "" {
		fmt.Fprintf(&prefix, "REX_SANDBOX_NAME=%q\n", sandboxName)
	}
	cmd := prefix.String() + BootstrapScript
	out, code, err := p.Exec(ctx, sandboxID, cmd)
	if err != nil {
		return out, fmt.Errorf("bootstrap rex exec: %w", err)
	}
	if code != 0 {
		return out, fmt.Errorf("bootstrap rex exited with code %d: %s", code, strings.TrimSpace(out))
	}
	return strings.TrimSpace(out), nil
}
