//go:build unix

package sandbox

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/shellword"
)

// steppedContainer is [containerLocal] whose runtime also runs what a box is asked to
// run, in the box's home as the host has it.
func steppedContainer(t *testing.T) *Local {
	t.Helper()
	state := t.TempDir()
	runtime, mounts := filepath.Join(t.TempDir(), "docker"), stubRuntime(t, state, true)
	writeExecutable(t, runtime, `#!/bin/sh
case "$1:$*" in
exec:*mount-probe*) ;;
exec:*)
  while [ "$1" != /bin/sh ]; do shift; done
  for box in `+shellword.Quote(filepath.Join(state, "boxes"))+`/*; do export HOME="$box/home"; done
  cd "$HOME" && exec "$@" ;;
esac
exec `+shellword.Quote(mounts)+` "$@"
`)
	return &Local{opts: LocalOptions{Placement: Container, Image: "img"}, root: state, cli: containerCLI{path: runtime}}
}

// A RUN WHOSE LOGIN IS BEHIND A LINK OUT OF THE BOX IS NOT TOLD IT SIGNS IN BY ITS
// ENTRY'S, nor is its harness asked for its point as one that does: whether a setup
// step linked the login's directory or its file alone, in a new box, in the box again,
// in a new box its kept session is restored in, and in the box a conversation's last
// turn left. What the link leads to stays as it was. An unlinked home is told it does.
//
// Mutation: start the job without judging the login once the setup steps ran
// ([loginHolder.HoldSeeded]).
func TestALaunchOverALinkedLoginIsNotToldItIsTheEntrys(t *testing.T) {
	t.Parallel()
	for link, step := range map[string]func(outside string) string{
		"none":          func(string) string { return "true" },
		"its directory": func(to string) string { return `rm -r "$HOME/.claude" && ln -s '` + to + `' "$HOME/.claude"` },
		"its file":      func(to string) string { return `ln -sf '` + to + `/.credentials.json' "$HOME/.claude/"` },
	} {
		for cell, provider := range map[Placement]func(*testing.T) *Local{Direct: newDirect, Container: steppedContainer} {
			t.Run(link+" linked, "+string(cell), func(t *testing.T) {
				t.Parallel()
				outside, shared := t.TempDir(), filepath.Join(t.TempDir(), "login.json")
				theirs, files := filepath.Join(outside, ".credentials.json"), map[string]string{loginRel: shared}
				writeFile(t, theirs, otherLogin)
				writeFile(t, shared, firstLogin)
				with := func(req LaunchRequest) LaunchRequest {
					req.Model, req.Spec.Placement, req.Spec.CredentialFiles = "stub/model", cell, files
					req.Spec.CredentialRules, req.Spec.LoginPaths = testRules(files), wholeFiles(loginRel)
					req.Given = gives(Given{SignInID: "3f9a1c0e22b1d4", Setup: []SetupStep{{Name: "step", EveryBox: true,
						Commands: []string{step(outside)}}}})
					return req
				}
				// told checks the newest run and every question asked so far, in order.
				told := func(t *testing.T, rig *coordRig, turn string, asked int) {
					t.Helper()
					want, signIn := link == "none", NoSignIn
					if want {
						signIn = "3f9a1c0e22b1d4"
					}
					if got := rig.get(turn).Launch.SignInID; got != signIn {
						t.Errorf("the job is on record as signed in as %q, want %q", got, signIn)
					}
					started, asks := rig.runner.Started(), rig.runner.PointAsks()
					if got := started[len(started)-1].SeededLogin; got != want {
						t.Errorf("the run is told it signs in by its entry's login: %v, want %v", got, want)
					}
					if len(asks) != asked || slices.ContainsFunc(asks, func(a PointAsk) bool { return a.SeededLogin != want }) {
						t.Errorf("its harness was asked %+v, want %d asked with %v", asks, asked, want)
					}
					if got := readOr(t, theirs); got != otherLogin {
						t.Errorf("the login outside the box = %q, want it as it was", got)
					}
				}
				over := func(t *testing.T, rig *coordRig) {
					t.Helper()
					m, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{cell: provider(t)},
						Runners: map[string]Runner{"claude-code": rig.runner}})
					if err != nil {
						t.Fatalf("NewManager: %v", err)
					}
					rig.manager = m
					rig.coordinator.SetManager(m)
					rig.runner.Point = func(PointAsk) (BoxPoint, error) { return pointAt(100007), nil }
				}
				t.Run("a new box and again in it", func(t *testing.T) {
					rig := newCoordRig(t)
					over(t, rig)
					if _, err := rig.coordinator.Launch(t.Context(), rig.manager, with(launchReq("t1"))); err != nil {
						t.Fatalf("Launch: %v", err)
					}
					told(t, rig, "t1", 0)
					ran := rig.get("t1")
					rig.suspend("t1")
					if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(ran.LaunchID), rigLease); err != nil || !won {
						t.Fatalf("ClaimForResume = %v, %v", won, err)
					}
					req := with(launchReq("t1"))
					req.Continue = &Continuation{SessionID: "sess-own", Brief: savePointSameBox, Told: toldBySavePoint,
						Summarized: summarizedSameBox, SummarizedTold: toldAsSummary,
						Count: &ResumedCount{Tokens: 100000}, CountAnchor: "stub"}
					if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); err != nil {
						t.Fatalf("relaunch: %v", err)
					}
					if again := rig.get("t1").SandboxID; again != ran.SandboxID {
						t.Fatalf("the premise: the relaunch runs in %s, want the box before it, %s", again, ran.SandboxID)
					}
					told(t, rig, "t1", 1)
				})
				t.Run("a kept session in a new box", func(t *testing.T) {
					inBubble(t, func(t *testing.T) {
						rig, restore, kept := keptTurn(t)
						over(t, rig)
						req := with(continuingKept(kept))
						req.Session.Summarized = &SummarizedTelling{Brief: summarizedSameBox, Replaced: summarizedNewBox,
							Told: toldAsSummary}
						req.Session.Count, req.Session.CountAnchor = &ResumedCount{Tokens: 100000}, "stub"
						if _, err := launchRestoring(t, rig, restore, req); err != nil {
							t.Fatalf("relaunch: %v", err)
						}
						told(t, rig, "t1", 1)
					})
				})
				if cell != Direct {
					return // THE RIG'S KEPT BOXES are a direct cell's ([keepingNodeOf]).
				}
				t.Run("a conversation's kept box", func(t *testing.T) {
					inBubble(t, func(t *testing.T) {
						local := newDirect(t)
						rig, logbook, _, _, _, m := keepingNodeOf(t, 32<<30, func(*keepingProvider) Provider { return local })
						launch := func(turn string, base executorkeep.TurnRow) string {
							t.Helper()
							req := with(continuingBase(turn, frozenReadOf(logbook, base)))
							req.Session = runnerWrote(t, rig, req.Base, turn, nil)
							if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
								t.Fatalf("launching %s: %v", turn, err)
							}
							told(t, rig, turn, 0)
							return rig.get(turn).SandboxID
						}
						first := launch("t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
						run := rig.get("t2")
						if stamped, err := rig.pending.StampCapture(t.Context(), "t2", SessionCapture{LaunchSeq: run.LaunchSeq,
							CaptureSeq: 1, Launch: run.LaunchID, State: CaptureLanded, Final: true}); err != nil || !stamped {
							t.Fatalf("StampCapture = %v, %v", stamped, err)
						}
						if !rig.coordinator.settleNoted(t.Context(), rig.get("t2"), nil) {
							t.Fatal("the first turn's settled ending did not finish")
						}
						if next := launch("t3", logbook.endedTurn(t, "t2", "s-t2", "t2's")); next != first {
							t.Errorf("the next turn ran in %s, want the kept box %s", next, first)
						}
					})
				})
			})
		}
	}
}
