package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/shellword"
)

// givenOf is what a box is given with token in each credential position: its
// environment, a setup file and a server's header.
func givenOf(token string) Given {
	return Given{
		Env:     map[string]string{"TOOL_TOKEN": token + "-env"},
		Setup:   []SetupStep{{Name: "login", Files: map[string]string{".tool/token": token + "-file"}}},
		Secrets: []string{token + "-env", token + "-file"},
		MCPServers: map[string]MCPServer{"tracker": {Name: "tracker", Transport: TransportHTTP,
			URL: "https://mcp.example.com/", Headers: map[string]string{"Authorization": token + "-header"}}},
	}
}

// waitingForMemory launches t1 on a node whose box line is full, handing it
// what given reads, and runs waited once the launch waits. free gives the line
// back, ended is the launch's end, and stop cancels it.
func waitingForMemory(t *testing.T, given func(context.Context) (Given, error), waited func()) (rig *coordRig,
	free, stop func(), ended <-chan error) {

	t.Helper()
	return waitingForMemoryWith(t, func(req *LaunchRequest) { req.Given = given }, waited)
}

// waitingForMemoryWith is [waitingForMemory] of a request with set its caller's.
func waitingForMemoryWith(t *testing.T, set func(*LaunchRequest), waited func()) (rig *coordRig,
	free, stop func(), ended <-chan error) {

	t.Helper()
	budget := NewBoxBudget(memoryRoom(4), nil)
	rig = newCoordRigWith(t, func(o *CoordinatorOptions) { o.BoxBudget = budget })
	held, err := budget.Admit(t.Context(), memoryRoom(4), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	held.Bind("another-box", "another-job")
	budget.Recount(budget.Mark(), map[string]BoxHold{"another-box": {Launch: "another-job", Room: memoryRoom(4)}})
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	req := launchReq("t1")
	req.BoxRoom = memoryRoom(4)
	set(&req)
	done := make(chan error, 1)
	go func() {
		_, err := rig.coordinator.Launch(ctx, rig.manager, req)
		done <- err
	}()
	synctest.Wait()
	if rig.coordinator.RoomWaits().Launches != 1 {
		t.Fatal("the premise: the launch waits for the node's memory")
	}
	waited()
	return rig, func() { budget.Release("another-box") }, cancel, done
}

// A BOX IS GIVEN WHAT ITS SEAT HAS ONCE THE LAUNCH'S WAITS ARE OVER. A token
// may be issued for ten minutes, and a launch may wait longer for its node's
// memory, so what the box is given is read once, after that wait and before
// the box exists: its environment, its setup, its servers, and the values its
// session is scrubbed of, which its maker holds before the box runs anything.
//
// Mutations, each red: read it before the wait; read it twice; read it once
// the box is made; hand the box's maker no secrets.
func TestABoxIsGivenWhatItsSeatHasOnceTheLaunchsWaitsAreOver(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		now, reads, boxed := "before", 0, false
		var provider *FakeProvider
		rig, free, _, ended := waitingForMemory(t, func(context.Context) (Given, error) {
			reads++
			boxed = boxed || provider.Box("box-1") != nil
			return givenOf(now), nil
		}, func() { now = "after" })
		provider = rig.provider
		if reads != 0 {
			t.Fatalf("what the box is given was read %d times while the launch waited", reads)
		}
		free()
		if err := <-ended; err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if reads != 1 || boxed {
			t.Fatalf("what the box is given was read %d times, with a box already made %v; want once, before it",
				reads, boxed)
		}
		spec, started := rig.provider.SpecOf("box-1"), rig.runner.Started()
		for _, want := range []string{"after-env", "after-file", "after-header"} {
			if !slices.Contains(spec.Secrets, want) {
				t.Errorf("the box was made without %q among its secrets: %q", want, spec.Secrets)
			}
		}
		file, err := rig.provider.Box("box-1").ReadFile(t.Context(), ".tool/token")
		if err != nil || string(file) != "after-file" {
			t.Errorf("the box's setup wrote %q (%v), want the token as it is now", file, err)
		}
		if len(started) != 1 || spec.Env["TOOL_TOKEN"] != "after-env" || started[0].Env["TOOL_TOKEN"] != "after-env" ||
			started[0].MCPServers["tracker"].Headers["Authorization"] != "after-header" {
			t.Errorf("the box was made with %v and its job started as %+v, want each token as it is now",
				spec.Env, started)
		}
	})
}

