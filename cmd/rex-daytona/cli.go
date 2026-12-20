package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/wilbeibi/rex-daytona/internal/app"
	"github.com/wilbeibi/rex-daytona/internal/daytona"
	"github.com/wilbeibi/rex-daytona/internal/rexctl"
	"github.com/wilbeibi/rex-daytona/internal/sshcfg"
)

type stringSliceFlag []string

func (s *stringSliceFlag) String() string     { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error { *s = append(*s, v); return nil }

type exitError struct {
	code int
	msg  string
}

func (e exitError) Error() string { return e.msg }

type cliEnv struct {
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	now    func() time.Time
	newApp func(needDaytona, needRex bool) (*app.App, func(), error)
	// interactive reports whether a person is at a terminal: only then do `rbox`,
	// `rbox new`, and `rbox fork` open a shell, and only then does anything prompt.
	interactive func() bool
	// execSSH runs ssh with these arguments in place of this process.
	execSSH func(args []string) error
}

func defaultCLIEnv(stdout, stderr io.Writer) *cliEnv {
	return &cliEnv{
		stdin:       os.Stdin,
		stdout:      stdout,
		stderr:      stderr,
		now:         time.Now,
		newApp:      defaultNewApp,
		interactive: defaultInteractive,
		execSSH:     defaultExecSSH,
	}
}

func defaultNewApp(needDaytona, needRex bool) (*app.App, func(), error) {
	store, err := sshcfg.DefaultStore()
	if err != nil {
		return nil, nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil, err
	}

	var provider daytona.Provider
	cleanup := func() {}
	if needDaytona {
		c, err := daytona.NewClient()
		if err != nil {
			return nil, nil, err
		}
		provider = c
		cleanup = func() { _ = c.Close() }
	}

	var rexClient app.RexClient
	if needRex {
		rc, err := rexctl.NewClient()
		if err == nil {
			rexClient = rc
		}
	}

	return &app.App{
		Provider:      provider,
		SSH:           store,
		Rex:           rexClient,
		SSHConfigPath: filepath.Join(home, ".ssh", "config"),
	}, cleanup, nil
}

func (e *cliEnv) writeJSON(v any) error {
	enc := json.NewEncoder(e.stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// newFlagSet returns the flags of one command. args is the command's positional
// synopsis, such as "<NAME|ID>", and may be empty.
func (e *cliEnv) newFlagSet(name, args string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(e.stderr)
	fs.Usage = func() {
		w := fs.Output()
		usage := "Usage: rbox " + name
		if args != "" {
			usage += " " + args
		}
		hasFlags := false
		fs.VisitAll(func(*flag.Flag) { hasFlags = true })
		if !hasFlags {
			fmt.Fprintln(w, usage)
			return
		}
		fmt.Fprintf(w, "%s [flags]\n\nFlags:\n", usage)
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fs.VisitAll(func(f *flag.Flag) {
			if hiddenFlags[f.Name] {
				return
			}
			kind, text := flag.UnquoteUsage(f)
			label := "--" + f.Name
			if len(f.Name) == 1 {
				label = "-" + f.Name
			}
			if kind != "" {
				label += " " + kind
			}
			switch f.DefValue {
			case "", "false", "0", "0s":
			default:
				text += fmt.Sprintf(" (default %s)", f.DefValue)
			}
			fmt.Fprintf(tw, "  %s\t%s\n", label, text)
		})
		_ = tw.Flush()
	}
	return fs
}

// hiddenFlags still work but stay out of --help: few people need them, and every
// line of help is read by everyone.
var hiddenFlags = map[string]bool{
	"snapshot": true, "channel": true, "no-template": true, "no-register": true, "skip-verify": true,
}

// parse parses flags that may come before or after the positional arguments.
// A help request prints the usage to stdout and returns flag.ErrHelp, which run
// turns into success.
func (e *cliEnv) parse(fs *flag.FlagSet, args []string) ([]string, error) {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "-h" || arg == "-help" || arg == "--help" {
			fs.SetOutput(e.stdout)
			break
		}
	}
	return parseFlagsInterspersed(fs, args)
}

// startProgress returns a step callback for app.App.Progress and a stop function.
// On an interactive terminal (unless --json is set), it animates the Daytona glyph
// on stderr without an elapsed-seconds counter; otherwise it prints one timestamped
// line per step so scripts and tests keep seeing every milestone.
func (e *cliEnv) startProgress(asJSON bool, initialStep string) (func(step string), func()) {
	if !asJSON && isTTYWriter(e.stderr) {
		sp := newChaseSpinner(e.stderr, detectTerminalPalette(), time.Second/spinnerFPS, initialStep)
		return func(step string) {
			if step != "ready" {
				sp.SetStep(step)
			}
		}, sp.Stop
	}
	start := e.now()
	return func(step string) {
		fmt.Fprintf(e.stderr, "[%5.1fs] %s\n", e.now().Sub(start).Seconds(), step)
	}, func() {}
}

// Set by release builds via -ldflags; empty for local `go build` checkouts.
var (
	buildVersion string
	buildCommit  string
	buildDate    string
)

// versionString names the release tag or commit the binary was built from, so an
// installed copy can be told apart from the checkout.
func versionString() string {
	if buildVersion != "" {
		out := "rex-daytona " + buildVersion
		if buildCommit != "" && buildDate != "" {
			out += " (" + buildCommit + ", " + buildDate + ")"
		} else if buildCommit != "" {
			out += " (" + buildCommit + ")"
		}
		return out
	}
	revision, when, dirty := "unknown", "", ""
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				revision = s.Value
				if len(revision) > 12 {
					revision = revision[:12]
				}
			case "vcs.time":
				when = s.Value
			case "vcs.modified":
				if s.Value == "true" {
					dirty = "+dirty"
				}
			}
		}
	}
	out := "rex-daytona " + revision + dirty
	if when != "" {
		out += " (commit time " + when + ")"
	}
	return out
}

