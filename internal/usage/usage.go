// Package usage reads the vendor limits response and tags malformed fields.
package usage

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"math"
	"strconv"
	"time"

	"github.com/qiushiyan/headroom/internal/tag"
)

// Row is the response contract: one rendered line per limit.
//
// Kind, Group and Model are the vendor's own identity vocabulary, carried
// verbatim so a machine consumer selects a row by decoded fields — never by
// matching the rendered Label, which is prose and changes the day a model is
// renamed. Observed vocabulary (perishable, like everything here): kind
// "session" | "weekly_all" | "weekly_scoped", group "session" | "weekly",
// model the display name a weekly_scoped row is scoped to ("Fable"). The
// sets are open — an unrecognized kind still carries through and labels
// itself — and Label stays derived from these fields alone, so the two can
// never disagree.
type Row struct {
	Label        string
	Kind         string // decoded "kind"; "" when absent
	Group        string // decoded "group"; "" when absent
	Model        string // decoded scope.model.display_name; "" when unscoped
	Percent      int    // 0 when PercentState is tag.Bad
	ResetAt      int64  // unix seconds; 0 = unknown or absent
	Severity     string
	PercentState tag.State // tag.OK or tag.Bad
	ResetState   tag.State // tag.OK, tag.None, or tag.Bad

	// IdentityState is tag.Bad when the row cannot be selected as what it
	// claims to be: an identity field present under a type it has never
	// had, a missing kind, a scoped row that no longer says what it is
	// scoped to, a known unscoped kind carrying a model, or another row of
	// the same reading claiming the same identity (Shared). There is no
	// tag.None — a limit that cannot say which limit it is isn't
	// legitimately anonymous, it is unselectable, and only `check` failing
	// will surface that before a consumer quietly stops matching.
	IdentityState tag.State

	// WindowSeconds is the window's stated duration; 0 when the vendor does
	// not state one, which is every Claude Code row. Feature is the metered
	// feature an additional Codex limit applies to; "" otherwise. Together
	// with Kind, Group and Model they are the row's identity: two windows
	// that differ only in duration are different limits.
	WindowSeconds int64
	Feature       string

	// Shared marks a row whose identity another row of the same reading also
	// claims. Selecting by identity then returns two figures, and choosing
	// either would present a guess as the limit: every such row is tagged
	// IdentityState Bad and keeps what it reported. It is said apart from the
	// other identity failures because its fields did decode — this vocabulary
	// cannot tell the rows apart, which is not a claim that the vendor may
	// never send two.
	Shared bool

	// Unstarted marks a window nobody has spent against yet: the vendor
	// reports a reset one full window away that slides forward with every
	// request, so the instant means nothing. It is a fact about the row, not a
	// fourth field state — ResetState stays None and ResetAt stays 0, so an
	// unstarted row can never read as rolled over.
	Unstarted bool
}

// The Claude Code kinds this binary knows. The set is open: an unknown kind
// is carried, labels itself and sorts after these.
const (
	KindSession      = "session"       // the 5h window, opened by the first request after one ends
	KindWeeklyAll    = "weekly_all"    // the all-models weekly window
	KindWeeklyScoped = "weekly_scoped" // a weekly window scoped to one model (Model names it)
)

// Identity is what selects a row among the rows of one reading: every decoded
// field that says which limit it is. Two rows with one Identity are one limit
// said twice, as far as any consumer selecting by these fields can tell; it
// is the key duplicate detection, the board's columns and a consumer's match
// all compare.
type Identity struct {
	Kind, Group, Model, Feature string
	WindowSeconds               int64
}

// Identity is the row's.
func (r Row) Identity() Identity {
	return Identity{Kind: r.Kind, Group: r.Group, Model: r.Model, Feature: r.Feature, WindowSeconds: r.WindowSeconds}
}

// markShared tags every row whose identity another row of the reading also
// claims: Shared, and IdentityState Bad, on all of them. A row whose identity
// already failed the contract claims none, and is left as it is. It is the
// last step of every parse, so no reader of a reading meets two rows it
// could both select.
func markShared(rows []Row) {
	seen := make(map[Identity]int, len(rows))
	for _, r := range rows {
		if r.IdentityState != tag.Bad {
			seen[r.Identity()]++
		}
	}
	for i := range rows {
		if rows[i].IdentityState != tag.Bad && seen[rows[i].Identity()] > 1 {
			rows[i].Shared, rows[i].IdentityState = true, tag.Bad
		}
	}
}

// Drifted reports whether any field was present but unparseable.
func (r Row) Drifted() bool {
	return r.PercentState == tag.Bad || r.ResetState == tag.Bad || r.IdentityState == tag.Bad
}

// RolledOver reports that the window this row describes has ended: its own
// reset instant is in the past.
//
// The percent then describes a window nobody is spending against any more. It
// is not stale in the ordinary sense — the observation can be seconds old and
// still say this — and it is not drift, because the field parsed. It is simply
// no longer an answer to "how much headroom is left", and a low percent left
// standing reads as headroom that may not exist.
func (r Row) RolledOver(now int64) bool {
	return r.ResetAt != 0 && r.ResetAt <= now
}

var ErrUnparseable = errors.New("response not parseable")

// lenient reads a vendor's document whatever its strings and names hold: what
// headroom needs of it is judged field by field, never by the encoding.
var lenient = json.JoinOptions(jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true))

