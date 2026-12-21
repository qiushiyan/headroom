package launchop

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/qiushiyan/headroom/internal/placement"
)

// The launch log is one line per launch and per headless placement, beside
// state.json: where each went and why. It explains and no code reads it — a
// person reads it with jq — so it is appended and never rewritten, takes no
// lock, and a line that cannot be written is a note on the launch, never a
// refusal. Every version carries the fields down to Problem. Version 4
// added what the choice rested on, v5 the model and v6 the reset credit.
type logLine struct {
	V       int    `json:"v"`
	At      string `json:"at"` // RFC3339 UTC
	Vendor  string `json:"vendor"`
	Mode    string `json:"mode"`   // auto, named or headless
	Reason  string `json:"reason"` // the rule's word for its choice
	Chosen  string `json:"chosen"` // the account, by its name
	CWD     string `json:"cwd"`
	Session string `json:"session"`      // the session id the launch named, "" for none
	PID     int    `json:"pid,omitzero"` // the launching process, which the exec keeps; 0 for a headless placement
	Problem string `json:"problem,omitempty"`

	// What an automatic choice rested on. Ties use the same comparison
	// as placement, so a credit can make two different loads tie.
	ResetCredit int    `json:"reset_credit,omitzero"` // load steps credited to the chosen account
	AgeS        *int64 `json:"age_s,omitempty"`       // seconds since the chosen account was observed; absent when never
	Tied        int    `json:"tied,omitzero"`         // accounts with room at the chosen one's ranked load, itself included
	Excluded    int    `json:"excluded,omitzero"`     // accounts the choice had to leave out

	// The model whose own limit admitted the launch, and the chosen account's
	// figure on that limit with what it rests on — named launches included,
	// since that limit admits them too. Absent when the launch asked for no
	// model with a limit of its own; the figure is absent when the chosen
	// account had none.
	Model      string `json:"model,omitempty"`       // the vendor's name for it ("Fable")
	ModelPct   *int   `json:"model_pct,omitempty"`   // the chosen account's counted figure
	ModelBasis string `json:"model_basis,omitempty"` // observed, stale (a lower bound), ended or bad
}

// rested fills the numbers from the decision the store returned.
func (l *logLine) rested(d placement.Decision, now time.Time) {
	chosen, ok := d.Find(d.Chosen)
	if !ok {
		return
	}
	l.ResetCredit = chosen.ResetCredit
	if chosen.ObservedAt > 0 {
		age := now.Unix() - chosen.ObservedAt
		l.AgeS = &age
	}
	for _, c := range d.Candidates {
		switch {
		case c.Excluded != "":
			l.Excluded++
		case !c.NearLimit && c.RankedLoad() == chosen.RankedLoad():
			l.Tied++
		}
	}
}

// model fills the model fields from the decision: the model whenever one
// admitted the launch, and the chosen account's figure when it had one — an
// account tried with no figure is logged as just that.
func (l *logLine) model(d placement.Decision) {
	if d.Model == "" {
		return
	}
	l.Model = d.Model
	if chosen, ok := d.Find(d.Chosen); ok && chosen.ModelRow != nil {
		pct := chosen.ModelRow.Counted
		l.ModelPct, l.ModelBasis = &pct, string(chosen.ModelRow.Basis)
	}
}

const logVersion = 6

// logPath is the log of one vendor's accounts root.
func logPath(accountsRoot string) string { return filepath.Join(accountsRoot, "launches.jsonl") }

// appendLog writes one line with O_APPEND, so lines from launches started
// together interleave whole.
func appendLog(accountsRoot string, l logLine, at time.Time) error {
	l.V, l.At = logVersion, at.UTC().Format(time.RFC3339)
	// The directory and a problem may hold bytes that are not UTF-8.
	b, err := json.Marshal(l, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return err
	}
	f, err := os.OpenFile(logPath(accountsRoot), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return errors.Join(err, f.Close())
}