// A LAUNCH THAT ENDS WAITING ISSUES NOTHING: what its box would have been given
// is never read.
//
// Mutation: read it before the wait, and it goes red.
func TestALaunchThatEndsWaitingReadsNothingForItsBox(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		reads := 0
		_, _, stop, ended := waitingForMemory(t, func(context.Context) (Given, error) {
			reads++
			return Given{}, nil
		}, func() {})
		stop()
		if err := <-ended; err == nil || reads != 0 {
			t.Fatalf("a launch stopped while it waited ended %v over %d reads, want an error and none", err, reads)
		}
	})
}

// A TURN'S NEXT JOB, ITS BOX LOST, IS GIVEN WHAT ITS SEAT HAS THEN: nothing the
// first launch read reaches the second box, its job or its secrets.
//
// Mutation: keep the first launch's answer for the turn, and it goes red.
func TestARelaunchAfterALostBoxReusesNothingItsFirstLaunchRead(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, _ := keepingRig(t)
		tokens := []string{"first", "second"}
		reads := 0
		started := relaunchedOverPasses(t, rig, func(req *LaunchRequest) {
			req.Given = func(context.Context) (Given, error) {
				reads++
				if reads == 2 {
					rig.provider.Vanish("box-1", true)
				}
				return givenOf(tokens[reads-1]), nil
			}
		})
		if len(started) != 2 || reads != 2 || rig.provider.Box("box-2") == nil {
			t.Fatalf("%d jobs started over %d reads, want two over two, the second in a new box", len(started), reads)
		}
		spec, job := rig.provider.SpecOf("box-2"), started[1]
		if spec.Env["TOOL_TOKEN"] != "second-env" || !slices.Contains(spec.Secrets, "second-header") {
			t.Errorf("the new box was made with %v and the secrets %q, want the second read's", spec.Env, spec.Secrets)
		}
		for what, held := range map[string]string{
			"box": fmt.Sprintf("%+v", spec), "job": fmt.Sprintf("%+v %+v %s", job.Env, job.MCPServers, job.System),
		} {
			for _, old := range []string{"first-env", "first-file", "first-header"} {
				if strings.Contains(held, old) {
					t.Errorf("the new %s holds %q, which the first launch read", what, old)
				}
			}
		}
	})
}

// A LAUNCH STOPPED WHILE IT WAITED READS NOTHING AND MAKES NO BOX, whichever way
// the stop is met: a person's, decided on its run, also where the seat was
// resumed before the memory came, and its turn's fence closing. One stopped
// while what its box is given was being read makes no box, and is told as the stop
// where its caller ended with it.
//
// Mutations, each red: go on without asking after the wait; go on without
// asking after the read; ask the fence alone; ask the run's stop alone; ask the
// caller's end first.
func TestALaunchStoppedBeforeItsBoxMakesNone(t *testing.T) {
	t.Parallel()
	closed := errors.New("the seat moved")
	for name, tc := range map[string]struct {
		// stopped is the way it ends: a person's stop with the seat resumed at
		// once, so its fence is open, else its fence closing,
		// inRead while the read is under way rather than in the wait,
		// callerToo where its caller ends with it.
		stopped, inRead, callerToo bool
	}{
		"a person's stop in the wait, the seat resumed": {stopped: true}, "its fence closes in the wait": {},
		"a person's stop in the read, the seat resumed": {stopped: true, inRead: true}, "its fence closes in the read": {inRead: true},
		"a person's stop in the read, its caller ended": {stopped: true, inRead: true, callerToo: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				var rig *coordRig
				var over error
				var cancel func()
				reads := 0
				end := func() {
					if tc.callerToo {
						defer cancel()
					}
					if !tc.stopped {
						over = closed
						return
					}
					if err := rig.coordinator.StopSeat(t.Context(), "swe", RunStop{By: "founder"}); err != nil {
						t.Errorf("StopSeat: %v", err)
					}
				}
				made, free, stop, ended := waitingForMemoryWith(t, func(req *LaunchRequest) {
					req.Fence = func() error { return over }
					req.Given = func(context.Context) (Given, error) {
						reads++
						if tc.inRead {
							end()
						}
						return givenOf("issued"), nil
					}
				}, func() {})
				rig, cancel = made, stop
				if !tc.inRead {
					end()
				}
				free()
				want, wantReads := closed, 0
				if tc.stopped {
					want = ErrRunEnding
				}
				if tc.inRead {
					wantReads = 1
				}
				if err := <-ended; !errors.Is(err, want) || reads != wantReads {
					t.Errorf("the launch ended %v over %d reads, want %v over %d", err, reads, want, wantReads)
				}
				if rig.provider.Box("box-1") != nil || len(rig.runner.Started()) != 0 {
					t.Error("a launch that was over made its box")
				}
				if held := rig.coordinator.BoxBudget().Held(); held != (BoxRoom{}) {
					t.Errorf("a launch that was over still holds %+v of the node's memory", held)
				}
			})
		})
	}
}

