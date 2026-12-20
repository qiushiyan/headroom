package placement

import (
	"strings"
	"testing"
	"time"
)

func fixedWeek(name string, shared, fable int, left time.Duration) Candidate {
	c := withFable(name, shared, fable)
	c.Limits = c.Limits[1:] // recent Claude readings omit the session window
	for i := range c.Limits {
		c.Limits[i].ResetAt = at(left)
		c.Limits[i].Period = 7 * 86400
	}
	return c
}

// The six available accounts on 20 December 2026. YQS would otherwise sit
// out its last six minutes. Gmail needs one step to draw level, then the
// eleven points left under 85% over eighteen hours win the tie.
func TestExpiringWeeksSpreadNewLaunches(t *testing.T) {
	cands := []Candidate{
		fixedWeek("qiushi", 33, 46, 91*time.Hour),
		fixedWeek("qiushiyan", 15, 23, 109*time.Hour),
		fixedWeek("yan", 19, 17, 111*time.Hour),
		fixedWeek("cliushi", 56, 30, 62*time.Hour),
		fixedWeek("yqs", 84, 59, 6*time.Minute),
		fixedWeek("gmail", 74, 51, 18*time.Hour),
	}
	cands[0].ObservedAt = at(-25 * time.Hour)
	cands[5].Busy = []Proc{{PID: 999}}
	for _, model := range []string{"opus", "fable"} {
		var ledger Ledger
		for i, n := range []int{3, 4, 4, 3, 0, 3} {
			for pid := range n {
				ledger.Record("", cands[i].Key, cands[i].Name, pid+1, now)
			}
		}
		var got []string
		for i := range 8 {
			d := chosen(t, cands, ledger, Intent{Models: []string{model}})
			if i == 0 {
				gmail, _ := d.Find("gmail")
				if gmail.Load != 4 || gmail.RankedLoad() != 3 || gmail.Week.Room != 11 || d.RunnerUp != "gmail" {
					t.Fatalf("%s: runner-up %q, Gmail %+v", model, d.RunnerUp, gmail)
				}
			}
			c, _ := d.Find(d.Chosen)
			got = append(got, c.Name)
			ledger.Record("", c.Key, c.Name, 100+i, now)
		}
		if want := "yqs,gmail,cliushi,qiushi,gmail,yan,qiushiyan,cliushi"; strings.Join(got, ",") != want {
			t.Errorf("%s: got %v, want %s", model, got, want)
		}
	}
}

func TestOnlyFreshFixedWeeksEarnOneStep(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Candidate)
		credit int
	}{
		{"at 24 hours", func(c *Candidate) { c.ObservedAt = at(-15 * time.Minute) }, 1},
		{"later shared reset", func(c *Candidate) { c.Limits[0].ResetAt++ }, 0},
		{"later scoped reset", func(c *Candidate) { c.Limits[1].ResetAt++ }, 0},
		{"unknown reset", func(c *Candidate) { c.Limits[1].ResetAt = 0 }, 0},
		{"ended", func(c *Candidate) { c.Limits[0].ResetAt = at(0) }, 0},
		{"rolling week", func(c *Candidate) { c.Limits[0].Period = 0 }, 0},
		{"stale", func(c *Candidate) { c.ObservedAt = at(-15*time.Minute - time.Second) }, 0},
		{"unobserved", func(c *Candidate) { c.ObservedAt = 0 }, 0},
		{"shared only", func(c *Candidate) { c.Limits = c.Limits[:1] }, 1},
		{"no shared week", func(c *Candidate) { c.Limits = c.Limits[1:] }, 0},
		{"busy below 80", func(c *Candidate) { c.Busy = []Proc{{PID: 1}} }, 1},
		{"unreadable", func(c *Candidate) { c.Limits[1].Bad = true }, 0},
	} {
		c := fixedWeek("soon", 79, 79, 24*time.Hour)
		tc.change(&c)
		got := chosen(t, []Candidate{c}, Ledger{}, Intent{}).Candidates[0]
		if got.ResetCredit != tc.credit {
			t.Errorf("%s: credit %d, want %d", tc.name, got.ResetCredit, tc.credit)
		}
	}
}

func TestExtraWeeklyRoomIsForIdleNewLaunchesOnly(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		shared, fable, session int
		busy                   bool
		intent                 Intent
		open                   bool
	}{
		{"shared", 84, 59, 0, false, asksFable, true},
		{"scoped", 40, 84, 0, false, asksFable, true},
		{"shared cutoff", 85, 59, 0, false, asksFable, false},
		{"scoped cutoff", 40, 85, 0, false, asksFable, false},
		{"session", 40, 40, 80, false, Intent{}, false},
		{"busy", 80, 20, 0, true, Intent{}, false},
		{"owner", 84, 59, 0, false, Intent{Owner: "soon"}, false},
		{"headless", 84, 59, 0, false, Intent{CanWait: true}, false},
	} {
		c := fixedWeek("soon", tc.shared, tc.fable, time.Hour)
		c.Limits = append(c.Limits, Limit{Session: true, Percent: tc.session, ResetAt: at(time.Hour)})
		if tc.busy {
			c.Busy = []Proc{{PID: 1}}
		}
		d := chosen(t, []Candidate{c, acct("other", 10, 10)}, Ledger{}, tc.intent)
		got, _ := d.Find(c.Name)
		if got.NearLimit == tc.open || (d.Chosen == c.Name) != tc.open {
			t.Errorf("%s: chose %q, near limit %v", tc.name, d.Chosen, got.NearLimit)
		}
	}
}
