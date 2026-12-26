package sandbox

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

const (
	loginRel     = ".claude/.credentials.json"
	firstLogin   = `{"token":"first"}`
	rotatedLogin = `{"token":"rotated"}`
	otherLogin   = `{"token":"other"}`
)

// loginBox is a box and the login of its entry on the host: shared, and boxs, the
// place it has in the box.
type loginBox struct {
	Sandbox
	local        *Local
	layout       boxLayout
	shared, boxs string
	files        map[string]string
}

// newLoginBox makes a box under local, seeded with its entry's login where seeded
// says, and hands it as a relaunch finds it.
func newLoginBox(t *testing.T, local *Local, seeded bool) loginBox {
	t.Helper()
	b := loginBox{local: local, shared: filepath.Join(t.TempDir(), "credentials.json")}
	writeFile(t, b.shared, firstLogin)
	b.files = map[string]string{loginRel: b.shared}
	spec := Spec{TurnID: "t1", Placement: local.opts.Placement}
	if seeded {
		spec.CredentialFiles, spec.CredentialRules = b.files, testRules(b.files)
	}
	made := mustCreate(t, local, spec)
	var err error
	if b.layout, err = local.layout(made.ID()); err != nil {
		t.Fatal(err)
	}
	b.boxs = filepath.Join(b.layout.home(), loginRel)
	if b.Sandbox, err = local.Connect(t.Context(), made.ID()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	return b
}

func (b loginBox) drop(t *testing.T, paths ...string) (droppedLogin, error) {
	t.Helper()
	return b.Sandbox.(loginHolder).DropLogin(t.Context(), wholeFiles(paths...))
}

// wholeFiles is paths, each a file that is a login whole.
func wholeFiles(paths ...string) map[string]harnessprofile.FileRule {
	rules := map[string]harnessprofile.FileRule{}
	for _, rel := range paths {
		rules[rel] = harnessprofile.FileRule{}
	}
	return rules
}

func (b loginBox) seed(t *testing.T) error {
	t.Helper()
	_, err := b.hold(t, b.files, false)
	return err
}

// hold has the box hold the login that is files, after a job of another entry's
// where another says so.
func (b loginBox) hold(t *testing.T, files map[string]string, another bool) (droppedLogin, error) {
	t.Helper()
	return b.Sandbox.(loginHolder).HoldLogin(t.Context(), files, testRules(files), wholeFiles(loginRel), another)
}

// anotherLogin is the login of another entry of the harness, kept beside the first's.
func anotherLogin(t *testing.T) map[string]string {
	t.Helper()
	shared := filepath.Join(t.TempDir(), "credentials.json")
	writeFile(t, shared, otherLogin)
	return map[string]string{loginRel: shared}
}

// readOr is the text at path, or "" where there is no file.
func readOr(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(raw)
}

// linkOut puts a link in place of dir, a directory of a box's home, to a directory
// beside the box that holds a file called name, and answers that file.
func linkOut(t *testing.T, dir, name string) string {
	t.Helper()
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, name), otherLogin)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(outside, name)
}

// A LOGIN PATH THAT LEADS OUT OF THE BOX HOLDS NOTHING OF THE ENGINE'S, as where a
// setup step put a link in place of the harness's directory: the drop leaves what
// is there, says so and goes on, and the box may be continued in.
//
// Not parallel: it captures the process-wide logger. Mutation: take a place out of
// the home for one in it, and the drop fails.
func TestALoginPathLeadingOutOfTheBoxIsLeft(t *testing.T) {
	logs := captureLogs(t)
	b := newLoginBox(t, newDirect(t), true)
	outside := linkOut(t, filepath.Dir(b.boxs), filepath.Base(b.boxs))
	if _, err := b.drop(t, loginRel); err != nil {
		t.Fatalf("DropLogin: %v", err)
	}
	if got := readOr(t, outside); got != otherLogin {
		t.Errorf("what the link leads to holds %q, want it untouched", got)
	}
	if got := readOr(t, b.shared); got != firstLogin {
		t.Errorf("the host's login = %q, want it untouched", got)
	}
	if !strings.Contains(logs.String(), "local_sandbox_credential_linked_out") {
		t.Errorf("nothing says the path was left: %q", logs.String())
	}
	if seeded, err := seededLogins(b.layout); err != nil || seeded != nil {
		t.Errorf("the box's record still names the login: %v, %v", seeded, err)
	}
}

