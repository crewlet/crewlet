package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// WHAT A RUN PLACED IN A PERSON'S HOME GOES WITH ITS BOX. A direct box whose
// run was killed, or ended with its box, before it removed the files it placed
// through a link out of the box, is reclaimed with them, by whichever teardown:
// only the ones its record lists and whose bytes are the ones placed, and one
// it was still writing. A file of the person's own the record names, or a path
// out of the home, stays. A container box's record is never read by the host,
// its links being the container's to resolve.
//
// Mutations, each red: drop the sweep from a teardown; remove by name alone;
// leave the one being written; take a path out of the home; sweep a container's.
func TestWhatADirectBoxPlacedInAPersonsHomeGoesWithIt(t *testing.T) {
	t.Parallel()
	teardowns := map[string]func(t *testing.T, local *Local, box Sandbox){
		"Close": func(t *testing.T, _ *Local, box Sandbox) {
			if err := box.Close(t.Context()); err != nil {
				t.Fatalf("Close: %v", err)
			}
		},
		"Kill": func(t *testing.T, local *Local, box Sandbox) {
			if err := local.Kill(t.Context(), box.ID()); err != nil {
				t.Fatalf("Kill: %v", err)
			}
		},
		"the orphan reaper": func(t *testing.T, local *Local, box Sandbox) {
			ageBox(t, box, 2*time.Hour)
			local.reapOrphans(t.Context(), time.Minute)
		},
	}
	for name, teardown := range teardowns {
		t.Run("container/"+name, func(t *testing.T) {
			t.Parallel()
			local := containerLocal(t)
			box := mustCreate(t, local, Spec{})
			person, record := placedThroughALink(t, box)
			teardown(t, local, box)
			if _, err := os.Lstat(filepath.Join(person, "placed")); err != nil {
				t.Errorf("the host followed a container box's record %q out of its home (%v)", record, err)
			}
		})
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			local := newDirect(t)
			box := mustCreate(t, local, Spec{})
			person, record := placedThroughALink(t, box)
			teardown(t, local, box)
			if _, err := os.Stat(box.Home()); !os.IsNotExist(err) {
				t.Fatalf("the box stands (%v)", err)
			}
			for file, stays := range map[string]bool{"placed": false, "writing.placing": false, "changed": true, "own": true, "unlisted": true} {
				if _, err := os.Lstat(filepath.Join(person, file)); (err == nil) != stays {
					t.Errorf("the person's directory holds %s: %v (%v), want %v\n%s", file, err == nil, err, stays, record)
				}
			}
			if _, err := os.Lstat(filepath.Join(filepath.Dir(layoutOf(t, box).root), "outside")); err != nil {
				t.Errorf("a path out of the home was removed (%v)", err)
			}
		})
	}
}

// placedThroughALink links box's store to a person's directory, puts there what
// a run placed and what it did not, and writes the box's record of them, one
// path of it out of the home: the directory, and the record.
func placedThroughALink(t *testing.T, box Sandbox) (person, record string) {
	t.Helper()
	person = t.TempDir()
	home := layoutOf(t, box).home()
	if err := os.Symlink(person, filepath.Join(home, "store")); err != nil {
		t.Fatal(err)
	}
	for file, body := range map[string]string{"placed": "a session", "writing.placing": "a sess", "changed": "gone on in",
		"own": "a person's", "unlisted": "a session"} {
		writeFile(t, filepath.Join(person, file), body)
	}
	outside := filepath.Join(filepath.Dir(layoutOf(t, box).root), "outside")
	writeFile(t, outside, "a session")
	out, err := filepath.Rel(home, outside)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("a session"))
	for _, rel := range []string{"store/placed", "store/writing", "store/changed", "store/own", "store/never", out} {
		record += hex.EncodeToString(sum[:]) + " " + rel + "\n"
	}
	record += "\nno-path\n"
	at := filepath.Join(home, filepath.FromSlash(PlacedRecord))
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, at, record)
	return person, record
}
