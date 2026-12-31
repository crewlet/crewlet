package executor

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
	"github.com/crewlet/crewlet/internal/shellword"
)

// WHAT IS SAVED JUST AS A RUN'S END WRITES THE FILE STAYS, by a rename or in place, and what stands there as a link then is
// not written through: the helper's look at the file it opened comes after the script's last. As a launch writes it, it is
// kept beside the file and named, like any save within a launch. A helper stopped as it writes is followed by one more
// look. Where it does nothing, the script writes the file whole itself.
//
// A launch's write gives the file the time it is made at, as every other program's does.
//
// Mutations, each red: write by the path; go on where the helper was stopped.
func TestWhatIsSavedAsTheFileIsWrittenStays(t *testing.T) {
	t.Parallel()
	helper := codexHelper(t)
	for name, c := range map[string]struct {
		does   string // in place of the helper's first settings-put, or before it
		stands string // the file at the end
	}{
		"saved by a rename":            {`sed 's/own = 1/own = 2/' AT > AT.mine; mv -f AT.mine AT`, personsSave},
		"saved in place":               {`x=$(sed 's/own = 1/own = 2/' AT); printf '%s\n' "$x" > AT`, personsSave},
		"saved without the run's part": {`printf 'own = 2\n' > AT.mine; mv -f AT.mine AT`, personsSave},
		"stopped once it is cut":       {`: > AT; kill -9 $$`, personsText},
		"stopped within the text":      {`printf 'own' > AT; kill -9 $$`, personsText},
		"stopped before the time":      {`cat > AT; kill -9 $$`, personsText},
		"does nothing":                 {`exit 15`, personsText},
		"crashed once it is cut":       {`: > AT; exit 2`, personsText},
		"doesn't start":                {`exit 126`, personsText},
		"a link":                       {`rm -f AT; ln -s ROOT/theirs.toml AT`, personsText},
	} {
		for _, at := range []string{"launch", "end"} {
			t.Run(name+"/"+at, func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					h := newCodexHome(t, argv, helper, `case "$*" in *settings-put*) if [ -e ROOT/armed ]; then rm -f ROOT/armed; `+c.does+`; fi;; esac`)
					theirs, armed := h.root+"/theirs.toml", h.root+"/armed"
					putAt(t, theirs, "theirs = 1\n")
					h.do(os.Chmod(theirs, 0o640)) //nolint:gosec // a mode no put-back would give it
					said := ""
					for _, step := range []string{"launch", "end"} {
						if step == at {
							putAt(t, armed, "")
						}
						code, words := h.runs(map[string]string{"launch": h.launch, "end": h.back}[step])
						if said += words; code != 0 && name != "a link" {
							t.Fatalf("the %s exited %d saying %q", step, code, words)
						}
						if info, err := os.Stat(h.live); step == "launch" && err == nil && info.ModTime().Equal(h.recorded) {
							t.Errorf("a launch gave the file the time %v, want that of its write", info.ModTime())
						}
					}
					if _, err := os.Lstat(armed); err == nil {
						t.Fatal("the helper was never asked to write the file")
					}
					info, err := os.Stat(theirs)
					h.do(err)
					if got := readAt(theirs); got != "theirs = 1\n" || info.Mode().Perm() != 0o640 {
						t.Errorf("the file the link leads to reads %q with the mode %o", got, info.Mode().Perm())
					}
					if name == "a link" {
						return
					}
					info, err = os.Lstat(h.live)
					h.do(err)
					if got := strings.TrimRight(readAt(h.live), "\n") + "\n"; got != c.stands && (at == "end" || c.stands != personsSave || !keptAs(h.live, personsSave, said)) {
						t.Errorf("the file reads %q at the end, want %q; said %q", got, c.stands, said)
					}
					if name == "saved in place" && info.Mode().Perm() != 0o644 {
						t.Errorf("the file has the mode %o at the end, want its own", info.Mode().Perm())
					}
				})
			})
		}
	}
}

// personsText is a person's settings file, personsSave what they save over it, and runsServer what a run's launch adds to either.
const (
	personsText = "own = 1\n"
	personsSave = "own = 2\n"
	runsServer  = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.one123456789abcdef.c2VhdA\"\n"
)

// codexHelper is the helper itself, at a path every case of t may run it by.
func codexHelper(t *testing.T) string {
	t.Helper()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	at := t.TempDir() + "/helper"
	writeHostProgram(t, at, helper, 0o700)
	return at
}

// codexHome is a home with the scripts that hold its settings file, write it as a launch does and end the run.
type codexHome struct {
	*placedHome
	hold, launch, back string
	recorded           time.Time // when the text the launch writes was
}

