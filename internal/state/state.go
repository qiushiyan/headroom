// Package state owns the one file headroom writes for itself, one per
// accounts root: what it asked the usage endpoint, when, what came back, which
// sessions were re-homed, which launches are on their way, which headless
// sessions are running, and what the other machines it pulls from last said
// about the same accounts.
//
// Three properties this package exists to guarantee, none of which a caller
// can be trusted to maintain:
//
//   - A request claim is a test-and-set. Eligibility is decided and the claim
//     written inside one locked section, so the permit Claim hands back — not
//     a flag computed earlier — is what authorizes traffic. Two processes
//     cannot both decide an account is eligible.
//   - Nothing this package does not understand is destroyed. Sections it
//     cannot decode are carried through writes verbatim, and a document from a
//     newer binary is never rewritten by an older one.
//   - The lock is never held across anything this package does not own: no
//     HTTP, no caller closures except the transcript enumerator that re-homing
//     genuinely needs inside the lock, and no re-entry (every method takes the
//     lock itself and no aggregate is exported, so there is no way to nest).
package state

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/qiushiyan/headroom/internal/accounts"
	"github.com/qiushiyan/headroom/internal/config"
	"github.com/qiushiyan/headroom/internal/placement"
	"github.com/qiushiyan/headroom/internal/sessions"
)

// asStored is how the document is read and written. The bodies and sections it
// carries are other programs' words, so nothing in one may make the document
// unreadable or unwritable: a repeated name and bytes that are not UTF-8 pass
// both ways, and a string goes back spelled as it came.
var asStored = json.JoinOptions(jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true),
	jsontext.PreserveRawStrings(true), json.Deterministic(true))

const (
	// Version is the schema this binary writes. A document carrying a higher
	// one is readable but never written: an older binary rewriting a newer
	// schema would silently truncate whatever it did not understand.
	Version = 1

	// CooldownBase is the quiet period after a refusal, doubling per
	// consecutive strike up to CooldownMax. Backoff means *no traffic*: a
	// refused request may itself count against the endpoint's budget, so
	// probing to discover recovery can prevent the recovery it probes for.
	CooldownBase = 2 * time.Minute
	CooldownMax  = 16 * time.Minute

	// BodyLimit caps a stored usage response. The fetch admits 4MB, and this
	// document is read and rewritten under a lock on every claim — an
	// oversized body would make every refresh pay for it. Observed payloads
	// are ~1-2KB.
	BodyLimit = 64 << 10

	// futureSkew is how far ahead of now a stored timestamp may sit before it
	// is treated as a clock anomaly rather than data. Wall clock is the only
	// axis available across processes; a step backwards must not leave an old
	// observation reading as current forever.
	futureSkew = 2 * time.Minute
)

// ErrReadOnly is returned by every mutation when the document on disk carries
// a schema this binary does not understand.
var ErrReadOnly = errors.New("state file was written by a newer headroom")

// ErrBusy is returned when the lock could not be acquired in time. Callers
// render it; they never block a redraw on it.
var ErrBusy = errors.New("state file is busy")

// ErrCorrupt is returned by mutations against a section that did not decode.
var ErrCorrupt = errors.New("state section is unreadable")

// ErrUnreadable is returned when the file is there but could not be read at
// all. It is deliberately not the same as an absent file: a document that
// exists holds re-homes, and writing a fresh one over bytes nobody could read
// would destroy them.
var ErrUnreadable = errors.New("state file could not be read")

// Key identifies an account for the request ledger.
//
// The endpoint's budget is per *account*, not per config dir — two dirs logged
// into the same account share one bucket — so the account's own UUID is the
// key whenever .claude.json reports one. Keying by dir name instead would let
// those two dirs double-spend a single bucket invisibly, and would need a
// separate guard against replaying a re-logged dir's old quota under its new
// login. Keying by identity deletes that guard rather than adding it: a
// re-logged dir simply has a different key, so there is nothing to replay.
type Key struct {
	UUID string // "" when .claude.json reports no accountUuid
	Name string // dir basename, or the primary's configured name
}

// KeyFor is an account's key: the one spelling of it, since the ledger, the
// placement record and the runs join on it. AccountID is the identity
// discovery read — Claude Code's accountUuid, or for Codex the account and
// user ids of the auth snapshot the account carries for the whole round.
func KeyFor(a accounts.Account) Key { return Key{UUID: a.AccountID, Name: a.Name} }

