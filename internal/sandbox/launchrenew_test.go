package sandbox

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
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
// operator's git entry whose credential the seat no longer has leaves git a count with a
// hole, which ends the launch, and no other box would have fared better.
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
					// What each of its commands is handed beneath its own ([containerBox.envArgs]).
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