// newCodexHome is a home whose settings file a launch holds and is about to write, which it closes to others first. Before each start of the helper its script runs before, where AT is the file and ROOT the home's root.
func newCodexHome(t *testing.T, argv []string, helper, before string) codexHome {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &placedHome{t: t, argv: argv, root: root, own: personsText, live: root + "/one/config.toml", target: root + "/one/config.toml"}
	putAt(t, h.live, personsText)
	h.do(os.Chmod(h.live, 0o644)) //nolint:gosec // a mode the file is closed from for its write
	program := t.TempDir() + "/helper"
	before = strings.NewReplacer("AT", shellword.Quote(h.live), "ROOT", shellword.Quote(root)).Replace(before)
	writeHostProgram(t, program, []byte("#!/bin/sh\n"+before+"\nexec "+helper+` "$@"`+"\n"), 0o700)
	s, p := h.settingsOf("one", root+"/holds/one/config.toml"), Paths{Home: root + "/one", Box: "one"}
	s.harness, s.helper, s.closes = "codex", program, true
	putAt(t, p.LaunchedSettings(), personsText+runsServer)
	recorded := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	h.do(os.Chtimes(p.LaunchedSettings(), time.Time{}, recorded))
	h.held = s.held
	c := codexHome{h, holdHomeShell(s.live, s.held, s.box, s.settle()), launchedStands(s, p) + "ownhome", s.putBack(), recorded}
	h.runsWhole(c.hold)
	return c
}

// A WRITE STOPPED MORE THAN ONCE, OR SAVED OVER WHILE IT IS A HALF, LOSES NEITHER TEXT: the person's own stands whole at the end, and a
// save made of a half, or right behind the write, is beside it and named, or in its place where it was made of the whole. One stopped
// each time it is tried fails, its hold and the mark of the write kept, and is whole at the next end.
//
// Mutations, each red: take a half for a save; look at the file anew where the path has another once it is written; take a crash
// or a kill for a helper that did nothing.
func TestAWriteStoppedOverAndOverLosesNoText(t *testing.T) {
	t.Parallel()
	helper := codexHelper(t)
	const half, killed = "printf 'own' > AT; ", "kill -9 $$"
	const ofHalf, ofWhole = `printf 'own\nmine = 1\n' > AT.mine; mv -f AT.mine AT; `, `printf 'own = 2\n' > AT.mine; mv -f AT.mine AT; `
	cut := ": > AT; " + killed
	for name, c := range map[string]struct {
		acts   []string // before the first settings-put, the second and so on
		saved  string   // the save that has to be somewhere, "" for none
		failed bool     // the end fails, the next one's look being the one that finishes it
	}{
		"written, then saved over":                      {[]string{`"$HELPER" "$@"; ` + ofWhole + "exit 17"}, personsSave, false},
		"a half, saved over as it is stopped":           {[]string{half + ofHalf + killed}, "own\nmine = 1\n", false},
		"a half, saved over as it crashes":              {[]string{half + ofHalf + "exit 2"}, "own\nmine = 1\n", false},
		"a half, saved over before the next":            {[]string{half + killed, ofHalf}, "own\nmine = 1\n", false},
		"a half, added to in place before the next":     {[]string{half + killed, `printf '\nmine = 1\n' >> AT; `}, "own\nmine = 1\n", false},
		"saved over, then stopped within the text":      {[]string{`sed 's/own = 1/own = 2/' AT > AT.mine; mv -f AT.mine AT; `, half + killed}, personsSave, false},
		"a half, crashed each time it is tried":         {[]string{half + "exit 2", half + "exit 2", half + "exit 2", half + "exit 2", half + "exit 2"}, "", true},
		"stopped each time it is tried":                 {[]string{cut, cut, cut, cut, cut}, "", true},
		"stopped with nothing done, then once it's cut": {[]string{killed, cut}, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				before := "HELPER=" + helper + `; case "$*" in *settings-put*) if [ -e ROOT/armed ]; then echo >> ROOT/met; case $(($(wc -l < ROOT/met))) in `
				for i, act := range c.acts {
					before += fmt.Sprintf("%d) %s;; ", i+1, strings.TrimSuffix(act, "; "))
				}
				h := newCodexHome(t, argv, helper, before+"esac; fi;; esac")
				h.runsWhole(h.launch)
				putAt(t, h.root+"/armed", "")
				code, said := h.runs(h.back)
				if c.failed != (code != 0) {
					t.Errorf("the end exited %d saying %q, want it failed: %t", code, said, c.failed)
				}
				if met := strings.Count(readAt(h.root+"/met"), "\n"); met < len(c.acts) {
					t.Fatalf("the helper was asked to write %d times, want %d at least", met, len(c.acts))
				}
				h.do(os.Remove(h.root + "/armed"))
				if c.failed {
					if _, err := os.Stat(h.live + heldShared + heldGave); err != nil {
						t.Errorf("nothing says that the file may be a half: %v", err)
					}
					said += h.runsWhole(h.back)
				}
				got, texts := readAt(h.live), ""
				for text, at := range h.kept() {
					if texts += text; !strings.Contains(said, at) {
						t.Errorf("%s is kept unsaid: %q", at, said)
					}
				}
				if got != personsText && (got != c.saved || got != personsSave) || !strings.Contains(got+texts, c.saved) {
					t.Errorf("the file reads %q beside %q at the end, want the person's own and %q; said %q", got, texts, c.saved, said)
				}
			})
		})
	}
}

