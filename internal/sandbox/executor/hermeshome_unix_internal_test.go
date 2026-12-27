//go:build unix

package executor

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// linkedHermesHome is a box home whose `.hermes` is a link out of it, to a
// Hermes home holding files; and that home.
func linkedHermesHome(t *testing.T, files map[string]string) (Paths, string) {
	t.Helper()
	paths, person := Paths{Home: t.TempDir()}, filepath.Join(t.TempDir(), "hermes")
	for rel, body := range files {
		putAt(t, filepath.Join(person, rel), body)
	}
	link(t, person, paths.HermesHome())
	for _, dir := range []string{person, paths.WorkDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return paths, person
}

// settleHermesHome runs the part of a run's script that settles its Hermes
// home under argv, and answers the HERMES_HOME it leaves, what it said and how
// it ended.
func settleHermesHome(t *testing.T, argv []string, paths Paths) (string, string, error) {
	t.Helper()
	return settleWith(t, argv, paths, hermesOwnHome(paths))
}

// settleWith is [settleHermesHome] by settle, a rewording of that part.
func settleWith(t *testing.T, argv []string, paths Paths, settle string) (string, string, error) {
	t.Helper()
	script := hermesStopGateway(paths, 5*time.Second) + settle + `printf %s "$HERMES_HOME"`
	cmd := exec.CommandContext(t.Context(), argv[0], append(slices.Clone(argv[1:]), "-c", script)...) //nolint:gosec // the script under test
	cmd.Env = append(os.Environ(), "HERMES_HOME="+paths.HermesHome())
	var said strings.Builder
	cmd.Stderr = &said
	out, err := cmd.Output()
	return string(out), said.String(), err
}

// settled is [settleHermesHome] of a home the script settles.
func settled(t *testing.T, argv []string, paths Paths) (home, said string) {
	t.Helper()
	home, said, err := settleHermesHome(t, argv, paths)
	if err != nil {
		t.Fatalf("settling the Hermes home: %v: %s", err, said)
	}
	return home, said
}

// A HERMES HOME THAT IS A LINK OUT OF THE BOX GIVES THE RUN A HOME OF ITS OWN,
// with the settings, memories, skills and sign-ins there linked in and nothing
// else: not the store, not what a gateway is found by (gateway.lock as a link
// would make Hermes take that home's gateway), not its scheduled jobs. auth.json
// is never linked without auth.lock and shared, which two homes refreshing one
// sign-in need; each works where the linked home has none yet, a directory made
// there and a file made there by its first write. Under every shell a box has.
//
// Mutations, each red: link gateway.lock or cron; drop auth.lock or shared;
// link an auth.lock only where one stands; make no directory.
func TestAHermesHomeLinkedOutOfTheBoxGivesTheRunAHomeOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			alone := map[string]string{"state.db": "a store", "gateway.lock": "a lock", "gateway.pid": "{}", "gateway.sock": "",
				"cron/jobs.json": "[]", "sessions/one": "", "unknown": ""}
			files := maps.Clone(alone)
			maps.Copy(files, map[string]string{"config.yaml": "a: 1\n", ".env": "A=1\n", "auth.json": "{}",
				"memories/MEMORY.md": "a memory", "skills/mine/SKILL.md": "a skill"})
			paths, person := linkedHermesHome(t, files)
			home, _ := settled(t, sh.argv, paths)
			if home != paths.HermesRunHome() {
				t.Fatalf("the run's HERMES_HOME is %q, want its own, %s", home, paths.HermesRunHome())
			}
			if fi, err := os.Lstat(home); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
				t.Errorf("the run's own home is %v (%v), want a directory of the run's user alone", fi, err)
			}
			var got []string
			entries, err := os.ReadDir(home)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if e.Type() == os.ModeSymlink {
					got = append(got, e.Name())
				}
			}
			want := []string{".anthropic_oauth.json", ".env", ".env.lock", ".op.env", "ESTOP", "SOUL.md", "auth.json", "auth.lock",
				"hooks", "mcp-tokens", "memories", "memory_store.db", "pending", "plugin-data", "shared",
				"shell-hooks-allowlist.json", "shell-hooks-allowlist.json.lock", "skill-bundles", "skills", "skins", "vault"}
			if !slices.Equal(got, want) {
				t.Errorf("the run's own home links %v, want %v", got, want)
			}
			for rel, body := range map[string]string{"auth.lock": "locked", "shared/nous_auth.json": "{}", "auth.json": "refreshed",
				"mcp-tokens/one.json": "{}", "vault/vault.json.enc": "a login"} {
				if err := os.WriteFile(filepath.Join(home, rel), []byte(body), 0o600); err != nil {
					t.Fatalf("writing %s through the run's own home: %v", rel, err)
				}
				if at := readAt(filepath.Join(person, rel)); at != body {
					t.Errorf("%s in the linked home reads %q, want what was written through the link", rel, at)
				}
			}
			for rel, body := range alone {
				if at := readAt(filepath.Join(person, rel)); at != body {
					t.Errorf("%s in the linked home reads %q, want it as it was", rel, at)
				}
			}
		})
	}
}

// EVERY PLUGIN OF THE LINKED HOME LOADS IN THE RUN'S OWN BUT ONE OF THE
// RUNNER'S NAME, which the run says and leaves as it is there; one a run
// installs stays in its box, never in the linked home, and a link goes with
// the plugin it led to.
//
// Mutations, each red: link the plugins directory whole; link the runner's name
// too, or say nothing of it; keep a link to a plugin gone; remove a plugin of
// the box's own.
func TestARunsOwnHermesHomeLoadsTheLinkedHomesPlugins(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			paths, person := linkedHermesHome(t, map[string]string{"plugins/theirs/plugin.yaml": "", "plugins/old/plugin.yaml": "",
				"plugins/" + hermesPluginName + "/plugin.yaml": "theirs", "plugins/.install-metadata.json": "{}"})
			home, said := settled(t, sh.argv, paths)
			if want := person + "/"; strings.Contains(said, want) || !strings.Contains(said, paths.HermesHome()+"/plugins/"+hermesPluginName) {
				t.Errorf("the run says %q, want the plugin it does not load named by the box's own path", said)
			}
			putAt(t, paths.HermesPlugin()+"/plugin.yaml", "the runner's")
			putAt(t, home+"/plugins/installed/plugin.yaml", "the box's")
			if err := os.RemoveAll(filepath.Join(person, "plugins", "old")); err != nil {
				t.Fatal(err)
			}
			settled(t, sh.argv, paths)
			var got []string
			for _, dir := range []string{home, person} {
				entries, err := os.ReadDir(dir + "/plugins")
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range entries {
					got = append(got, e.Name())
				}
				got = append(got, "|")
			}
			if want := []string{hermesPluginName, "installed", "theirs", "|", ".install-metadata.json", hermesPluginName, "theirs", "|"}; !slices.Equal(got, want) {
				t.Errorf("the run's own plugins and then the linked home's are %v, want %v", got, want)
			}
			if at := readAt(person + "/plugins/" + hermesPluginName + "/plugin.yaml"); at != "theirs" {
				t.Errorf("the linked home's plugin of the runner's name reads %q, want it as it was", at)
			}
		})
	}
}