// ONE FILE OF A LOGIN LEADING OUT COSTS THE OTHERS NOTHING: a refresh in a file
// that is in the box still reaches the host, beside the host's own copy of the
// one that is not.
//
// Mutation: answer the escape as the write-back's error, and the refresh is lost.
func TestAFileLeadingOutDoesNotStopTheRestsWriteBack(t *testing.T) {
	t.Parallel()
	dir, files := twoFileBox(t)
	putLogin(t, dir, signedIn("seed"))
	box := mustCreate(t, newDirect(t), Spec{Placement: Direct, CredentialFiles: files, CredentialRules: testRules(files)})
	writeHome(t, box, ".fake/auth.json", signedIn("rotated")["auth.json"])
	config := filepath.Join(box.Home(), ".fake", "config.toml")
	outside := filepath.Join(t.TempDir(), "config.toml")
	writeFile(t, outside, "beside the box")
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, config); err != nil {
		t.Fatal(err)
	}
	if _, err := box.(loginHolder).DropLogin(t.Context(), nil); err != nil {
		t.Fatalf("DropLogin: %v", err)
	}
	now := sharedNow(t, dir)
	if now["auth.json"] != signedIn("rotated")["auth.json"] || now["config.toml"] != signedIn("seed")["config.toml"] {
		t.Errorf("the host's login = %v, want the refreshed file and its own other", now)
	}
	if readOr(t, outside) != "beside the box" || !inHome(box, ".fake/config.toml") {
		t.Error("the link, or what it leads to, was changed")
	}
}

// A LOGIN THAT CANNOT BE WRITTEN BACK STAYS IN THE BOX, whole and on record, so the
// box's end tries again: taken out, a token the vendor has rotated would be
// nowhere. In both cells that keep a login.
//
// Mutation: take the files out whatever the write-back answered, and the refresh
// is lost.
func TestALoginThatCannotBeWrittenBackStaysInTheBox(t *testing.T) {
	t.Parallel()
	for cell, provider := range map[string]func(*testing.T) *Local{"direct": newDirect, "container": containerLocal} {
		t.Run(cell, func(t *testing.T) {
			t.Parallel()
			b := newLoginBox(t, provider(t), true)
			writeFile(t, b.boxs, rotatedLogin)
			// A DIRECTORY IN THE LOGIN'S PLACE, which reads as no login.
			if err := os.Remove(b.shared); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(b.shared, "in-the-way"), 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := b.drop(t, loginRel); err == nil {
				t.Fatal("DropLogin answered nil for a login that was not written back")
			}
			if got := readOr(t, b.boxs); got != rotatedLogin {
				t.Errorf("the box's login = %q, want it left", got)
			}
			if err := os.RemoveAll(b.shared); err != nil {
				t.Fatal(err)
			}
			writeFile(t, b.shared, firstLogin)
			if err := b.local.Kill(t.Context(), b.ID()); err != nil {
				t.Fatalf("Kill: %v", err)
			}
			if got := readOr(t, b.shared); got != rotatedLogin {
				t.Errorf("the host's login = %q once the box ended, want the refreshed one", got)
			}
		})
	}
}

