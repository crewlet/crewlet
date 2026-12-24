//go:build unix

package sandbox

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/shellword"
)

// steppedContainer is [containerLocal] over [steppedRuntime].
func steppedContainer(t *testing.T, volumes ...string) *Local {
	t.Helper()
	state := t.TempDir()
	return &Local{opts: LocalOptions{Placement: Container, Image: "img"}, root: state,
		cli: containerCLI{path: steppedRuntime(t, state, volumes...)}}
}

// steppedRuntime is [stubRuntime] that also runs what the box in state is asked to run,
// in the box's home as the host has it, and says that volumes, paths below its home, are
// mounts of their own, one after "tmpfs:" in the list of those.
func steppedRuntime(t *testing.T, state string, volumes ...string) string {
	t.Helper()
	mounts, tmpfs := []map[string]string{{"Type": "bind", "Destination": DefaultHome}}, map[string]string{}
	for _, volume := range volumes {
		if at, is := strings.CutPrefix(volume, "tmpfs:"); is {
			tmpfs[DefaultHome+"/"+at] = "size=1m"
			continue
		}
		mounts = append(mounts, map[string]string{"Type": "volume", "Destination": DefaultHome + "/" + volume})
	}
	host := map[string]any{}
	if len(tmpfs) > 0 { // else as a runtime that has no such field
		host["Tmpfs"] = tmpfs
	}
	said, err := json.Marshal(map[string]any{"Mounts": mounts, "HostConfig": host})
	if err != nil {
		t.Fatal(err)
	}
	runtime, faithful := filepath.Join(t.TempDir(), "docker"), stubRuntime(t, state, true)
	writeExecutable(t, runtime, `#!/bin/sh
case "$1:$*" in
exec:*mount-probe*) ;;
exec:*)
  while [ "$1" != /bin/sh ]; do shift; done
  for box in `+shellword.Quote(filepath.Join(state, "boxes"))+`/*; do export HOME="$box/home"; done
  cd "$HOME" && exec "$@" ;;
container:*.Mounts*"{{json .HostConfig}}"*) echo `+shellword.Quote(string(said))+`; exit ;;
esac
exec `+shellword.Quote(faithful)+` "$@"
`)
	return runtime
}

// linkedLogin is one thing a setup step does to the harness's login path.
type linkedLogin struct {
	// step is run in the box's home, OUT being a directory beside the box that holds
	// a login and SEEN the home as the box names it.
	step string
	// at is where in the home the login then lies, "" for nowhere.
	at string
	// inContainer is at in a container, where that is another place.
	inContainer string
	// volume is a directory of the home that is a mount of its own, in a container.
	volume string
	// shut is one in the home the engine cannot get at, so a drop that recorded a login
	// there fails.
	shut bool
	// unkept is one the box's own read fails on, so what its scan has to look for is not
	// known and the box is not kept ([Coordinator.scrubValues]).
	unkept bool
}

// tooLong is a name longer than a filesystem takes.
var tooLong = strings.Repeat("x", 300)

// linkedLogins is the table of them, each step safe to run again.
var linkedLogins = map[string]linkedLogin{
	"no link": {step: "true", at: loginRel},
	"the directory, relatively": {at: "dot/.credentials.json",
		step: `[ -L .claude ] || { mv .claude dot && ln -s dot .claude; }`},
	"the directory, absolutely": {at: "dot/.credentials.json",
		step: `[ -L .claude ] || { mv .claude dot && ln -s "$SEEN/dot" .claude; }`},
	"the directory, by a container's name for the home": {inContainer: "dot/.credentials.json",
		step: `[ -L .claude ] || { mv .claude dot && ln -s ` + DefaultHome + `/dot .claude; }`},
	"the file, relatively": {at: "dot.json",
		step: `[ -L ` + loginRel + ` ] || { mv ` + loginRel + ` dot.json && ln -s ../dot.json ` + loginRel + `; }`},
	"the file, absolutely": {at: "dot.json",
		step: `[ -L ` + loginRel + ` ] || { mv ` + loginRel + ` dot.json && ln -s "$SEEN/dot.json" ` + loginRel + `; }`},
	"a chain with a relative link in the middle": {at: "a/b/dot/.credentials.json",
		step: `[ -L .claude ] || { mkdir -p a/b && mv .claude a/b/dot && ln -s ../a/b a/m && ln -s "$SEEN/a/m/dot" .claude; }`},
	"out of the home and back": {at: "dot/.credentials.json",
		step: `[ -L .claude ] || { mv .claude dot && ln -s "$SEEN/../${SEEN##*/}/dot" .claude; }`},
	"a directory that is not there": {at: "nothing/.credentials.json",
		step: `[ -L .claude ] || { rm -r .claude && ln -s nothing .claude; }`},
	"a file that is not there": {at: "nothing.json",
		step: `[ -L ` + loginRel + ` ] || ln -sf ../nothing.json ` + loginRel},
	"a volume at the directory": {volume: ".claude", step: "true"},
	"a link into a volume": {volume: "shared",
		step: `[ -L .claude ] || { mkdir -p shared && mv .claude shared/claude && ln -s shared/claude .claude; }`},

	"the directory, out of the box":   {step: `rm -r .claude; ln -s "$OUT" .claude`},
	"the file, out of the box":        {step: `ln -sf "$OUT/.credentials.json" ` + loginRel},
	"a chain out of the box":          {step: `rm -r .claude; ln -sfn "$OUT" mid; ln -s mid .claude`},
	"a path only the box has":         {step: `rm -r .claude; ln -s /srv/of-the-box/claude .claude`},
	"a file only the box has":         {step: `ln -sf /srv/of-the-box/login.json ` + loginRel},
	"out of the home, step by step":   {step: `rm -r .claude; ln -s ../../../../../../../../../../srv/claude .claude`},
	"a loop":                          {unkept: true, step: `rm -r .claude; ln -s .claude .claude`},
	"a loop at the file":              {unkept: true, step: `ln -sf .credentials.json ` + loginRel},
	"the engine's own directory":      {shut: true, step: `rm -r .claude; ln -s .crewlet/kept .claude`},
	"a file in the directory's place": {shut: true, unkept: true, step: `rm -r .claude; echo x > .claude`},
	"a directory in the file's place": {shut: true, unkept: true, step: `rm -rf ` + loginRel + `; mkdir -p ` + loginRel + `/x`},
	"a pipe in the file's place":      {shut: true, unkept: true, step: `rm -f ` + loginRel + `; mkfifo ` + loginRel},

	"a name too long, out of the box":      {unkept: true, step: `rm -r .claude; ln -s /` + tooLong + ` .claude`},
	"a name too long":                      {shut: true, unkept: true, step: `rm -r .claude; ln -s ` + tooLong + ` .claude`},
	"a name too long in what is not there": {unkept: true, step: `rm -r .claude; ln -s nothing/` + tooLong + ` .claude`},
}