// ID is the map key in the document. The prefix keeps the two namespaces from
// colliding and makes the file readable with jq.
func (k Key) ID() string {
	if k.UUID != "" {
		return "uuid:" + k.UUID
	}
	return "dir:" + k.Name
}

// Observation is one stored usage response: the raw body exactly as the
// endpoint sent it, plus when it arrived.
//
// Raw, not parsed rows: usage.ParseLimits stays the only reader of that
// document, so the store cannot encode a row shape that drifts from the
// parser. Raw *bytes*, not a decoded-and-re-marshalled object: round-tripping
// through map[string]any would push numeric epoch timestamps through float64
// and silently mutate vendor data in the one component that promised not to
// interpret it.
//
// Held as a jsontext.Value, the body is re-emitted by the encoder as tokens, so
// insignificant whitespace is normalized while every value — number literals
// included, at full precision — survives exactly. That is the property that
// matters; byte-for-byte identity is not promised, and nesting the body as
// real JSON rather than an escaped string is what keeps the file readable
// with jq.
type Observation struct {
	FetchedAtMS int64          `json:"fetched_at_ms"`
	Body        jsontext.Value `json:"body"`
}

type request struct {
	LastAttemptMS  int64 `json:"last_attempt_ms"`
	NextEligibleMS int64 `json:"next_eligible_ms"`
	Strikes        int   `json:"strikes,omitzero"`
	Generation     int64 `json:"generation,omitzero"`
}

type accountRec struct {
	// Name is the dir this key was last seen as, carried for whoever reads the
	// file by hand. Nothing keys off it.
	Name    string       `json:"name,omitempty"`
	Request request      `json:"request"`
	Usage   *Observation `json:"usage,omitempty"`
}

// Problem is one thing wrong with the document itself — headroom's own file,
// never a statement about Claude Code. `check` reports these under their own
// heading so a corrupt state file can never read as vendor drift.
type Problem struct {
	Section string
	Detail  string
}

// condition is what reading the file itself came to, before any section is
// looked at. It is evidence, set once by read and never changed: what a write
// may do about it is decided where the write is (commitDoc, writable).
type condition int

const (
	// condAbsent: no file yet, which is an empty store.
	condAbsent condition = iota
	// condDecoded: the envelope is JSON, and each section answers for itself.
	condDecoded
	// condNotJSON: the envelope would not decode, so no section could be
	// recovered from it. The next write keeps the bytes aside and starts a
	// fresh document.
	condNotJSON
	// condUnreadable: the file is there and could not be read — a permission,
	// I/O or filesystem failure rather than anything about its contents.
	// There is then nothing to reason from and nothing this code may
	// overwrite.
	condUnreadable
)

// section names one of the document's sections this binary decodes.
type section int

const (
	secAccounts section = iota
	secSessions
	secPlacements
	secRuns
	secPeers
	nSections
)

var sectionNames = [nSections]string{"accounts", "sessions", "placements", "runs", "peers"}

func (s section) String() string { return sectionNames[s] }

// doc is one decode of the file. Sections are kept both raw and typed: the
// raw map is what gets written back, so a section this binary could not decode
// survives a write by a section it could.
type doc struct {
	root     string // the accounts root this document was read from, and is written to
	raw      map[string]jsontext.Value
	version  int
	accounts map[string]accountRec
	sessions map[string]sessions.OwnerRec

	// placements is the record of launches the placement rule reads: the
	// recent ones, which are load, and the newest per account. Disposable like
	// the request ledger — a section that will not decode is set aside and the
	// record starts empty, which costs a few launches their view of each other
	// and nothing else.
	placements placement.Ledger

	// runs are the headless sessions' processes: a caller that starts its
	// session itself, on a placement, reports the process (Started), and it
	// counts as busy on the placed subscription for as long as it runs.
	// Disposable like the placements: a section that will not decode is set
	// aside at the next write and the record starts empty.
	runs []Run

	// peers is what this machine last heard from each other machine it pulls
	// readings from (peers.go), read only under a scope that names peers.
	// Disposable like the placements: every reading in it is renewed by the
	// next answer from the machine that made it, so a section that will not
	// decode is set aside at the next pull and the readings start empty.
	peers map[string]peerRec

	// cond is what reading the file came to; held is each section's standing
	// with a write. The two answer different questions, and has is the one
	// place they are combined for a reader.
	cond condition

	// held marks a section whose typed value above is empty because what was
	// on disk could not be used, and which a write must therefore not treat
	// as an ordinary empty section. What that costs is the section's owner's
	// to say, at the operation that writes it: the request ledger is
	// quarantined and rebuilt with every account quiet (Claim), the
	// placements and runs are set aside and begun again, and the re-homes —
	// a person's decisions — are never written over.
	//
	// Under condNotJSON only the request ledger is held: the whole file is
	// kept aside at the commit, so the other sections do start empty, while
	// the ledger still owes its conservative silence. Under condUnreadable
	// every section is held, and nothing is written at all.
	held [nSections]bool

	// dirty gates the write: a run where every account was inside its quiet
	// period changes nothing, and rewriting the file to say so would be pure
	// contention.
	dirty bool

	problems []Problem
}

