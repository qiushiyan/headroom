package app

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/qiushiyan/headroom/internal/sessions"
	"github.com/qiushiyan/headroom/internal/signin"
)

// handoffBin is a home for the real binary's handed-off sign-in, short
// enough for its socket: one extra whose login ends in three days, and a
// vendor stub that prints Claude Code 2.1.311's login screen on a pipe,
// hands $BROWSER the localhost URL of the same sign-in, waits for a code on
// its input — through an input at end of file — and stores a new login for
// good#stub-state alone.
type handoffBin struct {
	home, extra, stubs, record, bin string
	extraEnv                        []string
}

func newHandoffBin(t *testing.T) handoffBin {
	t.Helper()
	base, err := os.MkdirTemp("/tmp", "hrb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	h := handoffBin{home: filepath.Join(base, "h"), stubs: filepath.Join(base, "s"), record: filepath.Join(base, "r"), bin: headroomBinary(t)}
	primary := filepath.Join(h.home, ".claude")
	h.extra = filepath.Join(h.home, ".claude-accounts", "a@x.com")
	for _, dir := range []string{filepath.Join(primary, "projects"), h.extra, h.stubs} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(primary, "projects"), filepath.Join(h.extra, "projects")); err != nil {
		t.Fatal(err)
	}
	binLogin(t, primary, "p@x.com", time.Now().Add(25*24*time.Hour))
	binLogin(t, h.extra, "a@x.com", time.Now().Add(3*24*time.Hour))
	newEnd := time.Now().Add(29 * 24 * time.Hour).UnixMilli()
	printed := signinURL("stub-state")
	opened := strings.Replace(printed, "https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback", "http%3A%2F%2Flocalhost%3A4000%2Fcallback", 1)
	for name, body := range map[string]string{
		"claude": `#!/bin/sh
case "$1 $2" in
"auth status") echo '{"loggedIn":true}' ;;
"auth login")
  echo "login $* pid=$$" >> "$RECORD"
  # A write to a reader that died fails without ending the vendor: whether
  # Claude Code's does is unmeasured, and the case under test is the one
  # where it survives.
  trap '' PIPE
  [ -n "$SLOW" ] && sleep "$SLOW"
  echo "Opening browser to sign in…"
  echo "If the browser didn't open, visit: ` + printed + `"
  "$BROWSER" "` + opened + `"
  printf 'Paste code here if prompted > '
  [ -n "$NOISE" ] && seq 1 "$NOISE"
  # As Claude Code does, an input at end of file does not end the wait.
  read -r code || exec sleep 600
  echo "code=$code" >> "$RECORD"
  if [ "$code" != "good#stub-state" ]; then echo "Login failed: That code wasn't accepted."; exit 1; fi
  printf '{"claudeAiOauth":{"accessToken":"new","expiresAt":1,"refreshTokenExpiresAt":` + fmt.Sprint(newEnd) + `}}' > "$CLAUDE_CONFIG_DIR/.credentials.json"
  echo "Login successful." ;;
esac
`,
		// ps, as the machine's own but for a test that needs an owner held
		// between starting its vendor and registering it: the start a
		// registration records is ps's answer.
		"ps": `#!/bin/sh
[ -z "$HOLD_PS" ] || [ ! -e "$HOLD_PS" ] || echo "$PPID" > "$HOLD_PS.held"
while [ -n "$HOLD_PS" ] && [ -e "$HOLD_PS" ]; do sleep 0.05; done
exec /bin/ps "$@"
`,
		"open":     "#!/bin/sh\necho \"open $*\" >> \"$RECORD\"\n",
		"security": "#!/bin/sh\nexit 44\n",
	} {
		if err := os.WriteFile(filepath.Join(h.stubs, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { h.run(t, "", "login", "cancel", "a@x.com") })
	return h
}

func (h handoffBin) env() []string {
	return append([]string{
		"HOME=" + h.home, "USER=" + os.Getenv("USER"),
		"PATH=" + h.stubs + ":/usr/bin:/bin:/usr/sbin:/sbin",
		"RECORD=" + h.record,
	}, h.extraEnv...)
}

// run is the binary as sshd runs a command: its streams pipes read to their
// end, so a holder that kept one would hold the call open.
func (h handoffBin) run(t *testing.T, stdin string, args ...string) (signinDoc, int, time.Duration) {
	t.Helper()
	cmd := exec.Command(h.bin, args...)
	cmd.Env = h.env()
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	errp, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	read := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(io.MultiReader(out, errp))
		read <- b
	}()
	var got []byte
	select {
	case got = <-read:
	case <-time.After(20 * time.Second):
		cmd.Process.Kill()
		t.Fatalf("%q: its streams were still open after 20s", args)
	}
	took := time.Since(began)
	cmd.Wait()
	var doc signinDoc
	json.Unmarshal(got, &doc)
	return doc, cmd.ProcessState.ExitCode(), took
}

func (h handoffBin) recordOf(t *testing.T) signin.Record {
	t.Helper()
	rec, _, err := signin.Read(h.paths().Record())
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func (h handoffBin) paths() signin.Paths {
	return signin.For(filepath.Join(h.home, ".claude-accounts"), h.extra)
}

// vendorOf is the vendor login registered for the extra's dir.
func (h handoffBin) vendorOf() signin.Proc {
	p, _ := signin.ReadVendor(h.paths().Vendor())
	return p
}

func alive(p signin.Proc) bool {
	start, err := sessions.PS(p.PID)
	return p.PID > 0 && err == nil && start == p.Start
}

// Through the process boundary: start returns, every stream it was given at
// end of file, while a holder in a session of its own keeps the vendor
// waiting; nothing opened; finish renews, and the holder and vendor are
// gone after. (login-handoff spec, test plan 5)
func TestHandoffBinaryStartReturnsAndFinishRenews(t *testing.T) {
	h := newHandoffBin(t)
	doc, code, took := h.run(t, "", "login", "start", "a@x.com")
	if code != 0 || doc.State != signin.Awaiting || doc.URL != signinURL("stub-state") {
		t.Fatalf("start: exit %d, %+v", code, doc)
	}
	if took > 10*time.Second {
		t.Errorf("start took %s", took)
	}
	rec, vendor := h.recordOf(t), h.vendorOf()
	if !alive(rec.Holder) || !alive(vendor) {
		t.Fatalf("holder %v or vendor %v not running after start returned", rec.Holder, vendor)
	}
	if sid, _ := syscall.Getsid(rec.Holder.PID); sid != rec.Holder.PID {
		t.Errorf("the holder leads no session of its own (sid %d)", sid)
	}
	doc, code, _ = h.run(t, "bad#stub-other\n", "login", "finish", "a@x.com")
	if code != 3 || doc.reason() != reasonOtherSignin {
		t.Errorf("another sign-in's code: exit %d, %+v", code, doc)
	}
	doc, code, _ = h.run(t, "good#stub-state\n", "login", "finish", "a@x.com")
	if code != 0 || doc.State != signin.Renewed || doc.LoginEndsAt == nil {
		t.Fatalf("finish: exit %d, %+v", code, doc)
	}
	logged, _ := os.ReadFile(h.record)
	if strings.Count(string(logged), "code=") != 1 || strings.Contains(string(logged), "open ") {
		t.Errorf("the vendor's record:\n%s", logged)
	}
	for deadline := time.Now().Add(5 * time.Second); alive(rec.Holder) && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
	}
	if alive(rec.Holder) || alive(vendor) {
		t.Errorf("holder or vendor still running after the sign-in ended")
	}
	if _, registered := signin.ReadVendor(h.paths().Vendor()); registered {
		t.Error("the reaped vendor is still registered")
	}
}

// A holder killed outright leaves its vendor waiting (measured, 2.1.311):
// finish says the sign-in ended before any code was sent, and the next start
// ends that vendor and begins afresh. (test plan 13)
func TestHandoffBinaryHolderKilled(t *testing.T) {
	h := newHandoffBin(t)
	if _, code, _ := h.run(t, "", "login", "start", "a@x.com"); code != 0 {
		t.Fatalf("start: exit %d", code)
	}
	first, firstVendor := h.recordOf(t), h.vendorOf()
	syscall.Kill(first.Holder.PID, syscall.SIGKILL)
	for deadline := time.Now().Add(5 * time.Second); alive(first.Holder) && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
	}
	if !alive(firstVendor) {
		t.Fatal("the vendor ended with its holder; the orphan case did not arise")
	}
	if doc, code, _ := h.run(t, "good#stub-state\n", "login", "finish", "a@x.com"); code != 1 || doc.reason() != reasonHolderGone {
		t.Errorf("finish: exit %d, %+v", code, doc)
	}
	if doc, code, _ := h.run(t, "", "login", "start", "a@x.com"); code != 0 || doc.State != signin.Awaiting {
		t.Errorf("start again: exit %d, %+v", code, doc)
	}
	for deadline := time.Now().Add(5 * time.Second); alive(firstVendor) && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
	}
	if alive(firstVendor) {
		t.Error("the orphaned vendor is still running")
	}
	if second := h.vendorOf(); !alive(second) || second.PID == firstVendor.PID {
		t.Errorf("the new sign-in's vendor: %+v", second)
	}
}

