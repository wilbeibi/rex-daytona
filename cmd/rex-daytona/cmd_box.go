package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"github.com/wilbeibi/rex-daytona/internal/app"
	"github.com/wilbeibi/rex-daytona/internal/sshcfg"
)

// reservedNames are words `rbox <word>` reads as a command, now or in a later
// release, so `new` and `fork` refuse them as box names.
var reservedNames = map[string]bool{
	"new": true, "ls": true, "list": true, "share": true, "pause": true, "fork": true,
	"rm": true, "delete": true, "ssh": true, "wake": true, "extend": true, "template": true,
	"version": true, "help": true, "up": true, "start": true, "open": true, "resume": true,
	"status": true, "preview": true, "init-ssh": true, "ssh-refresh": true,
	"stop": true, "exec": true, "run": true, "logs": true, "config": true, "rename": true,
	"resize": true, "cp": true, "clone": true, "url": true, "info": true, "setup": true,
	"update": true, "completion": true,
}

func checkBoxName(name string) error {
	if reservedNames[strings.ToLower(name)] {
		return fmt.Errorf("%q is a box command, so `rbox %s` could not reach the box; choose another name", name, name)
	}
	// foo.rbox would get the same host as foo, so the two boxes would share an ssh entry.
	if n, ok := strings.CutSuffix(name, sshcfg.AliasSuffix); ok {
		return fmt.Errorf("%q ends in %q, which every box host gets; name it %q", name, sshcfg.AliasSuffix, n)
	}
	return nil
}

func defaultInteractive() bool {
	return isTTYWriter(os.Stdin) && isTTYWriter(os.Stdout)
}

// defaultExecSSH replaces this process with ssh. Deferred calls do not run, so the
// caller stops the spinner and closes the Daytona client first.
func defaultExecSSH(args []string) error {
	path, err := exec.LookPath("ssh")
	if err != nil {
		return fmt.Errorf("ssh not found on PATH: %w", err)
	}
	return syscall.Exec(path, append([]string{"ssh"}, args...), os.Environ())
}

// sshArgs builds the ssh arguments for a host and an optional remote command. The
// "--" keeps ssh from reading the command's own flags, as in `rbox work ls -la`.
func sshArgs(host string, command []string) []string {
	return append([]string{"--", host}, command...)
}

// confirm asks a yes/no question on stderr and reads the answer from stdin.
func (e *cliEnv) confirm(question string, defaultYes bool) bool {
	hint := "[y/N]"
	if defaultYes {
		hint = "[Y/n]"
	}
	fmt.Fprintf(e.stderr, "%s %s ", question, hint)
	line, err := bufio.NewReader(e.stdin).ReadString('\n')
	if err != nil && line == "" {
		fmt.Fprintln(e.stderr)
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "":
		return defaultYes
	case "y", "yes":
		return true
	}
	return false
}

// cmdNew creates a box and, at a terminal, opens a shell in it.
func (e *cliEnv) cmdNew(ctx context.Context, args []string) error {
	fs := e.newFlagSet("new", "[NAME]")
	f := addUpFlags(fs)
	pos, err := e.parse(fs, args)
	if err != nil {
		return err
	}
	name := ""
	if len(pos) > 0 {
		name = pos[0]
		if err := checkBoxName(name); err != nil {
			return err
		}
	}
	res, err := e.provision(ctx, f, name)
	var taken *app.NameTakenError
	if errors.As(err, &taken) && taken.Managed && e.interactive() && !*f.asJSON {
		return e.offerExisting(ctx, taken)
	}
	if err != nil {
		return err
	}
	return e.enterOrPrint(res, *f.asJSON)
}

// offerExisting asks whether to go to the box that already has the name `new` was
// given, and goes to the box it showed even if the name since moved to another.
// A script gets the error instead, so it never lands in a box it did not make.
func (e *cliEnv) offerExisting(ctx context.Context, taken *app.NameTakenError) error {
	if !e.confirm(fmt.Sprintf("Box %q already exists (%s). Go to it instead?", taken.Name, taken.State), true) {
		fmt.Fprintln(e.stderr, "To create another box, choose a new name: rbox new <name>")
		return nil
	}
	return e.cmdConnect(ctx, taken.ID, nil)
}