// has reports that a reader may take the section's typed value as what the
// file holds: the file was read whole and the section decoded. An empty
// section then means nothing was recorded, never that nothing could be read.
func (d *doc) has(s section) bool {
	return (d.cond == condAbsent || d.cond == condDecoded) && !d.held[s]
}

func (d *doc) readOnly() bool { return d.version > Version }

// Snapshot is a read-only view of the document. Reads take no lock: every
// write lands by atomic rename, so a reader sees one whole version or the
// previous one, never a torn file.
//
// Every failure short of "a newer schema" degrades to something usable: an
// absent file is an empty store, and a section that will not decode is
// reported rather than thrown away.
type Snapshot struct {
	d       *doc
	vendor  config.Vendor
	spacing time.Duration
}

// Vendor is whose responses this snapshot holds: the store a body was read
// from says which vendor's parser reads it.
func (s Snapshot) Vendor() config.Vendor { return s.vendor }

func statePath(accountsRoot string) string {
	return filepath.Join(accountsRoot, "state.json")
}

// read decodes the document under accountsRoot. readPeers is whether the
// peers section is read at all: a store whose scope names no peer leaves it
// undecoded, unreported and carried as it stands.
func read(accountsRoot string, readPeers bool) *doc {
	d := &doc{
		root:     accountsRoot,
		raw:      map[string]jsontext.Value{},
		version:  Version,
		accounts: map[string]accountRec{},
		sessions: map[string]sessions.OwnerRec{},
		peers:    map[string]peerRec{},
	}
	data, err := os.ReadFile(statePath(accountsRoot))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			// The file is there and unreadable — permissions, an I/O error, a
			// filesystem that went away. Absent and unreadable must not be
			// conflated: the first means "nothing has happened yet" and the
			// second means "something is there and I cannot see it", and only
			// one of them makes it safe to write a fresh document.
			// Every section is held rather than empty: nothing in there was
			// read, so claiming the re-homes are readable would be a second
			// falsehood on top of the first.
			d.cond = condUnreadable
			for sec := range d.held {
				d.held[sec] = true
			}
			d.problems = append(d.problems, Problem{"document", err.Error() +
				" — nothing is being written until it can be read"})
			return d
		}
		// No document yet: an empty store.
		return d
	}
	d.cond = condDecoded
	if err := json.Unmarshal(data, &d.raw, asStored); err != nil {
		// The outer document is not JSON at all, so no section can be recovered
		// from it — per-section tolerance only works while the envelope holds.
		// No reader takes any section of it as read (has). The bytes are kept
		// aside before anything replaces them (commit does it), the ledger
		// stays conservative until a claim rebuilds it, and `check` reports
		// the whole thing.
		d.raw = map[string]jsontext.Value{}
		d.cond = condNotJSON
		d.held[secAccounts] = true
		d.problems = append(d.problems, Problem{"document",
			"not valid JSON — no section of it is read; the next write keeps it aside (state.json.unreadable, numbered when that name is taken) and the ledger rebuilds conservatively"})
		return d
	}

	// Each section decodes on its own, and one that will not is left empty,
	// marked and reported while the rest read on. An absent section decodes
	// and keeps the value it started from: an empty record, this version.
	decoded := func(section string, v any) bool {
		b, ok := d.raw[section]
		return !ok || json.Unmarshal(b, v, asStored) == nil
	}
	if !decoded("version", &d.version) {
		d.version = Version
		d.problems = append(d.problems, Problem{"version", "unreadable"})
	}
	if !decoded("accounts", &d.accounts) {
		d.accounts, d.held[secAccounts] = map[string]accountRec{}, true
		d.problems = append(d.problems, Problem{"accounts", "unreadable — quarantined; the request ledger rebuilds conservatively"})
	}
	// Validated whole: a section that decodes *around* a hollow record would
	// have check report it readable while routing silently ignores what it
	// holds.
	if !decoded("sessions", &d.sessions) || !validOwners(d.sessions) {
		d.sessions, d.held[secSessions] = map[string]sessions.OwnerRec{}, true
		d.problems = append(d.problems, Problem{"sessions", "unreadable — session re-homes are unavailable and will not be overwritten"})
	}
	if !decoded("placements", &d.placements) {
		d.placements, d.held[secPlacements] = placement.Ledger{}, true
		d.problems = append(d.problems, Problem{"placements", "unreadable — set aside at the next launch; placement starts from an empty record"})
	}
	if !decoded("runs", &d.runs) || !validRuns(d.runs) {
		d.runs, d.held[secRuns] = nil, true
		d.problems = append(d.problems, Problem{"runs", "unreadable — set aside at the next headless placement; running headless sessions stop counting as busy"})
	}
	switch {
	case !readPeers:
		d.held[secPeers] = true
	case !decoded("peers", &d.peers) || !validPeerRecs(d.peers):
		d.peers, d.held[secPeers] = map[string]peerRec{}, true
		d.problems = append(d.problems, Problem{"peers", "unreadable — set aside at the next pull; readings from other machines start empty"})
	}
	// A JSON null decodes into a map without error and leaves it nil. Nothing
	// here writes one, but a foreign or hand-edited document may, and a nil map
	// panics on the first assignment rather than failing any check above.
	if d.accounts == nil {
		d.accounts = map[string]accountRec{}
	}
	if d.sessions == nil {
		d.sessions = map[string]sessions.OwnerRec{}
	}
	if d.peers == nil {
		d.peers = map[string]peerRec{}
	}
	return d
}

