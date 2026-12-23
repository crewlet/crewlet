package executor

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/boxhome"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// siblingBoxes is two boxes of one engine host, each ~/.qwen, ~/.grok and
// ~/.codex a link to one directory outside both homes where shared.
func siblingBoxes(t *testing.T, shared bool) [2]sandbox.Sandbox {
	t.Helper()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var boxes [2]sandbox.Sandbox
	theirs := t.TempDir()
	for i := range boxes {
		box, err := local.Create(t.Context(), sandbox.Spec{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { box.Close(t.Context()) })
		boxes[i] = box
		for _, dir := range []string{".qwen", ".grok", ".codex"} {
			if shared {
				put(t, theirs, dir+"/theirs", "")
				link(t, filepath.Join(theirs, dir), filepath.Join(PathsFor(box).Home, dir))
			}
		}
	}
	return boxes
}

// A QWEN RUN IS CHARGED THE USAGE LINES THAT NAME ITS BOX'S HOME: where another
// box's home leads to the same ~/.qwen, the lines of a Qwen Code that worked in
// this home are the run's, its own shell's among them, however many another
// box's stand beside them; another box's are not, and alone they are the run's
// line missing. One that names neither leaves no total. In a ~/.qwen of the
// box's own every line is the run's.
//
// Mutations, each red: count every line; count another box's as unnamed; pass
// one that names neither over; hold others' lines to the run's bound; tell the
// lines of a ~/.qwen in the home apart.
func TestAQwenRunIsChargedTheUsageLinesThatNameItsHome(t *testing.T) {
	t.Parallel()
	for _, shared := range []bool{true, false} {
		boxes := siblingBoxes(t, shared)
		paths := PathsFor(boxes[0])
		line := func(project string) string {
			return `{"sessionId":"s","project":"` + project + `","models":{"m":{"requests":1,"inputTokens":10,"outputTokens":5,"cachedTokens":0}}}` + "\n"
		}
		own, nested := line(paths.Home+"/workspace"), line(paths.Home+"/workspace/repo/sub")
		others, elsewhere := line(PathsFor(boxes[1]).Home+"/workspace"), line("/tmp")
		for _, c := range []struct {
			name, file      string
			requests, alone int // with the directory shared, and in the home
			unwritten       bool
		}{
			{"its own", own, 1, 1, false},
			{"one its shell started", own + nested, 2, 2, false},
			{"another box's beside it", others + own + others, 1, 3, false},
			{"more of another box's than a run writes", strings.Repeat(others, qwenUsageMaxLines) + own, 1, 0, false},
			{"another box's alone", others, 0, 1, true},
			{"one started elsewhere", own + elsewhere, 0, 2, false},
			{"one that names no directory", own + line(""), 0, 2, false},
			{"another box's name, longer", own + line(PathsFor(boxes[1]).Home+"2/workspace"), 0, 2, false},
		} {
			t.Run(c.name+map[bool]string{true: "/shared", false: "/in the home"}[shared], func(t *testing.T) {
				put(t, paths.WorkDir(), filepath.Base(paths.QwenUsageBefore()), "0\n")
				put(t, paths.QwenDir(), "usage_record.jsonl", c.file)
				total, err := QwenCode{}.usageTotal(t.Context(), homeFiles(boxes[0]), paths, &recordSpend{}) // as [Runner.Collect] reads it
				want, unwritten := c.requests, c.unwritten
				if !shared {
					want, unwritten = c.alone, false
				}
				if err != nil || total.requests != want || total.unwritten != unwritten || (total.why == "") != (want > 0) {
					t.Errorf("the total reads %+v (%v), want %d requests, unwritten %v", total, err, want, unwritten)
				}
			})
		}
	}
}

// ONLY A QWEN RUN'S OWN LINES SAY WHETHER THEY COUNT IT ALONE: in a ~/.qwen two
// homes share, another box's line, of a release that says so or of one that does
// not, neither takes the session's earlier runs off a total that leaves them out
// nor leaves them in one that counts them.
//
// Mutation: ask a line whether it is its run's alone before whose it is, and the
// first row goes red; ask only the last line, and the second does.
func TestAnotherBoxsUsageLineSaysNothingOfAQwenRunsOwn(t *testing.T) {
	t.Parallel()
	boxes := siblingBoxes(t, true)
	paths := PathsFor(boxes[0])
	line := func(home, scoped string) string {
		return `{"sessionId":"s","project":"` + home + `/workspace",` + scoped +
			`"models":{"m":{"requests":3,"inputTokens":30,"outputTokens":15,"cachedTokens":0}}}` + "\n"
	}
	const alone = `"runScoped":true,`
	own, other := paths.Home, PathsFor(boxes[1]).Home
	earlier := recordSpend{spend: runSpend{input: 10, output: 5}, requests: 1}
	for _, c := range []struct {
		name, file        string
		requests, in, out int
	}{
		{"its own says so, another's does not", line(other, "") + line(own, alone), 3, 30, 15},
		{"another's says so, its own does not", line(own, "") + line(other, alone), 2, 20, 10},
	} {
		put(t, paths.WorkDir(), filepath.Base(paths.QwenUsageBefore()), "0\n")
		put(t, paths.QwenDir(), "usage_record.jsonl", c.file)
		total, err := QwenCode{}.usageTotal(t.Context(), homeFiles(boxes[0]), paths, &earlier)
		if err != nil || total.why != "" || total.requests != c.requests || total.spend.input != c.in || total.spend.output != c.out {
			t.Errorf("%s: the total reads %+v (%v), want %d requests, %d in, %d out", c.name, total, err, c.requests, c.in, c.out)
		}
	}
}

// A CODEX RUN READS NO OTHER SESSION'S ROLLOUT: two homes may lead to one
// ~/.codex, so another run's rollout, or the person's, is written there while
// this one works. One with a request out, a line torn mid-write and a shell at
// work marks nothing of this run's, adds none of its text and is named to the
// live count by no line, as the run's own sub-agent's beside it is; one whose
// first line does not say whose it is leaves the run's record unread; and one
// that holds no whole line yet, no request, says nothing.
//
// Mutation: list every rollout for any one of the readers, or pass over one
// that does not say whose, and a row goes red.
func TestACodexRunReadsNoOtherSessionsRollout(t *testing.T) {
	t.Parallel()
	const other, sub = "01a280f0-6660-7a52-a95a-ee551a624445", "019a1f62-0000-7000-8000-0000000000a1"
	shells := string(bytes.Join(codexShellsFixture(t, "shalone.rollout.jsonl.gz"), nil)) // other's, its shell left at work
	const out = `{"timestamp":"t","ordinal":90,"type":"turn_context","payload":{"turn_id":"t"}}` + "\n"
	const torn = `{"timestamp":"t","ordinal":91,"type":"token_usage_record","payload":{"note":"ANOTHERS`
	own := strings.ReplaceAll(shells, other, codexThread)
	for _, c := range []struct {
		name, rollout                 string
		unanswered, shell, unread, on bool
	}{
		{"another session's", shells + out + torn, false, false, false, false},
		{"its own sub-agent's", own + out, true, true, false, true},
		{"one that does not say whose", `{"timestamp":"t","ordinal":0,"type":"session_meta","payload":{}}` + "\n" + out, false, false, true, true},
		{"one just begun", `{"timestamp":"t"`, false, false, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := codexBox(t, codexRolloutFixture(t))
			if err := os.WriteFile(p.SessionRecord(), []byte("id "+codexThread+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(p.SessionRecord(), time.Unix(1, 0), time.Unix(1, 0)); err != nil {
				t.Fatal(err)
			}
			at := filepath.Join(filepath.Dir(codexDated(p)), "rollout-2026-11-21T18-34-00-"+sub+".jsonl")
			if err := os.WriteFile(at, []byte(c.rollout), 0o600); err != nil {
				t.Fatal(err)
			}
			script := "sid=" + codexThread + " tid=" + codexThread + " before=0 packed= r=\n" + codexFinish(p) + codexSpawnedPointer(p) + "finish; spawned\n"
			added, said, code := codexShell(t, p.Home, script)
			if code != 0 {
				t.Fatalf("the script exited %d: %s", code, said)
			}
			for what, want := range map[string]bool{unansweredMark: c.unanswered, codexShellsEvent: c.shell, unreadRecordMark: c.unread} {
				if strings.Contains(added, what) != want {
					t.Errorf("the stream holds %s: %v, want %v", what, !want, want)
				}
			}
			if strings.Contains(added, "ANOTHERS") {
				t.Error("the stream holds the other session's text")
			}
			names, err := os.ReadFile(p.CodexSpawnedRecords())
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(names), at) != c.on {
				t.Errorf("the live count is named %q, want the rollout among them: %v", names, c.on)
			}
		})
	}
}

// A BOX'S SHELL JUDGES A DIRECTORY AS THE ENGINE DOES ([boxhome.Homes.Of]), under
// each shell and userland a box may have, for a home reached through a link: by
// its path as spelled and as it lies, at a name's end alone.
//
// Mutations, each red: judge by either path alone; compare by the text alone; take
// a directory beside the home for another box's; answer 0 for one it cannot read.
func TestABoxsShellTellsWhoseADirectoryIsAsTheEngineDoes(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lies, spelled := root+"/data/boxes/h1/home", root+"/srv/h1/home"
	if err = os.MkdirAll(lies, 0o700); err != nil {
		t.Fatal(err)
	}
	link(t, root+"/data/boxes", root+"/srv")
	homes := boxhome.Homes{spelled, lies}
	code := map[boxhome.Whose]string{boxhome.Own: "0", boxhome.Another: "1", boxhome.Unsaid: "2"}
	seen := map[boxhome.Whose]bool{}
	dirs := []string{"", "/", "/tmp", "tmp", root, root + "/data/boxes", root + "/data/boxes/home", root + "/data/boxes/h2/tmp/home"}
	for _, home := range homes {
		dirs = append(dirs, home, home+"/work space", home+"2", home+"/", home+"/../home", strings.Replace(home, "h1/", "h1//", 1),
			strings.Replace(home, "h1", "h10", 1), strings.Replace(home, "h1", "h2", 1)+"/work", strings.Replace(home, "h1", "h2", 1)+"2")
	}
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			for _, dir := range dirs {
				script := homeInsideShell(spelled) + whoseShell(spelled) + "crwhose " + shellword.Quote(dir) + `; printf %s "$?"`
				out, err := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), "-c", script)...).Output() //nolint:gosec // the case's own script
				whose := homes.Of(dir)
				seen[whose] = true
				if err != nil || string(out) != code[whose] {
					t.Errorf("%q answers %q (%v), want %s as the engine reads it", dir, out, err, code[whose])
				}
			}
		})
	}
	if len(seen) != len(code) {
		t.Errorf("the directories show %d of the %d answers", len(seen), len(code))
	}
}