// A RECORD THAT CANNOT BE READ IS NOT A BOX SEEDED WITH NONE: neither a drop nor a
// seed goes on past it, and the login it may be of stays.
//
// Mutation: read it as [readCredentialMap] does, and both answer nil.
func TestALoginRecordThatCannotBeReadIsAnError(t *testing.T) {
	t.Parallel()
	b := newLoginBox(t, newDirect(t), true)
	if err := writeRecord(b.layout, credentialsRecord, []byte(`{"torn`)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.drop(t, loginRel); err == nil {
		t.Error("DropLogin went on past a record it cannot read")
	}
	if err := b.seed(t); err == nil {
		t.Error("HoldLogin went on past a record it cannot read")
	}
	if got := readOr(t, b.boxs); got != firstLogin {
		t.Errorf("the box's login = %q, want it left", got)
	}
}

// A LOGIN NO RECORD NAMES GOES WHERE ITS PATH IS NAMED, as one a harness made of
// the key it was handed, and stays where it is not.
//
// The log names it, since a setup step may have written it. Not parallel: it
// captures the process-wide logger.
//
// Mutation: take the names from the record alone, and it stays in both.
func TestALoginTheHarnessWroteIsTakenOutByItsPath(t *testing.T) {
	logs := captureLogs(t)
	b := newLoginBox(t, newDirect(t), false)
	writeHome(t, b, loginRel, otherLogin)
	if _, err := b.drop(t); err != nil || readOr(t, b.boxs) != otherLogin {
		t.Fatalf("with no path named the file is %q (%v), want it left", readOr(t, b.boxs), err)
	}
	dropped, err := b.drop(t, loginRel)
	if err != nil || inHome(b, loginRel) {
		t.Errorf("the box still holds the login (%v)", err)
	}
	if !slices.Contains(dropped.values, "other") {
		t.Errorf("the drop answers the values %q, want the login's", dropped.values)
	}
	if out := logs.String(); !strings.Contains(out, "local_sandbox_unrecorded_login_removed") || !strings.Contains(out, loginRel) {
		t.Errorf("the log does not name the file: %q", out)
	}
	if got := readOr(t, b.shared); got != firstLogin {
		t.Errorf("the host's login = %q, want nothing written over it", got)
	}
}

// WHAT A DROPPED LOGIN HELD IS ANSWERED, a refresh the host's newer login
// superseded among it, which is then nowhere else; and a file that could not be
// read is said, so the values are never taken for whole.
//
// Mutations, each red: read the values after the files are gone; take an unread
// file for an empty one.
func TestADroppedLoginAnswersWhatItHeld(t *testing.T) {
	t.Parallel()
	b := newLoginBox(t, newDirect(t), true)
	writeFile(t, b.boxs, rotatedLogin)
	writeFile(t, b.shared, otherLogin)
	dropped, err := b.drop(t, loginRel)
	if err != nil || dropped.unread != nil || !slices.Contains(dropped.values, "rotated") {
		t.Errorf("the drop answers %q, unread %v (%v); want the refreshed token", dropped.values, dropped.unread, err)
	}
	if got := readOr(t, b.shared); got != otherLogin {
		t.Errorf("the host's login = %q, want the newer one kept", got)
	}

	writeHome(t, b, loginRel, strings.Repeat("x", hostbox.MaxCredentialBytes+1))
	if dropped, err = b.drop(t, loginRel); err != nil || dropped.unread == nil {
		t.Errorf("a login past what is read is answered as read: unread %v (%v)", dropped.unread, err)
	}
}

// A HOME WHOSE LOGIN WENT UNREAD IS NOT KEPT: what it held is not known, so the home cannot
// be scrubbed of it.
//
// Mutation: keep it, scrubbed of what was read alone.
func TestAHomeWhoseLoginWentUnreadIsNotKept(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		content string
		kept    bool
	}{
		"one that reads":        {rotatedLogin, true},
		"one past what is read": {strings.Repeat("x", hostbox.MaxCredentialBytes+1), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, nobodys := movedBox(t, "true"), map[string]string{loginRel: filepath.Join(t.TempDir(), "credentials.json")}
			if held, err := b.Sandbox.(loginHolder).HoldSeeded(t.Context(), nobodys, testRules(nobodys), wholeFiles(loginRel)); err != nil || held.keptOut != "" {
				t.Fatalf("the premise: HoldSeeded: %+v, %v", held, err)
			}
			writeHome(t, b, loginRel, tc.content)
			if _, err := b.local.KeepBox(t.Context(), b.ID(), nil, nil); (err == nil) != tc.kept {
				t.Errorf("KeepBox: %v, want it kept: %v", err, tc.kept)
			}
		})
	}
}

// A BOX THAT HOLDS NO LOGIN IS SEEDED, and its end writes a refresh of it back, also
// once the box was reattached, as after an engine's restart; in both cells that keep
// one.
//
// Mutation: write no record of the seed, and the refresh never reaches the host.
func TestABoxHoldingNoLoginIsSeededWithItsNextJobs(t *testing.T) {
	t.Parallel()
	for cell, provider := range map[string]func(*testing.T) *Local{"direct": newDirect, "container": containerLocal} {
		t.Run(cell, func(t *testing.T) {
			t.Parallel()
			b := newLoginBox(t, provider(t), false)
			if err := b.seed(t); err != nil {
				t.Fatalf("HoldLogin: %v", err)
			}
			if got := readOr(t, b.boxs); got != firstLogin {
				t.Errorf("the box's login = %q, want the host's", got)
			}
			writeFile(t, b.boxs, rotatedLogin)
			again, err := b.local.Connect(t.Context(), b.ID())
			if err != nil {
				t.Fatalf("Connect: %v", err)
			}
			if err := again.Close(t.Context()); err != nil {
				t.Fatalf("Close: %v", err)
			}
			if got := readOr(t, b.shared); got != rotatedLogin {
				t.Errorf("the host's login = %q once the box ended, want the refreshed one", got)
			}
		})
	}
}

// A BOX WHOSE LOGIN IS STILL ITS LAUNCH'S KEEPS IT, refreshed: the shared one is
// what the box was seeded with, and the box's copy the only one with the refresh.
//
// Mutation: seed over it, and the refresh is gone.
func TestABoxsLoginStaysWhileItIsItsLaunchs(t *testing.T) {
	t.Parallel()
	b := newLoginBox(t, newDirect(t), true)
	writeFile(t, b.boxs, rotatedLogin)
	if err := b.seed(t); err != nil || readOr(t, b.boxs) != rotatedLogin {
		t.Errorf("the box's login = %q (%v), want the one it refreshed", readOr(t, b.boxs), err)
	}
	if got := readOr(t, b.shared); got != firstLogin {
		t.Errorf("the host's login = %q, want it untouched while the box lives on", got)
	}
}