// A BOX'S OWN HERMES HOME IS KEPT FROM RUN TO RUN AND LINKED ANEW, a file a
// Hermes command put in a link's place replaced; and it goes, with what was
// kept of its store, once `.hermes` lies in the box again, whose home the run
// then keeps.
//
// Mutations, each red: make the home anew at every launch; leave a file that
// replaced a link; keep the own home, or the index of its sessions, once
// `.hermes` is the box's.
func TestABoxsOwnHermesHomeIsKeptWhileTheHomeIsLinkedOut(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			paths, _ := linkedHermesHome(t, map[string]string{".env": "the person's\n"})
			putAt(t, paths.HermesSessions(), "of another store\n")
			home, _ := settled(t, sh.argv, paths)
			if at := readAt(paths.HermesSessions()); at != "" {
				t.Errorf("the index of the store the run left reads %q, want none", at)
			}
			putAt(t, paths.HermesStateDB(), "the box's store")
			putAt(t, paths.HermesSessions(), "of the box's store\n")
			if err := os.Remove(home + "/.env"); err != nil {
				t.Fatal(err)
			}
			putAt(t, home+"/.env", "a command's\n")
			settled(t, sh.argv, paths)
			if store, index := readAt(paths.HermesStateDB()), readAt(paths.HermesSessions()); store != "the box's store" || index != "of the box's store\n" {
				t.Errorf("the box's store reads %q and its index %q after the next launch, want both kept", store, index)
			}
			if at := readAt(home + "/.env"); at != "the person's\n" {
				t.Errorf("the run's .env reads %q, want the linked home's", at)
			}

			if err := os.Remove(paths.HermesHome()); err != nil {
				t.Fatal(err)
			}
			putAt(t, paths.HermesHome()+"/config.yaml", "the box's\n")
			if home, _ := settled(t, sh.argv, paths); home != paths.HermesHome() {
				t.Errorf("a run whose Hermes home is in the box runs in %q, want %s", home, paths.HermesHome())
			}
			if to, err := os.Readlink(paths.HermesRunHome()); err != nil || to != paths.HermesHome() {
				t.Errorf("the run's path leads to %q (%v), want the box's Hermes home", to, err)
			}
			if at := readAt(paths.HermesSessions()); at != "" {
				t.Errorf("the index of the store that went reads %q, want none", at)
			}
		})
	}
}

// WHAT A LAUNCH REMOVES OF THE RUN'S OWN HERMES HOME IT SAYS ON THE RUN'S ERROR
// STREAM, once, at the launch that removes it: a file or a filled directory in the
// place of a link, one whose entry the linked home no longer holds among them, and
// the home whole once `.hermes` lies in the box again. An empty directory, another
// link, a home that never was and what the Google skill puts there bring no line.
//
// Mutations, each red: drop the line; say it for an empty directory or a link; say
// it for the Google skill's file; remove what the linked home no longer holds
// without it; drop the home's line, or say it where none stood.
func TestALaunchSaysWhatItRemovesOfARunsOwnHermesHome(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			paths, person := linkedHermesHome(t, map[string]string{".env": "theirs", "memories/MEMORY.md": "theirs",
				"honcho.json": "theirs", "mem0.json": "theirs", "google_token.json": "theirs"})
			own := paths.HermesRunHome()
			said := func(when string, want ...string) {
				t.Helper()
				_, said := settled(t, sh.argv, paths)
				var lines string
				for _, w := range want {
					lines += "crewlet: " + w + "\n"
				}
				if said != lines {
					t.Errorf("%s the launch says %q, want %q", when, said, lines)
				}
			}
			inPlace := func(name string) string {
				return own + "/" + name + " stood in the place of a link, so it was removed with what it held"
			}
			said("at first")
			for _, name := range []string{"SOUL.md", ".env", "memories", "skills", "honcho.json", "mem0.json", "google_token.json"} {
				if err := os.Remove(filepath.Join(own, name)); err != nil {
					t.Fatal(err)
				}
			}
			putAt(t, own+"/.env", "a run's")
			putAt(t, own+"/memories/notes/today.md", "a run's")
			putAt(t, own+"/honcho.json", "a run's")
			putAt(t, own+"/mem0.json", "a run's")
			putAt(t, own+"/google_token.json", "refreshed")
			link(t, person+"/elsewhere", own+"/SOUL.md")
			if err := os.Mkdir(own+"/skills", 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(person + "/mem0.json"); err != nil {
				t.Fatal(err)
			}
			said("after a run", inPlace("memories"), inPlace(".env"), inPlace("honcho.json"), inPlace("mem0.json"))
			for name, want := range map[string]string{".env": "theirs", "memories/MEMORY.md": "theirs", "honcho.json": "theirs",
				"google_token.json": "theirs", "mem0.json": ""} {
				if got := readAt(filepath.Join(own, name)); got != want {
					t.Errorf("after that launch the run's %s reads %q, want %q", name, got, want)
				}
			}
			said("at the launch after")

			if err := os.Remove(paths.HermesHome()); err != nil {
				t.Fatal(err)
			}
			said("once the home is the box's", paths.HermesHome()+" lies in the box's home again, so the run uses it, and the "+
				"box's own Hermes home "+own+" was removed")
			said("at the launch after that")
		})
	}
	t.Run("no home of its own", func(t *testing.T) {
		t.Parallel()
		paths := Paths{Home: t.TempDir()}
		if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, said := settled(t, []string{"sh"}, paths); said != "" {
			t.Errorf("the first launch in a home of the box's says %q, want nothing", said)
		}
	})
}

// ownConfig is what stands of the config.yaml of a home of the run's own: it, the
// record of what it was copied from, and whether a copy is begun and not done.
func ownConfig(paths Paths) string {
	home, begun := paths.HermesRunHome(), "yes"
	if _, err := os.Lstat(home + "/.crewlet-config.next"); err != nil {
		begun = "no"
	}
	return "config " + readAt(home+"/config.yaml") + ", of " + readAt(home+"/.crewlet-config") + ", begun " + begun
}

// A HERMES HOME OF THE RUN'S OWN HAS A config.yaml OF ITS OWN, copied from the
// linked home's and never a link to it, in a file of the run's user alone: what
// is set in it stays from run to run while the linked home's reads the same, and
// once that reads otherwise, a newline at its end included, appears or goes, it
// is made anew. The linked home's file is as it was, and where there is none, a
// link to one that is not there included, none is made and one made in the box
// stays.
//
// Mutations, each red: link it; copy it at every launch; copy it once; keep a
// copy whose file is gone; remove one made in the box; read the linked home's
// through a shell variable alone.
func TestARunsOwnHermesHomeKeepsACopyOfTheLinkedConfiguration(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			paths, person := linkedHermesHome(t, nil)
			theirs, own := person+"/config.yaml", paths.HermesRunHome()+"/config.yaml"
			settles := func(when, want string) {
				t.Helper()
				before := readAt(theirs)
				settled(t, sh.argv, paths)
				if got := ownConfig(paths); got != want {
					t.Errorf("%s: %q, want %q", when, got, want)
				}
				if got := readAt(theirs); got != before {
					t.Errorf("%s the linked home's reads %q, want it as it was, %q", when, got, before)
				}
			}
			settles("with none there", "config , of , begun no")
			putAt(t, own, "the box's")
			settles("one made in the box", "config the box's, of , begun no")
			putAt(t, theirs, "a: 1\n\n")
			settles("once the linked home has one", "config a: 1\n\n, of a: 1\n\n, begun no")
			if fi, err := os.Lstat(own); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
				t.Errorf("the run's config.yaml is %v (%v), want a file of the run's user alone", fi, err)
			}
			putAt(t, own, "a: 1\nset: here\n")
			settles("with something set in it", "config a: 1\nset: here\n, of a: 1\n\n, begun no")
			putAt(t, theirs, "a: 1\n")
			settles("once the linked home's changed", "config a: 1\n, of a: 1\n, begun no")
			if err := os.Remove(theirs); err != nil {
				t.Fatal(err)
			}
			link(t, person+"/gone.yaml", theirs)
			settles("once the linked home's is gone", "config , of , begun no")
		})
	}
}

