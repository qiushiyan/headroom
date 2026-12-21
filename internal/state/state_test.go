package state

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/qiushiyan/headroom/internal/config"
	"github.com/qiushiyan/headroom/internal/placement"
	"github.com/qiushiyan/headroom/internal/usage"
)

func key(name string) Key { return Key{Name: name} }

func claimOne(t *testing.T, s *Store, k Key, now time.Time) Decision {
	t.Helper()
	dec, err := s.Claim([]Key{k}, now)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	return dec[0]
}

func readRaw(t *testing.T, root string) map[string]jsontext.Value {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "state.json"))
	if err != nil {
		t.Fatalf("read state.json: %v", err)
	}
	var m map[string]jsontext.Value
	if err := json.Unmarshal(data, &m, asStored); err != nil {
		t.Fatalf("state.json is not an object: %v", err)
	}
	return m
}

// The headline invariant: eligibility and the claim are one locked operation,
// so two processes cannot both conclude an account is free to fetch. flock is
// per open file description, so two Store handles in one process contend for
// the real lock exactly as two processes would.
func TestClaimIsTestAndSet(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	const racers = 8

	var wg sync.WaitGroup
	permits := make([]bool, racers)
	start := make(chan struct{})
	for i := range racers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := Open(rootScope(root))
			<-start
			dec, _ := s.Claim([]Key{key("a")}, now)
			permits[i] = dec[0].Permit
		}(i)
	}
	close(start)
	wg.Wait()

	granted := 0
	for _, ok := range permits {
		if ok {
			granted++
		}
	}
	if granted != 1 {
		t.Errorf("%d of %d racers were permitted; exactly one may spend the budget", granted, racers)
	}
}

// Two config dirs logged into the same account share one endpoint bucket, so
// they must share one ledger record — keying by dir name would let them
// double-spend it invisibly.
func TestIdentityKeyingSharesOneBucket(t *testing.T) {
	s := Open(rootScope(t.TempDir()))
	now := time.Now()
	a := Key{UUID: "same-uuid", Name: "work@x.com"}
	b := Key{UUID: "same-uuid", Name: "personal@x.com"}

	dec, err := s.Claim([]Key{a, b}, now)
	if err != nil {
		t.Fatal(err)
	}
	if !dec[0].Permit || dec[1].Permit {
		t.Errorf("two dirs on one account got %v and %v; they share a bucket",
			dec[0].Permit, dec[1].Permit)
	}
	// And with no UUID they are genuinely separate accounts again.
	c, d := key("one@x.com"), key("two@x.com")
	dec, _ = s.Claim([]Key{c, d}, now)
	if !dec[0].Permit || !dec[1].Permit {
		t.Error("distinct accounts must not share a quiet period")
	}
}

