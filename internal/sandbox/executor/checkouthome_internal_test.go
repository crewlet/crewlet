package executor

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// A CHECKOUT SPEC REACHES THE HELPER IN THE SHAPE IT READS: Codex's slot of
// names and its skill directories are the lists they always were, byte for
// byte; Claude Code's rules a tree slot after its names, naming its form, and
// a recursive skill directory, the objects internal/notehelper's
// instructionSlot and skillDirSlot read; Kimi Code's names an object with
// skipBlank, its firing bound, and its listing rule with ~/.agents/skills.
//
// Mutation: write a slot of names or a plain skill directory as an object,
// drop the tree's form or scope, the directory's recursive, or Kimi's
// skipBlank or firing bound, and a case goes red.
func TestACheckoutSpecReachesTheHelperInTheShapeItReads(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name             string
		spec             checkoutSpec
		instructions, sd string
		firing           *int
	}{
		{"codex", codexCheckouts(1), `[["AGENTS.override.md","AGENTS.md"]]`, `[".codex/skills",".agents/skills"]`, nil},
		{"claude", claudeCheckouts, `[["CLAUDE.md"],[".claude/CLAUDE.md"],["CLAUDE.local.md"],` +
			`{"tree":".claude/rules","suffix":".md","form":"claude","scoped":{"keys":["paths"],"whole":["**"]}}]`,
			`[".claude/skills"]`, nil},
		{"a recursive directory", checkoutSpec{Instructions: []checkoutSlot{{Names: []string{"AGENTS.md"}}},
			SkillDirs: []checkoutSkillDir{{Dir: ".pi/skills", Recursive: true}, {Dir: ".agents/skills"}}},
			`[["AGENTS.md"]]`, `[{"dir":".pi/skills","recursive":true},".agents/skills"]`, nil},
		{"kimi", kimiCheckouts(Paths{Home: "/home/u"}), `[[".kimi-code/AGENTS.md"],{"names":["AGENTS.md","agents.md"],"skipBlank":true}]`,
			`[{"dir":".kimi-code/skills","recursive":true},{"dir":".agents/skills","recursive":true}]`, &kimiFiringLimit},
	}
	for _, c := range cases {
		var launch struct {
			Instructions json.RawMessage `json:"instructions"`
			SkillDirs    json.RawMessage `json:"skillDirs"`
			FiringLimit  *int            `json:"firingLimit"`
			Workdir      string          `json:"workdir"`
		}
		if err := json.Unmarshal(checkoutHome{}.launchConfig(Paths{Home: "/home/u"}, c.spec, nil), &launch); err != nil {
			t.Fatal(err)
		}
		if launch.Workdir != "/home/u/workspace" {
			t.Errorf("%s: the launch config searches %q, want the workspace every clone goes into", c.name, launch.Workdir)
		}
		if got := string(launch.Instructions); got != c.instructions {
			t.Errorf("%s: the launch config's instructions are %s, want %s", c.name, got, c.instructions)
		}
		if got := string(launch.SkillDirs); got != c.sd {
			t.Errorf("%s: the launch config's skill directories are %s, want %s", c.name, got, c.sd)
		}
		if (launch.FiringLimit == nil) != (c.firing == nil) || (c.firing != nil && *launch.FiringLimit != *c.firing) {
			t.Errorf("%s: the launch config's firingLimit is %v, want %v", c.name, launch.FiringLimit, c.firing)
		}
	}
	var kimi struct {
		ListedAs   string          `json:"listedAs"`
		HomeSkills json.RawMessage `json:"homeSkills"`
	}
	if err := json.Unmarshal(checkoutHome{}.launchConfig(Paths{Home: "/home/u"}, kimiCheckouts(Paths{Home: "/home/u"}), nil), &kimi); err != nil {
		t.Fatal(err)
	}
	if want := `[{"dir":"/home/u/.agents/skills","recursive":true,"every":true,"depth":8},` +
		`{"dir":"/home/u/.agents/skills","commands":true}]`; kimi.ListedAs != "kimi" || string(kimi.HomeSkills) != want {
		t.Errorf("kimi: the launch config lists as %q with home skills %s, want kimi and %s", kimi.ListedAs, kimi.HomeSkills, want)
	}
}

