package render

import (
	"slices"
	"strings"

	"github.com/qiushiyan/headroom/internal/accountstate"
	"github.com/qiushiyan/headroom/internal/config"
	"github.com/qiushiyan/headroom/internal/placement"
	"github.com/qiushiyan/headroom/internal/tag"
	"github.com/qiushiyan/headroom/internal/usage"
)

// ModelQuota shows only limits this session would spend. Placement can
// still prefer another account because a different model is near its limit.
func ModelQuota(v accountstate.Facts, model string, now int64) (string, string) {
	if v.Obs == nil {
		return "unknown", "no reading"
	}
	var parts []string
	var low, general, scoped bool
	unknown := false
	for _, r := range v.Obs.Rows {
		label := r.Label
		switch v.Vendor {
		case config.Claude:
			if r.Model != "" && !placement.SameModel(model, r.Model) {
				continue
			}
			switch r.Kind {
			case usage.KindSession:
				label = "5h"
			case usage.KindWeeklyAll:
				label = "7d"
			case usage.KindWeeklyScoped:
				label = model + "-7d"
			}
			scoped = scoped || r.Model != ""
			general = general || r.Model == ""
		case config.Codex:
			if usage.General(v.Vendor, r) {
				general = true
			} else if r.Group != usage.CodexGroupAdditional || r.Feature != "astra_model" {
				continue
			}
		case config.Agy:
			if r.Model != model {
				continue
			}
			label = r.Group
			general = true
		}
		cell := Palette{}.cellFor(r, now)
		if r.IdentityState == tag.Bad {
			cell.pct = "?%"
		}
		parts = append(parts, Sanitize(label)+"="+cell.pct+"/"+cell.reset)
		unknown = unknown || r.Drifted() || r.RolledOver(now)
		low = low || r.Percent >= placement.NearLimitPercent
	}
	if !general {
		parts = append(parts, "no general reading")
		unknown = true
	}
	if v.Vendor == config.Claude && model == "fable" && !scoped {
		parts = append(parts, "fable-7d=?")
		unknown = true
	}
	if !v.Fresh(now) {
		parts = append(parts, "stale")
		unknown = true
	}
	if v.Health != accountstate.HealthOK {
		parts = append(parts, "check login")
		unknown = true
	}
	if v.Obs.Allowance.State == usage.AllowanceBad {
		parts = append(parts, "allowance?")
		unknown = true
	}
	if slices.Contains(v.Obs.Allowance.BlockedMeters, "astra_model") {
		return "blocked", strings.Join(append(parts, "Astra blocked by vendor"), "  ")
	}
	status := "ready"
	if unknown {
		status = "unknown"
	} else if low {
		status = "low"
	}
	return status, strings.Join(parts, "  ")
}