// A LAUNCH KILLED WHILE IT COPIES THE LINKED config.yaml HAS THE NEXT ONE COPY IT
// ANEW, at whichever step it died, or remove what it copied where the linked file
// is gone by then.
//
// Mutations, each red: remove the record after the new copy stands; write what
// was copied before the copy stands; take a copy without its record for a file
// made in the box.
func TestALaunchKilledWhileItCopiesTheHermesConfigurationIsMadeUpFor(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			for _, step := range []string{`cat "$hho" > "$hhs.next"`, `"$hhc" "$hhs" %WORD% &&`, `cat "$hhs.next" > "$hhc.next"`,
				`mv -f "$hhc.next" "$hhc"`, `mv -f "$hhs.next" "$hhs"`, "gone"} {
				gone := step == "gone"
				if gone {
					step = `mv -f "$hhc.next" "$hhc"`
				}
				paths, person := linkedHermesHome(t, map[string]string{"config.yaml": "old"})
				step = strings.Replace(step, "%WORD%", shellword.Quote(paths.HermesLastWord()), 1)
				settled(t, sh.argv, paths)
				putAt(t, paths.HermesRunHome()+"/config.yaml", "old, enabled")
				putAt(t, person+"/config.yaml", "new")
				whole := hermesOwnHome(paths)
				done := strings.TrimSuffix(step, " &&")
				killed := strings.Replace(whole, step, done+` && { kill -9 $$; exit 1; } &&`, 1)
				if step == done {
					killed = strings.Replace(whole, step, step+` && { kill -9 $$; exit 1; }`, 1)
				}
				if killed == whole {
					t.Fatalf("the launch has no step %s", step)
				}
				if _, _, err := settleWith(t, sh.argv, paths, killed); err == nil {
					t.Fatalf("the launch killed after %s went on", step)
				}
				want := "config new, of new, begun no"
				if gone {
					if err := os.Remove(person + "/config.yaml"); err != nil {
						t.Fatal(err)
					}
					want = "config , of , begun no"
				}
				settled(t, sh.argv, paths)
				if got := ownConfig(paths); got != want {
					t.Errorf("the launch after one killed at %s, the linked file gone %v, leaves %q, want %q", step, gone, got, want)
				}
			}
		})
	}
}

// WHAT THE BOX KEPT OF A config.yaml'S WORDS GOES WITH THAT FILE, once the linked
// home's changes or goes and once the Hermes home moves out of the box or into it,
// and stays from launch to launch before: kept past its file, it would state
// toolsets off that no file of the box's says.
//
// Mutations, each red: drop its removal from the new copy; from the copy whose
// file is gone; from the home made for the run; from the one that goes.
func TestWhatIsKeptOfAHermesConfigurationGoesWithIt(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			for name, tc := range map[string]struct {
				files map[string]string // of the linked home
				inBox bool              // whether the home starts in the box
				then  func(home, person string) error
			}{
				"the linked file changes": {files: map[string]string{"config.yaml": "a: 1\n"},
					then: func(_, person string) error { return os.WriteFile(person+"/config.yaml", []byte("a: 2\n"), 0o600) }},
				"the linked file goes": {files: map[string]string{"config.yaml": "a: 1\n"},
					then: func(_, person string) error { return os.Remove(person + "/config.yaml") }},
				"the home moves into the box": {then: func(home, _ string) error { return os.Remove(home) }},
				"the home moves out of the box": {inBox: true,
					then: func(home, person string) error { return errors.Join(os.RemoveAll(home), os.Symlink(person, home)) }},
			} {
				paths, person := linkedHermesHome(t, tc.files)
				if tc.inBox {
					if err := os.Remove(paths.HermesHome()); err != nil {
						t.Fatal(err)
					}
				}
				settled(t, sh.argv, paths)
				putAt(t, paths.HermesLastWord(), "kept")
				settled(t, sh.argv, paths)
				if got := readAt(paths.HermesLastWord()); got != "kept" {
					t.Errorf("%s: before it does, a launch leaves %q of what was kept, want it as it was", name, got)
				}
				if err := tc.then(paths.HermesHome(), person); err != nil {
					t.Fatal(err)
				}
				settled(t, sh.argv, paths)
				if _, err := os.Lstat(paths.HermesLastWord()); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s: what was kept of the file that went still reads %q (%v)", name, readAt(paths.HermesLastWord()), err)
				}
			}
		})
	}
}

// A LINKED config.yaml THE BOX CANNOT READ REFUSES THE RUN, NAMING IT, and what
// the box's own home keeps stays: a directory in its place, one behind a
// directory the box cannot enter, a link round to itself. Taken for none, the
// run would start without the person's settings.
//
// Mutation: take a file behind a shut directory for none.
func TestALinkedHermesConfigurationTheBoxCannotReadRefusesTheRun(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			for name, plant := range map[string]func(at string){
				"a directory": func(at string) { putAt(t, at+"/x", "") },
				"shut away": func(at string) {
					shut := t.TempDir() + "/shut"
					putAt(t, shut+"/config.yaml", "theirs")
					link(t, shut+"/config.yaml", at)
					if err := os.Chmod(shut, 0); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Chmod(shut, 0o700) }) //nolint:gosec // the test's own directory, opened to be removed
				},
				"a link to itself": func(at string) { link(t, at, at) },
			} {
				paths, person := linkedHermesHome(t, map[string]string{"config.yaml": "theirs"})
				settled(t, sh.argv, paths)
				before := ownConfig(paths)
				if err := os.Remove(person + "/config.yaml"); err != nil {
					t.Fatal(err)
				}
				plant(person + "/config.yaml")
				_, said, err := settleHermesHome(t, sh.argv, paths)
				if err == nil || !strings.Contains(said, paths.HermesHome()+"/config.yaml ") || !strings.Contains(said, "so the run does not start") {
					t.Errorf("%s: the launch answered %v, saying %q; want it refused naming the file", name, err, said)
				}
				if got := ownConfig(paths); got != before {
					t.Errorf("%s: the refused launch leaves %q, want %q", name, got, before)
				}
			}
		})
	}
}

// A FILE OF THE HERMES HOME LINKED TO A DISK THAT IS NOT MOUNTED REFUSES THE RUN,
// naming it, its session store, its config.yaml or its .env: the directory it leads
// into is not there, so the file is not known to be none. One missing from a directory
// that is there is none, and the run starts.
//
// Mutation: ask only whether the box can follow the link's own directory.
func TestAHermesFileOnADiskNotMountedRefusesTheRun(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			for _, file := range []string{"state.db", "config.yaml", ".env"} {
				paths, disk := Paths{Home: t.TempDir()}, t.TempDir()
				if err := errors.Join(os.MkdirAll(paths.HermesHome(), 0o700), os.MkdirAll(paths.WorkDir(), 0o700)); err != nil {
					t.Fatal(err)
				}
				link(t, disk+"/person/"+file, paths.HermesHome()+"/"+file)
				_, said, err := settleHermesHome(t, sh.argv, paths)
				if err == nil || !strings.Contains(said, paths.HermesHome()+"/"+file+" is a link this box cannot follow, so the run does not start") {
					t.Errorf("%s: the launch answered %v, saying %q; want it refused naming the file", file, err, said)
				}
				if err := os.Mkdir(disk+"/person", 0o700); err != nil {
					t.Fatal(err)
				}
				if home, _ := settled(t, sh.argv, paths); home != paths.HermesRunHome() {
					t.Errorf("%s: with its directory there the run runs in %q, want a home of its own", file, home)
				}
			}
		})
	}
}

