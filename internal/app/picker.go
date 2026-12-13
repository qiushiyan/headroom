package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/qiushiyan/headroom/internal/accountstate"
	"github.com/qiushiyan/headroom/internal/config"
	"github.com/qiushiyan/headroom/internal/render"
	"github.com/qiushiyan/headroom/internal/tui"
)

// isCancelKey is the "get me out" chord set that closes the board: esc, q,
// ctrl-c, ctrl-d.
func isCancelKey(k tui.Key) bool {
	return k.Kind == tui.KeyEsc ||
		k == tui.Key{Kind: tui.KeyRune, Rune: 'q'} ||
		k == tui.Key{Kind: tui.KeyCtrl, Rune: 'c'} ||
		k == tui.Key{Kind: tui.KeyCtrl, Rune: 'd'}
}

// notActionable counts accounts whose displayed figures are not grounds for a
// choice — the account isn't usable, its numbers are too old, or a limit
// window has rolled over since they were taken. The picker warns rather than
// hides: old numbers are useful context, but choosing on them is the mistake
// worth naming.
//
// The two reasons are counted apart because they are said apart: an account
// the vendor has blocked is not "too old", and calling it that would send the
// user to refresh figures that are perfectly current.
func notActionable(list []accountstate.Account, now int64) (blocked, stale int) {
	for _, d := range list {
		switch {
		case d.View.Obs == nil || d.View.Actionable(now):
		case d.View.Blocked():
			blocked++
		default:
			stale++
		}
	}
	return blocked, stale
}

// The picker scrolls all vendors together. Each section refreshes on its
// own schedule, with one shared clock for presence.
//
// The board is read-only: no key on it records routing or starts a session.
// Its enter once pinned the selected row, and a stray enter on a board opened
// only to read it took every later bare launch out of automatic placement. An
// account is chosen by naming it for one launch (`launch --account`, a shell's
// x-<name>); every other launch is placed.
type picker struct {
	sections []*section
	events   chan sectionEvent
	top      int // first body row in view, across all sections
	p        render.Palette
	fp       *framePrinter
	layout   render.Layout
	lastKey  time.Time // presence

	// now is the board's clock, the one its sections read too; nil is the wall
	// clock.
	now func() time.Time
}

func (ui *picker) clock() time.Time {
	if ui.now != nil {
		return ui.now()
	}
	return time.Now()
}

func runPicker(std Streams, term Terminal, scopes []config.Scope, layout render.Layout, deps BoardDeps) error {
	t, err := tui.Open()
	if err != nil {
		return err
	}
	defer t.Close()

	ctx, cancel := context.WithCancel(context.Background())
	// Cancelling on the way out stops in-flight fetches from outliving the
	// picker; their claims are already durable, so nothing is double-spent.
	defer cancel()

	ui := &picker{
		p:       render.NewPalette(true),
		fp:      &framePrinter{out: std.Out, size: term.Size},
		layout:  layout,
		lastKey: time.Now(),
	}
	for _, scope := range scopes {
		ui.sections = append(ui.sections, newSection(scope, deps))
	}
	// Every exit — a quit key, the deferred Close, a signal death — steps
	// below the newline-less frame through the same once-guarded path.
	t.OnClose(ui.fp.finish)
	ui.start(ctx)
	ui.draw()

	tick := time.NewTicker(time.Second)
	defer tick.Stop()

	for !ui.step(ctx, tick.C, t.Events()) {
		ui.draw()
	}
	// Closing a board that could not have recorded anything is its ordinary
	// end, so it exits 0.
	t.Close()
	return nil
}

func (ui *picker) start(ctx context.Context) {
	ui.events = make(chan sectionEvent)
	for _, sec := range ui.sections {
		sec.events = ui.events
		sec.now = ui.now
		sec.startRound(ctx, false)
	}
}

// step applies one result, tick or key. Scroll position affects only draw.
func (ui *picker) step(ctx context.Context, tick <-chan time.Time, keys <-chan tui.Key) (quit bool) {
	select {
	case ev := <-ui.events:
		ev.section.receive(ev.result, ev.open)
	case <-tick:
		for _, sec := range ui.sections {
			sec.tick(ctx, ui.lastKey)
		}
	case k := <-keys:
		ui.lastKey = ui.clock()
		switch {
		case k.Kind == tui.KeyUp || k == tui.Key{Kind: tui.KeyRune, Rune: 'k'}:
			ui.top--
		case k.Kind == tui.KeyDown || k == tui.Key{Kind: tui.KeyRune, Rune: 'j'}:
			ui.top++
		case k == tui.Key{Kind: tui.KeyRune, Rune: 'r'}:
			for _, sec := range ui.sections {
				sec.refresh(ctx)
			}
		case isCancelKey(k):
			return true
		}
	}
	return false
}

func (ui *picker) draw() {
	// One geometry reading builds and prints the frame, even during a resize.
	w, h := ui.fp.geometry()
	ui.fp.print(ui.frame(w, h), w, h)
}

func (ui *picker) frame(w, h int) []string {
	now := ui.clock()
	boards := make([]render.Board, len(ui.sections))
	for i, sec := range ui.sections {
		sec.markAt(now)
		rows := views(sec.accounts())
		if len(boards) == 1 {
			boards[i] = ui.p.Board(rows, now.Unix(), ui.layout, w)
			continue
		}
		b := ui.p.Table(rows, now.Unix(), ui.layout, w)
		title := ui.p.Bold + sec.scope.Vendor.Title() + ui.p.Rst
		title += "  " + ui.p.Dim + sec.refreshStatus(ui.lastKey) + ui.p.Rst
		b.Header = append([]string{title}, b.Header...)
		boards[i] = b
	}

	frame, top, scrolls, footer := boardWindow(boards, ui.top, h)
	ui.top = top
	for i, line := range frame {
		if line != "" {
			frame[i] = "  " + line
		}
	}
	if footer {
		frame = append(frame, "", ui.p.Dim+ui.status(now, scrolls)+ui.p.Rst)
	}
	return frame
}

// status gives warnings once across the board. A single vendor has no
// heading, so its refresh state stays in the footer.
func (ui *picker) status(now time.Time, scrolls bool) string {
	var parts []string
	if len(ui.sections) == 1 {
		if s := ui.sections[0].refreshStatus(ui.lastKey); s != "" {
			parts = append(parts, s)
		}
	}
	var primaryRefused bool
	var blocked, stale int
	for _, sec := range ui.sections {
		primaryRefused = primaryRefused || sec.scope.PrimaryLaunchRefused()
		b, s := notActionable(sec.accounts(), now.Unix())
		blocked += b
		stale += s
	}
	if primaryRefused {
		parts = append(parts, "HEADROOM_HOME set — primary launches refuse")
	}
	if blocked > 0 {
		parts = append(parts, fmt.Sprintf("%d blocked by the vendor", blocked))
	}
	if stale > 0 {
		parts = append(parts, fmt.Sprintf("%d too old to pick on", stale))
	}
	if scrolls {
		parts = append(parts, "↑/↓ scroll")
	}
	parts = append(parts, "r refresh", "q quit")
	if len(ui.sections) > 1 && ui.layout == render.LayoutCompact {
		parts = append(parts, "→ next launch")
	}
	return strings.Join(parts, " · ")
}
