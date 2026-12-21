// Package creds reads Claude Code's stored OAuth credentials. Read-only by
// design: tokens are never refreshed or written here — Claude Code owns the
// Keychain. If a token has expired, opening any Claude Code session on that
// account refreshes it.
package creds

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/qiushiyan/headroom/internal/tag"
)

const serviceBase = "Claude Code-credentials"

// ServiceName is the Keychain service Claude Code stores an account's login
// under: the base name for the default ~/.claude, "-"+sha256(dir)[:8] for
// any other config dir. Verified against the binary (v2.1.220); this is the
// load-bearing fact that lets multiple logins coexist.
func ServiceName(configDir string) string {
	if configDir == "" {
		return serviceBase
	}
	sum := sha256.Sum256([]byte(configDir))
	return serviceBase + "-" + hex.EncodeToString(sum[:])[:8]
}

// Blob is the credential contract the whole tool depends on: the fields of
// .claudeAiOauth that rendering and checking need, nothing more.
//
// The two expiries mean very different things and must never be conflated.
// accessToken lives ~8 hours and Claude Code refreshes it silently on its own;
// its passing says nothing about the account, only that *this stored token*
// can't be spent on a usage request right now. refreshToken lives ~30 days and
// is the only one whose passing means a human must run /login again.
type Blob struct {
	Token            string
	ExpiresAtMS      int64 // access token; meaningful only when ExpiresState is OK
	ExpiresState     tag.State
	RefreshExpiresMS int64 // refresh token; meaningful only when RefreshState is OK
	RefreshState     tag.State
	SubscriptionType string
	RateLimitTier    string
}

// TokenUsable reports whether the stored access token can be spent on a live
// usage request. An absent expiry is treated as usable — the endpoint is the
// authority, and refusing to ask on a missing field would invent a problem.
func (b Blob) TokenUsable(nowMS int64) bool {
	if b.Token == "" {
		return false
	}
	return b.ExpiresState != tag.OK || b.ExpiresAtMS > nowMS
}

// ReloginRequired reports the one credential condition a human must act on.
// It demands positive evidence: an absent or unparseable refresh expiry is
// never read as "expired", because guessing wrong here sends the user to
// /login for nothing.
func (b Blob) ReloginRequired(nowMS int64) bool {
	return b.RefreshState == tag.OK && b.RefreshExpiresMS < nowMS
}

// PlanLabel: "default_claude_max_20x" → "max 20x"; falls back to the
// subscription type.
func (b Blob) PlanLabel() string {
	if b.RateLimitTier != "" {
		return strings.ReplaceAll(strings.TrimPrefix(b.RateLimitTier, "default_claude_"), "_", " ")
	}
	return b.SubscriptionType
}

