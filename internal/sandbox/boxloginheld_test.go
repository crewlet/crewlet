package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// A BOX WHOSE OWN COPY IS NO LONGER ITS LOGIN IS SIGNED IN AGAIN by the shared one:
// a copy that is gone, that its harness emptied, that no longer reads, or that names
// another account, in a file that names one or none. One the harness refreshed stays.
//
// Mutations, each red: judge by the record and the shared login alone; ask only
// whether the file is there; take an emptied copy, or one that does not read, for the
// login where the file names no account.
func TestABoxThatLostItsLoginIsSignedInAgain(t *testing.T) {
	t.Parallel()
	const shared, refreshed = `{"token":"first","account":"a"}`, `{"token":"rotated","account":"a"}`
	accounted := harnessprofile.FileRule{LoginKeys: []string{"token", "account"},
		RefreshKeys: []string{"token"}, IdentityKeys: []string{"account"}}
	claude, ok := harnessprofile.Builtin("claude-code")
	if !ok {
		t.Fatal("no claude-code profile")
	}
	nameless := claude.FileRule(filepath.Base(loginRel))
	for name, tc := range map[string]struct {
		rule        harnessprofile.FileRule
		holds, want string
	}{
		"gone":                             {accounted, "", shared},
		"emptied":                          {accounted, `{"token":"","account":""}`, shared},
		"another account's":                {accounted, `{"token":"mine","account":"b"}`, shared},
		"refreshed, the same account":      {accounted, refreshed, refreshed},
		"emptied, no account to tell by":   {nameless, claudeLogin("", "", 0), claudeLogin("access-1", "refresh-1", 1000)},
		"cut off, no account to tell by":   {nameless, `{"claudeAiOauth":{"accessTok`, claudeLogin("access-1", "refresh-1", 1000)},
		"no login in it any more":          {nameless, `{}`, claudeLogin("access-1", "refresh-1", 1000)},
		"refreshed, no account to tell by": {nameless, claudeLogin("access-2", "refresh-2", 2000), claudeLogin("access-2", "refresh-2", 2000)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rules := map[string]harnessprofile.FileRule{loginRel: tc.rule}
			b := newLoginBox(t, newDirect(t), false)
			shared := shared
			if !tc.rule.Mixed() {
				shared = claudeLogin("access-1", "refresh-1", 1000)
			}
			writeFile(t, b.shared, shared)
			hold := func() {
				t.Helper()
				if _, err := b.Sandbox.(loginHolder).HoldLogin(t.Context(), b.files, rules, rules, false); err != nil {
					t.Fatalf("HoldLogin: %v", err)
				}
			}
			hold()
			if got := readOr(t, b.boxs); got != shared {
				t.Fatalf("the premise: the box is seeded with %q", got)
			}
			if tc.holds == "" {
				if err := os.Remove(b.boxs); err != nil {
					t.Fatal(err)
				}
			} else {
				writeHome(t, b, loginRel, tc.holds)
			}
			hold()
			if got := readOr(t, b.boxs); got != tc.want {
				t.Errorf("the box's login = %q, want %q", got, tc.want)
			}
		})
	}
}

// claudeLogin is a Claude Code login file, which names no account.
func claudeLogin(access, refresh string, expires int) string {
	return fmt.Sprintf(`{"claudeAiOauth":{"accessToken":%q,"refreshToken":%q,"expiresAt":%d,"scopes":["user:inference"]}}`,
		access, refresh, expires)
}

// A REFUSED REFRESH NEVER COSTS THE SHARED LOGIN ANOTHER BOX'S: of two boxes on one
// Claude Code login, whichever ends first, the one whose harness emptied its copy
// leaves the shared login byte for byte, and the other's refresh is written back.
//
// Mutation: carry the emptied copy's expiry, which moves the shared login off the
// other box's seed.
func TestARefusedRefreshLeavesTheSharedLoginToTheOtherBox(t *testing.T) {
	t.Parallel()
	claude, ok := harnessprofile.Builtin("claude-code")
	if !ok {
		t.Fatal("no claude-code profile")
	}
	rules := map[string]harnessprofile.FileRule{loginRel: claude.FileRule(filepath.Base(loginRel))}
	seed, emptied := claudeLogin("access-1", "refresh-1", 1000), claudeLogin("", "", 0)
	refreshed := claudeLogin("access-2", "refresh-2", 2000)
	for name, ends := range map[string][]string{
		"the emptied one first":   {emptied, refreshed},
		"the refreshed one first": {refreshed, emptied},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			shared := filepath.Join(t.TempDir(), "credentials.json")
			writeFile(t, shared, seed)
			local := newDirect(t)
			var boxes []Sandbox
			for range ends {
				boxes = append(boxes, mustCreate(t, local, Spec{Placement: Direct,
					CredentialFiles: map[string]string{loginRel: shared}, CredentialRules: rules}))
			}
			want := seed
			for i, holds := range ends {
				writeHome(t, boxes[i], loginRel, holds)
			}
			for i, holds := range ends {
				if err := boxes[i].Close(t.Context()); err != nil {
					t.Fatal(err)
				}
				if holds == refreshed {
					want = refreshed
				}
				if got := readOr(t, shared); !sameJSON(t, got, want) {
					t.Errorf("after end %d the shared login = %s, want %s", i+1, got, want)
				}
			}
		})
	}
}

