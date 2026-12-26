package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// issuedAs is what a box is given of a seat issued token, "" for a seat that has
// it no longer: alone and among other text in its environment, whole in a file a
// step writes, and in a server's header.
func issuedAs(token string) Given {
	given := Given{Env: map[string]string{"MODE": "strict"},
		Setup: []SetupStep{{Name: "login", Files: map[string]string{}, Commands: []string{"use the token"}}}}
	if token == "" {
		return given
	}
	given.Env["TOOL_TOKEN"], given.Env["TOOL_HEADER"] = token, "Authorization: Bearer "+token
	given.Setup[0].Files[".tool/token"] = token
	given.Secrets, given.Issued = []string{token}, []string{token}
	given.MCPServers = map[string]MCPServer{"tracker": {Name: "tracker", Transport: TransportHTTP,
		URL: "https://mcp.example.com/", Headers: map[string]string{"Authorization": "Bearer " + token}}}
	return given
}

// renewing is a launch's [LaunchRequest.Given] that reads first, and then each of
// after as the launch reads it anew.
func renewing(first string, after ...string) func(context.Context) (Given, error) {
	return func(context.Context) (Given, error) {
		given := issuedAs(first)
		given.Renew = func(context.Context) Given {
			now := after[0]
			after = after[1:]
			return issuedAs(now)
		}
		return given, nil
	}
}

// AN ISSUED CREDENTIAL IS READ ANEW ONCE THE BOX RUNS AND RIGHT BEFORE THE JOB,
// since a box's start and its setup may each outlast one: the setup runs with the
// one, and the job, the file the setup wrote and the box's server with the other.
// One the seat has no longer by then reaches the job nowhere. The box itself is
// made without either, whose environment would hand a stale one back, while what
// judges it still reads the whole.
//
// Mutations, each red: read it for the setup alone, or for the job alone; leave
// the setup's file; leave the box's server; make the box with it; name only a
// variable that is the credential whole; leave a renewed one out of the scrub.
func TestAnIssuedCredentialIsReadAnewForTheSetupAndForTheJob(t *testing.T) {
	t.Parallel()
	for name, last := range map[string]string{"renewed": "third-token", "taken from the seat": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			req := launchReq("t1")
			req.Given = renewing("first-token", "second-token", last)
			if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); err != nil {
				t.Fatalf("Launch: %v", err)
			}
			box, spec := rig.provider.Box("box-1"), rig.provider.SpecOf("box-1")
			if !slices.Equal(spec.Issued, []string{"TOOL_HEADER", "TOOL_TOKEN"}) ||
				!maps.Equal(spec.boxEnv(), map[string]string{"MODE": "strict"}) || spec.Env["TOOL_TOKEN"] != "first-token" {
				t.Errorf("the box was made with %v, judged by %v; want it to keep no issued credential", spec.boxEnv(), spec.Env)
			}
			execs := box.Execs()
			ran := slices.IndexFunc(execs, func(e FakeExec) bool { return e.Command == "use the token" })
			if ran < 0 || execs[ran].Env["TOOL_TOKEN"] != "second-token" || execs[ran].Env["MODE"] != "strict" {
				t.Errorf("the setup ran as %+v, want it handed the credential as read once the box ran", execs)
			}
			job := rig.runner.Started()[0]
			file, err := box.ReadFile(t.Context(), ".tool/token")
			if err != nil || string(file) != last {
				t.Errorf("the job starts with the file %q (%v), want %q", file, err, last)
			}
			var header, server string
			if last != "" {
				header, server = "Authorization: Bearer "+last, "Bearer "+last
			}
			if job.Env["TOOL_TOKEN"] != last || job.Env["TOOL_HEADER"] != header || job.Env["MODE"] != "strict" ||
				job.MCPServers["tracker"].Headers["Authorization"] != server {
				t.Errorf("the job started with %v and the servers %v, want the credential as %q", job.Env, job.MCPServers, last)
			}
			for _, want := range []string{"first-token", "second-token", last} {
				if want != "" && !slices.Contains(spec.Handed(), want) {
					t.Errorf("the box's scrub names %q, want every credential it was handed", spec.Handed())
				}
			}
		})
	}
}