// THE RUN IS TOLD ITS PROVIDER where the launch brings its key and address and nobody names
// one: by the job's environment, never the launch's settings.
//
// Mutations, each red: leave the step out; write into what the seat was given; look at no
// file; name it over a provider or an address of a person's own; comment auto out beside one.
func TestARunIsToldItsProviderWhereNobodyNamesIt(t *testing.T) {
	t.Parallel()
	profile, _ := harnessprofile.Builtin("hermes")
	for name, tc := range map[string]struct {
		named, file, env, op, shell, want string // op is the home's .op.env.
		less                              bool   // The entry's address is left out.
	}{
		"by nobody":                 {want: "openrouter"},
		"by a person":               {named: "xai", want: "xai"},
		"by nobody, a model's name": {file: "model: {default: m}\n", want: "openrouter"},
		"by nobody, auto":           {file: "model:\n  provider: auto\n  default: m\n", want: "openrouter"},
		"by a person, in a file":    {file: "model:\n  provider: deepseek\n  default: m\n"},
		"by a person, in .env":      {env: "HERMES_INFERENCE_PROVIDER=xai\n"},
		"by a person, in .op.env":   {op: "HERMES_INFERENCE_PROVIDER=custom:mine\n"},
		"by nobody, auto in .env":   {env: "HERMES_INFERENCE_PROVIDER=auto\n", want: "openrouter"},
		"their own address, auto":   {file: "model:\n  provider: auto\n  default: m\n  base_url: https://own.example.com\n  api_key: own\n"},
		"an address of their own":   {file: "model: {default: m, base_url: 'https://own.example.com', api_key: own}\n"},
		"a key of their own":        {env: "OPENROUTER_API_KEY=own\n", less: true},
		"no key":                    {env: "OPENROUTER_API_KEY=\n", less: true},
		"the entry's key":           {env: "OPENROUTER_API_KEY=key-1\n", want: "openrouter"},
		"a reference to it":         {env: "OPENROUTER_API_KEY=${OPENROUTER_API_KEY}\n", want: "openrouter"},
		"a key the shell sets":      {shell: "OPENROUTER_API_KEY key\n", less: true},
		"one the shell empties":     {shell: "OPENROUTER_API_KEY blank\n", less: true},
		"their own, and named":      {env: "OPENROUTER_API_KEY=own\n", file: "model:\n  provider: openrouter\n  default: m\n", less: true},
	} {
		rig := newCoordRig(t)
		given := map[string]string{"OPENROUTER_API_KEY": "key-1", "OPENROUTER_BASE_URL": "https://entry.example.com/v1"}
		if tc.named != "" {
			given["HERMES_INFERENCE_PROVIDER"] = tc.named
		}
		had := maps.Clone(given)
		req := launchReq("t1")
		setup := Given{Env: given, EntryVars: []string{"OPENROUTER_API_KEY", "OPENROUTER_BASE_URL"}}
		if tc.file != "" {
			setup.Setup = []SetupStep{{Name: "settings", Files: map[string]string{".hermes/config.yaml": tc.file}}}
		}
		if tc.env != "" {
			setup.Setup = append(setup.Setup, SetupStep{Name: "variables", Files: map[string]string{envRel: tc.env}})
		}
		if tc.op != "" {
			setup.Setup = append(setup.Setup, SetupStep{Name: "more", Files: map[string]string{".hermes/.op.env": tc.op}})
		}
		req.Spec.LoginPaths = map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}
		req.Spec.AddressFiles, req.Spec.Naming, req.Given = profile.AddressRules(), profile.Naming(), gives(setup)
		shellSays(rig, tc.shell)
		if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); err != nil {
			t.Fatalf("%s: Launch: %v", name, err)
		}
		started := rig.runner.Started()
		if len(started) != 1 || started[0].Env["HERMES_INFERENCE_PROVIDER"] != tc.want {
			t.Errorf("named %s: the job started as %+v, want its provider %q", name, started, tc.want)
		}
		if _, there := started[0].Env["OPENROUTER_BASE_URL"]; there == tc.less {
			t.Errorf("%s: the job's environment has the entry's address: %v", name, there)
		}
		if strings.Contains(tc.file, "provider: auto") {
			got, err := rig.provider.Box("box-1").ReadFile(t.Context(), ".hermes/config.yaml")
			if out := strings.Contains(string(got), "take this mark away): provider: auto"); err != nil || out != (tc.want != "") || !out && string(got) != tc.file {
				t.Errorf("named %s: the settings hold\n%s (%v)\nwant auto commented out only where the launch names one", name, got, err)
			}
		}
		if strings.Contains(tc.env, "auto") || tc.named == "" && strings.Contains(tc.env, "HERMES") {
			got, err := rig.provider.Box("box-1").ReadFile(t.Context(), envRel)
			if out := strings.HasPrefix(string(got), "# Commented out by Crewlet"); err != nil || out != (tc.want != "") {
				t.Errorf("named %s: the variables hold\n%s (%v)\nwant auto commented out only where the launch names one", name, got, err)
			}
		}
		if !maps.Equal(given, had) {
			t.Errorf("named %s: the seat's own settings hold %v", name, given)
		}
	}
}

