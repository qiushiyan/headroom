package creds

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiushiyan/headroom/internal/tag"
)

// stubSecurity puts a `security` on PATH that holds one Keychain item, under
// service, and answers like the real command for any other: not found. An
// empty service holds none. So a read reaches the item only if the service
// name it derived reaches the command.
func stubSecurity(t *testing.T, service, blob string) {
	t.Helper()
	bin := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
while [ $# -gt 0 ]; do
  if [ "$1" = "-s" ] && [ "$2" = %q ] && [ -n %q ]; then echo %q; exit 0; fi
  shift
done
exit 44
`, service, service, blob)
	if err := os.WriteFile(filepath.Join(bin, "security"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
}

// A present Keychain item outranks the file, and the file is read from the
// account's real dir — the primary's included, whose Keychain key is "".
func TestReadRaw(t *testing.T) {
	const keychainBlob = `{"claudeAiOauth":{"accessToken":"keychain"}}`
	const fileBlob = `{"claudeAiOauth":{"accessToken":"file"}}`
	for _, account := range []struct {
		name, key string
	}{
		{"primary", ""},
		{"extra", "/some/other/config"},
	} {
		for _, tc := range []struct {
			name           string
			keychain, file bool
			wantRaw        string
			wantSource     Source
		}{
			{"keychain present", true, false, keychainBlob, SourceKeychain},
			{"file only", false, true, fileBlob, SourceFile},
			{"both", true, true, keychainBlob, SourceKeychain},
			{"neither", false, false, "", SourceNone},
		} {
			t.Run(account.name+"/"+tc.name, func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), ".claude")
				if tc.file {
					if err := os.MkdirAll(dir, 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(fileBlob), 0600); err != nil {
						t.Fatal(err)
					}
				}
				service := ""
				if tc.keychain {
					service = ServiceName(account.key)
				}
				stubSecurity(t, service, keychainBlob)
				raw, source := ReadRaw(context.Background(), account.key, dir)
				if raw != tc.wantRaw || source != tc.wantSource {
					t.Errorf("got %q, %v; want %q, %v", raw, source, tc.wantRaw, tc.wantSource)
				}
			})
		}
	}

	// A read stopped while `security` stalls reads nothing — not the file the
	// killed Keychain read would otherwise fall through to: a credential
	// read that outlives its caller's deadline must not be acted on.
	t.Run("stopped mid-read", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(fileBlob), 0600); err != nil {
			t.Fatal(err)
		}
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "security"), []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+":/bin:/usr/bin")
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if raw, source := ReadRaw(ctx, "", dir); raw != "" || source != SourceNone {
			t.Errorf("got %q, %v; want nothing", raw, source)
		}
	})
}

func TestServiceName(t *testing.T) {
	if got := ServiceName(""); got != "Claude Code-credentials" {
		t.Errorf("default dir: got %q", got)
	}
	// Known-answer vector computed independently with `shasum -a 256`.
	want := "Claude Code-credentials-05e5d174"
	if got := ServiceName("/Users/qiushi/.claude-accounts/test@example.com"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestParse(t *testing.T) {
	blob := `{"claudeAiOauth":{"accessToken":"tok-123","expiresAt":1754121600000,
		"subscriptionType":"max","rateLimitTier":"default_claude_max_20x"}}`
	b, ok := Parse(blob)
	if !ok {
		t.Fatal("expected ok")
	}
	if b.Token != "tok-123" || b.ExpiresAtMS != 1754121600000 {
		t.Errorf("got %+v", b)
	}
	if got := b.PlanLabel(); got != "max 20x" {
		t.Errorf("PlanLabel = %q, want %q", got, "max 20x")
	}

	for name, raw := range map[string]string{
		"not json":         `nope`,
		"no oauth object":  `{"other":{}}`,
		"missing token":    `{"claudeAiOauth":{"expiresAt":1}}`,
		"empty token":      `{"claudeAiOauth":{"accessToken":""}}`,
		"non-string token": `{"claudeAiOauth":{"accessToken":42}}`,
	} {
		if _, ok := Parse(raw); ok {
			t.Errorf("%s: expected !ok", name)
		}
	}

	// Defensive coercions: string expiry, absent plan fields.
	b, ok = Parse(`{"claudeAiOauth":{"accessToken":"t","expiresAt":"123"}}`)
	if !ok || b.ExpiresAtMS != 123 {
		t.Errorf("string expiresAt: got %+v ok=%v", b, ok)
	}
	if got := b.PlanLabel(); got != "?" {
		t.Errorf("absent plan fields: PlanLabel = %q, want ?", got)
	}
	// Strings half written, bytes that are not UTF-8 and a repeated name are
	// no change of format: the login beside them still reads.
	b, ok = Parse(`{"claudeAiOauth":{"accessToken":"t","expiresAt":5},"mcpOAuth":{"s":"\ud83d` + "\xff" + `","s":""}}`)
	if !ok || b.Token != "t" || b.ExpiresAtMS != 5 {
		t.Errorf("a blob with odd strings beside the login: got %+v ok=%v", b, ok)
	}
	b, _ = Parse(`{"claudeAiOauth":{"accessToken":"t","subscriptionType":"pro"}}`)
	if got := b.PlanLabel(); got != "pro" {
		t.Errorf("subtype fallback: PlanLabel = %q, want pro", got)
	}
	b, _ = Parse(`{"claudeAiOauth":{"accessToken":"t","rateLimitTier":"custom_tier"}}`)
	if got := b.PlanLabel(); got != "custom tier" {
		t.Errorf("unprefixed tier: PlanLabel = %q, want custom tier", got)
	}
}

// The two expiries answer different questions and must never be conflated:
// the access token's passing is routine housekeeping, the refresh token's is
// the only one that means a human has to log in again.
func TestTokenUsable(t *testing.T) {
	now := int64(1000)
	cases := []struct {
		name string
		blob Blob
		want bool
	}{
		{"no token", Blob{}, false},
		{"absent expiry — let the endpoint decide", Blob{Token: "t", ExpiresState: tag.None}, true},
		{"unparseable expiry — don't invent a problem", Blob{Token: "t", ExpiresState: tag.Bad}, true},
		{"aged out", Blob{Token: "t", ExpiresAtMS: 999, ExpiresState: tag.OK}, false},
		{"still valid", Blob{Token: "t", ExpiresAtMS: 1001, ExpiresState: tag.OK}, true},
	}
	for _, c := range cases {
		if got := c.blob.TokenUsable(now); got != c.want {
			t.Errorf("%s: TokenUsable = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestReloginRequired(t *testing.T) {
	now := int64(1000)
	cases := []struct {
		name string
		blob Blob
		want bool
	}{
		// The regression this whole rework exists for: an access token hours
		// past its expiry, with a refresh token good for weeks, is a healthy
		// account. Claiming otherwise sent the user to /login for nothing.
		{"access aged out, refresh alive", Blob{
			Token: "t", ExpiresAtMS: 1, ExpiresState: tag.OK,
			RefreshExpiresMS: 99999, RefreshState: tag.OK}, false},
		{"refresh genuinely expired", Blob{
			Token: "t", RefreshExpiresMS: 999, RefreshState: tag.OK}, true},
		// Positive evidence only — a field the vendor stopped sending must
		// not be read as an expiry.
		{"refresh absent", Blob{Token: "t", RefreshState: tag.None}, false},
		{"refresh unparseable", Blob{Token: "t", RefreshState: tag.Bad}, false},
	}
	for _, c := range cases {
		if got := c.blob.ReloginRequired(now); got != c.want {
			t.Errorf("%s: ReloginRequired = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestParseExpiryTags(t *testing.T) {
	b, ok := Parse(`{"claudeAiOauth":{"accessToken":"t","expiresAt":123,"refreshTokenExpiresAt":456}}`)
	if !ok || b.ExpiresAtMS != 123 || b.ExpiresState != tag.OK ||
		b.RefreshExpiresMS != 456 || b.RefreshState != tag.OK {
		t.Errorf("both expiries: %+v ok=%v", b, ok)
	}
	b, _ = Parse(`{"claudeAiOauth":{"accessToken":"t"}}`)
	if b.ExpiresState != tag.None || b.RefreshState != tag.None {
		t.Errorf("absent must tag none, not bad: %+v", b)
	}
	// A malformed timestamp must not degrade to 0, which would read as 1970
	// and therefore as long expired.
	b, _ = Parse(`{"claudeAiOauth":{"accessToken":"t","refreshTokenExpiresAt":{"nested":1}}}`)
	if b.RefreshState != tag.Bad || b.ReloginRequired(time.Now().UnixMilli()) {
		t.Errorf("malformed expiry must be bad and must not force relogin: %+v", b)
	}
}

// A login the vendor ended keeps its item with both tokens emptied and the
// refresh expiry it had (the shape Claude Code left on the author's machine).
// It is no spendable credential, and its passed expiry still calls for a
// login: dropping the decoded fields with the token sent automatic launches
// to accounts the board showed as not logged in.
func TestParseKeepsAnEndedLoginsExpiry(t *testing.T) {
	now := time.Now().UnixMilli()
	ended := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"","refreshToken":"","expiresAt":0,
		"refreshTokenExpiresAt":%d,"loginEnded":"time_limit","subscriptionType":"max"}}`, now-1000)
	b, ok := Parse(ended)
	if ok || b.TokenUsable(now) {
		t.Errorf("an ended login is not a spendable credential: %+v ok=%v", b, ok)
	}
	if !b.ReloginRequired(now) {
		t.Errorf("a passed refresh expiry beside no token must still call for a login: %+v", b)
	}
	// No token and nothing dated proves nothing, and neither does what did
	// not decode: a zero Blob would read as an expiry in 1970.
	for name, raw := range map[string]string{
		"no token, no expiry": `{"claudeAiOauth":{"accessToken":""}}`,
		"not json":            `nope`,
		"no oauth object":     `{"other":{}}`,
		"empty":               ``,
	} {
		if b, ok := Parse(raw); ok || b.ReloginRequired(now) {
			t.Errorf("%s: must not call for a login: %+v ok=%v", name, b, ok)
		}
	}
}