// Parse applies the credential contract to a raw blob. ok is false when the
// blob is not JSON or carries no access token — the "badblob" state, which
// on a real system means Claude Code changed its credential format.
//
// One shape without a token is the vendor's own and not drift: when a login
// ends, Claude Code keeps the item, empties both tokens and leaves
// refreshTokenExpiresAt as it was. So a blob with no token is still returned
// as decoded, and its passed refresh expiry is the same positive evidence it
// is beside a token (ReloginRequired). What is not JSON decodes to nothing,
// both expiries absent, and proves nothing.
func Parse(raw string) (Blob, bool) {
	var outer struct {
		ClaudeAiOauth map[string]any `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal([]byte(raw), &outer, jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true)); err != nil || outer.ClaudeAiOauth == nil {
		return Blob{ExpiresState: tag.None, RefreshState: tag.None}, false
	}
	o := outer.ClaudeAiOauth
	expires, expiresState := asEpochMS(o["expiresAt"])
	refresh, refreshState := asEpochMS(o["refreshTokenExpiresAt"])
	b := Blob{
		Token:            asString(o["accessToken"]),
		ExpiresAtMS:      expires,
		ExpiresState:     expiresState,
		RefreshExpiresMS: refresh,
		RefreshState:     refreshState,
		SubscriptionType: asStringDefault(o["subscriptionType"], "?"),
		RateLimitTier:    asString(o["rateLimitTier"]),
	}
	return b, b.Token != ""
}

// readKeychain fetches the raw blob from the Keychain item under the
// predicted service name. Empty string = no item (not logged in).
func readKeychain(ctx context.Context, configDir string) string {
	cmd := exec.CommandContext(ctx, "security", "find-generic-password",
		"-s", ServiceName(configDir), "-a", username(), "-w")
	// Killing the process does not close its output if something it started
	// still holds it; once ctx ends, the read waits this long and no longer.
	cmd.WaitDelay = 250 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// Item is what the Keychain says of an account's item without handing over
// its secret.
type Item int

const (
	// ItemUnknown: `security` gave no answer that says either way.
	ItemUnknown Item = iota
	// ItemAbsent: no item, or no Keychain on this machine at all.
	ItemAbsent
	// ItemPresent: the item exists. Whether this session can read its secret
	// is a separate question, answered by ReadRaw's source.
	ItemPresent
)

// KeychainItem looks up the account's item by its attributes, which a sealed
// Keychain still shows, bounded by ctx. `security` exits 44 for an item that
// does not exist; any other failure, a timeout included, is ItemUnknown with
// what `security` said, never read as absence — `headroom login` holds an
// account it cannot place. A machine without `security` has no Keychain.
func KeychainItem(ctx context.Context, configDir string) (Item, string) {
	cmd := exec.CommandContext(ctx, "security", "find-generic-password",
		"-s", ServiceName(configDir), "-a", username())
	cmd.WaitDelay = 250 * time.Millisecond
	out, err := cmd.CombinedOutput()
	if err == nil {
		return ItemPresent, ""
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 44 && ctx.Err() == nil {
		return ItemAbsent, ""
	}
	if errors.Is(err, exec.ErrNotFound) {
		return ItemAbsent, ""
	}
	if ctx.Err() != nil {
		return ItemUnknown, "security did not answer in time"
	}
	if said := strings.TrimSpace(string(out)); said != "" {
		return ItemUnknown, "security: " + said
	}
	return ItemUnknown, "security: " + err.Error()
}

// KeychainSealed reports whether the login Keychain refuses this session —
// macOS's answer to an ssh session ("User interaction is not allowed") until
// `security unlock-keychain` runs in it — bounded by ctx. A sealed Keychain
// still shows an item's attributes (KeychainItem) but none of its secrets,
// and Claude Code then reads and writes the file store instead. A machine
// without `security` has no Keychain to be sealed.
func KeychainSealed(ctx context.Context) bool {
	cmd := exec.CommandContext(ctx, "security", "show-keychain-info")
	cmd.WaitDelay = 250 * time.Millisecond
	out, err := cmd.CombinedOutput()
	return err != nil && strings.Contains(string(out), "User interaction is not allowed")
}

// DeleteKeychainItem removes the account's credential item, if any. This is
// headroom's one Keychain write, and it exists for exactly one caller —
// `headroom accounts remove`, an explicit user command against an account
// the user named — because leaving a usable token behind for a config dir
// that no longer exists is worse than the write. deleted=false with err=nil
// means there was no item: a never-bound seed or lock debris has none, and
// that is not an error. An item `security` cannot answer for is an error,
// never read as none: a token left behind is the outcome removal exists to
// prevent. Never called from any observation path.
func DeleteKeychainItem(configDir string) (deleted bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	switch item, said := KeychainItem(ctx, configDir); item {
	case ItemAbsent:
		return false, nil
	case ItemUnknown:
		return false, fmt.Errorf("could not tell whether the Keychain holds its item (%s)", said)
	}
	out, err := exec.Command("security", "delete-generic-password",
		"-s", ServiceName(configDir), "-a", username()).CombinedOutput()
	if err != nil {
		return false, fmt.Errorf("security delete-generic-password: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return true, nil
}

// Source identifies where Claude Code's credential blob was found.
type Source int

const (
	SourceNone Source = iota
	SourceKeychain
	SourceFile
)

// Reading is one read of an account's stored login: the blob, and where it
// came from. A read that came back empty, or from the file, has not said
// where the login sessions use is kept: Access answers that, with what the
// Keychain says of the account's item.
type Reading struct {
	Raw    string
	Source Source
	// FileErr is why a .credentials.json that is there could not be read;
	// nil when it was read, or when there is none.
	FileErr error
}

// Read resolves the credential for an account. keychainKey is ConfigDir
// (empty for the primary); dir is the real directory, including for the
// primary. A present Keychain item takes precedence over the file.
//
// The Keychain read is a `security` process, which can stall where the
// Keychain does, and is killed when ctx ends. A cancelled read reads nothing —
// not even the file a killed Keychain read would otherwise fall through to.
func Read(ctx context.Context, keychainKey, dir string) Reading {
	if ctx.Err() != nil {
		return Reading{}
	}
	var r Reading
	if blob := readKeychain(ctx, keychainKey); blob != "" {
		r.Raw, r.Source = blob, SourceKeychain
	} else if data, err := os.ReadFile(filepath.Join(dir, ".credentials.json")); err == nil {
		r.Raw, r.Source = string(data), SourceFile
	} else if !errors.Is(err, os.ErrNotExist) {
		r.FileErr = err
	}
	if ctx.Err() != nil {
		return Reading{}
	}
	return r
}

// ReadRaw is Read for a caller that asks only for the blob and its source.
func ReadRaw(ctx context.Context, keychainKey, dir string) (string, Source) {
	r := Read(ctx, keychainKey, dir)
	return r.Raw, r.Source
}

// Access says how a read stands to the login every session of the account
// uses. It is the one rule the board, `check` and `login` share; what each
// does about an answer is its own.
type Access int

const (
	// Served: this read is that login, or its absence. It came from the
	// Keychain, or the account has no Keychain item and the file store is
	// where its sessions read too.
	Served Access = iota
	// Withheld: the account's login is a Keychain item, and this read did not
	// come from it — the Keychain is sealed (an ssh session) or locked. What
	// was read, a file's login or nothing, is not what a session that can
	// read the Keychain uses, so it says nothing about the account.
	Withheld
	// Unplaced: nothing established where the login is kept — `security`
	// could not say whether the item exists, or the credential file is there
	// and could not be read. Never read as absence.
	Unplaced
)

// Access judges the read against what the Keychain says of the account's
// item (KeychainItem). said is why an Unplaced read is so, "" otherwise.
func (r Reading) Access(item Item, itemSaid string) (access Access, said string) {
	switch {
	case r.Source == SourceKeychain:
		return Served, ""
	case item == ItemPresent:
		return Withheld, ""
	case item == ItemUnknown:
		return Unplaced, itemSaid
	case r.Source == SourceNone && r.FileErr != nil:
		return Unplaced, r.FileErr.Error()
	}
	return Served, ""
}

func username() string {
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return ""
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asStringDefault(v any, def string) string {
	switch s := v.(type) {
	case nil:
		return def
	case bool:
		if !s {
			return def
		}
		return "true"
	case string:
		return s
	default:
		return fmt.Sprint(v)
	}
}

// asEpochMS reads an epoch-milliseconds field, keeping absent distinct from
// unparseable. Only that distinction lets an expiry the vendor stopped
// sending degrade to "unknown" instead of to "1970", which would read as
// long expired.
func asEpochMS(v any) (int64, tag.State) {
	switch n := v.(type) {
	case nil:
		return 0, tag.None
	case float64:
		return int64(n), tag.OK
	case string:
		if n == "" {
			return 0, tag.None
		}
		if i, err := strconv.ParseInt(n, 10, 64); err == nil {
			return i, tag.OK
		}
		if f, err := strconv.ParseFloat(n, 64); err == nil {
			return int64(f), tag.OK
		}
	}
	return 0, tag.Bad
}
