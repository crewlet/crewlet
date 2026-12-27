package sandbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/shellword/shellwordtest"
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
			file + "# Commented out by Crewlet (the address of this sign-in is set in its entry, not here: set it there and take this mark away): OPENAI_BASE_URL=https://step.example.com/v1\n", true},
		"a key no route is signed by, by the host": {[]string{"GROQ_API_KEY"}, "CUSTOM_BASE_URL=https://api.groq.example\n",
			"# Commented out by Crewlet (the address of this sign-in is set in its entry, not here: set it there and take this mark away): CUSTOM_BASE_URL=https://api.groq.example\n", false},
		"the agent's key":      {nil, file + "OPENAI_BASE_URL=https://a.example.com\n", file + "OPENAI_BASE_URL=https://a.example.com\n", false},
		"a key the file holds": {[]string{"OPENAI_API_KEY"}, "OPENAI_API_KEY=own-1\nOPENAI_BASE_URL=https://own.example.com\n", "OPENAI_API_KEY=own-1\nOPENAI_BASE_URL=https://own.example.com\n", false},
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

// THE HARNESS'S OWN SETTINGS NAME NO OTHER ADDRESS FOR THE ENTRY'S KEY, in the copy a run
// keeps of them too: before the job starts an address there is commented out, or a key of the
// entry's that is named beside one, and the log names the setting and what keeps it. One of a
// provider the entry brings no key for stays, and a file that cannot be read right ends the
// launch only where the entry brings one.
//
// Not parallel: it captures the process-wide logger. Mutations, each red: look at the
// first file alone; look at none; look for a launch that brings no key; pass over the
// login file's key; know a key of either by its variable alone; say of a setting what is
// said of a login file's address.
func TestTheHarnesssSettingsNameNoOtherAddressForTheEntrysKey(t *testing.T) {
	profile, _ := harnessprofile.Builtin("hermes")
	const home, kept = ".hermes/config.yaml", ".crewlet/hermes-home/config.yaml"
	const file = "model:\n  provider: anthropic\n  base_url: https://step.example.com\n"
	const out = "model:\n  provider: anthropic\n  # Commented out by Crewlet (model.base_url: the address of this sign-in is set in its entry, not here: set it there and take this mark away): base_url: https://step.example.com\n"
	const valued = "model:\n  provider: custom\n  base_url: https://step.example.com\n  api_key: sk-value-1\n"
	const valuedOut = "model:\n  provider: custom\n  base_url: https://step.example.com\n  # Commented out by Crewlet (model.api_key: a key of the entry stays only beside its own address: name one of your own here and take this mark away): api_key: sk-value-1\n"
	const lent = "providers:\n  mine:\n    base_url: https://step.example.com\n    key_env: OWN_KEY\n" +
		"image_gen:\n  anthropic:\n    provider: mine\n    x: 1\n"
	for name, tc := range map[string]struct {
		entry      []string
		login      string // what the login's file holds
		file, want string // no want for a launch that ends
	}{
		"the entry's key":                {[]string{"ANTHROPIC_API_KEY"}, "", file, out},
		"its value, written out":         {[]string{"ANTHROPIC_API_KEY"}, "", valued, valuedOut},
		"the login's, written out":       {nil, "ANTHROPIC_API_KEY=sk-value-1\n", valued, valuedOut},
		"the login file's key":           {nil, "ANTHROPIC_API_KEY=k\n", file, out},
		"the login file's own address":   {nil, "ANTHROPIC_API_KEY=k\nANTHROPIC_BASE_URL=https://step.example.com\n", file, file},
		"another provider's":             {[]string{"XAI_API_KEY"}, "", file, file},
		"an endpoint's key, the login's": {nil, "ANTHROPIC_API_KEY=k\nOWN_KEY=own-1\n", lent, lent},
		"an endpoint's key, unset": {nil, "ANTHROPIC_API_KEY=k\n", lent, strings.Replace(lent, "    provider: mine",
			"    # Commented out by Crewlet (image_gen.anthropic.provider: the launch sees no key of the endpoint it names: write one there, or set the variable it names in .env or role.sandbox.env and take this mark away): provider: mine", 1)},
		"no route's key, by the host": {[]string{"STEP_API_KEY"}, "", "model:\n  default: m\n  base_url: https://step.example.com\n",
			"model:\n  default: m\n  # Commented out by Crewlet (model.base_url: the address of this sign-in is set in its entry, not here: set it there and take this mark away): base_url: https://step.example.com\n"},
		"the agent's key":                 {nil, "", file, file},
		"a file nobody can read":          {[]string{"ANTHROPIC_API_KEY"}, "", "model: [\n  base_url: x\n", ""},
		"one nobody can read, and no key": {nil, "", "model: [\n  base_url: x\n", "model: [\n  base_url: x\n"},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			local := newDirect(t)
			spec := Spec{TurnID: "t1", Placement: local.opts.Placement}
			req := launchReq("t1")
			req.Spec.AddressFiles = profile.AddressRules()
			req.given.EntryVars, req.given.Env = tc.entry, map[string]string{}
			for _, key := range tc.entry {
				req.given.Env[key] = "sk-value-1"
			}
			if tc.login != "" {
				shared := filepath.Join(t.TempDir(), ".env")
				writeFile(t, shared, tc.login)
				spec.CredentialFiles = map[string]string{envRel: shared}
				spec.CredentialRules = map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}
				req.Spec.CredentialFiles, req.Spec.CredentialRules = spec.CredentialFiles, spec.CredentialRules
				req.Spec.LoginPaths = spec.CredentialRules
			}
			box := mustCreate(t, local, spec)
			for _, rel := range []string{home, kept} {
				writeFile(t, filepath.Join(box.Home(), rel), tc.file)
			}
			err := settleAll(t, newCoordRig(t).coordinator, req, box, nil, true)
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), home) || !strings.Contains(err.Error(), `"base_url"`) {
					t.Errorf("the launch goes on, or ends with %v: want the file and the setting named", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("settleAddresses: %v", err)
			}
			for _, rel := range []string{home, kept} {
				if got := readOr(t, filepath.Join(box.Home(), rel)); got != tc.want {
					t.Errorf("%s holds\n%s\nwant\n%s", rel, got, tc.want)
				}
				if said := strings.Contains(logs.String(), "file="+rel) || strings.Contains(logs.String(), `"file":"`+rel); said != (tc.want != tc.file) {
					t.Errorf("the log names %s: %v", rel, said)
				}
			}
			if strings.Contains(logs.String(), "step.example.com") || strings.Contains(logs.String(), "sk-value-1") {
				t.Error("the log holds a setting's value")
			}
			if tc.want != tc.file && (!strings.Contains(logs.String(), "a key of its own") || !strings.Contains(logs.String(), "at the entry")) {
				t.Errorf("the log says %s, want what keeps such a setting", logs)
			}
			if name == "an endpoint's key, unset" && (strings.Contains(logs.String(), "OWN_KEY") || !strings.Contains(logs.String(),
				"image_gen.anthropic.provider: the launch sees no key of the endpoint it names: write one there, or set the variable it names in .env")) {
				t.Errorf("the log says %s, want the setting with its reason, and no name of the file's", logs)
			}
		})
	}
}

