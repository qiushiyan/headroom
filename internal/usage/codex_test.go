package usage

import (
	"fmt"
	"testing"
	"time"

	"github.com/qiushiyan/headroom/internal/config"
	"github.com/qiushiyan/headroom/internal/tag"
)

// observedCodexBody is one real response with its identifiers replaced
// (codex-cli 0.155.0, 2026-09-21).
const observedCodexBody = `{"plan_type":"pro","account_id":"acct-1","user_id":"user-1","email":"a@x.com",
 "rate_limit":{"allowed":true,"limit_reached":false,
   "primary_window":{"used_percent":93,"limit_window_seconds":604800,
     "reset_after_seconds":259060,"reset_at":1790239759},
   "secondary_window":null},
 "code_review_rate_limit":null,
 "additional_rate_limits":null,
 "model_usage":{"gpt-6-astra":{"available":true,"available_at":null,"credits_would_enable":false}},
 "credits":{"has_credits":false,"unlimited":false,"overage_limit_reached":false,"balance":"0",
   "approx_local_messages":[0,0],"approx_cloud_messages":[0,0]},
 "spend_control":{"reached":false,"individual_limit":null},
 "rate_limit_reached_type":null,"promo":null,
 "rate_limit_reset_credits":{"available_count":1,"applicable_available_count":0}}`

func window(pct any, secs, after, at any) string {
	return fmt.Sprintf(`{"used_percent":%v,"limit_window_seconds":%v,"reset_after_seconds":%v,"reset_at":%v}`, pct, secs, after, at)
}

func codexBody(rateLimit, rest string) []byte {
	if rest != "" {
		rest = "," + rest
	}
	return []byte(`{"rate_limit":` + rateLimit + rest + `}`)
}

func mustCodex(t *testing.T, body []byte) Reading {
	t.Helper()
	r, err := Parse(config.Codex, body)
	if err != nil {
		t.Fatalf("Parse: %v\n%s", err, body)
	}
	return r
}

func TestCodexObservedBody(t *testing.T) {
	r := mustCodex(t, []byte(observedCodexBody))
	if r.AccountID != "acct-1" || r.UserID != "user-1" || r.Plan != "pro" {
		t.Errorf("identity = %q %q %q", r.AccountID, r.UserID, r.Plan)
	}
	if r.Allowance.State != AllowanceAllowed || r.Allowance.Reason != "" || len(r.Allowance.BlockedFeatures) != 0 {
		t.Errorf("allowance = %+v", r.Allowance)
	}
	if len(r.Rows) != 1 {
		t.Fatalf("rows = %+v", r.Rows)
	}
	want := Row{Label: "weekly", Kind: "primary", Group: "rate_limit", Percent: 93, ResetAt: 1790239759,
		Severity: "normal", WindowSeconds: 604800}
	if r.Rows[0] != want {
		t.Errorf("row = %+v\nwant  %+v", r.Rows[0], want)
	}
	if r.Drifted() {
		t.Error("the observed body reads as drifted")
	}
}

// The row table: slot, group, feature, duration — the vendor's own words —
// and the label derived from them alone.
func TestCodexRowsAndLabels(t *testing.T) {
	body := codexBody(
		`{"allowed":true,"limit_reached":false,"primary_window":`+window(10, 18000, 900, 1790000000)+
			`,"secondary_window":`+window(40, 604800, 9000, 1790500000)+`}`,
		`"code_review_rate_limit":{"allowed":true,"limit_reached":false,"primary_window":`+window(5, 604800, 100, 1790500000)+`},
		 "additional_rate_limits":[
		   {"limit_name":"Astra","metered_feature":"astra_model","rate_limit":{"allowed":true,"limit_reached":false,"primary_window":`+window(7, 86400*3, 100, 1790100000)+`}},
		   {"limit_name":"","metered_feature":"cloud_tasks","rate_limit":{"primary_window":`+window(1, 5400, 100, 1790100000)+`}}]`)
	r := mustCodex(t, body)
	type ident struct {
		label, kind, group, feature string
		secs                        int64
	}
	want := []ident{
		{"5h", "primary", "rate_limit", "", 18000},
		{"weekly", "secondary", "rate_limit", "", 604800},
		{"weekly code review", "primary", "code_review_rate_limit", "", 604800},
		{"3d Astra", "primary", "additional", "astra_model", 259200},
		{"2h cloud_tasks", "primary", "additional", "cloud_tasks", 5400},
	}
	if len(r.Rows) != len(want) {
		t.Fatalf("rows = %+v", r.Rows)
	}
	for i, w := range want {
		g := r.Rows[i]
		if (ident{g.Label, g.Kind, g.Group, g.Feature, g.WindowSeconds}) != w {
			t.Errorf("row %d = %+v, want %+v", i, g, w)
		}
		if g.Model != "" || g.Severity != "normal" || g.Drifted() {
			t.Errorf("row %d: model %q severity %q drifted %v", i, g.Model, g.Severity, g.Drifted())
		}
	}
}