// A HERMES HOME THE BOX CANNOT FOLLOW JUST NOW COSTS IT NOTHING IT KEEPS, as
// where the disk it lies on is not mounted: the launch is refused naming the
// link before the box's own home, a gateway's file there or the index of its
// sessions is touched, and the next one, the link's target back, finds the
// session it kept.
//
// Mutation: take a link that cannot be followed for a home in the box, whose
// own home goes before the refusal.
func TestABoxsOwnHermesHomeOutlivesALinkThatLeadsNowhere(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			paths, person := linkedHermesHome(t, map[string]string{"config.yaml": "the person's\n"})
			settled(t, sh.argv, paths)
			kept := map[string]string{paths.HermesStateDB(): "the box's store", paths.HermesGatewayPID(): "{}",
				paths.HermesSessions(): "a session\n", paths.HermesSearchedHeld(): "what it holds\n"}
			for at, body := range kept {
				putAt(t, at, body)
			}
			keeps := func(when string) {
				t.Helper()
				for at, body := range kept {
					if got := readAt(at); got != body {
						t.Errorf("%s %s reads %q, want %q", when, at, got, body)
					}
				}
			}
			if err := os.Rename(person, person+".away"); err != nil {
				t.Fatal(err)
			}
			if _, said, err := settleHermesHome(t, sh.argv, paths); err == nil ||
				!strings.Contains(said, paths.HermesHome()+" is a link this box cannot follow, so the run does not start") {
				t.Errorf("the launch answered %v, saying %q; want it refused naming the link", err, said)
			}
			keeps("after the refusal")
			if err := os.Rename(person+".away", person); err != nil {
				t.Fatal(err)
			}
			if home, _ := settled(t, sh.argv, paths); home != paths.HermesRunHome() {
				t.Errorf("the next run runs in %q, want the box's own home", home)
			}
			keeps("with the link's target back")
		})
	}
}

// ONE FILE OF THE HERMES HOME LEADING OUT OF THE BOX GIVES THE RUN A HOME OF ITS
// OWN TOO, its session store, its config.yaml or its .env: the gateway of the
// home it leaves is stopped, what was kept of that store and its plugin goes,
// and what the link leads to is as it was. One that stays in the box, though
// through a link, gives it none, and one the box cannot follow refuses the run
// before the box's own home is touched.
//
// Mutations, each red: ask `.hermes` alone; drop one of the three; leave the
// gateway; take a link that cannot be followed for one in the box.
func TestAHermesFileLinkedOutOfTheBoxGivesTheRunAHomeOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			for _, name := range []string{"state.db", "config.yaml", ".env"} {
				paths := Paths{Home: t.TempDir()}
				at, out := paths.HermesHome()+"/"+name, filepath.Join(t.TempDir(), name)
				putAt(t, out, "theirs")
				putAt(t, paths.Home+"/dotfiles/"+name, "the box's")
				link(t, "../dotfiles/"+name, at)
				if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
					t.Fatal(err)
				}
				if home, _ := settled(t, sh.argv, paths); home != paths.HermesHome() {
					t.Errorf("%s a link in the box: the run runs in %q, want %s", name, home, paths.HermesHome())
				}
				kept := []string{paths.HermesSessions(), paths.HermesSearchedHeld()}
				for _, record := range kept {
					putAt(t, record, "of the box's home")
				}
				relink := func(to string) {
					t.Helper()
					if err := os.Remove(at); err != nil {
						t.Fatal(err)
					}
					link(t, to, at)
				}
				relink(out)
				settle := "endgw() { echo stopped >&2; }\n" + hermesOwnHome(paths)
				home, said, err := settleWith(t, sh.argv, paths, settle)
				if err != nil || home != paths.HermesRunHome() || !strings.Contains(said, "stopped") {
					t.Errorf("%s a link out of the box: the run runs in %q, saying %q (%v); want its own, the gateway it leaves stopped",
						name, home, said, err)
				}
				for _, record := range kept {
					if got := readAt(record); got != "" {
						t.Errorf("%s a link out of the box: %s reads %q, want none", name, record, got)
					}
				}
				if got := readAt(out); got != "theirs" {
					t.Errorf("what %s leads to reads %q, want it as it was", name, got)
				}
				putAt(t, paths.HermesStateDB(), "the box's store")
				relink(name)
				_, said, err = settleHermesHome(t, sh.argv, paths)
				if err == nil || !strings.Contains(said, at+" is a link this box cannot follow, so the run does not start") {
					t.Errorf("%s a link to itself: the launch answered %v, saying %q; want it refused naming the link", name, err, said)
				}
				if got := readAt(paths.HermesStateDB()); got != "the box's store" {
					t.Errorf("%s a link to itself: the box's store reads %q, want it kept", name, got)
				}
			}
		})
	}
}

// HERMES'S OWN PROGRAMS ARE LINKED WHERE THE LINKED HOME HOLDS THEM, so a run's
// start prepares none again, and not where it holds none, with what a memory
// provider, a local model and the like keep there alike; its `installs` not
// where that home has profiles, whose plugins Hermes picks the environment there
// by, so a run's start changes it for nobody.
//
// Mutations, each red: link neither, or drop a name; link one that is not
// there; link `installs` beside profiles; keep a link once its directory is gone.
func TestARunsOwnHermesHomeSharesTheProgramsInstalledInTheLinkedHome(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			paths, person := linkedHermesHome(t, map[string]string{"config.yaml": ""})
			linked := func() (got []string) {
				home, _ := settled(t, sh.argv, paths)
				for _, dir := range []string{"installs", "tools"} {
					if to, err := os.Readlink(home + "/" + dir); err == nil {
						got = append(got, dir+" to "+strings.TrimPrefix(to, paths.HermesHome()+"/"))
					}
				}
				return got
			}
			if got := linked(); got != nil {
				t.Errorf("a linked home with no programs has the run link %v", got)
			}
			putAt(t, person+"/installs/key/facts.json", "{}")
			putAt(t, person+"/tools/uv", "")
			if got, want := linked(), []string{"installs to installs", "tools to tools"}; !slices.Equal(got, want) {
				t.Errorf("the run links %v, want %v", got, want)
			}
			putAt(t, person+"/profiles/work/config.yaml", "")
			if got, want := linked(), []string{"tools to tools"}; !slices.Equal(got, want) {
				t.Errorf("beside profiles the run links %v, want %v", got, want)
			}
			if err := os.RemoveAll(person + "/tools"); err != nil {
				t.Fatal(err)
			}
			if got := linked(); got != nil {
				t.Errorf("with the programs gone the run links %v, want none", got)
			}
			for _, name := range []string{"honcho.json", "mem0.json", "supermemory.json", "hindsight/config.json", "byterover/one",
				"models/one.gguf", "runtimes/llamacpp/server.json", "npmrc", "lsp/bin/gopls", "auth/google_oauth.json",
				"home/.gitconfig", "scripts/job.py", "relay-plugins.toml", "context_length_cache.yaml", "context_length_cache.yaml.lock"} {
				putAt(t, filepath.Join(person, name), "theirs")
				home, _ := settled(t, sh.argv, paths)
				if got := readAt(filepath.Join(home, name)); got != "theirs" {
					t.Errorf("the run's own %s reads %q, want the linked home's", name, got)
				}
			}
		})
	}
}

// A SIGN-IN WHOSE WRITER REPLACES ITS LINK STAYS THE LINKED HOME'S: the Google
// skill's, which a refresh in a run leaves as a file in the box, is linked anew
// at the next launch, and goes from the box once the linked home has none. One
// made in the box while the linked home has none stays in the box.
//
// Mutations, each red: link it only where the box has none; keep the box's file
// once the linked home's is gone; remove one the box made itself.
func TestASignInARunReplacedIsTheLinkedHomesAgain(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			const name = "google_token.json"
			paths, person := linkedHermesHome(t, map[string]string{name: "theirs"})
			replace := func(body string) {
				t.Helper()
				putAt(t, paths.HermesRunHome()+"/next", body)
				if err := os.Rename(paths.HermesRunHome()+"/next", paths.HermesRunHome()+"/"+name); err != nil {
					t.Fatal(err)
				}
			}
			reads := func(when, want string) {
				t.Helper()
				home, _ := settled(t, sh.argv, paths)
				if got := readAt(home + "/" + name); got != want {
					t.Errorf("%s the run's sign-in reads %q, want %q", when, got, want)
				}
			}
			reads("at first", "theirs")
			replace("refreshed in the box")
			reads("after a run refreshed it", "theirs")
			replace("refreshed again")
			if err := os.Remove(filepath.Join(person, name)); err != nil {
				t.Fatal(err)
			}
			reads("once the linked home has none", "")
			replace("the box's own")
			reads("made in the box", "the box's own")
			reads("at the launch after", "the box's own")
			putAt(t, filepath.Join(person, name), "theirs anew")
			reads("once the linked home has one again", "theirs anew")
		})
	}
}

