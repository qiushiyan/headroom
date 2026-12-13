package app

// Refresh cadence is eligibility itself: there is no interval to pick, because
// asking sooner is refused by the endpoint's budget and asking later would
// leave the board saying less than it could. What replaces watch's "the user
// chose to run a long-lived command" is presence — a picker left open on a
// spare tab must not poll for hours with nobody looking, which would be the
// background daemon this design deliberately does not have, wearing a TUI.

import (
	"context"
	"time"

	"github.com/qiushiyan/headroom/internal/accountstate"
	"github.com/qiushiyan/headroom/internal/config"
	"github.com/qiushiyan/headroom/internal/launchop"
	"github.com/qiushiyan/headroom/internal/round"
	"github.com/qiushiyan/headroom/internal/state"
)

// presenceWindow is how long after the last keypress the board keeps
// refreshing itself. Past it the loop goes quiet until a key lands.
const presenceWindow = 5 * time.Minute

// A section owns one vendor's accounts and refresh schedule. Its round
// stays in flight until the picker has applied every result and received
// the close, even when the section has scrolled off screen.
type section struct {
	scope config.Scope
	st    *state.Store
	deps  BoardDeps
	// round is the newest round's: the accounts on screen and the set they
	// were discovered as, under the section's scope and store, which every round
	// keeps. nil until the first round.
	round *round.Round

	events   chan<- sectionEvent
	inFlight bool

	lastLocal time.Time // when the local half last ran — the floor's clock
	nextAt    time.Time // next scheduled cadence round
	armed     bool      // r pressed while floored or mid-round; fires when the floor allows
	manual    bool      // current round was asked for by hand: acknowledge on completion
	ack       string    // transient acknowledgement after a manual round
	ackUntil  time.Time

	// placed is what the last round gathered for the marks, from which every
	// frame marks again at its own time; nil until a round has marked.
	placed *launchop.Marks

	// begin starts a round under the section's scope and store: the local half,
	// then the claim and whatever fetches it permits. The round it returns
	// replaces the section's. nil means beginRound; tests inject channels.
	begin func(ctx context.Context, sec *section) (*round.Round, <-chan round.Result)

	// now is the section's clock: every instant the schedule records or
	// compares is read from it. nil is the wall clock; tests hold one.
	now func() time.Time
}

// clock reads the section's clock.
func (sec *section) clock() time.Time {
	if sec.now != nil {
		return sec.now()
	}
	return time.Now()
}

const ackTTL = 4 * time.Second

func newSection(scope config.Scope, deps BoardDeps) *section {
	return &section{scope: scope, st: state.Open(scope), deps: deps}
}

// accounts is the newest round's accounts, as they stand; none before the
// first round.
func (sec *section) accounts() []accountstate.Account {
	if sec.round == nil {
		return nil
	}
	return sec.round.Accounts()
}

// receive applies one result of this section's own round, or closes the round
// out when its channel has drained. Only this receiving path updates facts.
func (sec *section) receive(u round.Result, open bool) {
	if open {
		sec.round.Apply(u)
		return
	}
	now := sec.clock()
	sec.inFlight = false
	sec.mark(now)
	sec.schedule()
	if sec.manual {
		// The user asked; the answer is what changed, said once and briefly —
		// a claim persisting past its moment is how the old "refresh armed"
		// read as being ignored.
		sec.ack, sec.ackUntil = sec.ackString(now), now.Add(ackTTL)
		sec.manual = false
	}
}

// startRound runs one full round: a local half — re-read everything free
// (health, discovery, credentials, the store's replay) — and a
// budget half, the claim plus whatever fetches it permits. The two halves are
// named because only the first needs the floor: it costs a `claude auth
// status` spawn per account, which a held key must not spin, while the second
// is priced by the claim itself. They always run together — a round that
// skipped the claim would freeze the schedule (nothing would recompute
// nextAt), and one that skipped the local half would fetch against a stale
// registry. The store is re-read every round rather than held: the picker can
// sit open for hours, and a snapshot taken at startup cannot see claims
// another surface made since.
func (sec *section) startRound(ctx context.Context, manual bool) {
	begin := sec.begin
	if begin == nil {
		begin = beginRound
	}
	r, updates := begin(ctx, sec)
	sec.round = r
	now := sec.clock()
	sec.mark(now)
	sec.lastLocal = now
	sec.armed = false
	sec.manual = manual
	sec.inFlight = true
	go sec.forward(ctx, updates)
}

