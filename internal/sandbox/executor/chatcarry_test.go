package executor_test

import (
	"bytes"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A RELEASE OLDER THAN THE ONE THIS BUILD DRIVES IS REFUSED AT THE START, every
// run, carried or not: the script ends before the harness starts, and the run
// fails saying the release it found and the one it needs. One that does not
// read as a release, or prints none, is refused too, since it cannot be shown
// not to be older, and so is a pre-release of the supported one, which comes
// before it.
//
// Mutations, each red: drop the start gate; compare only the major and minor;
// let a release that does not read run; cut a pre-release's suffix off.
func TestAReleaseOlderThanTheOneThisBuildDrivesIsRefusedAtTheStart(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		box     func(t *testing.T) (*executor.Runner, sandbox.Sandbox)
		started string
		says    string
	}{
		"qwen, an older minor that sorts after it as text": {func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
			return qwenBoxAt(t, "0.3.99", qwenCarryStandIn(t))
		}, "mode", "this box runs Qwen Code 0.3.99, and this build runs Qwen Code 0.28.4 or newer"},
		"qwen, no release printed": {func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
			return qwenBoxAt(t, "", qwenCarryStandIn(t))
		}, "mode", "this box runs Qwen Code that prints no release"},
		"qwen, an older patch": {func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
			return qwenBoxAt(t, "0.28.3", qwenCarryStandIn(t))
		}, "mode", "this box runs Qwen Code 0.28.3, and this build runs Qwen Code 0.28.4 or newer"},
		"qwen, a release that does not read": {func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
			return qwenBoxAt(t, "0.28", qwenCarryStandIn(t))
		}, "mode", "this box runs Qwen Code 0.28,"},
		"qwen, a pre-release of its release": {func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
			return qwenBoxAt(t, "0.28.4-preview.1", qwenCarryStandIn(t))
		}, "mode", "this box runs Qwen Code 0.28.4-preview.1, and this build runs Qwen Code 0.28.4 or newer"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, b := tc.box(t)
			_, res := runToEnd(t, runner, b, sandbox.RunRequest{Brief: "begin"})
			if started := boxFile(t, b, b.Home()+"/"+tc.started); started != "" {
				t.Errorf("the harness started (%q) under a release this build does not run", started)
			}
			if res.Success || !strings.Contains(res.Error+"\n"+res.Transcript, tc.says) {
				t.Errorf("the run reports success %v, %q / %q; want a failure saying %q", res.Success, res.Error,
					res.Transcript, tc.says)
			}
		})
	}
}