// linkedLaunch is a launch over one of [linkedLogins] in one cell.
type linkedLaunch struct {
	link            linkedLogin
	cell            Placement
	at              string // where in the home the login lies, "" for nowhere
	outside, shared string
	spec            func(LaunchRequest) LaunchRequest
}

func newLinkedLaunch(t *testing.T, cell Placement, link linkedLogin) *linkedLaunch {
	t.Helper()
	l := &linkedLaunch{link: link, cell: cell, at: link.at, outside: t.TempDir(),
		shared: filepath.Join(t.TempDir(), "login.json")}
	if cell == Container && link.inContainer != "" {
		l.at = link.inContainer
	}
	writeFile(t, l.theirs(), otherLogin)
	writeFile(t, l.shared, firstLogin)
	l.spec = func(req LaunchRequest) LaunchRequest {
		seen := `SEEN="$HOME"`
		if cell == Container {
			seen = "SEEN=" + DefaultHome
		}
		files := map[string]string{loginRel: l.shared}
		req.Model, req.Spec.Placement, req.Spec.CredentialFiles = "stub/model", cell, files
		req.Spec.CredentialRules, req.Spec.LoginPaths = testRules(files), wholeFiles(loginRel)
		req.Given = gives(Given{SignInID: linkedSignIn, Setup: []SetupStep{{Name: "step", EveryBox: true,
			Commands: []string{seen + " OUT=" + shellword.Quote(l.outside) + `; cd "$HOME" && ` + link.step}}}})
		return req
	}
	return l
}

const linkedSignIn = "3f9a1c0e22b1d4"

// theirs is the login beside the box.
func (l *linkedLaunch) theirs() string { return filepath.Join(l.outside, ".credentials.json") }

// provider is the cell's own.
func (l *linkedLaunch) provider(t *testing.T) *Local {
	t.Helper()
	if l.cell == Container {
		if l.link.volume != "" {
			return steppedContainer(t, l.link.volume)
		}
		return steppedContainer(t)
	}
	return newDirect(t)
}

// over has rig launch in local.
func (l *linkedLaunch) over(t *testing.T, rig *coordRig, local *Local) {
	t.Helper()
	m, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{l.cell: local},
		Runners: map[string]Runner{"claude-code": rig.runner}})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	rig.manager = m
	rig.coordinator.SetManager(m)
	rig.runner.Point = func(PointAsk) (BoxPoint, error) { return pointAt(100007), nil }
}

// home is the home of box, as the host has it.
func (l *linkedLaunch) home(t *testing.T, local *Local, box string) string {
	t.Helper()
	layout, err := local.layout(box)
	if err != nil {
		t.Fatal(err)
	}
	return layout.home()
}

// holds checks turn's newest run: in by its entry's login, which lies where the link
// leads in the home, or not signed in by it at all, with nothing beside the box touched.
func (l *linkedLaunch) holds(t *testing.T, rig *coordRig, local *Local, turn string) {
	t.Helper()
	run, signIn := rig.get(turn), linkedSignIn
	if l.at == "" {
		signIn = NoSignIn
	}
	if run.Launch.SignInID != signIn {
		t.Errorf("the job is on record as signed in as %q, want %q", run.Launch.SignInID, signIn)
	}
	started := rig.runner.Started()
	if got := started[len(started)-1].SeededLogin; got != (l.at != "") {
		t.Errorf("the run is told it signs in by its entry's login: %v, want %v", got, l.at != "")
	}
	for _, ask := range rig.runner.PointAsks() {
		if ask.SeededLogin != (l.at != "") {
			t.Errorf("its harness was asked as signed in by the entry's login: %v, want %v", ask.SeededLogin, l.at != "")
		}
	}
	home := l.home(t, local, run.SandboxID)
	if l.at != "" {
		if got := readOr(t, filepath.Join(home, l.at)); got != firstLogin {
			t.Errorf("the box holds %q at %s, want the entry's login", got, l.at)
		}
		if info, err := os.Lstat(filepath.Join(home, l.at)); err != nil || !info.Mode().IsRegular() {
			t.Errorf("the login lies in %v (%v), want a file at %s", info, err, l.at)
		}
	}
	if l.link.volume != "" && slices.Contains(l.logins(t, home), firstLogin) {
		t.Error("the entry's login was kept out, and a file beneath the volume holds it")
	}
	if names, err := os.ReadDir(l.outside); err != nil || len(names) != 1 || readOr(t, l.theirs()) != otherLogin {
		t.Errorf("the directory beside the box holds %v (%v), want its login as it was", names, err)
	}
	if got := readOr(t, l.shared); got != firstLogin {
		t.Errorf("the shared login = %q, want it as it was", got)
	}
}

// relaunch has turn t1 of rig, whose run is waiting on nothing, launched again.
func (l *linkedLaunch) relaunch(t *testing.T, rig *coordRig, change func(*LaunchRequest)) {
	t.Helper()
	ran := rig.get("t1")
	rig.suspend("t1")
	if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(ran.LaunchID), rigLease); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	req := l.spec(launchReq("t1"))
	req.Continue = &Continuation{SessionID: "sess-own", Brief: savePointSameBox, Told: toldBySavePoint,
		Summarized: summarizedSameBox, SummarizedTold: toldAsSummary,
		Count: &ResumedCount{Tokens: 100000}, CountAnchor: "stub"}
	if change != nil {
		change(&req)
	}
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); err != nil {
		t.Fatalf("relaunch: %v", err)
	}
	if again := rig.get("t1").SandboxID; again != ran.SandboxID {
		t.Fatalf("the premise: the relaunch runs in %s, want the box before it, %s", again, ran.SandboxID)
	}
}