// A BOX CONTINUED IN IS SIGNED IN BY ITS LAUNCH'S LOGIN: another entry's, the
// entry's own signed in anew since, one the host had none of before, or none for
// an entry with a key. The last job's goes back to its own shared login as a box's
// end puts it, what it held is answered for the scrub, and the box's end then
// writes the new one's refresh to the new one's place alone.
//
// Mutations, each red: leave a login of other files; leave one replaced on the
// host; take it out with no write-back; answer no values; keep the old record.
func TestABoxContinuedInHoldsItsLaunchsLogin(t *testing.T) {
	t.Parallel()
	const newest = `{"token":"signed-in-anew"}`
	for cell, provider := range map[string]func(*testing.T) *Local{"direct": newDirect, "container": containerLocal} {
		for name, tc := range map[string]struct {
			unseeded bool
			next     func(*testing.T, loginBox) map[string]string
			want     string
			first    string
		}{
			"another entry's": {next: func(t *testing.T, _ loginBox) map[string]string { return anotherLogin(t) },
				want: otherLogin, first: rotatedLogin},
			"another entry's, the same login": {next: func(t *testing.T, _ loginBox) map[string]string {
				files := anotherLogin(t)
				writeFile(t, files[loginRel], firstLogin)
				return files
			}, want: firstLogin, first: rotatedLogin},
			"signed in anew": {next: func(t *testing.T, b loginBox) map[string]string {
				writeFile(t, b.shared, newest)
				return b.files
			}, want: newest, first: newest},
			"signed in since": {unseeded: true, next: func(t *testing.T, b loginBox) map[string]string {
				if err := recordCredentialMap(b.layout, map[string]seededCredential{loginRel: {Source: b.shared}}); err != nil {
					t.Fatal(err)
				}
				return b.files
			}, want: firstLogin, first: firstLogin},
			"a key": {next: func(*testing.T, loginBox) map[string]string { return nil }, first: rotatedLogin},
		} {
			t.Run(cell+", "+name, func(t *testing.T) {
				t.Parallel()
				b := newLoginBox(t, provider(t), !tc.unseeded)
				if !tc.unseeded {
					writeFile(t, b.boxs, rotatedLogin)
				}
				files := tc.next(t, b)
				dropped, err := b.hold(t, files, false)
				if err != nil {
					t.Fatalf("HoldLogin: %v", err)
				}
				if got := readOr(t, b.boxs); got != tc.want {
					t.Errorf("the box's login = %q, want %q", got, tc.want)
				}
				if got := readOr(t, b.shared); got != tc.first {
					t.Errorf("the first login on the host = %q, want %q", got, tc.first)
				}
				if !tc.unseeded && !slices.Contains(dropped.values, "rotated") {
					t.Errorf("the login taken out answers %q, want what it held", dropped.values)
				}
				if tc.want != "" {
					writeFile(t, b.boxs, `{"token":"refreshed-again"}`)
				}
				if err = b.Close(t.Context()); err != nil {
					t.Fatalf("Close: %v", err)
				}
				for rel, shared := range files {
					if got := readOr(t, shared); got != `{"token":"refreshed-again"}` {
						t.Errorf("the host's %s = %q once the box ended, want its refresh", rel, got)
					}
				}
				if files[loginRel] != b.shared {
					if got := readOr(t, b.shared); got != tc.first {
						t.Errorf("the first login on the host = %q once the box ended, want %q", got, tc.first)
					}
				}
			})
		}
	}
}

// A BOX ENDED WITHIN THE CHANGE OF ITS LOGIN PUTS NEITHER LOGIN IN THE OTHER'S
// PLACE: whichever step it ends after, the first entry's holds what the box had of
// it and the second's what it held.
//
// Mutation: seed before the last login's record is gone, and the second's lands
// on the first's.
func TestABoxEndedAsItsLoginChangesMixesNoTwo(t *testing.T) {
	t.Parallel()
	for _, refreshed := range []bool{true, false} {
		for _, at := range []string{loginWrittenBack, loginTakenOut, loginRecordRemoved, loginSeeded, loginRecorded} {
			t.Run(fmt.Sprintf("%s, refreshed %v", at, refreshed), func(t *testing.T) {
				t.Parallel()
				local, reached := newDirect(t), false
				local.loginStep = func(step string) {
					if step == at {
						reached = true
						panic(at)
					}
				}
				b := newLoginBox(t, local, true)
				first := firstLogin
				if refreshed {
					first = rotatedLogin
					writeFile(t, b.boxs, rotatedLogin)
				}
				next := anotherLogin(t)
				func() {
					defer func() { _ = recover() }()
					_, _ = b.hold(t, next, true)
				}()
				if !reached {
					t.Fatalf("the change of login never came to %q", at)
				}
				if err := local.Kill(t.Context(), b.ID()); err != nil {
					t.Fatalf("Kill: %v", err)
				}
				if got := readOr(t, b.shared); got != first {
					t.Errorf("the first entry's login = %q, want %q", got, first)
				}
				if got := readOr(t, next[loginRel]); got != otherLogin {
					t.Errorf("the second entry's login = %q, want it untouched", got)
				}
			})
		}
	}
}