// piHomeFiles is Pi 1.6.0's home instruction file, the first of these that
// exists in its agent directory (measured, rows hd1-hd5).
var piHomeFiles = []string{"AGENTS.override.md", "AGENTS.md", "AGENTS.MD", "CLAUDE.md", "CLAUDE.MD"}

// candidateHome is a checkoutHome under a box home whose instruction file is
// the first of names in agent, with the engine's note helper for this machine
// and Codex's spec, its working directory holding one checkout, repo.
func candidateHome(t *testing.T, names []string) (h checkoutHome, agent, work string) {
	t.Helper()
	home := t.TempDir()
	agent, work = filepath.Join(home, "agent"), filepath.Join(home, "workspace")
	finishedClone(t, filepath.Join(work, "repo", ".git"))
	if err := os.WriteFile(filepath.Join(work, "repo", "AGENTS.md"), []byte("REPO\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatal(err)
	}
	h = checkoutHome{state: home + "/state", helper: home + "/helper", launch: home + "/launch.json",
		held: home + "/held", sections: home + "/sections", skills: home + "/skills", copied: home + "/copied"}
	for _, name := range names {
		h.agents = append(h.agents, filepath.Join(agent, name))
	}
	bin, err := noteHelperBinary(linuxBuild(runtime.GOARCH))
	if err != nil {
		t.Fatal(err)
	}
	writeHostProgram(t, h.helper, bin, 0o600)
	if err = os.WriteFile(h.launch, h.launchConfig(Paths{Home: home}, codexCheckouts(codexProjectDocMaxBytes), nil), 0o600); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(work)
	if err != nil {
		t.Fatal(err)
	}
	return h, agent, real
}

// runShell runs script in dir, failing the case where it fails.
func runShell(t *testing.T, dir, script string) {
	t.Helper()
	for _, tool := range codexRepoTools {
		prereqtest.OnPath(t, tool, "the case runs the box's script", "install "+tool)
	}
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	cmd := exec.Command(sh, "-c", "cd "+shellword.Quote(dir)+" || exit 1\n"+script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the script failed: %v\n%s", err, out)
	}
}

// homeTree is every file in dir, by name, with its text.
func homeTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, e := range entries {
		// A SHARED HOLD'S RECORDS stand beside a held file while it is held
		// ([heldShared]); none outlives its put-back (sharedLeft).
		if !strings.Contains(e.Name(), heldShared) {
			files[e.Name()] = readHome(t, filepath.Join(dir, e.Name()))
		}
	}
	return files
}