// A TAKEN BOX'S RECORD NAMES A RENEWED CREDENTIAL BEFORE THE BOX HOLDS IT, for its
// setup and for its job, and where that write fails the launch ends without it,
// which counts no failure of the box.
//
// Mutations, each red: write either before it is recorded; go on past a record not
// written; count the box as what failed; run a taken box's setup on the first read.
func TestARenewedCredentialIsRecordedBeforeATakenBoxHoldsIt(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]string{"recorded": "", "not for the setup": "second-token",
		"not for the job": "third-token"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
				kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				holds := func() string {
					raw, err := provider.Box(kept.Box).ReadFile(t.Context(), ".tool/token")
					if err != nil {
						return ""
					}
					return string(raw)
				}
				recorded := map[string]bool{}
				store.onHand = func(sealed string) error {
					for _, token := range []string{"second-token", "third-token"} {
						if !strings.Contains(sealed, token) || recorded[token] {
							continue
						}
						if holds() == token {
							t.Errorf("the box held %q before its record named it", token)
						}
						if token == refused {
							return errors.New("the record's disk is full")
						}
						recorded[token] = true
					}
					return nil
				}
				req := nextTurn(t, rig, logbook, "t3", base)
				req.Given = renewing("first-token", "second-token", "third-token")
				jobs := len(rig.runner.Started())
				_, err := rig.coordinator.Launch(t.Context(), m, req)
				if refused != "" {
					if err == nil || len(rig.runner.Started()) != jobs || holds() == refused {
						t.Errorf("the launch went on (%v) with the box holding %q, whose record was not written", err, holds())
					}
					if refused == "second-token" {
						if r := returned(t, provider, store, kept); r.Cut != kept.Cut {
							t.Errorf("the box counts %d failed launches, want %d: it failed nothing", r.Cut, kept.Cut)
						}
					}
					return
				}
				if err != nil {
					t.Fatalf("Launch: %v", err)
				}
				if got := rig.get("t3").SandboxID; got != kept.Box || holds() != "third-token" || !recorded["second-token"] {
					t.Errorf("the turn runs in %s with the file %q, want the kept box %s and the credential as read last",
						got, holds(), kept.Box)
				}
				started := rig.runner.Started()
				if job := started[len(started)-1]; job.Env["TOOL_TOKEN"] != "third-token" {
					t.Errorf("the job started with %v, want the credential as read last", job.Env)
				}
			})
		})
	}
}

// A LAUNCH THAT CANNOT USE WHAT IT READ ANEW COUNTS NO FAILURE OF THE BOX IT TOOK: an
// environment with a hole in git's count ends the launch, and no other box would have
// fared better.
//
// Mutation: count every failed read against the box.
func TestARenewalItsLaunchCannotUseCountsNothingOfATakenBox(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
		kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		withEntry := func(given Given, value string) Given {
			given.Env = maps.Clone(given.Env)
			given.Env[GitConfigCountVar], given.Env[gitConfigKey+"0"] = "1", "http.extraHeader"
			if value != "" {
				given.Env[gitConfigValue+"0"] = value
			}
			return given
		}
		req := nextTurn(t, rig, logbook, "t3", base)
		req.Given = func(context.Context) (Given, error) {
			given := withEntry(issuedAs("first-token"), "Bearer first-token")
			given.Renew = func(context.Context) Given { return withEntry(issuedAs(""), "") }
			return given, nil
		}
		req.RunEnv = func(_ string, _ EngineHost, run map[string]string) (LaunchEnv, error) {
			return BoxGit{Base: "https://git.example.com", User: "run", Token: "jobs-token"}.Launch(run)
		}
		jobs := len(rig.runner.Started())
		_, err := rig.coordinator.Launch(t.Context(), m, req)
		if !errors.Is(err, errNotRenewed) || !strings.Contains(err.Error(), gitConfigValue+"0") ||
			len(rig.runner.Started()) != jobs {
			t.Fatalf("Launch = %v, want it ended naming the entry's missing value, and no job", err)
		}
		if r := returned(t, provider, store, kept); r.Cut != kept.Cut {
			t.Errorf("the box counts %d failed launches, want %d: it failed nothing", r.Cut, kept.Cut)
		}
	})
}

