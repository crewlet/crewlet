package executor

import (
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
var passesWait = codexMemoryWait{bound: time.Hour, quiet: time.Minute}

// passesRun is one run of [codexRun] and [codexFinish] over a stand-in Codex,
// whose every turn writes its rollout and exits with code, and a stand-in note
// helper: codex-memories copies what the box holds as it is asked to wait, then
// says `says`, or waits to be ended where that is "". It returns the stream as
// the wait began ("" for no wait), the marker then, the whole stream, and the
// box's record of its passes.
func passesRun(t *testing.T, code string, says, once string, capped, ask bool) (atWait, marker, stream, ended string) {
	t.Helper()
	paths := Paths{Home: t.TempDir()}
	bin := filepath.Join(paths.Home, "bin")
	sessions := filepath.Join(paths.CodexSessions(), "2026", "12", "20")
	rollout := filepath.Join(sessions, "rollout-2026-12-20T10-00-00-"+codexThread+".jsonl")
	out, seen := filepath.Join(paths.Home, "stream"), filepath.Join(paths.Home, "seen")
	put(t, bin, "codex", "#!/bin/sh\ncat > /dev/null\n"+
		`printf '{"type":"thread.started","thread_id":"`+codexThread+`"}\n{"type":"turn.completed"}\n'`+"\n"+
		`printf '{"timestamp":"t","ordinal":1,"type":"turn_context","payload":{"model":"gpt-run"}}\n`+
		`{"timestamp":"t","ordinal":2,"type":"event_msg","payload":{"type":"task_complete"}}\n' >> `+rollout+"\nexit "+code+"\n")
	put(t, filepath.Dir(paths.CodexNoteHelper()), filepath.Base(paths.CodexNoteHelper()), `#!/bin/sh
case "$*" in
*codex-memories-due*) echo due >> `+seen+`-turns ;;
*"-thread `+codexThread+` -once") echo '`+once+`' ;;
*codex-memories*"-thread `+codexThread+`") cp `+out+` `+seen+`-stream; cp `+paths.Finishing()+` `+seen+`-marker; [ -n "`+says+`" ] || exec sleep 60; echo '`+says+`' ;;
esac
`)
	for _, p := range []string{filepath.Join(bin, "codex"), paths.CodexNoteHelper()} {
		if err := os.Chmod(p, 0o700); err != nil { //nolint:gosec // a stand-in the case runs
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	if capped {
		put(t, filepath.Dir(paths.CodexCapFired()), filepath.Base(paths.CodexCapFired()), "1")
	}
	script := "tid=" + codexThread + " sid= before=0 apid=$$ endasked=\n" + goneFunction + endFunction(5*time.Second) +
		"thread() { :; }; rollout() { :; }\n" + codexFinish(paths) + codexMemoriesConfig(paths, passesWait) +
		codexRun(paths, 0, false, passesWait) + "codexrun < /dev/null & run=$!\n" +
		map[bool]string{true: "while [ ! -e " + seen + "-marker ]; do sleep 0.05; done; kill -TERM $run\n"}[ask] +
		"wait $run\n" + codexMemoryCounted(paths, passesWait) + "finish\n"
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
	if read(seen+"-turns") != "due\n" {
		t.Errorf("the turn was readied %q, want once", read(seen+"-turns"))
	}
	return read(seen + "-stream"), read(seen + "-marker"), read(out), read(paths.PassesEnded())
}

// A RUN WHOSE MEMORY IS KEPT IS HELD UNTIL CODEX HAS WRITTEN IT, ITS ANSWER OUT
// BEFORE: the marker names the memory alone, once all the run's own turns left is
// in the stream, and it is there once. How the wait ended is the pass's: done,
// cut where nothing tells it was done or an end was asked, crashed with its
// server. A run that failed or was capped holds for nothing. The figure is
// marked wherever the memory was not known to be done, and only there.
//
// Mutations, each red: mark before the records are read; read them again after;
// hold a failed or a capped run; call an unsure or an ended wait done; leave any
// of them unmarked, or a memory that was done marked.
func TestARunIsHeldUntilCodexsMemoryIsWritten(t *testing.T) {
	t.Parallel()
	const done, cut, crashed = sandbox.PassDone, sandbox.PassCut, sandbox.PassCrashed
	for name, c := range map[string]struct {
		code, says, once string
		capped, ask      bool
		want             sandbox.PassOutcome // "" for no wait
		uncounted        bool
	}{
		"done":                    {code: "0", says: "done", want: done},
		"unsure":                  {code: "0", says: "unsure", once: "cut", want: cut, uncounted: true},
		"the bound":               {code: "0", says: "cut", once: "cut", want: cut, uncounted: true},
		"its server gone":         {code: "0", says: "crashed", once: "crashed", want: crashed, uncounted: true},
		"an end asked":            {code: "0", ask: true, once: "cut", want: cut, uncounted: true},
		"an end as it was over":   {code: "0", ask: true, once: "done", want: cut},
		"a failed turn":           {code: "1", once: "cut", uncounted: true},
		"a failed turn, all over": {code: "1", once: "done"},
		"a capped run":            {code: "0", capped: true, once: "done"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			atWait, marker, stream, ended := passesRun(t, c.code, c.says, c.once, c.capped, c.ask)
			record := `{"type":"` + codexRolloutEvent + `","line":`
			if got := strings.Count(stream, record); got != 1 {
				t.Errorf("the stream holds the run's records %d times, want once:\n%s", got, stream)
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
			if !strings.Contains(atWait, record) || !strings.Contains(atWait, recordsReadMark) {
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
