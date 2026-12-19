package rexctl

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

type fakeRunner struct {
	calls [][]string
	reply func(args []string) ([]byte, error)
}

func (f *fakeRunner) Run(_ context.Context, args ...string) ([]byte, error) {
	cp := append([]string(nil), args...)
	f.calls = append(f.calls, cp)
	if f.reply != nil {
		return f.reply(cp)
	}
	return nil, nil
}

func TestRegisterHostSafe(t *testing.T) {
	ctx := context.Background()

	t.Run("recognizes user-renamed host by endpoint and skips add", func(t *testing.T) {
		r := &fakeRunner{
			reply: func(args []string) ([]byte, error) {
				if strings.Join(args, " ") == "hosts list --json" {
					return []byte(`{"hosts":[{"host":{"id":"host:1","label":"my-custom-name","endpoints":["ssh://daytona-dev1"]},"from":"home","held":false}]}`), nil
				}
				return nil, nil
			},
		}
		c := NewClientWithRunner(r)
		got, err := c.RegisterHost(ctx, "daytona-dev1", "ssh://daytona-dev1")
		if err != nil {
			t.Fatalf("RegisterHost: %v", err)
		}
		if got != HostCurrent {
			t.Fatalf("status = %q, want %q", got, HostCurrent)
		}
		if len(r.calls) != 1 {
			t.Fatalf("calls = %v, want only hosts list", r.calls)
		}
	})

	t.Run("edits managed host in place without remove", func(t *testing.T) {
		r := &fakeRunner{
			reply: func(args []string) ([]byte, error) {
				if strings.Join(args, " ") == "hosts list --json" {
					return []byte(`{"hosts":[{"host":{"label":"daytona-dev1","endpoints":["ssh://daytona-old"]}}]}`), nil
				}
				return nil, nil
			},
		}
		c := NewClientWithRunner(r)
		got, err := c.RegisterHost(ctx, "daytona-dev1", "ssh://daytona-dev1")
		if err != nil {
			t.Fatalf("RegisterHost: %v", err)
		}
		if got != HostUpdated {
			t.Fatalf("status = %q, want %q", got, HostUpdated)
		}
		want := [][]string{
			{"hosts", "list", "--json"},
			{"hosts", "edit", "daytona-dev1", "--endpoint", "ssh://daytona-dev1", "--icon", "cloud"},
		}
		if !reflect.DeepEqual(r.calls, want) {
			t.Fatalf("calls = %v, want %v", r.calls, want)
		}
	})

	t.Run("refuses to clobber non-daytona host with same label", func(t *testing.T) {
		r := &fakeRunner{
			reply: func(args []string) ([]byte, error) {
				if strings.Join(args, " ") == "hosts list --json" {
					return []byte(`{"hosts":[{"host":{"label":"daytona-dev1","endpoints":["ssh://studio"]}}]}`), nil
				}
				return nil, nil
			},
		}
		c := NewClientWithRunner(r)
		got, err := c.RegisterHost(ctx, "daytona-dev1", "ssh://daytona-dev1")
		if err != nil {
			t.Fatalf("RegisterHost: %v", err)
		}
		if got != HostConflict {
			t.Fatalf("status = %q, want %q", got, HostConflict)
		}
		if len(r.calls) != 1 {
			t.Fatalf("calls = %v, must not modify or remove conflicting host", r.calls)
		}
	})
	t.Run("propagates ListHosts error without calling hosts add", func(t *testing.T) {
		r := &fakeRunner{
			reply: func(args []string) ([]byte, error) {
				return nil, context.DeadlineExceeded
			},
		}
		c := NewClientWithRunner(r)
		if _, err := c.RegisterHost(ctx, "daytona-dev1", "ssh://daytona-dev1"); err == nil {
			t.Fatal("expected RegisterHost to propagate ListHosts error")
		}
		if len(r.calls) != 1 {
			t.Fatalf("calls = %v, must not call hosts add on ListHosts error", r.calls)
		}
	})
}

func TestRemoveHostOnlyRemovesManagedEndpoints(t *testing.T) {
	ctx := context.Background()

	t.Run("refuses to remove user-owned host with matching label", func(t *testing.T) {
		r := &fakeRunner{
			reply: func(args []string) ([]byte, error) {
				if strings.Join(args, " ") == "hosts list --json" {
					return []byte(`{"hosts":[{"host":{"label":"daytona-dev1","endpoints":["ssh://prod"]}}]}`), nil
				}
				return nil, nil
			},
		}
		c := NewClientWithRunner(r)
		if err := c.RemoveHost(ctx, "daytona-dev1"); err != nil {
			t.Fatalf("RemoveHost: %v", err)
		}
		if len(r.calls) != 1 {
			t.Fatalf("calls = %v, must not remove user-owned host", r.calls)
		}
	})

	t.Run("removes managed daytona host", func(t *testing.T) {
		r := &fakeRunner{
			reply: func(args []string) ([]byte, error) {
				if strings.Join(args, " ") == "hosts list --json" {
					return []byte(`{"hosts":[{"host":{"label":"daytona-dev1","endpoints":["ssh://daytona-dev1"]}}]}`), nil
				}
				return nil, nil
			},
		}
		c := NewClientWithRunner(r)
		if err := c.RemoveHost(ctx, "daytona-dev1"); err != nil {
			t.Fatalf("RemoveHost: %v", err)
		}
		want := [][]string{
			{"hosts", "list", "--json"},
			{"hosts", "remove", "daytona-dev1"},
		}
		if !reflect.DeepEqual(r.calls, want) {
			t.Fatalf("calls = %v, want %v", r.calls, want)
		}
	})
}

func TestResolveBinaryRespectsEnv(t *testing.T) {
	t.Setenv("REX_BIN", "/custom/bin/rex")
	got, err := ResolveBinary()
	if err != nil {
		t.Fatalf("ResolveBinary: %v", err)
	}
	if got != "/custom/bin/rex" {
		t.Fatalf("got %q, want /custom/bin/rex", got)
	}
}