// A GROK RUN IS CHARGED, AND CAPPED BY, THE DAEMON LOGS OF ITS SESSION AND OF ITS
// BOX'S HOME: where another box's home leads to the same ~/.grok, a log is the
// run's by its session, or by the directory its Grok started in, its own shell's
// among them; another box's is not; and one that shows a request and says neither
// leaves the spend short and is named beside the count, never in it. Only
// Grok's own line above the first answer says it. In a ~/.grok in the home every
// log is the run's, whatever it names.
//
// Mutations, each red: charge every log; judge by the session alone, or by the
// directory alone; leave an unsaid one out; read past the first answer; take the
// first of two lines, or one in another form; judge a log that gained nothing, or
// shows no request; judge one in the home.
func TestAGrokRunIsChargedTheDaemonLogsOfItsHome(t *testing.T) {
	t.Parallel()
	main, other := grokFixture(t, "resumed-subagent.daemon-log.txt"), string(grokFixture(t, "capture-retried.daemon-log.txt"))
	_, rest, _ := strings.Cut(string(main), `"conversationId":"`)
	session, _, _ := strings.Cut(rest, `"`)
	const from = "[mcp user] serving /home/user" + grokServingEnd + "\n"
	answer := strings.Index(other, grokUsagePrefix)
	turn := strings.Index(other, grokTurnPrefix)
	if session == "" || strings.Count(other, from) != 1 || answer < turn || turn < strings.Index(other, from) {
		t.Fatal("the fixtures are not the logs this test takes them for")
	}
	answered := answer + strings.IndexByte(other[answer:], '\n') + 1
	serving := func(dir string) string { return "[mcp x] serving " + dir + grokServingEnd + "\n" }
	with := func(lines string) string { return strings.Replace(other, from, lines, 1) }
	for name, c := range map[string]struct {
		launch, log     func(home, others string) string
		charged, unread bool // with the directory shared
	}{
		"one its shell started": {log: func(home, _ string) string { return with(serving(home + "/workspace/repo")) }, charged: true},
		"another box's":         {log: func(_, others string) string { return with(serving(others)) }},
		"another box's, begun before the launch": {
			launch: func(_, others string) string { return with(serving(others))[:turn] },
			log:    func(_, others string) string { return with(serving(others)) }},
		"another box's, this home named below its first answer": {log: func(home, others string) string {
			return strings.Replace(with(serving(others)), other[answer:answered], other[answer:answered]+serving(home), 1)
		}},
		"one started elsewhere":     {log: func(_, _ string) string { return with(serving("/tmp")) }, unread: true},
		"a home whose name goes on": {log: func(home, _ string) string { return with(serving(home + "2")) }, unread: true},
		"no such line":              {log: func(_, _ string) string { return with("") }, unread: true},
		"two that differ":           {log: func(home, _ string) string { return with(serving(home) + serving("/tmp")) }, unread: true},
		"one in another form":       {log: func(home, _ string) string { return with("[mcp x] serving " + home + " now\n") }, unread: true},
		"this home and one in another form": {log: func(home, _ string) string { return with(serving(home) + "[mcp x] serving " + home + "\n") },
			unread: true},
		"this home named below its first answer alone": {log: func(home, _ string) string {
			return strings.Replace(with(""), other[answer:answered], other[answer:answered]+serving(home), 1)
		}, unread: true},
		"elsewhere, nothing asked yet": {log: func(_, _ string) string { return with(serving("/tmp"))[:turn] }},
		"elsewhere, nothing since the launch": {
			launch: func(_, _ string) string { return with(serving("/tmp")) },
			log:    func(_, _ string) string { return with(serving("/tmp")) }},
	} {
		for _, shared := range []bool{true, false} {
			t.Run(name+map[bool]string{true: "/shared", false: "/in the home"}[shared], func(t *testing.T) {
				t.Parallel()
				boxes := siblingBoxes(t, shared)
				p := PathsFor(boxes[0])
				launch, before := map[string][]byte{}, ""
				if c.launch != nil {
					before = c.launch(p.Home, PathsFor(boxes[1]).Home)
					launch["daemon-2-bb.log"] = []byte(before)
				}
				log := c.log(p.Home, PathsFor(boxes[1]).Home)
				added := grokDaemonRunIn(t, p, session, launch, map[string][]byte{"daemon-1-aa.log": main, "daemon-2-bb.log": []byte(log)})
				requests, steps, unread := 4, 3, shared && c.unread
				if !shared || c.charged {
					requests += strings.Count(log, grokUsagePrefix) - strings.Count(before, grokUsagePrefix)
					steps += strings.Count(log, grokStepPrefix) - strings.Count(before, grokStepPrefix)
				}
				if got := bytes.Contains(added, []byte(unreadRecordMark)); got != unread {
					t.Errorf("the stream says a record unread: %v, want %v", got, unread)
				}
				charged := bytes.ReplaceAll(added, []byte("\n"+unreadRecordMark), nil)
				if _, got := grokDaemonCharged(t, grokStream, charged); got != requests {
					t.Errorf("the run is charged %d requests, want %d", got, requests)
				}
				n, _, err := (Grok{}).storeRequests(t.Context(), boxes[0], p)
				var names []string
				if unread {
					names = []string{"daemon-2-bb.log"}
				}
				if n.requests != steps || n.unplaced != len(names) || !slices.Equal(n.names, names) || err != nil {
					t.Errorf("the cap's count read %+v (%v), want %d steps and %q beside them", n, err, steps, names)
				}
			})
		}
	}
}

