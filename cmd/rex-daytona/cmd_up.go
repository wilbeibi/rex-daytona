package main

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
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

// upFlags are the flags shared by `new` and the legacy `up`.
type upFlags struct {
	image, snapshot, region, channel   *string
	cpu, memory, disk, cpuMax, memMax  *float64
	timeout, idle                      *time.Duration
	noTemplate, noRegister, skipVerify *bool
	asJSON                             *bool
	secrets                            stringSliceFlag
}

func addUpFlags(fs *flag.FlagSet) *upFlags {
	f := &upFlags{
		image:      fs.String("image", "", "Daytona image name or ID"),
		snapshot:   fs.String("snapshot", "", "Daytona snapshot name or ID"),
		region:     fs.String("region", daytona.DefaultRegion, "Daytona region; earth lets Daytona place it at the lowest price, a named site such as us-east-ash-1 costs 2x"),
		cpu:        fs.Float64("cpu", 0, "Guaranteed CPU cores, billed as a minimum while it runs (1 core is 2 vCPUs)"),
		memory:     fs.Float64("memory", 0, "Guaranteed memory in GiB, billed as a minimum while it runs"),
		disk:       fs.Float64("disk", 0, "Disk GiB"),
		cpuMax:     fs.Float64("cpu-max", 0, "Most CPU cores a new sandbox may use and be billed for (default: Daytona's limit)"),
		memMax:     fs.Float64("memory-max", 0, "Most memory in GiB a new sandbox may use and be billed for (default: Daytona's limit)"),
		timeout:    fs.Duration("timeout", 24*time.Hour, "Pause this long after the last wake; the next connection wakes it again"),
		idle:       fs.Duration("idle", 0, "Pause after this long without client traffic; work inside the sandbox does not count (default: never)"),
		channel:    fs.String("channel", "stable", "Rex release channel (stable, preview, snapshot)"),
		noTemplate: fs.Bool("no-template", false, "Do not auto-use rex-daytona-dev template image"),
		noRegister: fs.Bool("no-register", false, "Skip registering host in local Rex"),
		skipVerify: fs.Bool("skip-verify", false, "Skip verifying Rex server reachability"),
		asJSON:     fs.Bool("json", false, "Output JSON"),
	}
	fs.Var(&f.secrets, "secret", "Attach Daytona project secret (repeatable)")
	return f
}

func (f *upFlags) options(name string, createOnly bool) app.UpOptions {
	return app.UpOptions{
		Name:       name,
		Image:      *f.image,
		Snapshot:   *f.snapshot,
		Region:     *f.region,
		CPU:        *f.cpu,
		Memory:     *f.memory,
		Disk:       *f.disk,
		CPUMax:     *f.cpuMax,
		MemoryMax:  *f.memMax,
		Timeout:    *f.timeout,
		IdleExpiry: *f.idle,
		Secrets:    f.secrets,
		Channel:    *f.channel,
		NoTemplate: *f.noTemplate,
		NoRegister: *f.noRegister,
		SkipVerify: *f.skipVerify,
		CreateOnly: createOnly,
	}
}

// ensureInclude adds the managed Include line to ~/.ssh/config if it is missing, so
// a first `rbox new` needs no setup step. It says so on stderr when it changes the file.
func (e *cliEnv) ensureInclude(a *app.App) error {
	if a.SSHConfigPath == "" {
		return nil
	}
	changed, err := a.InitSSH()
	if err != nil {
		return err
	}
	if changed {
		fmt.Fprintf(e.stderr, "Added %q to %s\n", sshcfg.IncludeLine, a.SSHConfigPath)
	}
	return nil
}