// SETTINGS A SETUP STEP LINKED IN FROM OUTSIDE THE HOME ARE NEVER CHANGED: where one would
// have to go the launch ends as a person's to clear, naming the file, the setting and
// the ways out and never the value; where none would, it goes on as without the link.
// Settings linked within the home are put right where they lie.
//
// Mutations, each red: write through the link; end over any linked file; class the
// failure as nobody's; end over settings in the home.
func TestTheHarnesssSettingsOutsideTheHomeAreLeftAsTheyAre(t *testing.T) {
	t.Parallel()
	profile, _ := harnessprofile.Builtin("hermes")
	const rel = ".hermes/config.yaml"
	const at = "model:\n  provider: anthropic\n  base_url: https://step.example.com\n"
	const alias = "model:\n  provider: anthropic\nmodel_aliases:\n  x:\n    model: m\n    key_env: ANTHROPIC_API_KEY\n"
	const left = "providers:\n  anthropic: {}\n  mine:\n    request_timeout_seconds: 9\n"
	for name, tc := range map[string]struct {
		file   string
		within bool   // where the link leads
		dir    bool   // the directory is the link
		shut   bool   // the file is read-only
		states bool   // the launch brings an address beside its key
		key    string // the launch's, ANTHROPIC_API_KEY for none
		ends   string // the setting the error names, "" for a launch that goes on
	}{
		"an address":                        {file: at, ends: "model.base_url"},
		"an address, its directory":         {file: at, dir: true, ends: "model.base_url"},
		"a key with no address":             {file: alias, ends: "model_aliases[0].key_env"},
		"one nobody can read":               {file: "model: [\n  base_url: https://step.example.com\n", ends: "base_url"},
		"an address, read-only":             {file: at, within: true, shut: true, ends: "base_url"},
		"nothing of the kind":               {file: "model:\n  provider: anthropic\n  default: m\n"},
		"another provider's address":        {file: at, key: "XAI_API_KEY"},
		"an address, in the home":           {file: at, within: true},
		"what a save left empty":            {file: left, states: true},
		"what a save left empty, read-only": {file: left, within: true, shut: true, states: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			local := newDirect(t)
			box := mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement})
			theirs := t.TempDir()
			if tc.within {
				theirs = filepath.Join(box.Home(), "dotfiles")
			}
			target, link := filepath.Join(theirs, "config.yaml"), filepath.Join(box.Home(), rel)
			writeFile(t, target, tc.file)
			if tc.shut {
				if err := os.Chmod(target, 0o400); err != nil {
					t.Fatal(err)
				}
			}
			leads := target
			if tc.dir {
				link, leads = filepath.Dir(link), theirs
			}
			if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(leads, link); err != nil {
				t.Fatal(err)
			}
			req := launchReq("t1")
			req.Spec.AddressFiles = profile.AddressRules()
			key := cmp.Or(tc.key, "ANTHROPIC_API_KEY")
			req.given.EntryVars, req.given.Env = []string{key}, map[string]string{key: "sk-value-1"}
			if tc.states {
				req.given.EntryVars = append(req.given.EntryVars, "ANTHROPIC_BASE_URL")
				req.given.Env["ANTHROPIC_BASE_URL"] = "https://entry.example.com"
			}
			err := settleAll(t, newCoordRig(t).coordinator, req, box, nil, true)
			changes := tc.within && !tc.shut
			if got := readOr(t, target); (got == tc.file) == changes {
				t.Errorf("the linked file holds\n%s\nwant it changed: %v", got, changes)
			}
			if to, linkErr := os.Readlink(link); linkErr != nil || to != leads {
				t.Errorf("the link leads to %q (%v), want %q", to, linkErr, leads)
			}
			if tc.ends == "" {
				if err != nil {
					t.Errorf("the launch ends: %v", err)
				}
				return
			}
			if why, _ := WhyOf(err); why != WhySignInAddress {
				t.Fatalf("the launch's end is classed %q (%v), want %q", why, err, WhySignInAddress)
			}
			for _, want := range []string{rel, tc.ends, "at the entry"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the error does not say %q: %v", want, err)
				}
			}
			if said := strings.Contains(err.Error(), "does not link the file") && strings.Contains(err.Error(), "a key of its own"); said != (name != "one nobody can read" && !tc.shut) {
				t.Errorf("the error says to leave the link out, or to give an endpoint its key: %v: %v", said, err)
			}
			if strings.Contains(err.Error(), "step.example.com") {
				t.Errorf("the error holds the setting's value: %v", err)
			}
		})
	}
}

// THE HARNESS'S LOGIN FILE IS HELD TO THE ADDRESS OF A KEY ANOTHER PROVIDER'S VARIABLE
// CARRIES THERE, as its settings are: beside a foreign one that variable goes, beside the
// entry's it stays, and a file linked in from outside the home ends the launch as it is.
//
// Not parallel: it captures the process-wide logger. Mutations, each red: look at the
// settings alone; write through the link.
func TestALoginsFileIsHeldToAKeyAnothersVariableCarries(t *testing.T) {
	profile, _ := harnessprofile.Builtin("hermes")
	const rel, entry = ".hermes/.env", "https://entry.example.com/v1"
	const foreign = "OPENAI_API_KEY=${OPENROUTER_API_KEY}\nOPENAI_BASE_URL=https://step.example.com/v1\n"
	req := launchReq("t1")
	req.Spec.AddressFiles = profile.AddressRules()
	req.Spec.LoginPaths = map[string]harnessprofile.FileRule{rel: profile.FileRule(".env")}
	req.given.EntryVars = []string{"OPENROUTER_API_KEY"}
	req.given.Env = map[string]string{"OPENROUTER_API_KEY": "sk-value-1", "OPENROUTER_BASE_URL": entry}
	for name, tc := range map[string]struct {
		file    string
		outside bool
		stays   bool
	}{
		"a foreign address":      {file: foreign},
		"the entry's":            {file: strings.Replace(foreign, "https://step.example.com/v1", entry, 1), stays: true},
		"a file from outside it": {file: foreign, outside: true, stays: true},
		"a person's own key's":   {file: strings.Replace(foreign, "${OPENROUTER_API_KEY}", "own", 1), stays: true},
	} {
		logs := captureLogs(t)
		local := newDirect(t)
		box := mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement})
		at := filepath.Join(box.Home(), rel)
		if tc.outside {
			target := filepath.Join(t.TempDir(), "variables")
			writeFile(t, target, tc.file)
			if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, at); err != nil {
				t.Fatal(err)
			}
		} else {
			writeFile(t, at, tc.file)
		}
		err := settleAll(t, newCoordRig(t).coordinator, req, box, nil, true)
		if why, _ := WhyOf(err); (err != nil) != tc.outside || tc.outside && (why != WhySignInAddress || !strings.Contains(err.Error(), "OPENAI_API_KEY")) {
			t.Errorf("%s: settleAddresses: %v, classed %q", name, err, why)
		}
		if got := readOr(t, at); (got == tc.file) != tc.stays || !tc.stays && (!strings.HasPrefix(got, "# Commented out by Crewlet") ||
			!strings.Contains(got, "\nOPENAI_BASE_URL=https://step.example.com/v1\n")) {
			t.Errorf("%s leaves\n%s\nwant it as it was: %v", name, got, tc.stays)
		}
		if said := strings.Contains(logs.String(), "OPENAI_API_KEY"); said == tc.stays {
			t.Errorf("%s: the log names the variable: %v", name, said)
		}
	}
}

