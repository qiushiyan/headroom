package app

import (
	"bufio"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/qiushiyan/headroom/internal/accountstate"
	"github.com/qiushiyan/headroom/internal/config"
	"github.com/qiushiyan/headroom/internal/render"
)

// Models compares independent previews. No preview spends the next one's room.
func Models(w io.Writer, scopes []config.Scope, deps BoardDeps) error {
	boards, marks := fetchMarked(scopes, deps)
	now := time.Now()
	out := bufio.NewWriter(w)
	for i, b := range boards {
		var models []string
		switch b.Scope.Vendor {
		case config.Claude:
			models = []string{"opus", "fable"}
		case config.Codex:
			models = []string{"astra"}
		case config.Agy:
			writeAgyModels(out, b.Accounts, now.Unix())
			continue
		}
		for _, model := range models {
			d := marks[i].ForModel(model, now)
			status, detail := "blocked", "no eligible account"
			if d.HeldBy != "" {
				detail = "model limit"
				if d.RoomAt > now.Unix() {
					detail += " resets in " + render.Remaining(d.RoomAt-now.Unix())
				}
			} else if len(d.Candidates) == 0 && len(b.Accounts) > 0 {
				detail = "unreadable reservations"
			}
			ready := 0
			for _, a := range b.Accounts {
				c, ok := d.Find(a.Acct.Name)
				if !ok || c.Excluded != "" {
					continue
				}
				state, figures := render.ModelQuota(a.View, model, now.Unix())
				if state == "ready" {
					ready++
				}
				if c.Name == d.Chosen {
					status, detail = state, figures
				}
			}
			fmt.Fprintf(out, "%s %s room=%d/%d %s\n", model, status, ready, len(b.Accounts), detail)
		}
	}
	return out.Flush()
}

// Antigravity has one sign-in. Its own group names describe which models
// share a limit, so a new group needs no change to the command.
func writeAgyModels(out io.Writer, accounts []accountstate.Account, now int64) {
	if len(accounts) == 0 || accounts[0].View.Obs == nil || len(accounts[0].View.Obs.Rows) == 0 {
		fmt.Fprintln(out, "agy unknown no reading")
		return
	}
	v := accounts[0].View
	var seen []string
	for _, r := range v.Obs.Rows {
		if slices.Contains(seen, r.Model) {
			continue
		}
		seen = append(seen, r.Model)
		name := strings.ToLower(strings.TrimSpace(render.Sanitize(r.Model)))
		name = strings.TrimSuffix(name, " models")
		if name == "" {
			name = "?"
		}
		status, detail := render.ModelQuota(v, r.Model, now)
		fmt.Fprintf(out, "agy/%s %s %s\n", strings.Join(strings.Fields(name), "-"), status, detail)
	}
}
