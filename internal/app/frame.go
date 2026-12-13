package app

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/qiushiyan/headroom/internal/render"
)

// Geometry assumed when the terminal reports no usable size — a rare tty
// answers 0×0 without an error. The historical 80×24: a wrong guess costs
// cosmetic truncation, while trusting an unknown height costs unbounded
// scrollback duplication.
const (
	assumeWidth  = 80
	assumeHeight = 24
)

// framePrinter redraws a frame in place: move up over the previous frame and
// rewrite every line (\x1b[2K clears remnants of longer ones; \x1b[J before
// the last line clears rows a taller previous frame still occupies). The
// move-up arithmetic holds only while every printed line is one physical row
// still standing where it was printed, so three guards protect it. Lines are
// clipped to the terminal width — a wrapped line would occupy two rows. A
// frame is cut to the terminal height — the cursor cannot move above the
// screen, so a taller frame would scroll on every redraw and push a copy of
// its top into scrollback each time (the duplicated-board bug); the last line
// carries no trailing newline, which is what lets a frame of exactly the
// screen's height (a one-row terminal included) redraw without ever
// scrolling. And a resize that could have rewrapped the previous frame's
// rows — the terminal narrowed, or shrank below the frame — falsifies prev,
// so the printer repaints from a cleared screen instead of moving up a count
// the resize just broke.
type framePrinter struct {
	// The mutex is the signal path's seam: finish runs inside the terminal's
	// close, which a signal delivers from its own goroutine while the main
	// loop may be mid-print. Serialized, and closed checked under the lock,
	// a draw can never write after the close began — an unsynchronized
	// interleaving could put a newline-less frame after finish's step-below
	// and glue the dying process's shell prompt to it.
	mu     sync.Mutex
	prev   int
	w      int // width the previous frame was printed at
	closed bool

	// out is the terminal frames are drawn on, and size its geometry.
	out  io.Writer
	size func() (w, h int, err error)
}

// geometry is the one reading a frame is built and printed from — the layout
// windows to it and print receives the same snapshot, so a resize landing
// between the two cannot hand the printer a frame fitted to a screen that no
// longer exists. The picker refuses to open on a tty that reports no size;
// the assumed geometry is the safety net for a size that goes unreadable
// mid-session, bounding the damage instead of trusting an unknown screen.
func (f *framePrinter) geometry() (w, h int) {
	w, h, err := f.size()
	if err != nil || w <= 0 || h <= 0 {
		return assumeWidth, assumeHeight
	}
	return w, h
}

func (f *framePrinter) print(lines []string, width, height int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	out := f.out
	var b strings.Builder
	// prev counts physical rows, and only these two resizes can change how
	// many rows the old frame occupies: narrowing rewraps them in a
	// reflowing terminal, and a height below the frame leaves no room to
	// move back over it. Growing wider never rewraps a clipped line, so it
	// keeps the cheap in-place path.
	if f.prev > 0 && (width < f.w || f.prev > height) {
		b.WriteString("\x1b[H\x1b[J")
		f.prev = 0
	}
	f.w = width
	if len(lines) > height {
		lines = lines[:height]
	}
	// The leading \r also clears a pending-wrap state a full-width last line
	// left behind, so the move-up counts whole rows.
	b.WriteString("\r")
	if f.prev > 1 {
		fmt.Fprintf(&b, "\x1b[%dA", f.prev-1)
	}
	writeRows(&b, lines, width)
	io.WriteString(out, b.String())
	f.prev = len(lines)
}

// writeRows writes lines as physical rows from where the cursor stands: each
// clipped to width and cleared before it is written, and every row but the
// last ending in a newline. The last carries none — a newline after it would
// scroll a frame of exactly the screen's height by one row on every draw,
// and its top row with it. The board draws through it, moving up over its
// previous frame.
func writeRows(b *strings.Builder, lines []string, width int) {
	for i, s := range lines {
		s = render.Clip(s, width)
		if i == len(lines)-1 {
			// Clear-below runs from the start of the last row, before its
			// text: it erases both this row and every row a taller previous
			// frame left underneath, and running it here rather than after
			// the write keeps a full-width line's pending wrap from putting
			// the erase on top of the line's own last cell.
			b.WriteString("\x1b[J" + s)
		} else {
			b.WriteString("\x1b[2K" + s + "\r\n")
		}
	}
}

// finish steps below the frame so cooked-mode output — the selection line,
// the shell's next prompt — starts on its own row, and closes the printer:
// nothing draws after it. The frame itself stays on screen: a quit board
// lingering in the terminal is this surface's contract.
func (f *framePrinter) finish() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	f.closed = true
	if f.prev == 0 {
		return
	}
	io.WriteString(f.out, "\r\n")
	f.prev = 0
}

// boardWindow scrolls by body row. Each row can be the first one on
// screen, with its own vendor's heading and columns pinned above it.
// At a section boundary a single key skips the gap and the new headings.
// Give a short screen a row of data first, then headings, then the footer.
func boardWindow(boards []render.Board, top, h int) (frame []string, first int, scrolls, footer bool) {
	type anchor struct {
		start  int // where the header fits immediately above this row
		header []string
	}
	var rows []anchor
	var lines []string
	headerHeight, headings := 0, 0
	for _, b := range boards {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		header := b.Header[:min(len(b.Header), h-1)]
		headerHeight = max(headerHeight, len(header))
		headings += len(header)
		lines = append(lines, header...)
		for _, line := range b.Body() {
			if line != "" {
				rows = append(rows, anchor{len(lines) - len(header), header})
			}
			lines = append(lines, line)
		}
	}

	const footerHeight = 2
	footer = h >= headerHeight+1+footerHeight
	if footer {
		h -= footerHeight
	}
	// Prefer seeing every vendor over keeping blank lines between groups.
	if len(boards) > 1 && len(lines) > h && headings+len(rows) <= h {
		return slices.DeleteFunc(lines, func(s string) bool { return s == "" }), 0, false, footer
	}
	if len(lines) <= h || len(rows) == 0 {
		return lines[:min(h, len(lines))], 0, false, footer
	}

	// Stop at the first position that shows the last row. A resize or a
	// shorter round can move that position back up the board.
	top = max(0, min(top, len(rows)-1))
	for top > 0 && rows[top-1].start+h >= len(lines) {
		top--
	}
	a := rows[top]
	frame = lines[a.start:min(a.start+h, len(lines))]
	copy(frame, a.header)
	return frame, top, true, footer
}