// A SETUP STEP THAT LINKS A HARNESS'S LOGIN ENDS NO LAUNCH, whatever the link: in a new
// box, in the box again, in a new box its kept session is restored in, and in the box a
// conversation's last turn left. A login whose link stays in the home, as the box names
// it, is the entry's where the link leads. Any other is kept out: the job is not on
// record as signed in by the entry, nor told so, and what lies beside the box stays.
//
// Mutations, each red: resolve a container's links by the host's name for the home;
// take a loop, a path only the box has or a pipe for the home's failure; seed nothing
// where a link leads to nothing; take a volume for the home; leave what was seeded
// beneath one.
func TestALinkedLoginEndsNoLaunch(t *testing.T) {
	t.Parallel()
	for name, link := range linkedLogins {
		for _, cell := range []Placement{Direct, Container} {
			if cell == Direct && link.volume != "" {
				continue // no cell of the host's own has one
			}
			t.Run(name+", "+string(cell), func(t *testing.T) {
				t.Parallel()
				l := newLinkedLaunch(t, cell, link)
				t.Run("a new box and again in it", func(t *testing.T) {
					rig, local := newCoordRig(t), l.provider(t)
					l.over(t, rig, local)
					if _, err := rig.coordinator.Launch(t.Context(), rig.manager, l.spec(launchReq("t1"))); err != nil {
						t.Fatalf("Launch: %v", err)
					}
					l.holds(t, rig, local, "t1")
					l.relaunch(t, rig, nil)
					if len(rig.runner.PointAsks()) != 1 {
						t.Errorf("the premise: its harness was asked %+v, want one asked", rig.runner.PointAsks())
					}
					l.holds(t, rig, local, "t1")
				})
				t.Run("a kept session in a new box", func(t *testing.T) {
					inBubble(t, func(t *testing.T) {
						rig, restore, kept := keptTurn(t)
						local := l.provider(t)
						l.over(t, rig, local)
						req := l.spec(continuingKept(kept))
						req.Session.Summarized = &SummarizedTelling{Brief: summarizedSameBox, Replaced: summarizedNewBox,
							Told: toldAsSummary}
						req.Session.Count, req.Session.CountAnchor = &ResumedCount{Tokens: 100000}, "stub"
						if _, err := launchRestoring(t, rig, restore, req); err != nil {
							t.Fatalf("relaunch: %v", err)
						}
						l.holds(t, rig, local, "t1")
					})
				})
				if cell != Direct {
					return // THE RIG'S KEPT BOXES are a direct cell's ([keepingNodeOf]).
				}
				t.Run("a conversation's kept box", func(t *testing.T) {
					inBubble(t, func(t *testing.T) { l.inAKeptBox(t) })
				})
			})
		}
	}
}

// inAKeptBox launches a conversation's turn, and its next in the box that one left.
//
//fixedwait:bubble
func (l *linkedLaunch) inAKeptBox(t *testing.T) {
	local := newDirect(t)
	rig, logbook, _, _, _, m := keepingNodeOf(t, 32<<30, func(*keepingProvider) Provider { return local })
	launch := func(turn string, base executorkeep.TurnRow) string {
		t.Helper()
		req := l.spec(continuingBase(turn, frozenReadOf(logbook, base)))
		req.Session = runnerWrote(t, rig, req.Base, turn, nil)
		if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
			t.Fatalf("launching %s: %v", turn, err)
		}
		l.holds(t, rig, local, turn)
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
	if next := launch("t3", logbook.endedTurn(t, "t2", "s-t2", "t2's")); (next == first) == l.link.unkept {
		t.Errorf("the next turn ran in %s after %s, want the box kept: %v", next, first, !l.link.unkept)
	}
}

// A TOKEN THE RUN REFRESHED BEHIND A LINK IN THE HOME IS GONE FROM THE KEPT HOME, the
// login and every file that quotes it, and is written back first.
//
// Mutations, each red: drop the login at its path alone; read the values for the scan
// where the path has no link.
func TestAKeptHomeHoldsNoLoginRefreshedBehindALink(t *testing.T) {
	t.Parallel()
	const refreshed = `{"token":"refreshed-in-the-run"}`
	for name, link := range linkedLogins {
		if link.at == "" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLinkedLaunch(t, Direct, link)
			inBubble(t, func(t *testing.T) {
				local := newDirect(t)
				rig, logbook, _, _, _, m := keepingNodeOf(t, 32<<30, func(*keepingProvider) Provider { return local })
				req := l.spec(continuingBase("t2", frozenReadOf(logbook, logbook.endedTurn(t, "b1", "s-base", "b1's"))))
				req.Session = runnerWrote(t, rig, req.Base, "t2", nil)
				if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
					t.Fatalf("Launch: %v", err)
				}
				run := rig.get("t2")
				home := l.home(t, local, run.SandboxID)
				at, quoted, other := filepath.Join(home, l.at), filepath.Join(home, "notes", "said.jsonl"), filepath.Join(home, "notes", "other")
				writeFile(t, at, refreshed)
				writeFile(t, quoted, "the token is refreshed-in-the-run\n")
				writeFile(t, other, "nothing of it")
				if stamped, err := rig.pending.StampCapture(t.Context(), "t2", SessionCapture{LaunchSeq: run.LaunchSeq,
					CaptureSeq: 1, Launch: run.LaunchID, State: CaptureLanded, Final: true}); err != nil || !stamped {
					t.Fatalf("StampCapture = %v, %v", stamped, err)
				}
				if !rig.coordinator.settleNoted(t.Context(), rig.get("t2"), nil) {
					t.Fatal("the turn's settled ending did not finish")
				}
				if got := readOr(t, other); got != "nothing of it" {
					t.Fatalf("the premise: the box is not kept, its other file holds %q", got)
				}
				for _, gone := range []string{at, quoted} {
					if _, err := os.Lstat(gone); !errors.Is(err, fs.ErrNotExist) {
						t.Errorf("the kept home still has %s (%v)", gone, err)
					}
				}
				if got := readOr(t, l.shared); got != refreshed {
					t.Errorf("the shared login = %q, want the run's refresh", got)
				}
			})
		})
	}
}