// A LINKED HERMES HOME THE RUN CANNOT BE JOINED TO REFUSES THE RUN BY NAME,
// rather than starting it with half a sign-in: here one with no `shared`, which
// takes no new directory.
//
// Mutation: go on where a directory cannot be made, and the run starts.
func TestALinkedHermesHomeThatTakesNoDirectoryRefusesTheRun(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{"auth.json": "{}"}
			for _, dir := range hermesLinkedDirs {
				if dir != "shared" {
					files[dir+"/x"] = ""
				}
			}
			paths, person := linkedHermesHome(t, files)
			if err := os.Chmod(person, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(person, 0o700) })
			_, said, err := settleHermesHome(t, sh.argv, paths)
			if err == nil || !strings.Contains(said, paths.HermesHome()+" has no shared") || !strings.Contains(said, "so the run does not start") {
				t.Errorf("the launch answered %v, saying %q; want it refused naming shared", err, said)
			}
		})
	}
}

// ownGatewayAsked runs script, a part of a run's, against the stand-in Hermes
// whose modules moved replaces, with a Hermes home holding files, one of the
// run's own where linked, what the home it is linked from holds, is not nil; and
// answers what it said and how it ended, the two homes as <home> and <linked>.
func ownGatewayAsked(t *testing.T, linked, files, moved map[string]string, env []string, script func(Paths) string) (string, error) {
	t.Helper()
	sh := boxShellsHere(t)[0]
	bin, paths := hermesLauncherStandIn(t), Paths{Home: t.TempDir()}
	for rel, body := range moved {
		putAt(t, filepath.Join(bin, "py", rel), body)
	}
	putAt(t, paths.HermesCarry(), string(hermesCarryScript))
	for rel, body := range files {
		putAt(t, filepath.Join(paths.HermesHome(), rel), body)
	}
	hhown := ""
	if linked != nil {
		hhown = t.TempDir()
	}
	for rel, body := range linked {
		putAt(t, filepath.Join(hhown, rel), body)
	}
	cmd := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), "-c", //nolint:gosec // the script under test
		"n=0.23.3\nhhown="+shellword.Quote(hhown)+"\n"+hermesCarryRun(paths)+script(paths))...)
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"HERMES_HOME="+paths.HermesHome(), "HERMES_MANAGED_DIR="+paths.HermesManaged())
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	said := strings.ReplaceAll(string(out), paths.HermesHome(), "<home>")
	if hhown != "" {
		said = strings.ReplaceAll(said, hhown, "<linked>")
	}
	return said, err
}

// A RUN WHOSE OWN GATEWAY WOULD CONNECT A CHAT PLATFORM ALL THE SAME IS REFUSED,
// naming it and each setting it comes from, a file's key, the linked home's with
// the copy of it, or a variable's name and place, never a value: here with a managed scope that states none off, as
// on a release that read the statement no more. In a home in the box it is no
// reason.
//
// Mutations, each red: drop the look; name no setting, or the copy alone; give a block's or a
// variable's value; name every variable of the environment.
func TestARunWhoseOwnGatewayWouldConnectAChatPlatformIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		files map[string]string
		env   []string
		said  string
	}{
		"a file's key": {files: map[string]string{"config.yaml": `{"platforms": {"telegram": {"enabled": true, "token": "s3cret"}}}`},
			said: "telegram (platforms.telegram.enabled in <home>/config.yaml (a copy of <linked>/config.yaml))"},
		"a variable in .env": {files: map[string]string{"config.yaml": `{}`, ".env": "TELEGRAM_BOT_TOKEN=s3cret\n"},
			said: "telegram (TELEGRAM_BOT_TOKEN in <home>/.env)"},
		"a variable of the run": {files: map[string]string{"config.yaml": `{}`}, env: []string{"SLACK_BOT_TOKEN=s3cret"},
			said: "slack (SLACK_BOT_TOKEN in the run's environment)"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, own := range []bool{true, false} {
				linked := tc.files
				if !own {
					linked = nil
				}
				out, err := ownGatewayAsked(t, linked, tc.files, nil, tc.env, func(Paths) string { return hermesQuiet })
				if !own {
					if err != nil || out != "" {
						t.Errorf("in a home in the box the launch answered %v, saying %q; want it to go on", err, out)
					}
					continue
				}
				if err == nil || !strings.Contains(out, "would connect to the chat platforms "+tc.said+", and") || strings.Contains(out, "s3cret") {
					t.Errorf("the launch answered %v, saying %q; want it refused naming %s and no value", err, out, tc.said)
				}
			}
		})
	}
}

// NO ANSWER ABOUT THE CHAT PLATFORMS REFUSES A RUN WITH A GATEWAY OF ITS OWN,
// whether Hermes's names cannot be read where the overlay states each off, or
// its own loader fails where the launch asks what is left. A home in the box is
// asked neither. The refusal names the release and the ways out.
//
// Mutations, each red: let the overlay go on without the names; take no answer
// for none; end on the overlay's own sentence.
func TestARunWhoseOwnGatewaysPlatformsCannotBeReadIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		moved  string
		script func(Paths) string
	}{
		"the names": {moved: "gateway/platform_registry.py",
			script: func(p Paths) string { return hermesInstallOverlay(p, p.HermesOverlay(), "", nil, nil) }},
		"what is left": {moved: "gateway/config.py",
			script: func(Paths) string { return hermesQuiet }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, own := range []bool{true, false} {
				config := map[string]string{"config.yaml": `{}`}
				linked := config
				if !own {
					linked = nil
				}
				out, err := ownGatewayAsked(t, linked, config, map[string]string{tc.moved: "raise RuntimeError('moved')\n"}, nil,
					func(p Paths) string {
						putAt(t, p.HermesOverlay(), `{}`)
						return tc.script(p)
					})
				said := strings.Contains(out, "Hermes Agent 0.23.3 could not be asked which chat platforms") &&
					strings.Contains(out, "Keep this box's Hermes home in the box") && strings.Contains(out, "install a Hermes Agent release that answers")
				if refused := err != nil && said; refused != own || (!own && err != nil) {
					t.Errorf("in a home of its own %v the launch answered %v, saying %q; want it refused: %v", own, err, out, own)
				}
			}
		})
	}
}