// A BOX HANDS NO COMMAND A CREDENTIAL IT WAS ISSUED FOR A WHILE, on the engine
// host or in a container, made or taken: a command sees it where the launch hands
// it over, and nowhere else. What tells its files' credentials apart is asked as
// it is now.
//
// Mutations, each red: make either box with the whole environment; take either
// with it; hold the values the box was made with.
func TestABoxKeepsNoIssuedCredentialInItsEnvironment(t *testing.T) {
	t.Parallel()
	handed := []string{"first-token"}
	spec := Spec{TurnID: "t1", Env: map[string]string{"MODE": "strict", "TOOL_TOKEN": "first-token"},
		Issued: []string{"TOOL_TOKEN"}, Handed: func() []string { return handed }}
	const ask = `printf '%s|%s' "$MODE" "${TOOL_TOKEN-none}"`
	for name, local := range map[string]*Local{"direct": newDirect(t), "container": steppedContainer(t)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			made := mustCreate(t, local, spec)
			taken, _, err := local.TakeBox(t.Context(), KeptBox{Box: made.ID(), Placement: local.opts.Placement}, spec)
			if err != nil {
				t.Fatalf("TakeBox: %v", err)
			}
			for how, box := range map[string]Sandbox{"made": made, "taken": taken} {
				if c, ok := Inner(box).(*containerBox); ok {
					// What each of its commands is handed beneath its own ([containerBox.exec]).
					if !maps.Equal(c.env, map[string]string{"MODE": "strict"}) || !slices.Equal(c.secrets(), handed) {
						t.Errorf("the box %s hands its commands %v and knows its credentials as %q, want no "+
							"credential in the one and %q", how, c.env, c.secrets(), handed)
					}
					continue
				}
				own, err := box.Exec(t.Context(), ask, ExecOptions{})
				if err != nil || own.Stdout != "strict|none" {
					t.Errorf("a command of the box %s saw %q (%v), want no credential", how, own.Stdout, err)
				}
				given, err := box.Exec(t.Context(), ask, ExecOptions{Env: map[string]string{"TOOL_TOKEN": "second-token"}})
				if err != nil || given.Stdout != "strict|second-token" {
					t.Errorf("a command handed the credential in the box %s saw %q (%v)", how, given.Stdout, err)
				}
			}
		})
	}
}

// GIT'S COUNTED ENTRIES LEAVE A BOX'S ENVIRONMENT TOGETHER: without the one that
// holds an issued credential and with the count left, git refuses every command.
//
// Mutation: drop the one entry alone.
func TestABoxKeepsNoGitCountPastAnEntryLeftOut(t *testing.T) {
	t.Parallel()
	env := map[string]string{"MODE": "strict", GitConfigCountVar: "2",
		"GIT_CONFIG_KEY_0": "http.extraHeader", "GIT_CONFIG_VALUE_0": "Authorization: Bearer tok-1",
		"GIT_CONFIG_KEY_1": "core.abbrev", "GIT_CONFIG_VALUE_1": "12"}
	for name, tc := range map[string]struct {
		values []string
		want   map[string]string
	}{
		"an entry holds it": {[]string{"tok-1"}, map[string]string{"MODE": "strict"}},
		"none does":         {[]string{"tok-2", ""}, env},
	} {
		got := Spec{Env: env, Issued: issuedNames(env, tc.values)}.boxEnv()
		if !maps.Equal(got, tc.want) {
			t.Errorf("%s: the box is made with %v, want %v", name, got, tc.want)
		}
	}
}

// THE ENGINE'S GIT SETTINGS FOLLOW A CREDENTIAL RENEWED UNDER THEM: they carry the
// operator's own along, which may hold one, and keep the job's own credential.
//
// Mutation: lay the settings made over the first read over a later one.
func TestTheLaunchsGitSettingsCarryARenewedCredential(t *testing.T) {
	t.Parallel()
	run := func(token string) map[string]string {
		return map[string]string{GitConfigParametersVar: GitConfigParameter("http.extraHeader", "Bearer "+token)}
	}
	added, err := BoxGit{Base: "https://git.example.com", User: "run", Token: "jobs-token"}.Launch(run("tok-1"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := added.over(run("tok-2"))
	if err != nil || strings.Contains(got[GitConfigParametersVar], "tok-1") ||
		!strings.Contains(got[GitConfigParametersVar], "Bearer tok-2") || got[GitURLVar] != added.Env[GitURLVar] {
		t.Errorf("the job's git settings = %v (%v), want the renewed credential in them", got, err)
	}
}

// A RESTORED BOX IS SET UP WITH ITS CREDENTIAL READ ANEW, as a new one is: its home may
// have taken longer to come back than one lasts.
//
// Mutation: set it up on the launch's first read.
func TestARestoredBoxIsSetUpWithItsCredentialReadAnew(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, _, _, m, sealed := sealingNode(t, 32<<30)
		_, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
		evict(t, rig)
		row, _ := sealed.row("t2")
		req := restoringRequest(t, rig, logbook, "t3", ended, &row)
		req.Given = renewing("first-token", "second-token", "third-token")
		if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		box := rig.get("t3").SandboxID
		if provider.restoredFrom(box) == "" {
			t.Fatal("the premise: the turn's box is restored from its sealed home")
		}
		execs := provider.Box(box).Execs()
		ran := slices.IndexFunc(execs, func(e FakeExec) bool { return e.Command == "use the token" })
		if ran < 0 || execs[ran].Env["TOOL_TOKEN"] != "second-token" {
			t.Errorf("the restored box was set up as %+v, want its step handed the credential as read once it ran", execs)
		}
	})
}