// `login hold` run by hand, without the lock start hands over, refuses.
func TestHandoffBinaryHoldNeedsTheLock(t *testing.T) {
	h := newHandoffBin(t)
	cmd := exec.Command(h.bin, "login", "hold", "a@x.com")
	cmd.Env = h.env()
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "run by headroom login start") {
		t.Errorf("hold by hand: %v\n%s", err, out)
	}
}

// vendorPIDs are the pids the vendor stub recorded, in launch order.
func (h handoffBin) vendorPIDs(t *testing.T) []int {
	t.Helper()
	logged, _ := os.ReadFile(h.record)
	var pids []int
	for line := range strings.SplitSeq(string(logged), "\n") {
		if _, after, ok := strings.Cut(line, " pid="); ok {
			var pid int
			fmt.Sscan(after, &pid)
			pids = append(pids, pid)
		}
	}
	return pids
}

func running(pid int) bool { return pid > 0 && syscall.Kill(pid, 0) == nil }

// awaitRegistered waits for the vendor's registration, written just after
// its launch, and returns it: an owner killed before that moment leaves no
// login begun (TestHandoffBinaryOwnerKilledBeforeRegistering), and the tests
// that wait here are about one that has.
// The registration, not the stub's own record, names the vendor: a freshly
// written stub can take a while to run its first line.
func (h handoffBin) awaitRegistered(t *testing.T) signin.Proc {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if p, ok := signin.ReadVendor(h.paths().Vendor()); ok {
			return p
		}
		if time.Now().After(deadline) {
			t.Fatal("the vendor was never registered")
		}
	}
}