// Version is the schema the document on disk carries, and ReadOnly says a
// newer headroom wrote it: it is read and never written.
func (s Snapshot) Version() int   { return s.d.version }
func (s Snapshot) ReadOnly() bool { return s.d.readOnly() }

// Problems lists what could not be read. Empty is the ordinary case.
func (s Snapshot) Problems() []Problem { return slices.Clone(s.d.problems) }

// Observation returns the newest usage response headroom itself stored for
// this account, if any is usable.
//
// A body stamped in the future is not usable: wall clock is the only axis
// available across processes, and a clock step backwards would otherwise
// leave a two-day-old number rendering as "just now" until the clock caught
// up. Rejecting it costs one fetch; accepting it is a silent lie.
func (s Snapshot) Observation(k Key, now time.Time) (Observation, bool) {
	r, ok := s.d.accounts[k.ID()]
	if !ok || r.Usage == nil || len(r.Usage.Body) == 0 {
		return Observation{}, false
	}
	if r.Usage.FetchedAtMS <= 0 {
		return Observation{}, false
	}
	if r.Usage.FetchedAtMS > now.Add(futureSkew).UnixMilli() {
		return Observation{}, false
	}
	return *r.Usage, true
}

// NextEligible is when this account may next be asked; the zero time means
// "now". The board's scheduler uses it to pick the instant of the next round;
// what a *row* says comes from the claim's own answer, so that a rendered
// deadline is always the one the claim actually applied.
//
// A deadline further out than the maximum cooldown is clamped (see deadline).
func (s Snapshot) NextEligible(k Key, now time.Time) time.Time {
	if !s.d.has(secAccounts) || s.d.readOnly() {
		// Nothing here can be trusted to say an account is eligible, and
		// guessing "eligible" is the guess that generates traffic.
		return now.Add(ceiling(s.spacing))
	}
	next, _ := s.d.deadline(k.ID(), now, ceiling(s.spacing))
	if next == 0 {
		return time.Time{}
	}
	return time.UnixMilli(next)
}

// deadline is when an account may next be asked, in Unix milliseconds. A
// stored deadline further out than ceil cannot have been written by this code
// — a clock stepped forward while a cooldown was live — and is cut to
// now+ceil with stepped set, so the claim that meets it can write the bound
// down.
func (d *doc) deadline(id string, now time.Time, ceil time.Duration) (next int64, stepped bool) {
	next = d.accounts[id].Request.NextEligibleMS
	if limit := now.Add(ceil).UnixMilli(); next > limit {
		return limit, true
	}
	return next, false
}

// Owners is every explicit re-home of this home. The map is the caller's to
// read, not to keep: a re-home is written by Place, with the launch it
// belongs to.
func (s Snapshot) Owners() map[string]sessions.OwnerRec {
	out := make(map[string]sessions.OwnerRec, len(s.d.sessions))
	maps.Copy(out, s.d.sessions)
	return out
}