// A HOME THAT MAY HOLD A LOGIN THE ENGINE CANNOT GET AT IS NOT ONE WITHOUT, so a drop
// but after the setup steps fails, its record left: a box is neither kept nor continued
// in. A path that leads out, or in a loop, has nothing in the home and fails none.
//
// Mutations, each red: leave any path the engine cannot place; leave one that was made
// a link since; pass over a write-back that found no place.
func TestADropFailsOverALoginItCannotGetAt(t *testing.T) {
	t.Parallel()
	drop := func(t *testing.T, step string, since bool) (failed, recorded bool) {
		t.Helper()
		local, outside := newDirect(t), t.TempDir()
		b := newLoginBox(t, local, true)
		run := func() {
			res, err := b.Exec(t.Context(), `SEEN="$HOME" OUT=`+shellword.Quote(outside)+`; cd "$HOME" && { `+step+"; }", ExecOptions{})
			if err != nil || res.ExitCode != 0 {
				t.Errorf("the step: %v, %+v", err, res)
			}
		}
		if since {
			layout, done := b.layout, false
			layout.loginStep = func(step string) {
				if step == loginPlaced && !done {
					done = true
					run()
				}
			}
			_, err := dropLogin(t.Context(), layout, nil, false)
			record, _ := seededLogins(b.layout)
			return err != nil, len(record) > 0
		}
		run()
		_, err := b.drop(t)
		record, _ := seededLogins(b.layout)
		return err != nil, len(record) > 0
	}
	for name, link := range linkedLogins {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if failed, recorded := drop(t, link.step, false); failed != link.shut || recorded != link.shut {
				t.Errorf("the drop fails: %v, its record left: %v, want both %v", failed, recorded, link.shut)
			}
		})
	}
	for name, step := range map[string]string{
		"made a link since":               linkedLogins["the directory, out of the box"].step,
		"made to lead past nothing since": `mv .claude dot; ln -s nothing/../dot .claude`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if failed, recorded := drop(t, step, true); !failed || !recorded {
				t.Errorf("the drop fails: %v, its record left: %v, want both", failed, recorded)
			}
		})
	}
}

// A TOKEN THE RUN REFRESHED BEHIND A LINK IN THE HOME REACHES THE SHARED LOGIN, as the
// box is launched in by another entry's login and as it ends, in both cells: written
// where the link leads, or as a file in the link's place, as Claude Code does (measured
// on 2.1.357). Then no file of the box holds the first login still.
//
// Mutations, each red: read the box's copy for its write-back only where its path has no
// link; leave the file a replaced link led to; not record that a setup step moved it.
func TestARefreshBehindALinkReachesTheSharedLogin(t *testing.T) {
	t.Parallel()
	for name, link := range linkedLogins {
		for _, cell := range []Placement{Direct, Container} {
			if link.at == "" && (cell == Direct || link.inContainer == "") {
				continue // kept out, so nothing of the run's to write back
			}
			for _, inPlace := range []bool{true, false} {
				t.Run(name+", "+string(cell)+", written where the link leads "+strconv.FormatBool(inPlace), func(t *testing.T) {
					t.Parallel()
					l := newLinkedLaunch(t, cell, link)
					l.refreshed(t, inPlace, func(rig *coordRig, local *Local, box string) {
						others := anotherLogin(t)
						l.relaunch(t, rig, func(req *LaunchRequest) {
							req.Spec.CredentialFiles = others
							req.Given = gives(Given{SignInID: "77aa1c0e22b1d4"})
						})
						held := l.logins(t, l.home(t, local, box))
						if len(held) != 1 || held[0] != otherLogin {
							t.Errorf("the box holds the logins %q, want the other entry's alone", held)
						}
						if got := readOr(t, others[loginRel]); got != otherLogin {
							t.Errorf("the other entry's login = %q, want it as it was", got)
						}
					})
					l.refreshed(t, inPlace, func(_ *coordRig, local *Local, box string) {
						if err := local.Kill(t.Context(), box); err != nil {
							t.Fatalf("Kill: %v", err)
						}
					})
				})
			}
		}
	}
}

// A LOGIN REFRESHED BEHIND A LINK IS STILL THE LAUNCH'S, so holding the same login again
// leaves it and writes nothing back yet, wherever the link leads in the home.
//
// Mutation: judge the box's copy at a path that has a link on it as no login.
func TestALoginRefreshedBehindALinkIsStillTheLaunchs(t *testing.T) {
	t.Parallel()
	for name, link := range linkedLogins {
		if link.at == "" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newLoginBox(t, newDirect(t), true)
			res, err := b.Exec(t.Context(), `SEEN="$HOME"; cd "$HOME" && { `+link.step+"; }", ExecOptions{})
			if err != nil || res.ExitCode != 0 {
				t.Fatalf("the step: %v, %+v", err, res)
			}
			at := filepath.Join(b.Home(), link.at)
			writeFile(t, at, rotatedLogin)
			if err = b.seed(t); err != nil {
				t.Fatalf("HoldLogin: %v", err)
			}
			if got := readOr(t, at); got != rotatedLogin {
				t.Errorf("the box's login = %q, want its refresh left", got)
			}
			if got := readOr(t, b.shared); got != firstLogin {
				t.Errorf("the shared login = %q, want it as it was until the box's login goes", got)
			}
		})
	}
}

// ONE FILE OF A LOGIN A SETUP STEP SHUT COSTS THE OTHERS NOTHING: a refresh in the one
// that still lies in the box reaches the host before the launch's login is judged, beside
// the host's own copy of the other. Where the host's login moved meanwhile, in that other
// file alone, it is the newer and stays whole.
//
// Mutations, each red: judge the shared login without the seed of the file that has no
// place; carry the refresh whatever that file on the host says.
func TestAFileAStepShutDoesNotStopTheRestsWriteBack(t *testing.T) {
	t.Parallel()
	for name, step := range map[string]string{
		"out of the box":      `ln -sf /srv/of-the-box .fake/config.toml`,
		"a pipe in its place": `rm .fake/config.toml && mkfifo .fake/config.toml`,
	} {
		for _, moved := range []bool{false, true} {
			t.Run(name+", the host's login moved "+strconv.FormatBool(moved), func(t *testing.T) {
				t.Parallel()
				dir, files := twoFileBox(t)
				putLogin(t, dir, signedIn("seed"))
				box := mustCreate(t, newDirect(t), Spec{Placement: Direct, CredentialFiles: files, CredentialRules: testRules(files)})
				writeHome(t, box, ".fake/auth.json", signedIn("rotated")["auth.json"])
				if res, err := box.Exec(t.Context(), `cd "$HOME" && `+step, ExecOptions{}); err != nil || res.ExitCode != 0 {
					t.Fatalf("the step: %v, %+v", err, res)
				}
				want := map[string]string{"auth.json": signedIn("rotated")["auth.json"], "config.toml": signedIn("seed")["config.toml"]}
				if moved {
					want = map[string]string{"auth.json": signedIn("seed")["auth.json"], "config.toml": signedIn("newer")["config.toml"]}
					putLogin(t, dir, want)
				}
				dropped, err := box.(loginHolder).HoldSeeded(t.Context(), files, testRules(files), testRules(files))
				if err != nil || dropped.keptOut != ".fake/config.toml" {
					t.Fatalf("HoldSeeded: %+v, %v; want the shut file's login kept out", dropped, err)
				}
				if now := sharedNow(t, dir); !maps.Equal(now, want) {
					t.Errorf("the host's login = %v, want %v", now, want)
				}
			})
		}
	}
}