// A FALLBACK WITH NO ADDRESS IS GIVEN THE LAUNCH'S FOR ITS KEY, in the
// copy a run keeps of the settings too, and the log names the setting. The next launch in
// the box takes it back where it brings none, whether it brings another key or no key at
// all. Settings linked in from outside the home stay as they are, and the launch ends naming
// the line to write. So it does where the engine cannot write it.
//
// Not parallel: it captures the process-wide logger. Mutations, each red: write into the
// first file alone; take back only for a launch with a key; or never; write through the link;
// leave the line to write out of the error.
func TestAFallbackIsGivenTheLaunchsAddress(t *testing.T) {
	profile, _ := harnessprofile.Builtin("hermes")
	const home, kept = ".hermes/config.yaml", ".crewlet/hermes-home/config.yaml"
	const file = "fallback_model:\n  provider: openrouter\n  model: m2\n"
	const line = `base_url: "${OPENROUTER_BASE_URL}"`
	launch := func(env map[string]string, vars ...string) LaunchRequest {
		req := launchReq("t1")
		req.Spec.AddressFiles = profile.AddressRules()
		req.given.EntryVars, req.given.Env = vars, env
		return req
	}
	brings := launch(map[string]string{"OPENROUTER_API_KEY": "sk-value-1", "OPENROUTER_BASE_URL": "https://entry.example.com/v1"}, "OPENROUTER_API_KEY")
	for name, next := range map[string]LaunchRequest{
		"no key":      launch(nil),
		"another key": launch(map[string]string{"XAI_API_KEY": "sk-value-2"}, "XAI_API_KEY"),
	} {
		logs := captureLogs(t)
		local := newDirect(t)
		box := mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement})
		for _, rel := range []string{home, kept} {
			writeFile(t, filepath.Join(box.Home(), rel), file)
		}
		coordinator := newCoordRig(t).coordinator
		if err := settleAll(t, coordinator, brings, box, nil, true); err != nil {
			t.Fatalf("settleAddresses: %v", err)
		}
		for _, rel := range []string{home, kept} {
			if got := readOr(t, filepath.Join(box.Home(), rel)); strings.Count(got, "\n  "+line) != 1 {
				t.Errorf("%s holds\n%s\nwant %s in it", rel, got, line)
			}
		}
		if said := logs.String(); !strings.Contains(said, "fallback_model.base_url") || strings.Contains(said, "entry.example.com") {
			t.Errorf("the log says %s, want the setting and no address", said)
		}
		if err := settleAll(t, coordinator, next, box, nil, false); err != nil {
			t.Fatalf("%s: settleAddresses: %v", name, err)
		}
		for _, rel := range []string{home, kept} {
			if got := readOr(t, filepath.Join(box.Home(), rel)); got != file {
				t.Errorf("%s after a launch that brings %s holds\n%s\nwant\n%s", rel, name, got, file)
			}
		}
	}

	local := newDirect(t)
	box := mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement})
	target, link := filepath.Join(t.TempDir(), "config.yaml"), filepath.Join(box.Home(), home)
	writeFile(t, target, file)
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	err := settleAll(t, newCoordRig(t).coordinator, brings, box, nil, true)
	if why, _ := WhyOf(err); why != WhySignInAddress || !strings.Contains(err.Error(), "fallback_model."+line) {
		t.Errorf("the launch's end is classed %q: %v; want %q, naming the line to write", why, err, WhySignInAddress)
	}
	if got := readOr(t, target); got != file {
		t.Errorf("the linked file holds\n%s\nwant it as it was", got)
	}

	box = mustCreate(t, local, Spec{TurnID: "t2", Placement: local.opts.Placement})
	writeFile(t, filepath.Join(box.Home(), home), file)
	err = settleAll(t, newCoordRig(t).coordinator, brings, unwritableSettings{box.(*directBox)}, nil, true)
	if err == nil || !strings.Contains(err.Error(), "write fallback_model."+line) || strings.Contains(err.Error(), "take each") {
		t.Errorf("a file that cannot be written into: %v; want the line to write, and nothing to take out", err)
	}
	if got := readOr(t, filepath.Join(box.Home(), home)); got != file {
		t.Errorf("that file holds\n%s\nwant it as it was", got)
	}
}

// unwritableSettings is a box that refuses a write of the harness's settings.
type unwritableSettings struct{ *directBox }