// A fetch can outlive the claim that authorized it — the client allows ten
// seconds and another process can claim, fetch and record inside that. The
// straggler must not overwrite the newer observation or reset its cooldown.
func TestStaleCompletionIsDropped(t *testing.T) {
	s := Open(rootScope(t.TempDir()))
	now := time.Now()
	k := key("a")
	stale := claimOne(t, s, k, now).Generation

	fresh := claimOne(t, s, k, now.Add(2*config.DefaultSpacing)).Generation
	if _, err := s.Complete(k, fresh, OutcomeStored,
		[]byte(`{"limits":[{"kind":"session","percent":10}]}`), now.Add(2*config.DefaultSpacing)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(k, stale, OutcomeStored,
		[]byte(`{"limits":[{"kind":"session","percent":99}]}`), now.Add(3*config.DefaultSpacing)); err != nil {
		t.Fatal(err)
	}

	obs, ok := s.Load().Observation(k, now.Add(3*config.DefaultSpacing))
	if !ok {
		t.Fatal("no observation stored")
	}
	rows, err := usage.ParseLimits(obs.Body)
	if err != nil || len(rows) != 1 || rows[0].Percent != 10 {
		t.Errorf("a late answer overwrote a newer one: %v %v", rows, err)
	}
}

// The stored body must come back with every value intact. Decoding and
// re-marshalling it would push numeric epoch timestamps through float64 — a
// silent mutation of vendor data by the one component that promised not to
// interpret it. Whitespace is the encoder's to normalize; values are not.
func TestStoredBodyKeepsEveryValue(t *testing.T) {
	s := Open(rootScope(t.TempDir()))
	now := time.Now()
	k := key("a")
	// A reset epoch and an id past float64's exact-integer range: both would
	// come back altered if anything decoded them into a number.
	body := []byte(`{"limits":[{"kind":"session","percent":8,"resets_at":1785622528}],` +
		`"trace":9007199254740993}`)

	dec := claimOne(t, s, k, now)
	if _, err := s.Complete(k, dec.Generation, OutcomeStored, body, now); err != nil {
		t.Fatal(err)
	}
	obs, ok := s.Load().Observation(k, now)
	if !ok {
		t.Fatal("no observation stored")
	}
	if got, want := compact(t, obs.Body), compact(t, body); got != want {
		t.Errorf("body was altered:\n got %s\nwant %s", got, want)
	}
	rows, err := usage.ParseLimits(obs.Body)
	if err != nil || len(rows) != 1 || rows[0].ResetAt != 1785622528 {
		t.Errorf("numeric epoch did not survive: %+v %v", rows, err)
	}
}

// A 200 that did not parse still proves the budget recovered, but leaves
// nothing worth keeping — and an oversized body is dropped rather than making
// every future claim pay to rewrite it.
func TestOnlyUsableBodiesAreStored(t *testing.T) {
	now := time.Now()
	k := key("a")

	s := Open(rootScope(t.TempDir()))
	dec := claimOne(t, s, k, now)
	if _, err := s.Complete(k, dec.Generation, OutcomeSpent, []byte(`nonsense`), now); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Load().Observation(k, now); ok {
		t.Error("an unparseable body was stored")
	}

	s = Open(rootScope(t.TempDir()))
	dec = claimOne(t, s, k, now)
	// A body that would store, but for its size.
	huge := append(append([]byte(`{"limits":[],"pad":"`), bytes.Repeat([]byte("x"), BodyLimit)...), `"}`...)
	if _, err := s.Complete(k, dec.Generation, OutcomeStored, huge, now); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Load().Observation(k, now); ok {
		t.Error("a body over the limit was stored")
	}
}

// Wall clock is the only axis available across processes. A step backwards
// must not leave a two-day-old number reading as current until the clock
// catches up, and a step forwards must not silence an account for as long as
// the step.
func TestClockAnomaliesAreNotTrusted(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	k := key("a")
	s := Open(rootScope(root))
	dec := claimOne(t, s, k, now)
	if _, err := s.Complete(k, dec.Generation, OutcomeStored,
		[]byte(`{"limits":[]}`), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Load().Observation(k, now); ok {
		t.Error("an observation stamped in the future was treated as data")
	}
	if _, ok := s.Load().Observation(k, now.Add(2*time.Hour)); !ok {
		t.Error("once the clock catches up the observation is ordinary again")
	}

	// A next-eligible further out than this code can produce is a clock step,
	// cut to the ceiling — at the default spacing, CooldownMax.
	writeDoc(t, root, `{"version":1,"accounts":{"dir:b":{"request":{"next_eligible_ms":`+
		itoa(now.Add(72*time.Hour).UnixMilli())+`}}}}`)
	s = Open(rootScope(root))
	got := s.Load().NextEligible(key("b"), now)
	if got.After(now.Add(CooldownMax)) {
		t.Errorf("absurd deadline not clamped: %v out", got.Sub(now))
	}
	// And the clamp ends. The claim that meets the step writes the bound
	// down; one measured from each claim's own clock would recede with it and
	// silence the account for as long as the step.
	if claimOne(t, s, key("b"), now).Permit {
		t.Fatal("inside the clamped bound a claim must still be denied")
	}
	later := now.Add(ceiling(s.spacing) + time.Second)
	if !claimOne(t, s, key("b"), later).Permit {
		t.Error("the clamped deadline receded with the clock: denied one ceiling later")
	}
	if got := s.Load().NextEligible(key("b"), later); got.After(later.Add(s.spacing + time.Second)) {
		t.Errorf("after the permitted claim the deadline is %v out, want one spacing", got.Sub(later))
	}

	// The same holds for a spacing longer than the maximum cooldown, whose
	// bound is the spacing, each claim reading a freshly opened store.
	slow := rootScope(root)
	slow.Spacing = 2 * CooldownMax
	far := itoa(now.Add(72 * time.Hour).UnixMilli())
	writeDoc(t, root, `{"version":1,"accounts":{"dir:c":{"request":{"next_eligible_ms":`+far+`}}}}`)
	if claimOne(t, Open(slow), key("c"), now).Permit {
		t.Fatal("inside the clamped bound a claim must be denied")
	}
	later = now.Add(ceiling(slow.Spacing) + time.Second)
	if !claimOne(t, Open(slow), key("c"), later).Permit {
		t.Error("the clamped deadline receded with the clock under a long spacing")
	}
}

// A section this binary cannot decode is carried through a write by a section
// it can. The trap: a routine usage claim rewriting the document must not
// destroy the user's re-homes, which are the one thing here that cannot be
// re-derived.
func TestUnreadableSectionSurvivesAnUnrelatedWrite(t *testing.T) {
	root := t.TempDir()
	writeDoc(t, root, `{"version":1,"sessions":"not-an-object","extra":{"future":true}}`)
	s := Open(rootScope(root))

	if s.Load().OwnersReadable() {
		t.Fatal("a bad sessions section must not read as readable")
	}
	if !claimOne(t, s, key("a"), time.Now()).Permit {
		t.Fatal("an unrelated section must not block the ledger")
	}

	raw := readRaw(t, root)
	if string(raw["sessions"]) != `"not-an-object"` {
		t.Errorf("re-homes were destroyed by a usage refresh: %s", raw["sessions"])
	}
	if compact(t, raw["extra"]) != `{"future":true}` {
		t.Errorf("an unknown section was dropped: %s", raw["extra"])
	}
	// A launch that would re-home over it records its load, leaves the
	// section as it is, and says why its routing was not written.
	p, err := s.Place(Launch{
		Candidates: idle("a@x.com"), Intent: placement.Intent{Kind: placement.Forced, Account: "a@x.com", Reason: "test"},
		Session: "s1", Now: time.Now(),
	})
	if err != nil || !errors.Is(p.Route.Missed(), ErrCorrupt) {
		t.Errorf("re-home over a corrupt section: %+v %v", p, err)
	}
	if raw := readRaw(t, root); string(raw["sessions"]) != `"not-an-object"` {
		t.Errorf("a launch rebuilt the unreadable re-homes: %s", raw["sessions"])
	}
}

// What the document carries for others goes back as they spelled it: a section
// this binary does not read and a vendor's body keep the order of their
// members, a repeated name, escapes, a string that is not UTF-8 and the digits
// of a number. Only the whitespace is the writer's.
func TestCarriedWordsGoBackAsSpelled(t *testing.T) {
	root := t.TempDir()
	const words = `{"z":1.0,"a":"\ud83d \u003c<\/` + "\xff" + `","a":12345678901234567890,"n":[1E5,-0]}`
	now := time.Now()
	writeDoc(t, root, `{"version":1,"extra":`+words+`,"accounts":{"dir:b":{"request":{"last_attempt_ms":`+itoa(now.UnixMilli())+
		`,"next_eligible_ms":0},"usage":{"fetched_at_ms":`+itoa(now.UnixMilli())+`,"body":`+words+`}}}}`)
	s := Open(rootScope(root))
	if got, ok := s.Load().Observation(key("b"), now); !ok || string(got.Body) != words {
		t.Fatalf("read %q, %v", got.Body, ok)
	}
	if !claimOne(t, s, key("a"), now).Permit {
		t.Fatal("the claim was denied")
	}
	if got := compact(t, readRaw(t, root)["extra"]); got != words {
		t.Errorf("the unread section became %q", got)
	}
	if got, _ := s.Load().Observation(key("b"), now); compact(t, got.Body) != words {
		t.Errorf("the body became %q", got.Body)
	}
}

// The ledger as it is written: entries in key order, and a count of nothing
// left out.
func TestTheLedgerAsWritten(t *testing.T) {
	root := t.TempDir()
	writeDoc(t, root, `{"version":1,"accounts":{"dir:z":{"request":{"last_attempt_ms":0,"next_eligible_ms":5}}}}`)
	s := Open(rootScope(root))
	now := time.UnixMilli(1_790_000_000_000)
	keys := []Key{key("e"), key("d"), key("c"), key("b"), key("a")}
	if _, err := s.Claim(keys, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(key("a"), 1, OutcomeRefused, nil, now); err != nil {
		t.Fatal(err)
	}
	next := now.Add(s.spacing).UnixMilli()
	refused := now.Add(max(CooldownBase, s.spacing)).UnixMilli()
	want := `{"dir:a":{"name":"a","request":{"last_attempt_ms":1790000000000,"next_eligible_ms":` + itoa(refused) + `,"strikes":1,"generation":1}}`
	for _, n := range []string{"b", "c", "d", "e"} {
		want += `,"dir:` + n + `":{"name":"` + n + `","request":{"last_attempt_ms":1790000000000,"next_eligible_ms":` + itoa(next) + `,"generation":1}}`
	}
	want += `,"dir:z":{"request":{"last_attempt_ms":0,"next_eligible_ms":5}}}`
	if got := compact(t, readRaw(t, root)["accounts"]); got != want {
		t.Errorf("wrote %s\nwant  %s", got, want)
	}
}

// The ledger is disposable, so it is rebuilt rather than refused — but with no
// readable record, "eligible" is a guess, and a live cooldown is exactly when
// that guess is worst. It starts quiet and self-heals.
func TestUnreadableLedgerIsQuarantinedAndQuiet(t *testing.T) {
	root := t.TempDir()
	writeDoc(t, root, `{"version":1,"accounts":5}`)
	s := Open(rootScope(root))
	now := time.Now()

	dec := claimOne(t, s, key("a"), now)
	if dec.Permit {
		t.Error("traffic was issued on an unreadable ledger")
	}
	raw := readRaw(t, root)
	if string(raw["accounts_unreadable"]) != "5" {
		t.Errorf("the unreadable bytes were dropped instead of set aside: %v", raw)
	}
	// The quiet holds at the next claim. The record the quarantine wrote has
	// no attempt time, and the age sweep every claim runs first must leave it
	// alone — swept, the quiet period would end the moment it began.
	if claimOne(t, Open(rootScope(root)), key("a"), now.Add(time.Minute)).Permit {
		t.Error("the quarantine's quiet period ended at the next claim")
	}
	if !claimOne(t, Open(rootScope(root)), key("a"), now.Add(CooldownMax+time.Minute)).Permit {
		t.Error("the quarantine must self-heal after one cooldown")
	}
}

// A document that is not JSON at all cannot be recovered section by section,
// but it is still not this code's to destroy.
func TestUnreadableDocumentIsKept(t *testing.T) {
	root := t.TempDir()
	writeDoc(t, root, `{ this is not json`)
	s := Open(rootScope(root))
	if len(s.Load().Problems()) == 0 {
		t.Error("a corrupt document must be reported")
	}
	if _, err := s.Claim([]Key{key("a")}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "state.json.unreadable")); err != nil {
		t.Errorf("the corrupt bytes were overwritten: %v", err)
	}
	readRaw(t, root) // the replacement is a valid document
}

// A file that is not JSON gives a reader no section at all: the re-homes in it
// are not "none recorded", and the picker and check must be able to say so.
// The write that recovers it — any write, a launch that re-homes included,
// since the whole file is kept aside and not written over — starts afresh.
func TestADocumentThatIsNotJSONHasNoReadableSection(t *testing.T) {
	root := t.TempDir()
	const broken = `{"sessions": {"old": {"account":"a","at_ms": 1}}, broken`
	writeDoc(t, root, broken)
	s := Open(rootScope(root))
	snap := s.Load()
	if snap.OwnersReadable() {
		t.Error("re-homes nobody could read were reported readable")
	}
	for sec := range nSections {
		if snap.d.has(sec) {
			t.Errorf("%s reads as held by a file that is not JSON", sec)
		}
	}

	p, err := s.Place(Launch{Candidates: idle("a", "b"), PID: 1, Now: time.Now(), Session: "new"})
	if err != nil || !p.Route.Written() {
		t.Fatalf("a re-home over a file that is not JSON: %+v, %v", p, err)
	}
	kept, err := os.ReadFile(filepath.Join(root, "state.json.unreadable"))
	if err != nil || string(kept) != broken {
		t.Errorf("the bytes were not kept aside: %q, %v", kept, err)
	}
	if after := s.Load(); !after.OwnersReadable() || len(after.Owners()) != 1 {
		t.Errorf("the fresh document: readable %v, owners %v", after.OwnersReadable(), after.Owners())
	}
}

// A file kept aside earlier is never written over by the next one, and a file
// that cannot be kept is not replaced.
func TestKeepingAFileAsideWritesOverNothing(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "state.json.unreadable"), "the first one kept")
	writeDoc(t, root, `{ the second`)
	s := Open(rootScope(root))
	if _, err := s.Claim([]Key{key("a")}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "state.json.unreadable")); string(b) != "the first one kept" {
		t.Errorf("the earlier file was written over: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "state.json.unreadable.2")); string(b) != `{ the second` {
		t.Errorf("the second file was not kept: %q", b)
	}

	// Nowhere to keep it: the directory takes no new name. The claim then
	// denies, and the bytes stay where they were.
	root = t.TempDir()
	writeDoc(t, root, `{ nowhere to go`)
	write(t, filepath.Join(root, "state.json.lock"), "")
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(root, 0o700) })
	out, err := Open(rootScope(root)).Claim([]Key{key("a")}, time.Now())
	if err == nil || out[0].Permit {
		t.Errorf("a claim over a file that could not be kept: %+v, %v", out, err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "state.json")); string(b) != `{ nowhere to go` {
		t.Errorf("the file was replaced without being kept: %q", b)
	}
}

