package app

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiushiyan/headroom/internal/accounts"
	"github.com/qiushiyan/headroom/internal/accountstate"
	"github.com/qiushiyan/headroom/internal/config"
	"github.com/qiushiyan/headroom/internal/refresh"
	"github.com/qiushiyan/headroom/internal/render"
	"github.com/qiushiyan/headroom/internal/round"
	"github.com/qiushiyan/headroom/internal/tui"
	"github.com/qiushiyan/headroom/internal/usage"
)

// A test can deliver an answer and close each round independently.
type testRounds struct {
	begun   int
	answers chan refresh.Result
	finish  func()
}

func injectedSection(t *testing.T, vendor config.Vendor, names ...string) (*section, *testRounds) {
	t.Helper()
	scope := config.ForHome(t.TempDir()).Scope(vendor)
	sec := newSection(scope, BoardDeps{Round: LiveRound(true), Place: quietPlace()})
	rounds := &testRounds{}
	sec.begin = func(_ context.Context, sec *section) (*round.Round, <-chan round.Result) {
		ch := make(chan refresh.Result, len(names))
		rounds.begun++
		rounds.answers = ch
		rounds.finish = sync.OnceFunc(func() { close(ch) })
		t.Cleanup(rounds.finish)
		r := round.Of(accounts.Set{Scope: sec.scope}, sec.st, injectedAccounts(sec, names...))
		return r, r.Feed(ch)
	}
	return sec, rounds
}

// injectedAccounts are accounts as prepare leaves usable ones: healthy, each
// with a request pending.
func injectedAccounts(sec *section, names ...string) []accountstate.Account {
	accts := make([]accountstate.Account, len(names))
	for i, n := range names {
		accts[i] = accountstate.Account{
			Acct: accounts.Account{Scope: sec.scope, Name: n},
			View: accountstate.Facts{Vendor: sec.scope.Vendor, Label: n, Health: accountstate.HealthOK, Attempt: accountstate.Attempt{State: accountstate.AttemptPending}},
		}
	}
	return accts
}

func observed(percent int) refresh.Result {
	return refresh.Result{
		Attempt:     accountstate.Attempt{State: accountstate.AttemptOK},
		Observation: &accountstate.Observation{Rows: []usage.Row{{Label: "weekly", Percent: percent}}, ObservedAt: time.Now().Unix()},
	}
}

// All three rounds address index zero. Their answers and closes can
// arrive in any order, even with only one row on the screen.
func TestSectionsOwnTheirRounds(t *testing.T) {
	claude, cc := injectedSection(t, config.Claude, "alice@x.com")
	codex, cx := injectedSection(t, config.Codex, "bob@x.com")
	agy, ag := injectedSection(t, config.Agy, "gemini@x.com")
	clock := newFakeClock()
	ui := &picker{sections: []*section{claude, codex, agy}, now: clock.Now, lastKey: clock.Now()}
	ctx := t.Context()
	ui.start(ctx)
	if cc.begun != 1 || cx.begun != 1 || ag.begun != 1 {
		t.Fatalf("initial rounds: %d %d %d", cc.begun, cx.begun, ag.begun)
	}
	ui.frame(80, 1)
	// A missed result or close should fail the test, not hang the suite.
	step := func() {
		t.Helper()
		timeout := make(chan tui.Key, 1)
		timer := time.AfterFunc(2*time.Second, func() { timeout <- tui.Key{Kind: tui.KeyEsc} })
		defer timer.Stop()
		if ui.step(ctx, nil, timeout) {
			t.Fatal("no section result")
		}
	}
	ag.answers <- observed(42)
	step()
	ag.finish()
	step()
	if agy.inFlight || !claude.inFlight || !codex.inFlight {
		t.Fatal("Antigravity's close must end only its own round")
	}
	cx.answers <- observed(17)
	cc.answers <- observed(61)
	cc.finish()
	cx.finish()
	for range 4 {
		step()
	}
	for i, sec := range ui.sections {
		got := sec.accounts()[0].View.Obs
		if sec.inFlight || got == nil || got.Rows[0].Percent != []int{61, 17, 42}[i] {
			t.Fatalf("%s: in flight %v, observation %+v", sec.scope.Vendor, sec.inFlight, got)
		}
	}
	for _, layout := range []render.Layout{render.LayoutCompact, render.LayoutBlocks} {
		ui.layout = layout
		frame := strings.Join(ui.frame(160, 40), "\n")
		rest := frame
		for _, want := range []string{"Claude Code", "alice@x.com", "61%", "Codex", "bob@x.com", "17%", "Antigravity", "gemini@x.com", "42%", "q quit"} {
			var found bool
			_, rest, found = strings.Cut(rest, want)
			if !found {
				t.Fatalf("missing or out of order: %q\n%s", want, frame)
			}
		}
		if strings.Contains(frame, "tab") || strings.Contains(frame, "scroll") || strings.Count(frame, "next refresh in") != 3 {
			t.Fatalf("wrong status: %s", frame)
		}
	}
	clock.advance(config.DefaultSpacing + time.Second)
	tick := make(chan time.Time, 1)
	tick <- clock.Now()
	ui.step(ctx, tick, nil)
	if cc.begun != 2 || cx.begun != 2 || ag.begun != 1 {
		t.Errorf("first scheduled rounds: %d %d %d", cc.begun, cx.begun, ag.begun)
	}
}