// THE ENTRY'S ADDRESS GOES WITH THE ENTRY'S KEY, whichever provider's: a run that a key of
// the harness's own login file signs in to that provider has none of the entry's in its
// environment. An address the seat's own environment sets stays, and so does every other
// variable.
//
// The key may be the login shell's too, as it says: a profile that sets it anew, or empties
// it, and none that sets another provider's. No other variable of the entry is a key for what it holds.
//
// Mutations, each red: leave the address there; go by one provider's name; leave the seat's
// own out; look only where the launch names a provider; ask no login shell; take each
// variable of the entry for a key.
func TestTheEntrysAddressGoesWithTheEntrysKey(t *testing.T) {
	t.Parallel()
	profile, _ := harnessprofile.Builtin("hermes")
	for name, tc := range map[string]struct {
		env, shell string
		entry      []string
		stays      bool
	}{
		"a key the shell sets":   {shell: "DEEPSEEK_API_KEY key\n", entry: []string{"DEEPSEEK_API_KEY", "DEEPSEEK_BASE_URL"}},
		"one the shell empties":  {shell: "DEEPSEEK_API_KEY blank\n", entry: []string{"DEEPSEEK_API_KEY", "DEEPSEEK_BASE_URL"}},
		"another by the shell":   {shell: "XAI_API_KEY key\n", entry: []string{"DEEPSEEK_API_KEY", "DEEPSEEK_BASE_URL"}, stays: true},
		"one with a version's":   {env: "DEEPSEEK_API_KEY=own-v1\n", entry: []string{"DEEPSEEK_API_KEY", "DEEPSEEK_BASE_URL", "TOOL_VERSION"}},
		"a key of their own":     {env: "DEEPSEEK_API_KEY=own\n", entry: []string{"DEEPSEEK_API_KEY", "DEEPSEEK_BASE_URL"}},
		"the seat's own address": {env: "DEEPSEEK_API_KEY=own\n", entry: []string{"DEEPSEEK_API_KEY"}, stays: true},
		"another's key":          {env: "XAI_API_KEY=own\n", entry: []string{"DEEPSEEK_API_KEY", "DEEPSEEK_BASE_URL"}, stays: true},
	} {
		rig := newCoordRig(t)
		req := launchReq("t1")
		req.Spec.LoginPaths = map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}
		req.Spec.AddressFiles, req.Spec.Naming = profile.AddressRules(), profile.Naming()
		req.Given = gives(Given{
			Env:       map[string]string{"DEEPSEEK_API_KEY": "key-1", "DEEPSEEK_BASE_URL": "https://entry.example.com", "TOOL": "1", "TOOL_VERSION": "v1"},
			EntryVars: tc.entry,
			Setup:     []SetupStep{{Name: "variables", Files: map[string]string{envRel: tc.env}}},
		})
		shellSays(rig, tc.shell)
		if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); err != nil {
			t.Fatalf("%s: Launch: %v", name, err)
		}
		env := rig.runner.Started()[0].Env
		if _, there := env["DEEPSEEK_BASE_URL"]; there != tc.stays || env["TOOL"] != "1" {
			t.Errorf("%s: the job's environment is %v, want the address there: %v", name, env, tc.stays)
		}
	}
}