// A file that could not be read gives no section either, and every one of
// them is held from a write — which writable refuses anyway.
func TestAFileThatCannotBeReadHoldsEverySection(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "state.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	snap := Open(rootScope(root)).Load()
	for sec := range nSections {
		if snap.d.has(sec) || !snap.d.held[sec] {
			t.Errorf("%s: has %v, held %v", sec, snap.d.has(sec), snap.d.held[sec])
		}
	}
}

// An older binary must never rewrite a newer schema: it would silently
// truncate everything it did not understand.
func TestNewerSchemaIsReadOnly(t *testing.T) {
	root := t.TempDir()
	doc := `{"version":999,"accounts":{},"tomorrow":{"kept":1}}`
	writeDoc(t, root, doc)
	s := Open(rootScope(root))

	if snap := s.Load(); !snap.ReadOnly() || snap.Version() != 999 {
		t.Fatalf("a newer schema must be reported read-only: version %d", snap.Version())
	}
	if _, err := s.Claim([]Key{key("a")}, time.Now()); err != ErrReadOnly {
		t.Errorf("Claim: %v, want ErrReadOnly", err)
	}
	if err := rehome(s, "s1", "a@x.com", time.Now(), nil); err != ErrReadOnly {
		t.Errorf("re-home: %v, want ErrReadOnly", err)
	}
	got, err := os.ReadFile(filepath.Join(root, "state.json"))
	if err != nil || string(got) != doc {
		t.Errorf("the document was rewritten: %s", got)
	}
	// Nothing may be fetched on a ledger this binary is not allowed to claim
	// against, so eligibility reads as a full cooldown out.
	now := time.Now()
	if !s.Load().NextEligible(key("a"), now).After(now) {
		t.Error("a read-only store must not report an account as eligible")
	}
}

