package usage

import (
	"errors"
	"testing"
	"time"

	"github.com/qiushiyan/headroom/internal/config"
	"github.com/qiushiyan/headroom/internal/tag"
)

func parseOne(t *testing.T, body string) Row {
	t.Helper()
	rows, err := ParseLimits([]byte(body))
	if err != nil {
		t.Fatalf("ParseLimits(%s): %v", body, err)
	}
	if len(rows) != 1 {
		t.Fatalf("ParseLimits(%s): got %d rows, want 1", body, len(rows))
	}
	return rows[0]
}

func TestParseLimitsModern(t *testing.T) {
	body := `{"limits":[
		{"kind":"session","percent":42.4,"resets_at":"2026-08-02T15:00:00Z","severity":"normal"},
		{"kind":"weekly_all","group":"weekly","percent":"88","resets_at":"2026-08-05T15:00:00.123+00:00"},
		{"kind":"weekly_scoped","group":"weekly","scope":{"model":{"display_name":"Claude Opus 4.5"}},"percent":10,"resets_at":null,"severity":"limit_reached"}
	]}`
	rows, err := ParseLimits([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("got %d rows", len(rows))
	}

	epoch := time.Date(2026, 8, 2, 15, 0, 0, 0, time.UTC).Unix()
	want0 := Row{Label: "5h session", Kind: "session", Percent: 42, ResetAt: epoch, Severity: "normal"}
	if rows[0] != want0 {
		t.Errorf("row0 = %+v, want %+v", rows[0], want0)
	}
	if rows[1].Label != "All models (7d)" || rows[1].Percent != 88 || rows[1].PercentState != tag.OK {
		t.Errorf("row1 = %+v", rows[1])
	}
	if rows[1].Group != "weekly" || rows[1].IdentityState != tag.OK {
		t.Errorf("row1 identity = %+v", rows[1])
	}
	if rows[1].ResetState != tag.OK {
		t.Errorf("fractional+offset timestamp should parse: %+v", rows[1])
	}
	// A model-scoped entry labels by model even when a group is present —
	// and the model travels decoded beside the label.
	if rows[2].Label != "Claude Opus 4.5 (7d)" || rows[2].Model != "Claude Opus 4.5" {
		t.Errorf("row2 = %+v", rows[2])
	}
	if rows[2].ResetAt != 0 || rows[2].ResetState != tag.None {
		t.Errorf("null resets_at should be tag.None: %+v", rows[2])
	}
	if rows[2].Severity != "limit_reached" {
		t.Errorf("severity lost: %+v", rows[2])
	}
}

func TestLimitsEnvelope(t *testing.T) {
	for _, body := range []string{`{"limits":[]}`, `{"limits":[],"five_hour":{"utilization":56}}`, `{"limits":[],"note":"\ud83d` + "\xff" + `","note":""}`} {
		rows, err := ParseLimits([]byte(body))
		if err != nil || len(rows) != 0 {
			t.Errorf("%s: %v, %v", body, rows, err)
		}
	}
	for _, body := range []string{`not json`, `[1,2]`, `{}`, `null`, `{"limits":null}`, `{"limits":{}}`, `{"limits":[42]}`, `{"limits":"bad","five_hour":{"utilization":56}}`, `{"five_hour":{"utilization":56}}`} {
		if _, err := ParseLimits([]byte(body)); !errors.Is(err, ErrUnparseable) {
			t.Errorf("%s: %v", body, err)
		}
	}
}

func TestDriftTags(t *testing.T) {
	// Percent present but malformed → renders 0, tagged bad.
	r := parseOne(t, `{"limits":[{"kind":"session","percent":"n/a","resets_at":"2026-08-02T15:00:00Z"}]}`)
	if r.Percent != 0 || r.PercentState != tag.Bad || !r.Drifted() {
		t.Errorf("bad percent: %+v", r)
	}
	// Percent absent entirely is also drift (the field is required).
	r = parseOne(t, `{"limits":[{"kind":"session"}]}`)
	if r.PercentState != tag.Bad {
		t.Errorf("missing percent: %+v", r)
	}
	// A value that is not a finite number int can hold is no figure:
	// strconv reads "NaN" and "Inf", and a conversion out of range is the
	// platform's guess. Untagged, "NaN" draws a green 0% that placement
	// counts as the most room on the machine.
	for _, pct := range []string{`"NaN"`, `"Inf"`, `"-Infinity"`, `1e30`, `-1e30`} {
		r = parseOne(t, `{"limits":[{"kind":"session","percent":`+pct+`}]}`)
		if r.Percent != 0 || r.PercentState != tag.Bad {
			t.Errorf("percent %s: %+v", pct, r)
		}
	}
	// Timestamp present but unparseable → tagged bad, distinct from absent.
	r = parseOne(t, `{"limits":[{"kind":"session","percent":1,"resets_at":"tomorrowish"}]}`)
	if r.ResetAt != 0 || r.ResetState != tag.Bad || !r.Drifted() {
		t.Errorf("bad timestamp: %+v", r)
	}
	// Absent / empty timestamps are legitimate (untouched window).
	for _, body := range []string{
		`{"limits":[{"kind":"session","percent":1}]}`,
		`{"limits":[{"kind":"session","percent":1,"resets_at":""}]}`,
	} {
		r = parseOne(t, body)
		if r.ResetState != tag.None || r.Drifted() {
			t.Errorf("absent timestamp should be tag.None: %+v", r)
		}
	}
	// Numeric epochs are accepted (handled drift, not papered over).
	r = parseOne(t, `{"limits":[{"kind":"session","percent":1,"resets_at":1754121600}]}`)
	if r.ResetAt != 1754121600 || r.ResetState != tag.OK {
		t.Errorf("numeric epoch: %+v", r)
	}
}

func TestLabelFallbacks(t *testing.T) {
	cases := []struct {
		body, want string
	}{
		{`{"limits":[{"kind":"monthly","percent":1}]}`, "monthly"},
		{`{"limits":[{"group":"monthly","percent":1}]}`, "monthly"},
		{`{"limits":[{"percent":1}]}`, "?"},
		// A scoped row that no longer names its scope must not masquerade as
		// the all-models weekly — a calm number under the wrong identity is
		// the misread this label exists to prevent.
		{`{"limits":[{"kind":"weekly_scoped","group":"weekly","percent":1}]}`, "weekly_scoped"},
	}
	for _, c := range cases {
		if r := parseOne(t, c.body); r.Label != c.want {
			t.Errorf("label for %s = %q, want %q", c.body, r.Label, c.want)
		}
	}
}

func TestIdentityFields(t *testing.T) {
	// The observed vendor vocabulary, decoded verbatim.
	r := parseOne(t, `{"limits":[{"kind":"weekly_scoped","group":"weekly","percent":1,
		"scope":{"model":{"id":null,"display_name":"Fable"},"surface":null}}]}`)
	if r.Kind != "weekly_scoped" || r.Group != "weekly" || r.Model != "Fable" ||
		r.IdentityState != tag.OK || r.Drifted() {
		t.Errorf("scoped row = %+v", r)
	}

	// Identity drift is tagged, never coerced to prose or blanked silently:
	// present-but-untyped fields, a scope that lost its shape, a scoped row
	// with no model name, and a row with no identity at all.
	for _, body := range []string{
		`{"limits":[{"kind":42,"percent":1}]}`,
		`{"limits":[{"kind":"session","group":7,"percent":1}]}`,
		`{"limits":[{"group":"weekly","scope":"model","percent":1}]}`,
		`{"limits":[{"group":"weekly","scope":{"model":"fable"},"percent":1}]}`,
		`{"limits":[{"group":"weekly","scope":{"model":{"display_name":9}},"percent":1}]}`,
		`{"limits":[{"kind":"weekly_scoped","group":"weekly","percent":1}]}`,
		`{"limits":[{"percent":1}]}`,
		// kind is the selector consumers hold; a modern row without it is a
		// row they silently stop matching, whatever else it carries.
		`{"limits":[{"group":"weekly","percent":1}]}`,
		`{"limits":[{"group":"weekly","percent":1,"scope":{"model":{"display_name":"Fable"}}}]}`,
		// The known kinds contradict a model scope: a "5h session" carrying a
		// model, or an all-models weekly scoped to one, is drift wearing a
		// valid selector.
		`{"limits":[{"kind":"session","group":"session","percent":1,"scope":{"model":{"display_name":"Fable"}}}]}`,
		`{"limits":[{"kind":"weekly_all","group":"weekly","percent":1,"scope":{"model":{"display_name":"Fable"}}}]}`,
		// A known kind under the wrong group: a consumer enumerating by
		// group equality silently misses the row, so the pair is drift even
		// though each field alone looks healthy.
		`{"limits":[{"kind":"session","group":"weekly","percent":1}]}`,
		`{"limits":[{"kind":"weekly_scoped","group":"session","percent":1,"scope":{"model":{"display_name":"Fable"}}}]}`,
	} {
		r := parseOne(t, body)
		if r.IdentityState != tag.Bad || !r.Drifted() {
			t.Errorf("identity for %s = %+v, want tag.Bad", body, r)
		}
	}

	// A null scope (the unscoped rows' ordinary spelling) is not drift.
	r = parseOne(t, `{"limits":[{"kind":"weekly_all","group":"weekly","percent":1,"scope":null}]}`)
	if r.Model != "" || r.IdentityState != tag.OK {
		t.Errorf("null scope = %+v", r)
	}
}

// Two rows of one reading claiming the same identity cannot be told apart by
// anything a consumer selects on, so both are tagged — identity bad, shared —
// and keep what they reported; a row beside them with an identity of its own
// is untouched, and one whose identity already failed claims none to share.
// Both vendors' readings end with the same step.
func TestRowsSharingAnIdentityAreBothTagged(t *testing.T) {
	rows, err := ParseLimits([]byte(`{"limits":[
		{"kind":"session","group":"session","percent":12},
		{"kind":"weekly_all","group":"weekly","percent":30},
		{"kind":"session","group":"session","percent":80},
		{"kind":"weekly_scoped","group":"weekly","percent":5,"scope":{"model":{"display_name":"Fable"}}},
		{"kind":"weekly_scoped","group":"weekly","percent":6,"scope":{"model":{"display_name":"Opus"}}},
		{"group":"weekly","percent":1},
		{"group":"weekly","percent":2}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	type got struct {
		pct    int
		shared bool
		ident  tag.State
	}
	want := []got{
		{12, true, tag.Bad}, {30, false, tag.OK}, {80, true, tag.Bad},
		{5, false, tag.OK}, {6, false, tag.OK}, // one kind, two models: two limits
		{1, false, tag.Bad}, {2, false, tag.Bad}, // no kind: unselectable already, sharing nothing
	}
	for i, r := range rows {
		if g := (got{r.Percent, r.Shared, r.IdentityState}); g != want[i] {
			t.Errorf("row %d: %+v, want %+v", i, g, want[i])
		}
		if r.PercentState != tag.OK {
			t.Errorf("row %d: a shared identity is not a percent that failed to parse", i)
		}
	}
	if !rows[0].Drifted() || rows[1].Drifted() {
		t.Error("a shared identity is drift check must see, and only on the rows that share it")
	}
	if i := SessionWindow(config.Claude, rows); i != -1 {
		t.Errorf("row %d was taken for the session window, though two rows claim to be it", i)
	}

	codex, err := Parse(config.Codex, []byte(`{"rate_limit":{"allowed":true,
		"primary_window":{"used_percent":10,"limit_window_seconds":18000,"reset_at":1},
		"secondary_window":{"used_percent":20,"limit_window_seconds":604800,"reset_at":1}}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range codex.Rows {
		if r.Shared || r.IdentityState == tag.Bad {
			t.Errorf("two windows of different lengths are two limits: %+v", r)
		}
	}
}