// A FILE THAT HOLDS SETTINGS BESIDE ITS LOGIN KEEPS THE BOX'S OWN through a change
// of login: the ones neither the last login's file nor the launch's names.
//
// Mutations, each red: replace the file whole; take it for a login once its
// fields are gone.
func TestAChangeOfLoginLeavesTheSettingsBesideIt(t *testing.T) {
	t.Parallel()
	rule := harnessprofile.FileRule{LoginKeys: []string{"token"}, RefreshKeys: []string{"token"}}
	rules := map[string]harnessprofile.FileRule{loginRel: rule}
	b := newLoginBox(t, newDirect(t), false)
	if _, err := b.Sandbox.(loginHolder).HoldLogin(t.Context(), b.files, rules, rules, false); err != nil {
		t.Fatalf("HoldLogin: %v", err)
	}
	writeFile(t, b.boxs, `{"token":"first","theme":"dark","font":"wide"}`)
	next := anotherLogin(t)
	writeFile(t, next[loginRel], `{"token":"other","theme":"light"}`)
	if _, err := b.Sandbox.(loginHolder).HoldLogin(t.Context(), next, rules, rules, true); err != nil {
		t.Fatalf("HoldLogin: %v", err)
	}
	if got := readOr(t, b.boxs); !strings.Contains(got, `"other"`) || !strings.Contains(got, `"wide"`) ||
		!strings.Contains(got, `"light"`) || strings.Contains(got, "first") {
		t.Errorf("the file holds %q, want the second login, its setting and the box's own", got)
	}
	if _, err := b.drop(t); err != nil {
		t.Fatalf("DropLogin: %v", err)
	}
	if got := readOr(t, b.boxs); !strings.Contains(got, `"wide"`) || strings.Contains(got, "other") ||
		strings.Contains(got, "light") {
		t.Errorf("with its login taken out the file holds %q, want the box's own setting alone", got)
	}
	if _, err := b.Sandbox.(loginHolder).HoldLogin(t.Context(), next, rules, rules, false); err != nil ||
		!strings.Contains(readOr(t, b.boxs), `"other"`) {
		t.Errorf("a file of settings alone holds %q (%v), want it signed in", readOr(t, b.boxs), err)
	}
}

// A LOGIN FILE THE HARNESS WROTE FOR ANOTHER ENTRY'S JOB GOES with that entry, no
// record of the box's naming it: a harness may write the key it was handed there.
//
// Mutation: leave it as one the engine did not write, and the launch is signed in
// by the entry before.
func TestAFileAnotherEntrysJobWroteIsReplaced(t *testing.T) {
	t.Parallel()
	b := newLoginBox(t, newDirect(t), false)
	writeHome(t, b, loginRel, rotatedLogin)
	if _, err := b.hold(t, anotherLogin(t), true); err != nil {
		t.Fatalf("HoldLogin: %v", err)
	}
	if got := readOr(t, b.boxs); got != otherLogin {
		t.Errorf("the box's login = %q, want the launch's own", got)
	}
}

// A LOGIN FILE NO RECORD NAMES IS NOT WRITTEN OVER, nor one behind a link out of
// the box: a setup step may have put the agent's own there. No record is made, so
// the box's end takes neither for the entry's.
//
// Mutations, each red: seed where only the record is absent; follow the link.
func TestALoginFileTheEngineDidNotWriteIsNotSeededOver(t *testing.T) {
	t.Parallel()
	for name, put := range map[string]func(*testing.T, loginBox) string{
		"in the box": func(t *testing.T, b loginBox) string {
			writeHome(t, b, loginRel, otherLogin)
			return b.boxs
		},
		"behind a link": func(t *testing.T, b loginBox) string {
			return linkOut(t, filepath.Dir(b.boxs), filepath.Base(b.boxs))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newLoginBox(t, newDirect(t), false)
			file := put(t, b)
			if err := b.seed(t); err != nil {
				t.Fatalf("HoldLogin: %v", err)
			}
			if got := readOr(t, file); got != otherLogin {
				t.Errorf("the file holds %q, want it untouched", got)
			}
			if seeded, err := seededLogins(b.layout); err != nil || seeded != nil {
				t.Errorf("the box records a login it was not given: %v, %v", seeded, err)
			}
		})
	}
}