// The reset table. The three field states stay three; unstarted is a
// separate fact, and its ResetAt of 0 means it can never read as rolled over.
func TestCodexResetStates(t *testing.T) {
	for _, c := range []struct {
		name      string
		win       string
		state     tag.State
		unstarted bool
		resetAt   int64
	}{
		{"a parseable instant", window(10, 604800, 100, 1790000000), tag.OK, false, 1790000000},
		{"the vendor states no reset", window(10, 604800, 100, "null"), tag.None, false, 0},
		{"present but unparseable", window(10, 604800, 100, `{"at":1}`), tag.Bad, false, 0},
		{"never used: a full window away", window(0, 604800, 604800, 1790604800), tag.None, true, 0},
		{"0% one second into a started window", window(0, 604800, 604799, 1790604799), tag.OK, false, 1790604799},
		{"a full window away but something was spent", window(1, 604800, 604800, 1790604800), tag.OK, false, 1790604800},
		// What was spent, not what the percent rounds to: a sliver of use
		// starts the window, and its reset is real.
		{"0.1% used rounds to 0% yet starts the window", window(0.1, 604800, 604800, 1790604800), tag.OK, false, 1790604800},
		{"unstarted shape with an undecodable remaining time", window(0, 604800, `"604800"`, 1790604800), tag.OK, false, 1790604800},
	} {
		row := mustCodex(t, codexBody(`{"primary_window":`+c.win+`}`, "")).Rows[0]
		if row.ResetState != c.state || row.Unstarted != c.unstarted || row.ResetAt != c.resetAt {
			t.Errorf("%s: state %v unstarted %v resetAt %d", c.name, row.ResetState, row.Unstarted, row.ResetAt)
		}
		if c.unstarted && row.RolledOver(1<<40) {
			t.Errorf("%s: an unstarted row read as rolled over", c.name)
		}
	}
}

