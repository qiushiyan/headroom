package app

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/qiushiyan/headroom/internal/render"
)

func testPrinter(buf *strings.Builder) *framePrinter {
	return &framePrinter{out: buf}
}

func frameLines(n int) []string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d", i)
	}
	return lines
}

// The duplicated-board bug: a frame taller than the terminal cannot be moved
// back over (the cursor stops at the top row), so every redraw would scroll
// its overflow into scrollback. The printer must never emit more rows than
// the screen holds, and must move up exactly the rows it last printed.
func TestFrameTallerThanTerminalIsCutToFit(t *testing.T) {
	var buf strings.Builder
	fp := testPrinter(&buf)

	fp.print(frameLines(13), 80, 8)
	first := buf.String()
	if got := strings.Count(first, "\r\n"); got != 7 {
		t.Fatalf("first frame advanced %d rows on an 8-row terminal, want 7", got)
	}
	if strings.Contains(first, "line 8") {
		t.Fatalf("first frame kept rows past the screen: %q", first)
	}

	buf.Reset()
	fp.print(frameLines(13), 80, 8)
	second := buf.String()
	if !strings.HasPrefix(second, "\r\x1b[7A") {
		t.Fatalf("second frame must move up over the 8 rows actually printed, got %q", second)
	}
	if got := strings.Count(second, "\r\n"); got != 7 {
		t.Fatalf("second frame advanced %d rows, want 7", got)
	}
}

// A one-row terminal is the degenerate frame: one line, rewritten in place.
// Scrolling is impossible only if the printer never emits a newline at all.
func TestOneRowTerminalNeverScrolls(t *testing.T) {
	var buf strings.Builder
	fp := testPrinter(&buf)
	for range 3 {
		fp.print(frameLines(5), 80, 1)
	}
	out := buf.String()
	if strings.Contains(out, "\n") {
		t.Fatalf("a one-row terminal must never see a newline, got %q", out)
	}
	if !strings.Contains(out, "line 0") || strings.Contains(out, "line 1") {
		t.Fatalf("a one-row terminal shows exactly the first line, got %q", out)
	}
}

// A shrinking frame must clear the rows the taller one still occupies, and
// the next move-up must count the new frame, not the old.
func TestShrinkingFrameClearsItsLeftovers(t *testing.T) {
	var buf strings.Builder
	fp := testPrinter(&buf)
	fp.print(frameLines(10), 80, 24)

	buf.Reset()
	fp.print(frameLines(4), 80, 24)
	if out := buf.String(); !strings.Contains(out, "\x1b[J") {
		t.Fatalf("shrunk frame must clear below its last line, got %q", out)
	}

	buf.Reset()
	fp.print(frameLines(4), 80, 24)
	if out := buf.String(); !strings.HasPrefix(out, "\r\x1b[3A") {
		t.Fatalf("move-up must count the shrunk frame, got %q", out)
	}
}

// A narrowing terminal may rewrap the previous frame's rows (reflow), and a
// height now below the frame leaves no room to move back over it — both
// falsify prev, so the printer must repaint from a cleared screen rather
// than move up a broken count.
func TestResizeThatFalsifiesPrevRepaintsFromClearedScreen(t *testing.T) {
	cases := []struct {
		name string
		w, h int
	}{
		{"narrower", 60, 24},
		{"shorter than frame", 80, 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf strings.Builder
			fp := testPrinter(&buf)
			fp.print(frameLines(10), 80, 24)

			buf.Reset()
			fp.print(frameLines(10), tc.w, tc.h)
			out := buf.String()
			if !strings.HasPrefix(out, "\x1b[H\x1b[J") {
				t.Fatalf("resize must home and clear before repainting, got %q", out)
			}
			if strings.Contains(out, "\x1b[9A") {
				t.Fatalf("resize must not trust the stale row count, got %q", out)
			}
		})
	}
}

// Growing wider never rewraps a width-clipped line, so it keeps the cheap
// in-place path: no clear-screen, plain move-up.
func TestWideningKeepsTheInPlaceRedraw(t *testing.T) {
	var buf strings.Builder
	fp := testPrinter(&buf)
	fp.print(frameLines(10), 80, 24)

	buf.Reset()
	fp.print(frameLines(10), 120, 24)
	out := buf.String()
	if strings.Contains(out, "\x1b[H") {
		t.Fatalf("widening must not force a clear-screen repaint, got %q", out)
	}
	if !strings.HasPrefix(out, "\r\x1b[9A") {
		t.Fatalf("widening keeps the move-up redraw, got %q", out)
	}
}