// A SAVE AT ANY MOMENT OF A LAUNCH OR AN END STAYS, WITH ITS MODE, and stops neither: right before each program their scripts start and
// before each start of the helper, by a rename and in place. It is the file at the end, or is beside it and named. So does one within
// the end that finishes a put-back cut short, the hold beside the file gone, and one as a launch makes the path a link again, but for
// the one program that puts the link there.
//
// Mutations, each red: refuse the run where another file is met as it is closed; note the mode of a number asked for a second time; take
// no look where only the run's own copy is left; read what was saved over the link before what it is compared with.
func TestASaveAtAnyMomentOfALaunchOrAnEndStays(t *testing.T) {
	t.Parallel()
	helper := codexHelper(t)
	const first, cutShort, relinks, inPlace = "own = 3\n", "the end of one cut short", "a launch that makes the link", "in place"
	// Each makes a home ready and answers the script the save comes within, and the end after a launch.
	steps := map[string]func(h codexHome) (within, after string){
		"a launch": func(h codexHome) (within, after string) { return h.launch, h.back },
		"an end": func(h codexHome) (within, after string) {
			h.runsWhole(h.launch)
			return h.back, ""
		},
		cutShort: func(h codexHome) (within, after string) {
			h.runsWhole(h.launch)
			putAt(h.t, h.live, "own")
			putAt(h.t, h.held+heldBegun, ":"+inodeOf(h.t, h.live))
			records, err := filepath.Glob(h.live + heldShared + "*")
			h.do(err)
			for _, at := range records {
				h.do(os.RemoveAll(at))
			}
			return h.back, ""
		},
		relinks: func(h codexHome) (within, after string) {
			h.runsWhole(h.back)
			h.do(os.MkdirAll(h.root+"/dotfiles", 0o700))
			h.do(os.Rename(h.live, h.root+"/dotfiles/config.toml"))
			linkTo(h.t, "../dotfiles/config.toml", h.live)
			h.runsWhole(h.hold)
			h.do(os.Remove(h.live))
			putAt(h.t, h.live, first)
			return h.launch, h.back
		},
	}
	for how, c := range map[string]struct {
		save string
		mode os.FileMode
	}{
		"by a rename": {`x=$(sed 's/^own.*/own = 2/' AT); printf '%s\n' "$x" > AT.mine; chmod 640 AT.mine; mv -f AT.mine AT`, 0o640},
		inPlace:       {`x=$(sed 's/^own.*/own = 2/' AT); printf '%s\n' "$x" > AT`, 0o644},
	} {
		for step, ready := range steps {
			t.Run(how+", within "+step, func(t *testing.T) {
				t.Parallel()
				h := newCodexHome(t, []string{"dash"}, helper, "[ ! -e ROOT/count ] || echo >> ROOT/count")
				within, _ := ready(h)
				putAt(t, h.root+"/count", "")
				started := h.programs(within)
				asked := strings.Count(readAt(h.root+"/count"), "\n")
				if len(started) < 20 || asked == 0 {
					t.Fatalf("%s starts %d programs and the helper %d times, too few to be met", step, len(started), asked)
				}
				saves := func(at string, h codexHome, within, after string) {
					code, said := h.runs(within)
					if code != 0 {
						t.Errorf("saved %s, %s exited %d saying %q", at, step, code, said)
						return
					}
					if after != "" {
						said += h.runsWhole(after)
					}
					if _, err := os.Lstat(h.root + "/saved"); err != nil {
						t.Errorf("nothing was saved %s", at)
						return
					}
					info, err := os.Lstat(h.live)
					h.do(err)
					got, linked := readAt(h.live), info.Mode()&os.ModeSymlink != 0
					// What a launch closed the file from is noted beside the hold, and is gone with it.
					closed := step == cutShort && how == inPlace && info.Mode().Perm() == 0o600
					if got == personsSave && (linked || closed || info.Mode().Perm() == c.mode) {
						return
					}
					kept := ""
					for text, path := range h.kept() {
						if strings.Contains(said, path) {
							kept += text
						}
					}
					if got != personsText && got != first || !strings.Contains(kept, personsSave) {
						t.Errorf("saved %s, the file reads %q with the mode %v at the end, beside it and named %q; said %q", at, got, info.Mode(), kept, said)
					}
				}
				from, link, to := 0, -1, len(started)
				if step == relinks {
					// The step alone, from the first program that names the link it makes to the one behind the link's move into place.
					if link = slices.IndexFunc(started, func(p string) bool {
						return strings.HasPrefix(p, "mv -f "+h.live+heldShared+".lockn.") && strings.HasSuffix(p, " "+h.live)
					}); link < 0 {
						t.Fatalf("no program puts the link at %s: %q", h.live, started)
					}
					made := strings.Fields(started[link])[2]
					from, to = slices.IndexFunc(started, func(p string) bool { return strings.Contains(p, made) }), min(link+2, to)
					if link-from < 3 {
						t.Fatalf("the link is made and put there by programs %d to %d, too few to hold a look between: %q", from+1, link+1, started)
					}
				}
				for n := from; n < to; n++ {
					if n == link { // it goes by the path's name: nothing can compare what stands there within that one program
						continue
					}
					h := newCodexHome(t, []string{"dash"}, helper, "")
					within, after := ready(h)
					body := strings.ReplaceAll(c.save, "AT", shellword.Quote(h.live)) + "; : > " + h.root + "/saved"
					saves(fmt.Sprintf("before program %d, %.90s", n+1, strings.ReplaceAll(started[n], h.root, "")), h,
						numberedPrograms(t, homePrograms, t.TempDir(), fmt.Sprintf("[ $_sn = %d ]", n+1), fmt.Sprintf("if [ $n = %d ]; then %s; fi", n+1, body))+within, after)
				}
				for n := range asked {
					h := newCodexHome(t, []string{"dash"}, helper, fmt.Sprintf(
						"if [ -e ROOT/armed ]; then echo >> ROOT/met; if [ $(($(wc -l < ROOT/met))) = %d ]; then %s; : > ROOT/saved; fi; fi", n+1, c.save))
					within, after := ready(h)
					putAt(t, h.root+"/armed", "")
					saves(fmt.Sprintf("before start %d of the helper", n+1), h, within, after)
				}
			})
		}
	}
}

