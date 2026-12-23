package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
	return b.Sandbox.(loginHolder).DropLogin(t.Context(), paths)
}

func (b loginBox) seed(t *testing.T) error {
	t.Helper()
	return b.Sandbox.(loginHolder).SeedLogin(t.Context(), b.files, testRules(b.files), []string{loginRel})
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
// Not parallel: it captures the process-wide logger. Mutation: remove the
// leadsOut check, and the drop fails.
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
		t.Error("SeedLogin went on past a record it cannot read")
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

	// A LINK WITHIN THE HOME is read through by no one.
	writeHome(t, b, "elsewhere.json", otherLogin)
	if err = os.Symlink(filepath.Join(b.Home(), "elsewhere.json"), b.boxs); err != nil {
		t.Fatal(err)
	}
	if dropped, err = b.drop(t, loginRel); err != nil || dropped.unread == nil {
		t.Errorf("a login that is a link is answered as read: unread %v (%v)", dropped.unread, err)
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
				t.Fatalf("SeedLogin: %v", err)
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

// A BOX WITH A RECORD OF A LOGIN IS LEFT AS IT IS, whether the box has refreshed
// it, or the host had none when the box was made and has one now.
//
// Mutation: seed over a record, and the refresh is gone, or the late login in.
func TestABoxWithARecordOfALoginIsNotSeeded(t *testing.T) {
	t.Parallel()
	b := newLoginBox(t, newDirect(t), true)
	writeFile(t, b.boxs, rotatedLogin)
	if err := b.seed(t); err != nil || readOr(t, b.boxs) != rotatedLogin {
		t.Errorf("the box's login = %q (%v), want the one it refreshed", readOr(t, b.boxs), err)
	}

	late := newLoginBox(t, newDirect(t), false)
	if err := recordCredentialMap(late.layout, map[string]seededCredential{loginRel: {Source: late.shared}}); err != nil {
		t.Fatal(err)
	}
	if err := late.seed(t); err != nil || inHome(late, loginRel) {
		t.Errorf("a box made while the host had no login was seeded (%v)", err)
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
				t.Fatalf("SeedLogin: %v", err)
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
		t.Error("SeedLogin answered nil for a login it could not read")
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
	req.Spec.CredentialFiles, req.Spec.LoginPaths = files, []string{loginRel}
	req.Given = gives(Given{SignInID: "3f9a1c0e22b1d4"})
	if own {
		req.Given = gives(Given{SignInID: NoSignIn, NoLogin: true})
	}
	return req
}

// A BOX IS MADE WITH AND CONTINUED IN BY WHAT SIGNS ITS JOB IN: one whose agent
// signs in itself is seeded with no login and loses every one it holds, the ones
// at its harness's paths only after a job of the entry's; any other is offered
// its entry's.
//
// Mutations, each red: seed the login all the same; take none out; name the paths
// after a job the agent signed in itself; offer a login to a box whose entry has
// none; tell a run otherwise than its box was given, or by the files its entry names
// alone.
func TestABoxHoldsALoginOnlyForTheJobItSignsIn(t *testing.T) {
	t.Parallel()
	shared := filepath.Join(t.TempDir(), "login.json")
	writeFile(t, shared, "{}")
	entrys := map[string]string{loginRel: shared}
	absent := map[string]string{loginRel: filepath.Join(t.TempDir(), "login.json")}
	for name, tc := range map[string]struct {
		files             map[string]string
		firstOwn, thenOwn bool
		dropped, seeded   bool
		paths             []string
		newHoldsIt        bool
		unsigned          bool // nobody is signed in to the entry
	}{
		"the entry's, both times":       {files: entrys, seeded: true, paths: []string{loginRel}, newHoldsIt: true},
		"the entry's, then the agent's": {files: entrys, thenOwn: true, dropped: true, paths: []string{loginRel}, newHoldsIt: true},
		"the agent's, both times":       {files: entrys, firstOwn: true, thenOwn: true, dropped: true},
		"the agent's, then the entry's": {files: entrys, firstOwn: true, seeded: true, paths: []string{loginRel}},
		"an entry nobody signed in to":  {files: absent, seeded: true, paths: []string{loginRel}, newHoldsIt: true, unsigned: true},
		"an entry's key, both times":    {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			box := relaunchedIn(t, rig, loginLaunch(tc.files, tc.firstOwn), loginLaunch(tc.files, tc.thenOwn), FakeLogin{})
			if again := rig.get("t1").SandboxID; again != box.ID() {
				t.Fatalf("the premise: the relaunch runs in %s, want the box before it, %s", again, box.ID())
			}
			if holds := len(rig.provider.SpecOf(box.ID()).CredentialFiles) > 0; holds != tc.newHoldsIt {
				t.Errorf("the new box is seeded with its entry's login: %v", holds)
			}
			got := box.Login()
			if got.Dropped != tc.dropped || got.Seeded != tc.seeded || !slices.Equal(got.Paths, tc.paths) {
				t.Errorf("the box continued in was told %+v; want dropped %v, seeded %v, paths %v",
					got, tc.dropped, tc.seeded, tc.paths)
			}
			for i, own := range []bool{tc.firstOwn, tc.thenOwn} {
				if told := rig.runner.Started()[i].SeededLogin; told != (len(tc.files) > 0 && !own && !tc.unsigned) {
					t.Errorf("run %d is told its launch put its entry's login into the home: %v", i+1, told)
				}
			}
		})
	}
}

// A BOX WAS GIVEN A LOGIN ONLY WHERE A FILE OF ONE WAS WRITTEN INTO IT, by its record,
// so a reconnected box says the same: not where nobody is signed in to the entry
// that names the file, nor once it is taken out.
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