// A LOGIN TAKEN FROM ITS OLD PLACE ALONE IS ONE TAKEN OUT: the session the box's next
// job resumes is scrubbed of it, and the box is left to no later launch as unchanged.
//
// Mutation: read what goes at the places alone.
func TestALoginTakenFromItsOldPlaceIsAmongTheDropped(t *testing.T) {
	t.Parallel()
	for name, next := range map[string]func(loginBox) (droppedLogin, error){
		"the agent signs in itself": func(b loginBox) (droppedLogin, error) { return b.drop(t) },
		"after another sign-in":     func(b loginBox) (droppedLogin, error) { return b.hold(t, b.files, true) },
	} {
		b := newLoginBox(t, newDirect(t), true)
		old, outside := filepath.Join(b.Home(), "dot.json"), filepath.Join(t.TempDir(), "theirs.json")
		writeFile(t, outside, otherLogin)
		if err := errors.Join(os.Rename(b.boxs, old), os.Symlink(old, b.boxs)); err != nil {
			t.Fatal(err)
		}
		if held, err := b.Sandbox.(loginHolder).HoldSeeded(t.Context(), b.files, testRules(b.files),
			wholeFiles(loginRel)); err != nil || held.keptOut != "" || held.changed() {
			t.Fatalf("%s: HoldSeeded: %+v, %v", name, held, err)
		}
		if err := errors.Join(os.Remove(b.boxs), os.Symlink(outside, b.boxs)); err != nil {
			t.Fatal(err)
		}
		dropped, err := next(b)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err = os.Lstat(old); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: the login still lies at its old place: %v", name, err)
		}
		if !dropped.changed() {
			t.Errorf("%s: a login went, and the box counts as unchanged", name)
		}
		if want := loginValuesOf([]byte(firstLogin)); len(want) == 0 || !slices.Equal(dropped.values, want) {
			t.Errorf("%s: the values dropped = %q, want %q", name, dropped.values, want)
		}
		if got := readOr(t, outside); got != otherLogin {
			t.Errorf("%s: the file out of the box = %q, want it as it was", name, got)
		}
	}
}

// EACH FILE OF A LOGIN IS RECORDED WHERE IT LIES once setup steps ran, though another of
// them, which nobody signed in, has no place left: so what a refresh leaves behind there
// goes with the login.
//
// Mutation: record none where one has no place.
func TestAFilesPlaceIsRecordedWhateverAnothers(t *testing.T) {
	t.Parallel()
	const second = ".second/auth.json"
	for name, step := range map[string]string{"both have one": "true", "the other has none": "rm -rf .second; ln -s /srv/none .second"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newLoginBox(t, newDirect(t), false)
			b.files[second] = filepath.Join(filepath.Dir(b.shared), "auth.json") // which nobody signed in
			holder := b.Sandbox.(loginHolder)
			if held, err := holder.HoldLogin(t.Context(), b.files, testRules(b.files), wholeFiles(loginRel, second), false); err != nil || held.keptOut != "" {
				t.Fatalf("HoldLogin: %+v, %v", held, err)
			}
			res, err := b.Exec(t.Context(), `cd "$HOME" && mv `+loginRel+` dot.json && ln -s ../dot.json `+loginRel+` && { `+step+"; }", ExecOptions{})
			if err != nil || res.ExitCode != 0 {
				t.Fatalf("the step: %v, %+v", err, res)
			}
			if held, err := holder.HoldSeeded(t.Context(), b.files, testRules(b.files), wholeFiles(loginRel, second)); err != nil ||
				held.keptOut != "" || held.changed() {
				t.Fatalf("HoldSeeded: %+v, %v", held, err)
			}
			if err := os.Remove(b.boxs); err != nil {
				t.Fatal(err)
			}
			writeFile(t, b.boxs, rotatedLogin) // AS CLAUDE CODE REFRESHES behind a file's link
			if _, err := b.drop(t); err != nil {
				t.Fatalf("DropLogin: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(b.Home(), "dot.json")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the login the box was given lies in its home still (%v)", err)
			}
			if got := readOr(t, b.shared); got != rotatedLogin {
				t.Errorf("the shared login = %q, want the run's refresh", got)
			}
		})
	}
}

// A FILE AT A LOGIN'S OLD PLACE IS TAKEN OUT ONLY WHERE IT IS STILL THE SEED: what
// somebody wrote there since is theirs.
//
// Mutation: take out whatever lies there.
func TestAFileAtALoginsOldPlaceIsLeftWhereItIsNotTheSeed(t *testing.T) {
	t.Parallel()
	for wrote, stays := range map[string]bool{firstLogin: false, otherLogin: true} {
		b := newLoginBox(t, newDirect(t), true)
		old := filepath.Join(b.Home(), "dot.json")
		if err := errors.Join(os.Rename(b.boxs, old), os.Symlink(old, b.boxs)); err != nil {
			t.Fatal(err)
		}
		if dropped, err := b.Sandbox.(loginHolder).HoldSeeded(t.Context(), b.files, testRules(b.files),
			wholeFiles(loginRel)); err != nil || dropped.keptOut != "" {
			t.Fatalf("HoldSeeded: %+v, %v", dropped, err)
		}
		if err := os.Remove(b.boxs); err != nil {
			t.Fatal(err)
		}
		writeFile(t, b.boxs, rotatedLogin)
		writeFile(t, old, wrote)
		if _, err := b.drop(t); err != nil {
			t.Fatalf("DropLogin: %v", err)
		}
		if _, err := os.Lstat(old); (err == nil) != stays {
			t.Errorf("the old place holds %q still: %v, want %v", wrote, err == nil, stays)
		}
	}
}

