package main

import (
	"bytes"
	"flag"
	"reflect"
	"testing"
	"time"
)

func TestParseFlagsInterspersed(t *testing.T) {
	t.Run("flags after positional args", func(t *testing.T) {
		fs := flag.NewFlagSet("extend", flag.ContinueOnError)
		by := fs.Duration("by", 2*time.Hour, "")
		asJSON := fs.Bool("json", false, "")

		pos, err := parseFlagsInterspersed(fs, []string{"ux-smoke", "--by", "1h", "--json"})
		if err != nil {
			t.Fatalf("parseFlagsInterspersed: %v", err)
		}
		if !reflect.DeepEqual(pos, []string{"ux-smoke"}) {
			t.Fatalf("pos = %v, want [ux-smoke]", pos)
		}
		if *by != time.Hour || !*asJSON {
			t.Fatalf("by=%v json=%v, want 1h/true", *by, *asJSON)
		}
	})

	t.Run("respects -- terminator", func(t *testing.T) {
		fs := flag.NewFlagSet("rm", flag.ContinueOnError)
		yes := fs.Bool("yes", false, "")

		pos, err := parseFlagsInterspersed(fs, []string{"--yes", "--", "--not-a-flag"})
		if err != nil {
			t.Fatalf("parseFlagsInterspersed: %v", err)
		}
		if !*yes || !reflect.DeepEqual(pos, []string{"--not-a-flag"}) {
			t.Fatalf("yes=%v pos=%v", *yes, pos)
		}
	})

	t.Run("unknown trailing flag returns error", func(t *testing.T) {
		fs := flag.NewFlagSet("extend", flag.ContinueOnError)
		fs.SetOutput(&bytes.Buffer{})
		if _, err := parseFlagsInterspersed(fs, []string{"ux-smoke", "--bogus", "1h"}); err == nil {
			t.Fatal("expected error for unknown trailing flag")
		}
	})
}

func TestFormatRemaining(t *testing.T) {
	now := time.Date(2026, 12, 18, 21, 0, 0, 0, time.UTC)
	cases := []struct {
		target time.Time
		want   string
	}{
		{time.Time{}, "-"},
		{now.Add(-time.Minute), "soon"},
		{now.Add(15 * time.Minute), "15m"},
		{now.Add(2 * time.Hour), "2h"},
		{now.Add(90 * time.Minute), "1h30m"},
	}
	for _, tc := range cases {
		if got := formatRemaining(now, tc.target); got != tc.want {
			t.Errorf("formatRemaining(%v) = %q, want %q", tc.target, got, tc.want)
		}
	}
}