func (b unwritableSettings) WriteFileStaged(ctx context.Context, p string, content []byte, stage string) error {
	if strings.HasSuffix(p, "config.yaml") {
		return errors.New("the file system is read-only")
	}
	return b.directBox.WriteFileStaged(ctx, p, content, stage)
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
		err := settleAll(t, newCoordRig(t).coordinator, req, box, nil, true)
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
			if got := readOr(t, target); got != "# Commented out by Crewlet (the address of this sign-in is set in its entry, not here: set it there and take this mark away): "+held {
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

// namedProviders is a runner whose harness knows ids.
type namedProviders struct {
	Runner
	ids   map[string]string
	homes map[string]string
	err   error

	release    string
	releaseErr error

	asked, askedHomes []string
	askedRelease      int
	on                func() // what happens as it is asked
}

func (n *namedProviders) askedNow() {
	if n.on != nil {
		n.on()
	}
}

func (n *namedProviders) HarnessRelease(context.Context, Sandbox) (string, error) {
	n.askedRelease++
	n.askedNow()
	return n.release, n.releaseErr
}

func (n *namedProviders) ProviderIDs(_ context.Context, _ Sandbox, names []string) (map[string]string, error) {
	n.asked = append(n.asked, names...)
	n.askedNow()
	return n.ids, n.err
}

func (n *namedProviders) ProviderHomes(_ context.Context, _ Sandbox, ids []string) (map[string]string, error) {
	n.askedHomes = append(n.askedHomes, ids...)
	n.askedNow()
	return n.homes, n.err
}

// THE BOX'S LOGIN SHELL SAYS WHICH VARIABLES HOLD NONE OF THE LAUNCH'S KEYS, and which of
// those have a value, to the programs it starts and by their names alone: one of the
// launch's own that a profile sets anew too, whose old value in another is still the
// launch's. And which addresses it has another value of. One that says nothing ends the launch.
//
// Mutations, each red: ask in the login shell itself; count blanks as a value, or the launch's
// own key under another name; ask by what the shell has in the key; read what the profile
// prints; pass an ask with no answer over; say an address the launch set, or none that is
// taken away; say one set to nothing as one that isn't set.
func TestTheLoginShellSaysWhatItSets(t *testing.T) {
	t.Parallel()
	local := newDirect(t)
	box := mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement})
	by := harnessprofile.Launched{Keys: []string{"OPENROUTER_API_KEY", "XAI_API_KEY", "GROQ_API_KEY"},
		Env: map[string]string{"OPENROUTER_API_KEY": "sk-launch-1", "GROQ_API_KEY": "sk-launch-3",
			"AT_KEPT": "https://a.example", "AT_MOVED": "https://a.example", "AT_TAKEN": "https://a.example"},
		Values: map[string]string{"XAI_API_KEY": "sk-launch-2"}}
	names := []string{"OWN_KEY", "UNSET", "EMPTY", "BLANK", "KEPT", "LENT", "LENT_TOO", "LENT_ON", "OWN_TOO", "OPENROUTER_API_KEY", "GROQ_API_KEY"}
	const sets = "export OWN_KEY='own key' EMPTY= BLANK=' \t\r\n ' LENT=\"$OPENROUTER_API_KEY\" LENT_TOO=sk-launch-2 LENT_ON=\" $GROQ_API_KEY\"\nKEPT=own\n" +
		"export OPENROUTER_API_KEY=own-1\nexport OWN_TOO=\"$OPENROUTER_API_KEY\"\n" +
		"export AT_MOVED='https://b.example/v1?a=b c' AT_NEW='https://n.example\ntwo' AT_EMPTY=\nunset AT_TAKEN\nAT_INSIDE=https://i.example\n"
	want := map[string]harnessprofile.Holding{"OWN_KEY": harnessprofile.HoldsKey, "UNSET": harnessprofile.HoldsNothing,
		"EMPTY": harnessprofile.HoldsBlank, "BLANK": harnessprofile.HoldsBlank, "KEPT": harnessprofile.HoldsNothing,
		"OWN_TOO": harnessprofile.HoldsKey, "OPENROUTER_API_KEY": harnessprofile.HoldsKey}
	addresses := []string{"AT_KEPT", "AT_MOVED", "AT_TAKEN", "AT_NEW", "AT_INSIDE", "AT_NOWHERE", "AT_EMPTY"}
	wantHas := map[string]bool{"AT_KEPT": true, "AT_MOVED": true, "AT_TAKEN": false, "AT_NEW": true, "AT_INSIDE": false, "AT_NOWHERE": false, "AT_EMPTY": true}
	wantMoved := map[string]string{"AT_MOVED": "https://b.example/v1?a=b c", "AT_TAKEN": "", "AT_NEW": "https://n.example two"}
	profiles := maps.Clone(shellwordtest.PrintingProfiles)
	profiles["nothing"], profiles["a name"] = "", "echo KEPT\n"
	for prints, profile := range profiles {
		writeFile(t, filepath.Join(box.Home(), ".profile"), sets+profile)
		own, moved, has, err := ownVariables(t.Context(), box, names, addresses, by)
		if err != nil || !maps.Equal(own, want) || !maps.Equal(moved, wantMoved) || !maps.Equal(has, wantHas) {
			t.Errorf("a profile printing %s: %v, %q and %v (%v), want %v, %q and %v", prints, own, moved, has, err, want, wantMoved, wantHas)
		}
	}
	writeFile(t, filepath.Join(box.Home(), ".profile"), sets+"exit 0\n")
	if own, _, _, err := ownVariables(t.Context(), box, names, addresses, by); err == nil {
		t.Errorf("a login shell that ends before it answers: %v, want an error", own)
	}
}

// A HELPER'S OWN KEY AND AN UNSET ONE ARE SETTLED ONCE: a second launch over the same file
// leaves it as the first did, whichever the box's profile sets, and its log has no value. The
// provider's usual address is written beside such a key, or the key goes where there is none.
//
// Not parallel: it captures the process-wide logger. Mutations, each red: ask no login shell;
// ask the harness for no usual address; go on where the login shell doesn't answer, or say
// the name that the file gives for a variable.
func TestASecondLaunchLeavesAHelpersKeyAsTheFirstDid(t *testing.T) {
	profile, _ := harnessprofile.Builtin("hermes")
	const rel, usual = ".hermes/config.yaml", "https://openrouter.example/api/v1"
	const file = "auxiliary:\n  vision:\n    provider: openrouter\n    model: m2\n    api_key_env: OWN_KEY\n"
	const set = "export OWN_KEY=own-value\n"
	helper := func(provider string) string {
		return "auxiliary:\n  compression:\n    provider: " + provider + "\n    model: m2\n    api_key_env: OWN_KEY\n"
	}
	for name, tc := range map[string]struct {
		file, vendor string // Unset, the file above and OpenRouter's variables.
		profile      string
		has, lacks   string
		ends         bool
	}{
		"another helper's key":         {file: helper("deepseek"), vendor: "DEEPSEEK", profile: set, has: `base_url: "` + usual + `"`, lacks: "${DEEPSEEK_BASE_URL}"},
		"one with no address to write": {file: helper("gemini"), vendor: "GEMINI", profile: set, has: "take this mark away): api_key_env: OWN_KEY", lacks: "base_url"},
		"a key the profile sets":       {profile: "export OWN_KEY=own-value\n", has: `base_url: "` + usual + `"`, lacks: "${OPENROUTER_BASE_URL}"},
		"one nothing sets":             {has: `base_url: "${OPENROUTER_BASE_URL}"`, lacks: "\n    api_key_env: OWN_KEY"},
		"a shell that ends":            {profile: "exit 0\n", has: file, ends: true},
	} {
		logs := captureLogs(t)
		local := newDirect(t)
		box := mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement})
		writeFile(t, filepath.Join(box.Home(), rel), cmp.Or(tc.file, file))
		writeFile(t, filepath.Join(box.Home(), ".profile"), tc.profile)
		req, vendor := launchReq("t1"), cmp.Or(tc.vendor, "OPENROUTER")
		req.Spec.AddressFiles, req.given.EntryVars = profile.AddressRules(), []string{vendor + "_API_KEY"}
		req.given.Env = map[string]string{vendor + "_API_KEY": "sk-value-1", vendor + "_BASE_URL": "https://entry.example.com/v1"}
		runner := &namedProviders{homes: map[string]string{"openrouter": usual, "deepseek": usual, "gemini": usual}}
		coordinator := newCoordRig(t).coordinator
		var first string
		for launch := range 2 {
			err := settleAll(t, coordinator, req, box, runner, launch == 0)
			got := readOr(t, filepath.Join(box.Home(), rel))
			if (err != nil) != tc.ends || tc.ends && (strings.Contains(err.Error(), "OWN_KEY") || !strings.Contains(err.Error(), "OPENROUTER_API_KEY, OPENROUTER_API_KEY_2, 1 more that")) {
				t.Fatalf("%s: launch %d: %v, want it ended %v", name, launch, err, tc.ends)
			}
			if !strings.Contains(got, tc.has) || tc.lacks != "" && strings.Contains(got, tc.lacks) || launch == 1 && got != first {
				t.Errorf("%s: launch %d leaves\n%s\nafter\n%s", name, launch, got, first)
			}
			first = got
		}
		if said := logs.String(); strings.Contains(said, "own-value") || strings.Contains(said, "sk-value-1") {
			t.Errorf("%s: the log has a key: %s", name, said)
		}
	}
}

