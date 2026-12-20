package main

import (
	"context"
	"fmt"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/wilbeibi/rex-daytona/internal/app"
)

func (e *cliEnv) cmdList(ctx context.Context, args []string) error {
	fs := e.newFlagSet("ls", "[NAME]")
	all := fs.Bool("all", false, "List all project sandboxes, not only rex-daytona managed")
	asJSON := fs.Bool("json", false, "Output JSON")
	pos, err := e.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return e.showStatus(ctx, pos[0], *asJSON)
	}

	a, cleanup, err := e.newApp(true, false)
	if err != nil {
		return err
	}
	defer cleanup()

	items, err := a.List(ctx, *all)
	if err != nil {
		return err
	}
	if *asJSON {
		return e.writeJSON(items)
	}
	if len(items) == 0 {
		fmt.Fprintln(e.stdout, "No boxes yet. Create one with: rbox new")
		return nil
	}
	now := e.now()
	tw := tabwriter.NewWriter(e.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATE\tLEFT\tSIZE\tREGION\tREX HOST\tID")
	for _, it := range items {
		left := "-"
		if it.State.IsRunning() && !it.TimeoutAt.IsZero() {
			left = formatRemaining(now, it.TimeoutAt)
		}
		size := formatSize(it.SandboxSummary)
		if size == "" {
			size = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", it.Name, it.State, left, size, it.Region, it.RexHost, it.ID)
	}
	return tw.Flush()
}

func (e *cliEnv) cmdStatus(ctx context.Context, args []string) error {
	fs := e.newFlagSet("status", "<NAME|ID>")
	asJSON := fs.Bool("json", false, "Output JSON")
	pos, err := e.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return fmt.Errorf("usage: rbox ls <NAME|ID>")
	}
	return e.showStatus(ctx, pos[0], *asJSON)
}

// showStatus prints one box without waking it: `rbox ls <name>` and the legacy `status`.
func (e *cliEnv) showStatus(ctx context.Context, nameOrID string, asJSON bool) error {
	a, cleanup, err := e.newApp(true, false)
	if err != nil {
		return err
	}
	defer cleanup()

	st, err := a.Status(ctx, nameOrID)
	if err != nil {
		return err
	}
	if asJSON {
		return e.writeJSON(st)
	}
	now := e.now()
	fmt.Fprintf(e.stdout, "Name:     %s\n", st.Sandbox.Name)
	fmt.Fprintf(e.stdout, "ID:       %s\n", st.Sandbox.ID)
	fmt.Fprintf(e.stdout, "State:    %s\n", st.Sandbox.State)
	if size := formatSize(st.Sandbox); size != "" {
		if st.Sandbox.DiskGiB > 0 {
			size += ", " + formatAmount(st.Sandbox.DiskGiB) + " GiB disk"
		}
		fmt.Fprintf(e.stdout, "Size:     %s\n", size)
	}
	if st.Sandbox.Region != "" {
		fmt.Fprintf(e.stdout, "Region:   %s\n", st.Sandbox.Region)
	}
	fmt.Fprintf(e.stdout, "Rex host: %s (%s)\n", st.Host, st.Endpoint)
	if st.SSHReady {
		fmt.Fprintf(e.stdout, "SSH:      ssh %s (the token renews on each connection)\n", st.Host)
	} else {
		fmt.Fprintf(e.stdout, "SSH:      no entry on this machine yet; `rbox %s` writes it\n", st.Sandbox.Name)
	}
	if !st.Sandbox.TimeoutAt.IsZero() {
		local := st.Sandbox.TimeoutAt.Local()
		fmt.Fprintf(e.stdout, "Deadline: %s (%s left, on_timeout=%s)\n",
			local.Format("2006-01-02 15:04 MST"),
			formatRemaining(now, st.Sandbox.TimeoutAt),
			st.Sandbox.OnTimeout,
		)
	}
	if !st.Sandbox.IdleTimeoutAt.IsZero() {
		local := st.Sandbox.IdleTimeoutAt.Local()
		fmt.Fprintf(e.stdout, "Idle:     %s (%s left, on_idle=%s)\n",
			local.Format("2006-01-02 15:04 MST"),
			formatRemaining(now, st.Sandbox.IdleTimeoutAt),
			st.Sandbox.OnIdleTimeout,
		)
	}
	if st.Sandbox.State.IsRunning() {
		fmt.Fprintf(e.stdout, "Extend:   rbox extend %s --by 2h\n", st.Sandbox.Name)
	} else if st.SSHReady {
		fmt.Fprintf(e.stdout, "Wake:     connect to it; ssh and Rex wake a paused sandbox\n")
	} else {
		fmt.Fprintf(e.stdout, "Wake:     rbox %s\n", st.Sandbox.Name)
	}
	return nil
}

func (e *cliEnv) cmdExtend(ctx context.Context, args []string) error {
	fs := e.newFlagSet("extend", "<NAME|ID>")
	by := fs.Duration("by", 2*time.Hour, "Duration to add to the running sandbox's lifetime")
	asJSON := fs.Bool("json", false, "Output JSON")
	pos, err := e.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return fmt.Errorf("usage: rbox extend <NAME|ID> [--by 2h]")
	}

	a, cleanup, err := e.newApp(true, false)
	if err != nil {
		return err
	}
	defer cleanup()

	sb, err := a.Extend(ctx, pos[0], *by)
	if err != nil {
		return err
	}
	if *asJSON {
		return e.writeJSON(sb)
	}
	fmt.Fprintf(e.stdout, "Extended %s by %s -> new deadline %s (%s left)\n",
		sb.Name,
		*by,
		sb.TimeoutAt.Local().Format("2006-01-02 15:04 MST"),
		formatRemaining(e.now(), sb.TimeoutAt),
	)
	return nil
}

