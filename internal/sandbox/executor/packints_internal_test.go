package executor

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/boxscripttest"
)

// EVERY BOX SCRIPT HOLDS ITS NUMBERS IN A SHELL OF 32-BIT INTEGERS: mksh wraps
// at 2³¹. Each operand of the arithmetic and numeric tests of every script a box
// runs (each harness's runs, packs and save among them) is a number the engine
// wrote under 2³¹, a length, a variable a test of its digits holds ([sizePast],
// [sizeBelow], [countHeld]) or the engine's own arithmetic sets, or the seconds
// since a clock reading ([sinceShell]): never a size, line count or line number
// off wc, grep or awk, a number off a file's name, nor the clock, which passes
// 2³¹ on 2038-01-19. No script multiplies; every file holding one is read here.
//
// Mutation: read a line count off wc -l, a line number off grep -n, a
// rotation's number off its name, a release's part or the clock in a deadline
// unheld again, and a script goes red.
func TestEveryBoxScriptHoldsItsNumbersInAShellOf32BitIntegers(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/home/user"}
	const id, fresh = "01a1ff62-fbda-7aa2-af57-6c0abeb8e50b", "01a1ff62-fbda-7aa2-af57-6c0abeb8e50c"
	staged, dest := p.SessionPackStaging("t"), p.SessionPackHeld("t")
	scripts := map[string]string{"OpenCode's context": openCodeContext(p, openCodeTimes{}),
		"Copilot's attempts": copilotJournalAtLaunch() + copilotAttempts(p, "copilot", map[string]string{"app": "https://github.com/acme/app.git"}), "a read of a box's files": boxFilesCommand([]string{"a"}),
		"OpenCode's own capture":           openCodeCapture(p, openCodeTimes{}),
		"where OpenCode compacts":          openCodePointScript(p, p.OpenCodePoint(), "", openCodePointTimes()),
		"what a box's OpenCode brings":     openCodeAskedScript(p, p.OpenCodePoint(), openCodeQuestion{times: openCodeAskedTimes()}),
		"a harness memory listing's files": memoryListEach(memoryListBounds), "a memory clear's listing": memoryNameEach(),
		"a harness memory listing": memoryListCommand("/home/user", p.WorkDir(), p.memoryListing(),
			[]memoryListScope{{dir: "a", stored: "a", enter: true, above: true}}, memoryListEach(memoryListBounds), memoryListBounds),
		"a Stop hook's and a turn's beat's end": holdStops(p),
		"a listing of sub-agents' records":      spawnedListCommand("/home/user/s/", []string{"'agent-a1.jsonl'"}),
		"a first take's files":                  firstTakeCommand("/home/user/r", "/home/user/d"), "a first take's times": firstTakeEach,
		"a store's sizes":                  storeSizesCommand("/home/user/s.sqlite"),
		"other keys' sizes":                diskSizesCommand([]string{"/home/user/a"}),
		"a store put in place":             placeStoreCommand("/home/user/s.sqlite.restoring", "/home/user/s.sqlite", "1 3221225472"),
		"a hash of Hermes's own skills":    hermesSumsCommand(hermesBundledSum, []string{"/home/user/a"}) + "\n" + hermesSumsCommand(hermesHubSum, []string{"/home/user/a"}),
		"a run's changes since its launch": changedAfterCommand("/home/user/r", "/home/user/d"),
		"a checkout home's put-back":       Codex{}.checkoutHome(p).restore(),
		"a hold of a run's skills":         holdRunSkills([]runSkill{{name: "crewlet:a", file: []byte("a")}}, p.MuseSkills(), p.MuseSkillHeld, p),
		"a settings file's put-back":       p.codexSettings().putBack(), "a settings file as launched": launchedStands(p.codexSettings(), p) + "ownhome",
		"a look for dead runs' skills":    dropDeadSkills(p.MuseSkills()),
		"the helper's lock of the copies": copyLockShell(), "the helper's lock of Copilot's config": copilotTrustLock(heldWhileRead),
		"a look for dead runs' extensions": copilotLeasedExtension(p).look(`rm -rf "$1"`),
		"a look for dead runs' plugins":    museLeasedPlugin(p).look(museUnplug(p)),
		"a run's end with its extension":   copilotLeasedExtension(p).release(),
		"a run's end with the copies":      releaseCopies("/home/user/s", "/home/user/r", "box"),
		"a new Codex thread's wait":        codexJoinLoop(p),
		"a run held for Codex's memory":    codexPasses(p, codexMemoryWait{bound: codexMemoryBound, settle: codexMemorySettle, quiet: codexMemoryQuiet})}
	point, err := copilotPointScript(t.Context(), p, sandbox.PointAsk{Model: "m"}, copilotPointWait)
	if err != nil {
		t.Fatal(err)
	}
	scripts["where Copilot compacts"] = point
	servers := map[string]sandbox.MCPServer{"crewlet": {Name: "crewlet", AlwaysLoaded: true}, "github": {Name: "github"}}
	// The release a saver that judges its record's saves on; the others read none.
	savedRelease := map[string]string{OpenCodeName: openCodeRelease(), AntigravityCLIName: agyFloor()}
	for _, h := range Registered() {
		req := sandbox.RunRequest{Brief: "x", Model: "m", MCPServers: servers, Limits: sandbox.Limits{MaxTurns: 3}}
		scripts[h.Name()+"'s fresh run"] = h.Script(req, h.Session(req), p, "")
		req.Resume = id
		continued := Session{ID: id, Continues: true, Fresh: fresh, Replaces: true}
		if g, ok := h.(inPlaceGate); ok { // a writer the rule reads, or its script compares nothing
			continued = continued.by(g.releases().floor)
		}
		scripts[h.Name()+"'s continued run"] = h.Script(req, continued, p, "")
		c, ok := h.(interface {
			carrier
			saver
		})
		if !ok {
			continue
		}
		save, err := c.PackSave(p, sessionRecord{id: id, release: savedRelease[h.Name()]}, staged, dest)
		if err != nil {
			t.Fatalf("%s: %v", h.Name(), err)
		}
		scripts[h.Name()+"'s pack"] = c.Pack(p, id, staged, dest, false)
		scripts[h.Name()+"'s pack beside a working harness"] = c.Pack(p, id, staged, dest, true)
		scripts[h.Name()+"'s save"] = save
	}
	asking, asks := claudeHeldRequest(), ClaudeCode{}
	scripts["Claude Code's fresh run that asks"] = asks.Script(asking, asks.Session(asking), p, "")
	asking.Resume = id
	scripts["Claude Code's continued run that asks"] = asks.Script(asking, Session{ID: id, Continues: true, Fresh: fresh, Replaces: true}, p, "")
	asking.Resume = ""
	scripts["a Hermes Agent run that asks"] = Hermes{}.Script(asking, Hermes{}.Session(asking), p, "")
	asking.AutoMode = &sandbox.AutoMode{}
	scripts["Claude Code's run in auto mode"] = asks.Script(asking, asks.Session(asking), p, "")
	if scripts["the hook of a run in auto mode"], err = claudeReviewScript(p); err != nil {
		t.Fatal(err)
	}
	for _, which := range slices.Sorted(maps.Keys(scripts)) {
		for _, unheld := range boxscripttest.Unheld(scripts[which]) {
			t.Errorf("%s %s", which, unheld)
		}
	}
	// The files whose scripts the case reads: a new one whose scripts read a
	// number joins them, its scripts above.
	read := map[string]bool{"antigravityover.go": true, "boxread.go": true, "carry.go": true, "chatcarry.go": true, "checkoutcopies.go": true, "checkouthome.go": true,
		"chattrim.go": true, "claudeauto.go": true, "claudecode.go": true, "claudehold.go": true, "claudememoryselected.go": true, "claudeguard.go": true, "codex.go": true, "codexcarry.go": true, "codexhooks.go": true, "codexpasses.go": true, "codexsubagents.go": true,
		"codexguard.go": true, "copilot.go": true, "copilotpoint.go": true, "copilotrepo.go": true, "end.go": true,
		"grok.go": true, "grokside.go": true, "harnesscarry.go": true, "hermes.go": true, "hermeshold.go": true, "hermeswait.go": true, "homehold.go": true, "homesettle.go": true, "hookhold.go": true,
		"hermesrepo.go": true, "kimi.go": true,
		"kimicarry.go": true, "launchedhome.go": true, "lease.go": true, "memoryalso.go": true, "memorystores.go": true, "muse.go": true, "museheldopen.go": true, "musetrim.go": true, "opencode.go": true, "opencodeasked.go": true, "opencodedata.go": true, "opencodeended.go": true, "opencodepass.go": true, "opencodeplugins.go": true, "opencodepoint.go": true,
		"pi.go": true, "planshed.go": true, "qwen.go": true, "qwenrecall.go": true, "qwenusage.go": true, "releaserule.go": true, "runskills.go": true, "spawned.go": true, "threadscount.go": true, "trim.go": true,
		"trimwhole.go": true}
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	numeric := regexp.MustCompile(`\$\(\(| -(gt|ge|lt|le|eq|ne) |\bwc -[cl]\b`)
	for _, f := range files {
		name := f.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if numeric.Match(src) && !read[name] {
			t.Errorf("%s holds a script reading a number this case does not read", name)
		}
	}
}