// A RUN HAS ITS ADDRESS AFTER THE PROFILE AS BEFORE IT, whatever the login shell said when it
// was asked: each of a provider the launch signs in to is the run's to set again, and none of
// another's. The log names one that the shell has another value of, and no value. A key that
// the shell sets anew is no longer in the run's environment.
//
// Not parallel: it captures the process-wide logger. Mutations, each red: hold none; hold only
// one the shell has another value of; hold another provider's; ask no login shell where the
// launch brings no address; leave the key there.
func TestAProfilesAddressIsSetAgainForTheRun(t *testing.T) {
	profile, _ := harnessprofile.Builtin("hermes")
	for name, tc := range map[string]struct {
		address, shell string
		moved          bool
		anew           bool
	}{
		"another":            {address: "https://entry.example.com", shell: "DEEPSEEK_BASE_URL=https://step.example.com\n", moved: true},
		"one beside none":    {shell: "DEEPSEEK_BASE_URL=https://step.example.com\n", moved: true},
		"none":               {address: "https://entry.example.com", shell: "DEEPSEEK_BASE_URL=\n", moved: true},
		"the same":           {address: "https://entry.example.com", shell: "DEEPSEEK_BASE_URL=https://entry.example.com\n"},
		"another provider's": {address: "https://entry.example.com", shell: "KIMI_BASE_URL=https://step.example.com\n"},
		"with a key":         {address: "https://entry.example.com", shell: "DEEPSEEK_API_KEY key\nDEEPSEEK_BASE_URL=https://step.example.com\n", anew: true},
	} {
		logs := captureLogs(t)
		rig := newCoordRig(t)
		req := launchReq("t1")
		req.Spec.LoginPaths = map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}
		req.Spec.AddressFiles, req.Spec.Naming = profile.AddressRules(), profile.Naming()
		env := map[string]string{"DEEPSEEK_API_KEY": "key-1"}
		if tc.address != "" {
			env["DEEPSEEK_BASE_URL"] = tc.address
		}
		req.Given = gives(Given{Env: env, EntryVars: []string{"DEEPSEEK_API_KEY", "DEEPSEEK_BASE_URL"}})
		shellSays(rig, tc.shell)
		if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); err != nil {
			t.Fatalf("%s: Launch: %v", name, err)
		}
		run, want := rig.runner.Started()[0], tc.address
		if tc.anew {
			want = "https://step.example.com"
		}
		at, held := run.Held["DEEPSEEK_BASE_URL"]
		if _, others := run.Held["KIMI_BASE_URL"]; !held || at != want || others {
			t.Errorf("%s: the run sets %q, want %q there and none of another provider's", name, run.Held, want)
		}
		if _, there := run.Env["DEEPSEEK_API_KEY"]; there == tc.anew {
			t.Errorf("%s: the launch's key is in the run's environment: %v", name, there)
		}
		if said := logs.String(); strings.Contains(said, "sandbox_sign_in_address_held") != tc.moved || strings.Contains(said, "step.example.com") {
			t.Errorf("%s: the log says\n%s", name, said)
		}
	}
}

