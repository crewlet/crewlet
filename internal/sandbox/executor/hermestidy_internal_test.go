package executor

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// hermesLaunchedOn is a box whose Hermes home's config.yaml is a link to config and on which a
// run that states the bridge and Anthropic has been launched.
func hermesLaunchedOn(t *testing.T, config string) Paths {
	t.Helper()
	bin, paths := hermesLauncherStandIn(t), Paths{Home: t.TempDir()}
	if err := errors.Join(os.MkdirAll(paths.BinDir(), 0o700), os.MkdirAll(paths.HermesHome(), 0o700),
		os.Symlink(filepath.Join(bin, "hermes"), filepath.Join(paths.BinDir(), "hermes")),
		os.Symlink(paths.HermesHome(), paths.HermesRunHome()), os.Symlink(config, filepath.Join(paths.HermesHome(), "config.yaml"))); err != nil {
		t.Fatal(err)
	}
	out, err := hermesInstallingIn(t, bin, paths, map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP,
		URL: "http://127.0.0.1:1/mcp", Headers: map[string]string{"Authorization": "b"}, AlwaysLoaded: true}}, nil, false,
		[]harnessprofile.StatedSignIn{{Provider: "anthropic", Key: "ANTHROPIC_API_KEY", Address: "ANTHROPIC_BASE_URL"}})
	if err != nil {
		t.Fatalf("the launch: %v (%s)", err, out)
	}
	return paths
}

// hermesTidied runs step in the box at paths, its Hermes the one that box launched with.
func hermesTidied(t *testing.T, paths Paths, step func(Paths) string) ([]byte, error) {
	t.Helper()
	cmd := exec.Command(prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell"), "-c", step(paths))
	cmd.Env = append(os.Environ(), "HOME="+paths.Home, "HERMES_HOME="+paths.HermesHome())
	return cmd.CombinedOutput()
}

// WHAT A SAVE OF HERMES'S LEFT EMPTIED OF THE RUN'S OWN SETTINGS GOES FROM THE PERSON'S FILE
// once the run has ended, by its script and by the clear after a run that was killed alike, and
// nothing else does: not what said something at the launch, nor what somebody set meanwhile.
//
// Mutations, each red: take out every emptied entry; take out an entry that says something; leave
// the section; edit without reading the file again; say nothing where it stays; leave the note of
// what was stated.
func TestWhatASaveOfHermessLeftEmptyOfTheRunsSettingsGoes(t *testing.T) {
	t.Parallel()
	const save = "model:\n  default: a-model\nproviders:\n  anthropic: {}\n  claude: {}\n  claude-code: {}\n" +
		"mcp_servers:\n  crewlet:\n    headers: {}\n# mine\ntoolsets: all\n"
	const own = "model:\n  default: a-model\n# mine\ntoolsets: all\n"
	for name, tc := range map[string]struct {
		launch, saved, want string
		said                bool // what stays is said
		before              bool // the file was not written since the launch
	}{
		"nothing of the person's":   {launch: "{}", saved: save, want: own},
		"line ends of another kind": {launch: "{}", saved: strings.ReplaceAll(save, "\n", "\r\n"), want: strings.ReplaceAll(own, "\n", "\r\n")},
		"entries of the person's beside them": {launch: "{}",
			saved: "providers:\n  anthropic: {}\n  mine:\n    base_url: u\n  claude: {}\nmcp_servers:\n  notes:\n    command: c\n  crewlet:\n    headers: {}\n",
			want:  "providers:\n  mine:\n    base_url: u\nmcp_servers:\n  notes:\n    command: c\n"},
		"an entry set during the run": {launch: "{}", saved: "providers:\n  anthropic: {}\n  claude:\n    context_length: 9\n",
			want: "providers:\n  claude:\n    context_length: 9\n"},
		"an entry that said something at the launch": {launch: `{"mcp_servers": {"crewlet": {"headers": {"A": "b"}}}}`,
			saved: save, want: "model:\n  default: a-model\nmcp_servers:\n  crewlet:\n    headers: {}\n# mine\ntoolsets: all\n"},
		"entries a run beside it left empty": {launch: "providers:\n  claude: {}\nmcp_servers:\n  crewlet:\n    headers: {}\n",
			saved: save, want: own},
		"what a person says of a model": {launch: `{"providers": {"claude": {"models": {"m-1.5": {"prompt_caching": false}}}}}`,
			saved: "providers:\n  anthropic: {}\n  claude:\n    models:\n      m-1.5:\n        prompt_caching: false\n  claude-code: {}\n",
			want:  "providers:\n  claude:\n    models:\n      m-1.5:\n        prompt_caching: false\n"},
		"no save":            {launch: "{}", saved: own, want: own},
		"a file not written": {launch: "{}", saved: save, want: save, before: true},
		"a line that holds more": {launch: "{}", saved: "providers: {anthropic: {}, mine: {base_url: u}}\n",
			want: "providers: {anthropic: {}, mine: {base_url: u}}\n", said: true},
	} {
		for by, step := range map[string]func(Paths) string{"the run's end": hermesTidy, "the next clear": Hermes{}.homeRestore} {
			t.Run(name+"/"+by, func(t *testing.T) {
				t.Parallel()
				config := filepath.Join(t.TempDir(), "config.yaml")
				putAt(t, config, tc.launch)
				paths := hermesLaunchedOn(t, config)
				putAt(t, config, tc.saved)
				written := time.Now().Add(time.Minute)
				if tc.before {
					written = written.Add(-time.Hour)
				}
				if err := os.Chtimes(config, written, written); err != nil {
					t.Fatal(err)
				}
				out, err := hermesTidied(t, paths, step)
				if err != nil || (len(out) > 0) != tc.said {
					t.Errorf("it ended with %v and said %q, want something said: %v", err, out, tc.said)
				}
				if tc.said && !strings.Contains(string(out), "config.yaml keeps what a save of Hermes Agent's left empty there (remove providers.anthropic)") {
					t.Errorf("it said %q, which does not name what stays", out)
				}
				if got, err := os.ReadFile(config); err != nil || string(got) != tc.want {
					t.Errorf("the file reads %q (%v), want %q", got, err, tc.want)
				}
				if _, err := os.Stat(paths.HermesStated()); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the note of what the launch stated was left: %v", err)
				}
			})
		}
	}
}