// A SIZE OF ANY DIGITS IS HELD TO ITS BOUND: [sizePast], [sizeWithin] and
// [sizeBelow] read a count of more digits than the bound's as past it without
// comparing it, so a size past 2³¹ that mksh would wrap into the bound (2³² +
// 5), and one past a 64-bit shell's integers (10²⁰, which dash refuses to
// compare), are past; and a count that is empty or no number is neither.
//
// Mutation: compare the count without its digits first, and 10²⁰ reads as
// within the bound.
func TestASizeOfAnyDigitsIsHeldToItsBound(t *testing.T) {
	t.Parallel()
	bound := trimAt().plain
	b := strconv.FormatInt(bound, 10)
	for _, tc := range []struct {
		n            string
		past, within bool
	}{
		{"0", false, true}, {b, false, true}, {strconv.FormatInt(bound+1, 10), true, false},
		{"2147483649", true, false}, {"4294967301", true, false}, {"500000000000000000", true, false},
		{"100000000000000000000", true, false}, {"", false, false}, {"12a", false, false},
	} {
		script := `n=` + tc.n + `; if ` + sizePast("n", bound) + ` 2> /dev/null; then echo past; fi; if ` +
			sizeWithin("n", bound) + ` 2> /dev/null; then echo within; fi`
		out, errText, code := codexShell(t, t.TempDir(), script)
		var want []string
		if tc.past {
			want = append(want, "past")
		}
		if tc.within {
			want = append(want, "within")
		}
		if got := strings.Fields(out); code != 0 || strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%q held to %d: the box says %q (%d, %s), want %q", tc.n, bound, got, code, errText, want)
		}
	}
	for _, tc := range []struct {
		a, b  string
		below bool
	}{
		{"5", "7", true}, {"7", "5", false}, {"7", "7", false}, {b, "4294967301", true},
		{"4294967301", b, false}, {"100000000000000000000", "5", false}, {"5", "100000000000000000000", true},
		{"4294967301", "4294967302", false}, {"", "5", false}, {"5", "", false},
	} {
		script := `a=` + tc.a + ` c=` + tc.b + `; if ` + sizeBelow("a", "c") + ` 2> /dev/null; then echo below; fi`
		out, errText, code := codexShell(t, t.TempDir(), script)
		if got := strings.TrimSpace(out) == "below"; code != 0 || got != tc.below {
			t.Errorf("%q below %q: the box says %q (%d, %s), want %v", tc.a, tc.b, out, code, errText, tc.below)
		}
	}
}

