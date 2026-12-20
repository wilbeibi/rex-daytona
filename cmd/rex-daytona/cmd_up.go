package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/wilbeibi/rex-daytona/internal/app"
	"github.com/wilbeibi/rex-daytona/internal/daytona"
	"github.com/wilbeibi/rex-daytona/internal/rexctl"
	"github.com/wilbeibi/rex-daytona/internal/sshcfg"
)

func (e *cliEnv) cmdInitSSH() error {
	a, cleanup, err := e.newApp(false, false)
	if err != nil {
		return err
	}
	defer cleanup()
	changed, err := a.InitSSH()
	if err != nil {
		return err
	}
	if changed {
		fmt.Fprintf(e.stdout, "Added %q to %s\n", sshcfg.IncludeLine, a.SSHConfigPath)
	} else {
		fmt.Fprintf(e.stdout, "%s already includes %s\n", a.SSHConfigPath, sshcfg.ManagedDirName)
	}
	return nil
}

func (e *cliEnv) cmdUp(ctx context.Context, cmdName string, args []string) error {
	fs := e.newFlagSet(cmdName, "[NAME]")
	var (
		image      = fs.String("image", "", "Daytona image name or ID")
		snapshot   = fs.String("snapshot", "", "Daytona snapshot name or ID")
		region     = fs.String("region", daytona.DefaultRegion, "Daytona region; earth lets Daytona place it at the lowest price, a named site such as us-east-ash-1 costs 2x")
		cpu        = fs.Float64("cpu", 0, "Guaranteed CPU cores, billed as a minimum while it runs (1 core is 2 vCPUs)")
		memory     = fs.Float64("memory", 0, "Guaranteed memory in GiB, billed as a minimum while it runs")
		disk       = fs.Float64("disk", 0, "Disk GiB")
		cpuMax     = fs.Float64("cpu-max", 0, "Most CPU cores a new sandbox may use and be billed for (default: Daytona's limit)")
		memoryMax  = fs.Float64("memory-max", 0, "Most memory in GiB a new sandbox may use and be billed for (default: Daytona's limit)")
		timeout    = fs.Duration("timeout", 24*time.Hour, "Pause this long after the last wake; the next connection wakes it again")
		idle       = fs.Duration("idle", 0, "Pause after this long without client traffic; work inside the sandbox does not count (default: never)")
		channel    = fs.String("channel", "stable", "Rex release channel (stable, preview, snapshot)")
		noTemplate = fs.Bool("no-template", false, "Do not auto-use rex-daytona-dev template image")
		noRegister = fs.Bool("no-register", false, "Skip registering host in local Rex")
		skipVerify = fs.Bool("skip-verify", false, "Skip verifying Rex server reachability")
		asJSON     = fs.Bool("json", false, "Output JSON")
		secrets    stringSliceFlag
	)
	fs.Var(&secrets, "secret", "Attach Daytona project secret (repeatable)")
	pos, err := e.parse(fs, args)
	if err != nil {
		return err
	}
	name := ""
	if len(pos) > 0 {
		name = pos[0]
	}

	a, cleanup, err := e.newApp(true, !*noRegister)
	if err != nil {
		return err
	}
	defer cleanup()
	progress, stopProgress := e.startProgress(*asJSON, "connecting to Daytona")
	defer stopProgress()
	a.Progress = progress

	res, err := a.Up(ctx, app.UpOptions{
		Name:       name,
		Image:      *image,
		Snapshot:   *snapshot,
		Region:     *region,
		CPU:        *cpu,
		Memory:     *memory,
		Disk:       *disk,
		CPUMax:     *cpuMax,
		MemoryMax:  *memoryMax,
		Timeout:    *timeout,
		IdleExpiry: *idle,
		Secrets:    secrets,
		Channel:    *channel,
		NoTemplate: *noTemplate,
		NoRegister: *noRegister,
		SkipVerify: *skipVerify,
	})
	if err != nil {
		return err
	}
	a.Progress("ready")
	stopProgress()
	if *asJSON {
		return e.writeJSON(res)
	}
	fmt.Fprintf(e.stdout, "Sandbox %s (%s) %s\n", res.Sandbox.Name, res.Sandbox.ID, res.Action)
	if res.Template != "" {
		fmt.Fprintf(e.stdout, "Template: %s\n", res.Template)
	}
	fmt.Fprintf(e.stdout, "Rex host: %s (%s)", res.Host, res.Endpoint)
	if res.HostStatus != "" {
		fmt.Fprintf(e.stdout, " [%s]", res.HostStatus)
	}
	fmt.Fprintln(e.stdout)
	if res.HostStatus == rexctl.HostConflict {
		fmt.Fprintf(e.stderr, "warning: host %q already exists in Rex with a non-daytona endpoint; connect directly via %s\n", res.Host, res.Endpoint)
	}
	if rex := rexctl.ShellCommand(); rex != "" {
		// Rex knows the short name only when this run registered or found the host.
		server := res.Host
		if res.HostStatus == "" || res.HostStatus == rexctl.HostConflict {
			server = res.Endpoint
		}
		fmt.Fprintf(e.stdout, "Try: %s -S %s new\n", rex, server)
	}
	return nil
}