func (e *cliEnv) cmdPause(ctx context.Context, args []string) error {
	fs := e.newFlagSet("pause", "<NAME|ID>")
	pos, err := e.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return fmt.Errorf("usage: rbox pause <NAME|ID>")
	}
	a, cleanup, err := e.newApp(true, false)
	if err != nil {
		return err
	}
	defer cleanup()
	if err := a.Pause(ctx, pos[0]); err != nil {
		return err
	}
	fmt.Fprintf(e.stdout, "Paused %s\n", pos[0])
	return nil
}

func (e *cliEnv) cmdResume(ctx context.Context, args []string) error {
	fs := e.newFlagSet("resume", "<NAME|ID>")
	noRegister := fs.Bool("no-register", false, "Skip registering host in local Rex")
	asJSON := fs.Bool("json", false, "Output JSON")
	pos, err := e.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return fmt.Errorf("usage: rbox resume <NAME|ID>")
	}

	a, cleanup, err := e.newApp(true, !*noRegister)
	if err != nil {
		return err
	}
	defer cleanup()

	res, err := a.Resume(ctx, pos[0], *noRegister)
	if err != nil {
		return err
	}
	if *asJSON {
		return e.writeJSON(res)
	}
	fmt.Fprintf(e.stdout, "Resumed %s -> %s (%s)\n", res.Sandbox.Name, res.Host, res.Endpoint)
	return nil
}

func (e *cliEnv) cmdPreview(ctx context.Context, cmdName string, args []string) error {
	fs := e.newFlagSet(cmdName, "<NAME|ID> <PORT>")
	ttl := fs.Duration("ttl", time.Hour, "Signed preview URL TTL")
	public := fs.Bool("public", false, "Expose port publicly without a token")
	asJSON := fs.Bool("json", false, "Output JSON")
	pos, err := e.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return fmt.Errorf("usage: rbox %s <NAME|ID> <PORT>", cmdName)
	}
	port, err := strconv.Atoi(pos[1])
	if err != nil {
		return fmt.Errorf("invalid port %q: %w", pos[1], err)
	}

	a, cleanup, err := e.newApp(true, false)
	if err != nil {
		return err
	}
	defer cleanup()

	info, err := a.Preview(ctx, pos[0], port, *ttl, *public)
	if err != nil {
		return err
	}
	if *asJSON {
		return e.writeJSON(info)
	}
	fmt.Fprintln(e.stdout, info.URL)
	return nil
}

func (e *cliEnv) cmdRemove(ctx context.Context, args []string) error {
	fs := e.newFlagSet("rm", "<NAME|ID>")
	keepHost := fs.Bool("keep-host", false, "Keep the host entry in local Rex")
	yes := fs.Bool("yes", false, "Delete without asking")
	yesShort := fs.Bool("y", false, "Delete without asking (shorthand)")
	pos, err := e.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return fmt.Errorf("usage: rbox rm <NAME|ID>")
	}
	confirmed := *yes || *yesShort
	// At a terminal, rm asks. Elsewhere, no answer can come, so without --yes it
	// keeps the dry run and exit code 2 that scripts already rely on.
	ask := !confirmed && e.interactive()

	a, cleanup, err := e.newApp(true, !*keepHost && (confirmed || ask))
	if err != nil {
		return err
	}
	defer cleanup()

	opts := app.RemoveOptions{NameOrID: pos[0], KeepHost: *keepHost, Yes: confirmed}
	res, err := a.Remove(ctx, opts)
	if err != nil {
		return err
	}
	if res.DryRun {
		w := e.stdout
		if ask {
			w = e.stderr
		}
		fmt.Fprintln(w, "This permanently deletes:")
		fmt.Fprintf(w, "  Box:      %s (%s, state=%s)\n", res.Sandbox.Name, res.Sandbox.ID, res.Sandbox.State)
		if res.SSHFile != "" {
			fmt.Fprintf(w, "  SSH conf: %s\n", res.SSHFile)
		}
		if !*keepHost && res.Host != "" {
			fmt.Fprintf(w, "  Rex host: %s\n", res.Host)
		}
		if !ask {
			return exitError{
				code: 2,
				msg:  fmt.Sprintf("Pass --yes to confirm: rbox rm --yes %s", pos[0]),
			}
		}
		if !e.confirm("Delete "+pos[0]+"?", false) {
			return exitError{code: 2, msg: "Kept " + pos[0]}
		}
		opts.Yes = true
		if res.Sandbox.ID != "" {
			// Daytona does not keep names unique: delete the box that was shown.
			opts.NameOrID = res.Sandbox.ID
		}
		if _, err := a.Remove(ctx, opts); err != nil {
			return err
		}
	}
	fmt.Fprintf(e.stdout, "Removed %s\n", pos[0])
	return nil
}
