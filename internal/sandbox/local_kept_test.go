package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// writeHome writes rel under box's home with body.
func writeHome(t *testing.T, box Sandbox, rel, body string) {
	t.Helper()
	path := filepath.Join(box.Home(), rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

// inHome reports whether rel is under box's home.
func inHome(box Sandbox, rel string) bool {
	_, err := os.Lstat(filepath.Join(box.Home(), rel))
	return err == nil
}

// A KEPT BOX HOLDS NO CREDENTIAL IT WAS HANDED, and a next turn's take writes
// its own logins back. Kept, a direct box loses each login it was seeded with
// (written back to the host first), the run's Gitlet credential, and every file
// of its home holding a value it was handed; its work stays. Taken, its run
// record names the taking turn and it holds that turn's logins.
//
// Mutation: skip dropLogin, skip the scan, or leave the run record naming the
// kept turn at the take, and this goes red.
func TestAKeptBoxHoldsNoCredentialItWasHanded(t *testing.T) {
	t.Parallel()
	shared := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(shared, []byte(`{"token":"first"}`), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	files := map[string]string{".claude/.credentials.json": shared}
	local := newDirect(t)
	spec := Spec{TurnID: "t1", Placement: Direct, CredentialFiles: files, CredentialRules: testRules(files)}
	box, cached, err := local.CreateProvisioned(t.Context(), spec, nil)
	if err != nil || cached != 0 {
		t.Fatalf("CreateProvisioned = %d, %v", cached, err)
	}
	const handed = "handed-token-0123456789"
	writeHome(t, box, GitAccessFile, "gitlet-run-token-0123456789")
	writeHome(t, box, "repo/.env", "API_TOKEN="+handed+"\n")
	writeHome(t, box, "repo/main.go", "package main\n")
	// The harness rotates its login mid-run: the keep writes it back first.
	writeHome(t, box, ".claude/.credentials.json", `{"token":"rotated"}`)

	facts, err := local.KeepBox(t.Context(), box.ID(), []string{handed}, nil)
	if err != nil {
		t.Fatalf("KeepBox: %v", err)
	}
	for _, rel := range []string{".claude/.credentials.json", GitAccessFile, "repo/.env"} {
		if inHome(box, rel) {
			t.Errorf("the kept box still holds %s", rel)
		}
	}
	if !inHome(box, "repo/main.go") {
		t.Error("the kept box lost its work")
	}
	if !slices.Equal(facts.Removed, []string{"repo/.env"}) || facts.Bytes <= 0 {
		t.Errorf("the keep reports removed %v and %d bytes, want repo/.env and its work's size",
			facts.Removed, facts.Bytes)
	}
	key, _, err := local.SetupKey(t.Context(), spec, nil)
	if err != nil || facts.SetupKey != key || facts.ImageID != "" {
		t.Errorf("the keep reports setup key %q and image %q, want %q (%v) and none", facts.SetupKey,
			facts.ImageID, key, err)
	}
	if got, err := os.ReadFile(shared); err != nil || string(got) != `{"token":"rotated"}` {
		t.Errorf("the host's login = %q, %v; want the rotation the box made, written back", got, err)
	}
	if !local.HoldsBox(box.ID()) {
		t.Fatal("the kept box's directory is gone")
	}

	next := Spec{TurnID: "t2", Placement: Direct, CredentialFiles: files, CredentialRules: testRules(files)}
	taken, outcome, err := local.TakeBox(t.Context(), KeptBox{Box: box.ID()}, next)
	if err != nil || outcome != executorkeep.BoxInPlace {
		t.Fatalf("TakeBox = %q, %v; want the box in place", outcome, err)
	}
	if got, err := os.ReadFile(filepath.Join(taken.Home(), ".claude", ".credentials.json")); err != nil ||
		string(got) != `{"token":"rotated"}` {
		t.Errorf("the taken box's login = %q, %v; want the host's, seeded again", got, err)
	}
	layout, err := local.layout(box.ID())
	if err != nil {
		t.Fatalf("layout: %v", err)
	}
	if run, recorded, err := recordedRun(layout); err != nil || !recorded || run.TurnID != "t2" {
		t.Errorf("the taken box's run record = %+v (%v, %v), want the taking turn's", run, recorded, err)
	}
}

// A LOGIN TAKEN OUT OF A BOX IS WRITTEN BACK FIRST, AND GONE FOR GOOD: what the
// job before refreshed reaches the host, the box's file and its record go, and
// the box's end writes nothing over a login the host has since.
//
// Mutations, each red: remove the file without writing it back; leave the box's
// own record of the login.
func TestALoginTakenOutOfABoxIsWrittenBackFirst(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]string{
		"refreshed by the run": `{"token":"rotated"}`, "as it was seeded": `{"token":"first"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			shared := filepath.Join(t.TempDir(), "credentials.json")
			if err := os.WriteFile(shared, []byte(`{"token":"first"}`), 0o600); err != nil {
				t.Fatalf("write: %v", err)
			}
			files := map[string]string{".claude/.credentials.json": shared}
			local := newDirect(t)
			made := mustCreate(t, local, Spec{TurnID: "t1", Placement: Direct, CredentialFiles: files,
				CredentialRules: testRules(files)})
			writeHome(t, made, ".claude/.credentials.json", held)
			box, err := local.Connect(t.Context(), made.ID())
			if err != nil {
				t.Fatalf("Connect: %v", err)
			}
			if _, err = box.(loginHolder).DropLogin(t.Context(), nil); err != nil {
				t.Fatalf("DropLogin: %v", err)
			}
			if inHome(box, ".claude/.credentials.json") {
				t.Error("the box still holds the login")
			}
			if got, err := os.ReadFile(shared); err != nil || string(got) != held {
				t.Errorf("the host's login = %q, %v; want the one the box held, %q", got, err, held)
			}
			writeHome(t, box, ".claude/.credentials.json", `{"token":"the run's own"}`)
			if err = box.Close(t.Context()); err != nil {
				t.Fatalf("Close: %v", err)
			}
			if got, err := os.ReadFile(shared); err != nil || string(got) != held {
				t.Errorf("the host's login = %q, %v after the box ended; want nothing written over it", got, err)
			}
		})
	}
}

// A BOX WITH NO SETUP KEY IS NEVER KEPT: no next turn could prove its setup is
// the one it would make. Mutation: default a missing record to "", and the
// keep succeeds.
func TestABoxWithNoSetupKeyIsNotKept(t *testing.T) {
	t.Parallel()
	local := newDirect(t)
	box := mustCreate(t, local, Spec{TurnID: "t1", Placement: Direct})
	if _, err := local.KeepBox(t.Context(), box.ID(), nil, nil); err == nil {
		t.Fatal("a box made with no recorded setup key was kept")
	}
}

// A PARKED BOX IS COUNTED AS A KEEP WOULD COUNT IT, and left as it is: what a
// box's measure reports is what keeping the same box reports, and every file
// stays. Mutation: count directories or symlinks, skip the home, or remove a
// file while measuring, and this goes red.
func TestAParkedBoxIsMeasuredAsAKeepCountsIt(t *testing.T) {
	t.Parallel()
	local := newDirect(t)
	box, _, err := local.CreateProvisioned(t.Context(), Spec{TurnID: "t1", Placement: Direct}, nil)
	if err != nil {
		t.Fatalf("CreateProvisioned: %v", err)
	}
	writeHome(t, box, "repo/main.go", "package main\n")
	writeHome(t, box, "repo/build/out.bin", "compiled output")
	if err := os.Symlink("main.go", filepath.Join(box.Home(), "repo", "link.go")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	measured, err := local.BoxBytes(t.Context(), box.ID())
	if err != nil {
		t.Fatalf("BoxBytes: %v", err)
	}
	for _, rel := range []string{"repo/main.go", "repo/build/out.bin", "repo/link.go"} {
		if !inHome(box, rel) {
			t.Errorf("measuring the box removed %s", rel)
		}
	}
	facts, err := local.KeepBox(t.Context(), box.ID(), nil, nil)
	if err != nil {
		t.Fatalf("KeepBox: %v", err)
	}
	if measured <= 0 || measured != facts.Bytes {
		t.Errorf("the box measured %d bytes, want what its keep counts: %d", measured, facts.Bytes)
	}
}