func TestBoardKeysApplyToTheList(t *testing.T) {
	claude, cc := injectedSection(t, config.Claude, "alice@x.com")
	codex, cx := injectedSection(t, config.Codex, "bob@x.com")
	agy, ag := injectedSection(t, config.Agy, "gemini@x.com")
	ui := &picker{sections: []*section{claude, codex, agy}, layout: render.LayoutCompact, lastKey: time.Now()}
	ctx := t.Context()
	ui.start(ctx)
	keys := make(chan tui.Key, 1)
	press := func(k tui.Key) bool { keys <- k; return ui.step(ctx, nil, keys) }
	for _, key := range []tui.Key{{Kind: tui.KeyTab}, {Kind: tui.KeyEnter}, {Kind: tui.KeyDown}, {Kind: tui.KeyRune, Rune: 'r'}} {
		if press(key) {
			t.Errorf("key %+v quit", key)
		}
	}
	frame := strings.Join(ui.frame(100, 5), "\n")
	if ui.top != 1 || !strings.Contains(frame, "Codex") || !strings.Contains(frame, "bob@x.com") || !strings.Contains(frame, "↑/↓ scroll") {
		t.Errorf("down: %s", frame)
	}
	if !claude.armed || !codex.armed || !agy.armed || cc.begun != 1 || cx.begun != 1 || ag.begun != 1 {
		t.Error("r should queue exactly one round per busy section")
	}
	press(tui.Key{Kind: tui.KeyRune, Rune: 'j'})
	if frame := strings.Join(ui.frame(100, 5), "\n"); !strings.Contains(frame, "Antigravity") || !strings.Contains(frame, "gemini@x.com") {
		t.Errorf("j: %s", frame)
	}
	press(tui.Key{Kind: tui.KeyUp})
	if ui.top != 1 {
		t.Error("up did not scroll back")
	}
	if !press(tui.Key{Kind: tui.KeyEsc}) || !press(tui.Key{Kind: tui.KeyRune, Rune: 'q'}) {
		t.Error("esc and q should quit")
	}
}

// The footer names a vendor block as a block — not as figures too old.
func TestFooterCountsBlockedApartFromStale(t *testing.T) {
	now := time.Now().Unix()
	fresh := func(a usage.Allowance, age int64) accountstate.Account {
		return accountstate.Account{View: accountstate.Facts{Vendor: config.Codex, Health: accountstate.HealthOK,
			Obs: &accountstate.Observation{Rows: []usage.Row{{Percent: 1}}, Allowance: a, ObservedAt: now - age}}}
	}
	list := []accountstate.Account{
		fresh(usage.Allowance{State: usage.AllowanceBlocked}, 1),
		fresh(usage.Allowance{State: usage.AllowanceAllowed, BlockedFeatures: []string{"code review"}}, 1),
		fresh(usage.Allowance{State: usage.AllowanceAllowed}, 100000),
		fresh(usage.Allowance{State: usage.AllowanceBad}, 1),
	}
	if blocked, stale := notActionable(list, now); blocked != 1 || stale != 1 {
		t.Errorf("blocked=%d stale=%d, want 1 and 1", blocked, stale)
	}
}