func TestReHome(t *testing.T) {
	root := filepath.Join(t.TempDir(), "not-yet")
	s := Open(rootScope(root))
	now := time.UnixMilli(1000)

	// A fresh machine has no accounts root yet; the first re-home must create
	// it rather than fail and strand a routing the user asked for.
	if err := rehome(s, "s1", "a@x.com", now, nil); err != nil {
		t.Fatalf("re-home into a missing parent: %v", err)
	}
	if err := rehome(s, "s2", "b@x.com", now, nil); err != nil {
		t.Fatal(err)
	}
	m := s.Load().Owners()
	if m["s1"].Account != "a@x.com" || m["s2"].AtMS != 1000 {
		t.Fatalf("owners = %v", m)
	}
	if _, ok := s.Load().Owners()["s1"]; !ok {
		t.Error("Owner lookup lost a live record")
	}
}

// Records are bounded by age, never by which accounts a caller could see. The
// trap this replaced: sweeping by absence deletes a live cooldown the moment
// an account's key moves, and its key comes from a vendor file that can be
// read mid-write.
func TestTheLedgerIsBoundedByAgeAlone(t *testing.T) {
	root := t.TempDir()
	s := Open(rootScope(root))
	now := time.Now()
	if _, err := s.Claim([]Key{key("old"), key("recent")}, now.Add(-retention-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim([]Key{key("recent")}, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	// A claim for neither of them still sweeps, and still keeps the one that
	// is merely absent from this call.
	if _, err := s.Claim([]Key{key("other")}, now); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, r := range s.Load().Audit() {
		names[r.Name] = true
	}
	if names["old"] {
		t.Error("a record untouched for a month was kept")
	}
	if !names["recent"] || !names["other"] {
		t.Errorf("a live record was swept by a call that did not name it: %v", names)
	}
}

// The write gate: a run where every account was inside its quiet period
// changes nothing, and rewriting the document to say so would be pure
// contention between surfaces that all start at once.
func TestADeniedRoundWritesNothing(t *testing.T) {
	root := t.TempDir()
	s := Open(rootScope(root))
	now := time.Now()
	claimOne(t, s, key("a"), now)

	path := filepath.Join(root, "state.json")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if claimOne(t, s, key("a"), now.Add(time.Second)).Permit {
		t.Fatal("the second claim was permitted inside the quiet period")
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Error("a denied round rewrote the document")
	}
}

func writeDoc(t *testing.T, root, content string) {
	t.Helper()
	write(t, filepath.Join(root, "state.json"), content)
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func itoa(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// compact normalizes whitespace so a comparison is about values, not layout.
func compact(t *testing.T, b []byte) string {
	t.Helper()
	out := jsontext.Value(b).Clone()
	if err := out.Compact(); err != nil {
		t.Fatalf("compact %s: %v", b, err)
	}
	return out.String()
}

// A board redrawing every second must never block on another process holding
// the lock — a re-home's transcript walk is the longest critical section here.
// Acquisition is bounded, so contention becomes a rendered "state unavailable"
// and a retry next round, never a frozen picker.
func TestLockAcquisitionIsBounded(t *testing.T) {
	root := t.TempDir()
	held, err := os.OpenFile(filepath.Join(root, "state.json.lock"),
		os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	defer syscall.Flock(int(held.Fd()), syscall.LOCK_UN)

	start := time.Now()
	dec, err := Open(rootScope(root)).Claim([]Key{key("a")}, time.Now())
	elapsed := time.Since(start)

	if err != ErrBusy {
		t.Errorf("Claim under a held lock: %v, want ErrBusy", err)
	}
	if dec[0].Permit {
		t.Error("traffic was authorized by a claim that could not be written")
	}
	if elapsed > claimWait+time.Second {
		t.Errorf("blocked for %v; a claim must give up quickly — nothing is lost by "+
			"trying again next round", elapsed)
	}
}

// The claim reaching disk is what authorizes a request, and refresh fetches
// on Permit alone: a claim whose write fails must permit nothing, or every
// surface would fetch against a ledger that records none of it. Dropping the
// denial from Claim's error path must fail this.
func TestAClaimThatCannotBeWrittenPermitsNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes through the permission bits")
	}
	root := t.TempDir()
	s := Open(rootScope(root))
	claimOne(t, s, key("a"), time.Now()) // the document and its lock exist
	if err := os.Chmod(root, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(root, 0o755) })
	dec, err := s.Claim([]Key{key("b")}, time.Now())
	if err == nil || dec[0].Permit {
		t.Errorf("a claim that could not be written: permit %v, err %v", dec[0].Permit, err)
	}
}

// A JSON null decodes into a map without error and leaves the map nil, so a
// section written as `null` passes every readability check this package has
// and then panics the first write that touches it.
//
// It is read as "no records", not as corruption, and that is deliberate: null
// is JSON's own way of spelling absence, and an absent section already means
// an empty one. The asymmetry with a wrong-typed section is the point — `5`
// has no reading, while `null` has exactly one. Nor does the lenient reading
// grant anything: whatever can write `null` here can equally delete the file,
// which lands in the same place by the documented path.
func TestNullSectionsAreNotNilMaps(t *testing.T) {
	root := t.TempDir()
	writeDoc(t, root, `{"version":1,"accounts":null,"sessions":null}`)
	s := Open(rootScope(root))

	if !claimOne(t, s, key("a"), time.Now()).Permit {
		t.Error("a null ledger must read as an empty one, not block the claim")
	}
	if err := rehome(s, "s1", "a@x.com", time.Now(), nil); err != nil {
		t.Errorf("re-home over a null sessions section: %v", err)
	}
	// Nothing was destroyed to get there — a null section held no re-home to
	// lose, which is what separates this from the hollow-record case.
	if _, ok := Open(rootScope(root)).Load().Owners()["s1"]; !ok {
		t.Error("the re-home did not survive")
	}
}

// The section that holds human decisions is validated whole: a record
// decoding around empty fields would have `check` report the store readable
// while routing silently ignores it.
func TestHollowRehomeRecordsAreRefused(t *testing.T) {
	root := t.TempDir()
	writeDoc(t, root, `{"version":1,"sessions":{"s1":{"account":"a@x.com","atMs":1},"s2":{}}}`)
	snap := Open(rootScope(root)).Load()

	if snap.OwnersReadable() {
		t.Error("a section with a hollow record must not report itself readable")
	}
	if len(snap.Problems()) == 0 {
		t.Error("the loss must be reportable by check")
	}
}

// A file that exists but cannot be read is not an absent file. Treating the
// two alike lets the next mutation write a fresh document over re-homes that
// are still there — the one thing in here that cannot be re-derived.
func TestAnUnreadableFileIsNotAnEmptyStore(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads through the permission bits")
	}
	root := t.TempDir()
	writeDoc(t, root, `{"version":1,"sessions":{"s1":{"account":"a@x.com","atMs":1}}}`)
	path := filepath.Join(root, "state.json")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o600) })
	s := Open(rootScope(root))

	if err := rehome(s, "s2", "b@x.com", time.Now(), nil); err != ErrUnreadable {
		t.Errorf("mutation against a document that could not be read: %v", err)
	}
	if dec, _ := s.Claim([]Key{key("a")}, time.Now()); dec[0].Permit {
		t.Error("traffic was authorized on a ledger that could not be read")
	}
	os.Chmod(path, 0o600)
	if _, ok := Open(rootScope(root)).Load().Owners()["s1"]; !ok {
		t.Error("the re-home was destroyed by a write that treated the file as absent")
	}
}