// A SEED THAT FAILS IN A BOX CONTINUED IN IS AN ERROR, not a warning: the run would
// start signed in to nothing and count as the entry's.
//
// Mutation: seed through [seedCredentials], which only logs it.
func TestALoginThatCannotBeSeededIsAnError(t *testing.T) {
	t.Parallel()
	b := newLoginBox(t, newDirect(t), false)
	if err := os.Remove(b.shared); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(b.shared, "in-the-way"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := b.seed(t); err == nil {
		t.Error("HoldLogin answered nil for a login it could not read")
	}
	if inHome(b, loginRel) {
		t.Error("the box holds part of a login")
	}
}

// relaunchedIn launches t1 as first gives it, has its box answer as script says,
// and launches it again as then gives it, answering the first job's box.
func relaunchedIn(t *testing.T, rig *coordRig, first, then LaunchRequest, script FakeLogin) *FakeSandbox {
	t.Helper()
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, first); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	ran := rig.get("t1")
	box := rig.provider.Box(ran.SandboxID)
	box.ScriptLogin(script)
	rig.suspend("t1")
	if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(ran.LaunchID), rigLease); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, then); err != nil {
		t.Fatalf("relaunch: %v", err)
	}
	return box
}

// loginLaunch is a launch of t1 on an entry with a login in files, or with none,
// which its agent may sign in itself.
func loginLaunch(files map[string]string, own bool) LaunchRequest {
	req := launchReq("t1")
	req.Spec.CredentialFiles, req.Spec.LoginPaths = files, wholeFiles(loginRel)
	req.Given = gives(Given{SignInID: "3f9a1c0e22b1d4"})
	if own {
		req.Given = gives(Given{SignInID: NoSignIn, NoLogin: true})
	}
	return req
}

// A BOX IS MADE WITH AND CONTINUED IN BY WHAT SIGNS ITS JOB IN: one whose agent
// signs in itself is seeded with no login and loses every one it holds, the ones
// at its harness's paths only after a job of the entry's; any other holds its
// entry's, and is told where the job before was another entry's. No setup step ran
// in it again, so nothing judges it a second time.
//
// Mutations, each red: seed the login all the same; take none out; name the paths
// after a job the agent signed in itself; leave an entry with a key the last login;
// take an agent's own sign-in for another entry's; tell a run otherwise than its box
// was given, or by the files its entry names alone.
func TestABoxHoldsALoginOnlyForTheJobItSignsIn(t *testing.T) {
	t.Parallel()
	shared := filepath.Join(t.TempDir(), "login.json")
	writeFile(t, shared, "{}")
	entrys := map[string]string{loginRel: shared}
	absent := map[string]string{loginRel: filepath.Join(t.TempDir(), "login.json")}
	all := []string{loginRel}
	for name, tc := range map[string]struct {
		files, then       map[string]string
		firstOwn, thenOwn bool
		other             bool
		want              FakeLogin
		newHoldsIt        bool
		unsigned          bool // nobody is signed in to the entry
	}{
		"the entry's, both times":       {files: entrys, then: entrys, want: FakeLogin{Held: true, Files: entrys, Paths: all}, newHoldsIt: true},
		"another entry's":               {files: entrys, then: entrys, other: true, want: FakeLogin{Held: true, Another: true, Files: entrys, Paths: all}, newHoldsIt: true},
		"another entry's key":           {files: entrys, other: true, want: FakeLogin{Held: true, Another: true, Paths: all}, newHoldsIt: true},
		"the entry's, then the agent's": {files: entrys, then: entrys, thenOwn: true, want: FakeLogin{Dropped: true, Paths: all}, newHoldsIt: true},
		"the agent's, both times":       {files: entrys, then: entrys, firstOwn: true, thenOwn: true, want: FakeLogin{Dropped: true}},
		"the agent's, then the entry's": {files: entrys, then: entrys, firstOwn: true, want: FakeLogin{Held: true, Files: entrys, Paths: all}},
		"the agent's, then another's":   {files: entrys, then: entrys, firstOwn: true, other: true, want: FakeLogin{Held: true, Files: entrys, Paths: all}},
		"an entry nobody signed in to":  {files: absent, then: absent, want: FakeLogin{Held: true, Files: absent, Paths: all}, newHoldsIt: true, unsigned: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			first, then := loginLaunch(tc.files, tc.firstOwn), loginLaunch(tc.then, tc.thenOwn)
			if tc.other && !tc.thenOwn {
				then.Given = gives(Given{SignInID: "77c0de5a9b1e42"})
			}
			box := relaunchedIn(t, rig, first, then, FakeLogin{})
			if again := rig.get("t1").SandboxID; again != box.ID() {
				t.Fatalf("the premise: the relaunch runs in %s, want the box before it, %s", again, box.ID())
			}
			if holds := len(rig.provider.SpecOf(box.ID()).CredentialFiles) > 0; holds != tc.newHoldsIt {
				t.Errorf("the new box is seeded with its entry's login: %v", holds)
			}
			got := box.Login()
			if got.Dropped != tc.want.Dropped || got.Held != tc.want.Held || got.Another != tc.want.Another ||
				!maps.Equal(got.Files, tc.want.Files) || !slices.Equal(got.Paths, tc.want.Paths) || got.Stepped != 0 {
				t.Errorf("the box continued in was told %+v; want %+v", got, tc.want)
			}
			for i, job := range []struct {
				files map[string]string
				own   bool
			}{{tc.files, tc.firstOwn}, {tc.then, tc.thenOwn}} {
				if told := rig.runner.Started()[i].SeededLogin; told != (len(job.files) > 0 && !job.own && !tc.unsigned) {
					t.Errorf("run %d is told its launch put its entry's login into the home: %v", i+1, told)
				}
			}
		})
	}
}