// A NEW BOX WHOSE SETUP COULD NOT BE READ ANEW IS TAKEN DOWN, nothing of its setup run:
// left, it stands with nobody to reclaim it.
//
// Mutation: leave the box.
func TestANewBoxWhoseSetupCouldNotBeReadAnewIsTakenDown(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	req := launchReq("t1")
	req.Given = func(context.Context) (Given, error) {
		given := issuedAs("first-token")
		given.Renew = func(context.Context) Given {
			holed := issuedAs("second-token")
			holed.Env[GitConfigCountVar] = "1"
			return holed
		}
		return given, nil
	}
	req.RunEnv = func(_ string, _ EngineHost, run map[string]string) (LaunchEnv, error) {
		return BoxGit{Base: "https://git.example.com", User: "run", Token: "jobs-token"}.Launch(run)
	}
	_, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
	if !errors.Is(err, errNotRenewed) || len(rig.runner.Started()) != 0 {
		t.Fatalf("Launch = %v, want it ended by the read, and no job", err)
	}
	if !rig.provider.Box("box-1").Closed() {
		t.Error("the box the launch made still stands")
	}
}

// A FILE WHOSE WITHDRAWN CREDENTIAL CANNOT BE EMPTIED KEEPS THE JOB FROM STARTING: it
// would run on what the seat no longer has.
//
// Mutation: say so and go on.
func TestAFileThatCannotBeEmptiedStartsNoJob(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	req := launchReq("t1")
	req.Given = func(context.Context) (Given, error) {
		given, reads := issuedAs("first-token"), 0
		given.Renew = func(context.Context) Given {
			if reads++; reads == 1 {
				return issuedAs("second-token")
			}
			rig.provider.Box("box-1").WriteErr = func(string) error { return errors.New("the disk is read-only") }
			return issuedAs("")
		}
		return given, nil
	}
	_, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
	if err == nil || !strings.Contains(err.Error(), "emptying .tool/token") || len(rig.runner.Started()) != 0 {
		t.Errorf("Launch = %v with %d jobs started, want it ended naming the file", err, len(rig.runner.Started()))
	}
}

// A RENEWED FILE WHOSE WRITE NO EXEC WAS OPENED FOR ENDS THE LAUNCH THERE, the job's start
// having nobody to answer it either; one the box refuses is the poll's to write later.
//
// Mutations, each red: go on past the one; end the launch over the other.
func TestALaunchEndsAtARenewedFileNobodyOpenedAnExecFor(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fault error
		jobs  int
	}{
		"nobody opened it": {Because(WhyProviderUnavailable, errKubeUnopened), 0},
		"the box refused":  {errors.New("the disk is read-only"), 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			req := launchReq("t1")
			req.Given = func(context.Context) (Given, error) {
				given, reads := issuedAs("first-token"), 0
				given.Renew = func(context.Context) Given {
					if reads++; reads == 1 {
						return issuedAs("second-token")
					}
					rig.provider.Box("box-1").WriteErr = func(p string) error {
						if strings.HasSuffix(p, ".tool/token") {
							return tc.fault
						}
						return nil
					}
					return issuedAs("third-token")
				}
				return given, nil
			}
			_, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
			if started := len(rig.runner.Started()); started != tc.jobs || (err == nil) != (tc.jobs == 1) ||
				err != nil && !strings.Contains(err.Error(), "writing .tool/token") {
				t.Errorf("Launch = %v with %d jobs started, want %d", err, started, tc.jobs)
			}
		})
	}
}

