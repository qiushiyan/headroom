package launchop

import (
	"os"
	"testing"
	"time"
)

// A line as it is written: a number that says nothing is left out, a figure of
// 0 is not, and a directory whose name is not UTF-8 costs only its spelling.
func TestALogLineAsWritten(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	zero := 0
	for _, l := range []logLine{
		{Vendor: "claude", Mode: "headless", Reason: "least_load", Chosen: "a@x.com", CWD: "/w/caf\xe9"},
		{Vendor: "claude", Mode: "auto", Reason: "least_load", Chosen: "a@x.com", CWD: "/w", PID: 7, Tied: 2, Model: "Fable", ModelPct: &zero},
	} {
		if err := appendLog(root, l, at); err != nil {
			t.Fatal(err)
		}
	}
	want := `{"v":6,"at":"2026-12-01T08:00:00Z","vendor":"claude","mode":"headless","reason":"least_load","chosen":"a@x.com","cwd":"/w/caf` + "\uFFFD" + `","session":""}
{"v":6,"at":"2026-12-01T08:00:00Z","vendor":"claude","mode":"auto","reason":"least_load","chosen":"a@x.com","cwd":"/w","session":"","pid":7,"tied":2,"model":"Fable","model_pct":0}
`
	if got, err := os.ReadFile(logPath(root)); err != nil || string(got) != want {
		t.Errorf("wrote %s, %v\nwant  %s", got, err, want)
	}
}