// Each round forwards its results and then its close in order. Only the
// picker mutates a section. Quitting releases a sender waiting for a draw.
type sectionEvent struct {
	section *section
	result  round.Result
	open    bool
}

func (sec *section) forward(ctx context.Context, updates <-chan round.Result) {
	for {
		select {
		case <-ctx.Done():
			return
		case result, open := <-updates:
			select {
			case <-ctx.Done():
				return
			case sec.events <- sectionEvent{sec, result, open}:
			}
			if !open {
				return
			}
		}
	}
}

// beginRound is a round as the picker runs it, under the picker's ctx: the
// local half with the health probe, then the claim and whatever fetches it
// permits, against the section's own store.
func beginRound(ctx context.Context, sec *section) (*round.Round, <-chan round.Result) {
	r := round.Prepare(ctx, sec.scope, sec.st, sec.clock(), sec.deps.Round)
	return r, r.Fetch(ctx)
}

// mark gathers what the marks are decided from and sets every row's load and
// the row a launch would take from the figures this section holds. It runs when
// a round starts — the stored figures are already worth a mark — and again
// when its results have landed.
func (sec *section) mark(now time.Time) {
	sec.placed = markBoard(sec.round, now, sec.deps.Place)
}

// markAt marks the rows again from what the last round gathered, at now. A
// board left open stops refreshing once nobody is at the keys, and the clock
// alone can change the choice; the frame that shows a mark decides it.
func (sec *section) markAt(now time.Time) {
	if sec.placed != nil {
		sec.round.Mark(sec.placed.At(now))
	}
}

// ackString is the one-line answer to a manual refresh, composed after the
// round lands: either everything obtainable was obtained, or the budget is
// holding some account back and the soonest retry is named. Per-row detail
// (which account, why) is already on the rows via their attempt captions.
func (sec *section) ackString(now time.Time) string {
	var next time.Time
	for _, d := range sec.accounts() {
		if d.View.Attempt.State.Answered() {
			continue
		}
		if at := d.View.Attempt.NextEligibleAt; at > now.Unix() {
			t := time.Unix(at, 0)
			if next.IsZero() || t.Before(next) {
				next = t
			}
		}
	}
	if next.IsZero() {
		return "refreshed · all current"
	}
	return "refreshed · usage in " + until(next, now)
}

// schedule sets the next round for the moment the first account becomes
// eligible again — the soonest instant at which asking could return anything
// new, and therefore the only cadence worth having. There is no interval to
// configure: sooner is refused by the endpoint's budget, later would leave the
// board saying less than it could.
func (sec *section) schedule() {
	sec.nextAt = nextRound(sec.st.Load(), sec.accounts(), sec.scope.Peers, sec.round != nil && sec.round.Asking(), sec.scope.RequestSpacing(), sec.clock())
}

// nextRound is the instant the next round is due, from the store as it now
// stands: the soonest any account becomes eligible again, or a pull from one
// of peers is due, never sooner than the floor. asking says the round had any
// account to ask about.
func nextRound(snap state.Snapshot, accts []accountstate.Account, peers []string, asking bool, spacing time.Duration, now time.Time) time.Time {
	var next time.Time
	for _, d := range accts {
		if e := snap.NextEligible(d.Key, now); e.After(now) && (next.IsZero() || e.Before(next)) {
			next = e
		}
	}
	// The floor is a floor, never a ceiling: a round whose claims all failed
	// records no eligibility at all, and without it the loop would retry as
	// fast as the ticker runs.
	if floor := now.Add(refreshFloor); next.IsZero() || next.Before(floor) {
		next = floor
	}
	// Unless nothing was asking in the first place. With every account logged
	// out or its token aged out there is no eligibility to wait for, and the
	// floor would become the cadence — spawning `claude auth status` per
	// account twice a minute to re-learn the same answer. The request spacing
	// is the right rate for that too: it is the slowest cadence at which this
	// board ever tells the user something new, and it must stay *under* the
	// presence window, which is measured from the same instant and would
	// otherwise have expired by the time the round came due — a poll scheduled
	// past its own gate never fires at all.
	if !asking {
		next = now.Add(spacing)
	}
	// A pull due sooner brings the round forward: with every account cooling
	// down after a refusal, or none to ask at all, the other machines'
	// readings are still worth a round — and a schedule past the presence
	// window would never fire. One due now waits for the floor.
	for _, peer := range peers {
		p := snap.NextPull(peer, now)
		if floor := now.Add(refreshFloor); p.Before(floor) {
			p = floor
		}
		if p.Before(next) {
			next = p
		}
	}
	return next
}

