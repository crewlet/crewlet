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
			SkillDirs: []checkoutSkillDir{{Dir: ".codex/skills", Recursive: true}, {Dir: ".agents/skills"}}},
			`[["AGENTS.md"]]`, `[{"dir":".codex/skills","recursive":true},".agents/skills"]`, nil},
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

// shellCheckoutHome is a checkoutHome under a box home, with the engine's note
// helper for this machine and Codex's spec, its working directory holding one
// checkout, repo.
func shellCheckoutHome(t *testing.T) (h checkoutHome, work string) {
	t.Helper()
	home := t.TempDir()
	work = filepath.Join(home, "workspace")
	finishedClone(t, filepath.Join(work, "repo", ".git"))
	if err := os.WriteFile(filepath.Join(work, "repo", "AGENTS.md"), []byte("REPO\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h = checkoutHome{state: home + "/state", helper: home + "/helper", launch: home + "/launch.json",
		sections: home + "/sections", skills: home + "/skills", copied: home + "/copied"}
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
	return h, real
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
	h, work := shellCheckoutHome(t)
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
			if h.Name() == HermesName {
				restore = hermesPutBack(p) // its settings are tidied later, after the pack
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

// CODEX'S AND OPENCODE'S CHECKOUT FORMS CARRY NO GATE, HERMES'S DOES: their
// launch configs carry no gate or budget and their gates run checkout-launch on
// no input; Hermes's carries both, and peeks and asks Hermes before
// checkout-launch.
//
// Mutation: write `gated` or `budget` for every harness, or run the gate's
// command for one without it, and a case goes red.
func TestCodexsAndOpenCodesCheckoutFormsCarryNoGateBesideHermess(t *testing.T) {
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
		more  []string // the keys beside plain
		gated bool
	}{
		"codex": {Codex{}.checkoutHome(paths), codexCheckouts(codexProjectDocMaxBytes), []string{"share"}, false},
		// Its copies are in a directory of the run's own, so it shares none.
		"opencode": {OpenCode{}.checkoutHome(paths), openCodeCheckouts(paths, nil), []string{"homeSkills", "listedAs"}, false},
		"hermes":   {hermesLaunchHome(paths, "m"), hermesCheckouts(paths), []string{"budget", "gated", "share"}, true},
	} {
		want := slices.Sorted(slices.Values(slices.Concat(plain, c.more)))
		if got := keys(c.home, c.spec); !slices.Equal(got, want) {
			t.Errorf("%s: the launch config's keys are %q, want %q", name, got, want)
		}
		gate := c.home.gate()
		none := strings.Contains(gate, "-adapter checkout-launch -config "+shellword.Quote(c.home.launch)+" < /dev/null")
		if none == c.gated {
			t.Errorf("%s: checkout-launch on no input: %v", name, none)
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
	added := []Harness{Codex{}, checkoutlessRunner{Harness: Codex{}}}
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
	if got := unlabelledSections(string(raw), []string{"codex", "checkoutless"}); !slices.Equal(got,
		[]string{"checkoutless names no section"}) {
		t.Errorf("a runner added with no section is reported as %q", got)
	}
}