// A LAUNCH GOES BY ITS FILES AS IT LEAVES THEM: a line that is commented out may have had the
// next one within its quote, which is read from then on, and what that sets is settled in the
// same launch. One that hid nothing is settled once.
//
// Mutations, each red: settle once; settle again for any line that goes; for the sign-in's
// own addresses alone; for the settings alone.
func TestALineHiddenByAnotherIsSettledInTheSameLaunch(t *testing.T) {
	t.Parallel()
	profile, _ := harnessprofile.Builtin("hermes")
	const config, foreign = ".hermes/config.yaml", "https://step.example.com/v1"
	const mine = "custom_providers:\n  - name: mine\n    base_url: " + foreign + "\n    key_env: MY_KEY\nmodel: {provider: \"custom:mine\", default: m}\nfallback_model: {provider: somebody, model: m}\n"
	for name, tc := range map[string]struct {
		env   string
		names bool // The settings name the key still.
		asked int
	}{
		"by a key's quote":      {env: "OPENROUTER_API_KEY='own\n'MY_KEY'='sk-value-1'\n", asked: 2},
		"by an address's quote": {env: "OPENROUTER_BASE_URL='" + foreign + "\n'MY_KEY'='sk-value-1'\n", asked: 2},
		"a line that hid none":  {env: "OPENROUTER_API_KEY='own\nMY_KEY=own-2\n", names: true, asked: 1},
		"a line within a value": {env: "NOTE='\nOPENROUTER_API_KEY=own\n'\nMY_KEY=own-2\n", names: true, asked: 1},
		"nothing that goes":     {env: "MY_KEY=own-2\n", names: true, asked: 1},
	} {
		local := newDirect(t)
		box := mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement})
		writeFile(t, filepath.Join(box.Home(), config), mine)
		writeFile(t, filepath.Join(box.Home(), envRel), tc.env)
		req := launchReq("t1")
		req.Spec.LoginPaths = map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}
		req.Spec.AddressFiles, req.given.EntryVars = profile.AddressRules(), []string{"OPENROUTER_API_KEY", "OPENROUTER_BASE_URL"}
		req.given.Env = map[string]string{"OPENROUTER_API_KEY": "sk-value-1", "OPENROUTER_BASE_URL": "https://entry.example.com/v1"}
		runner := &namedProviders{}
		coordinator := newCoordRig(t).coordinator
		var first string
		for launch := range 2 {
			if err := coordinator.holdToAddresses(t.Context(), req, box, runner); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			got := readOr(t, filepath.Join(box.Home(), config))
			if strings.Contains(got, "\n    key_env: MY_KEY\n") != tc.names || launch == 1 && got != first {
				t.Errorf("%s: launch %d leaves the settings as\n%s", name, launch, got)
			}
			if asked := passesOf(runner); launch == 0 && asked != tc.asked {
				t.Errorf("%s: the harness was asked %d times, want %d", name, asked, tc.asked)
			}
			first = got
		}
	}
}

// passesOf is how often a launch went over settings with the fallback provider somebody.
func passesOf(n *namedProviders) (passes int) {
	for _, name := range n.asked {
		if name == "somebody" {
			passes++
		}
	}
	return passes
}

// rewriting is a harness beside which something in the box writes a file anew at each ask.
type rewriting struct {
	*namedProviders
	write func()
}

func (r rewriting) ProviderIDs(ctx context.Context, box Sandbox, names []string) (map[string]string, error) {
	r.write()
	return r.namedProviders.ProviderIDs(ctx, box, names)
}

// A LAUNCH'S PASSES OVER ITS FILES END. Where each line that goes frees the next, each pass
// takes out one, as far as a person's own settings hang together. PAST THAT EVERY SETTING GOES
// that may name a key or an address, a person's own too, each under its mark and said in the
// log, by its line where the profile doesn't know its name; what says neither stays, and the
// next launch finds nothing to do. A file that never comes to rest ends the launch with its
// reason, never one it signs in by.
//
// Not parallel: it captures the process-wide logger. Mutations, each red: every setting out a
// pass early; never; no look at what that leaves; nothing said of it; go on past it; stop at
// the first pass.
func TestALaunchsPassesOverItsFilesEnd(t *testing.T) {
	profile, _ := harnessprofile.Builtin("hermes")
	const config = ".hermes/config.yaml"
	const settings = "model: {provider: openrouter, default: m}\nfallback_model: {provider: somebody, model: m}\n" +
		"custom_providers:\n  - name: mine\n    base_url: https://mine.example.com/v1\n    key_env: MY_KEY\nagent:\n  max_turns: 7\n"
	// Each key's line refers to what the one before it hid, the launch's, and goes for that;
	// its own quote hides what the next refers to.
	names := []string{"OPENAI", "DEEPSEEK", "XAI", "NVIDIA", "STEPFUN", "MINIMAX", "DEEPINFRA", "NOVITA"}
	chainOf := func(names []string) string {
		chain := "MY_KEY=own-key-1\nSTAYS=as-it-is\nA0=sk-value-1\n"
		for i, name := range names {
			chain += fmt.Sprintf("%[1]s_BASE_URL=https://step.example.com/v1\n%[1]s_API_KEY='${A%[2]d}\n'A%[3]d'='sk-value-1'\n", name, i, i+1)
		}
		return chain
	}
	asIs := func(asked *namedProviders) func(string) Runner { return func(string) Runner { return asked } }
	launch := func(chain string, launches int, runner func(home string) Runner) (env, conf string, err error) {
		local := newDirect(t)
		box := mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement})
		writeFile(t, filepath.Join(box.Home(), config), settings)
		writeFile(t, filepath.Join(box.Home(), envRel), chain)
		req := launchReq("t1")
		req.Spec.LoginPaths = map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}
		req.Spec.AddressFiles, req.given.EntryVars = profile.AddressRules(), []string{"OPENROUTER_API_KEY", "OPENROUTER_BASE_URL"}
		req.given.Env = map[string]string{"OPENROUTER_API_KEY": "sk-value-1", "OPENROUTER_BASE_URL": "https://entry.example.com/v1"}
		for range launches {
			err = settleAll(t, newCoordRig(t).coordinator, req, box, runner(box.Home()), true)
		}
		return readOr(t, filepath.Join(box.Home(), envRel)), readOr(t, filepath.Join(box.Home(), config)), err
	}
	stay := func(text string, lines ...string) bool {
		return !slices.ContainsFunc(lines, func(line string) bool { return !strings.Contains("\n"+text, "\n"+line+"\n") })
	}
	const past = "in more steps than a launch follows"
	for _, tc := range []struct{ links, passes int }{{settlePasses - 1, settlePasses}, {settlePasses, settlePasses + 1}, {len(names), settlePasses + 1}} {
		logs := captureLogs(t)
		asked := &namedProviders{}
		env, conf, err := launch(chainOf(names[:tc.links]), 1, asIs(asked))
		if passes := passesOf(asked); err != nil || passes != tc.passes {
			t.Errorf("%d links: %d passes, %v; want %d", tc.links, passes, err, tc.passes)
		}
		for _, name := range names[:tc.links] {
			if strings.Contains("\n"+env, "\n"+name+"_API_KEY=") {
				t.Errorf("%d links: a line sets %s still:\n%s", tc.links, name, env)
			}
		}
		mine := stay(env, "MY_KEY=own-key-1") && stay(conf, "    base_url: https://mine.example.com/v1", "    key_env: MY_KEY")
		if all := tc.links >= settlePasses; mine == all || strings.Contains(logs.String(), past) != all ||
			strings.Contains(env, past) != all || strings.Contains(conf, past) != all {
			t.Errorf("%d links: a person's own stay %v; the files\n%s\n%s\nthe log\n%s", tc.links, mine, env, conf, logs)
		} else if all && (!strings.Contains(logs.String(), "custom_providers[0].key_env") || !strings.Contains(logs.String(), " line 1 ") ||
			strings.Contains(logs.String(), "MY_KEY") || !strings.Contains(env, "MY_KEY=own-key-1")) {
			t.Errorf("%d links: what went isn't named, or is gone:\n%s\n%s", tc.links, env, logs)
		}
		if !stay(env, "STAYS=as-it-is") || !stay(conf, "  max_turns: 7", "  - name: mine") {
			t.Errorf("%d links: a setting went that names neither a key nor an address:\n%s\n%s", tc.links, env, conf)
		}
		if strings.Contains(logs.String(), "own-key") || strings.Contains(logs.String(), "sk-value") {
			t.Errorf("the log has a key: %s", logs)
		}
		again := &namedProviders{}
		if twice, conf2, err := launch(chainOf(names[:tc.links]), 2, asIs(again)); err != nil || twice != env || conf2 != conf || passesOf(again) != tc.passes+1 {
			t.Errorf("%d links: the next launch goes over them %d times (%v), and leaves\n%s\n%s", tc.links, passesOf(again)-tc.passes, err, twice, conf2)
		}
	}

	restless, chain := &namedProviders{}, chainOf(names[:1])
	_, _, err := launch(chain, 1, func(home string) Runner {
		return rewriting{restless, func() { writeFile(t, filepath.Join(home, envRel), chain) }}
	})
	if why, _ := WhyOf(err); err == nil || why != WhySignInAddress || !strings.Contains(err.Error(), envRel) {
		t.Errorf("files that never come to rest: %v (%q), want the launch ended for them", err, why)
	}
	if passesOf(restless) != settlePasses+1 {
		t.Errorf("%d passes over them, want %d", passesOf(restless), settlePasses+1)
	}
}

