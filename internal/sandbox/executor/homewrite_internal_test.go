package executor

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
	"github.com/crewlet/crewlet/internal/shellword"
)

// WHAT IS SAVED JUST AS A RUN'S END WRITES THE FILE STAYS, by a rename or in place, and what stands there as a link then is
// not written through: the helper's look at the file it opened comes after the script's last. As a launch writes it, it is
// kept beside the file and named, like any save within a launch. A helper stopped as it writes is followed by one more
// look. Where it does nothing, or knows no such word, the script writes the file whole itself.
//
// Mutations, each red: write by the path; take any answer of the helper's for a file not touched; go on where it was stopped.
func TestWhatIsSavedAsTheFileIsWrittenStays(t *testing.T) {
	t.Parallel()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	const own, saved, server = "own = 1\n", "own = 2\n", "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.one123456789abcdef.c2VhdA\"\n"
	for name, c := range map[string]struct {
		does   string // in place of the helper's first settings-put, or before it
		stands string // the file at the end
	}{
		"saved by a rename":            {`sed 's/own = 1/own = 2/' AT > AT.mine; mv -f AT.mine AT`, saved},
		"saved in place":               {`x=$(sed 's/own = 1/own = 2/' AT); printf '%s\n' "$x" > AT`, saved},
		"saved without the run's part": {`printf 'own = 2\n' > AT.mine; mv -f AT.mine AT`, saved},
		"stopped once it is cut":       {`: > AT; kill -9 $$`, own},
		"stopped within the text":      {`printf 'own' > AT; kill -9 $$`, own},
		"stopped before the time":      {`cat > AT; kill -9 $$`, own},
		"does nothing":                 {`exit 15`, own},
		"knows no such word":           {`exit 2`, own},
		"doesn't start":                {`exit 126`, own},
		"a link":                       {`rm -f AT; ln -s THEIRS AT`, own},
	} {
		for _, at := range []string{"launch", "end"} {
			t.Run(name+"/"+at, func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					root, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					h := &placedHome{t: t, argv: argv, root: root, own: own, live: root + "/one/config.toml", target: root + "/one/config.toml"}
					theirs, program, armed := root+"/theirs.toml", t.TempDir()+"/helper", root+"/armed"
					putAt(t, h.live, own)
					putAt(t, theirs, "theirs = 1\n")
					h.do(os.Chmod(h.live, 0o644)) //nolint:gosec // a mode the file is closed from for its write
					h.do(os.Chmod(theirs, 0o640)) //nolint:gosec // a mode no put-back would give it
					writeHostProgram(t, program+".real", helper, 0o700)
					does := strings.NewReplacer("AT", shellword.Quote(h.live), "THEIRS", shellword.Quote(theirs)).Replace(c.does)
					writeHostProgram(t, program, []byte("#!/bin/sh\ncase \"$*\" in *settings-put*) if [ -e "+armed+" ]; then rm -f "+armed+"; "+does+"; fi;; esac\nexec "+program+`.real "$@"`+"\n"), 0o700)
					s, p := h.settingsOf("one", root+"/holds/one/config.toml"), Paths{Home: root + "/one", Box: "one"}
					s.harness, s.helper, s.closes = "codex", program, true
					putAt(t, p.LaunchedSettings(), own+server)
					h.runsWhole(holdHomeShell(s.live, s.held, s.box, s.settle()))
					said := ""
					for _, step := range []string{"launch", "end"} {
						if step == at {
							putAt(t, armed, "")
						}
						cmd := s.putBack()
						if step == "launch" {
							cmd = launchedStands(s, p) + "ownhome"
						}
						code, words := h.runs(cmd)
						if said += words; code != 0 && c.does != `rm -f AT; ln -s THEIRS AT` {
							t.Fatalf("the %s exited %d saying %q", step, code, words)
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
					if got := strings.TrimRight(readAt(h.live), "\n") + "\n"; got != c.stands && (at == "end" || c.stands != saved || !keptAs(h.live, saved, said)) {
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