// refreshFloor is the minimum spacing between rounds, and it exists for the
// local half's spawn cost alone — never as budget arithmetic, which is the
// claim's. No scheduled cadence can hit it (every scheduled round is at least
// a request spacing away); only a hand-delivered `r` can, so treating it as
// an interval to tune would turn spawn hygiene into a polling rate.
const refreshFloor = 30 * time.Second

// due reports whether a round should start now. Presence is part of the
// question: an unattended board stops asking, and says so. An armed round —
// one the user asked for — fires the moment the floor allows, attended or
// not: it was asked for.
func (sec *section) due(lastKey time.Time) bool {
	if sec.inFlight {
		return false
	}
	now := sec.clock()
	if sec.armed {
		return !now.Before(sec.lastLocal.Add(refreshFloor))
	}
	if sec.nextAt.IsZero() || now.Before(sec.nextAt) {
		return false
	}
	return now.Sub(lastKey) < presenceWindow
}

// tick is the loop's second for one section: a round that is due starts.
// lastKey is when a key last landed on the board — presence. A round due
// because it was armed is still the user's ask.
func (sec *section) tick(ctx context.Context, lastKey time.Time) {
	if sec.due(lastKey) {
		sec.startRound(ctx, sec.armed)
	}
}

// refreshStatus is how the schedule reads, for the board: a round in flight
// (and whether another is queued behind it), one queued behind the floor, the
// answer to a round asked for by hand, a board nobody is at, or when the next
// round is due. "" before the first round has completed. What it says and
// what due decides are read from the same fields at the same clock; a
// visible acknowledgement does not hold a due round back.
func (sec *section) refreshStatus(lastKey time.Time) string {
	now := sec.clock()
	switch {
	case sec.inFlight && sec.armed:
		return "refreshing… · queued"
	case sec.inFlight:
		return "refreshing…"
	case sec.armed:
		return "queued · refresh in " + until(sec.lastLocal.Add(refreshFloor), now)
	case sec.ack != "" && now.Before(sec.ackUntil):
		return sec.ack
	case sec.nextAt.IsZero():
		return "" // no round has completed yet
	case now.Sub(lastKey) >= presenceWindow:
		return "paused — r to refresh"
	}
	return "next refresh in " + until(sec.nextAt, now)
}

// refresh is the `r` key: ask now. The claim — never this loop — decides per
// account whether a request may leave, so the round runs immediately and a
// still-cooling account comes back annotated with when it can next be asked,
// rather than the key silently re-arming the cadence. The two states that
// defer it both remember the press (`r` is never a no-op): a round already in
// flight only carries the accounts eligible at its start, and a press inside
// the floor is deferred spawn hygiene, not budget politeness — the queued
// round fires the moment the floor passes, unattended included.
func (sec *section) refresh(ctx context.Context) {
	sec.ack, sec.ackUntil = "", time.Time{} // a new ask supersedes the old answer
	if sec.inFlight || sec.clock().Before(sec.lastLocal.Add(refreshFloor)) {
		sec.armed = true
		return
	}
	sec.startRound(ctx, true)
}

func until(t, now time.Time) string {
	d := max(t.Sub(now), 0)
	return d.Round(time.Second).String()
}