// A TOOLSET OFF IN THE LINKED HOME'S config.yaml IS OFF IN EVERY RUN, whatever a
// run set in the copy of its own, and whether or not the run disables one itself;
// as a list or as the string `hermes config set` writes. A machine's managed
// scope that states the list stands in place of the home's, as Hermes reads it.
//
// Mutations, each red: read the copy alone; state the list only where the run
// disables one; put the linked home's beside the machine's; drop a string.
func TestAToolsetOffInTheLinkedHermesHomeIsOffInEveryRun(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		linked, copied, machine, run string
		want                         []string
	}{
		"gone from the copy": {linked: `{"agent": {"disabled_toolsets": ["moa"]}}`, copied: `{}`,
			run: `{"agent": {"disabled_toolsets": ["browser"]}}`, want: []string{"moa", "browser"}},
		"a run that disables none": {linked: `{"agent": {"disabled_toolsets": ["moa"]}}`, copied: `{"agent": {"max_turns": 9}}`,
			run: `{}`, want: []string{"moa"}},
		"one more in the copy": {linked: `{"agent": {"disabled_toolsets": ["moa"]}}`, copied: `{"agent": {"disabled_toolsets": ["tts", "moa"]}}`,
			run: `{"agent": {"disabled_toolsets": ["browser"]}}`, want: []string{"tts", "moa", "browser"}},
		"a string": {linked: `{"agent": {"disabled_toolsets": "[\"moa\", \"web\"]"}}`, copied: `{"agent": {"disabled_toolsets": "tts"}}`,
			run: `{"agent": {"disabled_toolsets": ["browser"]}}`, want: []string{"tts", "moa", "web", "browser"}},
		"the machine's list": {linked: `{"agent": {"disabled_toolsets": ["moa"]}}`, copied: `{}`,
			machine: `{"agent": {"disabled_toolsets": ["homeassistant"]}}`,
			run:     `{"agent": {"disabled_toolsets": ["browser"]}}`, want: []string{"homeassistant", "browser"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, err := ownGatewayAsked(t, map[string]string{"config.yaml": tc.linked}, map[string]string{"config.yaml": tc.copied}, nil, nil,
				func(p Paths) string {
					putAt(t, p.HermesOverlayStaged(), tc.run)
					install := hermesInstallOverlay(p, p.HermesOverlayStaged(), "", nil, nil)
					if tc.machine != "" {
						install = `d=$(dirname "$(command -v hermes)")/etc-hermes; mkdir -p "$d"; printf %s ` + shellword.Quote(tc.machine) +
							` > "$d/config.yaml"` + "\n" + install
					}
					return install + "cat " + shellword.Quote(p.HermesOverlay())
				})
			var overlay struct {
				Agent struct {
					Disabled []string `json:"disabled_toolsets"`
				} `json:"agent"`
			}
			if err != nil || json.Unmarshal([]byte(out), &overlay) != nil || !slices.Equal(overlay.Agent.Disabled, tc.want) {
				t.Errorf("the run's overlay reads %s (%v), want the toolsets %v off", out, err, tc.want)
			}
		})
	}
}

// A TOOLSET THE HERMES HOME SWITCHES OFF STAYS OFF ONCE A SAVE DROPPED IT, and the
// run's record says so: Hermes leaves every key the run's overlay states out of what it
// saves. One `hermes tools enable` turned on stays on and is named, with what it covers,
// whatever another platform's list named before, and so does one a list written since
// leaves out, an empty one too; a key taken out by hand reads as a save's.
// tools.tool_search.enabled is kept likewise, and a machine's managed scope replaces both.
//
// Mutations, each red: keep nothing, or only where the run states a list; take an empty
// list for none; hold a toolset off that platform_toolsets names since, or let go of one it
// named before, that shares a tool with one switched on, or whose tools Hermes knows none
// of; judge the platforms as one; leave off what one switched on covers; name none that went
// on, or one the run or linked home keeps off; put the box's beside the machine's.
func TestAToolsetASaveDroppedStaysOff(t *testing.T) {
	t.Parallel()
	const own, saved = `{"agent": {"disabled_toolsets": ["moa", "tts"]}, "platform_toolsets": {"cli": ["web", "tts"]}, "tools": {"tool_search": {"enabled": "on"}}}`,
		`{"platform_toolsets": {"cli": ["web", "tts"]}, "mcp_servers": {"extra": {}}}`
	const tools = `def _disabled_entry_tools(name):
    return {"web": {"web_search", "web_extract"}, "search": {"web_search"}, "gone": set()}.get(name, {name})
`
	const noWeb, web = `{"agent": {"disabled_toolsets": ["web", "search", "tts"]}, "platform_toolsets": {"cli": ["tts"]}}`,
		`{"platform_toolsets": {"cli": ["tts", "web"]}}`
	const browser, both = `{"agent": {"disabled_toolsets": ["browser"]}, "tools": {"tool_search": {"enabled": "off"}}}`, "moa, tts stay off"
	for name, tc := range map[string]struct {
		then            []string // the home's config.yaml at each later launch
		run, machine    string
		want            []string
		search, said    string
		on              string // what the record says went on
		notSaid, linked bool
		moved           bool // the release keeps no word for an entry's tools
	}{
		"hermes mcp add":          {then: []string{saved}, want: []string{"moa", "tts", "browser"}, search: "off", said: both},
		"two launches later":      {then: []string{saved, saved}, want: []string{"moa", "tts", "browser"}, search: "off", said: both},
		"a run that states none":  {then: []string{saved}, run: `{}`, want: []string{"moa", "tts"}, search: "on", said: "tools.tool_search.enabled, which stays \"on\""},
		"hermes tools enable moa": {then: []string{`{"platform_toolsets": {"cli": ["moa", "web", "tts"]}}`}, want: []string{"tts", "browser"}, search: "off", said: "so tts stays off", on: "moa"},
		"enabled where another platform names it": {then: []string{
			`{"agent": {"disabled_toolsets": ["moa", "tts"]}, "platform_toolsets": {"telegram": ["moa"], "cli": ["web", "tts"]}}`,
			`{"platform_toolsets": {"telegram": ["moa"], "cli": ["moa", "web", "tts"]}}`,
		}, want: []string{"tts", "browser"}, search: "off", said: "so tts stays off", on: "moa"},
		"enabled with one it covers": {then: []string{noWeb, web}, want: []string{"tts", "browser"}, search: "off", said: "so tts stays off", on: "web, search"},
		"covered, by a release that cannot say so": {then: []string{noWeb, web}, moved: true, want: []string{"search", "tts", "browser"}, search: "off",
			said: "so search, tts stay off", on: "web"},
		"enabled, off in the run": {then: []string{`{"agent": {"disabled_toolsets": ["browser", "tts"]}}`, `{"platform_toolsets": {"cli": ["browser"]}}`},
			want: []string{"tts", "browser"}, search: "off", said: "so tts stays off"},
		"enabled, off in the linked home": {then: []string{`{"platform_toolsets": {"cli": ["moa", "web", "tts"]}}`}, linked: true,
			want: []string{"moa", "tts", "browser"}, search: "off", notSaid: true},
		"enabled, sharing a tool with one off": {then: []string{noWeb, `{"platform_toolsets": {"cli": ["tts", "search"]}}`},
			want: []string{"web", "tts", "browser"}, search: "off", said: "so web, tts stay off", on: "search"},
		"one Hermes knows no tools of": {then: []string{`{"agent": {"disabled_toolsets": ["gone", "web"]}}`, web},
			want: []string{"gone", "browser"}, search: "off", said: "so gone stays off", on: "web"},
		"enabled, then a save":      {then: []string{`{"platform_toolsets": {"cli": ["moa", "tts"]}}`, `{"platform_toolsets": {"cli": ["moa", "tts"]}, "model": "m"}`}, want: []string{"tts", "browser"}, search: "off", said: "so tts stays off"},
		"an empty list":             {then: []string{`{"agent": {"disabled_toolsets": []}}`, saved}, want: []string{"browser"}, search: "off", notSaid: true},
		"a list without it":         {then: []string{`{"agent": {"disabled_toolsets": ["tts"]}, "platform_toolsets": {"cli": ["web", "tts"]}}`, saved}, want: []string{"tts", "browser"}, search: "off", said: "so tts stays off"},
		"the key taken out by hand": {then: []string{`{"platform_toolsets": {"cli": ["web", "tts"]}}`}, want: []string{"moa", "tts", "browser"}, search: "off", said: "write that list there without it, [] where none is left"},
		"nothing dropped":           {then: []string{own}, want: []string{"moa", "tts", "browser"}, search: "off", notSaid: true},
		"the machine's list": {then: []string{saved}, machine: `{"agent": {"disabled_toolsets": ["homeassistant"]}, "tools": {"tool_search": {"enabled": "auto"}}}`,
			run: `{}`, want: []string{"homeassistant"}, search: "auto", notSaid: true},
		"off in the linked home too": {then: []string{saved}, linked: true, want: []string{"moa", "tts", "browser"}, search: "off", notSaid: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run, linked := tc.run, map[string]string(nil)
			if run == "" {
				run = browser
			}
			if tc.linked {
				linked = map[string]string{"config.yaml": own}
			}
			modules := map[string]string{"hermes_cli/tools_config.py": tools}
			if tc.moved {
				modules["hermes_cli/tools_config.py"] = ""
			}
			out, err := ownGatewayAsked(t, linked, map[string]string{"config.yaml": own}, modules, nil, func(p Paths) string {
				putAt(t, p.HermesOverlayStaged()+".run", run)
				q := shellword.Quote
				staged, config := q(p.HermesOverlayStaged()), q(p.HermesHome()+"/config.yaml")
				script := ""
				if tc.machine != "" {
					script = `d=$(dirname "$(command -v hermes)")/etc-hermes; mkdir -p "$d"; printf %s ` + q(tc.machine) + ` > "$d/config.yaml"` + "\n"
				}
				launch := "unc=; cp " + staged + ".run " + staged + "\n" + hermesInstallOverlay(p, p.HermesOverlayStaged(), "", nil, nil)
				script += launch
				for _, saves := range tc.then {
					script += "printf %s " + q(saves) + " > " + config + "\n" + launch
				}
				return script + `echo; printf 'RECORD %s\n' "$unc"; cat ` + q(p.HermesOverlay())
			})
			said, overlay, _ := strings.Cut(out[strings.LastIndex(out, "RECORD ")+1:], "\n")
			var got struct {
				Agent struct {
					Disabled []string `json:"disabled_toolsets"`
				} `json:"agent"`
				Tools struct {
					Search struct {
						Enabled string `json:"enabled"`
					} `json:"tool_search"`
				} `json:"tools"`
			}
			if err != nil || json.Unmarshal([]byte(overlay), &got) != nil || !slices.Equal(got.Agent.Disabled, tc.want) || got.Tools.Search.Enabled != tc.search {
				t.Errorf("the run's overlay reads %s (%v), want the toolsets %v off and tool search %q", out, err, tc.want, tc.search)
			}
			if dropped := strings.Contains(said, "no longer holds"); dropped == tc.notSaid || !strings.Contains(said, tc.said) {
				t.Errorf("the run's record says %q, want %q in it, or nothing dropped: %v", said, tc.said, tc.notSaid)
			}
			if on := tc.on + " went on since the box's last run"; strings.Contains(said, "went on") != (tc.on != "") || tc.on != "" && !strings.Contains(said, on) {
				t.Errorf("the run's record says %q, want what went on: %q", said, tc.on)
			}
		})
	}
}