// Placements is the record of launches as it stood when the document was read.
// It is the caller's to read, never to keep: a choice made on it is advice, and
// only Place — under the lock — may record one.
func (s Snapshot) Placements() placement.Ledger { return s.d.placements.Clone() }

// Runs is every headless session process recorded against this accounts
// root. A record says a process was started; whether it still runs is the
// reader's to verify, by its pid and start instant.
func (s Snapshot) Runs() []Run { return slices.Clone(s.d.runs) }

// OwnersReadable reports whether the re-homes were read: the file could be
// read whole and the sessions section decoded. False means routing falls back
// to derived evidence, which a launch that would re-home says out loud and
// `check` reports — rather than silently behaving as though no session was
// ever re-homed.
func (s Snapshot) OwnersReadable() bool { return s.d.has(secSessions) }

// AuditRecord is one ledger entry laid open for `check`. Nothing else reads
// the store this way: the surfaces ask about one account at a time and get
// answers, while the checker's job is to look at what is actually written.
type AuditRecord struct {
	ID             string
	Name           string
	FetchedAtMS    int64
	Body           jsontext.Value
	Strikes        int
	NextEligibleMS int64
}

// Audit lists every ledger entry in the document, in key order, so a report
// built from it reads the same on every run.
func (s Snapshot) Audit() []AuditRecord {
	out := make([]AuditRecord, 0, len(s.d.accounts))
	for _, id := range slices.Sorted(maps.Keys(s.d.accounts)) {
		r := s.d.accounts[id]
		rec := AuditRecord{
			ID:             id,
			Name:           r.Name,
			Strikes:        r.Request.Strikes,
			NextEligibleMS: r.Request.NextEligibleMS,
		}
		if r.Usage != nil {
			rec.FetchedAtMS, rec.Body = r.Usage.FetchedAtMS, r.Usage.Body
		}
		out = append(out, rec)
	}
	return out
}

// validOwners reports that every re-home record is whole. headroom is the only
// writer of these, so a hollow one is corruption rather than an old shape.
func validOwners(m map[string]sessions.OwnerRec) bool {
	for id, rec := range m {
		if id == "" || rec.Account == "" || rec.AtMS <= 0 {
			return false
		}
	}
	return true
}

func (d *doc) marshal() ([]byte, error) {
	// Start from the raw sections so anything this binary did not decode —
	// a newer schema's addition, a quarantined section — survives untouched.
	out := make(map[string]jsontext.Value, len(d.raw)+3)
	maps.Copy(out, d.raw)
	v, err := json.Marshal(Version)
	if err != nil {
		return nil, err
	}
	out["version"] = v
	// A section that decoded is written from what it now holds, and one that
	// is gone — emptied, where its rule says empty means absent — leaves the
	// file. One that did not decode is not touched: its raw bytes above go
	// back as they were read.
	put := func(sec section, gone bool, val any) {
		switch {
		case d.held[sec] || err != nil:
			// Carried raw, or the write has already failed.
		case gone:
			delete(out, sec.String())
		default:
			out[sec.String()], err = json.Marshal(val, asStored)
		}
	}
	put(secAccounts, false, d.accounts)
	if d.cond == condNotJSON && d.held[secAccounts] {
		// The file was not JSON and no claim has rebuilt the ledger yet: the
		// silence it owes is kept by writing the section as one no reader
		// decodes, so the next reader holds it too and the first claim, not
		// whichever write came first, rebuilds it quiet.
		out[secAccounts.String()] = jsontext.Value(`"unreadable: rebuilt quiet by the next claim"`)
	}
	put(secSessions, false, d.sessions)
	put(secRuns, len(d.runs) == 0, d.runs)
	put(secPlacements, len(d.placements.Recent) == 0 && len(d.placements.Last) == 0, d.placements)
	put(secPeers, len(d.peers) == 0, d.peers)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out, asStored, jsontext.WithIndent("  "))
}

// setAside quarantines a disposable section that did not decode: its bytes
// move aside under a name nothing reads, and the document is marked for the
// write that rebuilds the section from the empty value read left in its
// place — so nothing that was there is destroyed. Only the disposable ledger's
// sections are ever set aside, each by the operation that knows what rebuilding
// it owes; the re-homes are human decisions, never written over. A section
// that decoded is left alone.
func (d *doc) setAside(sec section) {
	if !d.held[sec] {
		return
	}
	if b, ok := d.raw[sec.String()]; ok {
		d.raw[fmt.Sprintf("%s_unreadable", sec)] = b
		delete(d.raw, sec.String())
	}
	d.held[sec] = false
	d.dirty = true
}