// Rejecting the envelope is separate from degrading a field.
func TestCodexEnvelopeAndDegradation(t *testing.T) {
	for _, body := range []string{`[]`, `null`, `broken`, `{"plan_type":"pro"}`, `{"rate_limit":"soon"}`} {
		if _, err := Parse(config.Codex, []byte(body)); err == nil {
			t.Errorf("%s: parsed, want unparseable", body)
		}
	}
	// A null rate_limit is an observation of no limits.
	if r := mustCodex(t, codexBody(`null`, "")); len(r.Rows) != 0 || r.Allowance.State != AllowanceUnknown {
		t.Errorf("null rate_limit: %+v", r)
	}
	if r := mustCodex(t, codexBody(`null`, `"note":"\ud83d`+"\xff"+`","note":""`)); len(r.Rows) != 0 {
		t.Errorf("odd strings beside the limits: %+v", r)
	}
	// Null windows, a null limit object and null additional limits add no rows.
	r := mustCodex(t, codexBody(`{"allowed":true,"limit_reached":false,"primary_window":null,"secondary_window":null}`,
		`"code_review_rate_limit":null,"additional_rate_limits":null`))
	if len(r.Rows) != 0 || r.Drifted() {
		t.Errorf("null windows: %+v", r.Rows)
	}

	for _, c := range []struct {
		name                     string
		win                      string
		percent, reset, identity tag.State
	}{
		{"a percent under a wrong type", window(`"93"`, 604800, 1, 1790000000), tag.Bad, tag.OK, tag.OK},
		{"a percent int cannot hold", window(`1e30`, 604800, 1, 1790000000), tag.Bad, tag.OK, tag.OK},
		{"a missing percent", `{"limit_window_seconds":604800,"reset_at":1790000000}`, tag.Bad, tag.OK, tag.OK},
		{"a non-positive duration", window(10, 0, 1, 1790000000), tag.OK, tag.OK, tag.Bad},
		{"a duration under a wrong type", window(10, `"604800"`, 1, 1790000000), tag.OK, tag.OK, tag.Bad},
		{"a window that is not an object", `7`, tag.Bad, tag.None, tag.Bad},
	} {
		rows := mustCodex(t, codexBody(`{"primary_window":`+c.win+`}`, "")).Rows
		if len(rows) != 1 {
			t.Fatalf("%s: rows = %+v", c.name, rows)
		}
		g := rows[0]
		if g.PercentState != c.percent || g.ResetState != c.reset || g.IdentityState != c.identity || !g.Drifted() {
			t.Errorf("%s: %+v", c.name, g)
		}
		if g.PercentState == tag.Bad && g.Percent != 0 {
			t.Errorf("%s: a bad percent kept a figure", c.name)
		}
	}

	// A malformed limit beside the main one is one bad row — never dropped
	// silently, so `check` fails on it.
	for _, c := range []struct{ field, value, group string }{
		{"additional_rate_limits", `[7]`, CodexGroupAdditional},
		{"additional_rate_limits", `[{"limit_name":"x"}]`, CodexGroupAdditional},
		{"additional_rate_limits", `[{"metered_feature":"f","rate_limit":"x"}]`, CodexGroupAdditional},
		{"additional_rate_limits", `{"not":"a list"}`, CodexGroupAdditional},
		{"code_review_rate_limit", `7`, CodexGroupCodeReview},
	} {
		r := mustCodex(t, codexBody(`null`, `"`+c.field+`":`+c.value))
		if len(r.Rows) != 1 || r.Rows[0].IdentityState != tag.Bad || r.Rows[0].Group != c.group {
			t.Errorf("%s %s: rows = %+v", c.field, c.value, r.Rows)
		}
	}
}

