package render

import (
	"testing"

	"github.com/qiushiyan/headroom/internal/accountstate"
	"github.com/qiushiyan/headroom/internal/config"
	"github.com/qiushiyan/headroom/internal/usage"
)

func TestModelQuota(t *testing.T) {
	const main = `"rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":4,"limit_window_seconds":604800,"reset_at":1800003600}}`
	const meter = `"additional_rate_limits":[{"metered_feature":"astra_model","limit_name":"Astra","rate_limit":`
	const agy = `{"agy":{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[
 {"name":"Gemini","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.2}]},
 {"name":"Other","buckets":[{"id":"3p-5h","window":"5h","remaining_fraction":1}]}]}}}}`
	for _, tc := range []struct {
		vendor                     config.Vendor
		model, body, state, detail string
	}{
		{config.Codex, "astra", `{` + main + `,"code_review_rate_limit":{"allowed":false,"primary_window":{"used_percent":99,"limit_window_seconds":604800}}}`, "ready", "weekly=4%/1.0h"},
		{config.Codex, "astra", `{` + main + `,` + meter + `{"allowed":false}}]}`, "blocked", "weekly=4%/1.0h  Astra blocked by vendor"},
		{config.Codex, "astra", `{` + main + `,` + meter + `{"primary_window":{"used_percent":90,"limit_window_seconds":18000}}}]}`, "low", "weekly=4%/1.0h  5h Astra=90%/—"},
		{config.Agy, "Gemini", agy, "low", "5h=80%/—"},
		{config.Agy, "Other", agy, "ready", "5h=0%/—"},
		{config.Claude, "opus", `{"limits":[{"kind":"weekly_all","group":"weekly","percent":"?"}]}`, "unknown", "7d=?%/—"},
		{config.Claude, "opus", `{"limits":[{"kind":"session","group":"session","percent":2,"resets_at":1799999999}]}`, "unknown", "5h=?%/rolled"},
		{config.Claude, "fable", `{"limits":[{"kind":"weekly_all","group":"weekly","percent":10}]}`, "unknown", "7d=10%/—  fable-7d=?"},
	} {
		r, err := usage.Parse(tc.vendor, []byte(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		v := accountstate.Facts{Vendor: tc.vendor, Obs: accountstate.FromReading(r, 1800000000, accountstate.SourceLive)}
		state, detail := ModelQuota(v, tc.model, 1800000000)
		if state != tc.state || detail != tc.detail {
			t.Errorf("%s: got %q %q want %q %q", tc.model, state, detail, tc.state, tc.detail)
		}
	}
}
