package executor_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// searchedOf is a session of the seat's Hermes Agent kept as turn, whose
// archive opens to body, or fails to open where body is empty.
func searchedOf(turn, body string) sandbox.SearchedSession {
	return sandbox.SearchedSession{Turn: turn,
		Archive: sandbox.SessionArchive{Harness: executor.HermesName, Format: executor.HermesArchiveFormat,
			Version: "0.23.3", SessionID: "s-" + turn},
		Open: func(context.Context) (io.ReadCloser, error) {
			if body == "" {
				return nil, errors.New("the store no longer holds it")
			}
			return io.NopCloser(strings.NewReader(body)), nil
		}}
}

// A RUN IS STARTED WITH EACH SEARCHED SESSION ITS RUNNER COULD WRITE: Start
// writes the seat's other sessions into the box in order, each where the
// script takes it from, and one it cannot open, or whose archive fails part
// way, is left out, named on the handle with why, what its write left at its
// place removed, the rest written in its place and the run started; the
// script takes in those written and no other.
//
// Mutation: drop the write from Start, fail the run on one session, leave a
// gap at the one dropped, or skip the removal after a failed write, and a
// check goes red.
func TestARunIsStartedWithEachSearchedSessionItsRunnerCouldWrite(t *testing.T) {
	t.Parallel()
	runner := executor.NewHermes()
	b := box(t, runner)
	p := paths(b)
	cut := searchedOf("d", "unused")
	cut.Open = func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(io.MultiReader(strings.NewReader("part of d"), iotest.ErrReader(errors.New("cut off")))), nil
	}
	req := sandbox.RunRequest{Brief: "fix it", Searched: []sandbox.SearchedSession{
		searchedOf("a", "archive of a"), searchedOf("b", ""), searchedOf("c", "archive of c"), cut}}
	handle, err := runner.Start(t.Context(), b, req)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	for i, want := range []string{"archive of a", "archive of c", ""} {
		if got, _ := b.ReadFile(t.Context(), p.SessionSearched(i)); string(got) != want {
			t.Errorf("the box holds %q as searched session %d, want %q", got, i, want)
		}
	}
	want := []executorkeep.SearchedLeftOut{{Turn: "b", Session: "s-b", Why: executorkeep.SearchedNotWritten},
		{Turn: "d", Session: "s-d", Why: executorkeep.SearchedNotWritten}}
	if !slices.Equal(handle.SearchedNotWritten, want) {
		t.Errorf("the handle names %+v not written, want %+v", handle.SearchedNotWritten, want)
	}
	if !slices.ContainsFunc(b.Execs(), func(e sandbox.FakeExec) bool {
		return e.Command == "rm -f "+shellword.Quote(p.SessionSearched(2))
	}) {
		t.Error("what the failed write of d left at its place was not removed")
	}
	script := harnessScriptOf(t, b)
	if !strings.Contains(script, "/searched/s-a") || !strings.Contains(script, "/searched/s-c") ||
		strings.Contains(script, "/searched/s-b") {
		t.Error("the run's script does not take in exactly the sessions written")
	}
}

// A RUN HANDED SEARCHED SESSIONS IT CANNOT TAKE IN IS REFUSED BEFORE ANYTHING
// IS WRITTEN: on a runner whose harness searches no store, past the bound,
// of another harness or format, under an id no harness mints, or with no
// archive to open.
//
// Mutation: drop any arm of refuseSearched, or call it after the writes, and
// a case goes red.
func TestARunHandedSearchedSessionsItCannotTakeInIsRefused(t *testing.T) {
	t.Parallel()
	one := searchedOf("a", "archive of a")
	other, badID, unopened := one, one, one
	other.Archive.Format++
	badID.Archive.SessionID = "../a"
	unopened.Open = nil
	for name, tc := range map[string]struct {
		runner   *executor.Runner
		searched []sandbox.SearchedSession
	}{
		"a runner that searches no store": {executor.NewClaudeCode(), []sandbox.SearchedSession{one}},
		"past the bound": {executor.NewHermes(),
			slices.Repeat([]sandbox.SearchedSession{one}, executorkeep.SearchedMaxSessions+1)},
		"another format":  {executor.NewHermes(), []sandbox.SearchedSession{one, other}},
		"an id unminted":  {executor.NewHermes(), []sandbox.SearchedSession{one, badID}},
		"nothing to open": {executor.NewHermes(), []sandbox.SearchedSession{one, unopened}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := box(t, tc.runner)
			if _, err := tc.runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "fix it", Searched: tc.searched}); err == nil {
				t.Fatal("Start ran a run it cannot hand its searched sessions")
			}
			if got, _ := b.ReadFile(t.Context(), paths(b).SessionSearched(0)); got != nil {
				t.Errorf("a refused run wrote %q into the box", got)
			}
		})
	}
}