// cmdSSHRefresh is what ssh runs before each connection to a sandbox; the entry that
// `up` writes names it. With a usable token it reads one file and exits, so it must
// not build a Daytona client first. It prints nothing unless it fails.
func (e *cliEnv) cmdSSHRefresh(ctx context.Context, args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("usage: rex-daytona ssh-refresh <AUTH_FILE> <SANDBOX_ID> (ssh runs this; `rex-daytona up` writes the entry that calls it)")
	}
	authPath, sandboxID := args[0], args[1]
	alias := strings.TrimSuffix(filepath.Base(authPath), ".auth")
	store := &sshcfg.Store{Dir: filepath.Dir(authPath)}
	if store.Fresh(alias, sandboxID, e.now()) {
		return nil
	}

	// ssh waits for this command, so a stuck API call must not hold a connection for long.
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	a, cleanup, err := e.newApp(true, false)
	if err != nil {
		return err
	}
	defer cleanup()
	a.SSH = store
	if err := a.RefreshSSH(ctx, alias, sandboxID); err != nil {
		return fmt.Errorf("%w; run `rex-daytona up %s` to repair it", err, strings.TrimPrefix(alias, sshcfg.AliasPrefix))
	}
	return nil
}

func (e *cliEnv) cmdOpen(ctx context.Context, args []string) error {
	fs := e.newFlagSet("open", "<NAME|ID>")
	noRegister := fs.Bool("no-register", false, "Skip registering host in local Rex")
	skipVerify := fs.Bool("skip-verify", false, "Skip verifying Rex server reachability")
	asJSON := fs.Bool("json", false, "Output JSON")
	pos, err := e.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return fmt.Errorf("usage: rex-daytona open <NAME|ID>")
	}

	a, cleanup, err := e.newApp(true, !*noRegister)
	if err != nil {
		return err
	}
	defer cleanup()
	progress, stopProgress := e.startProgress(*asJSON, "connecting to Daytona")
	defer stopProgress()
	a.Progress = progress

	res, err := a.Open(ctx, app.OpenOptions{
		NameOrID:   pos[0],
		NoRegister: *noRegister,
		SkipVerify: *skipVerify,
	})
	if err != nil {
		return err
	}
	stopProgress()
	if *asJSON {
		return e.writeJSON(res)
	}
	fmt.Fprintf(e.stdout, "Opened %s (%s) -> %s (%s)\n", res.Sandbox.Name, res.Action, res.Host, res.Endpoint)
	return nil
}

func (e *cliEnv) cmdFork(ctx context.Context, args []string) error {
	fs := e.newFlagSet("fork", "<SRC> <NEW_NAME>")
	noMemory := fs.Bool("no-memory", false, "Fork disk only (do not copy live memory)")
	noRegister := fs.Bool("no-register", false, "Skip registering host in local Rex")
	skipVerify := fs.Bool("skip-verify", false, "Skip verifying Rex server reachability")
	asJSON := fs.Bool("json", false, "Output JSON")
	pos, err := e.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return fmt.Errorf("usage: rex-daytona fork <SRC> <NEW_NAME>")
	}

	a, cleanup, err := e.newApp(true, !*noRegister)
	if err != nil {
		return err
	}
	defer cleanup()
	progress, stopProgress := e.startProgress(*asJSON, "forking "+pos[0])
	defer stopProgress()
	a.Progress = progress

	res, err := a.Fork(ctx, app.ForkOptions{
		Source:     pos[0],
		NewName:    pos[1],
		CopyMemory: !*noMemory,
		NoRegister: *noRegister,
		SkipVerify: *skipVerify,
	})
	if err != nil {
		return err
	}
	stopProgress()
	if *asJSON {
		return e.writeJSON(res)
	}
	fmt.Fprintf(e.stdout, "Forked %s -> %s (%s)\n", pos[0], res.Host, res.Endpoint)
	return nil
}