// A BOX WAS GIVEN A LOGIN ONLY WHERE A FILE OF ONE WAS WRITTEN INTO IT, by its record,
// so a reconnected box says the same: not where nobody is signed in to the entry
// that names the file, nor once it is taken out, nor where it was kept out for one
// the box holds of its agent's.
//
// Mutation: go by the files named, or by the record's length.
func TestABoxWasGivenALoginOnlyWhereOneWasWritten(t *testing.T) {
	t.Parallel()
	given := func(box Sandbox) bool { return box.(loginHolder).LoginGiven() }
	b := newLoginBox(t, newDirect(t), true)
	if !given(b.Sandbox) {
		t.Error("a box its entry's login was written into says it was given none")
	}
	if _, err := b.drop(t); err != nil {
		t.Fatal(err)
	}
	if given(b.Sandbox) {
		t.Error("a box whose login was taken out says it was given one")
	}
	if err := b.seed(t); err != nil || !given(b.Sandbox) {
		t.Errorf("a box a login was put into again: %v, given %v", err, given(b.Sandbox))
	}
	files := map[string]string{loginRel: filepath.Join(t.TempDir(), "credentials.json")}
	box := mustCreate(t, newDirect(t), Spec{Placement: Direct, CredentialFiles: files, CredentialRules: testRules(files)})
	if given(box) {
		t.Error("a box of an entry nobody signed in to says it was given a login")
	}
	agents := newLoginBox(t, newDirect(t), false)
	writeHome(t, agents, loginRel, otherLogin)
	if dropped, err := agents.hold(t, agents.files, false); err != nil || dropped.keptOut != loginRel || given(agents.Sandbox) {
		t.Errorf("a box a login was kept out of: %v, kept out for %q, given %v", err, dropped.keptOut, given(agents.Sandbox))
	}
}

// A BOX'S LOGIN IS ASKED OF THE BOX A WRAPPER WRAPS: one reached through its home
// files is still judged once its steps ran, and still says it was given a login.
//
// Mutations, each red: ask the wrapper whether the launch's login is in its box; ask
// it to judge the login.
func TestAWrappedBoxAnswersForItsLogin(t *testing.T) {
	t.Parallel()
	req := launchReq("t1")
	req.Spec.CredentialFiles = map[string]string{loginRel: filepath.Join(t.TempDir(), "login.json")}
	writeFile(t, req.Spec.CredentialFiles[loginRel], firstLogin)
	box := NewFakeSandbox("box-1")
	if _, err := box.HoldLogin(t.Context(), req.Spec.CredentialFiles, nil, nil, false); err != nil {
		t.Fatal(err)
	}
	wrapped := ThroughHomeFiles(box)
	if _, holds := wrapped.(loginHolder); holds {
		t.Fatal("the premise: the wrapper itself answers for a login")
	}
	if !launchSeeded(req, wrapped) {
		t.Error("the run is not told that its entry's login is in its box")
	}
	if err := settleAll(t, newCoordRig(t).coordinator, req, wrapped, nil, true); err != nil {
		t.Fatal(err)
	}
	if got := box.Login().Stepped; got != 1 {
		t.Errorf("the box's login was judged %d times after its steps, want once", got)
	}
}

// A RELAUNCH'S GITLET CREDENTIAL OUTLASTS THE LOGIN'S REMOVAL, which takes the
// job before's credential with it: the box's file holds the new job's.
//
// Mutation: write the credential before the login is settled, and the file is gone.
func TestARelaunchsGitletCredentialIsWrittenAfterTheLoginIsTakenOut(t *testing.T) {
	t.Parallel()
	with := func(own bool, access string) LaunchRequest {
		req := loginLaunch(map[string]string{loginRel: "/nonexistent/login.json"}, own)
		req.RunEnv = func(string, EngineHost, map[string]string) (LaunchEnv, error) {
			return LaunchEnv{GitAccess: access}, nil
		}
		return req
	}
	rig := newCoordRig(t)
	box := relaunchedIn(t, rig, with(false, "first-access"), with(true, "second-access"), FakeLogin{})
	if !box.Login().Dropped {
		t.Fatal("the premise: the relaunch takes no login out")
	}
	if got, err := box.ReadFile(t.Context(), GitAccessFile); err != nil || string(got) != "second-access" {
		t.Errorf("the box's Gitlet credential is %q (%v), want the relaunch's", got, err)
	}
}