func TestRefusalsEscalateAndStayBounded(t *testing.T) {
	for _, tc := range []struct {
		name    string
		strikes int
		waits   []time.Duration
	}{
		{"consecutive", 0, []time.Duration{CooldownBase, 2 * CooldownBase, 4 * CooldownBase, CooldownMax, CooldownMax}},
		{"overflow", 63, []time.Duration{CooldownMax}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			now := time.Now().Truncate(time.Millisecond)
			if tc.strikes > 0 {
				write(t, filepath.Join(root, "state.json"), fmt.Sprintf(`{"version":1,"accounts":{"dir:a":{"request":{"last_attempt_ms":%d,"strikes":%d}}}}`, now.UnixMilli(), tc.strikes))
			}
			s := Open(rootScope(root))
			for _, want := range tc.waits {
				claim := claimOne(t, s, key("a"), now)
				if !claim.Permit {
					t.Fatalf("eligible claim refused: %+v", claim)
				}
				next, err := s.Complete(key("a"), claim.Generation, OutcomeRefused, nil, now)
				if err != nil || next.Sub(now) != want {
					t.Fatalf("refusal cooldown=%v want=%v err=%v", next.Sub(now), want, err)
				}
				now = next
			}
		})
	}
}

// Spacing is a floor on every deadline the ledger computes. A scope whose
// spacing sits above CooldownMax must never be handed an earlier retry by one
// of the clamps that cap a deadline there — after a success, after a refusal,
// in the claim's own answer, in a snapshot's, and on the degraded path.
func TestSpacingAboveCooldownMaxIsNeverShortened(t *testing.T) {
	spacing := CooldownMax + 14*time.Minute
	scope := config.Scope{Vendor: config.Codex, AccountsRoot: t.TempDir(), Spacing: spacing}
	s := Open(scope)
	k := Key{UUID: "acct/user", Name: "a@x.com"}
	now := time.Now()
	atLeast := func(what string, got time.Time, from time.Time) {
		t.Helper()
		// Deadlines are stored in whole milliseconds.
		if got.Before(from.Add(spacing).Truncate(time.Millisecond)) {
			t.Errorf("%s: next eligible in %s, sooner than the %s spacing", what, got.Sub(from), spacing)
		}
	}

	decs, err := s.Claim([]Key{k}, now)
	if err != nil || !decs[0].Permit {
		t.Fatalf("first claim: %+v %v", decs, err)
	}
	atLeast("claim", decs[0].NextEligible, now)
	atLeast("snapshot after claim", s.Load().NextEligible(k, now), now)

	next, err := s.Complete(k, decs[0].Generation, OutcomeStored, []byte(`{"rate_limit":null}`), now)
	if err != nil {
		t.Fatal(err)
	}
	atLeast("success", next, now)
	atLeast("snapshot after success", s.Load().NextEligible(k, now), now)

	// Inside the spacing but past CooldownMax: still denied, and the denial
	// names the real deadline rather than one clamped to CooldownMax.
	later := now.Add(CooldownMax + time.Minute)
	decs, _ = s.Claim([]Key{k}, later)
	if decs[0].Permit {
		t.Fatal("a claim inside the spacing was permitted")
	}
	atLeast("denied claim", decs[0].NextEligible, now)

	// A refusal never buys an earlier retry than an ordinary attempt.
	after := now.Add(spacing + time.Second)
	decs, _ = s.Claim([]Key{k}, after)
	if !decs[0].Permit {
		t.Fatalf("claim after the spacing denied: %+v", decs[0])
	}
	next, err = s.Complete(k, decs[0].Generation, OutcomeRefused, nil, after)
	if err != nil {
		t.Fatal(err)
	}
	atLeast("refusal", next, after)

	// The degraded path: an unreadable ledger starts every account quiet, and
	// that quiet is no shorter than the spacing either — in the claim's
	// answer and in what a snapshot then reports.
	broken := Open(config.Scope{Vendor: config.Codex, AccountsRoot: t.TempDir(), Spacing: spacing})
	if err := os.WriteFile(filepath.Join(broken.root, "state.json"), []byte(`{"version":1,"accounts":"broken"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	atLeast("snapshot over an unreadable ledger", broken.Load().NextEligible(k, now), now)
	decs, err = broken.Claim([]Key{k}, now)
	if err != nil || decs[0].Permit || !decs[0].Degraded {
		t.Fatalf("degraded claim: %+v %v", decs, err)
	}
	atLeast("degraded claim", decs[0].NextEligible, now)
	atLeast("snapshot after a degraded claim", broken.Load().NextEligible(k, now), now)
}

// A document an older headroom wrote — one that kept a second home's members,
// a legacy import, placements by home and a home on every placement and run —
// reads with no problem, places, and writes. What this binary no longer reads
// is carried as it was at the top level and dropped inside a section it
// rewrites; nothing it still reads is lost. Every machine runs the two
// binaries side by side until each has moved.
func TestAnOlderBinarysDocumentReadsPlacesAndWrites(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	ms := func(d time.Duration) string { return itoa(now.Add(d).UnixMilli()) }
	writeDoc(t, root, `{"version":1,"accounts":{},
		"members":[{"home":"/Users/o/.steward-home","explicit_primary":false,"seen_at_ms":5}],
		"legacy_import":{"done":true},
		"sessions":{"s-old":{"account":"a","atMs":`+ms(-time.Hour)+`}},
		"placements":{
			"recent":[{"account":"uuid:a","name":"a","pid":0,"at_ms":`+ms(-time.Minute)+`,"home":"/Users/o/.steward-home","id":"p-old"}],
			"last":{"repo":{"name":"a","at_ms":`+ms(-time.Minute)+`}},
			"by_home":{"/Users/o/.steward-home":{"name":"a","at_ms":`+ms(-time.Minute)+`}}},
		"runs":[{"placement":"p-old","account":"uuid:a","name":"a","pid":`+itoa(int64(os.Getpid()))+`,"started_ms":`+ms(-time.Minute)+`,"home":"/Users/o/.steward-home"}]}`)
	s := Open(rootScope(root))
	if probs := s.Load().Problems(); len(probs) != 0 {
		t.Fatalf("an older document read with problems: %+v", probs)
	}

	// The older placement on a is load: the rule takes b.
	p, err := place(s, idle("a", "b"), placement.Intent{}, 7, "", now)
	if err != nil || p.Decision.Chosen != "b" {
		t.Fatalf("place over an older document: chose %q, err %v", p.Decision.Chosen, err)
	}

	raw := readRaw(t, root)
	if compact(t, raw["members"]) != `[{"home":"/Users/o/.steward-home","explicit_primary":false,"seen_at_ms":5}]` || compact(t, raw["legacy_import"]) != `{"done":true}` {
		t.Errorf("a top-level section this binary does not read was not carried: members %s, legacy_import %s", raw["members"], raw["legacy_import"])
	}
	for _, section := range []string{"placements", "runs"} {
		if strings.Contains(string(raw[section]), `"home"`) {
			t.Errorf("%s still carries a home: %s", section, raw[section])
		}
	}
	snap := s.Load()
	if rec := snap.Placements().Recent; len(rec) != 2 || rec[0].ID != "p-old" {
		t.Errorf("the older placement was not kept beside the new one: %+v", rec)
	}
	if runs := snap.Runs(); len(runs) != 1 || runs[0].Placement != "p-old" {
		t.Errorf("the older run was not kept: %+v", runs)
	}
	if _, ok := snap.Owners()["s-old"]; !ok {
		t.Error("the older re-home was lost")
	}
}