// IN THE TURN'S OWN BOX, WHICH RUNS NO SETUP, a file an earlier job was handed a
// credential in is emptied once a launch has none for it: refused, by the launch's
// first read or its last, or with nothing left that keeps the file. One nobody answered
// for stays, as does what somebody else wrote there, unless no record tells.
//
// Mutations, each red: empty none; only where the launch renews something; go by the first
// read; by a clear no alone; leave the files out of the first launch's record, of the poll's,
// or of what the next one carries; empty one nobody answered for, whatever is there, or
// whatever the box was handed anywhere; keep a file nothing is known of; keep no files where
// the company keeps no session, or the set overflows; have a job after a lost record call its
// own the whole; go on past one that cannot be emptied, or have the next launch take its box;
// give it up where nobody answered; write one whose read was never opened.
func TestAWithdrawnCredentialsFileIsEmptiedInTheTurnsOwnBox(t *testing.T) {
	t.Parallel()
	const file, earlier, other = ".tool/token", "the-first-jobs-token", "a-key-of-another-kind"
	const refuses, unwritten, unread, cancelled = "refuses", "unwritten", "unread", "cancelled"
	const unopened = "unopened"
	files := func(keeps bool) map[string]bool { return map[string]bool{"~/" + file: keeps} }
	gone := Given{IssuedFiles: files(false)}
	had := Given{IssuedFiles: files(true), Minted: []string{earlier},
		Setup: []SetupStep{{Name: "login", Files: map[string]string{"~/" + file: earlier + "\n"}}}}
	for name, tc := range map[string]struct {
		given      Given
		first      Given    // what the turn's first job was given
		polled     []string // the files its poll recorded the token for
		holds      string
		unrecorded bool   // the first job's record is lost
		overflows  bool   // its values are more than a set holds
		noSessions bool   // the company keeps none
		fault      string // why it cannot be emptied, "" for it can
		want       string
	}{
		"gone at the launch":        {first: had, given: gone, holds: earlier},
		"gone right before the job": {first: had, given: Given{Renew: func(context.Context) Given { return gone }}, holds: earlier},
		"had again by then": {first: had, given: Given{IssuedFiles: gone.IssuedFiles,
			Renew: func(context.Context) Given { return Given{IssuedFiles: files(true)} }}, holds: earlier, want: earlier},
		"nobody answered":                          {first: had, given: Given{IssuedFiles: files(true)}, holds: earlier, want: earlier},
		"its integration or step gone":             {first: had, holds: earlier},
		"gone, of a company that keeps no session": {first: had, holds: earlier, noSessions: true},
		"gone since the poll renewed it":           {polled: []string{file}, holds: earlier},
		"nothing left, somebody's own":             {first: had, holds: "a-persons-own", want: "a-persons-own"},
		"nothing left, another it has":             {first: had, holds: other, want: other},
		"never an issued one":                      {holds: earlier, want: earlier},
		"somebody's own":                           {first: had, given: gone, holds: "a-persons-own", want: "a-persons-own"},
		"nothing is known":                         {first: had, given: gone, holds: "whoever's", unrecorded: true},
		"nothing is known of one gone since":       {first: had, holds: earlier, unrecorded: true, want: earlier},
		"somebody's own, of a file partly known":   {first: had, polled: []string{file}, holds: "a-persons-own", unrecorded: true, want: "a-persons-own"},
		"gone, past what a set may hold":           {first: had, holds: earlier, overflows: true},
		"the box refuses":                          {first: had, given: gone, holds: earlier, fault: refuses},
		"nobody answers the write":                 {first: had, given: gone, holds: earlier, fault: unwritten},
		"nobody answers the read or the write":     {first: had, given: gone, holds: earlier, fault: unread},
		"nobody opens the read":                    {first: had, given: gone, holds: earlier, fault: unopened},
		"the launch is cancelled":                  {first: had, given: gone, holds: earlier, fault: cancelled},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, _, keep := keepingRigWith(t, func(*CoordinatorOptions) {})
				keep.policy.Keep = !tc.noSessions
				first := launchReq("t1")
				tc.first.Secrets = []string{earlier, other}
				if tc.overflows {
					tc.first.Secrets = append(tc.first.Secrets, strings.Repeat("k", MaxHandedBytes))
				}
				first.Given = gives(tc.first)
				launched, err := rig.coordinator.Launch(t.Context(), rig.manager, first)
				if err != nil {
					t.Fatal(err)
				}
				rig.suspend("t1")
				run := rig.get("t1")
				if tc.unrecorded {
					if _, _, err = rig.pending.runs.MutateSandboxRunPart(t.Context(), "t1", coord.RunHanded,
						func(coord.Record, bool) ([]byte, error) { return []byte(`{}`), nil }); err != nil {
						t.Fatal(err)
					}
				}
				if len(tc.polled) > 0 {
					if err = rig.coordinator.RecordHanded(t.Context(), run, earlier, rig.now.Add(time.Hour), tc.polled...); err != nil {
						t.Fatal(err)
					}
				}
				box := rig.provider.Box(launched.SandboxID)
				if err = box.WriteFile(t.Context(), file, []byte(tc.holds)); err != nil {
					t.Fatal(err)
				}
				var relaunch, next LaunchResult
				writes, asks, silent := 0, 0, false // silent: no exec in the box opens from here on
				var nextErr error
				unasked := func() error {
					if !silent {
						return nil
					}
					asks++
					return Because(WhyProviderUnavailable, errKubeUnopened)
				}
				starts := "no job started"
				rig.resumer.during = func(ctx context.Context, r PendingRun) {
					req := launchReq(r.TurnID)
					req.Given = gives(tc.given)
					first, cancel := context.WithCancel(ctx)
					defer cancel()
					fault := func(p string) error {
						switch {
						case tc.fault == "" || !strings.HasSuffix(p, file):
							return unasked()
						case tc.fault == refuses:
							return errors.New("is a directory")
						case tc.fault == cancelled:
							cancel()
							return first.Err()
						case tc.fault == unopened:
							silent = true
							return unasked()
						}
						return Because(WhyProviderUnavailable, errors.New("the API server did not answer"))
					}
					box.WriteErr = func(p string) error {
						if strings.HasSuffix(p, file) {
							writes++
						}
						return fault(p)
					}
					if tc.fault == unread || tc.fault == unopened {
						box.ReadErr = fault
					}
					box.ExecFunc = func(context.Context, string, ExecOptions) (ExecResult, error) { return ExecResult{}, unasked() }
					box.PauseFunc = func(context.Context) error { return unasked() }
					relaunch, err = rig.coordinator.Launch(first, rig.manager, req)
					box.WriteErr, box.ReadErr, box.ExecFunc, box.PauseFunc = nil, nil, nil, nil
					if tc.fault != "" {
						rig.runner.Prepare = func(ctx context.Context) error {
							held, readErr := box.ReadFile(ctx, file)
							starts = fmt.Sprintf("%q %v", held, readErr)
							return nil
						}
						next, nextErr = rig.coordinator.Launch(ctx, rig.manager, req)
					}
				}
				rig.runner.Finish(Result{Success: true, Text: "first pass"})
				payload, ev := rig.completion("t1")
				if done := rig.coordinator.OnCompleted(t.Context(), payload, ev); done != nil {
					t.Fatalf("OnCompleted: %v", done)
				}
				rig.awaitKeeps()
				if tc.fault != "" {
					if err == nil || !strings.Contains(err.Error(), "emptying "+file) || relaunch.LaunchID != "" {
						t.Errorf("the relaunch = %+v (%v), want it ended naming the file, and no job", relaunch, err)
					}
					if asked := writes > 0; asked == (tc.fault == unopened) {
						t.Errorf("the file was written %d times, want none once its read was not opened", writes)
					}
					// THE READ AND THE BOX'S PAUSE: each ask of an API that opens nothing waits its whole time.
					if tc.fault == unopened && asks != 2 {
						t.Errorf("the launch asked the box %d times once no exec opened, want its read and its pause", asks)
					}
					keeps := tc.fault != refuses
					if nextErr != nil || next.Reused != keeps || (next.SandboxID == run.SandboxID) != keeps {
						t.Errorf("the next launch = %+v (%v), want it in the turn's box: %v", next, nextErr, keeps)
					}
					if keeps && starts != `"" <nil>` {
						t.Errorf("the next job starts with the file %s, want it emptied", starts)
					}
					return
				}
				if err != nil || !relaunch.Reused || relaunch.SandboxID != run.SandboxID {
					t.Fatalf("relaunch = %+v (%v), want it continued in the turn's box", relaunch, err)
				}
				if got, err := box.ReadFile(t.Context(), file); err != nil || string(got) != tc.want {
					t.Errorf("the job starts with the file %q (%v), want %q", got, err, tc.want)
				}
				in := rig.handedPart(t, "t1").Files
				if tc.first.Setup != nil && !tc.unrecorded && !in.names(file, earlier) {
					t.Errorf("the job's record names %+v, want the file the first job was handed carried on", in)
				}
				if whole := in.Whole; whole == tc.unrecorded {
					t.Errorf("the job's record calls its files the whole: %v, with the first job's lost: %v", whole, tc.unrecorded)
				}
			})
		})
	}
}

