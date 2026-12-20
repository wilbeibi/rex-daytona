package main

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/wilbeibi/rex-daytona/internal/app"
	"github.com/wilbeibi/rex-daytona/internal/daytona"
)

// workProvider is a project holding one running box, "work", that records deletes.
type workProvider struct {
	createOnlyProvider
	deleted []string
	more    []daytona.SandboxSummary // listed after work, never resolvable
}

var workBox = daytona.SandboxSummary{
	ID: "sbx_work", Name: "work", State: daytona.StateStarted, RexHost: "work.rbox",
	Labels: map[string]string{daytona.LabelManagedBy: daytona.LabelManagedVal, daytona.LabelRexHost: "work.rbox"},
}

func (p *workProvider) Resolve(_ context.Context, ref string) (daytona.SandboxSummary, error) {
	if ref == workBox.Name || ref == workBox.ID {
		return workBox, nil
	}
	return daytona.SandboxSummary{}, daytona.ErrNotFound
}

func (p *workProvider) List(context.Context, daytona.ListOptions) ([]daytona.SandboxSummary, error) {
	return append([]daytona.SandboxSummary{workBox}, p.more...), nil
}

func (p *workProvider) EnsureRunning(context.Context, string) (daytona.SandboxSummary, error) {
	return workBox, nil
}

func (p *workProvider) Delete(_ context.Context, id string) error {
	p.deleted = append(p.deleted, id)
	return nil
}

func withWorkBox(c *testCLI) *workProvider {
	p := &workProvider{}
	c.env.newApp = func(bool, bool) (*app.App, func(), error) {
		c.appsBuilt++
		return &app.App{Provider: p, SSH: c.store}, func() {}, nil
	}
	return p
}

func TestBoxNameHandsTheRestToSSHUntouched(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		wantSSH []string
	}{
		{args: []string{"work"}, wantSSH: []string{"--", "work.rbox"}},
		// Flags after the name belong to the remote command, not to box or ssh.
		{args: []string{"work", "ls", "-la", "--json"}, wantSSH: []string{"--", "work.rbox", "ls", "-la", "--json"}},
		{args: []string{"ssh", "work", "uptime"}, wantSSH: []string{"--", "work.rbox", "uptime"}},
		{args: []string{"nope"}},
		{args: []string{"--bogus"}},
	} {
		c := newTestCLI(t)
		withWorkBox(c)
		err := c.env.run(context.Background(), tc.args)
		if tc.wantSSH == nil {
			if err == nil || len(c.ssh) != 0 {
				t.Errorf("%v: err = %v, ssh = %v; want an error and no ssh", tc.args, err, c.ssh)
			}
			continue
		}
		if err != nil || len(c.ssh) != 1 || !reflect.DeepEqual(c.ssh[0], tc.wantSSH) {
			t.Errorf("%v: err = %v, ssh = %v; want %v", tc.args, err, c.ssh, tc.wantSSH)
		}
	}
}

// Only a person at a terminal is dropped into the new box; scripts and the Rex
// picker (`--json`) get the result printed instead.
func TestNewOpensAShellOnlyAtATerminal(t *testing.T) {
	for _, tc := range []struct {
		tty     bool
		args    []string
		wantSSH bool
	}{
		{tty: true, args: []string{"new", "dev1"}, wantSSH: true},
		{tty: false, args: []string{"new", "dev1"}},
		{tty: true, args: []string{"new", "dev1", "--json"}},
	} {
		c := newTestCLI(t)
		c.tty = tc.tty
		if err := c.env.run(context.Background(), tc.args); err != nil {
			t.Fatalf("%v tty=%v: %v", tc.args, tc.tty, err)
		}
		if len(c.provider.created) != 1 {
			t.Fatalf("%v tty=%v: created %d boxes, want 1", tc.args, tc.tty, len(c.provider.created))
		}
		gotSSH := len(c.ssh) == 1 && reflect.DeepEqual(c.ssh[0], []string{"--", "dev1.rbox"})
		if gotSSH != tc.wantSSH || (!tc.wantSSH && len(c.ssh) != 0) {
			t.Errorf("%v tty=%v: ssh = %v, want ssh into dev1.rbox: %v", tc.args, tc.tty, c.ssh, tc.wantSSH)
		}
	}
}

