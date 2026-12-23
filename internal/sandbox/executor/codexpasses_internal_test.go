package executor

import (
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// passesWait is a wait as a run whose memory is kept has it.
var passesWait = codexMemoryWait{bound: time.Hour, settle: time.Second, quiet: time.Minute}

// passesCase is a run of [passesRun]: its turn's exit code; what the note
// helper's steps say of the run's own work (work, "" for over), of the wait
// (says, "" to wait until ended) and of one look (once); whether the run hit its
// cap, its end is asked as it waits, its server is gone by its end, its turn's
// end comes into its rollout late, behind more lines than a short tail holds, or it
// has a note helper beside it, which dies as it waits unless it was ended by then.
type passesCase struct {
	code, work, says, once          string
	capped, ask, gone, late, helped bool
}

// passesRun is one run of [codexRun] and [codexFinish] over a stand-in Codex,
// whose every turn writes its rollout, and a stand-in note helper: codex-memories
// copies what the box holds as it is asked to wait. A late turn's end is written
// by the script's first pause, so by a wait for it alone. It returns the stream as
// the wait began ("" for no wait), the marker then, the whole stream, and the
// box's record of its passes.
func passesRun(t *testing.T, c passesCase) (atWait, marker, stream, ended string) {
	t.Helper()
	paths := Paths{Home: t.TempDir()}
	bin := filepath.Join(paths.Home, "bin")
	sessions := filepath.Join(paths.CodexSessions(), "2026", "12", "20")
	rollout := filepath.Join(sessions, "rollout-2026-12-20T10-00-00-"+codexThread+".jsonl")
	out, seen := filepath.Join(paths.Home, "stream"), filepath.Join(paths.Home, "seen")
	pause, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	line := func(body string) string { return `{"timestamp":"t","ordinal":1,"type":` + body + `}\n` }
	end := line(`"token_usage_record","payload":{}`) + line(`"event_msg","payload":{"type":"task_complete"}`)
	put(t, bin, "codex", "#!/bin/sh\ncat > /dev/null\n"+
		`printf '{"type":"thread.started","thread_id":"`+codexThread+`"}\n{"type":"turn.completed"}\n'`+"\n"+
		`printf '`+line(`"turn_context","payload":{"model":"gpt-run"}`)+line(`"event_msg","payload":{"type":"task_started"}`)+
		strings.Repeat(line(`"response_item","payload":{}`), 25)+map[bool]string{false: end}[c.late]+`' >> `+rollout+"\nexit "+c.code+"\n")
	put(t, bin, "sleep", "#!/bin/sh\n[ ! -e "+seen+"-late ] || { rm "+seen+"-late; printf '"+end+"' >> "+rollout+"; }\n"+
		`exec `+pause+` "$@"`+"\n")
	if c.late {
		put(t, paths.Home, "seen-late", "")
	}
	put(t, filepath.Dir(paths.CodexNoteHelper()), filepath.Base(paths.CodexNoteHelper()), `#!/bin/sh
case "$*" in
*"-adapter codex-end-work -socket `+paths.CodexSocket()+` -thread-file `+paths.CodexThread()+`") echo '`+cmp.Or(c.work, workSaidOver)+`' ;;
*"-thread `+codexThread+` -once") echo '`+c.once+`' ;;
*codex-memories*"-thread `+codexThread+`") cp `+out+` `+seen+`-stream; cp `+paths.Finishing()+` `+seen+`-marker; [ ! -e `+seen+`-helper ] || kill -9 $(cat `+seen+`-helper) 2> /dev/null; [ -n "`+c.says+`" ] || exec sleep 60; echo '`+c.says+`' ;;
esac
`)
	for _, p := range []string{filepath.Join(bin, "codex"), filepath.Join(bin, "sleep"), paths.CodexNoteHelper()} {
		if err := os.Chmod(p, 0o700); err != nil { //nolint:gosec // a stand-in the case runs
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	if c.capped {
		put(t, filepath.Dir(paths.CodexCapFired()), filepath.Base(paths.CodexCapFired()), "1")
	}
	// The helper and its guard, as [codexStartHelper] starts them.
	helped := "sleep 60 & hpid=$!; echo $hpid > " + seen + "-helper\n( while ! gone $hpid; do sleep 0.01; done; : > " +
		paths.CodexHelperLost() + " ) & gpid=$!\n"
	script := "tid=" + codexThread + " sid= before=0 apid=$$ endasked=\n" + goneFunction + endFunction(5*time.Second) +
		"thread() { :; }; rollout() { :; }\n" + map[bool]string{true: helped}[c.helped] + codexFinish(paths) + codexMemoriesConfig(paths, passesWait) +
		codexRun(paths, 0, false, passesWait) + "codexrun < /dev/null & run=$!\n" +
		map[bool]string{true: "while [ ! -e " + seen + "-marker ]; do sleep 0.05; done; kill -TERM $run\n"}[c.ask] +
		"wait $run\n" + map[bool]string{true: "wait $hpid; echo $? > " + seen + "-ended; wait $gpid\n"}[c.helped] +
		map[bool]string{true: ": & apid=$!; wait $apid\n"}[c.gone] + codexMemoryCounted(paths, passesWait) + "finish\n"
	file, err := os.Create(out) //nolint:gosec // the case's own file
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	cmd := exec.CommandContext(t.Context(), "sh", "-c", script) //nolint:gosec // the script under test
	cmd.Dir, cmd.Stdout, cmd.Stderr = paths.Home, file, os.Stderr
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err = cmd.Run(); err != nil {
		t.Fatalf("the script failed: %v", err)
	}
	read := func(p string) string {
		raw, _ := os.ReadFile(p) //nolint:gosec // the case's own files, "" for none
		return string(raw)
	}
	if began := strings.Fields(read(paths.CodexMemoryTurns())); len(began) != 1 || strings.Trim(began[0], "0123456789") != "" {
		t.Errorf("the turns are said to have begun at %q, want one time in seconds", began)
	}
	if _, err := os.Stat(paths.CodexHelperLost()); c.helped && (err == nil || read(seen+"-ended") != "143\n") {
		t.Errorf("the note helper is taken for lost %v, and ended with %q, want the script's end of it", err == nil,
			read(seen+"-ended"))
	}
	return read(seen + "-stream"), read(seen + "-marker"), read(out), read(paths.PassesEnded())
}

// A RUN WHOSE MEMORY IS KEPT IS HELD UNTIL CODEX HAS WRITTEN IT, ITS ANSWER OUT
// BEFORE: the marker names the memory alone, once all the run's own turns left, the
// last one's end too, is in the stream, and it is there once. A run that failed,
// was capped or has work left holds for nothing. Its note helper is ended before,
// its guard first, so one dying meanwhile fails no run that answered. The figure is
// marked wherever the memory was not known to be done, and only there.
//
// Mutations, each red: mark before the records are read; read them again after, or
// look for the turn's end in the rollout's last lines; hold a failed or a capped
// run, or one with work left; call an unsure or an ended wait done; leave any of
// them unmarked, or a memory that was done marked; ask a server that is gone; hold
// with the helper or its guard still there, or end the helper before its guard.
func TestARunIsHeldUntilCodexsMemoryIsWritten(t *testing.T) {
	t.Parallel()
	const done, cut, crashed = sandbox.PassDone, sandbox.PassCut, sandbox.PassCrashed
	for name, c := range map[string]struct {
		passesCase
		want      sandbox.PassOutcome // "" for no wait
		uncounted bool
	}{
		"done":                       {passesCase{code: "0", says: "done"}, done, false},
		"done, its turn's end late":  {passesCase{code: "0", says: "done", late: true}, done, false},
		"done, its helper beside it": {passesCase{code: "0", says: "done", helped: true}, done, false},
		"unsure":                     {passesCase{code: "0", says: "unsure", once: "cut"}, cut, true},
		"the bound":                  {passesCase{code: "0", says: "cut", once: "cut"}, cut, true},
		"its server gone":            {passesCase{code: "0", says: "crashed", once: "done", gone: true}, crashed, true},
		"an end asked":               {passesCase{code: "0", ask: true, once: "cut"}, cut, true},
		"an end as it was over":      {passesCase{code: "0", ask: true, once: "done"}, cut, false},
		"a failed turn":              {passesCase{code: "1", once: "cut"}, "", true},
		"a failed turn, all over":    {passesCase{code: "1", once: "done"}, "", false},
		"a capped run":               {passesCase{code: "0", capped: true, once: "done"}, "", false},
		"a sub-agent at work":        {passesCase{code: "0", work: "active", once: "cut"}, "", true},
		"work it cannot tell":        {passesCase{code: "0", work: "words", once: "cut"}, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			atWait, marker, stream, ended := passesRun(t, c.passesCase)
			record := `{"type":"` + codexRolloutEvent + `","line":`
			if got := strings.Count(stream, record); got != 2 {
				t.Errorf("the stream holds %d records, want the run's two once each:\n%s", got, stream)
			}
			if got := strings.Contains(stream, codexMemoryUncountedEvent); got != c.uncounted {
				t.Errorf("the memory's spend is marked uncounted %v, want %v", got, c.uncounted)
			}
			events := &codexEvents{}
			for line := range strings.Lines(stream) {
				events.Line([]byte(line))
			}
			if gap, why := (&codexEvents{memoryUncounted: events.memoryUncounted}).spendGap(); (gap == types.SpendCut &&
				why == types.SpendWhyMemoryUncounted) != c.uncounted {
				t.Errorf("the figure is marked %q, %q", gap, why)
			}
			if c.want == "" {
				if marker != "" || ended != "" {
					t.Errorf("the run was held: marker %q, passes %q", marker, ended)
				}
				return
			}
			if strings.Count(atWait, record) != 2 || !strings.Contains(atWait, recordsReadMark) {
				t.Errorf("the marker stood before the run's records were read:\n%s", atWait)
			}
			mark, err := parseFinishingMarker([]byte(marker), 2*passesWait.pass())
			if err != nil || mark.Code != 0 || len(mark.Passes) != 1 || mark.Passes[0] != sandbox.PassMemory ||
				mark.Bound != passesWait.pass() {
				t.Errorf("the marker %q reads as %+v (%v)", marker, mark, err)
			}
			report, err := parsePassesEnded([]byte(ended))
			if err != nil || report == nil || len(report.Passes) != 1 ||
				report.Passes[0] != (sandbox.PassEnd{Pass: sandbox.PassMemory, Outcome: c.want}) {
				t.Errorf("the passes %q read as %+v (%v), want the memory %s", ended, report, err, c.want)
			}
		})
	}
}

// WHAT THE HOLD ENDED IS NEVER ENDED AGAIN: each place the script ends the note
// helper or its guard by number first forgets both where the run was held, by when
// another process may have the number, and only there.
//
// Mutations, each red: forget them in no place, in one of the two, or always.
func TestAHelperEndedBeforeTheHoldIsNotEndedAgain(t *testing.T) {
	t.Parallel()
	paths, times := Paths{Home: t.TempDir()}, codexRunTimes()
	times.memory = passesWait
	forgotten := codexHelperForgotten(paths, passesWait)
	for _, held := range []bool{false, true} {
		want := "7 8\n"
		if held {
			want = " \n"
			put(t, filepath.Dir(paths.Finishing()), filepath.Base(paths.Finishing()), "{}")
		}
		out, said, code := codexShell(t, paths.Home, "gpid=7 hpid=8; "+forgotten+`echo "$gpid $hpid"`+"\n")
		if code != 0 || out != want || said != "" {
			t.Errorf("held %v, the script goes on with %q (%d, %s), want %q", held, out, code, said, want)
		}
	}
	script := codexScript(sandbox.RunRequest{Brief: "x", Steer: sandbox.SteerWiring{Server: "crewlet", Tool: "t",
		URL: "http://127.0.0.1:1/steer"}}, Session{}, paths, times)
	const ends = `end "$gpid"`
	if all, guarded := strings.Count(script, ends), strings.Count(script, forgotten+ends); guarded != 2 || all != guarded+1 {
		t.Errorf("the script ends its guard in %d places, %d of them once it may have been held; want the hold's own "+
			"and those two", all, guarded)
	}
}

// A RUN TORN DOWN HAS ITS FIGURE MARKED unless its memory was done: its server is
// stopped by then, so nothing is asked. One whose every turn is still to begin
// has none, and one that was judged is not judged again.
//
// Mutations, each red: mark none; mark one with no turn begun, one done or one
// judged; or leave it out of the script's teardown.
func TestARunTornDownHasItsMemoryMarked(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		began        bool
		ended, setup string
		marked       bool
	}{
		"no turn begun":         {},
		"a turn begun":          {began: true, marked: true},
		"held until it was cut": {began: true, ended: string(sandbox.PassCut), marked: true},
		"held until done":       {began: true, ended: string(sandbox.PassDone)},
		"judged before":         {began: true, setup: "mj=1\n"},
	} {
		paths := Paths{Home: t.TempDir()}
		if c.began {
			put(t, paths.WorkDir(), filepath.Base(paths.CodexMemoryTurns()), "1000\n")
		}
		if c.ended != "" {
			put(t, paths.WorkDir(), filepath.Base(paths.PassesEnded()), `{"v":1,"passes":[{"pass":"memory","outcome":"`+c.ended+`"}]}`)
		}
		out, said, code := codexShell(t, paths.Home, c.setup+codexMemoryCut(paths, passesWait)+"\n")
		if code != 0 && c.marked || said != "" || (out == `{"type":"`+codexMemoryUncountedEvent+`"}`+"\n") != c.marked || !c.marked && out != "" {
			t.Errorf("%s: the teardown ended %d and wrote %q, saying %q; marked is wanted %v", name, code, out, said, c.marked)
		}
	}
	paths, times := Paths{Home: t.TempDir()}, codexRunTimes()
	times.memory = passesWait
	script := codexScript(sandbox.RunRequest{Brief: "x"}, Session{}, paths, times)
	quit, _, _ := strings.Cut(script[strings.Index(script, "\nquit() {"):], "exit \"$1\"")
	stop, mark := strings.Index(quit, "; stop;"), strings.Index(quit, codexMemoryCut(paths, passesWait))
	if stop < 0 || mark < stop || mark < strings.Index(quit, "; finish;") {
		t.Errorf("the teardown marks no figure once it has stopped the server and read what is left: %s", quit)
	}
}