// The picker refuses to open on a tty that reports no size; geometry's
// assumption exists for a size that goes unreadable mid-session, where it
// bounds the damage instead of trusting an unknown screen.
func TestGeometryAssumesConservativelyWhenTheSizeVanishes(t *testing.T) {
	cases := []struct {
		name string
		w, h int
		err  error
	}{
		{"zero size", 0, 0, nil},
		{"error", 0, 0, fmt.Errorf("ioctl failed")},
		{"negative", -1, 24, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fp := &framePrinter{size: func() (int, int, error) { return tc.w, tc.h, tc.err }}
			if w, h := fp.geometry(); w != assumeWidth || h != assumeHeight {
				t.Fatalf("geometry() = %d×%d, want the assumed %d×%d", w, h, assumeWidth, assumeHeight)
			}
		})
	}
}

// finish steps below the frame exactly once, so cooked-mode output lands on
// its own row while the last frame stays on screen — and closes the printer,
// so a draw racing the close cannot write behind it.
func TestFinishStepsBelowTheFrameOnce(t *testing.T) {
	var buf strings.Builder
	fp := testPrinter(&buf)
	fp.print(frameLines(3), 80, 24)
	buf.Reset()
	fp.finish()
	fp.finish()
	if got := buf.String(); got != "\r\n" {
		t.Fatalf("finish writes one row step, got %q", got)
	}
	fp.print(frameLines(3), 80, 24)
	if got := buf.String(); got != "\r\n" {
		t.Fatalf("print after finish must write nothing, got %q", got)
	}
}

// A signal delivers finish from its own goroutine while the main loop may be
// mid-print. Whatever the interleaving, the output must end the moment
// finish ran: empty (finish won before any frame) or finish's own row step —
// never frame bytes after it, which would glue the dying process's shell
// prompt to a newline-less line. Run under -race, this also pins the
// synchronization itself.
func TestFinishRacingPrintAlwaysEndsTheOutput(t *testing.T) {
	var buf strings.Builder
	fp := testPrinter(&buf)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			fp.print(frameLines(3), 80, 24)
		}
	}()
	fp.finish()
	<-done
	out := buf.String()
	if out != "" && !strings.HasSuffix(out, "\r\n") {
		t.Fatalf("output continued past finish: %q", out[max(0, len(out)-40):])
	}
}

// With room for only one line, every section's figures remain reachable.
// As space returns, restore the headings above them before the footer.
func TestBoardWindowRanksHeaderBetweenBodyAndFooter(t *testing.T) {
	for _, header := range [][]string{nil, {"vendor"}, {"vendor", "columns"}} {
		b := render.Board{Header: header, Groups: [][]string{frameLines(10)}}
		for h := 1; h <= 15; h++ {
			frame, top, scrolls, footer := boardWindow([]render.Board{b}, 100, h)
			heads := min(len(header), h-1)
			if footer != (h >= len(header)+3) || scrolls != (h < len(header)+12) {
				t.Fatalf("h=%d header=%v: footer=%v scrolls=%v", h, header, footer, scrolls)
			}
			room := h
			if footer {
				room -= 2
			}
			wantTop := max(0, 10+heads-room)
			if top != wantTop || len(frame) > room || frame[len(frame)-1] != "line 9" ||
				!slices.Equal(frame[:heads], header[:heads]) {
				t.Fatalf("h=%d header=%v: top=%d want %d, frame=%v", h, header, top, wantTop, frame)
			}
		}
	}
}

func TestBoardWindowKeepsTheRightHeadingsAcrossSections(t *testing.T) {
	boards := []render.Board{
		{Header: []string{"Claude Code", "weekly"}, Groups: [][]string{{"c1", "c2"}}},
		{Header: []string{"Codex", "primary"}, Groups: [][]string{{"x1", "x2"}}},
		{Header: []string{"Antigravity", "Gemini"}, Groups: [][]string{{"g1"}}},
	}
	// Eleven lines of data and headings plus the footer fit in thirteen
	// rows if the gaps give way. Growing the screen resets the scroll.
	if frame, top, scrolls, _ := boardWindow(boards, 4, 13); top != 0 || scrolls || len(frame) != 11 || frame[10] != "g1" {
		t.Fatalf("should fit all three without scrolling: %v", frame)
	}
	for h := 1; h <= 16; h++ {
		var seen []string
		for i := -1; i <= 5; i++ {
			frame, top, _, footer := boardWindow(boards, i, h)
			size := len(frame)
			if footer {
				size += 2
			}
			if size > h || top < 0 || top > max(0, i) {
				t.Fatalf("h=%d i=%d top=%d frame=%v", h, i, top, frame)
			}
			first := []string{"c1", "c2", "x1", "x2", "g1"}[top]
			heading := boards[top/2].Header
			n := min(h-1, len(heading))
			if !slices.Equal(frame[:n], heading[:n]) || frame[n] != first {
				t.Fatalf("h=%d top=%d: want %v above %s, got %v", h, top, heading[:n], first, frame)
			}
			seen = append(seen, frame...)
		}
		for _, row := range []string{"c1", "c2", "x1", "x2", "g1"} {
			if !slices.Contains(seen, row) {
				t.Errorf("h=%d: %s unreachable", h, row)
			}
		}
	}
}