// What `security` answers decides how the item is read: found is present,
// exit 44 — the real command's "could not be found" — is absent, and any
// other failure or no answer in time is unknown with what it said, never
// absence: `headroom login` holds an account it cannot place, and a renewal
// beside an item read as absent would land where sessions do not look.
func TestKeychainItem(t *testing.T) {
	for _, c := range []struct {
		name, script string
		wait         time.Duration
		want         Item
		said         string
	}{
		{"found", "exit 0", time.Second, ItemPresent, ""},
		{"not found", "exit 44", time.Second, ItemAbsent, ""},
		{"refused", "echo 'SecKeychainSearchCopyNext: User interaction is not allowed.' >&2; exit 36", time.Second, ItemUnknown, "security: SecKeychainSearchCopyNext: User interaction is not allowed."},
		{"stalled", "exec /bin/sleep 5", 200 * time.Millisecond, ItemUnknown, "security did not answer in time"},
	} {
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "security"), []byte("#!/bin/sh\n"+c.script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		ctx, cancel := context.WithTimeout(context.Background(), c.wait)
		got, said := KeychainItem(ctx, "/accounts/a@x.com")
		cancel()
		if got != c.want || said != c.said {
			t.Errorf("%s: %v %q, want %v %q", c.name, got, said, c.want, c.said)
		}
	}
	t.Setenv("PATH", t.TempDir()) // no security at all: no Keychain
	if got, _ := KeychainItem(context.Background(), "/accounts/a@x.com"); got != ItemAbsent {
		t.Errorf("no security: %v", got)
	}
}