// qwenCarryStandIn is the run of a stand-in for the Qwen Code helper that
// keeps a session as 0.28.4 does, from its own capture: argv is the helper,
// `run`, its config, the session and the mode, and `restore` is the real
// helper's. A new session is chat-note.jsonl under the working directory's
// key, its first line's cwd that realpath; a load must find the session there,
// its cwd the realpath (the check Qwen Code makes), and gets one more record.
// It records the mode and the working directory.
func qwenCarryStandIn(t *testing.T) string {
	t.Helper()
	chat, err := filepath.Abs(filepath.Join("testdata", "qwen", "0.28.4", "chat-note.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return `case "$2" in restore) exec ` + shellword.Quote(nodeForQwen(t)) + ` "$@";; run) ;; *) exit 2;; esac
s=$4 m=$5 w=$(pwd -P); cat > /dev/null
printf '%s\n' "$m" > "$HOME/mode"; printf '%s\n' "$w" > "$HOME/cwd"
c="$HOME/.qwen/projects/$(printf '%s' "$w" | sed 's/[^A-Za-z0-9]/-/g')/chats"; mkdir -p "$c"
if [ "$m" = new ]; then
  sed -e "s/` + qwenCapturedSession + `/$s/" -e "1s|\"cwd\":\"/work/proj\"|\"cwd\":\"$w\"|" ` + shellword.Quote(chat) + ` > "$c/$s.jsonl"
else
  head -n 1 "$c/$s.jsonl" 2> /dev/null | grep -qF "\"cwd\":\"$w\"" || { echo "no session $s recorded here" >&2; exit 1; }
  # NEVER read and append one file in one command (as claim, never mkdir):
  # uutils tail (Ubuntu 26.04's) through 0.12.0 copies past a 4 KiB file's
  # end, to an EOF its own appends keep moving, and never exits.
  l=$(tail -n 1 "$c/$s.jsonl") && printf '%s\n' "$l" >> "$c/$s.jsonl"
fi
printf '{"type":"crewlet_qwen_session","session_id":"%s"}\n' "$s"
echo '{"type":"crewlet_qwen_end","stop_reason":"end_turn"}'
`
}

// A QWEN CODE SESSION CARRIED INTO A FRESH BOX IS LOADED UNDER ITS OWN KEY.
// One run's capture is its chat file (0.28.4's chat-note.jsonl) under the
// packing box's key. Handed to a run in a box of another realpath, so another
// key, it is filed under the new key, its first line's cwd that realpath,
// which the stand-in, like Qwen Code, holds a load to; the helper is told to
// load it; the archive is removed; the run reports it continued, its start in
// the session the carried 26 lines, as its script counted them.
//
// Mutations, each red: restore under the archive's own key; leave the first
// line's cwd as carried; start a new session on a run that continues; leave
// the carried archive in place; record the run's start as 0.
func TestAQwenSessionCarriedIntoAFreshBoxIsLoadedUnderItsOwnKey(t *testing.T) {
	t.Parallel()
	chat, err := filepath.Abs(filepath.Join("testdata", "qwen", "0.28.4", "chat-note.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	carried, err := os.ReadFile(chat)
	if err != nil {
		t.Fatal(err)
	}
	standIn := qwenCarryStandIn(t)
	first, a := qwenBox(t, standIn)
	_, ran := runToEnd(t, first, a, sandbox.RunRequest{Brief: "begin"})
	described, body, err := first.OpenCapture(t.Context(), a)
	if err != nil || body == nil {
		t.Fatalf("OpenCapture = %v, %v\n%s", body, err, boxFile(t, a, paths(a).Err()))
	}
	defer func() { _ = body.Close() }()
	raw, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	keyA := qwenKey(strings.TrimSpace(boxFile(t, a, a.Home()+"/cwd")))
	members := archiveMembers(t, bytes.NewReader(raw))
	member := "projects/" + keyA + "/chats/" + ran.SessionID + ".jsonl"
	if len(members) != 1 || strings.Count(members[member], "\n") != strings.Count(string(carried), "\n") {
		t.Fatalf("the capture holds %v, want %s alone", slices.Sorted(maps.Keys(members)), member)
	}
	if described.Harness != executor.QwenCodeName || described.Format != executor.QwenArchiveFormat ||
		described.SessionID != ran.SessionID {
		t.Errorf("the capture is described as %+v, want session %s of Qwen Code", described, ran.SessionID)
	}

	second, b := qwenBox(t, standIn)
	_, res := runToEnd(t, second, b, sandbox.RunRequest{Brief: "carry on", Resume: ran.SessionID,
		Carried: &sandbox.CarriedSession{Archive: described, Body: bytes.NewReader(raw)}})
	if mode := strings.TrimSpace(boxFile(t, b, b.Home()+"/mode")); mode != "load" {
		t.Fatalf("the helper was told %q, want load\n%s", mode, boxFile(t, b, paths(b).Err()))
	}
	if !res.Continued || res.SessionID != ran.SessionID || res.FellBack != "" {
		t.Errorf("the run reports continued %v in session %q (%q), want %s continued", res.Continued,
			res.SessionID, res.FellBack, ran.SessionID)
	}
	cwdB := strings.TrimSpace(boxFile(t, b, b.Home()+"/cwd"))
	if qwenKey(cwdB) == keyA {
		t.Fatalf("both boxes run in a directory keyed %s, so the test proves no move", keyA)
	}
	keys, err := os.ReadDir(paths(b).QwenDir() + "/projects")
	if err != nil || len(keys) != 1 || keys[0].Name() != qwenKey(cwdB) {
		t.Errorf("the box's sessions lie under %v (%v), want %s alone", keys, err, qwenKey(cwdB))
	}
	got := boxFile(t, b, paths(b).QwenDir()+"/projects/"+qwenKey(cwdB)+"/chats/"+ran.SessionID+".jsonl")
	head, _, _ := strings.Cut(got, "\n")
	if !strings.Contains(head, `"cwd":"`+cwdB+`"`) ||
		strings.Count(got, "\n") != strings.Count(members[member], "\n")+1 {
		t.Errorf("the loaded session holds %d lines, first %s; want the carried %d and the resumed run's, "+
			"its cwd %s", strings.Count(got, "\n"), head, strings.Count(members[member], "\n"), cwdB)
	}
	if left := boxFile(t, b, paths(b).SessionCarried()); left != "" {
		t.Errorf("the carried archive was left in the box after its restore (%d bytes)", len(left))
	}
	if got := boxFile(t, b, paths(b).QwenRunStart()); got != ran.SessionID+" 26\n" {
		t.Errorf("the continued run's start reads %q, want its session at the carried 26 lines", got)
	}
}

// A NEWER QWEN CODE RELEASE LOADS A CARRIED SESSION, AN OLDER THAN ITS WRITER NONE.
// A session 0.28.4 wrote is loaded in a box on 0.29.0; one 0.29.0 wrote, carried into
// a box on 0.28.4, is not restored: the helper starts the session minted for it
// (`new`), the archive is removed, and the run says why.
//
// Mutations, each red: hold a carried session to one release alone; judge it by its
// box alone; name the session asked for on the fallback.
func TestACarriedQwenSessionLoadsOnItsWritersReleaseAndNewer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ from, to, mode, why string }{
		{"0.28.4", "0.29.0", "load", ""},
		{"0.29.0", "0.28.4", "new", "this box runs Qwen Code 0.28.4, older than the 0.29.0 that wrote the session"},
	} {
		t.Run(c.from+" to "+c.to, func(t *testing.T) {
			t.Parallel()
			standIn := qwenCarryStandIn(t)
			first, a := qwenBoxAt(t, c.from, standIn)
			_, ran := runToEnd(t, first, a, sandbox.RunRequest{Brief: "begin"})
			described, body, err := first.OpenCapture(t.Context(), a)
			if err != nil || body == nil {
				t.Fatalf("OpenCapture = %v, %v\n%s", body, err, boxFile(t, a, paths(a).Err()))
			}
			defer func() { _ = body.Close() }()
			second, b := qwenBoxAt(t, c.to, standIn)
			_, res := runToEnd(t, second, b, sandbox.RunRequest{Brief: "carry on", Resume: ran.SessionID,
				Carried: &sandbox.CarriedSession{Archive: described, Body: body}})
			if mode := strings.TrimSpace(boxFile(t, b, b.Home()+"/mode")); mode != c.mode {
				t.Fatalf("the helper was told %q, want %s\n%s", mode, c.mode, boxFile(t, b, paths(b).Err()))
			}
			if on := c.why == ""; !res.Success || res.Continued != on || (res.SessionID == ran.SessionID) != on ||
				!strings.HasPrefix(res.FellBack, c.why) || (on && res.FellBack != "") {
				t.Errorf("the run reports success %v, continued %v in session %q because %q; want continued %v because %q",
					res.Success, res.Continued, res.SessionID, res.FellBack, on, c.why)
			}
			if left := boxFile(t, b, paths(b).SessionCarried()); left != "" {
				t.Errorf("the archive was left in the box (%d bytes)", len(left))
			}
		})
	}
}

// A BOX DOWNGRADED SINCE RUNS ITS OWN COPY OF A SESSION FRESH: on Qwen Code 0.28.4,
// holding a session 0.29.0 wrote in it, it starts the session minted for the run and
// says why; the same box still on 0.29.0 resumes it.
//
// Mutation, red: hold only a carried archive to the rule, or read the copy's writer
// after the launch cleared its record.
func TestABoxDowngradedSinceRunsItsOwnCopyOfASessionFresh(t *testing.T) {
	t.Parallel()
	for release, why := range map[string]string{
		"0.29.0": "", "0.28.4": "this box runs Qwen Code 0.28.4, older than the 0.29.0 that wrote the session",
	} {
		t.Run(release, func(t *testing.T) {
			t.Parallel()
			runner, b := qwenBoxAt(t, release, qwenCarryStandIn(t))
			_, ran := runToEnd(t, runner, b, sandbox.RunRequest{Brief: "begin"})
			record := boxFile(t, b, paths(b).SessionRecord())
			wrote := strings.Replace(record, "release "+release+"\n", "release 0.29.0\n", 1)
			if err := b.WriteFile(t.Context(), paths(b).SessionRecord(), []byte(wrote)); err != nil {
				t.Fatal(err)
			}
			_, res := runToEnd(t, runner, b, sandbox.RunRequest{Brief: "carry on", Resume: ran.SessionID})
			on, mode := why == "", strings.TrimSpace(boxFile(t, b, b.Home()+"/mode"))
			if (mode == "load") != on || res.Continued != on || (res.SessionID == ran.SessionID) != on ||
				!strings.HasPrefix(res.FellBack, why) || (on && res.FellBack != "") {
				t.Errorf("the second run was told %q, continued %v in %q because %q; want continued %v because %q",
					mode, res.Continued, res.SessionID, res.FellBack, on, why)
			}
		})
	}
}

// A SESSION A PRE-RELEASE WROTE IS NEVER CONTINUED. Its record names the
// release as the box printed it, 0.28.4-nightly, whose numbers are the
// supported release's but which comes before it: its capture is described as
// written by no release, and no box restores it.
//
// Mutation, red: read the release's numbers off the record, as Claude Code's
// is read, so the archive is 0.28.4's.
func TestASessionAPreReleaseWroteIsNeverContinued(t *testing.T) {
	t.Parallel()
	runner, a := qwenBoxAt(t, qwenCapturedRelease, qwenCarryStandIn(t))
	runToEnd(t, runner, a, sandbox.RunRequest{Brief: "begin"})
	record := boxFile(t, a, paths(a).SessionRecord())
	nightly := strings.Replace(record, "release "+qwenCapturedRelease+"\n", "release "+qwenCapturedRelease+"-nightly\n", 1)
	if nightly == record {
		t.Fatalf("the run's record names no release %s:\n%s", qwenCapturedRelease, record)
	}
	if err := a.WriteFile(t.Context(), paths(a).SessionRecord(), []byte(nightly)); err != nil {
		t.Fatal(err)
	}
	described, body, err := runner.OpenCapture(t.Context(), a)
	if err != nil || body == nil {
		t.Fatalf("OpenCapture = %v, %v", body, err)
	}
	_ = body.Close()
	restored := runner.RestoresUnder(described, "")
	restores, why := restored.Continues, restored.Why
	const said = "the session was written by a Qwen Code that named no release this build reads"
	if described.Version != "" || restores || !strings.Contains(why, said) ||
		restored.Loss != executorkeep.LossReleaseFloor {
		t.Errorf("a 0.28.4-nightly session is described at %q and restores %v (%q); want no release and "+
			"refused", described.Version, restores, why)
	}
}

// A RELEASE PRINTED ON A CRLF LINE IS THE RELEASE. A box whose `--version`
// ends its line with a carriage return runs as the release it names, not a
// suffixed one the start gate refuses, and its session is recorded as written
// by that release.
//
// Mutation, red: keep the carriage return in the release the script reads.
func TestAReleasePrintedOnACRLFLineIsTheRelease(t *testing.T) {
	t.Parallel()
	runner, b := qwenBoxAt(t, qwenCapturedRelease+"\r", qwenCarryStandIn(t))
	_, res := runToEnd(t, runner, b, sandbox.RunRequest{Brief: "begin"})
	if !res.Success || strings.TrimSpace(boxFile(t, b, b.Home()+"/mode")) != "new" {
		t.Fatalf("a CRLF release line was not run: %q / %q", res.Error, res.Transcript)
	}
	described, body, err := runner.OpenCapture(t.Context(), b)
	if err != nil || body == nil {
		t.Fatalf("OpenCapture = %v, %v", body, err)
	}
	_ = body.Close()
	if described.Version != qwenCapturedRelease {
		t.Errorf("the session is recorded as written by %q, want %s", described.Version, qwenCapturedRelease)
	}
}