// ParseLimits decodes the current limits envelope. An empty array is an
// observation of no limits; a missing or malformed array is an unknown response.
func ParseLimits(body []byte) ([]Row, error) {
	var top map[string]any
	if err := json.Unmarshal(body, &top, lenient); err != nil {
		return nil, ErrUnparseable
	}
	entries, ok := top["limits"].([]any)
	if !ok {
		return nil, ErrUnparseable
	}
	rows := make([]Row, 0, len(entries))
	for _, entry := range entries {
		e, ok := entry.(map[string]any)
		if !ok {
			return nil, ErrUnparseable
		}
		rows = append(rows, parseEntry(e))
	}
	markShared(rows)
	return rows, nil
}

func parseEntry(e map[string]any) Row {
	pct, pctState := parsePercent(e["percent"])
	resetAt, resetState := parseReset(e["resets_at"])

	sev := "normal"
	if v, present := e["severity"]; present && v != nil {
		sev, _ = v.(string)
	}

	kind, kindOK := identField(e, "kind")
	group, groupOK := identField(e, "group")
	model, modelOK := scopedModel(e)

	identState := tag.OK
	switch {
	case !kindOK || !groupOK || !modelOK:
		identState = tag.Bad
	case kind == "":
		// kind is the selector consumers use to identify a limit.
		identState = tag.Bad
	case kind == KindWeeklyScoped && model == "":
		// A scoped row that no longer names its scope. Left untagged it
		// would either masquerade under the all-models label or vanish from
		// every consumer's match — both silent.
		identState = tag.Bad
	case (kind == KindSession || kind == KindWeeklyAll) && model != "":
		// The known unscoped kinds contradicted by a model scope: a "5h
		// session" carrying a model is drift wearing a valid selector.
		// Unknown kinds stay untagged — new vendor vocabulary is carried
		// and selectable, not an alarm.
		identState = tag.Bad
	case contradictsGroup(kind, group):
		identState = tag.Bad
	}

	// Label derives from the decoded fields alone. The fallback prefers kind
	// over group because kind is the more specific of the two ("weekly_scoped"
	// says more than "weekly").
	var label string
	switch {
	case kind == KindSession:
		label = "5h session"
	case model != "":
		label = model + " (7d)"
	case kind == KindWeeklyAll || (group == "weekly" && kind != KindWeeklyScoped):
		label = "All models (7d)"
	case kind != "":
		label = kind
	case group != "":
		label = group
	default:
		label = "?"
	}

	return Row{
		Label:         label,
		Kind:          kind,
		Group:         group,
		Model:         model,
		Percent:       pct,
		ResetAt:       resetAt,
		Severity:      sev,
		PercentState:  pctState,
		ResetState:    resetState,
		IdentityState: identState,
	}
}

func parsePercent(v any) (int, tag.State) {
	switch n := v.(type) {
	case float64:
		return percentOf(n)
	case string:
		if f, err := strconv.ParseFloat(n, 64); err == nil {
			return percentOf(f)
		}
	}
	return 0, tag.Bad
}

// percentOf is a decoded percent as a row carries it. A value that is not a
// finite number an int holds exactly — NaN or Inf, which strconv reads from a
// string, or a magnitude past 2^53, whose conversion is the platform's guess —
// is no figure, and a figure of 0 would read as the most room there is.
func percentOf(f float64) (int, tag.State) {
	if math.IsNaN(f) || math.Abs(f) > 1<<53 {
		return 0, tag.Bad
	}
	return int(math.Round(f)), tag.OK
}

func parseReset(v any) (int64, tag.State) {
	switch t := v.(type) {
	case nil:
		return 0, tag.None
	case string:
		if t == "" {
			return 0, tag.None
		}
		if ts, err := time.Parse(time.RFC3339, t); err == nil {
			if sec := ts.Unix(); sec > 0 {
				return sec, tag.OK
			}
			return 0, tag.None
		}
		return 0, tag.Bad
	case float64:
		// Numeric epoch seconds: Claude Code has only ever sent a string
		// here, but a drift to numbers is handled, not papered over — and
		// Codex's reset_at has only ever been one.
		if sec := int64(t); sec > 0 {
			return sec, tag.OK
		}
		return 0, tag.None
	default:
		return 0, tag.Bad
	}
}

// contradictsGroup reports a known kind under the wrong group — drift a
// consumer enumerating by group equality would otherwise miss silently, both
// fields looking healthy alone. Group is optional; unknown kinds constrain
// nothing: new vendor vocabulary is carried through.
func contradictsGroup(kind, group string) bool {
	if group == "" {
		return false
	}
	switch kind {
	case KindSession:
		return group != "session"
	case KindWeeklyAll, KindWeeklyScoped:
		return group != "weekly"
	}
	return false
}

// identField decodes one of the flat identity fields: the string the vendor
// sent, "" when absent or null. ok=false means present under another type —
// identity is matched by equality, and a number coerced to prose is not an
// identity, it is drift wearing one.
func identField(e map[string]any, key string) (string, bool) {
	v, present := e[key]
	if !present || v == nil {
		return "", true
	}
	s, ok := v.(string)
	return s, ok
}

// scopedModel decodes scope.model.display_name. Absent or null at any level
// is an unscoped row; a non-object scope or model, or a non-string name, is
// drift. (scope.model.id exists in the observed document but has only ever
// been null; it becomes the better selector the day the vendor populates it.)
func scopedModel(e map[string]any) (string, bool) {
	v, present := e["scope"]
	if !present || v == nil {
		return "", true
	}
	scope, ok := v.(map[string]any)
	if !ok {
		return "", false
	}
	mv, present := scope["model"]
	if !present || mv == nil {
		return "", true
	}
	model, ok := mv.(map[string]any)
	if !ok {
		return "", false
	}
	dv, present := model["display_name"]
	if !present || dv == nil {
		return "", true
	}
	s, ok := dv.(string)
	return s, ok
}