// refreshed launches, has the run refresh its login, and checks that after next the
// shared one is that refresh.
func (l *linkedLaunch) refreshed(t *testing.T, inPlace bool, next func(rig *coordRig, local *Local, box string)) {
	t.Helper()
	writeFile(t, l.shared, firstLogin)
	rig, local := newCoordRig(t), l.provider(t)
	l.over(t, rig, local)
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, l.spec(launchReq("t1"))); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	box := rig.get("t1").SandboxID
	home := l.home(t, local, box)
	if at := filepath.Join(home, l.at); inPlace {
		writeFile(t, at, rotatedLogin)
	} else {
		// THE DIRECTORY IS FOLLOWED, the file's own link replaced. A container's
		// absolute link leads nowhere on the host, so the directory is l.at's there.
		dir := filepath.Join(home, filepath.Dir(loginRel))
		if to, err := os.Readlink(dir); err == nil && to != "" {
			dir = filepath.Dir(at)
		}
		staged := filepath.Join(dir, "staged")
		writeFile(t, staged, rotatedLogin)
		if err := os.Rename(staged, filepath.Join(dir, filepath.Base(loginRel))); err != nil {
			t.Fatal(err)
		}
	}
	next(rig, local, box)
	if got := readOr(t, l.shared); got != rotatedLogin {
		t.Errorf("the shared login = %q, want the run's refresh", got)
	}
}

// logins is what every file under home holds that is one of the cases' logins.
func (l *linkedLaunch) logins(t *testing.T, home string) []string {
	t.Helper()
	var held []string
	if err := filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		if got := readOr(t, path); slices.Contains([]string{firstLogin, rotatedLogin, otherLogin}, got) {
			held = append(held, got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return held
}

// THE LOG NAMES A LOGIN PATH THAT WAS LEFT, AND WHY, once, and that the entry's login
// was not put in.
//
// Not parallel: it captures the process-wide logger. Mutations, each red: leave out the
// reason; say it again for the write-back.
func TestALoginKeptOutIsSaidWithItsReason(t *testing.T) {
	for name, why := range map[string]string{
		"the directory, out of the box":   "leads out of the box's home",
		"a path only the box has":         "leads out of the box's home",
		"a loop":                          "loop of links",
		"the engine's own directory":      "the engine's own directory",
		"a file in the directory's place": "no directory",
		"a pipe in the file's place":      "a named pipe",
		"a name too long":                 "name too long",
		"a name too long, out of the box": "name too long",
	} {
		t.Run(name, func(t *testing.T) {
			logs, l := captureLogs(t), newLinkedLaunch(t, Direct, linkedLogins[name])
			rig, local := newCoordRig(t), newDirect(t)
			l.over(t, rig, local)
			if _, err := rig.coordinator.Launch(t.Context(), rig.manager, l.spec(launchReq("t1"))); err != nil {
				t.Fatalf("Launch: %v", err)
			}
			for event, want := range map[string]int{"local_sandbox_credential_linked_out": 1, "local_sandbox_login_not_put_in": 1} {
				said := slices.DeleteFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
					return !strings.Contains(line, event)
				})
				if len(said) != want || !strings.Contains(said[0], loginRel) || !strings.Contains(said[0], why) {
					t.Errorf("%s says %q, want one line naming %s and %q", event, said, loginRel, why)
				}
			}
		})
	}
}

// A PLACE THAT IS MADE A LINK AFTER IT WAS WORKED OUT IS KEPT OUT, whichever open comes
// next: nothing is read, written or removed where the link leads, and the launch goes on.
//
// Mutation: open the login by its joined path, or take the refusal for the home's failure.
func TestALoginPlaceChangedSinceIsKeptOut(t *testing.T) {
	t.Parallel()
	const theirLogin = `{"token":"theirs"}`
	// change swaps the login's directory, or its file alone, for a link once the nth
	// place was worked out, none for 0, and answers how many were.
	change := func(t *testing.T, whole bool, nth int) int {
		t.Helper()
		local, count, outside := newDirect(t), 0, t.TempDir()
		b, theirs := newLoginBox(t, local, true), filepath.Join(outside, filepath.Base(loginRel))
		writeFile(t, theirs, theirLogin)
		local.loginStep = func(step string) {
			if step != loginPlaced {
				return
			}
			if count++; count != nth {
				return
			}
			at, to := b.boxs, theirs
			if whole {
				at, to = filepath.Dir(b.boxs), outside
			}
			if err := errors.Join(os.RemoveAll(at), os.Symlink(to, at)); err != nil {
				t.Error(err)
			}
		}
		box, err := local.Connect(t.Context(), b.ID())
		if err != nil {
			t.Fatal(err)
		}
		// ANOTHER ENTRY'S LOGIN, so the box's is taken out and one put in.
		next := anotherLogin(t)
		dropped, err := box.(loginHolder).HoldSeeded(t.Context(), next, testRules(next), wholeFiles(loginRel))
		if err != nil {
			t.Fatalf("HoldSeeded: %v", err)
		}
		if whole && nth > 0 && dropped.keptOut != loginRel {
			t.Errorf("the login is answered as kept out at %q, want %q", dropped.keptOut, loginRel)
		}
		if got := readOr(t, b.shared); got != firstLogin {
			t.Errorf("the shared login = %q, want it as it was", got)
		}
		if record, recordErr := seededLogins(b.layout); recordErr != nil || (dropped.keptOut != "") != (len(record) == 0) {
			t.Errorf("kept out at %q, and the box's record names %v (%v)", dropped.keptOut, record, recordErr)
		}
		if dropped.keptOut == "" {
			info, statErr := os.Lstat(b.boxs)
			if statErr != nil || !info.Mode().IsRegular() || readOr(t, b.boxs) != otherLogin {
				t.Errorf("the login is answered as put in, and the box holds %v (%v)", info, statErr)
			}
		}
		if names, readErr := os.ReadDir(outside); readErr != nil || len(names) != 1 || readOr(t, theirs) != theirLogin {
			t.Errorf("the directory beside the box holds %v (%v), want its login as it was", names, readErr)
		}
		return count
	}
	places := change(t, true, 0)
	if places < 4 {
		t.Fatalf("the premise: %d places were worked out, want one for each of the read, the write-back, the look and the write", places)
	}
	for name, whole := range map[string]bool{"the directory": true, "the file": false} {
		for nth := 1; nth <= places; nth++ {
			t.Run(name+", place "+strconv.Itoa(nth), func(t *testing.T) {
				t.Parallel()
				change(t, whole, nth)
			})
		}
	}
}