// enterOrPrint opens ssh into a box just made, or prints it when there is no one
// at a terminal to type into it.
func (e *cliEnv) enterOrPrint(res app.UpResult, asJSON bool) error {
	if asJSON {
		return e.writeJSON(res)
	}
	if e.interactive() {
		fmt.Fprintf(e.stderr, "%s is ready (Rex host %s)\n", res.Sandbox.Name, res.Host)
		return e.execSSH(sshArgs(res.Host, nil))
	}
	e.printProvisioned(res)
	fmt.Fprintf(e.stdout, "Connect: rbox %s\n", res.Sandbox.Name)
	return nil
}

// cmdConnect is `rbox <name> [command...]` and `rbox ssh <name> [command...]`: it
// wakes the box if needed and replaces this process with ssh.
func (e *cliEnv) cmdConnect(ctx context.Context, name string, command []string) error {
	if strings.HasPrefix(name, "-") {
		e.usage()
		return fmt.Errorf("unknown flag %q", name)
	}
	if reservedNames[strings.ToLower(name)] {
		// No box can have this name, so it is a mistyped or removed command.
		e.usage()
		return fmt.Errorf("unknown command %q", name)
	}
	host, err := e.prepareConnect(ctx, name)
	if err != nil {
		return err
	}
	return e.execSSH(sshArgs(host, command))
}

func (e *cliEnv) prepareConnect(ctx context.Context, name string) (string, error) {
	a, cleanup, err := e.newApp(true, true)
	if err != nil {
		return "", err
	}
	defer cleanup()
	if err := e.ensureInclude(a); err != nil {
		return "", err
	}
	progress, stopProgress := e.startProgress(false, "finding "+name)
	defer stopProgress()
	a.Progress = progress
	res, err := a.Connect(ctx, name)
	if err != nil {
		return "", err
	}
	return res.Host, nil
}

func (e *cliEnv) cmdSSH(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(e.stdout, "Usage: rbox ssh <NAME> [COMMAND...]")
		fmt.Fprintln(e.stdout, "\nGo to a box, waking it if paused; with a command, run it there and exit with its status.")
		if len(args) == 0 {
			return fmt.Errorf("usage: rbox ssh <NAME> [COMMAND...]")
		}
		return nil
	}
	return e.cmdConnect(ctx, args[0], args[1:])
}

// cmdBare is `rbox` with no arguments: go to the only box, pick one of several, or
// offer to create the first. Without a terminal it lists boxes like `rbox ls`.
func (e *cliEnv) cmdBare(ctx context.Context) error {
	if !e.interactive() {
		return e.cmdList(ctx, nil)
	}
	a, cleanup, err := e.newApp(true, false)
	if err != nil {
		return err
	}
	progress, stopProgress := e.startProgress(false, "listing boxes")
	a.Progress = progress
	all, err := a.List(ctx, false)
	stopProgress()
	cleanup()
	if err != nil {
		return err
	}
	// Daytona lists a deleted box for some seconds; it is no box to go to.
	var items []app.ListItem
	for _, it := range all {
		if !it.State.IsGone() {
			items = append(items, it)
		}
	}
	switch len(items) {
	case 0:
		if !e.confirm("No boxes yet. Create one?", true) {
			fmt.Fprintln(e.stderr, "Create one later with: rbox new")
			return nil
		}
		return e.cmdNew(ctx, nil)
	case 1:
		return e.cmdConnect(ctx, boxRef(items[0]), nil)
	}
	for i, it := range items {
		fmt.Fprintf(e.stderr, "  %d) %-24s %s\n", i+1, boxRef(it), it.State)
	}
	fmt.Fprintf(e.stderr, "Box [1-%d]: ", len(items))
	line, _ := bufio.NewReader(e.stdin).ReadString('\n')
	choice := strings.TrimSpace(line)
	for i, it := range items {
		if choice == fmt.Sprint(i+1) || choice == it.Name {
			return e.cmdConnect(ctx, boxRef(it), nil)
		}
	}
	if choice == "" {
		return nil
	}
	return fmt.Errorf("no box %q in the list", choice)
}

func boxRef(it app.ListItem) string {
	if it.Name != "" {
		return it.Name
	}
	return it.ID
}