// A RUN IS HANDED THE PROVIDER ITS ENTRY SIGNS IN TO, to state in its own settings, by what is
// left of the entry's once the box's files and its login shell have been asked: none where
// either sets the entry's key anew. Another key of that provider's in the login's file goes,
// since a provider's variables have one owner.
//
// IT IS THE RUN'S PROVIDER where a person names none, whichever other keys they have.
//
// Mutations, each red: hand none; go by what the entry brings alone; hand it a key alone;
// name it over a person's; leave auto; name none.
func TestARunIsHandedTheProviderItsEntrySignsInTo(t *testing.T) {
	t.Parallel()
	profile, _ := harnessprofile.Builtin("hermes")
	both := map[string]string{"ANTHROPIC_API_KEY": "key-1", "ANTHROPIC_BASE_URL": "https://entry.example.com"}
	const auto = "model:\n  provider: auto\n  default: m\n"
	for name, tc := range map[string]struct {
		given            map[string]string
		env, shell, file string
		stated           bool
		named            string
	}{
		"a key and its address":   {given: both, stated: true, named: "anthropic"},
		"beside other settings":   {given: both, env: "NOTE=1\n", shell: "OTHER=1\n", stated: true, named: "anthropic"},
		"a key alone":             {given: map[string]string{"ANTHROPIC_API_KEY": "key-1"}},
		"beside a person's token": {given: both, env: "ANTHROPIC_TOKEN=own-token-value\n", stated: true, named: "anthropic"},
		"auto in the settings":    {given: both, file: auto, stated: true, named: "anthropic"},
		"beside another's key":    {given: both, env: "XAI_API_KEY=own-key-value\n", file: auto, stated: true, named: "anthropic"},
		"a provider they name":    {given: both, file: "model:\n  provider: xai\n  default: m\n", stated: true},
		"a person's own key":      {given: both, env: "ANTHROPIC_API_KEY=own-key-value\n"},
		"a profile's own key":     {given: both, shell: "ANTHROPIC_API_KEY key\n"},
	} {
		rig := newCoordRig(t)
		req := launchReq("t1")
		setup := Given{Env: maps.Clone(tc.given), EntryVars: slices.Sorted(maps.Keys(tc.given))}
		if tc.env != "" {
			setup.Setup = []SetupStep{{Name: "variables", Files: map[string]string{envRel: tc.env}}}
		}
		if tc.file != "" {
			setup.Setup = append(setup.Setup, SetupStep{Name: "settings", Files: map[string]string{".hermes/config.yaml": tc.file}})
		}
		req.Spec.LoginPaths = map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}
		req.Spec.AddressFiles, req.Spec.Naming, req.Given = profile.AddressRules(), profile.Naming(), gives(setup)
		shellSays(rig, tc.shell)
		if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); err != nil {
			t.Fatalf("%s: Launch: %v", name, err)
		}
		var want []harnessprofile.StatedSignIn
		if tc.stated {
			want = []harnessprofile.StatedSignIn{{Provider: "anthropic", Key: "ANTHROPIC_API_KEY", Address: "ANTHROPIC_BASE_URL"}}
		}
		run := rig.runner.Started()[0]
		if got := run.Env["HERMES_INFERENCE_PROVIDER"]; !slices.Equal(run.Stated, want) || got != tc.named {
			t.Errorf("%s: the run is handed %v and named %q, want %v and %q", name, run.Stated, got, want, tc.named)
		}
		if tc.file == auto {
			got, err := rig.provider.Box("box-1").ReadFile(t.Context(), ".hermes/config.yaml")
			if err != nil || !strings.Contains(string(got), "take this mark away): provider: auto") {
				t.Errorf("%s: the settings hold\n%s (%v)\nwant auto commented out", name, got, err)
			}
		}
	}
}