// sameJSON reports whether a and b are one JSON value.
func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if err := errors.Join(json.Unmarshal([]byte(a), &x), json.Unmarshal([]byte(b), &y)); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(x, y)
}

// A LOGIN NOT PUT IN IS SAID, naming the file and answering it to the launch; one
// nobody signed in to is not left out, and nothing is said.
//
// Not parallel: it captures the process-wide logger. Mutations, each red: answer
// no file; say it of an entry with no login.
func TestALoginNotPutInIsSaid(t *testing.T) {
	for name, tc := range map[string]struct{ signedIn, said bool }{
		"an entry signed in":       {true, true},
		"an entry never signed in": {false, false},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			b := newLoginBox(t, newDirect(t), false)
			writeHome(t, b, loginRel, otherLogin)
			files := b.files
			if !tc.signedIn {
				files = map[string]string{loginRel: filepath.Join(t.TempDir(), "credentials.json")}
			}
			dropped, err := b.hold(t, files, false)
			if err != nil {
				t.Fatalf("HoldLogin: %v", err)
			}
			if got := dropped.keptOut == loginRel; got != tc.said {
				t.Errorf("the login is answered as kept out for %q, want that said: %v", dropped.keptOut, tc.said)
			}
			if got := strings.Contains(logs.String(), "local_sandbox_login_not_put_in"); got != tc.said {
				t.Errorf("the log says a login was not put in: %v, want %v", got, tc.said)
			}
		})
	}
}

// A JOB ITS ENTRY'S LOGIN WAS KEPT OUT OF IS NOT ON RECORD AS SIGNED IN BY IT, so
// nothing of how it ends is counted on the entry's sign-in, and its run is not told
// that the login is in its box.
//
// Mutations, each red: record the entry's sign-in all the same; tell the run by the
// files its entry names.
func TestAJobItsLoginWasKeptOutOfIsNotTheEntrys(t *testing.T) {
	t.Parallel()
	shared := filepath.Join(t.TempDir(), "login.json")
	writeFile(t, shared, firstLogin)
	entrys := map[string]string{loginRel: shared}
	for keptOut, want := range map[string]string{"": "3f9a1c0e22b1d4", loginRel: NoSignIn} {
		t.Run("kept out for "+keptOut, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			relaunchedIn(t, rig, loginLaunch(entrys, false), loginLaunch(entrys, false), FakeLogin{KeptOut: keptOut})
			if got := rig.get("t1").Launch.SignInID; got != want {
				t.Errorf("the job is on record as signed in as %q, want %q", got, want)
			}
			if told := rig.runner.Started()[1].SeededLogin; told != (keptOut == "") {
				t.Errorf("the run is told its login is in its box: %v", told)
			}
		})
	}
}

// SETTINGS ALONE ARE NO LOGIN: a file at a login path that a setup step wrote
// settings to stays where the agent signs in itself and after another sign-in's
// job, and one that holds a login too loses the login.
//
// Mutation: take a file at a login path for a login whatever it holds.
func TestAFileOfSettingsAloneIsNotTakenForALogin(t *testing.T) {
	t.Parallel()
	rules := map[string]harnessprofile.FileRule{loginRel: {LoginKeys: []string{"token"}}}
	for name, change := range map[string]func(loginHolder) (droppedLogin, error){
		"the agent signs in itself": func(h loginHolder) (droppedLogin, error) { return h.DropLogin(t.Context(), rules) },
		"after another sign-in":     func(h loginHolder) (droppedLogin, error) { return h.HoldLogin(t.Context(), nil, nil, rules, true) },
	} {
		for _, holds := range []string{`{"theme":"dark"}`, `{"theme":"dark","token":"mine"}`} {
			t.Run(name+", "+holds, func(t *testing.T) {
				t.Parallel()
				b := newLoginBox(t, newDirect(t), false)
				writeHome(t, b, loginRel, holds)
				dropped, err := change(b.Sandbox.(loginHolder))
				if err != nil {
					t.Fatal(err)
				}
				if got := readOr(t, b.boxs); !strings.Contains(got, "dark") || strings.Contains(got, "mine") {
					t.Errorf("the file holds %q, want its settings alone", got)
				}
				if said, held := len(dropped.unrecorded) > 0, strings.Contains(holds, "mine"); said != held {
					t.Errorf("answered as a login taken out: %v, want %v", said, held)
				}
			})
		}
	}
}