// THE LAST OF TWO RUNS ON ONE FILE LEAVES IT CLEAN, whichever that is and whoever saved, and so
// does a launch after a run that was killed in a box nobody comes back to.
//
// Mutations, each red: keep what is empty at the launch for the person's; leave it there.
func TestTheLastOfTwoHermesRunsOnOneFileLeavesItClean(t *testing.T) {
	t.Parallel()
	const all, mine = "toolsets: all\n", "providers:\n  mine:\n    base_url: https://mine.example.com\n    api_key: a-persons-key\n"
	const empty, bridge = "  anthropic: {}\n  claude: {}\n  claude-code: {}\n", "mcp_servers:\n  crewlet:\n    headers: {}\n"
	for name, tc := range map[string]struct {
		own, save string
		steps     []string
	}{
		"the first ends first":  {all, all + "providers:\n" + empty + bridge, []string{"launch 1", "save", "launch 2", "end 1", "save", "end 2"}},
		"the first ends last":   {all, all + "providers:\n" + empty + bridge, []string{"launch 1", "save", "launch 2", "end 2", "save", "end 1"}},
		"saved before both end": {all, all + "providers:\n" + empty + bridge, []string{"launch 1", "launch 2", "save", "end 2", "end 1"}},
		"the first was killed":  {all, all + "providers:\n" + empty + bridge, []string{"launch 1", "save", "launch 2", "end 2"}},
		"the first was killed, an entry of the person's beside it": {mine + all, mine + empty + bridge + all,
			[]string{"launch 1", "save", "launch 2", "end 2"}},
	} {
		t.Run(name, func(t *testing.T) {
			own, save, steps := tc.own, tc.save, tc.steps
			t.Parallel()
			shared, clock := filepath.Join(t.TempDir(), "config.yaml"), time.Now().Add(time.Minute)
			write := func(content string) {
				if err := os.WriteFile(shared, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				clock = clock.Add(time.Minute)
				if err := os.Chtimes(shared, clock, clock); err != nil {
					t.Fatal(err)
				}
			}
			write(own)
			boxes := map[string]Paths{}
			for _, step := range steps {
				what, box, _ := strings.Cut(step, " ")
				switch what {
				case "save":
					write(save)
				case "launch":
					boxes[box] = hermesLaunchedOn(t, shared)
					clock = clock.Add(time.Minute)
					if err := os.Chtimes(boxes[box].HermesStated(), clock, clock); err != nil {
						t.Fatal(err)
					}
				case "end":
					if out, err := hermesTidied(t, boxes[box], hermesTidy); err != nil || len(out) > 0 {
						t.Fatalf("%s: %v (%s)", step, err, out)
					}
				}
			}
			if got, err := os.ReadFile(shared); err != nil || string(got) != own {
				t.Errorf("the file reads %q (%v), want %q", got, err, own)
			}
		})
	}
}

// EVERY END OF A HERMES RUN'S SCRIPT TIDIES, once its gateway, which may still save, has stopped.
//
// Mutations, each red: leave it out of any of the three; end a held run on a signal without what a turn of Hermes's
// own did last.
func TestEveryEndOfAHermesRunTidiesOnceItsGatewayStopped(t *testing.T) {
	t.Parallel()
	script := Hermes{}.Script(sandbox.RunRequest{Brief: "b"}, Session{ID: "s"}, Paths{Home: "/box"}, "")
	for what, line := range map[string]string{
		"refused": "trap 'endgw; hput; htidy' EXIT",
		"done":    "\nfinish\nhtidy\ntrap - EXIT TERM INT HUP\n",
	} {
		if !strings.Contains(script, line) {
			t.Errorf("a run %s doesn't tidy the home's settings: its script holds no %q", what, line)
		}
	}
	quitsInOrder(t, script, "\nwaited\n")
	quitsInOrder(t, Hermes{}.Script(sandbox.RunRequest{Brief: "b", Hold: "http://engine/hold"}, Session{ID: "s"},
		Paths{Home: "/box"}, ""), "\nwaited\nowned\n")
}

// quitsInOrder holds what script, a Hermes run's, does where a signal ends it to its order: the gateway stopped, then
// the client, the rest of the run's waits, and of a held one's own turns, added to its stream (adds), the checkouts'
// copies removed, the session packed, and the home's settings tidied last.
func quitsInOrder(t *testing.T, script, adds string) {
	t.Helper()
	_, quit, begins := strings.Cut(script, "\nquit() { trap '' USR1; trap - EXIT TERM INT HUP; ")
	quit, _, ends := strings.Cut(quit, `exit "$1"; }`)
	if !begins || !ends {
		t.Fatal("the script has no quit that puts its traps away first and exits last")
	}
	steps, rest := []string{"endgw;", `end "$harness";`, adds, "hput;", "finish;", "htidy;"}, quit
	for _, step := range steps {
		_, after, found := strings.Cut(rest, step)
		if !found {
			t.Fatalf("a run ended by a signal takes %q out of its place, or not at all: want %q in this order in %q", step, steps, quit)
		}
		rest = after
	}
}