func awaitGone(pid int) bool {
	for deadline := time.Now().Add(5 * time.Second); running(pid) && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
	}
	return !running(pid)
}

// The holder keeps the account's login lock for its whole life, however
// much its garbage collector runs: a lock released early lets a second
// start take a live sign-in for a dead one. (review r1 F1)
func TestHandoffBinaryHolderKeepsItsLock(t *testing.T) {
	h := newHandoffBin(t)
	h.extraEnv = []string{"GOGC=1", "NOISE=20000"}
	if doc, code, _ := h.run(t, "", "login", "start", "a@x.com"); code != 0 || doc.State != signin.Awaiting {
		t.Fatalf("start: exit %d, %+v", code, doc)
	}
	// The holder has read all the noise, collecting as it went, once the
	// last of it is in its log.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if logged, _ := os.ReadFile(h.paths().Log()); bytes.Contains(logged, []byte("claude: 20000\n")) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the holder never read the vendor's noise")
		}
	}
	if doc, code, _ := h.run(t, "", "login", "start", "a@x.com"); code != 0 || doc.Reused == nil || !*doc.Reused {
		t.Errorf("a second start: exit %d, %+v", code, doc)
	}
	if pids := h.vendorPIDs(t); len(pids) != 1 {
		t.Errorf("%d vendors started, want 1", len(pids))
	}
}

// A vendor is the dir's from its launch, not from its URL: a holder killed
// before the vendor printed one leaves a vendor the next start ends, and so
// does a batch killed mid-login. (review r1 F3)
func TestHandoffBinaryEndsAnyVendorLeftBehind(t *testing.T) {
	h := newHandoffBin(t)
	h.extraEnv = []string{"SLOW=3"}
	starting := exec.Command(h.bin, "login", "start", "a@x.com")
	starting.Env = h.env()
	if err := starting.Start(); err != nil {
		t.Fatal(err)
	}
	first := h.awaitRegistered(t)
	// The holder is start's child until start returns.
	holder, _ := exec.Command("pgrep", "-P", fmt.Sprint(starting.Process.Pid), "-f", "login hold").Output()
	var hp int
	fmt.Sscan(string(holder), &hp)
	if hp == 0 {
		t.Fatalf("no holder under start: %q", holder)
	}
	syscall.Kill(hp, syscall.SIGKILL)
	// The start that waited on that holder still holds the lock, and ends
	// the vendor it registered before reporting the holder failed.
	if err := starting.Wait(); err == nil {
		t.Error("start reported success for a holder that died")
	}
	if !awaitGone(first.PID) {
		t.Error("a vendor started before its URL was left running")
	}
	if doc := h.recordOf(t); doc.Reason != reasonHolderFailed {
		t.Errorf("record after: %+v", doc)
	}

	// A batch, killed while its vendor waits for a code. The vendors from
	// here on print their URL at once.
	h.extraEnv = nil
	batch := exec.Command(h.bin, "login", "a@x.com")
	batch.Env = append(h.env(), "SSH_CONNECTION=10.0.0.1 50000 10.0.0.2 22")
	in, _ := batch.StdinPipe()
	defer in.Close()
	if err := batch.Start(); err != nil {
		t.Fatal(err)
	}
	orphan := h.awaitRegistered(t)
	batch.Process.Kill()
	batch.Wait()
	if !alive(orphan) {
		t.Fatal("the batch's vendor ended with it; nothing was left behind")
	}
	if _, code, _ := h.run(t, "", "login", "start", "a@x.com"); code != 0 {
		t.Errorf("start after the batch: exit %d", code)
	}
	if !awaitGone(orphan.PID) {
		t.Error("a killed batch's vendor was left running")
	}
}