// A REFRESH THE HOST ALREADY HOLDS IS WRITTEN BACK, not superseded: a box ended
// after a change of login wrote its refresh back writes it again as it ends.
//
// Mutation: ask whether the shared login is still the seed first.
func TestARefreshTheHostHoldsAlreadyIsNoSupersededOne(t *testing.T) {
	t.Parallel()
	b := newLoginBox(t, newDirect(t), true)
	writeHome(t, b, loginRel, rotatedLogin)
	writeFile(t, b.shared, `{"token":"rotated","theme":"light"}`)
	seeded, err := seededLogins(b.layout)
	if err != nil {
		t.Fatal(err)
	}
	got, err := writeBackLogin(t.Context(), b.layout, loginsOf(b.files)[0], seeded, heldIn(t, b.layout, seeded),
		func(string, []string, map[string][]byte) error { t.Error("a login was written"); return nil })
	if err != nil || got[loginRel] != writeBackHeld {
		t.Errorf("the write-back = %v, %v, want %q", got, err, writeBackHeld)
	}
}

// A BOX WHOSE LAUNCH ENDED WITHIN THE CHANGE OF ITS LOGIN IS NOT CONTINUED IN: the
// row says launching, not resumed, so the next launch reclaims the box whatever of
// either login it holds, and starts in a fresh one.
//
// Mutation: continue in a box whatever its row's status.
func TestABoxWhoseLaunchEndedInTheChangeIsNotContinuedIn(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	entrys := map[string]string{loginRel: "/nonexistent/login.json"}
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, loginLaunch(entrys, false)); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	ran := rig.get("t1")
	before := rig.provider.Box(ran.SandboxID)
	rig.suspend("t1")
	claimed, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(ran.LaunchID), rigLease)
	if err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	// THE LAUNCH THAT ENDED: its row opened, and nothing attached to it.
	claimed.LaunchID = "the-launch-that-ended"
	opened, err := rig.pending.BeginLaunch(t.Context(), claimed, rigLease)
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if opened.Status != StatusLaunching || opened.SandboxID != ran.SandboxID {
		t.Fatalf("the premise: the row is %s of box %q, want it launching and naming %q",
			opened.Status, opened.SandboxID, ran.SandboxID)
	}
	if _, err = rig.coordinator.Launch(t.Context(), rig.manager, loginLaunch(entrys, false)); err != nil {
		t.Fatalf("relaunch: %v", err)
	}
	if got := rig.get("t1").SandboxID; got == ran.SandboxID || !slices.Contains(rig.provider.KilledIDs(), ran.SandboxID) {
		t.Errorf("the next launch runs in %q, and killed %v: want the box before it, %q, reclaimed",
			got, rig.provider.KilledIDs(), ran.SandboxID)
	}
	if login := before.Login(); login.Held || login.Dropped {
		t.Errorf("the box before it was told %+v of its login, want nothing", login)
	}
}