// A BOX WHOSE LOGIN CANNOT BE SETTLED IS NOT CONTINUED IN, on either side: it is
// reclaimed, which tries the write-back again, and the job starts in a fresh one.
//
// Mutation: go on in the box all the same, or end the run.
func TestABoxWhoseLoginCannotBeSettledIsNotContinuedIn(t *testing.T) {
	t.Parallel()
	entrys := map[string]string{loginRel: "/nonexistent/login.json"}
	for name, own := range map[string]bool{"taken out": true, "put in": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			box := relaunchedIn(t, rig, loginLaunch(entrys, !own), loginLaunch(entrys, own),
				FakeLogin{Refuse: errors.New("the host's login is held")})
			run := rig.get("t1")
			if run.SandboxID == "" || run.SandboxID == box.ID() {
				t.Errorf("the relaunch runs in %q, want a box other than %s", run.SandboxID, box.ID())
			}
			if run.CommandID == "" {
				t.Error("the relaunch started no job")
			}
			if !slices.Contains(rig.provider.KilledIDs(), box.ID()) {
				t.Errorf("the box before it was not reclaimed: %v", rig.provider.KilledIDs())
			}
		})
	}
}

// A LAUNCH ENDED SINCE ITS BOX'S LOGIN COULD NOT BE RECORDED PAUSES THE BOX AGAIN, which
// reattaching it resumed, and leaves it its turn's.
//
// Mutation: answer the error without the box.
func TestALaunchEndedByAnUnrecordedLoginPausesItsBox(t *testing.T) {
	t.Parallel()
	entrys := map[string]string{loginRel: "/nonexistent/login.json"}
	rig := newCoordRig(t)
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, loginLaunch(entrys, false)); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	ran := rig.get("t1")
	box := rig.provider.Box(ran.SandboxID)
	box.ScriptLogin(FakeLogin{Refuse: errUnrecorded})
	rig.suspend("t1")
	if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(ran.LaunchID), rigLease); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	rig.coordinator.frameBegins("t1")
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, loginLaunch(entrys, true)); !errors.Is(err, errUnrecorded) {
		t.Fatalf("relaunch = %v, want it ended by the write", err)
	}
	if !box.Paused() || slices.Contains(rig.provider.KilledIDs(), box.ID()) || rig.get("t1").SandboxID != box.ID() {
		t.Errorf("the box is paused: %v, killed: %v, the row names %s; want it paused and its turn's", box.Paused(),
			rig.provider.KilledIDs(), rig.get("t1").SandboxID)
	}
}

// A CONTINUED SESSION IS SCRUBBED OF WHAT A LOGIN TAKEN OUT OF ITS BOX HELD, for
// good, and of nothing where that could not be read: no capture of the job is kept.
//
// Mutations, each red: keep the job's set without the values; give them a lapse;
// keep a set whose values are short.
func TestALoginTakenOutOfABoxStaysInItsJobsScrub(t *testing.T) {
	t.Parallel()
	entrys := map[string]string{loginRel: "/nonexistent/login.json"}
	inBubble(t, func(t *testing.T) {
		rig, _, keep := keepingRig(t)
		relaunchedIn(t, rig, loginLaunch(entrys, false), loginLaunch(entrys, true),
			FakeLogin{Values: []string{"a-token-the-last-job-refreshed"}})
		set := openedSet(t, rig, keep, "t1")
		if !slices.Contains(set.Values, "a-token-the-last-job-refreshed") {
			t.Errorf("the job's set lacks what the login held: %q", set.Values)
		}
		set.drop(rig.now.Add(365 * 24 * time.Hour))
		if !slices.Contains(set.Values, "a-token-the-last-job-refreshed") {
			t.Error("the value lapses, and the session naming it does not")
		}
	})
	inBubble(t, func(t *testing.T) {
		rig, _, _ := keepingRig(t)
		relaunchedIn(t, rig, loginLaunch(entrys, false), loginLaunch(entrys, true),
			FakeLogin{Unread: errors.New("a link")})
		if sealed := rig.handedOf(t, "t1"); sealed != "" {
			t.Error("a set short of what the login held is kept for the job's captures")
		}
	})
}

// settleAll is what a launch does to box of where its run signs in, but for the run's
// environment: the login settled once the setup steps ran, and every file right before the job.
func settleAll(t *testing.T, c *Coordinator, req LaunchRequest, box Sandbox, runner Runner, stepped bool) error {
	t.Helper()
	if _, err := c.settleAddresses(t.Context(), req, box, stepped); err != nil {
		return err
	}
	return c.holdToAddresses(t.Context(), req, box, runner)
}