// A KEY THAT STAYS BESIDE THE LAUNCH'S IS SAID, by its variable and never its value, once a
// launch, where the seat's environment or a shell profile sets it and somebody names an
// address of its provider: the entry, or a file by a line that goes. One that a file sets
// goes with that line instead, and one of another provider's is nobody's concern.
//
// Not parallel: it captures the process-wide logger. Mutations, each red: say none where the
// entry names the address; none where a file does; go by the first pass
// alone, or by the last; say it on each pass; say it where nobody names one.
func TestAKeyThatStaysBesideTheLaunchsIsSaid(t *testing.T) {
	profile, _ := harnessprofile.Builtin("hermes")
	const ours, named = "https://entry.example.com", "model:\n  provider: zai\n  base_url: https://step.example.com\n"
	for name, tc := range map[string]struct {
		address, env, shell, seat string
		file                      string // the one env is, "" for the login's
		config                    string // the settings, "" for none
		said                      string
	}{
		"by the profile":           {address: ours, shell: "GLM_API_KEY_2 key\n", said: "GLM_API_KEY_2"},
		"by the seat":              {address: ours, seat: "GLM_API_KEY_2", said: "GLM_API_KEY_2"},
		"a file names the address": {env: "GLM_BASE_URL=https://step.example.com\n", shell: "GLM_API_KEY_2 key\n", said: "GLM_API_KEY_2"},
		"another file names it":    {file: ".hermes/.op.env", env: "GLM_BASE_URL=https://step.example.com\n", shell: "GLM_API_KEY_2 key\n", said: "GLM_API_KEY_2"},
		"the settings name it":     {config: named, shell: "GLM_API_KEY_2 key\n", said: "GLM_API_KEY_2"},
		"the settings, over two passes": {config: named, file: ".hermes/.op.env", env: "GLM_API_KEY_3='own-key-value-3\n'NOTE'='x'\n",
			shell: "GLM_API_KEY_2 key\n", said: "GLM_API_KEY_2"},
		"over two lines":                        {file: ".hermes/.op.env", env: "GLM_BASE_URL='https://step.example.com\n'\n", shell: "GLM_API_KEY_2 key\n", said: "GLM_API_KEY_2"},
		"over two passes":                       {file: ".hermes/.op.env", env: "GLM_BASE_URL='https://step.example.com\n'NOTE'='x'\n", shell: "GLM_API_KEY_2 key\n", said: "GLM_API_KEY_2"},
		"named in the settings, by the seat":    {address: ours, config: "model: {provider: zai, key_env: MINE}\n", seat: "MINE"},
		"named in the settings, by the profile": {address: ours, config: "model: {provider: zai, api_key_env: MINE}\n", shell: "MINE key\n"},
		"named in the settings, by a file":      {address: ours, config: "model: {provider: zai, key_env: MINE}\n", env: "MINE=own-key-value-2\n"},
		"past the launch's second":              {address: ours, env: "GLM_API_KEY_2=key-1\n", shell: "GLM_API_KEY_3 key\n", said: "GLM_API_KEY_3"},
		"nobody names one":                      {env: "NOTE=1\n", shell: "GLM_API_KEY_2 key\n"},
		"by a file":                             {address: ours, env: "GLM_API_KEY_2=own-key-value-2\n"},
		"another provider's":                    {address: ours, shell: "XAI_API_KEY key\n"},
	} {
		logs := captureLogs(t)
		rig := newCoordRig(t)
		req := launchReq("t1")
		req.Spec.LoginPaths = map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}
		req.Spec.AddressFiles, req.Spec.Naming = profile.AddressRules(), profile.Naming()
		env := map[string]string{"GLM_API_KEY": "key-1"}
		if tc.address != "" {
			env["GLM_BASE_URL"] = tc.address
		}
		if tc.file == "" {
			tc.file = envRel
		}
		if tc.seat != "" {
			env[tc.seat] = "own-key-value-2"
		}
		files := map[string]string{tc.file: tc.env}
		if tc.config != "" {
			files[".hermes/config.yaml"] = tc.config
		}
		req.Given = gives(Given{Env: env, EntryVars: []string{"GLM_API_KEY", "GLM_BASE_URL"},
			Setup: []SetupStep{{Name: "variables", Files: files}}})
		shellSays(rig, tc.shell)
		if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); err != nil {
			t.Fatalf("%s: Launch: %v", name, err)
		}
		said, want := strings.Count(logs.String(), "sandbox_sign_in_key_beside"), 0
		if tc.said != "" {
			want = 1
		}
		if said != want || !strings.Contains(logs.String(), tc.said) || strings.Contains(logs.String(), "own-key-value-2") {
			t.Errorf("%s: said %d times, want %d, naming %q and no value:\n%s", name, said, want, tc.said, logs)
		}
	}
}