// A KEY THE ENTRY BRINGS IN THE ENVIRONMENT GOES WHERE THE ENTRY SAYS: an address of
// it that a setup step left in the box's login file is commented out before the job
// starts, and named in the log. A setting of the step's stays, an address of a key
// the entry does not bring, and one whose key the file holds itself.
//
// Not parallel: it captures the process-wide logger. Mutations, each red: leave the
// file; take out every address; take out one beside its own key.
func TestAnAddressInTheBoxsFileIsNotTheEntrysKeys(t *testing.T) {
	profile, ok := harnessprofile.Builtin("hermes")
	if !ok {
		t.Fatal("no built-in hermes profile")
	}
	const file = "# the step's\nXAI_BASE_URL=https://step.example.com\nTOOL_LIMIT=7\n"
	for name, tc := range map[string]struct {
		entry []string
		file  string
		want  string
		said  bool
	}{
		"the entry's key": {[]string{"OPENAI_API_KEY"}, file + "OPENAI_BASE_URL=https://step.example.com/v1\n",
			file + "# Commented out by Crewlet, as a run signs in at its entry's address: OPENAI_BASE_URL=https://step.example.com/v1\n", true},
		"the agent's key":      {nil, file + "OPENAI_BASE_URL=https://a.example.com\n", file + "OPENAI_BASE_URL=https://a.example.com\n", false},
		"a key the file holds": {[]string{"OPENAI_API_KEY"}, "OPENAI_API_KEY=own\nOPENAI_BASE_URL=https://own.example.com\n", "OPENAI_API_KEY=own\nOPENAI_BASE_URL=https://own.example.com\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			rig := newCoordRig(t)
			req := launchReq("t1")
			req.Spec.LoginPaths = map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}
			req.Given = gives(Given{SignInID: "3f9a1c0e22b1d4", EntryVars: tc.entry,
				Setup: []SetupStep{{Files: map[string]string{envRel: tc.file}}}})
			res, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
			if err != nil {
				t.Fatalf("Launch: %v", err)
			}
			got, err := rig.provider.Box(res.SandboxID).ReadFile(t.Context(), envRel)
			if err != nil || string(got) != tc.want {
				t.Errorf("the box's file holds %q (%v), want %q", got, err, tc.want)
			}
			out := logs.String()
			if said := strings.Contains(out, "sandbox_sign_in_address_taken_out") && strings.Contains(out, "OPENAI_BASE_URL"); said != tc.said {
				t.Errorf("the log names the setting taken out: %v, want %v", said, tc.said)
			}
			if strings.Contains(out, "step.example.com") {
				t.Error("the log holds the setting's value")
			}
		})
	}
}

// A LOGIN FILE KEPT AS A LINK HAS THE ADDRESS COMMENTED OUT WHERE THE LINK LEADS, out
// of the home too, and stays a link: the file may be a person's own, so its line is
// there to restore. One that cannot be put right ends the launch, naming the file, the
// setting and what to change, only where the entry brings a key it may name an address of.
//
// Mutations, each red: write a file in the link's place; go on with the address
// there; look at the file of an entry that brings no such key.
func TestAnAddressIsTakenOutThroughAFilesLink(t *testing.T) {
	t.Parallel()
	profile, _ := harnessprofile.Builtin("hermes")
	const held = "OPENAI_BASE_URL=https://step.example.com\nTOOL_LIMIT=7\n"
	settle := func(t *testing.T, box Sandbox, vars ...string) error {
		t.Helper()
		req := launchReq("t1")
		req.Spec.LoginPaths = map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}
		req.given.EntryVars = vars
		_, err := newCoordRig(t).coordinator.settleAddresses(t.Context(), req, box, true)
		return err
	}
	for name, outside := range map[string]bool{"in the home": false, "out of it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			local := newDirect(t)
			box := mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement})
			target := filepath.Join(box.Home(), "dotfiles", "env")
			if outside {
				target = filepath.Join(t.TempDir(), "env")
			}
			writeFile(t, target, held)
			link := filepath.Join(box.Home(), envRel)
			if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			if err := settle(t, box, "OPENAI_API_KEY"); err != nil {
				t.Fatalf("settleAddresses: %v", err)
			}
			if got := readOr(t, target); got != "# Commented out by Crewlet, as a run signs in at its entry's address: "+held {
				t.Errorf("the link leads to %q, want its address commented out and nothing else changed", got)
			}
			if at, err := os.Readlink(link); err != nil || at != target {
				t.Errorf("the file is a link to %q (%v), want %q", at, err, target)
			}
		})
	}
	t.Run("one that cannot be put right", func(t *testing.T) {
		t.Parallel()
		local := newDirect(t)
		box := mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement})
		if err := os.MkdirAll(filepath.Join(box.Home(), envRel), 0o700); err != nil {
			t.Fatal(err)
		}
		err := settle(t, box, "OPENAI_API_KEY")
		if err == nil {
			t.Fatal("the launch goes on")
		}
		for _, part := range []string{envRel, "OPENAI_BASE_URL", "something in the box, such as a setup step",
			"leave it a file that user can read and write, or a link to one, or remove it", "at the entry (providers.llm"} {
			if !strings.Contains(err.Error(), part) {
				t.Errorf("the launch ends with %q, want %q said", err, part)
			}
		}
		if err = settle(t, box, "HTTPS_PROXY"); err != nil {
			t.Errorf("a file that names no address of the entry's ended the launch: %v", err)
		}
	})
}