// A FILE OF SETTINGS MADE A LINK AS ITS LOGIN IS TAKEN OUT, between its read and its
// rewrite, IS LEFT: nothing is written where the link leads. Where setup steps just ran
// the launch goes on; a drop that is to leave no login in the home fails.
//
// Mutations, each red: take the refusal for the home's failure; pass over it always.
func TestAFileOfSettingsMadeALinkAsItsLoginIsTakenOut(t *testing.T) {
	t.Parallel()
	rules := map[string]harnessprofile.FileRule{loginRel: {LoginKeys: []string{"token"}}}
	for name, whole := range map[string]bool{"the directory": true, "the file": false} {
		for _, stepped := range []bool{true, false} {
			t.Run(name+", setup steps just ran "+strconv.FormatBool(stepped), func(t *testing.T) {
				t.Parallel()
				b, outside, reached := newLoginBox(t, newDirect(t), false), t.TempDir(), 0
				writeHome(t, b, loginRel, `{"theme":"dark","token":"first"}`)
				theirs := filepath.Join(outside, filepath.Base(loginRel))
				writeFile(t, theirs, otherLogin)
				layout := b.layout
				layout.loginStep = func(step string) {
					if step != loginLessened {
						return
					}
					reached++
					at, to := b.boxs, theirs
					if whole {
						at, to = filepath.Dir(b.boxs), outside
					}
					if err := errors.Join(os.RemoveAll(at), os.Symlink(to, at)); err != nil {
						t.Error(err)
					}
				}
				if _, err := dropLogin(t.Context(), layout, rules, stepped); (err == nil) != stepped {
					t.Errorf("the drop answers %v, want an error: %v", err, !stepped)
				}
				if reached != 1 {
					t.Fatalf("the premise: the file's settings were worked out %d times, want once", reached)
				}
				if names, err := os.ReadDir(outside); err != nil || len(names) != 1 || readOr(t, theirs) != otherLogin {
					t.Errorf("the directory beside the box holds %v (%v), want its login as it was", names, err)
				}
			})
		}
	}
}

// A LOGIN IS NOT REMOVED THROUGH A LINK that took its place on the way there: left
// where setup steps just ran, and an error where the home is to hold none.
//
// Mutations, each red: take the refusal for the home's failure; pass over it always.
func TestALoginIsNotRemovedThroughALink(t *testing.T) {
	t.Parallel()
	b := newLoginBox(t, newDirect(t), true)
	theirs := linkOut(t, filepath.Dir(b.boxs), filepath.Base(b.boxs))
	for _, stepped := range []bool{true, false} {
		if err := removeLoginFiles(b.layout, []string{loginRel}, stepped); (err == nil) != stepped {
			t.Errorf("removeLoginFiles, setup steps just ran %v: %v", stepped, err)
		}
	}
	if got := readOr(t, theirs); got != otherLogin {
		t.Errorf("what the link leads to = %q, want it as it was", got)
	}
}

// A LOGIN THE ENGINE MAY NOT READ IS KEPT OUT, and ends no launch: its file, or a
// directory a link leads through, shut by a setup step. Root reads both.
//
// Mutation: take the refusal for the home's failure.
func TestALoginTheEngineMayNotReadEndsNoLaunch(t *testing.T) {
	t.Parallel()
	for name, link := range map[string]linkedLogin{
		"its file": {at: loginRel, step: `chmod 000 ` + loginRel},
		"a directory on the way": {at: "shut/dot/.credentials.json",
			step: `mkdir shut && mv .claude shut/dot && ln -s shut/dot .claude && chmod 000 shut`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if os.Geteuid() != 0 {
				link.at = ""
			}
			l, rig, local := newLinkedLaunch(t, Direct, link), newCoordRig(t), newDirect(t)
			l.over(t, rig, local)
			_, err := rig.coordinator.Launch(t.Context(), rig.manager, l.spec(launchReq("t1")))
			t.Cleanup(func() {
				if box := rig.get("t1").SandboxID; box != "" {
					_ = setDirMode(filepath.Join(l.home(t, local, box), "shut"), 0o700)
				}
			})
			if err != nil {
				t.Fatalf("Launch: %v", err)
			}
			l.holds(t, rig, local, "t1")
		})
	}
}

// A LOGIN'S PLACE IS WHERE A HOME FILE'S LINKS LEAD ([HomeFiles]), over the whole table:
// the two are worked out apart, one on the host and one in the box, and the launch uses
// both on one file ([Coordinator.settleAddresses]).
//
// Mutation: resolve a relative link from the home rather than from where it lies.
func TestALoginsPlaceIsWhereItsHomeFileLies(t *testing.T) {
	t.Parallel()
	links := map[string]string{"the longest chain followed": chainOf(linkHops()), "one link more": chainOf(linkHops() + 1),
		"a way up from what is not there": `rm -r .claude; ln -s nothing/../dot .claude`,
		"a target with a newline":         "rm -r .claude; ln -s 'a\nb' .claude"}
	for name, link := range linkedLogins {
		links[name] = link.step
	}
	for name, step := range links {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, outside := newLoginBox(t, newDirect(t), true), t.TempDir()
			writeFile(t, filepath.Join(outside, ".credentials.json"), otherLogin)
			res, err := b.Exec(t.Context(), `SEEN="$HOME" OUT=`+shellword.Quote(outside)+`; cd "$HOME" && { `+step+"\n}", ExecOptions{})
			if err != nil || res.ExitCode != 0 {
				t.Fatalf("the step: %v, %+v", err, res)
			}
			home, err := b.layout.openHome()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = home.Close() }()
			at, placeErr := b.layout.loginPlace(home, loginRel)
			var unplaced *unplacedLoginError
			if placeErr != nil && !errors.As(placeErr, &unplaced) {
				t.Fatalf("loginPlace: %v", placeErr)
			}
			files, err := NewHomeFiles(b.Sandbox, metaName)
			if err != nil {
				t.Fatal(err)
			}
			target, homeErr := files.resolve(t.Context(), loginRel, loginRel, fs.ErrInvalid, true)
			inHome := homeErr == nil && !target.beyond
			if _, readErr := files.ReadFile(t.Context(), loginRel); inHome && placeErr != nil && readErr != nil {
				return // A FILE ON THE WAY: neither opens it
			}
			if inHome != (placeErr == nil) || inHome && target.at != at {
				t.Errorf("the login lies at %q (%v), its home file at %q, beyond the home %v (%v)", at, placeErr,
					target.at, target.beyond, homeErr)
			}
		})
	}
}

