//go:build unix

package sandbox

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// everythingUnder is every path beneath dir, a directory too, to its mode and
// what it holds.
func everythingUnder(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		var body []byte
		if d.Type().IsRegular() {
			if body, err = os.ReadFile(path); err != nil {
				return err
			}
		}
		out[rel] = info.Mode().String() + " " + string(body)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// hermesLogin is a company login of every file Hermes keeps one in, in a shared
// directory of the case's own: what the box is meant to hold, by its path there.
func hermesLogin(t *testing.T) (files, bodies map[string]string) {
	t.Helper()
	shared := t.TempDir()
	files, bodies = map[string]string{}, map[string]string{".hermes/.env": "COMPANY=1\n",
		".hermes/auth.json": `{"company":true}`, ".hermes/shared/nous_auth.json": `{"company":"copy"}`}
	for rel, body := range bodies {
		files[rel] = filepath.Join(shared, filepath.Base(rel))
		writeFile(t, files[rel], body)
	}
	return files, bodies
}

// THE ENGINE WRITES NO LOGIN THROUGH A HERMES HOME LINKED OUT OF THE BOX: taken with
// a company login of all its files, a box whose `.hermes` is a link leaves the
// directory it leads to as it was, byte for byte and in its listing, when the box is
// taken and when it closes, in either cell on this host. A box whose Hermes home is
// its own holds the whole login, so the case is the link's.
//
// Mutation: write the seed by its joined path, checked by nothing, and the linked
// directory holds the company's login in both cells. TWO GUARDS, so either alone
// still refuses it: the path's check ([hostbox.SafeJoin]) and the home's root.
func TestNoLoginIsWrittenThroughALinkedHermesHome(t *testing.T) {
	t.Parallel()
	for _, cell := range []Placement{Direct, Container} {
		for _, linked := range []bool{true, false} {
			name := string(cell) + ", its own home"
			if linked {
				name = string(cell) + ", linked"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				local := newDirect(t)
				if cell == Container {
					local = &Local{opts: LocalOptions{Placement: Container, Image: "img"}, root: t.TempDir()}
				}
				layout, err := local.layout("box1")
				if err != nil {
					t.Fatal(err)
				}
				for _, dir := range []string{layout.home(), layout.records()} {
					if err := os.MkdirAll(dir, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				if cell == Container {
					local.cli = containerCLI{path: newStateRuntime(t, layout.home(), "running").path}
				}
				madeBy(t, local, layout)
				person := filepath.Join(t.TempDir(), "hermes")
				for rel, body := range map[string]string{".env": "PERSON=1\n", "auth.json": `{"person":true}`, "config.yaml": "model: m\n"} {
					if err := os.MkdirAll(person, 0o700); err != nil {
						t.Fatal(err)
					}
					writeFile(t, filepath.Join(person, rel), body)
				}
				if linked {
					if err := os.Symlink(person, filepath.Join(layout.home(), ".hermes")); err != nil {
						t.Fatal(err)
					}
				}
				before := everythingUnder(t, person)

				files, bodies := hermesLogin(t)
				box, _, err := local.TakeBox(t.Context(), KeptBox{Box: "box1"}, Spec{Placement: cell, TurnID: "t2", CredentialFiles: files})
				if err != nil {
					t.Fatalf("TakeBox: %v", err)
				}
				if got := everythingUnder(t, person); !maps.Equal(got, before) {
					t.Errorf("the directory the link leads to holds %v once the box is taken, want %v", got, before)
				}
				if !linked {
					held := map[string]string{}
					for rel := range bodies {
						raw, err := os.ReadFile(filepath.Join(layout.home(), rel))
						if err != nil {
							t.Fatalf("the box's own Hermes home lacks the login: %v", err)
						}
						held[rel] = string(raw)
					}
					if !maps.Equal(held, bodies) {
						t.Errorf("the box's own Hermes home holds %v, want the whole login %v", held, bodies)
					}
				}
				if err := box.Close(t.Context()); err != nil {
					t.Fatalf("Close: %v", err)
				}
				if got := everythingUnder(t, person); !maps.Equal(got, before) {
					t.Errorf("the directory the link leads to holds %v once the box closed, want %v", got, before)
				}
			})
		}
	}
}

// A RUN IS TOLD WHICH FILES OF THE COMPANY'S LOGIN ITS BOX IS MEANT TO HOLD: those
// the shared login has as it starts, and none where nobody signed in, though its
// entry names every file such a login may keep. One that holds settings and no key,
// as a logout leaves it, is no login; nor is one named whose content cannot be read
// or judged, since the run would speak of a login nothing shows was set. It is told
// of every file that is there too, since the box takes all of them or none.
//
// Mutations, each red: leave them off the runner's request; name every file the
// entry names, or every one that is there; take one that does not read for a login;
// leave a file of settings alone out of the login's files.
func TestARunIsToldTheLoginItsBoxIsMeantToHold(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	files, bodies := hermesLogin(t)
	files[".hermes/unmade"] = filepath.Join(t.TempDir(), "unmade")
	env := map[string]harnessprofile.FileRule{".hermes/.env": {Name: ".env", LoginKeys: []string{"COMPANY"}}}
	signedIn, nobody := launchReq("t-signed-in"), launchReq("t-nobody")
	signedIn.Spec.CredentialFiles, signedIn.Spec.CredentialRules = files, env
	nobody.Spec.CredentialFiles = map[string]string{".hermes/auth.json": filepath.Join(t.TempDir(), "auth.json")}
	reqs := []LaunchRequest{signedIn, nobody}
	for turn, content := range map[string]string{"t-signed-out": "THEME=dark\nCOMPANY=\n", "t-unjudged": "COMPANY=made-up\nno assignment\n"} {
		req := launchReq(turn)
		at := filepath.Join(t.TempDir(), ".env")
		writeFile(t, at, content)
		req.Spec.CredentialFiles, req.Spec.CredentialRules = map[string]string{".hermes/.env": at}, env
		reqs = append(reqs, req)
	}
	unread := launchReq("t-unread")
	unread.Spec.CredentialFiles = map[string]string{".hermes/auth.json": t.TempDir()} // A DIRECTORY, there and no file
	reqs = append(reqs, unread)
	for _, req := range reqs {
		if _, err := rig.launchVia(t.Context(), rig.manager, req); err != nil {
			t.Fatalf("Launch: %v", err)
		}
	}
	started := rig.runner.Started()
	if len(started) != 5 {
		t.Fatalf("%d runs started, want 5", len(started))
	}
	if want := slices.Sorted(maps.Keys(bodies)); !slices.Equal(started[0].Logins, want) {
		t.Errorf("the run was told of %v, want %v", started[0].Logins, want)
	} else if !slices.Equal(started[0].LoginFiles, want) {
		t.Errorf("the run was told its login's files are %v, want %v", started[0].LoginFiles, want)
	}
	for i, run := range started[1:] {
		// A FILE THAT IS THERE is the login's to write, whatever it holds.
		var there []string
		if turn := reqs[i+1].Turn.TurnID; turn == "t-signed-out" || turn == "t-unjudged" {
			there = []string{".hermes/.env"}
		}
		if !slices.Equal(run.LoginFiles, there) {
			t.Errorf("the run of %s was told its login's files are %v, want %v", reqs[i+1].Turn.TurnID, run.LoginFiles, there)
		}
		if len(run.Logins) != 0 {
			t.Errorf("the run of %s was told of %v, want none", reqs[i+1].Turn.TurnID, run.Logins)
		}
	}
}