// keptAs is whether a file beside path, which said names, holds text.
func keptAs(path, text, said string) bool {
	kept, _ := filepath.Glob(path + ".crewlet-kept-*")
	for _, at := range kept {
		if strings.Contains(said, " is "+at) && strings.TrimRight(readAt(at), "\n")+"\n" == text {
			return true
		}
	}
	return false
}

// savesWithin has the note helper h starts be the lines' own, but for settings-put and settings-mode, which are the real one's, and
// has save run once behind the first call whose arguments the shell pattern when matches, or behind each. It answers how often it did.
func (h *placedHome) savesWithin(when, save string, each bool) (saved func() int) {
	h.t.Helper()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	h.do(err)
	lines, real, armed := h.t.TempDir()+"/lines", h.t.TempDir()+"/real", h.t.TempDir()+"/armed"
	writeHostProgram(h.t, lines, []byte(linesHelper), 0o700)
	writeHostProgram(h.t, real, helper, 0o700)
	putAt(h.t, armed, "")
	disarm := map[bool]string{false: "rm -f " + armed + "; "}[each] + "echo >> " + armed + ".met; "
	writeHostProgram(h.t, h.root+"/helper", []byte("#!/bin/sh\ncase $2 in settings-put|settings-mode|settings-swap) "+real+" \"$@\";; *) "+lines+" \"$@\";; esac; is=$?\n"+
		"case \"$*\" in "+when+") if [ -e "+armed+" ]; then "+disarm+save+"; fi;; esac\nexit $is\n"), 0o700)
	return func() int { return strings.Count(readAt(armed+".met"), "\n") }
}