// The allowance table, first match wins.
func TestCodexAllowance(t *testing.T) {
	rl := func(fields string) string { return `{` + fields + `}` }
	for _, c := range []struct {
		name   string
		body   []byte
		want   AllowanceState
		reason string
	}{
		{"allowed is false", codexBody(rl(`"allowed":false,"limit_reached":false`), ""), AllowanceBlocked, "rate_limit.allowed is false"},
		{"limit reached", codexBody(rl(`"allowed":true,"limit_reached":true`), ""), AllowanceBlocked, "rate_limit.limit_reached"},
		{"spend control reached", codexBody(rl(`"allowed":true,"limit_reached":false`), `"spend_control":{"reached":true}`), AllowanceBlocked, "spend_control.reached"},
		// The wire form is an object naming the kind (the vendor's
		// RateLimitReachedType{type}); it alone is positive evidence.
		{"a reached type", codexBody(rl(`"allowed":true,"limit_reached":false`), `"rate_limit_reached_type":{"type":"workspace_owner_usage_limit_reached"}`), AllowanceBlocked, "workspace_owner_usage_limit_reached"},
		{"a reached kind this binary has never heard of", codexBody(rl(`"allowed":true,"limit_reached":false`), `"rate_limit_reached_type":{"type":"team_budget_exhausted"}`), AllowanceBlocked, "team_budget_exhausted"},
		{"a reached type spelled as a bare string is handled, not flagged", codexBody(rl(`"allowed":true,"limit_reached":false`), `"rate_limit_reached_type":"rate_limit_reached"`), AllowanceBlocked, "rate_limit_reached"},
		{"a reached type object without a kind", codexBody(rl(`"allowed":true,"limit_reached":false`), `"rate_limit_reached_type":{}`), AllowanceBad, ""},
		{"a reached type object with an empty kind", codexBody(rl(`"allowed":true,"limit_reached":false`), `"rate_limit_reached_type":{"type":""}`), AllowanceBad, ""},
		// Every field says blocked: the vendor's own reason is the one named.
		{"the reached type outranks the fields that agree with it", codexBody(rl(`"allowed":false,"limit_reached":true`), `"spend_control":{"reached":true},"rate_limit_reached_type":{"type":"workspace_owner_usage_limit_reached"}`), AllowanceBlocked, "workspace_owner_usage_limit_reached"},
		{"blocked beside a malformed sibling", codexBody(rl(`"allowed":false,"limit_reached":"no"`), ""), AllowanceBlocked, "rate_limit.allowed is false"},
		{"blocked with low percents", codexBody(rl(`"allowed":false,"limit_reached":false,"primary_window":`+window(3, 604800, 5, 1790000000)), ""), AllowanceBlocked, "rate_limit.allowed is false"},
		// Each of the four fields drifts on its own.
		{"a malformed field and nothing positive", codexBody(rl(`"allowed":true,"limit_reached":"no"`), ""), AllowanceBad, ""},
		{"a malformed allowed and nothing positive", codexBody(rl(`"allowed":"yes","limit_reached":false`), ""), AllowanceBad, ""},
		{"a malformed spend flag and nothing positive", codexBody(rl(`"allowed":true,"limit_reached":false`), `"spend_control":{"reached":"no"}`), AllowanceBad, ""},
		{"a malformed reached type", codexBody(rl(`"allowed":true,"limit_reached":false`), `"rate_limit_reached_type":7`), AllowanceBad, ""},
		{"an empty reached type is malformed, neither a block nor allowed", codexBody(rl(`"allowed":true,"limit_reached":false`), `"rate_limit_reached_type":""`), AllowanceBad, ""},
		{"a null boolean is absence, as a null window is", codexBody(rl(`"allowed":true,"limit_reached":false`), `"spend_control":{"reached":null}`), AllowanceAllowed, ""},
		{"a malformed spend control", codexBody(rl(`"allowed":true,"limit_reached":false`), `"spend_control":"x"`), AllowanceBad, ""},
		{"allowed", codexBody(rl(`"allowed":true,"limit_reached":false`), `"spend_control":{"reached":false},"rate_limit_reached_type":null`), AllowanceAllowed, ""},
		{"allowed alone says too little", codexBody(rl(`"allowed":true`), ""), AllowanceUnknown, ""},
		{"nothing said", codexBody(`null`, ""), AllowanceUnknown, ""},
	} {
		r := mustCodex(t, c.body)
		if r.Allowance.State != c.want || r.Allowance.Reason != c.reason {
			t.Errorf("%s: allowance = %+v, want %v %q", c.name, r.Allowance, c.want, c.reason)
		}
		if (c.want == AllowanceBad) != r.Drifted() {
			t.Errorf("%s: drifted = %v", c.name, r.Drifted())
		}
	}
	// Every Claude Code response is unknown — and unknown never blocks.
	if r, err := Parse(config.Claude, []byte(`{"limits":[]}`)); err != nil || r.Allowance.State != AllowanceUnknown {
		t.Errorf("claude reading = %+v %v", r, err)
	}
}

// A block on one feature is named and never changes the account state — even
// when the entry has no windows at all.
func TestCodexFeatureOnlyBlocks(t *testing.T) {
	r := mustCodex(t, codexBody(`{"allowed":true,"limit_reached":false}`,
		`"code_review_rate_limit":{"allowed":false,"limit_reached":true},
		 "additional_rate_limits":[{"limit_name":"Astra","metered_feature":"astra_model","rate_limit":{"allowed":true,"limit_reached":true}},
		                           {"limit_name":"","metered_feature":"cloud_tasks","rate_limit":{"allowed":false}},
		                           {"limit_name":"Fine","metered_feature":"fine","rate_limit":{"allowed":true,"limit_reached":false}}]`))
	if r.Allowance.State != AllowanceAllowed {
		t.Errorf("a feature block changed the account state: %+v", r.Allowance)
	}
	want := []string{"code review", "Astra", "cloud_tasks"}
	if fmt.Sprint(r.Allowance.BlockedFeatures) != fmt.Sprint(want) {
		t.Errorf("blocked features = %v, want %v", r.Allowance.BlockedFeatures, want)
	}
	if len(r.Rows) != 0 {
		t.Errorf("rows = %+v", r.Rows)
	}
}

