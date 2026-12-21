package executor

import (
	"os"
	"path/filepath"
	"testing"
)

// THE ROOTS A CONVERSATION WAS GIVEN TRAVEL WITH IT: a pack and a save carry
// the record of its roots ([agyGiven]) beside its store, and a restore puts
// the archive's record in place of the box's, removing the box's where the
// archive holds none, so a resume in another box is judged by what the
// conversation was given wherever it ran, never by a stale record.
//
// Mutations, each red: pack no record; save none; restore none; keep the
// box's record where the archive holds none.
func TestTheRootsAnAgyConversationWasGivenTravelWithIt(t *testing.T) {
	t.Parallel()
	const session = "11111111-2222-4333-8444-0000000000c1"
	src := Paths{Home: t.TempDir()}
	member := agyGivenDir + "/" + session
	planWrite(t, filepath.Join(src.AgyConversations(), session+".db"), "SQLite format 3\x00store")
	planWrite(t, filepath.Join(src.AgyGiven(), session), "/home/u/web\n")
	packed := src.SessionPackHeld("agy")
	pack := "s=" + session + " packed=\n" + agyPackAt(src, packAt{staged: src.SessionPackStaging("agy"), dest: packed},
		trimAt()) + `[ -n "$packed" ] || exit 9`
	if _, errText, code := codexShell(t, src.Home, pack); code != 0 {
		t.Fatalf("the pack exited %d: %s", code, errText)
	}
	if got := codexMembers(t, codexFile(t, packed))[member]; got != "/home/u/web\n" {
		t.Errorf("the pack holds %q as the conversation's roots, want the box's record", got)
	}
	live := agySaveBox(t, "grown-in-log", true)
	planWrite(t, filepath.Join(live.AgyGiven(), agySaveSession), "/home/u/api\n")
	staged, dest := live.SessionSaveStaging("t", "1"), live.SessionSave("t", "1")
	script, err := AntigravityCLI{}.PackSave(live, sessionRecord{id: agySaveSession, release: agySupported()}, staged,
		dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, errText, code := codexShell(t, live.Home, script); code != 0 {
		t.Fatalf("the save exited %d: %s", code, errText)
	}
	if got := codexMembers(t, codexFile(t, dest))[agyGivenDir+"/"+agySaveSession]; got != "/home/u/api\n" {
		t.Errorf("the save holds %q as the conversation's roots, want the box's record", got)
	}

	box := Paths{Home: t.TempDir()}
	planWrite(t, box.SessionCarried(), string(codexFile(t, packed)))
	planWrite(t, filepath.Join(box.AgyGiven(), session), "the box's stale record\n")
	if _, errText, code := codexShell(t, box.Home, "s="+session+"\n"+agyRestore(box)); code != 0 {
		t.Fatalf("the restore exited %d: %s", code, errText)
	}
	if got := planRead(t, filepath.Join(box.AgyGiven(), session)); got != "/home/u/web\n" {
		t.Errorf("the restore left %q as the conversation's roots, want the archive's", got)
	}

	if err := os.Remove(filepath.Join(src.AgyGiven(), session)); err != nil {
		t.Fatal(err)
	}
	if _, errText, code := codexShell(t, src.Home, pack); code != 0 {
		t.Fatalf("the pack without a record exited %d: %s", code, errText)
	}
	planWrite(t, box.SessionCarried(), string(codexFile(t, packed)))
	if _, errText, code := codexShell(t, box.Home, "s="+session+"\n"+agyRestore(box)); code != 0 {
		t.Fatalf("the restore exited %d: %s", code, errText)
	}
	if _, err := os.Stat(filepath.Join(box.AgyGiven(), session)); !os.IsNotExist(err) {
		t.Errorf("a restore of an archive holding no roots kept the box's record (%v)", err)
	}
}