// pastItsHold is a home whose path was a link, its run's end killed once the hold beside the file had gone, saved then saved over that
// link, and the shell of the end.
func pastItsHold(t *testing.T, argv []string, saved string) (h *placedHome, back string) {
	t.Helper()
	h, launch, back := launchedHome(t, argv, "a link")
	h.launches(launch)
	killed := ""
	for _, step := range h.steps(back) {
		at := func(path string) bool {
			_, err := os.Lstat(step.tree + strings.TrimPrefix(path, h.root))
			return err == nil
		}
		if killed == "" && at(h.held+heldLed) && at(h.held+heldPlace) && !at(h.target+heldShared+".d") {
			killed = step.tree
		}
	}
	if killed == "" {
		t.Fatal("no kill leaves the place recorded and no hold beside the file")
	}
	h.do(os.RemoveAll(h.root))
	h.do(os.Rename(killed, h.root))
	h.do(os.RemoveAll(h.target + heldShared + ".lock"))
	h.savedOver(h.live, saved)
	return h, back
}

// A HELPER STOPPED AS IT TAKES THE RUN'S PART OUT, OR THAT CRASHES THERE, LEAVES NOTHING BESIDE THE FILE, the script going on: what it
// had put there is the text from before, the run's in it, or the only copy of what somebody saved in that moment, which goes back.
//
// Mutations, each red: don't settle what the stopped one left; take the crash for a word it doesn't know.
func TestAHelperStoppedAsItTakesTheRunsPartOutLeavesNothingBeside(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ late, ends, want string }{
		"nothing saved": {"", "kill -9 $$", "own\nmine\n"}, "saved in that moment": {"echo late >> AT; ", "kill -9 $$", "own\nmine\nlate\n"},
		"nothing saved, crashed": {"", "exit 2", "own\nmine\n"}, "saved in that moment, crashed": {"echo late >> AT; ", "exit 2", "own\nmine\nlate\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h, back := pastItsHold(t, argv, "own\nmine\n"+runsLine)
				h.savesWithin("nothing", ":", true)
				// As the exchange leaves it: the two have changed places, the name saying what each read.
				stopped := strings.NewReplacer("ENDS", c.ends, "LATE", strings.ReplaceAll(c.late, "AT", shellword.Quote(h.live)), "AT", shellword.Quote(h.live)).Replace(
					`case "$2 $5" in "settings-swap -number") if [ ! -e AT.did ]; then : > AT.did; cat > AT.next; ` +
						`was=$(sha256sum < AT | cut -c1-16); put=$(sha256sum < AT.next | cut -c1-16); LATEmv AT AT.crewlet-set-$was-$put-7; mv AT.next AT; ENDS; fi;; esac` + "\n")
				helper := readAt(h.root + "/helper")
				writeHostProgram(t, h.root+"/helper", []byte(strings.Replace(helper, "#!/bin/sh\n", "#!/bin/sh\n"+stopped, 1)), 0o700)
				code, said := h.runs("che=1 chl=1; " + back)
				if _, err := os.Stat(h.live + ".did"); err != nil {
					t.Fatalf("the helper was never stopped: %v; the end exited %d saying %q", err, code, said)
				}
				beside, err := filepath.Glob(h.live + ".crewlet*")
				h.do(err)
				if got := readAt(h.live); code != 0 || got != c.want || len(beside) != 0 {
					t.Errorf("the file reads %q, want %q, and %q is beside it, want nothing; the end exited %d saying %q", got, c.want, beside, code, said)
				}
			})
		})
	}
}

