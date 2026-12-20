package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiushiyan/headroom/internal/accounts"
	"github.com/qiushiyan/headroom/internal/accountstate"
	"github.com/qiushiyan/headroom/internal/auth"
	"github.com/qiushiyan/headroom/internal/config"
	"github.com/qiushiyan/headroom/internal/usage"
)

func (f autoFixture) models() string {
	f.t.Helper()
	deps := f.boardDeps()
	probes := 0
	deps.Round.Health = func([]accounts.Account) auth.QueryFunc {
		probes++
		return func(string) auth.Status { return auth.Status{Outcome: auth.OutcomeOK, LoggedIn: true} }
	}
	var out strings.Builder
	if err := Models(&out, []config.Scope{f.cfg}, deps); err != nil {
		f.t.Fatal(err)
	}
	if probes != 1 || len(f.log()) != 0 || len(f.st.Load().Placements().Recent) != 0 {
		f.t.Fatal("expected one shared round without placement")
	}
	return out.String()
}

func TestModelsPreviewDifferentChoices(t *testing.T) {
	f := boardFixture(t, "a@x.com")
	f.observeFable("qiushi", 95, 10, 72*time.Hour)
	f.observeFable("a@x.com", 50, 92, 72*time.Hour)
	if got := f.models(); got != "opus ready room=1/2 7d=50%/3.0d\nfable low room=0/2 7d=95%/3.0d  fable-7d=10%/3.0d\n" {
		t.Fatal(got)
	}
}

func TestModelsOnlyWaitForEligibleAccounts(t *testing.T) {
	f := boardFixture(t, "a@x.com")
	f.observeFable("qiushi", 40, 90, 6*time.Hour)
	f.observeFable("a@x.com", 30, 91, 2*time.Hour)
	if err := accounts.SetReservation(f.cfg, "a@x.com", []string{t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if got := f.models(); got != "opus ready room=1/2 7d=40%/6.0h\nfable blocked room=0/2 model limit resets in 6.0h\n" {
		t.Fatal(got)
	}
	if err := os.WriteFile(filepath.Join(f.cfg.AccountsRoot, ".reserved"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := f.models(); strings.Count(got, "blocked room=0/2 unreadable reservations") != 2 {
		t.Fatal(got)
	}
}

func TestModelsDoNotInferFreshRoom(t *testing.T) {
	f := boardFixture(t)
	f.observe("qiushi", 0, 10, time.Hour)
	if got := f.models(); strings.Count(got, "unknown room=0/1") != 2 || !strings.Contains(got, "fable-7d=?  stale") {
		t.Fatal(got)
	}
}

func TestModelsSeparateAntigravityGroups(t *testing.T) {
	var out strings.Builder
	v := accountstate.Facts{Vendor: config.Agy, Obs: &accountstate.Observation{ObservedAt: 100, Rows: []usage.Row{
		{Model: "Gemini Models", Group: "weekly", Percent: 81},
		{Model: "Gemini Models", Group: "5h", Percent: 5},
		{Model: "Claude and GPT models", Group: "weekly", Percent: 7},
	}}}
	writeAgyModels(&out, []accountstate.Account{{View: v}}, 101)
	if got := out.String(); got != "agy/gemini low weekly=81%/—  5h=5%/—\nagy/claude-and-gpt ready weekly=7%/—\n" {
		t.Fatal(got)
	}
}