// cmdUp is the legacy create-or-connect command. It never runs ssh.
func (e *cliEnv) cmdUp(ctx context.Context, cmdName string, args []string) error {
	fs := e.newFlagSet(cmdName, "[NAME]")
	f := addUpFlags(fs)
	pos, err := e.parse(fs, args)
	if err != nil {
		return err
	}
	name := ""
	if len(pos) > 0 {
		name = pos[0]
	}
	res, err := e.provision(ctx, f, name, false)
	if err != nil {
		return err
	}
	if *f.asJSON {
		return e.writeJSON(res)
	}
	e.printProvisioned(res)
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

// provision runs app.Up behind the spinner.
func (e *cliEnv) provision(ctx context.Context, f *upFlags, name string, createOnly bool) (app.UpResult, error) {
	a, cleanup, err := e.newApp(true, !*f.noRegister)
	if err != nil {
		return app.UpResult{}, err
	}
	defer cleanup()
	if !*f.noRegister {
		if err := e.ensureInclude(a); err != nil {
			return app.UpResult{}, err
		}
	}
	progress, stopProgress := e.startProgress(*f.asJSON, "connecting to Daytona")
	defer stopProgress()
	a.Progress = progress

	res, err := a.Up(ctx, f.options(name, createOnly))
	if err != nil {
		return app.UpResult{}, err
	}
	a.Progress("ready")
	return res, nil
}

func (e *cliEnv) printProvisioned(res app.UpResult) {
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
}

// cmdSSHRefresh is what ssh runs before each connection to a sandbox; the entry that
// `up` writes names it. With a usable token it reads one file and exits, so it must
// not build a Daytona client first. It prints nothing unless it fails.
func (e *cliEnv) cmdSSHRefresh(ctx context.Context, args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("usage: rex-daytona ssh-refresh <AUTH_FILE> <SANDBOX_ID> (ssh runs this; `rbox <name>` writes the entry that calls it)")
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
		return fmt.Errorf("%w; run `rbox %s` to repair it", err, sshcfg.NameOf(alias))
	}
	return nil
}

func (e *cliEnv) cmdOpen(ctx context.Context, cmdName string, args []string) error {
	fs := e.newFlagSet(cmdName, "<NAME|ID>")
	noRegister := fs.Bool("no-register", false, "Skip registering host in local Rex")
	skipVerify := fs.Bool("skip-verify", false, "Skip verifying Rex server reachability")
	asJSON := fs.Bool("json", false, "Output JSON")
	pos, err := e.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return fmt.Errorf("usage: rbox %s <NAME|ID>", cmdName)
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
	fs := e.newFlagSet("fork", "<SRC> [NEW_NAME]")
	noMemory := fs.Bool("no-memory", false, "Fork disk only (do not copy live memory)")
	noRegister := fs.Bool("no-register", false, "Skip registering host in local Rex")
	skipVerify := fs.Bool("skip-verify", false, "Skip verifying Rex server reachability")
	asJSON := fs.Bool("json", false, "Output JSON")
	pos, err := e.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return fmt.Errorf("usage: rbox fork <SRC> [NEW_NAME]")
	}
	newName := ""
	if len(pos) > 1 {
		newName = pos[1]
		if err := checkBoxName(newName); err != nil {
			return err
		}
	}

	a, cleanup, err := e.newApp(true, !*noRegister)
	if err != nil {
		return err
	}
	cleanup = sync.OnceFunc(cleanup) // closed before ssh replaces the process, and by defer otherwise
	defer cleanup()
	if !*noRegister {
		if err := e.ensureInclude(a); err != nil {
			return err
		}
	}
	progress, stopProgress := e.startProgress(*asJSON, "forking "+pos[0])
	defer stopProgress()
	a.Progress = progress

	res, err := a.Fork(ctx, app.ForkOptions{
		Source:     pos[0],
		NewName:    newName,
		CopyMemory: !*noMemory,
		NoRegister: *noRegister,
		SkipVerify: *skipVerify,
	})
	if err != nil {
		return err
	}
	stopProgress()
	cleanup()
	if *asJSON {
		return e.writeJSON(res)
	}
	if e.interactive() {
		fmt.Fprintf(e.stderr, "Forked %s -> %s (Rex host %s)\n", pos[0], res.Sandbox.Name, res.Host)
		return e.execSSH(sshArgs(res.Host, nil))
	}
	fmt.Fprintf(e.stdout, "Forked %s -> %s (%s)\n", pos[0], res.Host, res.Endpoint)
	fmt.Fprintf(e.stdout, "Connect: rbox %s\n", res.Sandbox.Name)
	return nil
}