// A HELPER THAT CRASHES EACH TIME IT TAKES THE RUN'S PART OUT HOLDS NOTHING UP: one that crashes as it clears that up too is not
// asked to take it out again. What the person saved is whole in the file, or beside it and named, and the next run's hold, launch
// and end go through.
//
// Mutation, red: take the clearing up for done where it crashed.
func TestAHelperThatCrashesEachTimeHoldsNothingUp(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		before, clears string // what it does right before the exchange, and as it is to clear up
	}{"in every call": {"", "exit 2"}, "in every call, nothing done": {"exit 2; ", "exit 2"}, "behind the exchange alone": {}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h, back := pastItsHold(t, argv, "own\nmine\n"+runsLine)
				h.savesWithin("nothing", ":", true)
				sound := readAt(h.root + "/helper")
				crashes := strings.NewReplacer("BEFORE", c.before, "CLEARS", c.clears, "AT", shellword.Quote(h.live), "CALLS", shellword.Quote(h.root+"/calls")).Replace(
					`case "$2 $5" in "settings-swap -number") echo exchange >> CALLS; BEFOREcat > AT.next; ` +
						`was=$(sha256sum < AT | cut -c1-16); put=$(sha256sum < AT.next | cut -c1-16); mv AT AT.crewlet-set-$was-$put-7; mv AT.next AT; exit 2;; ` +
						`settings-swap*) echo clear >> CALLS; CLEARS;; esac` + "\n")
				writeHostProgram(t, h.root+"/helper", []byte(strings.Replace(sound, "#!/bin/sh\n", "#!/bin/sh\n"+crashes, 1)), 0o700)
				code, said := h.runs("che=1 chl=1; " + back)
				calls := strings.Fields(readAt(h.root + "/calls"))
				tried := 0
				for i, call := range calls {
					if call == "exchange" {
						if tried++; i+1 == len(calls) || calls[i+1] != "clear" {
							t.Errorf("nothing cleared up behind the exchange that crashed: %q", calls)
						}
					}
				}
				if tried != 1 {
					t.Errorf("the exchange was tried %d times, want one: %q", tried, calls)
				}
				theirs := readAt(h.live)
				for text, at := range h.kept() {
					if theirs = text; !strings.Contains(said, at) {
						t.Errorf("%s is kept unsaid: %q", at, said)
					}
				}
				saysSo := c.before != "" && theirs == "own\nmine\n"+runsLine && strings.Contains(said, "may still hold")
				if code != 0 || theirs != "own\nmine\n" && !saysSo {
					t.Errorf("what they saved reads %q, want it whole, and the run's out or said; the end exited %d saying %q", theirs, code, said)
				}
				writeHostProgram(t, h.root+"/helper", []byte(sound), 0o700)
				putAt(t, h.live, "own\nmine\n")
				p := Paths{Home: h.root + "/box", Box: "box"}
				s := h.settingsOf("box", h.held)
				putAt(t, p.LaunchedSettings(), "own\nmine\n"+runsLine)
				for _, step := range []struct{ does, cmd, want string }{
					{"hold", holdHomeShell(h.live, h.held, "box", s.settle()), "own\nmine\n"}, {"launch", launchedStands(s, p) + "ownhome", "own\nmine\n" + runsLine},
					{"end", back, "own\nmine\n"},
				} {
					if code, said := h.runs(step.cmd); code != 0 || strings.ReplaceAll(readAt(h.live), "\n\n", "\n") != step.want {
						t.Fatalf("the next %s exited %d saying %q, the file reading %q, want %q", step.does, code, said, readAt(h.live), step.want)
					}
				}
			})
		})
	}
}

// A FILE SAVED OVER THE LINK ONCE THE HOLD BESIDE ITS FILE HAD GONE, its end killed there, stays where it is, that file there still or
// gone too. It loses what is the run's in it, and nothing somebody saves as that is taken out: it is looked at anew then. One that keeps
// changing stays as it was saved last, or is set aside so and named, and what it may still hold is said.
//
// Mutations, each red: put what was made of the text by the path; look at it once; have the script's own way ask for no text.
func TestWhatIsSavedAsTheRunsPartIsTakenOutStays(t *testing.T) {
	t.Parallel()
	const line = "mine\n"
	for name, c := range map[string]struct{ gone, each, older bool }{
		"the file there": {}, "the file gone": {gone: true}, "the file gone, saved each time": {gone: true, each: true},
		"the file there, saved each time": {each: true}, "the file gone, an older helper": {gone: true, older: true},
	} {
		for how, save := range map[string]string{"by a rename": "{ cat PATH; echo late; } > PATH.mine; mv -f PATH.mine PATH", "in place": "echo late >> PATH"} {
			t.Run(name+", "+how, func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					h, back := pastItsHold(t, argv, "own\n"+line+runsLine)
					h.do(os.Chmod(h.live, 0o640)) //nolint:gosec // a mode of the person's
					if c.gone {
						h.do(os.Remove(h.target))
					}
					saved := h.savesWithin(`*settings-left*|*settings-kept*`, strings.ReplaceAll(save, "PATH", shellword.Quote(h.live)), c.each)
					if c.older {
						helper := readAt(h.root + "/helper")
						writeHostProgram(t, h.root+"/helper", []byte(strings.Replace(helper, "settings-put|settings-mode|settings-swap)", "none)", 1)), 0o700)
					}
					code, said := h.runs("che=1 chl=1; " + back)
					if saved() == 0 {
						t.Fatalf("nothing was saved as it was taken out; it exited %d saying %q", code, said)
					}
					got, kept := readAt(h.live), h.kept()
					info, err := os.Lstat(h.live)
					h.do(err)
					if !c.each {
						if want := "own\n" + line + "late\n"; code != 0 || got != want || len(kept) != 0 {
							t.Errorf("the file reads %q beside %q, want %q alone; it exited %d saying %q", got, kept, want, code, said)
						}
						if how == "in place" && info.Mode().Perm() != 0o640 {
							t.Errorf("the file has the mode %o at the end, want its own", info.Mode().Perm())
						}
						return
					}
					// Each save is somewhere: at the path, in the file it leads to again, or in one set aside, which is named.
					texts := ""
					if info.Mode()&os.ModeSymlink == 0 {
						texts = got
					}
					if !c.gone {
						texts += readAt(h.target)
					}
					for text, at := range kept {
						if texts += text; !strings.Contains(said, at) {
							t.Errorf("%s is kept unsaid: %q", at, said)
						}
					}
					if strings.Count(texts, "late\n") != saved() || !strings.Contains(texts, line) || strings.Contains(texts, runsLine) && !strings.Contains(said, " may still hold what a run's launch wrote") {
						t.Errorf("saved %d times, the files read %q at the end; it exited %d saying %q", saved(), texts, code, said)
					}
				})
			})
		}
	}
}