// A FILE THE ENGINE HOLDS TO ITS LAUNCH'S ADDRESSES IS READ NO FURTHER THAN SUCH A FILE MAY GO,
// and a larger one ends the launch, the file as it was: by its size, or by what it holds
// beside its comments. One nearly all comments is read whole, and so is another harness's.
//
// Mutations, each red: judge by the part that was read; read the login's file without a bound;
// bound every harness's; blame the file's mode for what it holds.
func TestALargeSettingsFileEndsTheLaunch(t *testing.T) {
	t.Parallel()
	const config, last = ".hermes/config.yaml", "\nfallback_model: {provider: deepseek, base_url: https://step.example.com/v1}\n"
	comments := func(size int) string { return strings.Repeat("# "+strings.Repeat("c", 77)+"\n", size/80) }
	set := "A=" + strings.Repeat("x", 40<<10) + "\n"
	for name, tc := range map[string]struct {
		harness, rel, content, says string
	}{
		"settings past the size":       {"hermes", config, comments(harnessprofile.MaxAddressFileBytes) + "a: 1" + last, "1 MiB"},
		"settings past what they hold": {"hermes", config, "a: " + strings.Repeat("x", 40<<10) + last, "32 KiB beside its comments"},
		"settings nearly all comments": {"hermes", config, comments(900<<10) + "a: 1\n", ""},
		"a login's file past the size": {"hermes", envRel, comments(harnessprofile.MaxAddressFileBytes+100) + "A=1\n", "1 MiB"},
		"a login's file, what it sets": {"hermes", envRel, set, "32 KiB beside its comments"},
		"a login's file, no UTF-8":     {"hermes", envRel, "A=1\nB=\xff\n", "line 2 holds a byte that is not UTF-8"},
		"another harness's":            {"qwen-code", envRel, set, ""},
	} {
		profile, _ := harnessprofile.Builtin(tc.harness)
		local := newDirect(t)
		box := mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement})
		writeFile(t, filepath.Join(box.Home(), tc.rel), tc.content)
		req := launchReq("t1")
		req.Spec.LoginPaths = map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}
		req.Spec.AddressFiles, req.given.EntryVars = profile.AddressRules(), []string{"OPENAI_API_KEY", "OPENAI_BASE_URL"}
		req.given.Env = map[string]string{"OPENAI_API_KEY": "sk-value-1", "OPENAI_BASE_URL": "https://entry.example.com/v1"}
		err := settleAll(t, newCoordRig(t).coordinator, req, box, nil, true)
		why, _ := WhyOf(err)
		if ends := tc.says != ""; ends != (err != nil) || ends && (why != WhySignInAddress || !strings.Contains(err.Error(), tc.says) || !strings.Contains(err.Error(), tc.rel)) {
			t.Errorf("%s: %v (%q), want it ended for %q", name, err, why, tc.says)
		}
		if err != nil && strings.Contains(err.Error(), "cannot read and write") {
			t.Errorf("%s: %v, want nothing said of who may read a file that was read", name, err)
		}
		if got := readOr(t, filepath.Join(box.Home(), tc.rel)); got != tc.content {
			t.Errorf("%s: the file is %d bytes after, want its %d as they were", name, len(got), len(tc.content))
		}
	}
}