// A SIGN-IN'S ADDRESS IS SETTLED BY THE FILES THE JOB STARTS WITH. A login's file that a
// setup step writes with an issued credential in it is written anew once that was read
// last, and is looked at again then: an address there for the entry's key is commented out,
// and so is one that stood beside a key of the file's own which is left out by then.
//
// Mutation: look at it once, after the setup.
func TestAnAddressIsSettledOnceTheJobsFilesAreWritten(t *testing.T) {
	t.Parallel()
	profile, _ := harnessprofile.Builtin("hermes")
	const address = "OPENAI_BASE_URL=https://step.example.com/v1"
	for name, tc := range map[string]struct {
		key, last string // the file's variable for the credential, and that as read last
		stays     bool
	}{
		"renewed":                {key: "TOOL_TOKEN", last: "third-token"},
		"left out":               {key: "TOOL_TOKEN"},
		"as it was":              {key: "TOOL_TOKEN", last: "first-token"},
		"its own key, renewed":   {key: "OPENAI_API_KEY", last: "third-token", stays: true},
		"its own key, left out":  {key: "OPENAI_API_KEY"},
		"its own key, as it was": {key: "OPENAI_API_KEY", last: "first-token", stays: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			as := func(token string) Given {
				return Given{EntryVars: []string{"OPENAI_API_KEY"}, Env: map[string]string{"OPENAI_API_KEY": "the-entrys-key"},
					Setup: []SetupStep{{Files: map[string]string{envRel: tc.key + "=" + token + "\n" + address + "\n"}}}}
			}
			after := []string{"first-token", tc.last}
			first := as("first-token")
			first.Renew = func(context.Context) Given {
				now := after[0]
				after = after[1:]
				return as(now)
			}
			rig := newCoordRig(t)
			req := launchReq("t1")
			req.Spec.LoginPaths = map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}
			req.Given = gives(first)
			launched, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
			if err != nil {
				t.Fatalf("Launch: %v", err)
			}
			got, err := rig.provider.Box(launched.SandboxID).ReadFile(t.Context(), envRel)
			if err != nil {
				t.Fatal(err)
			}
			if stays := strings.Contains("\n"+string(got), "\n"+address); stays != tc.stays || !strings.Contains(string(got), address) {
				t.Errorf("the job starts with\n%s\nwant the address to stand: %v", got, tc.stays)
			}
			if !strings.Contains(string(got), tc.key+"="+tc.last+"\n") {
				t.Errorf("the job starts with\n%s\nwant the credential as read last, %q", got, tc.last)
			}
		})
	}
}