// Removal deletes an item that exists, does nothing for one that does not,
// and refuses one `security` cannot answer for: a token left behind for a
// removed dir is what removal exists to prevent.
func TestDeleteKeychainItem(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	for _, c := range []struct {
		name, script string
		deleted, err bool
	}{
		{"present", `[ "$1" = delete-generic-password ] && exit 0; exit 0`, true, false},
		{"absent", "exit 44", false, false},
		{"unknown", "exit 36", false, true},
	} {
		if err := os.WriteFile(filepath.Join(bin, "security"), []byte("#!/bin/sh\n"+c.script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		deleted, err := DeleteKeychainItem("/accounts/a@x.com")
		if deleted != c.deleted || (err != nil) != c.err {
			t.Errorf("%s: deleted %v, err %v", c.name, deleted, err)
		}
	}
}

// One rule says how a read stands to the login an account's sessions use, for
// the board, check and login alike. A read from the Keychain is that login
// whatever else is said; otherwise an item that exists means the login was
// withheld, and an item nobody could answer for — or a file that is there and
// unreadable — means nobody knows. Only an account with no item is judged on
// what the file gave.
func TestAccess(t *testing.T) {
	denied := errors.New("permission denied")
	for _, c := range []struct {
		name string
		read Reading
		item Item
		want Access
		said string
	}{
		{"read from the Keychain", Reading{Raw: "x", Source: SourceKeychain}, ItemPresent, Served, ""},
		{"read from the Keychain, item unanswered", Reading{Raw: "x", Source: SourceKeychain}, ItemUnknown, Served, ""},
		{"nothing read, no item", Reading{}, ItemAbsent, Served, ""},
		{"a file, no item", Reading{Raw: "x", Source: SourceFile}, ItemAbsent, Served, ""},
		{"nothing read, an item", Reading{}, ItemPresent, Withheld, ""},
		{"a file beside an item", Reading{Raw: "x", Source: SourceFile}, ItemPresent, Withheld, ""},
		{"nothing read, item unanswered", Reading{}, ItemUnknown, Unplaced, "security: no"},
		{"a file, item unanswered", Reading{Raw: "x", Source: SourceFile}, ItemUnknown, Unplaced, "security: no"},
		{"a file that would not open, no item", Reading{FileErr: denied}, ItemAbsent, Unplaced, "permission denied"},
	} {
		if got, said := c.read.Access(c.item, "security: no"); got != c.want || said != c.said {
			t.Errorf("%s: %v %q, want %v %q", c.name, got, said, c.want, c.said)
		}
	}
}

// A credential file that is there and cannot be read is not an account with
// no login.
func TestReadKeepsAFileItCouldNotOpen(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no security: nothing comes from a Keychain
	dir := t.TempDir()
	if r := Read(context.Background(), dir, dir); r.Raw != "" || r.Source != SourceNone || r.FileErr != nil {
		t.Errorf("no file: %+v", r)
	}
	if err := os.Mkdir(filepath.Join(dir, ".credentials.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	if r := Read(context.Background(), dir, dir); r.Source != SourceNone || r.FileErr == nil {
		t.Errorf("a file that cannot be read: %+v", r)
	}
}