// A FILE WHOSE DIRECTORY IS CLOSED BY NOW IS GIVEN BACK THOUGH ITS SHARED HOLD IS GONE, what stood there set aside by a copy, once;
// and what is saved behind that copy is somewhere too.
//
// Mutation, red: look for nothing at the path however the file was set aside.
func TestAFileInAClosedDirectoryIsGivenBackFromTheRunsOwnCopy(t *testing.T) {
	t.Parallel()
	helper := codexHelper(t)
	for name, c := range map[string]struct{ saved, clear bool }{
		"as a run ends": {}, "as it is cleared": {clear: true}, "saved behind the copy": {saved: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				h := newCodexHome(t, argv, helper, "")
				h.runsWhole(h.launch)
				h.holds, h.theirs = h.live, h.root
				h.aged()
				beside, err := filepath.Glob(h.live + heldShared + "*")
				h.do(err)
				for _, at := range beside {
					h.do(os.RemoveAll(at))
				}
				h.do(os.Chmod(filepath.Dir(h.live), 0o500))                     //nolint:gosec // the test's own directory
				t.Cleanup(func() { _ = os.Chmod(filepath.Dir(h.live), 0o700) }) //nolint:gosec // the test's own directory
				q, met, before := shellword.Quote, h.root+"/met", ""
				if c.saved {
					before = `cp() { command cp "$@" || return 1; [ "$1" != ` + q(h.live) + ` ] || [ -e ` + q(met) + ` ] || { : > ` + q(met) +
						`; printf %s ` + q(personsSave) + ` > ` + q(h.live) + `; }; }; `
				}
				if c.clear {
					before += "che=1 chl=1; "
				}
				said := h.runsWhole(before + h.back)
				if _, err := os.Lstat(met); c.saved && err != nil {
					t.Fatalf("nothing was saved behind the copy; said %q", said)
				}
				got, kept := readAt(h.live), h.kept()
				if again := h.runsWhole(h.back); len(h.kept()) != len(kept) || readAt(h.live) != got {
					t.Errorf("the next end leaves %q beside %q, want it as it was: %q; said %q", readAt(h.live), h.kept(), kept, again)
				}
				texts := got
				for text, at := range kept {
					if texts += text; !strings.Contains(said, at) {
						t.Errorf("%s is kept unsaid: %q", at, said)
					}
				}
				if c.saved && !strings.Contains(texts, personsSave) || !c.saved && (got != personsText || len(kept) != 1) || strings.Contains(texts, runsServer) {
					t.Errorf("the file reads %q beside %q; said %q", got, kept, said)
				}
			})
		})
	}
}