// A PERSON'S OWN GROK BESIDE A CAPPED RUN FAILS NO RUN WITHIN ITS CAP: a daemon
// log that does not say whose it is, one of a Grok with no MCP server among them,
// leaves the cap judged by the steps known to be the run's, live and at its
// collection alike, its spend short, its turn count said unknown and the log
// named. A log or the launch's sizes that cannot be read still fail the run, as
// do logs none of which is known to be its own.
//
// Mutations, each red: fail a run on any unplaced log; judge none by its known
// steps; leave a log's name out of the note, or of the failure; take no known
// step as none made; judge a run whose logs were not read by its stream's
// requests.
func TestAPersonsGrokBesideACappedRunFailsNoRunWithinItsCap(t *testing.T) {
	t.Parallel()
	main, other := grokFixture(t, "resumed-subagent.daemon-log.txt"), string(grokFixture(t, "capture-retried.daemon-log.txt"))
	_, rest, _ := strings.Cut(string(main), `"conversationId":"`)
	session, _, _ := strings.Cut(rest, `"`)
	const from = "[mcp user] serving /home/user" + grokServingEnd + "\n"
	theirs := []byte(strings.Replace(other, from, "[mcp user] serving /home/someone/project"+grokServingEnd+"\n", 1))
	noServer := []byte(strings.Replace(other, from, "", 1))
	if session == "" || bytes.Equal(theirs, noServer) || strings.Count(other, from) != 1 {
		t.Fatal("the fixtures are not the logs this test takes them for")
	}
	const own, beside, steps = "daemon-1-aa.log", "daemon-2-bb.log", 3
	unreadable := func(path string) {
		if err := errors.Join(os.Remove(path), os.Mkdir(path, 0o700)); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		logs     map[string][]byte
		turnCap  int
		after    func(p Paths)
		named    string // in the transcript, none where the count is known or there is no cap
		past     bool
		uncounts string // what the run's record says instead of its steps, none where it counts them
	}{
		"within its cap":              {logs: map[string][]byte{own: main, beside: theirs}, turnCap: steps, named: beside},
		"within its cap, no server":   {logs: map[string][]byte{own: main, beside: noServer}, turnCap: steps, named: beside},
		"past its cap by its own":     {logs: map[string][]byte{own: main, beside: theirs}, turnCap: steps - 1, named: beside, past: true},
		"no cap":                      {logs: map[string][]byte{own: main, beside: theirs}},
		"more of them than are named": {logs: map[string][]byte{own: main, beside: theirs, "daemon-3 s.log": theirs, "daemon-4-dd.log": noServer, "daemon-5-ee.log": theirs}, turnCap: steps, named: beside + ", daemon-3?s.log, daemon-4-dd.log and 1 more"},
		"its own log unreadable":      {logs: map[string][]byte{own: main, beside: theirs}, turnCap: steps, after: func(p Paths) { unreadable(filepath.Join(p.GrokDaemonLogs(), own)) }, uncounts: "could not be read where the run left it (" + own + ")"},
		"the launch's sizes gone bad": {logs: map[string][]byte{own: main}, turnCap: steps, after: func(p Paths) { unreadable(p.GrokDaemonStart()) }, uncounts: "could not be read where the run left it, so"},
		"none known to be the run's":  {logs: map[string][]byte{beside: theirs}, turnCap: steps, uncounts: "shows no step known to be its own (" + beside + " may be another Grok's)"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := siblingBoxes(t, true)[0]
			p := PathsFor(box)
			added := grokDaemonRunIn(t, p, session, nil, c.logs)
			for path, body := range map[string]string{Grok{}.Output(p).Stdout: grokStream + string(added),
				p.Findings(): "Outcome: succeeded", p.ExitCode(): "0"} {
				if err := box.WriteFile(t.Context(), path, []byte(body)); err != nil {
					t.Fatal(err)
				}
			}
			if c.after != nil {
				c.after(p)
			}
			runner, handle := New(Grok{}), sandbox.RunHandle{TurnCap: c.turnCap}
			live, err := Watch(runner, runner.Count(handle)).Read(t.Context(), box)
			if (err != nil) != (c.uncounts != "") || live.PastCap(c.turnCap) != c.past {
				t.Errorf("the live count read %+v (%v), past the cap: %v; want it past: %v, unknown: %q", live, err,
					live.PastCap(c.turnCap), c.past, c.uncounts)
			}
			res, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatal(err)
			}
			if res.Success != (!c.past && c.uncounts == "") || res.TurnCapExceeded != c.past ||
				strings.Contains(res.Error, "its steps were not counted") != (c.uncounts != "") || !strings.Contains(res.Error, c.uncounts) {
				t.Errorf("collected success %v, exceeded %v (%q); want past its cap: %v, its cap not held for: %q",
					res.Success, res.TurnCapExceeded, res.Error, c.past, c.uncounts)
			}
			said := strings.Contains(res.Transcript, "this run's turn count is unknown")
			if said != (c.named != "") || !strings.Contains(res.Transcript, c.named) {
				t.Errorf("the transcript says %q, want the count said unknown and %q named", res.Transcript, c.named)
			}
			if !slices.Contains(res.Withheld, sandbox.Withholding{Piece: sandbox.WithheldRequestRecord, Reason: sandbox.WithheldRefused}) ||
				len(c.logs) > 1 && res.SpendGapWhy != types.SpendWhyRecordRefused {
				t.Errorf("withheld %v, spend marked %q (%q); want the record named and the spend short", res.Withheld,
					res.SpendGap, res.SpendGapWhy)
			}
		})
	}
}

// EVERY RECORDED GROK LOG NAMES WHERE ITS GROK STARTED as [grokWhoseLog] reads it,
// so one of a new release that words the line otherwise goes red.
//
// Mutation: change a word around the directory, and every recording goes red.
func TestEveryRecordedGrokLogNamesWhereItsGrokStarted(t *testing.T) {
	t.Parallel()
	logs, err := filepath.Glob(filepath.Join("testdata", "grok", "*", "*.daemon-log.txt"))
	if err != nil || len(logs) == 0 {
		t.Fatalf("no recorded log was found (%v)", err)
	}
	for _, log := range logs {
		out := string(runSh(t, "awk -v own=none "+shellword.Quote(grokWhoseLog())+" "+shellword.Quote(log)))
		if out != "1/home/user\n" && out != "1/home/user/work\n" {
			t.Errorf("%s reads %q, want a request asked and the directory its recording ran in", log, out)
		}
	}
}