// isBoolFlag reports whether a flag.Flag implements the stdlib boolFlag interface.
func isBoolFlag(f *flag.Flag) bool {
	type boolFlag interface {
		IsBoolFlag() bool
	}
	bf, ok := f.Value.(boolFlag)
	return ok && bf.IsBoolFlag()
}

// parseFlagsInterspersed parses flags whether they appear before or after positional arguments.
// Unknown flags return a standard flag.FlagSet error instead of being silently ignored.
func parseFlagsInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			pos = append(pos, arg)
			continue
		}
		flags = append(flags, arg)
		trimmed := strings.TrimLeft(arg, "-")
		if strings.Contains(trimmed, "=") || trimmed == "h" || trimmed == "help" {
			continue
		}
		f := fs.Lookup(trimmed)
		if f != nil && !isBoolFlag(f) && i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	if err := fs.Parse(flags); err != nil {
		return nil, err
	}
	return append(pos, fs.Args()...), nil
}

// formatSize renders a sandbox's CPU and memory as "guarantee-limit": Daytona bills
// at least the guarantee while the sandbox runs, and up to the limit when it uses more.
// It returns "" when Daytona reported no size.
func formatSize(sb daytona.SandboxSummary) string {
	if sb.CPU <= 0 && sb.MemoryGiB <= 0 {
		return ""
	}
	return formatRange(sb.CPU, sb.CPUMax) + " cores, " + formatRange(sb.MemoryGiB, sb.MemoryMaxGiB) + " GiB RAM"
}

func formatRange(guarantee, limit float64) string {
	if limit <= 0 || limit == guarantee {
		return formatAmount(guarantee)
	}
	return formatAmount(guarantee) + "-" + formatAmount(limit)
}

func formatAmount(v float64) string {
	return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
}

func formatRemaining(now, target time.Time) string {
	if target.IsZero() {
		return "-"
	}
	d := target.Sub(now).Round(time.Minute)
	if d <= 0 {
		return "soon"
	}
	if d >= time.Hour {
		h := d / time.Hour
		m := (d % time.Hour) / time.Minute
		if m == 0 {
			return fmt.Sprintf("%dh", h)
		}
		return fmt.Sprintf("%dh%dm", h, m)
	}
	return fmt.Sprintf("%dm", d/time.Minute)
}

func (e *cliEnv) usage() {
	fmt.Fprintf(e.stderr, `rbox: cloud Linux boxes for Rex, powered by Daytona

Usage:
  rbox                        Go to your box (offers to create one if you have none)
  rbox <name> [command]       Go to a box, waking it if paused; or run a command there
  rbox new [name]             Create a box and go to it (named for you if you omit name)
  rbox ls [name]              List boxes, or show one in detail
  rbox share <name> <port>    Print a URL for a port (--public for no login)
  rbox pause <name>           Pause a box; connecting wakes it with processes intact
  rbox fork <name> [new]      Copy a box, memory included, and go to the copy
  rbox rm <name>              Delete a box permanently

In Rex and ssh, the box <name> is the host <name>.rbox.
More: extend, template, version. Run "rbox <command> --help" for flags.
`)
}

func (e *cliEnv) run(ctx context.Context, args []string) error {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		e.usage()
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, 12*time.Minute)
	defer cancel()
	if len(args) == 0 {
		return e.cmdBare(ctx)
	}

	err := e.dispatch(ctx, args[0], args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return nil // the command printed its usage
	}
	return err
}

func (e *cliEnv) dispatch(ctx context.Context, cmd string, rest []string) error {
	switch cmd {
	case "version", "--version":
		fmt.Fprintln(e.stdout, versionString())
		return nil
	case "new":
		return e.cmdNew(ctx, rest)
	case "ssh":
		return e.cmdSSH(ctx, rest)
	case "ls", "list":
		return e.cmdList(ctx, rest)
	case "share":
		return e.cmdPreview(ctx, "share", rest)
	case "pause":
		return e.cmdPause(ctx, rest)
	case "fork":
		return e.cmdFork(ctx, rest)
	case "rm", "delete":
		return e.cmdRemove(ctx, rest)
	case "extend":
		return e.cmdExtend(ctx, rest)
	case "template":
		return e.cmdTemplate(ctx, rest)

	// Earlier names, kept for scripts and the Rex picker; not in the usage text.
	case "ssh-refresh":
		return e.cmdSSHRefresh(ctx, rest)
	case "init-ssh":
		return e.cmdInitSSH()
	case "up", "start":
		return e.cmdUp(ctx, cmd, rest)
	case "open", "wake":
		return e.cmdOpen(ctx, cmd, rest)
	case "status":
		return e.cmdStatus(ctx, rest)
	case "resume":
		return e.cmdResume(ctx, rest)
	case "preview":
		return e.cmdPreview(ctx, "preview", rest)
	default:
		// Anything else names a box. Everything after the name goes to ssh untouched.
		return e.cmdConnect(ctx, cmd, rest)
	}
}