// WHAT A LAUNCH COULD NOT CHECK OF ITS BOX IS LOGGED WITH ITS HARNESS'S RELEASE:
// a run that succeeds shows its error stream to nobody. One that checked all of it
// logs nothing, and a line after the release is the harness's, not the script's.
// A collection that fails and is made again says it once.
//
// Mutation: log nothing, leave the release out, read the line after it, or log
// before the reads a collection can fail in.
func TestWhatALaunchCouldNotCheckIsLoggedWithItsRelease(t *testing.T) {
	for record, want := range map[string]string{
		"id s\ncontinued no\nwhy \nunchecked the guard was not made\nrelease 0.23.6\n": `detail="the guard was not made"`,
		"id s\ncontinued no\nwhy \nunchecked \nrelease 0.23.6\n":                       "",
		"id s\ncontinued no\nrelease 0.23.6\nunchecked not the script's\n":             "",
	} {
		var logs bytes.Buffer
		logging.Configure(slog.LevelWarn, logging.FormatText, &logs)
		t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
		runner := executor.NewClaudeCode()
		b := box(t, runner)
		p := paths(b)
		b.Put(p.Stream(), `{"type":"result","subtype":"success","is_error":false,"result":"done"}`+"\n")
		b.Put(p.Result(), `{"type":"result","subtype":"success","is_error":false,"result":"done"}`)
		b.Put(p.ExitCode(), "0")
		b.Put(p.SessionRecord(), record)
		b.ReadErr = func(path string) error {
			if path == p.Findings() {
				return errors.New("the box went away")
			}
			return nil
		}
		if _, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil)); err == nil {
			t.Fatal("a collection whose report could not be read did not fail")
		}
		b.ReadErr = nil
		if _, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil)); err != nil {
			t.Fatal(err)
		}
		got := logs.String()
		if strings.Contains(got, "harness_launch_unchecked") != (want != "") || !strings.Contains(got, want) ||
			strings.Count(got, "harness_launch_unchecked") > 1 || want != "" && !strings.Contains(got, "release=0.23.6") {
			t.Errorf("the record %q logged %q, want %q and its release", record, got, want)
		}
	}
}

// A RUN'S RECORD NAMES THE SEARCHED SESSIONS ITS BOX DID NOT TAKE IN, each an
// id a harness mints beside a why this build names, at most the bound, and a
// delete its store refused; any other word on the line is passed over, and a
// line after the release is the harness's, not the script's.
//
// Mutation: read either line after the release, keep an unnamed why or an
// unminted id, lift the bound, or drop the refused delete, and a case goes
// red.
func TestARunsRecordNamesTheSearchedSessionsItsBoxDidNotTakeIn(t *testing.T) {
	t.Parallel()
	many := strings.Repeat(" s-x:in_store", executorkeep.SearchedMaxSessions+1)
	for name, tc := range map[string]struct {
		record    string
		want      []executorkeep.SearchedLeftOut
		unremoved string
	}{
		"named": {record: "id s\ncontinued yes\nwhy \nrefused \nsearched  s-a:in_store s-b:box_release ../c:not_taken s-d:lost s-e\nunremoved the store refused it\nrelease 0.23.3\n",
			want: []executorkeep.SearchedLeftOut{{Session: "s-a", Why: executorkeep.SearchedInStore},
				{Session: "s-b", Why: executorkeep.SearchedBoxRelease}}, unremoved: "the store refused it"},
		"after the release": {record: "id s\ncontinued yes\nrelease 0.23.3\nsearched s-a:in_store\nunremoved no\n"},
		"past the bound": {record: "id s\ncontinued yes\nsearched" + many + "\nrelease 0.23.3\n",
			want: slices.Repeat([]executorkeep.SearchedLeftOut{{Session: "s-x", Why: executorkeep.SearchedInStore}},
				executorkeep.SearchedMaxSessions)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner := executor.NewClaudeCode()
			b := box(t, runner)
			p := paths(b)
			b.Put(p.Stream(), `{"type":"result","subtype":"success","is_error":false,"result":"done"}`+"\n")
			b.Put(p.Result(), `{"type":"result","subtype":"success","is_error":false,"result":"done"}`)
			b.Put(p.ExitCode(), "0")
			b.Put(p.SessionRecord(), tc.record)
			res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
			if err != nil || !slices.Equal(res.SearchSkipped, tc.want) || res.SearchUnremoved != tc.unremoved {
				t.Errorf("the record names %+v and %q unremoved (%v), want %+v and %q", res.SearchSkipped,
					res.SearchUnremoved, err, tc.want, tc.unremoved)
			}
		})
	}
}
