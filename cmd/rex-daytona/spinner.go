package main

import (
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

type glyphPt struct{ x, y float64 }
type glyphQuad [4]glyphPt

// Exact 8 geometric bars from Daytona's glyph (275x287), ordered clockwise around center.
var daytonaBars = [8]glyphQuad{
	{{54.445, 48.434}, {88.634, 48.434}, {88.634, 131.057}, {54.445, 131.057}},
	{{88.634, 84.613}, {173.246, 0.000}, {197.422, 24.175}, {112.809, 108.788}},
	{{148.464, 74.076}, {262.426, 74.076}, {262.426, 108.265}, {148.464, 108.265}},
	{{174.106, 132.440}, {198.281, 108.265}, {274.835, 184.819}, {250.660, 208.994}},
	{{174.106, 168.094}, {208.294, 168.094}, {208.294, 270.660}, {174.106, 270.660}},
	{{150.454, 193.736}, {174.629, 217.911}, {106.133, 286.407}, {81.958, 262.232}},
	{{14.558, 193.736}, {114.275, 193.736}, {114.275, 227.925}, {14.558, 227.925}},
	{{24.175, 105.102}, {89.157, 170.084}, {64.982, 194.259}, {0.000, 129.277}},
}

const (
	daytonaCX    = 137.4
	daytonaCY    = 143.2
	daytonaScale = 148.0

	spinnerCols = 10
	spinnerRows = 5
	spinnerFPS  = 60
)

// Braille dot bits indexed by [dy 0..3][dx 0..1].
var brailleBit = [4][2]rune{
	{0x01, 0x08},
	{0x02, 0x10},
	{0x04, 0x20},
	{0x40, 0x80},
}

// Precomputed cell geometry for the static upright Daytona glyph.
// Each cell records its Braille bitmask and how many subpixels hit each of the 8 bars.
type glyphCell struct {
	mask rune
	hits [8]uint8
	sum  uint8
}

var precomputedGlyph = buildStaticGlyph(spinnerCols, spinnerRows)

func buildStaticGlyph(cols, rows int) [][]glyphCell {
	pxW := cols * 2
	pxH := rows * 4

	var norm [8]glyphQuad
	for i, q := range daytonaBars {
		for k, v := range q {
			norm[i][k] = glyphPt{
				x: (v.x - daytonaCX) / daytonaScale,
				y: (v.y - daytonaCY) / daytonaScale,
			}
		}
	}

	grid := make([][]glyphCell, rows)
	for r := 0; r < rows; r++ {
		grid[r] = make([]glyphCell, cols)
		for c := 0; c < cols; c++ {
			var cell glyphCell
			for dy := 0; dy < 4; dy++ {
				py := r*4 + dy
				ny := (float64(py)+0.5)/float64(pxH)*2.16 - 1.08
				for dx := 0; dx < 2; dx++ {
					px := c*2 + dx
					nx := (float64(px)+0.5)/float64(pxW)*2.16 - 1.08
					p := glyphPt{nx, ny}
					for bi := 0; bi < 8; bi++ {
						if pointInGlyphQuad(p, norm[bi]) {
							cell.mask |= brailleBit[dy][dx]
							cell.hits[bi]++
							cell.sum++
							break
						}
					}
				}
			}
			grid[r][c] = cell
		}
	}
	return grid
}

func pointInGlyphQuad(p glyphPt, q glyphQuad) bool {
	var pos, neg int
	for i := 0; i < 4; i++ {
		a := q[i]
		b := q[(i+1)%4]
		cross := (b.x-a.x)*(p.y-a.y) - (b.y-a.y)*(p.x-a.x)
		if cross > 0 {
			pos++
		} else if cross < 0 {
			neg++
		}
	}
	return pos == 0 || neg == 0
}

type rgbColor struct{ r, g, b float64 }

func (c rgbColor) isLight() bool {
	return (0.2126*c.r+0.7152*c.g+0.0722*c.b)/255.0 > 0.5
}

func lerpRGB(a, b rgbColor, t float64) rgbColor {
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	return rgbColor{
		r: a.r + (b.r-a.r)*t,
		g: a.g + (b.g-a.g)*t,
		b: a.b + (b.b-a.b)*t,
	}
}

type spinnerPalette struct {
	trueColor bool
	fg        rgbColor
	bg        rgbColor
}

// paletteForBackground chooses an adaptive true-color ramp for a known terminal
// background, or falls back to default-foreground SGR attributes when unknown or
// NO_COLOR is set so dark and light terminals both stay readable.
func paletteForBackground(bg rgbColor, hasBG bool, noColor bool) spinnerPalette {
	if noColor || !hasBG {
		return spinnerPalette{trueColor: false}
	}
	fg := rgbColor{240, 244, 255}
	if bg.isLight() {
		fg = rgbColor{20, 20, 28}
	}
	return spinnerPalette{trueColor: true, fg: fg, bg: bg}
}

// parseOSC11BG parses an OSC 11 response such as "\x1b]11;rgb:1e1e/1e1e/2e2e\x1b\\".
func parseOSC11BG(reply string) (rgbColor, bool) {
	idx := strings.Index(reply, "rgb:")
	if idx < 0 {
		return rgbColor{}, false
	}
	rest := reply[idx+4:]
	// Trim terminator (\x07, \x1b\\, or trailing bytes).
	for i := 0; i < len(rest); i++ {
		if rest[i] == '\x07' || rest[i] == '\x1b' || rest[i] == '\r' || rest[i] == '\n' {
			rest = rest[:i]
			break
		}
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 3 {
		return rgbColor{}, false
	}
	var vals [3]float64
	for i, p := range parts {
		if len(p) == 0 || len(p) > 4 {
			return rgbColor{}, false
		}
		v, err := strconv.ParseUint(p, 16, 16)
		if err != nil {
			return rgbColor{}, false
		}
		maxVal := float64((uint32(1) << (4 * len(p))) - 1)
		vals[i] = float64(v) / maxVal * 255.0
	}
	return rgbColor{vals[0], vals[1], vals[2]}, true
}

func detectTerminalPalette() spinnerPalette {
	if os.Getenv("NO_COLOR") != "" {
		return paletteForBackground(rgbColor{}, false, true)
	}
	if bg, ok := queryOSC11BG(); ok {
		return paletteForBackground(bg, true, false)
	}
	if v := os.Getenv("COLORFGBG"); v != "" {
		parts := strings.Split(v, ";")
		last := parts[len(parts)-1]
		switch last {
		case "15", "7":
			return paletteForBackground(rgbColor{248, 248, 250}, true, false)
		case "0":
			return paletteForBackground(rgbColor{24, 24, 34}, true, false)
		}
	}
	return paletteForBackground(rgbColor{}, false, false)
}

func queryOSC11BG() (rgbColor, bool) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return rgbColor{}, false
	}
	defer tty.Close()

	var orig syscall.Termios
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, tty.Fd(), uintptr(ioctlGetTermios), uintptr(unsafe.Pointer(&orig))); errno != 0 {
		return rgbColor{}, false
	}
	raw := orig
	raw.Lflag &^= syscall.ECHO | syscall.ICANON
	raw.Cc[syscall.VMIN] = 0
	raw.Cc[syscall.VTIME] = 1 // 100ms read timeout
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, tty.Fd(), uintptr(ioctlSetTermios), uintptr(unsafe.Pointer(&raw))); errno != 0 {
		return rgbColor{}, false
	}
	defer syscall.Syscall(syscall.SYS_IOCTL, tty.Fd(), uintptr(ioctlSetTermios), uintptr(unsafe.Pointer(&orig)))

	if _, err := tty.WriteString("\x1b]11;?\x1b\\"); err != nil {
		return rgbColor{}, false
	}
	buf := make([]byte, 64)
	n, err := tty.Read(buf)
	if err != nil || n == 0 {
		return rgbColor{}, false
	}
	return parseOSC11BG(string(buf[:n]))
}