// chainOf is a step that has the harness's directory lead through n links.
func chainOf(n int) string {
	return `mv .claude c0; i=0; while [ $i -lt ` + strconv.Itoa(n-1) + ` ]; do ln -s c$i c$((i+1)); i=$((i+1)); done; ln -s c$i .claude`
}

// THE OTHER HARNESSES' LOGINS GO THE SAME WAY: a login of one file, and a key in a file
// of settings, each behind a link the harness's step makes. The key's file keeps its
// settings through a change of login, and an address in it goes where the link leads.
//
// Mutation: place Claude Code's login alone.
func TestAnotherHarnesssLinkedLogin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ harness, rel, login string }{
		{"codex", ".codex/auth.json", `{"tokens":{"access_token":"a","refresh_token":"r","id_token":"i"}}`},
		{"hermes", envRel, "OPENAI_API_KEY=entrys\n"},
	} {
		profile, ok := harnessprofile.Builtin(tc.harness)
		if !ok {
			t.Fatalf("no %s profile", tc.harness)
		}
		dir := filepath.Dir(tc.rel)
		for name, link := range map[string]struct {
			step string
			in   bool
		}{
			"in the home":     {`[ -L ` + dir + ` ] || { mv ` + dir + ` dot && ln -s "$HOME/dot" ` + dir + `; }`, true},
			"out of the box":  {`rm -r ` + dir + `; ln -s /srv/of-the-box ` + dir, false},
			"a loop":          {`rm -r ` + dir + `; ln -s ` + filepath.Base(dir) + ` ` + dir, false},
			"the file a loop": {`ln -sf ` + filepath.Base(tc.rel) + ` ` + tc.rel, false},
		} {
			t.Run(tc.harness+", "+name, func(t *testing.T) {
				t.Parallel()
				shared := filepath.Join(t.TempDir(), filepath.Base(tc.rel))
				writeFile(t, shared, tc.login)
				rules := map[string]harnessprofile.FileRule{tc.rel: profile.FileRule(filepath.Base(tc.rel))}
				local, rig := newDirect(t), newCoordRig(t)
				(&linkedLaunch{cell: Direct}).over(t, rig, local)
				req := launchReq("t1")
				req.Spec.Placement, req.Spec.CredentialFiles = Direct, map[string]string{tc.rel: shared}
				req.Spec.CredentialRules, req.Spec.LoginPaths = rules, rules
				req.Given = gives(Given{SignInID: linkedSignIn, EntryVars: []string{"OPENAI_API_KEY"},
					Setup: []SetupStep{{Name: "step", EveryBox: true, Commands: []string{`cd "$HOME" && ` + link.step}}}})
				if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); err != nil {
					t.Fatalf("Launch: %v", err)
				}
				run, signIn := rig.get("t1"), NoSignIn
				if link.in {
					signIn = linkedSignIn
				}
				if run.Launch.SignInID != signIn {
					t.Errorf("the job is on record as signed in as %q, want %q", run.Launch.SignInID, signIn)
				}
				if got := rig.runner.Started()[0].SeededLogin; got != link.in {
					t.Errorf("the run is told it signs in by its entry's login: %v, want %v", got, link.in)
				}
				layout, err := local.layout(run.SandboxID)
				if err != nil {
					t.Fatal(err)
				}
				if link.in {
					if got := readOr(t, filepath.Join(layout.home(), "dot", filepath.Base(tc.rel))); got != tc.login {
						t.Errorf("the box holds %q where the link leads, want the entry's login", got)
					}
				}
			})
		}
	}
}

// VOLUMES THAT CANNOT BE ASKED END NO LAUNCH: it is said, and the login is judged as in
// a box with none.
//
// Not parallel: it captures the process-wide logger. Mutation: fail the box's making.
func TestVolumesTheRuntimeDoesNotNameEndNoLaunch(t *testing.T) {
	logs, l := captureLogs(t), newLinkedLaunch(t, Container, linkedLogins["no link"])
	rig, local := newCoordRig(t), containerLocal(t) // whose runtime answers an inspect with nothing
	l.over(t, rig, local)
	req := l.spec(launchReq("t1"))
	req.Given = gives(Given{SignInID: linkedSignIn})
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	l.holds(t, rig, local, "t1")
	if !strings.Contains(logs.String(), "local_sandbox_volumes_unread") {
		t.Errorf("nothing says the volumes are not known: %q", logs.String())
	}
}

// WHAT IS MOUNTED BELOW THE HOME IS EVERY MOUNT THE RUNTIME NAMES THERE, the home itself
// and what lies beside it left out.
func TestTheVolumesOfAContainerAreThoseBelowItsHome(t *testing.T) {
	t.Parallel()
	local := steppedContainer(t, "a/b/", ".claude", "../users", "../../srv", "tmpfs:in/memory", "tmpfs:../tmp")
	got, err := local.volumesBelowHome(t.Context(), "box")
	if want := []string{".claude", "a/b", "in/memory"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("the volumes are %q (%v), want %q", got, err, want)
	}
}

// A CONTAINER MADE AGAIN IS ASKED AGAIN, since what it is made from may mount others than
// its last one had.
//
// Mutation: ask as the box is made alone.
func TestAContainerMadeAgainIsAskedForItsVolumes(t *testing.T) {
	t.Parallel()
	local := steppedContainer(t)
	b := newLoginBox(t, local, true)
	home, err := b.layout.openHome()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = home.Close() }()
	if at, placeErr := b.layout.loginPlace(home, loginRel); placeErr != nil || at != loginRel {
		t.Fatalf("the premise: the login lies at %q (%v), want %q", at, placeErr, loginRel)
	}
	local.cli.path = steppedRuntime(t, local.root, ".claude")
	outcome, err := local.restart(t.Context(), &containerBox{layout: b.layout, cli: local.cli,
		container: local.containerName(b.ID())}, "img")
	if err != nil || outcome != executorkeep.BoxRecreated {
		t.Fatalf("restart = %q, %v", outcome, err)
	}
	var unplaced *unplacedLoginError
	if at, placeErr := b.layout.loginPlace(home, loginRel); !errors.As(placeErr, &unplaced) {
		t.Errorf("the login lies at %q (%v), want it in no place of the home's", at, placeErr)
	}
}