// THE CHECKOUTS' SECTIONS GO INTO THE HOME FILE THE HARNESS READS, the first
// of its candidates that exists, else the first, each row a measured case of
// Pi 1.6.0's agent directory (hd1-hd5, exact names); every other candidate is
// untouched, and the put-back leaves the home as it was: the held file's own
// text back, or the file the run made removed. A run killed before its
// put-back is put back by the next run's gate, which then holds the home's
// own again, never the killed run's.
//
// Mutation: always write the first candidate, choose by any case, put back a
// fixed candidate, or keep a made file, and a row goes red.
func TestTheSectionsGoIntoTheHomeFileTheHarnessReads(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, into string
		home       map[string]string
	}{
		{"hd1 the override over AGENTS.md", "AGENTS.override.md",
			map[string]string{"AGENTS.override.md": "OVERRIDE\n", "AGENTS.md": "AGENTS\n"}},
		{"hd2 AGENTS.md over CLAUDE.md", "AGENTS.md", map[string]string{"AGENTS.md": "AGENTS\n", "CLAUDE.md": "CLAUDE\n"}},
		{"hd3 CLAUDE.md alone", "CLAUDE.md", map[string]string{"CLAUDE.md": "CLAUDE\n"}},
		{"hd4 AGENTS.MD alone", "AGENTS.MD", map[string]string{"AGENTS.MD": "UPPER\n"}},
		{"hd5 no exact name: the first made", "AGENTS.override.md",
			map[string]string{"agents.md": "lower\n", "Claude.md": "mixed\n", "Agents.override.md": "mixed\n"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h, agent, work := candidateHome(t, piHomeFiles)
			for name, body := range c.home {
				if err := os.WriteFile(filepath.Join(agent, name), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			section := "for `repo` with root " + work + "/repo\n\nREPO\n"
			for _, kill := range []bool{false, true} {
				runShell(t, work, h.gate())
				if kill { // the killed run's gate is followed by the next run's
					runShell(t, work, h.gate())
				}
				want := maps.Clone(c.home)
				want[c.into] = section
				if own, ok := c.home[c.into]; ok {
					want[c.into] = own + "\n\n" + section
				}
				if got := homeTree(t, agent); !maps.Equal(got, want) {
					t.Errorf("killed %v: the home holds %q, want %q", kill, got, want)
				}
				runShell(t, work, h.restore()+" && "+h.restore())
				if got := homeTree(t, agent); !maps.Equal(got, c.home) {
					t.Errorf("killed %v: after the put-back the home holds %q, want %q", kill, got, c.home)
				}
				if left, _ := filepath.Glob(filepath.Join(agent, "*"+heldShared+"*")); len(left) != 0 {
					t.Errorf("killed %v: the hold's records are left after the put-back: %q", kill, left)
				}
				for _, held := range []string{h.held, h.held + heldNone, h.held + heldLive} {
					if _, err := os.Lstat(held); err == nil {
						t.Errorf("killed %v: %s is left after the put-back", kill, held)
					}
				}
			}
		})
	}
}

// ONE CANDIDATE NAMES NO HELD FILE: Codex's home file is the only one it
// reads, so its gate and put-back never write or read which candidate is
// held, and its put-back is the file's own, then the removal of a directory
// the gate made for it ([heldMade]), unless the person's own is still held.
//
// Mutation: name the held file of one candidate, or drop the made directory's
// removal, and the script goes red.
func TestOneHomeFileCandidateNamesNoHeldFile(t *testing.T) {
	t.Parallel()
	h := Codex{}.checkoutHome(Paths{Home: "/home/box"})
	if strings.Contains(h.gate()+h.restore(), heldLive) {
		t.Errorf("Codex's gate or put-back names the held file:\n%s\n%s", h.gate(), h.restore())
	}
	live := "/home/box/.codex/AGENTS.md"
	want := "{ " + putBackHome(live, h.held, h.box, sandbox.HomeLeftInstructions) + ` && { [ -n "$crkp" ] || { ` + h.removeMade(shellword.Quote(live)) + "; }; }; }"
	if got := h.putBack(); got != want {
		t.Errorf("Codex's put-back is\n%s\nwant\n%s", got, want)
	}
}

// A HOLD CUT SHORT NEVER REPLACES THE HOME'S FILE: where the gate is killed
// mid-copy of the home's instruction file (a full disk ends it as surely),
// the put-back the clear runs leaves the person's file whole and nothing
// held, for Codex's one candidate and Pi's several alike.
//
// Mutation: copy straight into the held file, or leave the part behind, and
// a row goes red.
func TestAHoldCutShortNeverReplacesTheHomesFile(t *testing.T) {
	t.Parallel()
	for name, names := range map[string][]string{"codex": {"AGENTS.md"}, "pi": piHomeFiles} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, agent, work := candidateHome(t, names)
			const own = "THE PERSON'S OWN INSTRUCTIONS\n"
			if err := os.WriteFile(filepath.Join(agent, "AGENTS.md"), []byte(own), 0o600); err != nil {
				t.Fatal(err)
			}
			// A cp that writes part of the file, then dies with its script.
			bin := t.TempDir()
			cut := "#!/bin/sh\nhead -c 5 \"$1\" > \"$2\"\nkill -KILL \"$PPID\"\n"
			writeHostProgram(t, filepath.Join(bin, "cp"), []byte(cut), 0o700)
			sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
			cmd := exec.Command(sh, "-c", "cd "+shellword.Quote(work)+" || exit 1\n"+h.gate())
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
			if out, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("the gate ran to its end past a cp that killed it:\n%s", out)
			}
			runShell(t, work, h.restore())
			if got := homeTree(t, agent); !maps.Equal(got, map[string]string{"AGENTS.md": own}) {
				t.Errorf("after the put-back the home holds %q, want its own file whole", got)
			}
			for _, held := range []string{h.held, h.held + heldNone, h.held + heldLive, h.held + heldPart} {
				if _, err := os.Lstat(held); err == nil {
					t.Errorf("%s is left after the put-back", held)
				}
			}
		})
	}
}