func isTTYWriter(w io.Writer) bool {
	if os.Getenv("TERM") == "dumb" {
		return false
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

func renderChaseFrame(elapsedSec float64, step string, pal spinnerPalette, first bool) string {
	wavePos := math.Mod(elapsedSec*5.5, 8.0)
	var barIntensity [8]float64
	for i := 0; i < 8; i++ {
		d := math.Mod(wavePos-float64(i)+8.0, 8.0)
		if d < 1.0 {
			barIntensity[i] = 1.0
		} else {
			barIntensity[i] = 0.22 + 0.78*math.Exp(-(d-1.0)*0.72)
		}
	}

	var out strings.Builder
	out.WriteString("\x1b[?2026h") // synchronized update start
	if !first {
		fmt.Fprintf(&out, "\x1b[%dA", spinnerRows)
	}
	midRow := spinnerRows / 2
	for r := 0; r < spinnerRows; r++ {
		out.WriteString("\r\x1b[2K  ")
		for c := 0; c < spinnerCols; c++ {
			cell := precomputedGlyph[r][c]
			if cell.mask == 0 {
				out.WriteByte(' ')
				continue
			}
			var sumI float64
			for bi := 0; bi < 8; bi++ {
				if cell.hits[bi] > 0 {
					sumI += float64(cell.hits[bi]) * barIntensity[bi]
				}
			}
			intensity := sumI / float64(cell.sum)
			ch := rune(0x2800) + cell.mask
			if !pal.trueColor {
				if intensity > 0.75 {
					out.WriteString("\x1b[1m")
					out.WriteRune(ch)
					out.WriteString("\x1b[0m")
				} else if intensity < 0.45 {
					out.WriteString("\x1b[2m")
					out.WriteRune(ch)
					out.WriteString("\x1b[0m")
				} else {
					out.WriteRune(ch)
				}
			} else {
				col := lerpRGB(pal.bg, pal.fg, 0.18+0.82*intensity)
				fmt.Fprintf(&out, "\x1b[38;2;%d;%d;%dm%c\x1b[0m",
					int(math.Round(col.r)), int(math.Round(col.g)), int(math.Round(col.b)), ch)
			}
		}
		if r == midRow && step != "" {
			fmt.Fprintf(&out, "   \x1b[1m%s\x1b[0m", step)
		}
		out.WriteByte('\n')
	}
	out.WriteString("\x1b[?2026l") // synchronized update end
	return out.String()
}

type chaseSpinner struct {
	w        io.Writer
	pal      spinnerPalette
	interval time.Duration

	mu      sync.Mutex
	step    string
	drawn   bool
	stopped bool

	stopCh chan struct{}
	doneCh chan struct{}
	once   sync.Once
}

func newChaseSpinner(w io.Writer, pal spinnerPalette, interval time.Duration, initialStep string) *chaseSpinner {
	if interval <= 0 {
		interval = time.Second / spinnerFPS
	}
	s := &chaseSpinner{
		w:        w,
		pal:      pal,
		interval: interval,
		step:     initialStep,
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
	}
	go s.run()
	return s
}

func (s *chaseSpinner) SetStep(step string) {
	s.mu.Lock()
	s.step = step
	s.mu.Unlock()
}

func (s *chaseSpinner) Stop() {
	s.once.Do(func() {
		close(s.stopCh)
		<-s.doneCh
	})
}

func (s *chaseSpinner) run() {
	defer close(s.doneCh)
	start := time.Now()
	_, _ = io.WriteString(s.w, "\x1b[?25l") // hide cursor

	draw := func(now time.Time) {
		s.mu.Lock()
		step := s.step
		first := !s.drawn
		s.drawn = true
		s.mu.Unlock()
		_, _ = io.WriteString(s.w, renderChaseFrame(now.Sub(start).Seconds(), step, s.pal, first))
	}

	draw(start)
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()

	for {
		select {
		case <-s.stopCh:
			s.clear()
			return
		case now := <-ticker.C:
			draw(now)
		}
	}
}

func (s *chaseSpinner) clear() {
	var out strings.Builder
	out.WriteString("\x1b[?2026h")
	s.mu.Lock()
	drawn := s.drawn
	s.mu.Unlock()
	if drawn {
		fmt.Fprintf(&out, "\x1b[%dA", spinnerRows)
		for i := 0; i < spinnerRows; i++ {
			out.WriteString("\r\x1b[2K\n")
		}
		fmt.Fprintf(&out, "\x1b[%dA\r", spinnerRows)
	}
	out.WriteString("\x1b[?25h\x1b[?2026l") // restore cursor
	_, _ = io.WriteString(s.w, out.String())
}
