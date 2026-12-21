package agy

import (
	"encoding/json/v2"
	"errors"
	"slices"
	"testing"
)

// The lines are agy 1.5.13's, as a print-mode run writes them to its log.
const signedIn = `I1124 21:18:46.904511       1 printmode.go:409] Print mode: not authenticated, trying silent auth
I1124 21:18:46.919334       1 auth.go:157] ChainedAuth: authenticated via keyring (effective: keyring)
I1124 21:18:46.919352       1 server_oauth.go:221] applyAuthResult: email=me@gmail.com, authMethod=consumer, quotaProject=
I1124 21:18:46.919365       1 server_oauth.go:226] OAuth: authenticated successfully as me@gmail.com
`

func TestEmailFromLogIsTheRunsSignIn(t *testing.T) {
	for _, c := range []struct {
		name, log, want string
	}{
		{"the sign-in line", signedIn, "me@gmail.com"},
		{"the last sign-in wins", signedIn + "I1124 21:20:00.000000 1 server_oauth.go:221] applyAuthResult: email=other@gmail.com, authMethod=consumer\n", "other@gmail.com"},
		{"a line with nothing after the email", "x] applyAuthResult: email=end@gmail.com\n", "end@gmail.com"},
		// Another line naming an email is not the sign-in.
		{"no sign-in line", "I1124 1 server_oauth.go:226] OAuth: authenticated successfully as me@gmail.com\n", ""},
		{"an empty log", "", ""},
	} {
		if got := EmailFromLog([]byte(c.log)); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestWrapKeepsTheAnswerVerbatimBesideWhoseItIs(t *testing.T) {
	answer := `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"remaining_fraction":0.9813161492347717}]}}}`
	body, err := Wrap([]byte("\n"+answer+"\n"), []byte(signedIn))
	if err != nil {
		t.Fatal(err)
	}
	var env Envelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatal(err)
	}
	if env.Email != "me@gmail.com" || string(env.Answer) != answer {
		t.Errorf("envelope %+v, want the email and the answer byte for byte", env)
	}
}

// A string agy cut in the middle of a character, a repeated name and an
// escape are its words like any other, and a sign-in line that is not UTF-8
// still names one.
func TestWrapKeepsOddStringsAsSpelled(t *testing.T) {
	answer := `{"note":"\ud83d \u003c<\/` + "\xff" + `","note":1.0}`
	body, err := Wrap([]byte(answer), []byte("applyAuthResult: email=me\xff@gmail.com,"))
	if want := `{"email":"me` + "\uFFFD" + `@gmail.com","agy":` + answer + `}`; err != nil || string(body) != want {
		t.Errorf("wrapped %q, %v; want %q", body, err, want)
	}
}

func TestWrapRefusesWhatIsNoJSONObject(t *testing.T) {
	for _, out := range []string{"", "Error: authentication failed", "[]", "null", `"usage"`} {
		if _, err := Wrap([]byte(out), []byte(signedIn)); !errors.Is(err, ErrNotJSON) {
			t.Errorf("%q: %v, want ErrNotJSON", out, err)
		}
	}
}

func TestArgsAreThePrintModeUsageRead(t *testing.T) {
	want := []string{"-p", "/usage", "--output-format", "json", "--log-file", "/tmp/x.log"}
	if got := Args("/tmp/x.log"); !slices.Equal(got, want) {
		t.Errorf("Args = %q, want %q", got, want)
	}
}