// A HELD COPY IS PUT BACK ONLY OVER A FILE THE HARNESS READS: the record
// naming which candidate a run held is the run's to write, so one naming any
// other file (here one beside the candidates) is a record lost, said and
// removed, and that file is never written over; for candidates listed in the
// spec (Pi's) and those the run's start resolved from a setting (Qwen Code's).
//
// Mutation: put the held copy back wherever the record names, and a row goes
// red.
func TestAHeldCopyIsPutBackOnlyOverAFileTheHarnessReads(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	for _, from := range []bool{false, true} {
		t.Run(map[bool]string{false: "listed", true: "resolved"}[from], func(t *testing.T) {
			t.Parallel()
			h, agent, work := candidateHome(t, piHomeFiles)
			if from {
				h.agentsFrom = filepath.Join(work, "homes")
				lines := strings.Join(h.agents, "\n") + "\n"
				h.agents = nil
				if err := os.WriteFile(h.agentsFrom, []byte(lines), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			const victim = "NOT AN INSTRUCTION FILE\n"
			other := filepath.Join(agent, "notes.md")
			for file, text := range map[string]string{other: victim, h.held: "HELD\n", h.held + heldLive: other + "\n"} {
				if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out, err := exec.Command(sh, "-c", "cd "+shellword.Quote(work)+" || exit 1\nchl=1; "+h.restore()).CombinedOutput()
			if err != nil {
				t.Fatalf("the put-back failed: %v\n%s", err, out)
			}
			if !strings.Contains(string(out), homeLeftMark+string(sandbox.HomeLeftInstructions)) {
				t.Errorf("the put-back said %q, want the instructions left", out)
			}
			if got, err := os.ReadFile(other); err != nil || string(got) != victim {
				t.Errorf("the file the record named holds %q (%v), want it as it was", got, err)
			}
			if _, err := os.Lstat(h.held + heldLive); err == nil {
				t.Error("the record is left after the put-back")
			}
		})
	}
}

// A RUN IS MARKED ENDED ONLY ONCE ITS FIRINGS LET GO: a firing holds the
// state's lock for all its work, and the end's restore waits on that lock
// before it writes the marker, so what a firing still running at the end
// keeps for the run's end (here a line it appends) is printed by the end's
// next step, never left behind it.
//
// Mutation: write the marker without the lock, and the late line goes
// unprinted.
func TestARunIsMarkedEndedOnlyOnceItsFiringsLetGo(t *testing.T) {
	t.Parallel()
	prereqtest.OnPath(t, "flock", "the run's end waits on the firings' lock with it", "install util-linux")
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	h, _, work := candidateHome(t, []string{"AGENTS.md"})
	if err := os.MkdirAll(h.state, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(h.state, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	var said bytes.Buffer
	cmd := exec.Command(sh, "-c", "cd "+shellword.Quote(work)+" || exit 1\n"+h.ended(h.restore()))
	cmd.Stderr = &said
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ended, waited := false, error(nil)
	giveUp := time.After(10 * time.Second) //fixedwait:liveness
	for !ended && !waitingOnLock(t, h.state) {
		select {
		case waited = <-done:
			ended = true
		case <-giveUp:
			t.Fatal("the end neither waited on the firings' lock nor finished within 10s")
		case <-time.After(20 * time.Millisecond): //fixedwait:liveness
		}
	}
	f, err := os.OpenFile(filepath.Join(h.state, "skipped"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("notehelper: LATE\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	if !ended {
		waited = <-done
	}
	if waited != nil || !strings.Contains(said.String(), "notehelper: LATE") {
		t.Errorf("the end (%v) printed %q, want the line the running firing kept", waited, said.String())
	}
}

// EVERY RUNNER'S SCRIPT SAYS WHAT ITS FIRINGS LEFT OUT LAST, once its restore
// has waited for them ([checkoutHome.ended]): a log printed first misses the
// line of a firing still running at the end, whichever harness runs it.
//
// Mutation: print a runner's log before its restore, and its case goes red.
func TestEveryRunSaysWhatItsFiringsLeftOutOnceTheyEnded(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/home/user"}
	const id, fresh = "01a1ff62-fbda-7aa2-af57-6c0abeb8e50b", "01a1ff62-fbda-7aa2-af57-6c0abeb8e50c"
	for _, h := range Registered() {
		// Antigravity CLI's firings keep no line for the run's end.
		c, ok := h.(checkoutHolder)
		if !ok || h.Name() == AntigravityCLIName {
			continue
		}
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			home := c.checkoutHome(p)
			restore := home.restore()
			if k, keeps := h.(homeKeeper); keeps {
				restore = k.homeRestore(p)
			}
			said, last := home.saySkipped(), restore+"; } || r=1; { "+home.saySkipped()
			req := sandbox.RunRequest{Brief: "x", Model: "m"}
			for of, script := range map[string]string{"fresh": h.Script(req, h.Session(req), p, ""),
				"continued": h.Script(req, Session{ID: id, Continues: true, Fresh: fresh}, p, "")} {
				if n, after := strings.Count(script, said), strings.Count(script, last); n == 0 || n != after {
					t.Errorf("the %s run's script says what its firings left out %d times, %d of them once they "+
						"ended, want every one", of, n, after)
				}
			}
		})
	}
}

// waitingOnLock reports whether a flock(1) on state's lock is running.
func waitingOnLock(t *testing.T, state string) bool {
	t.Helper()
	procs, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range procs {
		raw, err := os.ReadFile(filepath.Join("/proc", p.Name(), "cmdline")) //nolint:gosec // the box's own process table
		if err == nil && bytes.Contains(raw, []byte("flock\x00")) && bytes.Contains(raw, []byte(state+"/lock")) {
			return true
		}
	}
	return false
}

// CODEX'S AND PI'S CHECKOUT FORMS ARE THE ONES THEY WERE, BESIDE HERMES'S
// GATED ONE: their launch configs carry no gate or budget, their gates hold
// the home's instruction file, run checkout-launch on no input and write the
// sections into that file, and their restores put it back; Hermes's carries
// its gate and budget, peeks and asks Hermes before checkout-launch, and
// holds, writes and puts back no home file.
//
// Mutation: write `gated` or `budget` for every harness, run the gate's
// command for one without it, or hold a home file Hermes has none of, and a
// case goes red.
func TestCodexAndPiCheckoutFormsCarryNoGateBesideHermess(t *testing.T) {
	t.Parallel()
	paths := Paths{Home: "/home/u"}
	keys := func(h checkoutHome, spec checkoutSpec) []string {
		var config map[string]any
		if err := json.Unmarshal(h.launchConfig(paths, spec, []string{"repo"}), &config); err != nil {
			t.Fatal(err)
		}
		return slices.Sorted(maps.Keys(config))
	}
	plain := []string{"agents", "copied", "firingLimit", "first", "importInstructions", "instructions", "limit",
		"nestedSkillsOnly", "reserved", "skillDirs", "skillSep", "skills", "staging", "state", "workdir"}
	for name, c := range map[string]struct {
		home  checkoutHome
		spec  checkoutSpec
		gated bool
	}{
		"codex":  {Codex{}.checkoutHome(paths), codexCheckouts(codexProjectDocMaxBytes), false},
		"pi":     {Pi{}.checkoutHome(paths), piCheckouts(), false},
		"hermes": {hermesLaunchHome(paths, "m"), hermesCheckouts(paths), true},
	} {
		want := plain
		if c.gated {
			want = slices.Sorted(slices.Values(append(slices.Clone(plain), "budget", "gated")))
		}
		if name != "pi" { // whose copies are in a directory of the run's own
			want = slices.Sorted(slices.Values(append(slices.Clone(want), "share")))
		}
		if got := keys(c.home, c.spec); !slices.Equal(got, want) {
			t.Errorf("%s: the launch config's keys are %q, want %q", name, got, want)
		}
		gate, restore := c.home.gate(), c.home.restore()
		for what, held := range map[string]bool{
			"the home file held":           c.home.held != "" && strings.Contains(gate, holdHomeAt(`"$ra"`, c.home.held, c.home.box)),
			"the sections written into it": strings.Contains(gate, `> "$ra"`),
			"the home file put back":       c.home.held != "" && strings.Contains(restore, shellword.Quote(c.home.held)),
			"checkout-launch on no input":  strings.Contains(gate, "-adapter checkout-launch -config "+shellword.Quote(c.home.launch)+" < /dev/null"),
		} {
			if held == c.gated {
				t.Errorf("%s: %s: %v", name, what, held)
			}
		}
		if peeks := strings.Contains(gate, "-adapter hermes-peek"); peeks != c.gated {
			t.Errorf("%s: the gate peeks: %v", name, peeks)
		}
	}
}

// unhandedCheckouts names each of hs that is no [checkoutHolder].
func unhandedCheckouts(hs []Harness) []string {
	var out []string
	for _, h := range hs {
		if _, holds := h.(checkoutHolder); !holds {
			out = append(out, h.Name()+" hands no checkout")
		}
	}
	return out
}

// checkoutlessRunner is a runner that hands no checkout, as a new one would.
type checkoutlessRunner struct{ Harness }

func (checkoutlessRunner) Name() string { return "checkoutless" }

// EVERY RUNNER HANDS THE CHECKOUTS BELOW ITS START DIRECTORY: a run loads what
// a person's session of its harness started at a checkout's root would load
// there (docs/concepts/code-sandbox.md, each runner's section: "A run is
// handed its repositories' ..."), through its [checkoutHome], so a runner
// added without one would run with none of its checkouts' instructions or
// skills and no test would notice. Every registered runner is a
// [checkoutHolder]; none is excused.
//
// Mutation: rename one runner's checkoutHome method, or hand the check a
// runner without one, and it goes red.
func TestEveryRunnerHandsItsCheckouts(t *testing.T) {
	t.Parallel()
	for _, problem := range unhandedCheckouts(Registered()) {
		t.Error(problem)
	}
	added := []Harness{Pi{}, checkoutlessRunner{Harness: Pi{}}}
	if got := unhandedCheckouts(added); !slices.Equal(got, []string{"checkoutless hands no checkout"}) {
		t.Errorf("a runner added without a checkout home is reported as %q", got)
	}
}

// checkoutLabel opens each runner's statement of what a checkout's own
// configuration leaves out of a run started above it.
const checkoutLabel = "**What a checkout does not bring**"

// unlabelledSections names each of names whose section of page is not named
// in [runnerSections], is missing, or does not hold [checkoutLabel].
func unlabelledSections(page string, names []string) []string {
	var out []string
	for _, name := range names {
		title, ok := runnerSections[name]
		if !ok {
			out = append(out, name+" names no section")
			continue
		}
		_, section, found := strings.Cut(page, "\n### "+title+"\n")
		if !found {
			out = append(out, name+": no section "+title)
			continue
		}
		for _, next := range []string{"\n## ", "\n### "} {
			if end := strings.Index(section, next); end >= 0 {
				section = section[:end]
			}
		}
		if !strings.Contains(section, checkoutLabel) {
			out = append(out, name+": "+title+" does not say "+checkoutLabel)
		}
	}
	return out
}

// EVERY RUNNER'S SECTION SAYS WHAT A CHECKOUT DOES NOT BRING: a run hands a
// checkout what its harness loads at the checkout's root, and what the harness
// loads only where a session starts (settings, servers, hooks) differs per
// harness, so each runner's section of code-sandbox.md states it under one
// label a reader finds it by.
//
// Mutation: drop the label from one runner's section, or hand the check a
// runner with no section named, and it goes red.
func TestEveryRunnersSectionSaysWhatACheckoutDoesNotBring(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "docs", "concepts", "code-sandbox.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range unlabelledSections(string(raw), Names()) {
		t.Error(problem)
	}
	if got := unlabelledSections(string(raw), []string{"pi", "checkoutless"}); !slices.Equal(got,
		[]string{"checkoutless names no section"}) {
		t.Errorf("a runner added with no section is reported as %q", got)
	}
}