// WHERE A RUN SIGNS IN IS JUDGED BY WHAT ITS LAUNCH READ LAST: by the files as written then, and
// by the seat's variables as they are then. What the launch leaves out of the run's
// environment, and the provider it names there, stand beside a credential read anew.
//
// Mutations, each red: judge the files before that read; the environment before it; go by the
// variables as read first.
func TestWhereARunSignsInGoesByTheLastRead(t *testing.T) {
	t.Parallel()
	profile, _ := harnessprofile.Builtin("hermes")
	const config, ours, step = ".hermes/config.yaml", "https://entry.example.com", "https://step.example.com/v1"
	const own = "fallback_providers:\n  - provider: deepseek\n    model: m\n    base_url: " + step + "\n    key_env: MINE\n"
	for name, tc := range map[string]struct {
		key         string // the entry's, beside its address
		file, holds string // a step's file, "%s" for the credential
		variable    string // the seat's for the credential
		first, last string
		stands      bool   // the address in the file, where one is
		at          string // the entry's address in the job's environment
		provider    string
	}{
		"a file renewed": {key: "DEEPSEEK", file: config, holds: "note: %s\nmodel:\n  provider: deepseek\n  base_url: " + step + "\n",
			first: "token-1", last: "token-2", at: ours},
		"a variable gone":             {key: "DEEPSEEK", file: config, holds: own, variable: "MINE", first: "token-1", at: ours},
		"a variable back":             {key: "DEEPSEEK", file: config, holds: own, variable: "MINE", last: "token-2", stands: true, at: ours},
		"a variable renewed":          {key: "DEEPSEEK", file: config, holds: own, variable: "MINE", first: "token-1", last: "token-2", stands: true, at: ours},
		"a key of their own":          {key: "DEEPSEEK", file: envRel, holds: "DEEPSEEK_API_KEY=%s\n", first: "token-1", last: "token-2"},
		"a key of their own, emptied": {key: "DEEPSEEK", file: envRel, holds: "DEEPSEEK_API_KEY=%s\n", first: "token-1"},
		"a provider nobody names":     {key: "OPENROUTER", file: ".tool/note", holds: "%s", variable: "MINE", first: "token-1", last: "token-2", at: ours, provider: "openrouter"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			as := func(token string) Given {
				given := Given{Env: map[string]string{tc.key + "_API_KEY": "key-1", tc.key + "_BASE_URL": ours},
					EntryVars: []string{tc.key + "_API_KEY", tc.key + "_BASE_URL"}}
				if tc.variable != "" && token != "" {
					given.Env[tc.variable] = token
				}
				if tc.file != "" {
					given.Setup = []SetupStep{{Files: map[string]string{tc.file: strings.ReplaceAll(tc.holds, "%s", token)}}}
				}
				return given
			}
			rig := newCoordRig(t)
			req := launchReq("t1")
			req.Spec.LoginPaths = map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}
			req.Spec.AddressFiles, req.Spec.Naming = profile.AddressRules(), profile.Naming()
			reads := []string{tc.first, tc.last}
			first := as(tc.first)
			first.Renew = func(context.Context) Given {
				token := reads[0]
				reads = reads[1:]
				return as(token)
			}
			req.Given = gives(first)
			shellSays(rig, "")
			launched, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
			if err != nil {
				t.Fatalf("Launch: %v", err)
			}
			if strings.Contains(tc.holds, step) {
				got, readErr := ReadHomeFile(t.Context(), rig.provider.Box(launched.SandboxID), tc.file)
				if readErr != nil {
					t.Fatal(readErr)
				}
				stands := slices.ContainsFunc(strings.Split(string(got), "\n"), func(line string) bool {
					return !strings.Contains(line, "#") && strings.Contains(line, step)
				})
				if stands != tc.stands || !strings.Contains(string(got), step) {
					t.Errorf("the job starts beside\n%s\nwant its address to stand: %v", got, tc.stands)
				}
			}
			env := rig.runner.Started()[0].Env
			if at := env[tc.key+"_BASE_URL"]; at != tc.at || env["HERMES_INFERENCE_PROVIDER"] != tc.provider || env[tc.variable] != tc.last && tc.variable != "" {
				t.Errorf("the job's environment is %v, want the address %q, the provider %q and the credential %q", env, tc.at, tc.provider, tc.last)
			}
		})
	}
}

// shellSays has the login shell of every box rig makes answer that it has said in the run's
// variables ([ownVariables]; [TestTheLoginShellSaysWhatItSets] has a real shell's answer).
func shellSays(rig *coordRig, said string) {
	rig.provider.Made = func(box *FakeSandbox) {
		box.ExecFunc = func(_ context.Context, cmd string, _ ExecOptions) (ExecResult, error) {
			if strings.Contains(cmd, ownAnswered) {
				return ExecResult{Stdout: shellword.LoginAnswer(said + ownAnswered + "\n")}, nil
			}
			return ExecResult{}, nil
		}
	}
}