// THE TURN'S OWN BOX IS LOOKED AT TWICE AS WELL: before anything starts the harness there,
// and once its files were brought up to date. A file that cannot be put right by then ends
// the launch with no job, and the box is given up only where it refused.
//
// Mutations, each red: look at it only before; only after; go on past one that cannot be
// put right; keep a box that refused; give it up where nobody answered.
func TestAKeptBoxsAddressIsSettledOnceItsFilesAreWritten(t *testing.T) {
	t.Parallel()
	profile, _ := harnessprofile.Builtin("hermes")
	const address, before = "OPENAI_BASE_URL=https://step.example.com/v1", "OPENAI_BASE_URL=https://before.example.com/v1"
	stands := func(t *testing.T, box Sandbox, line string) bool {
		t.Helper()
		got, err := box.ReadFile(t.Context(), envRel)
		if err != nil {
			t.Errorf("the file: %v", err)
		}
		return strings.Contains("\n"+string(got), "\n"+line)
	}
	for name, tc := range map[string]struct {
		fault error
		keeps bool
	}{
		"put right":       {keeps: true},
		"the box refuses": {fault: errors.New("is a directory")},
		"nobody answers":  {fault: Because(WhyProviderUnavailable, errors.New("the API server did not answer")), keeps: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			var kept *FakeSandbox
			rig.coordinator.refresh = func(ctx context.Context, _ *Manager, _ PendingRun, box Sandbox, _ RecordHanded) {
				if stands(t, box, before) {
					t.Error("the harness may start beside an address that is not the entry's")
				}
				if err := box.WriteFile(ctx, envRel, []byte(address+"\n")); err != nil {
					t.Errorf("the refresh: %v", err)
				}
				kept.WriteErr = func(string) error { return tc.fault }
			}
			var relaunched, next LaunchResult
			var err, nextErr error
			run := askAndAnswer(t, rig, false, func(ctx context.Context, r PendingRun, asked *AskedRun) {
				kept = rig.provider.Box(r.SandboxID)
				if err := kept.WriteFile(ctx, envRel, []byte(before+"\n")); err != nil {
					t.Errorf("the file: %v", err)
				}
				req := continuing(asked)
				req.Spec.LoginPaths = map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}
				req.Given = gives(Given{EntryVars: []string{"OPENAI_API_KEY"}, Env: map[string]string{"OPENAI_API_KEY": "the-entrys-key"}})
				relaunched, err = rig.coordinator.Launch(ctx, rig.manager, req)
				if kept.WriteErr = nil; tc.fault != nil {
					rig.coordinator.refresh = nil
					next, nextErr = rig.coordinator.Launch(ctx, rig.manager, req)
				}
			})
			if tc.fault == nil {
				if err != nil || !relaunched.Reused || relaunched.SandboxID != run.SandboxID || stands(t, kept, address) {
					t.Errorf("relaunch = %+v (%v), want it in the turn's box with no other address in its file", relaunched, err)
				}
				return
			}
			if notHanded(err) {
				t.Errorf("%v is judged as a credential kept from the box", err)
			}
			if err == nil || !strings.Contains(err.Error(), envRel) || relaunched.LaunchID != "" {
				t.Errorf("relaunch = %+v (%v), want it ended naming the file, and no job", relaunched, err)
			}
			if nextErr != nil || next.Reused != tc.keeps || (next.SandboxID == run.SandboxID) != tc.keeps {
				t.Errorf("the next launch = %+v (%v), want it in the turn's box: %v", next, nextErr, tc.keeps)
			}
		})
	}
}