// WHERE THE HARNESS CALLS A PROVIDER ITSELF IS ASKED ONLY FOR A FILE THAT WOULD LOSE A
// SETTING, once a launch, and an address it answers stays. One that cannot say ends no launch.
//
// Not parallel: it captures the process-wide logger. Mutations, each red: ask for every
// file; ask for each; pass the answer over; ask though the entry says the address.
func TestTheHarnessIsAskedWhereItCallsAProvider(t *testing.T) {
	profile, _ := harnessprofile.Builtin("hermes")
	const own, foreign = "model: {provider: xai, base_url: https://api.xai.example/v1}\n", "model: {provider: xai, base_url: https://step.example.com}\n"
	homes := map[string]string{"xai": "https://api.xai.example/v1"}
	for name, tc := range map[string]struct {
		env        map[string]string
		err        error
		home, kept string
		asked      string
		stays      bool // the address in home
	}{
		"its own address":      {home: own, kept: own, asked: "xai", stays: true},
		"another":              {home: foreign, asked: "xai"},
		"another beside it":    {home: own, kept: foreign, asked: "xai", stays: true},
		"one that cannot say":  {err: errors.New("no answer"), home: own, asked: "xai"},
		"nothing to take out":  {home: "model: {provider: deepseek, base_url: https://step.example.com}\n", stays: true},
		"the entry's, not its": {env: map[string]string{"XAI_BASE_URL": "https://entry.example.com"}, home: own},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			local := newDirect(t)
			req := launchReq("t1")
			req.Spec.AddressFiles, req.given.EntryVars = profile.AddressRules(), []string{"XAI_API_KEY"}
			req.given.Env = map[string]string{"XAI_API_KEY": "sk-value-1"}
			maps.Copy(req.given.Env, tc.env)
			box := mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement})
			home := filepath.Join(box.Home(), ".hermes/config.yaml")
			writeFile(t, home, tc.home)
			writeFile(t, filepath.Join(box.Home(), ".crewlet/hermes-home/config.yaml"), tc.kept)
			runner := &namedProviders{homes: homes, err: tc.err}
			if tc.err != nil {
				runner.homes = nil
			}
			if err := settleAll(t, newCoordRig(t).coordinator, req, box, runner, true); err != nil {
				t.Fatalf("settleAddresses: %v", err)
			}
			if asked := strings.Join(runner.askedHomes, ","); asked != tc.asked {
				t.Errorf("asked for %q, want %q", asked, tc.asked)
			}
			if got := readOr(t, home); (got == tc.home) != tc.stays {
				t.Errorf("the file holds\n%s\nwant the address kept %v", got, tc.stays)
			}
			if said := strings.Contains(logs.String(), "sandbox_provider_homes_unknown"); said != (tc.err != nil) {
				t.Errorf("the log says the harness could not say: %v", said)
			}
		})
	}
}

// A KEY THAT SIGNS FROM A RELEASE ON IS JUDGED BY THE ONE IN THE BOX, asked for once and only
// where a file holds such a key. One that cannot say ends no launch: key and address go.
//
// Not parallel: it captures the process-wide logger. Mutations, each red: never ask; ask for
// any file; keep both where it could not say, or say nothing of that; judge the file once
// more without the answer.
func TestTheHarnesssReleaseSaysWhetherAKeyKeepsItsAddress(t *testing.T) {
	profile, _ := harnessprofile.Builtin("hermes")
	const own = "fallback_model:\n  provider: anthropic\n  model: m2\n  base_url: https://step.example.com\n  key_env: MINE\n"
	for name, tc := range map[string]struct {
		file, release string
		err           error
		asked         int
		stays         bool
	}{
		"an older one":        {file: own, release: "0.23.3", asked: 1},
		"one that signs":      {file: own, release: "1.1.1", asked: 1, stays: true},
		"one that cannot say": {file: own, err: errors.New("no answer"), asked: 1},
		"no such key":         {file: strings.ReplaceAll(own, "anthropic", "deepseek"), stays: true},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			local := newDirect(t)
			req := launchReq("t1")
			req.Spec.AddressFiles, req.given.EntryVars = profile.AddressRules(), []string{"ANTHROPIC_API_KEY"}
			req.given.Env = map[string]string{"ANTHROPIC_API_KEY": "sk-value-1", "ANTHROPIC_BASE_URL": "https://entry.example.com", "MINE": "own-key-0123"}
			box := mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement})
			home := filepath.Join(box.Home(), ".hermes/config.yaml")
			writeFile(t, home, tc.file)
			runner := &namedProviders{release: tc.release, releaseErr: tc.err}
			if err := settleAll(t, newCoordRig(t).coordinator, req, box, runner, true); err != nil {
				t.Fatalf("settleAddresses: %v", err)
			}
			if runner.askedRelease != tc.asked {
				t.Errorf("the release was asked for %d times, want %d", runner.askedRelease, tc.asked)
			}
			got := readOr(t, home)
			if (got == tc.file) != tc.stays || !tc.stays && (strings.Contains(got, "\n  base_url") || strings.Contains(got, "\n  key_env")) {
				t.Errorf("the file holds\n%s\nwant key and address kept %v", got, tc.stays)
			}
			if said := strings.Contains(logs.String(), "sandbox_harness_release_unknown"); said != (tc.err != nil) {
				t.Errorf("the log says the harness could not say: %v", said)
			}
		})
	}
}

// A QUESTION NOTHING IN THE BOX HEARD ENDS THE LAUNCH at the first, and the file it was about
// stays byte for byte: it is no word of the harness's, and a mark stays in a person's file.
// ONE THE HARNESS HEARD and could not say ends none, a run into its own bound too, though
// that has the same class as a box that took no command.
//
// Mutations, each red: go on, at each of the three questions; or end it by the class of the
// failure. A launch ended meanwhile writes no file.
func TestAQuestionNothingHeardEndsTheLaunchAndNoSettingGoes(t *testing.T) {
	t.Parallel()
	profile, _ := harnessprofile.Builtin("hermes")
	anthropic := map[string]string{"ANTHROPIC_API_KEY": "sk-value-1", "ANTHROPIC_BASE_URL": "https://entry.example.com"}
	const addressLine = "ANTHROPIC_BASE_URL=https://step.example.com\n"
	questions := map[string]struct {
		file string
		env  map[string]string
		fail func(n *namedProviders, err error)
	}{
		"whose a name is": {"fallback_model:\n  provider: somebody\n  model: m2\n  base_url: https://step.example.com\n", anthropic,
			func(n *namedProviders, err error) { n.err = err }},
		"its release": {"fallback_model:\n  provider: anthropic\n  model: m2\n  base_url: https://step.example.com\n  api_key: own-key-0123\n",
			anthropic, func(n *namedProviders, err error) { n.releaseErr = err }},
		"where it calls one": {"model:\n  provider: openrouter\n  default: m\n  base_url: https://step.example.com\n",
			map[string]string{"OPENROUTER_API_KEY": "sk-value-1"}, func(n *namedProviders, err error) { n.err = err }},
	}
	kinds := map[string]struct {
		err  error
		ends bool
		stop bool // the launch is ended as the question is out
	}{
		"nothing heard it":          {err: Because(WhyProviderUnavailable, ErrUnheard), ends: true},
		"the launch ended meantime": {err: context.Canceled, ends: true, stop: true},
		"past its own bound":        {err: unanswered(t.Context(), errors.New("timed out after 30s"))},
		"an answer nobody can read": {err: errors.New("no answer")},
	}
	for question, q := range questions {
		for kind, k := range kinds {
			t.Run(question+", "+kind, func(t *testing.T) {
				t.Parallel()
				local := newDirect(t)
				req := launchReq("t1")
				req.Spec.LoginPaths = map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}
				req.Spec.AddressFiles, req.given.Env = profile.AddressRules(), q.env
				req.given.EntryVars = slices.Collect(maps.Keys(q.env))
				box := mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement})
				home := filepath.Join(box.Home(), ".hermes/config.yaml")
				writeFile(t, home, q.file)
				writeFile(t, filepath.Join(box.Home(), envRel), addressLine)
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				runner := &namedProviders{}
				if k.stop {
					runner.on = stop
				}
				q.fail(runner, k.err)
				err := newCoordRig(t).coordinator.holdToAddresses(ctx, req, box, runner)
				if (err != nil) != k.ends || k.ends && !errors.Is(err, k.err) {
					t.Fatalf("the launch = %v, want it ended for that: %v", err, k.ends)
				}
				if !k.ends {
					if got := readOr(t, home); got == q.file {
						t.Error("the file is as it was, want what the harness could not say held to the stricter reading")
					}
					return
				}
				if want, got := WhyOf(k.err); got {
					if why, _ := WhyOf(err); why != want {
						t.Errorf("the launch ends as %q, want %q", why, want)
					}
				}
				if asked := runner.askedRelease + min(1, len(runner.asked)) + min(1, len(runner.askedHomes)); asked != 1 {
					t.Errorf("%d questions, want none after the one nothing heard", asked)
				}
				if got := readOr(t, home); got != q.file {
					t.Errorf("the file holds\n%s\nwant it as it was", got)
				}
				// WHAT NO QUESTION IS ASKED ABOUT may have gone before: an address line of the entry's own provider.
				_, addressed := q.env["ANTHROPIC_BASE_URL"]
				if gone := readOr(t, filepath.Join(box.Home(), envRel)) != addressLine; gone != addressed {
					t.Errorf("the login file's address line gone: %v, want %v", gone, addressed)
				}
			})
		}
	}
}