func TestNewAndForkRefuseNamesThatCollide(t *testing.T) {
	for _, args := range [][]string{
		{"new", "ls"}, {"new", "Share"}, {"fork", "work", "rm"},
		// work.rbox would share the host, and so the ssh entry, of a box named work.
		{"new", "work.rbox"}, {"fork", "work", "daytona-x"},
	} {
		c := newTestCLI(t)
		withWorkBox(c)
		if err := c.env.run(context.Background(), args); err == nil {
			t.Errorf("%v: err = %v, want a refusal", args, err)
		}
		if c.appsBuilt != 0 {
			t.Errorf("%v: reached Daytona before refusing", args)
		}
	}
}

// At a terminal rm asks and an empty answer keeps the box. Without a terminal no
// answer can come, so rm without --yes stays a dry run with exit code 2.
func TestRmAsksAtATerminalAndDefaultsToKeeping(t *testing.T) {
	for _, tc := range []struct {
		tty         bool
		input       string
		wantDeleted bool
	}{
		{tty: true, input: "\n"},
		{tty: true, input: "n\n"},
		{tty: true, input: "y\n", wantDeleted: true},
		{tty: false, input: "y\n"},
	} {
		c := newTestCLI(t)
		c.tty = tc.tty
		c.env.stdin = strings.NewReader(tc.input)
		p := withWorkBox(c)
		err := c.env.run(context.Background(), []string{"rm", "work"})
		if deleted := len(p.deleted) == 1; deleted != tc.wantDeleted {
			t.Errorf("tty=%v input=%q: deleted = %v, want %v", tc.tty, tc.input, deleted, tc.wantDeleted)
		}
		var ee exitError
		if !tc.wantDeleted && (!errors.As(err, &ee) || ee.code != 2) {
			t.Errorf("tty=%v input=%q: err = %v, want exit code 2", tc.tty, tc.input, err)
		}
	}
}

// Bare `box` with no boxes may create one, which bills, so only on a yes at a terminal.
func TestBareBoxCreatesOnlyWithConsent(t *testing.T) {
	for _, tc := range []struct {
		tty        bool
		input      string
		wantCreate bool
	}{
		{tty: true, input: "n\n"},
		{tty: true, input: "\n", wantCreate: true},
		{tty: false, input: "\n"},
	} {
		c := newTestCLI(t)
		c.tty = tc.tty
		c.env.stdin = strings.NewReader(tc.input)
		if err := c.env.run(context.Background(), nil); err != nil {
			t.Fatalf("tty=%v input=%q: %v", tc.tty, tc.input, err)
		}
		if created := len(c.provider.created) == 1; created != tc.wantCreate {
			t.Errorf("tty=%v input=%q: created = %v, want %v", tc.tty, tc.input, created, tc.wantCreate)
		}
		if tc.wantCreate != (len(c.ssh) == 1) {
			t.Errorf("tty=%v input=%q: ssh = %v", tc.tty, tc.input, c.ssh)
		}
	}
}

func TestBareBoxGoesToTheOnlyBoxOrAsksWhichOne(t *testing.T) {
	other := daytona.SandboxSummary{ID: "sbx_other", Name: "other", State: daytona.StatePaused}
	for _, tc := range []struct {
		name    string
		more    []daytona.SandboxSummary
		input   string
		wantSSH bool
	}{
		{name: "one box", wantSSH: true},
		{name: "pick by number", more: []daytona.SandboxSummary{other}, input: "1\n", wantSSH: true},
		{name: "pick by name", more: []daytona.SandboxSummary{other}, input: "work\n", wantSSH: true},
		{name: "no choice", more: []daytona.SandboxSummary{other}, input: "\n"},
	} {
		c := newTestCLI(t)
		c.tty = true
		c.env.stdin = strings.NewReader(tc.input)
		p := withWorkBox(c)
		p.more = tc.more
		if err := c.env.run(context.Background(), nil); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		gotSSH := len(c.ssh) == 1 && reflect.DeepEqual(c.ssh[0], []string{"--", "work.rbox"})
		if gotSSH != tc.wantSSH || len(c.provider.created) != 0 {
			t.Errorf("%s: ssh = %v, created %d; want ssh into work.rbox: %v", tc.name, c.ssh, len(c.provider.created), tc.wantSSH)
		}
	}
}