// A FILE SAVED AS A LAUNCH CLOSES IT STOPS NO RUN AND KEEPS THE MODE IT WAS SAVED WITH once the run has ended: one saved for its
// owner alone is never opened, and one open to a group isn't left closed.
//
// So does one saved as the run's end closes the file once more.
//
// Mutations, each red: read the mode before the number; take the number again right before the change, or as the end notes the mode; look
// at the file once as it is closed.
func TestAFileSavedAsALaunchClosesItKeepsItsMode(t *testing.T) {
	t.Parallel()
	for _, past := range []bool{false, true} {
		t.Run(fmt.Sprintf("as the end closes it, behind a program %t", past), func(t *testing.T) {
			t.Parallel()
			h, _, back := launchedHome(t, []string{"dash"}, "a file")
			for _, at := range []string{h.target, h.held, h.holds + heldShared} {
				h.do(os.Chmod(at, 0o644)) // open to others before the launch
			}
			h.savesWithin("never", ":", false)
			s := h.settingsOf("box", h.held)
			s.closes = true
			closing := launchedStands(s, Paths{Home: h.root + "/box", Box: "box"}) + "ownhome"
			anew := h.startsAnew()
			h.launches(closing)
			save, met := "printf 'own\\nlate\\nrun\\n' > AT.mine; chmod 640 AT.mine; mv -f AT.mine AT", 0
			for n, asks := range h.programs(back) {
				if !strings.HasPrefix(asks, "ls -di") && !strings.HasPrefix(asks, "stat ") || !strings.HasSuffix(asks, h.live) {
					continue
				}
				// Closed anew each time: the mode is noted of the file's number, which a copy doesn't keep.
				anew()
				h.launches(closing)
				met++
				codes, said, _, program := whileNamed(t, h.argv, n+1, back, strings.ReplaceAll(save, "AT", shellword.Quote(h.live)), false, past)
				info, err := os.Stat(h.live)
				h.do(err)
				if text := readAt(h.live); codes[0] != 0 || info.Mode().Perm() != 0o640 || !strings.Contains(text, "late\n") {
					t.Errorf("saved at program %d, %s: the file reads %q with the mode %o, want the save with its own; the end exited %d saying %q",
						n+1, program, text, info.Mode().Perm(), codes[0], said[0])
				}
			}
			if met == 0 {
				t.Error("the end asks for no mode or number of the file")
			}
		})
	}
	shells := [][]string{{"dash"}, {"bash"}, {"busybox", "sh"}, {"mksh"}}
	for _, mode := range []os.FileMode{0o600, 0o640} {
		for _, past := range []bool{false, true} {
			t.Run(fmt.Sprintf("%o, behind a program %t", mode, past), func(t *testing.T) {
				t.Parallel()
				h, _, back := launchedHome(t, []string{"dash"}, "a file")
				for _, at := range []string{h.target, h.held, h.holds + heldShared} {
					h.do(os.Chmod(at, 0o644)) // open to others before the launch
				}
				h.savesWithin("never", ":", false)
				s := h.settingsOf("box", h.held)
				s.closes = true
				closing := launchedStands(s, Paths{Home: h.root + "/box", Box: "box"}) + "ownhome"
				anew, started := h.startsAnew(), h.programs(closing)
				save := strings.NewReplacer("AT", shellword.Quote(h.live), "MODE", fmt.Sprintf("%o", mode)).Replace(
					"printf 'own\\nlate\\nrun\\n' > AT.mine; chmod MODE AT.mine; mv -f AT.mine AT")
				for n := max(1, len(started)-16); n <= len(started); n++ {
					anew()
					h.argv = shells[n%len(shells)]
					codes, said, _, program := whileNamed(t, h.argv, n, closing, save, false, past)
					code, heard := h.runs(back)
					info, err := os.Stat(h.live)
					h.do(err)
					if info.Mode().Perm() != mode || codes[0] != 0 || code != 0 {
						t.Errorf("%s, saved at program %d of %d, %s: the file has the mode %o at the end, want %o; the launch exited %d saying %q, the end %d saying %q",
							h.argv[0], n, len(started), program, info.Mode().Perm(), mode, codes[0], said[0], code, heard)
					}
				}
			})
		}
	}
}

// A FILE SAVED AS WHAT WAS MOVED ASIDE IS GIVEN BACK KEEPS ITS MODE, where the directory takes no hard link and it is copied.
//
// Mutation, red: give the mode by the path.
func TestAFileSavedAsWhatWasMovedAsideIsGivenBackKeepsItsMode(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		h, _, _ := launchedHome(t, argv, "a file")
		h.savesWithin("never", ":", false)
		aside, path, saved := h.root+"/aside", h.root+"/given", h.root+"/saved"
		putAt(t, aside, "own\n")
		h.do(os.Chmod(aside, 0o644)) //nolint:gosec // open to others, as the file saved is not
		s, q := h.settingsOf("box", h.held), shellword.Quote
		// Once, as the copy is compared: a later save would hide what mode this one was given.
		saves := `od() { command od "$@"; case "$*" in *` + q(path) + `*) [ -e ` + q(saved) + ` ] || ( : > ` + q(saved) + `; umask 077; echo own > ` + q(path+".mine") + `; mv -f ` + q(path+".mine") + ` ` + q(path) + ` );; esac; }; `
		script := noHardLinks + saves + heldBack() + heldMode + s.settle() + `crh=` + q(h.held) + ` hln= k=; hlink ` + q(aside) + ` ` + q(path)
		said, err := exec.CommandContext(t.Context(), argv[0], append(argv[1:len(argv):len(argv)], "-c", script)...).CombinedOutput() //nolint:gosec // the case's own shell
		if _, savedErr := os.Lstat(saved); savedErr != nil {
			t.Fatalf("nothing was saved as the file was given back; it ended %v saying %q", err, said)
		}
		info, statErr := os.Stat(path)
		h.do(statErr)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("the file has the mode %o, want the one it was saved with; it ended %v saying %q", info.Mode().Perm(), err, said)
		}
	})
}