// A vendor runs only while it is registered: one whose registration cannot
// be written is ended at once and the login refused, since nothing could
// find it should its owner die — the holder's and the batch's alike, which
// start their vendors in two places. (review r2, astra R1)
func TestHandoffBinaryRefusesAVendorItCannotRegister(t *testing.T) {
	h := newHandoffBin(t)
	if err := os.MkdirAll(h.paths().Vendor(), 0o700); err != nil { // nothing can be renamed over it
		t.Fatal(err)
	}
	// A vendor ended before it ran its first line recorded no pid; one that
	// recorded its pid must be gone.
	ended := func(who string) {
		t.Helper()
		pids := h.vendorPIDs(t)
		for _, pid := range pids {
			if !awaitGone(pid) {
				t.Errorf("%s: vendors %v: the unregistered vendor was left running", who, pids)
			}
		}
		os.Remove(h.record)
	}
	doc, code, _ := h.run(t, "", "login", "start", "a@x.com")
	if code != 1 || doc.reason() != reasonHolderFailed {
		t.Errorf("start: exit %d, %+v", code, doc)
	}
	ended("start")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	batch := exec.CommandContext(ctx, h.bin, "login", "a@x.com")
	batch.Env = append(h.env(), "SSH_CONNECTION=10.0.0.1 50000 10.0.0.2 22")
	batch.WaitDelay = time.Second // a vendor left running holds the output open
	out, _ := batch.CombinedOutput()
	if code := batch.ProcessState.ExitCode(); code != 1 || !strings.Contains(string(out), "✗ a@x.com") || !strings.Contains(string(out), "registered") {
		t.Errorf("the batch: exit %d\n%s", code, out)
	}
	ended("the batch")
}

// An owner killed between starting its vendor and registering it leaves
// nothing behind: the vendor's login has not begun, since it waits to be
// registered, and what waited is gone. Either owner starts its vendor the
// same way.
func TestHandoffBinaryOwnerKilledBeforeRegistering(t *testing.T) {
	for _, owner := range []struct {
		name string
		args []string
	}{
		{"holder", []string{"login", "start", "a@x.com"}},
		{"batch", []string{"login", "a@x.com"}},
	} {
		t.Run(owner.name, func(t *testing.T) {
			h := newHandoffBin(t)
			hold := filepath.Join(filepath.Dir(h.home), "hold")
			if err := os.WriteFile(hold, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Remove(hold) })
			cmd := exec.Command(h.bin, owner.args...)
			cmd.Env = append(h.env(), "HOLD_PS="+hold, "SSH_CONNECTION=10.0.0.1 50000 10.0.0.2 22")
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			// The first ps an owner runs is its vendor's registration.
			var pid int
			for deadline := time.Now().Add(10 * time.Second); pid == 0; time.Sleep(20 * time.Millisecond) {
				held, _ := os.ReadFile(hold + ".held")
				fmt.Sscan(string(held), &pid)
				if time.Now().After(deadline) {
					t.Fatal("the owner never asked ps for its vendor's start")
				}
			}
			children, _ := exec.Command("/usr/bin/pgrep", "-P", fmt.Sprint(pid)).Output()
			if _, registered := signin.ReadVendor(h.paths().Vendor()); registered {
				t.Fatal("the vendor is registered already; the gap did not arise")
			}
			// Time enough for a vendor that did not wait to begin its login.
			time.Sleep(500 * time.Millisecond)
			syscall.Kill(pid, syscall.SIGKILL)
			os.Remove(hold)
			cmd.Wait()
			if pids := h.vendorPIDs(t); len(pids) != 0 {
				t.Errorf("a login nothing could find had begun: vendors %v", pids)
			}
			for child := range strings.FieldsSeq(string(children)) {
				var c int
				fmt.Sscan(child, &c)
				if !awaitGone(c) {
					t.Errorf("process %d outlived the owner that started it", c)
					syscall.Kill(c, syscall.SIGKILL)
				}
			}
			if doc, code, _ := h.run(t, "", "login", "start", "a@x.com"); code != 0 || doc.State != signin.Awaiting {
				t.Errorf("start afterwards: exit %d, %+v", code, doc)
			}
			if pids := h.vendorPIDs(t); len(pids) != 1 {
				t.Errorf("%d logins begun in all, want 1", len(pids))
			}
		})
	}
}
