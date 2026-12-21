package sessions

import (
	"bufio"
	"encoding/json/v2"
	"io"
	"os"
	"path/filepath"
)

// History is one account's prompt history distilled to attribution facts:
// for each session id, when this account last drove it.
type History struct {
	Newest map[string]int64 // session id → newest prompt timestamp (ms)
	Lines  int              // complete lines seen
	Bad    int              // complete lines that failed the contract
}

// ReadHistory reads the prompt history in one account's config dir, and is
// the one opener of that file. ok is false when there is no file to read —
// absent, or not openable — which the owner rule treats as no claims and
// `check` as nothing to test.
func ReadHistory(dir string) (History, bool) {
	f, err := os.Open(filepath.Join(dir, "history.jsonl"))
	if err != nil {
		return History{}, false
	}
	defer f.Close()
	return ParseHistory(f), true
}

// ParseHistory reads one account's history.jsonl. Each line records a prompt
// as {sessionId, timestamp, …}; the decoded field is compared, never a
// substring — prompt bodies quote other sessions' UUIDs (verified in the
// live store, including one cross-account), and a substring match would
// re-home a session to whoever pasted its id.
//
// A line that doesn't parse, or parses without both fields, counts Bad and
// contributes nothing: a torn final line during a concurrent write is
// ordinary, and inventing a claim from half a record is how attribution
// would silently rot. An empty or missing file is an empty History — a
// fresh account has no history and that is not evidence of anything.
func ParseHistory(r io.Reader) History {
	h := History{Newest: map[string]int64{}}
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			return h // a partial final line is a write in progress, not a claim
		}
		if len(line) <= 1 {
			continue
		}
		h.Lines++
		var rec struct {
			SessionID string `json:"sessionId"`
			Timestamp int64  `json:"timestamp"`
		}
		if json.Unmarshal(line, &rec, lenient) != nil || rec.SessionID == "" || rec.Timestamp <= 0 {
			h.Bad++
		} else if rec.Timestamp > h.Newest[rec.SessionID] {
			h.Newest[rec.SessionID] = rec.Timestamp
		}
	}
}
