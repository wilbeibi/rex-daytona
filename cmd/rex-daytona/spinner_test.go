package main

import (
	"bytes"
	"math"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseOSC11BG(t *testing.T) {
	cases := []struct {
		name      string
		reply     string
		wantOK    bool
		wantLight bool
		wantR     float64
	}{
		{
			name:      "catppuccin mocha ST",
			reply:     "\x1b]11;rgb:1e1e/1e1e/2e2e\x1b\\",
			wantOK:    true,
			wantLight: false,
			wantR:     30,
		},
		{
			name:      "catppuccin latte BEL",
			reply:     "\x1b]11;rgb:efef/f1f1/f5f5\x07",
			wantOK:    true,
			wantLight: true,
			wantR:     239,
		},
		{
			name:      "8-bit hex components",
			reply:     "\x1b]11;rgb:ff/ff/ff\x1b\\",
			wantOK:    true,
			wantLight: true,
			wantR:     255,
		},
		{
			name:   "empty reply",
			reply:  "",
			wantOK: false,
		},
		{
			name:   "malformed channels",
			reply:  "\x1b]11;rgb:1234/5678\x1b\\",
			wantOK: false,
		},
		{
			name:   "invalid hex",
			reply:  "\x1b]11;rgb:zzzz/0000/0000\x1b\\",
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseOSC11BG(tc.reply)
			if ok != tc.wantOK {
				t.Fatalf("parseOSC11BG(%q) ok = %v, want %v", tc.reply, ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if got.isLight() != tc.wantLight {
				t.Errorf("isLight(%+v) = %v, want %v", got, got.isLight(), tc.wantLight)
			}
			if math.Abs(got.r-tc.wantR) > 1.0 {
				t.Errorf("r = %.1f, want %.1f", got.r, tc.wantR)
			}
		})
	}
}

func TestPaletteForBackground(t *testing.T) {
	cases := []struct {
		name          string
		bg            rgbColor
		hasBG         bool
		noColor       bool
		wantTrueColor bool
		wantLightFG   bool
	}{
		{
			name:          "dark bg gets light fg",
			bg:            rgbColor{30, 30, 46},
			hasBG:         true,
			wantTrueColor: true,
			wantLightFG:   true,
		},
		{
			name:          "light bg gets dark fg",
			bg:            rgbColor{239, 241, 245},
			hasBG:         true,
			wantTrueColor: true,
			wantLightFG:   false,
		},
		{
			name:          "unknown bg falls back to ANSI SGR",
			hasBG:         false,
			wantTrueColor: false,
		},
		{
			name:          "NO_COLOR forces ANSI SGR",
			bg:            rgbColor{30, 30, 46},
			hasBG:         true,
			noColor:       true,
			wantTrueColor: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := paletteForBackground(tc.bg, tc.hasBG, tc.noColor)
			if got.trueColor != tc.wantTrueColor {
				t.Fatalf("trueColor = %v, want %v", got.trueColor, tc.wantTrueColor)
			}
			if got.trueColor && got.fg.isLight() != tc.wantLightFG {
				t.Errorf("fg.isLight() = %v, want %v (fg=%+v)", got.fg.isLight(), tc.wantLightFG, got.fg)
			}
		})
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lockedBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

func TestChaseSpinnerLifecycle(t *testing.T) {
	var out lockedBuffer
	pal := paletteForBackground(rgbColor{30, 30, 46}, true, false)
	sp := newChaseSpinner(&out, pal, 5*time.Millisecond, "creating sandbox work")

	time.Sleep(20 * time.Millisecond)
	sp.SetStep("starting rex server")
	time.Sleep(20 * time.Millisecond)

	// Stop must be idempotent and leave zero trailing writes.
	sp.Stop()
	sp.Stop()
	lenAtStop := out.Len()
	time.Sleep(20 * time.Millisecond)
	if out.Len() != lenAtStop {
		t.Fatalf("wrote %d bytes after Stop()", out.Len()-lenAtStop)
	}

	s := out.String()
	if !strings.Contains(s, "\x1b[?25l") || !strings.HasSuffix(s, "\x1b[?25h\x1b[?2026l") {
		t.Errorf("spinner did not hide and restore cursor cleanly")
	}
	if !strings.Contains(s, "starting rex server") {
		t.Errorf("updated step label never rendered")
	}
	hasBraille := false
	for _, r := range s {
		if r >= 0x2801 && r <= 0x28ff {
			hasBraille = true
			break
		}
	}
	if !hasBraille {
		t.Errorf("expected Braille glyph dots in spinner output")
	}
	// Never show elapsed seconds like "(1.2s)" or "[  0.7s]" in the TTY spinner.
	if matched := regexp.MustCompile(`\([0-9]+\.[0-9]s\)|\[[ 0-9]+\.[0-9]s\]`).FindString(s); matched != "" {
		t.Errorf("unexpected elapsed-time counter %q in spinner output", matched)
	}
}