// One dispatch: the vendor decides the parser, and neither reads the other's
// document as its own.
func TestParseDispatch(t *testing.T) {
	claude := []byte(`{"limits":[{"kind":"session","percent":5}]}`)
	if r, err := Parse(config.Claude, claude); err != nil || len(r.Rows) != 1 || r.Rows[0].Kind != "session" {
		t.Errorf("claude: %+v %v", r, err)
	}
	if _, err := Parse(config.Codex, claude); err == nil {
		t.Error("a Claude Code body parsed as Codex")
	}
	if _, err := Parse(config.Claude, []byte(observedCodexBody)); err == nil {
		t.Error("a Codex body parsed as Claude Code")
	}
}

// Only a window the vendor renews on a fixed schedule has a period: a passed
// reset names the next one only there.
func TestPeriod(t *testing.T) {
	week := 7 * 24 * time.Hour
	cases := []struct {
		vendor config.Vendor
		row    Row
		want   time.Duration
	}{
		{config.Claude, Row{Kind: "weekly_all", Group: "weekly"}, week},
		{config.Claude, Row{Kind: "weekly_scoped", Group: "weekly", Model: "Fable"}, week},
		{config.Claude, Row{Kind: "session", Group: "session"}, 0},
		{config.Claude, Row{Kind: "weekly_all", IdentityState: tag.Bad}, 0},
		{config.Claude, Row{Kind: "monthly_all", Group: "monthly"}, 0},
		{config.Codex, Row{Kind: "secondary", Group: CodexGroupMain, WindowSeconds: 604800}, 0},
	}
	for _, c := range cases {
		if got := Period(c.vendor, c.row); got != c.want {
			t.Errorf("%s %s/%s: period %v, want %v", c.vendor, c.row.Kind, c.row.Group, got, c.want)
		}
	}
}

func TestSessionWindow(t *testing.T) {
	claude := []Row{
		{Kind: "weekly_all", Group: "weekly"},
		{Kind: "session", Group: "session"},
		{Kind: "weekly_scoped", Group: "weekly", Model: "Fable"},
	}
	if got := SessionWindow(config.Claude, claude); got != 1 {
		t.Errorf("claude session window = %d, want 1", got)
	}
	if got := SessionWindow(config.Claude, claude[:1]); got != -1 {
		t.Errorf("no session row = %d, want -1", got)
	}
	bad := []Row{{Kind: "session", IdentityState: tag.Bad}}
	if got := SessionWindow(config.Claude, bad); got != -1 {
		t.Errorf("a row that cannot say which limit it is = %d, want -1", got)
	}

	// Codex: the shortest window of the main rate limit, whatever its slot,
	// and never a code-review or additional limit however short.
	codex := []Row{
		{Kind: "primary", Group: CodexGroupMain, WindowSeconds: 604800},
		{Kind: "secondary", Group: CodexGroupMain, WindowSeconds: 18000},
		{Kind: "primary", Group: CodexGroupCodeReview, WindowSeconds: 3600},
		{Kind: "primary", Group: CodexGroupAdditional, Feature: "x", WindowSeconds: 60},
	}
	if got := SessionWindow(config.Codex, codex); got != 1 {
		t.Errorf("codex session window = %d, want 1", got)
	}
	if got := SessionWindow(config.Codex, codex[:1]); got != 0 {
		t.Errorf("a lone weekly window is the shortest there is: %d", got)
	}
	if got := SessionWindow(config.Codex, codex[2:]); got != -1 {
		t.Errorf("no main-limit window = %d, want -1", got)
	}
}