// A TOOLSET STAYS OFF BY WHICHEVER READER OF A config.yaml HERMES HAS LEFT, the one of
// that file or the YAML one, where a release moved the other: one the linked home
// switches off, and one a save dropped from the run's own.
//
// Mutation: read by either reader alone.
func TestAToolsetStaysOffWhereHermesMovedAReader(t *testing.T) {
	t.Parallel()
	py := hermesLauncherStandIn(t) + "/py"
	config, reads := readAt(py+"/hermes_cli/config.py"), readAt(py+"/hermes_yaml.py")
	for name, moved := range map[string]map[string]string{
		"none":       nil,
		"the file's": {"hermes_cli/config.py": strings.ReplaceAll(config, "read_user_config_raw", "moved_read_user_config_raw")},
		"the YAML one": {"hermes_yaml.py": "raise ImportError('moved')\n", "moved_yaml.py": reads,
			"hermes_cli/config.py": strings.Replace(config, "import hermes_yaml\n", "import moved_yaml as hermes_yaml\n", 1)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, err := ownGatewayAsked(t, map[string]string{"config.yaml": `{"agent": {"disabled_toolsets": ["moa"]}}`},
				map[string]string{"config.yaml": `{"agent": {"disabled_toolsets": ["tts"]}}`}, moved, nil, func(p Paths) string {
					q := shellword.Quote
					staged := q(p.HermesOverlayStaged())
					launch := "printf '{}' > " + staged + "\n" + hermesInstallOverlay(p, p.HermesOverlayStaged(), "", nil, nil)
					return launch + "printf '{}' > " + q(p.HermesHome()+"/config.yaml") + "\n" + launch + "printf 'OVERLAY '; cat " + q(p.HermesOverlay())
				})
			_, written, _ := strings.Cut(out, "OVERLAY ")
			var overlay struct {
				Agent struct {
					Disabled []string `json:"disabled_toolsets"`
				} `json:"agent"`
			}
			if err != nil || json.Unmarshal([]byte(written), &overlay) != nil || !slices.Equal(overlay.Agent.Disabled, []string{"moa", "tts"}) {
				t.Errorf("the run's overlay reads %s (%v), want moa and tts off", out, err)
			}
		})
	}
}

// askedBox is a box that keeps the last command it was asked to run and runs none.
type askedBox struct {
	sandbox.Sandbox

	home, asked string
	given       sandbox.ExecOptions
}

func (b *askedBox) ID() string { return "asked" }

func (b *askedBox) Home() string { return b.home }

func (b *askedBox) WriteFile(context.Context, string, []byte) error { return nil }

func (b *askedBox) ReadFile(context.Context, string) ([]byte, error) {
	return []byte("a-session 0\n"), nil
}

func (b *askedBox) Exec(_ context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	b.asked, b.given = cmd, opts
	return sandbox.ExecResult{}, errors.New("not run")
}

// NO `hermes` OF THE ENGINE'S RUNS IN THE HOME A LINK LEADS TO, since any one
// writes there, `--version` too: a run's script settles its home first, as a read of
// the release does in a box no run has a home in yet, and one after a run, a
// save, a read of the session's record and a count of its requests, asked
// outside the script, run in the home the box's last run had. A Hermes home in
// the box is the one each runs in. A read of the release asks in a home of its own
// besides ([hermesReleaseShell]).
//
// Mutations, each red: read the release before the home is settled, in a script or by
// itself; run any of the others under the home the box pins.
func TestNoHermesCommandRunsInTheHomeALinkLeadsTo(t *testing.T) {
	t.Parallel()
	for _, linked := range []bool{true, false} {
		sh := boxShellsHere(t)[0]
		paths := Paths{Home: t.TempDir()}
		want := paths.HermesHome()
		if linked {
			paths, _ = linkedHermesHome(t, nil)
			want = paths.HermesRunHome()
		}
		box := &askedBox{home: paths.Home}
		asked := func(ask func() error) string {
			t.Helper()
			if err := ask(); err == nil || box.asked == "" {
				t.Fatalf("the box was asked %q (%v)", box.asked, err)
			}
			return box.asked
		}
		// A stand-in in the box's own bin, which a login shell's profile leaves first.
		bin, log := paths.BinDir(), filepath.Join(t.TempDir(), "log")
		if err := os.MkdirAll(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		release := asked(func() error { _, _, err := releaseIn(t.Context(), box, Hermes{}, Hermes{}); return err })
		names := asked(func() error { _, err := (Hermes{}).providerIDs(t.Context(), box, []string{"x"}); return err })
		writeHostProgram(t, bin+"/hermes", []byte("#!/bin/sh\nprintf '%s\\n' \"$HERMES_HOME\" >> "+shellword.Quote(log)+"\nexit 1\n"), 0o700)
		for _, command := range []struct{ name, script string }{
			{"the release, before any run", release},
			{"whose a name is, before any run", names},
			{"a run", hermesScript(sandbox.RunRequest{}, Session{ID: "a-session"}, paths, hermesRunTimes())},
			{"a save", hermesOnDemand(paths, "a-session", paths.SessionStaging(), paths.SessionCapture())},
			{"the record", asked(func() error { _, err := hermesRecordDump(t.Context(), box, "a-session"); return err })},
			{"the count", asked(func() error { _, _, err := (Hermes{}).storeRequests(t.Context(), box, paths); return err })},
			{"the release", release},
		} {
			_ = os.Remove(log)
			cmd := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), scriptFile(t, noHermesPackages(command.script)))...) //nolint:gosec // the script under test
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "HOME="+paths.Home, "HERMES_HOME="+paths.HermesHome())
			out, _ := cmd.CombinedOutput() // each fails, as its hermes does
			homes := slices.DeleteFunc(strings.Fields(readAt(log)), func(home string) bool { return home == paths.HermesReleaseHome() })
			if len(homes) == 0 || slices.ContainsFunc(homes, func(home string) bool { return home != want }) {
				t.Errorf("a home linked out of the box %v, %s: hermes ran in %q, want %s: %s", linked, command.name, homes, want, out)
			}
			putAt(t, paths.HermesStateDB(), "a store")
		}
	}
}