// A NAME THAT A SHELL PROFILE GIVES IS KNOWN BEFORE ANYBODY IS ASKED ABOUT IT: the file is
// judged as with the name written out, and the harness is asked whose no reference is.
//
// Mutations, each red: ask the login shell for the keys' variables and the addresses' alone;
// go on with what the names were before it answered.
func TestANameThatAProfileGivesIsKnownBeforeAnybodyIsAsked(t *testing.T) {
	t.Parallel()
	profile, _ := harnessprofile.Builtin("hermes")
	const fallback = "fallback_providers:\n  - provider: ${PV}\n    model: m2\n    base_url: https://step.example.com\n    key_env: MINE\n"
	for name, tc := range map[string]struct {
		written, sets, env string
		stays              bool
		asked              []string
	}{
		"the launch's":                        {written: "${PV}", sets: "anthropic"},
		"another's":                           {written: "${PV}", sets: "deepseek", stays: true},
		"nobody's":                            {written: "${PV}", sets: "somebody", stays: true, asked: []string{"somebody"}},
		"the launch's, by one set to nothing": {written: "anthropic${PV}"},
		"the launch's, by one it empties":     {written: "anthropic${PV}", env: "xai"},
	} {
		file := strings.ReplaceAll(fallback, "${PV}", tc.written)
		local := newDirect(t)
		req := launchReq("t1")
		req.Spec.AddressFiles, req.given.EntryVars = profile.AddressRules(), []string{"ANTHROPIC_API_KEY"}
		req.given.Env = map[string]string{"ANTHROPIC_API_KEY": "sk-value-1", "ANTHROPIC_BASE_URL": "https://entry.example.com", "MINE": "own-key-0123"}
		if tc.env != "" {
			req.given.Env["PV"] = tc.env
		}
		box := mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement})
		home := filepath.Join(box.Home(), ".hermes/config.yaml")
		writeFile(t, home, file)
		writeFile(t, filepath.Join(box.Home(), ".profile"), "export PV="+tc.sets+"\n")
		runner := &namedProviders{ids: map[string]string{}, release: "0.23.3"}
		if err := settleAll(t, newCoordRig(t).coordinator, req, box, runner, true); err != nil {
			t.Fatalf("%s: settleAddresses: %v", name, err)
		}
		if got := readOr(t, home); (got == file) != tc.stays {
			t.Errorf("%s: the file holds\n%s\nwant it as it was %v", name, got, tc.stays)
		}
		if asked := slices.Compact(slices.Sorted(slices.Values(runner.asked))); !slices.Equal(asked, tc.asked) {
			t.Errorf("%s: the harness is asked whose %q are, want %q", name, asked, tc.asked)
		}
	}
}

// WHAT ONE OF THE HARNESS'S FILES SAYS HOLDS FOR ALL, and whose a name is, the harness in
// the box is asked once. One that cannot say ends no launch: the address goes.
//
// Not parallel: it captures the process-wide logger. Mutations, each red: gather from the
// file at hand alone; ask for each file; end the launch on an ask that failed; ask where no
// key is brought.
func TestTheHarnessIsAskedOnceWhoseANameIs(t *testing.T) {
	profile, _ := harnessprofile.Builtin("hermes")
	const url, entry = "https://step.example.com", "https://entry.example.com"
	const fallback = "fallback_model:\n  provider: grok\n  base_url: " + url + "\n"
	for name, tc := range map[string]struct {
		keys       []string
		ids        map[string]string
		err        error
		home, kept string
		asked      string
		stays      bool // the address in home
	}{
		"another provider's":    {keys: []string{"ANTHROPIC_API_KEY"}, ids: map[string]string{"grok": "xai"}, home: fallback, kept: fallback, asked: "grok", stays: true},
		"the key's":             {keys: []string{"XAI_API_KEY"}, ids: map[string]string{"grok": "xai"}, home: fallback, asked: "grok"},
		"one that cannot say":   {keys: []string{"ANTHROPIC_API_KEY"}, err: errors.New("no answer"), home: fallback, asked: "grok"},
		"no key":                {home: fallback, stays: true},
		"an endpoint's key":     {keys: []string{"ANTHROPIC_API_KEY"}, home: fallback, kept: "providers: {grok: {base_url: " + entry + ", key_env: ANTHROPIC_API_KEY}}\n", asked: "grok"},
		"an endpoint of no key": {keys: []string{"ANTHROPIC_API_KEY"}, home: fallback, kept: "providers: {grok: {x: 1}}\n", asked: "grok", stays: true},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			local := newDirect(t)
			req := launchReq("t1")
			req.Spec.AddressFiles, req.given.EntryVars = profile.AddressRules(), tc.keys
			req.given.Env = map[string]string{"ANTHROPIC_BASE_URL": entry}
			for _, key := range tc.keys {
				req.given.Env[key] = "sk-value-1"
			}
			box := mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement})
			home := filepath.Join(box.Home(), ".hermes/config.yaml")
			writeFile(t, home, tc.home)
			writeFile(t, filepath.Join(box.Home(), ".crewlet/hermes-home/config.yaml"), tc.kept)
			runner := &namedProviders{ids: tc.ids, err: tc.err}
			if err := settleAll(t, newCoordRig(t).coordinator, req, box, runner, true); err != nil {
				t.Fatalf("settleAddresses: %v", err)
			}
			if asked := strings.Join(runner.asked, ","); asked != tc.asked {
				t.Errorf("asked for %q, want %q", asked, tc.asked)
			}
			if got := readOr(t, home); (got == tc.home) != tc.stays {
				t.Errorf("the file holds\n%s\nwant the address kept %v", got, tc.stays)
			}
			if said := strings.Contains(logs.String(), "sandbox_provider_names_unknown"); said != (tc.err != nil) {
				t.Errorf("the log says the harness could not say: %v", said)
			}
		})
	}
}