// A PACK BESIDE A WORKING HARNESS SUMS NO SIZE PAST ITS BOUND: each file's
// size is added only where it has no more digits than the scrub's bound and
// the sum is still within it ([claudeHeldTar]), so a size a 64-bit shell's sum
// would wrap under the bound (2⁶³ − 1 after a byte) is refused as past it, as
// one that brings the sum to the bound is not.
//
// Mutation: add each size unguarded, and the wrapped sum is packed.
func TestAPackBesideAWorkingHarnessSumsNoSizePastItsBound(t *testing.T) {
	t.Parallel()
	wc, err := exec.LookPath("wc")
	if err != nil {
		t.Fatalf("the case runs the box's wc: %v", err)
	}
	for _, tc := range []struct {
		size string
		past bool
	}{
		{"9223372036854775807", true},
		{strconv.FormatInt(heldPlainMax-1, 10), false},
	} {
		dir := t.TempDir()
		cfg, staged, bin := filepath.Join(dir, "cfg"), filepath.Join(dir, "staged"), filepath.Join(dir, "bin")
		for _, d := range []string{cfg, staged, bin} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for _, f := range []string{"a.jsonl", "b.jsonl"} {
			if err := os.WriteFile(filepath.Join(cfg, f), []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// The box's wc, as find runs it on the files: a byte for the first it
		// lists, then tc.size.
		fake := "#!/bin/sh\nif [ \"$1\" = -c ] && [ $# -gt 1 ]; then shift; n=1; for f; do echo \"$n $f\"; " +
			"n=" + tc.size + "; done; exit 0; fi\nexec " + wc + " \"$@\"\n"
		writeHostProgram(t, filepath.Join(bin, "wc"), []byte(fake), 0o755)
		script := `PATH=` + bin + `:$PATH; export PATH; set -- a.jsonl b.jsonl; ` + claudeHeldTar(cfg, staged)
		_, errText, _ := codexShell(t, dir, script)
		said, _ := os.ReadFile(filepath.Join(staged, "error"))
		refused := strings.Contains(string(said), "a kept session's scrub reads, so it would be refused once packed")
		if refused != tc.past {
			t.Errorf("a byte, then %s bytes: refused as past the bound %v, want %v (%q, %s)", tc.size, refused,
				tc.past, said, errText)
		}
	}
}

// A STORE PAST 2³¹ BYTES IS MEASURED AS IT IS, in every shell a box may run: a
// store's log can grow so far before its take bounds it. Mutation: add the size
// up in the shell, and a 32-bit one wraps it.
func TestAStorePast31BitsIsMeasuredAsItIs(t *testing.T) {
	t.Parallel()
	at := filepath.Join(t.TempDir(), "state.sqlite")
	const size = 3 << 30
	f, err := os.Create(at)
	if err != nil {
		t.Fatal(err)
	}
	if err = errors.Join(f.Truncate(size), f.Close()); err != nil { // a hole, which takes no disk
		t.Fatal(err)
	}
	out, errText, code := codexShell(t, t.TempDir(), storeSizesCommand(at))
	if got, want := strings.Fields(out), []string{strconv.Itoa(size), "0", "0"}; code != 0 || !slices.Equal(got, want) {
		t.Errorf("the box says %v (%d, %s), want %v", got, code, errText, want)
	}
}

// A DIRECTORY OF ANOTHER KEY IS SIZED BY WHAT THE BOX'S DU PRINTS, past a
// 32-bit shell's integers too, and is not sized where du is missing, fails or
// prints no number: a size only tells a person what was left out. Mutations,
// each red: compute the bytes in the shell; read a name's second line as the
// next directory's size; take a figure that is no number, or is past an int64.
func TestADirectoryIsSizedByWhatTheBoxsDuPrints(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		du   string
		want []int64
	}{
		"measured":         {`printf '12\t%s\n' "$2"`, []int64{12 << 10, 12 << 10}},
		"past 31 bits":     {`printf '3221225472\t%s\n' "$2"`, []int64{3221225472 << 10, 3221225472 << 10}},
		"past an int64":    {`printf '9223372036854775807\t%s\n' "$2"`, []int64{0, 0}},
		"no number":        {`echo du: no such directory`, []int64{0, 0}},
		"failing silently": {`exit 1`, []int64{0, 0}},
		"missing":          {"", []int64{0, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bin := t.TempDir()
			if tc.du != "" {
				writeHostProgram(t, filepath.Join(bin, "du"), []byte("#!/bin/sh\n"+tc.du+"\n"), 0o700)
			}
			_, box, _ := memoryBox(t)
			got := diskSizes(t.Context(), duOnly{Sandbox: box, bin: bin}, "/h", []string{"p/a\nb", "p/c"})
			if !slices.Equal(got, tc.want) {
				t.Errorf("two directories are sized %v, want %v", got, tc.want)
			}
		})
	}
}

// duOnly is a box whose PATH holds bin alone, the shell's own words aside.
type duOnly struct {
	sandbox.Sandbox
	bin string
}

func (b duOnly) Exec(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return b.Sandbox.Exec(ctx, "PATH="+b.bin+"; export PATH; "+cmd, opts)
}