// A READ OF THE RELEASE REFUSES A HERMES HOME THE BOX CANNOT FOLLOW AS A RUN DOES,
// naming the link before any `hermes` starts, which would write where the link
// happens to lead.
//
// Mutation: read the release without settling the home its runs have.
func TestAReadOfTheReleaseRefusesAHermesHomeTheBoxCannotFollow(t *testing.T) {
	t.Parallel()
	for name, plant := range map[string]func(paths Paths) string{
		"the home, a link to itself": func(paths Paths) string {
			link(t, paths.HermesHome(), paths.HermesHome())
			return paths.HermesHome()
		},
		"its .env, on a disk not mounted": func(paths Paths) string {
			putAt(t, paths.HermesHome()+"/config.yaml", "")
			link(t, t.TempDir()+"/person/.env", paths.HermesHome()+"/.env")
			return paths.HermesHome() + "/.env"
		},
	} {
		sh, paths := boxShellsHere(t)[0], Paths{Home: t.TempDir()}
		box, bin, log := &askedBox{home: paths.Home}, paths.BinDir(), filepath.Join(t.TempDir(), "log")
		if _, _, err := releaseIn(t.Context(), box, Hermes{}, Hermes{}); err == nil || box.asked == "" {
			t.Fatalf("the box was asked %q (%v)", box.asked, err)
		}
		if err := os.MkdirAll(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		writeHostProgram(t, bin+"/hermes", []byte("#!/bin/sh\necho ran >> "+shellword.Quote(log)+"\nexit 1\n"), 0o700)
		at := plant(paths)
		for asker, script := range map[string]string{
			"the release": box.asked,
			"a run":       hermesScript(sandbox.RunRequest{}, Session{ID: "a-session"}, paths, hermesRunTimes()),
		} {
			cmd := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), scriptFile(t, noHermesPackages(script)))...) //nolint:gosec // the script under test
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "HOME="+paths.Home, "HERMES_HOME="+paths.HermesHome())
			said, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(said), at+" is a link this box cannot follow, so the run does not start") {
				t.Errorf("%s, %s: answered %v, saying %s; want it refused naming %s", name, asker, err, said, at)
			}
			if ran := readAt(log); ran != "" {
				t.Errorf("%s, %s: hermes ran before the refusal: %s", name, asker, said)
			}
		}
	}
}

// A READ OF THE RELEASE LEAVES THE HOME A BOX'S RUNS HAVE AS IT IS, since one may work
// there: a linked config.yaml that changed since, or a link that leads nowhere for
// now, is the next run's to settle. It is that home Hermes starts in, and that is
// asked last, for a Hermes that answers in no home of the question's own.
//
// Mutations, each red: settle the home at every read; leave that home unasked.
func TestAReadOfTheReleaseLeavesTheHomeARunHas(t *testing.T) {
	t.Parallel()
	sh := boxShellsHere(t)[0]
	paths, person := linkedHermesHome(t, map[string]string{"config.yaml": "a: 1\n"})
	settled(t, sh.argv, paths)
	box, log := &askedBox{home: paths.Home}, filepath.Join(t.TempDir(), "log")
	if _, _, err := releaseIn(t.Context(), box, Hermes{}, Hermes{}); err == nil || box.asked == "" {
		t.Fatalf("the box was asked %q (%v)", box.asked, err)
	}
	if err := os.MkdirAll(paths.BinDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	writeHostProgram(t, paths.BinDir()+"/hermes", []byte("#!/bin/sh\n[ \"$HERMES_HOME\" != "+shellword.Quote(paths.HermesReleaseHome())+" ] || exit 1\n"+
		"printf '%s\\n' \"$HERMES_HOME\" >> "+shellword.Quote(log)+"\necho 'Hermes Agent v0.23.3'\n"), 0o700)
	putAt(t, person+"/config.yaml", "a: 2\n")
	before := ownConfig(paths)
	for _, when := range []string{"the linked file changed", "the link leads nowhere"} {
		_ = os.Remove(log)
		cmd := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), "-c", noHermesPackages(box.asked))...) //nolint:gosec // the script under test
		cmd.Env = append(os.Environ(), "HOME="+paths.Home, "HERMES_HOME="+paths.HermesHome())
		said, err := cmd.CombinedOutput()
		if ran, want := strings.Fields(readAt(log)), []string{paths.HermesRunHome(), paths.HermesRunHome()}; err != nil || !slices.Equal(ran, want) {
			t.Errorf("%s: the read ended %v, hermes run in %q, want the run's own home, started and asked: %s", when, err, ran, said)
		}
		if got := ownConfig(paths); got != before {
			t.Errorf("%s: the read leaves %q, want %q", when, got, before)
		}
		if err := os.RemoveAll(person); err != nil {
			t.Fatal(err)
		}
	}
}

// A LAUNCH NEVER STOPS THE GATEWAY OF THE HOME ITS LINK LEADS TO: that home's
// pid file names it, and the run's stop reads its own home's alone.
//
// Mutation: read the pid file at the box's `.hermes`, and the gateway is
// signalled.
func TestALaunchNeverStopsTheGatewayOfTheHomeItsLinkLeadsTo(t *testing.T) {
	t.Parallel()
	sh := boxShellsHere(t)[0]
	paths, person := linkedHermesHome(t, nil)
	signalled := filepath.Join(t.TempDir(), "signalled")
	ready, tell, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ready.Close() }()
	gw := exec.CommandContext(t.Context(), "sh", "-c", `trap 'echo yes > `+shellword.Quote(signalled)+`; exit 0' TERM; echo up >&3; `+
		`while :; do sleep 0.1; done`, "gateway", "run")
	gw.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	gw.ExtraFiles = []*os.File{tell}
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}
	_ = tell.Close()
	t.Cleanup(func() { _ = gw.Process.Kill(); _ = gw.Wait() })
	if _, err := ready.Read(make([]byte, 1)); err != nil {
		t.Fatalf("the stand-in gateway never came up: %v", err)
	}
	putAt(t, filepath.Join(person, "gateway.pid"), `{"pid": `+strconv.Itoa(gw.Process.Pid)+
		`, "kind": "hermes-gateway", "start_time": `+startTime(t, gw.Process.Pid)+`}`)
	script := hermesStopGateway(paths, 5*time.Second) + "endgw\n" + hermesOwnHome(paths) + "endgw\n"
	if out, err := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), "-c", script)...).CombinedOutput(); err != nil { //nolint:gosec // the script under test
		t.Fatalf("the launch: %v: %s", err, out)
	}
	// endgw waits out what it signals, so a signalled gateway has said so.
	if _, err := os.Stat(signalled); err == nil {
		t.Error("the launch stopped the gateway of the home its link leads to")
	}
}