// A LAUNCH REFUSED FOR ITS HARNESS'S SETTINGS LEAVES ITS BOX AS ONE REFUSED FOR THE LOGIN'S
// FILE DOES, though that is found last: no job, the file as it stood, the turn's own box
// given up for the next launch's, and nothing said of a credential kept from it.
//
// Mutations, each red: start the job; keep the box; judge the settings only where the setup
// ran.
func TestALaunchRefusedForItsSettingsGivesItsBoxUp(t *testing.T) {
	t.Parallel()
	profile, _ := harnessprofile.Builtin("hermes")
	const url = "https://step.example.com/v1"
	for name, tc := range map[string]struct{ file, holds string }{
		"the login's file": {envRel, "NOTE=1\u2028OPENAI_BASE_URL=" + url + "\n"},
		"the settings":     {".hermes/config.yaml", "providers: !!omap [openai: {base_url: " + url + "}]\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			shellSays(rig, "")
			var box *FakeSandbox
			var refused, next LaunchResult
			var err, nextErr error
			run := askAndAnswer(t, rig, false, func(ctx context.Context, r PendingRun, asked *AskedRun) {
				box = rig.provider.Box(r.SandboxID)
				if err := box.WriteFile(ctx, tc.file, []byte(tc.holds)); err != nil {
					t.Errorf("the file: %v", err)
				}
				req := continuing(asked)
				req.Spec.LoginPaths = map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}
				req.Spec.AddressFiles, req.Spec.Naming = profile.AddressRules(), profile.Naming()
				req.Given = gives(Given{EntryVars: []string{"OPENAI_API_KEY"}, Env: map[string]string{"OPENAI_API_KEY": "the-entrys-key"}})
				refused, err = rig.coordinator.Launch(ctx, rig.manager, req)
				if got, readErr := box.ReadFile(ctx, tc.file); readErr != nil || string(got) != tc.holds {
					t.Errorf("the refused launch left the file as %q (%v), want %q", got, readErr, tc.holds)
				}
				next, nextErr = rig.coordinator.Launch(ctx, rig.manager, req)
			})
			if why, _ := WhyOf(err); why != WhySignInAddress || refused.LaunchID != "" || notHanded(err) {
				t.Errorf("the launch = %+v, classed %q (%v), want it ended for its sign-in's address, and no job", refused, why, err)
			}
			if nextErr != nil || next.Reused || next.SandboxID == run.SandboxID || !slices.Contains(rig.provider.KilledIDs(), run.SandboxID) {
				t.Errorf("the next launch = %+v (%v), want a box of its own and %s reclaimed", next, nextErr, run.SandboxID)
			}
		})
	}
}
