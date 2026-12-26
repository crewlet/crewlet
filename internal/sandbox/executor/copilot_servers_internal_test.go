package executor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/programtest"
)

// copilotServersRig is a run's trusted start checkout, app, beside the config.json
// that trusts it, and the probe of the extension that holds its servers. Its note
// helper trusts app where its .mcp.json reads as in the file good, or neither is
// there, and where it does not and the file kept is, says that another's entry does.
type copilotServersRig struct {
	*copilotProbe
	dir, app, config string
	reloads          int
	logs             []string
}

// copilotServersConfig is a config.json listing entries, in a layout and beside a
// login no program of ours writes.
func copilotServersConfig(entries ...string) string {
	return "// kept by hand\n{ \"copilotTokens\" : {\"h\": \"t<&> \\\"trustedFolders\\\": []\"},\n  \"trusted_folders\": [\"" +
		strings.Join(entries, "\",\n    \"") + "\"], \"last\":[1] }\n"
}

const copilotServersElse = "/srv/mine"

// newCopilotServers is that rig, app holding files, its mark naming app and the
// entries own of it. first, where not "", is what its helper does before it judges.
func newCopilotServers(t *testing.T, files map[string]string, own bool, first string, env ...string) *copilotServersRig {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &copilotServersRig{dir: dir, app: filepath.Join(dir, "app"), config: filepath.Join(dir, "home", "config.json")}
	for _, d := range []string{r.app, filepath.Dir(r.config)} {
		if err = os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	mark := []string{r.app}
	if own {
		mark = append(mark, r.app)
	}
	raw, err := json.Marshal(mark)
	if err != nil {
		t.Fatal(err)
	}
	r.write(t, "trusted", string(raw))
	r.write(t, "home/config.json", copilotServersConfig(r.app, copilotServersElse))
	for name, body := range files {
		r.write(t, "app/"+name, body)
		if name == ".mcp.json" {
			r.write(t, "good", body)
		}
	}
	helper := filepath.Join(dir, "helper")
	if first != "none" {
		if err = programtest.WriteFile(helper, []byte(`#!/bin/sh
cd '`+dir+`' && [ "$*" = "-adapter copilot-held -config launch.json" ] || exit 1
waits() { echo $$ > asked.new && mv asked.new asked; while [ ! -e "go.$$" ]; do sleep 0.01; done; }
if [ -e gate ]; then waits; fi
`+first+`
if [ -e good ]; then cmp -s good app/.mcp.json; else [ ! -e app/.mcp.json ]; fi || { [ ! -e kept ] || echo kept; exit 0; }
if [ -e late ]; then waits; fi
echo trusted
`), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r.copilotProbe = startCopilotProbe(t, copilotExtensionSettings{Cap: 9, Helper: helper, Servers: &copilotServersHeld{
		File: r.config, Mark: filepath.Join(dir, "trusted"), Launch: "launch.json"}}, env...)
	r.expect("joined")
	r.expectArmed()
	return r
}

// write puts body at name under the rig's directory as git does a file: a new one
// in the old one's place.
func (r *copilotServersRig) write(t *testing.T, name, body string) {
	t.Helper()
	at := filepath.Join(r.dir, name)
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at+".new", []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(at+".new", at); err != nil {
		t.Fatal(err)
	}
}

// until waits for config.json to list app, as at the start or put back after the
// others, or not to, with nothing else of it changed, and no hook of the extension
// called.
func (r *copilotServersRig) until(t *testing.T, listed bool, when string) {
	t.Helper()
	want := copilotServersConfig(r.app, copilotServersElse)
	other := strings.Replace(want, `["`+r.app+"\",\n    \""+copilotServersElse+`"]`, `["`+copilotServersElse+`","`+r.app+`"]`, 1)
	if !listed {
		want = strings.Replace(other, `,"`+r.app+`"]`, `]`, 1)
		other = want
	}
	giveUp := time.After(8 * time.Second) //fixedwait:liveness
	for got := ""; ; {
		if raw, err := os.ReadFile(r.config); err == nil {
			got = string(raw)
		}
		if got == want || got == other {
			return
		}
		select {
		case <-giveUp:
			t.Fatalf("%s config.json reads\n%s\nwant\n%s", when, got, want)
		case <-time.After(10 * time.Millisecond): //fixedwait:liveness
		}
	}
}

// call calls the hook name, for the sub-agent agent where not "", and is what the
// extension adds to the tool's result; it counts the reloads asked for meanwhile.
func (r *copilotServersRig) call(name, agent string) string {
	r.t.Helper()
	input := map[string]any{"toolResult": map[string]any{"textResultForLlm": "RESULT"}}
	if agent != "" {
		input["agentId"] = agent
	}
	r.hook(name, input)
	for {
		select {
		case got, ok := <-r.reports:
			switch {
			case ok && got.Op == "reload":
				r.reloads++
				continue
			case ok && got.Op == "log":
				r.logs = append(r.logs, got.Message)
				continue
			case !ok || got.Op != "hooked":
				r.t.Fatalf("the probe reported %+v (open %t), want its hook answered", got, ok)
			}
			result, _ := got.Output["modifiedResult"].(map[string]any)
			text, _ := result["textResultForLlm"].(string)
			return strings.TrimPrefix(text, "RESULT\n\n")
		case <-time.After(15 * time.Second): //fixedwait:liveness
			r.t.Fatalf("waited 15s for %s", name)
		}
	}
}

// toldNext is what the main agent is told at the first of its next tool calls that
// tells it anything.
func (r *copilotServersRig) toldNext() string {
	r.t.Helper()
	giveUp := time.After(8 * time.Second) //fixedwait:liveness
	for {
		if got := r.call("onPostToolUse", ""); got != "" {
			return got
		}
		select {
		case <-giveUp:
			r.t.Fatal("the agent is told nothing")
		case <-time.After(10 * time.Millisecond): //fixedwait:liveness
		}
	}
}

// told holds what the main agent is told next to want.
func (r *copilotServersRig) told(want string) {
	r.t.Helper()
	if got := r.toldNext(); !strings.Contains(got, want) {
		r.t.Fatalf("the agent is told %q, want %q", got, want)
	}
}

// mode sets config.json's mode.
func (r *copilotServersRig) mode(t *testing.T, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(r.config, mode); err != nil {
		t.Fatal(err)
	}
}

// warned is how many lines the extension logged so far that hold said.
func (r *copilotServersRig) warned(said string) int {
	n := 0
	for _, line := range r.logs {
		if strings.Contains(line, said) {
			n++
		}
	}
	return n
}

const (
	copilotServersHeldBack = "are held back"
	copilotServersAreBack  = "its MCP servers are back"
	copilotServersAreLoose = "could not be held back"
)

// A SERVER FILE THAT CHANGES TAKES THE CHECKOUT'S TRUST WITH IT AT ONCE, whatever
// becomes of the note helper: one that is missing, fails, answers anything but its
// one word or never answers. Every other byte of config.json stays, somebody
// else's entry among them, and the main agent is told once, a sub-agent not.
//
// Mutations, each red: ask the helper before the entry goes; take an answer with a
// failed exit, or any other word, for a yes; look only at the hooks; tell it at
// every call, or a sub-agent.
func TestACopilotRunsServersLoseTheirTrustAsTheirFileChanges(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]string{"a no": "", "missing": "none", "fails": "echo trusted; exit 3",
		"another word": "echo trusted-not; exit 0", "hangs": "exec sleep 20"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCopilotServers(t, map[string]string{".mcp.json": "main"}, true, first)
			r.write(t, "app/.mcp.json", "branch")
			r.until(t, false, "after the change")
			if name == "hangs" {
				return
			}
			if got := r.call("onPostToolUse", "sub-1"); got != "" {
				t.Errorf("a sub-agent is told %q", got)
			}
			r.told(copilotServersHeldBack)
			if got := r.call("onPostToolUse", ""); got != "" {
				t.Errorf("the agent is told again: %q", got)
			}
			r.until(t, false, "after the look at a tool's end")
		})
	}
}

// THE TRUST COMES BACK WITH THE CHECKOUT, every time: git puts another file in the
// server file's place at each switch, so what was watched is gone. Copilot is asked
// to reload only where it stopped the servers meanwhile.
//
// Mutations, each red: watch the file rather than its directory; never ask the
// helper again; never reload, or at every return.
func TestACopilotRunsServersComeBackWithTheirCheckout(t *testing.T) {
	t.Parallel()
	r := newCopilotServers(t, map[string]string{".mcp.json": "main", ".github/mcp.json": "g"}, true, "")
	for i, stopped := range []bool{false, true, false} {
		r.write(t, "app/.mcp.json", "branch")
		r.until(t, false, "after a switch")
		r.told(copilotServersHeldBack)
		if stopped {
			r.event("session.mcp_server_removed", "", map[string]any{"serverName": "main"})
		}
		before := r.reloads
		r.write(t, "app/.mcp.json", "main")
		r.told(copilotServersAreBack)
		r.until(t, true, "after the switch back")
		if want := map[bool]int{true: 1}[stopped]; r.reloads-before != want {
			t.Errorf("switch %d: Copilot is asked to reload %d times, want %d", i, r.reloads-before, want)
		}
	}
}

// asking is the note helper that waits for [copilotServersRig.answer], "" for none: before
// it judges where the file gate is, and with its yes where late is.
func (r *copilotServersRig) asking() string {
	raw, err := os.ReadFile(filepath.Join(r.dir, "asked"))
	pid := strings.TrimSpace(string(raw))
	if _, gone := os.Stat(filepath.Join(r.dir, "go."+pid)); err != nil || gone == nil {
		return ""
	}
	return pid
}

// answer lets the helper asking go on.
func (r *copilotServersRig) answer(t *testing.T, asking string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, "go."+asking), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TOOL CALLS FASTER THAN THE HELPER DON'T KEEP THE SERVERS FROM COMING BACK: here one
// falls into every verdict that is taken.
//
// Mutation: take the verdict once more for a call that came during it.
func TestACopilotRunsServersComeBackUnderCallsFasterThanTheHelper(t *testing.T) {
	t.Parallel()
	r := newCopilotServers(t, map[string]string{".mcp.json": "main"}, true, "")
	r.write(t, "app/.mcp.json", "branch")
	r.told(copilotServersHeldBack)
	r.write(t, "gate", "")
	r.write(t, "app/.mcp.json", "main")
	giveUp := time.After(12 * time.Second) //fixedwait:liveness
	for verdicts := 0; ; {
		asking := r.asking()
		if strings.Contains(r.call("onPostToolUse", ""), copilotServersAreBack) {
			break
		}
		if asking != "" {
			r.answer(t, asking)
			verdicts++
		}
		// The change's own, the one it is taken again for, and the settled one, and as many.
		if verdicts > 6 {
			t.Fatalf("%d verdicts on files at rest, and the agent is not told its servers are back", verdicts)
		}
		select {
		case <-giveUp:
			t.Fatalf("the agent is never told its servers are back, after %d verdicts", verdicts)
		case <-time.After(10 * time.Millisecond): //fixedwait:liveness
		}
	}
	r.until(t, true, "after the switch back")
}

// A YES TO FILES THAT CHANGED BEFORE IT CAME IS NONE: the verdict is taken again, and
// the entry is not listed for a moment, whether or not a watch heard of the change.
//
// Mutations, each red: take none again; put the entry back without a last look.
func TestACopilotRunsServersStayOutUnderAYesToWhatStoodBefore(t *testing.T) {
	t.Parallel()
	for name, env := range map[string][]string{"watched": nil, "unwatched": {copilotServersDeaf}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCopilotServers(t, map[string]string{".mcp.json": "main"}, true, "", env...)
			r.write(t, "app/.mcp.json", "branch")
			r.told(copilotServersHeldBack)
			// HELD OPEN, or a file put in its place could be given its inode.
			before, err := os.Open(r.config)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = before.Close() }()
			r.write(t, "late", "")
			r.write(t, "app/.mcp.json", "main")
			giveUp := time.After(12 * time.Second) //fixedwait:liveness
			for old := ""; ; {
				asking := r.asking()
				if asking != "" && old != "" { // the verdict taken again
					break
				}
				if asking != "" {
					// ITS YES IS OUT, AND NOT TAKEN UP: it was judged, and waits to be let go.
					old = asking
					r.write(t, "app/.mcp.json", "branch")
					r.write(t, "gate", "")
					r.answer(t, old)
				}
				if old == "" {
					if got := r.call("onPostToolUse", ""); got != "" {
						t.Fatalf("the agent is told %q", got)
					}
				}
				select {
				case <-giveUp:
					t.Fatal("the verdict is not taken again")
				case <-time.After(10 * time.Millisecond): //fixedwait:liveness
				}
			}
			was, err := before.Stat()
			if err != nil {
				t.Fatal(err)
			}
			if now, serr := os.Stat(r.config); serr != nil || !os.SameFile(was, now) {
				t.Errorf("config.json was written meanwhile (%v)", serr)
			}
			r.until(t, false, "after the change under the verdict")
		})
	}
}

// FILES THAT KEEP CHANGING HOLD A TOOL CALL FOR THE HELPER'S BOUND, not for as long as
// they do, and the entry is out as it goes on.
//
// Mutations, each red: wait for the verdict however long it is taken again; leave the
// entry in past the bound.
func TestACopilotRunsToolCallOutlivesFilesThatKeepChanging(t *testing.T) {
	t.Parallel()
	hung := newCopilotServers(t, map[string]string{".mcp.json": "main"}, true, "exec sleep 20", copilotServersHasty)
	if got := hung.call("onPostToolUse", ""); got != "" {
		t.Errorf("the call waited for its helper's end, which told the agent %q", got)
	}
	hung.until(t, false, "after a call its helper did not answer")
	r := newCopilotServers(t, map[string]string{".mcp.json": "main"}, true, "", copilotServersHasty)
	over, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		for i := 0; ; i++ {
			body := []byte("branch " + strconv.Itoa(i))
			if err := os.WriteFile(filepath.Join(r.app, ".mcp.json"), body, 0o600); err != nil {
				t.Error(err)
				return
			}
			select {
			case <-over:
				return
			case <-time.After(time.Millisecond): //fixedwait:liveness
			}
		}
	}()
	r.until(t, false, "as the files change")
	said := r.call("onPostToolUse", "") // fails the test where it never ends
	r.until(t, false, "after the call")
	close(over)
	<-ended
	if said == "" { // else a verdict fell between two of the changes
		said = r.toldNext()
	}
	if !strings.Contains(said, copilotServersHeldBack) {
		t.Errorf("the agent is told %q, want %q", said, copilotServersHeldBack)
	}
}

// copilotServersHasty is an environment whose timers run fifty times as fast.
const copilotServersHasty = "NODE_OPTIONS=--import=data:text/javascript,const%20real=globalThis.setTimeout;" +
	"globalThis.setTimeout=(f,ms,...rest)=>real(f,ms/50,...rest)"

// A COPILOT THAT CANNOT BE ASKED TO RELOAD ENDS NO HOLD: the agent is told that what
// stopped stays off, and the next change takes the entry out as before.
//
// Mutations, each red: call it unguarded; say that the servers are back.
func TestACopilotRunHoldsItsServersWithoutAReload(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"none", "fails"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			r := newCopilotServers(t, map[string]string{".mcp.json": "main"}, true, "", "PROBE_RELOAD="+how)
			for range 2 {
				r.write(t, "app/.mcp.json", "branch")
				r.until(t, false, "after a switch")
				r.told(copilotServersHeldBack)
				r.event("session.mcp_server_removed", "", map[string]any{"serverName": "main"})
				r.call("onPostToolUse", "") // the event is heard
				r.write(t, "app/.mcp.json", "main")
				r.told("could not be asked to load")
				r.until(t, true, "after the switch back")
			}
			if said := r.warned("did not reload"); said != 1 {
				t.Errorf("the reload that failed is logged %d times, want once", said)
			}
		})
	}
}

// WHAT COULD NOT BE HELD BACK IS TOLD SO, with why: a config.json that takes no write, a
// list the entry could not be edited out of, and another's entry that trusts the checkout
// too. Once it can be, the agent is told that instead.
//
// Mutations, each red: say it is held back whatever became of the entry; edit the list
// unread; keep the word after a removal that worked; take the helper's kept for a no.
func TestACopilotRunSaysWhereItsServersAreNotHeldBack(t *testing.T) {
	t.Parallel()
	const login = "tok-placeholder"
	for name, tc := range map[string]struct {
		loosen func(t *testing.T, r *copilotServersRig)
		mend   func(t *testing.T, r *copilotServersRig)
		why    string
	}{
		"read-only": {func(t *testing.T, r *copilotServersRig) { r.mode(t, 0o400) },
			func(t *testing.T, r *copilotServersRig) { r.mode(t, 0o600) }, "read-only"},
		"a list of another shape": {func(t *testing.T, r *copilotServersRig) {
			r.write(t, "home/config.json", `{"login":"`+login+`","trustedFolders":["`+r.app+`",{"x":1}]}`)
		}, func(t *testing.T, r *copilotServersRig) {
			r.write(t, "home/config.json", copilotServersConfig(r.app, copilotServersElse))
		},
			"could not be edited"},
		"no JSON": {func(t *testing.T, r *copilotServersRig) {
			r.write(t, "home/config.json", login+`{"trustedFolders":["`+r.app+`"]}`)
		}, func(t *testing.T, r *copilotServersRig) {
			r.write(t, "home/config.json", copilotServersConfig(r.app, copilotServersElse))
		},
			"no JSON object"},
		"another's entry": {func(t *testing.T, r *copilotServersRig) { r.write(t, "kept", "") },
			func(t *testing.T, r *copilotServersRig) {
				if err := os.Remove(filepath.Join(r.dir, "kept")); err != nil {
					t.Fatal(err)
				}
			}, "Another entry"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCopilotServers(t, map[string]string{".mcp.json": "main"}, true, "")
			r.call("onPostToolUse", "") // the start's own verdict is in
			tc.loosen(t, r)
			r.write(t, "app/.mcp.json", "branch")
			got := r.toldNext()
			if !strings.Contains(got, copilotServersAreLoose) || !strings.Contains(got, tc.why) || strings.Contains(got, login) {
				t.Errorf("the agent is told %q, want %q and %q in it", got, copilotServersAreLoose, tc.why)
			}
			if got = r.call("onPostToolUse", ""); got != "" {
				t.Errorf("the agent is told again: %q", got)
			}
			tc.mend(t, r)
			r.told(copilotServersHeldBack)
			r.until(t, false, "once it can be taken out")
		})
	}
}

// AN ENTRY WHOSE LIST IS GONE STAYS OUT, and the agent is told so rather than that its
// servers are back.
//
// Mutation: say they are back.
func TestACopilotRunGivesNoNewListItsEntry(t *testing.T) {
	t.Parallel()
	r := newCopilotServers(t, map[string]string{".mcp.json": "main"}, true, "")
	r.write(t, "app/.mcp.json", "branch")
	r.told(copilotServersHeldBack)
	const bare = `{"last":[1],"inner":{"other":["x"]}}`
	r.write(t, "home/config.json", bare)
	r.write(t, "app/.mcp.json", "main")
	r.told("so its MCP servers stay off: it lists no trusted folders any more")
	if raw, err := os.ReadFile(r.config); err != nil || string(raw) != bare {
		t.Errorf("config.json reads %s (%v), want it as it was", raw, err)
	}
	r.write(t, "home/config.json", copilotServersConfig(copilotServersElse))
	r.told(copilotServersAreBack)
}

// A SERVER FILE IS SEEN WHEREVER IT COMES FROM: one that was not there at the
// start, nor its directory, and one changed where a link of the checkout leads.
//
// Mutation: watch only the directories there at the start, or none a link leads to.
func TestACopilotRunsServerFilesAreSeenWhereTheyAppear(t *testing.T) {
	t.Parallel()
	t.Run("none at the start", func(t *testing.T) {
		t.Parallel()
		r := newCopilotServers(t, map[string]string{"AGENTS.md": "a"}, true, `[ ! -e app/.github/mcp.json ] || exit 0`)
		r.call("onPostToolUse", "") // the start's own verdict is in
		r.write(t, "app/.github/mcp.json", "branch")
		r.until(t, false, "after a server file came")
		if err := os.RemoveAll(filepath.Join(r.app, ".github")); err != nil {
			t.Fatal(err)
		}
		r.until(t, true, "after it went")
		r.write(t, "app/.github/mcp.json", "branch")
		r.until(t, false, "after it came again")
	})
	t.Run("a link", func(t *testing.T) {
		t.Parallel()
		r := newCopilotServers(t, map[string]string{"cfg/servers.json": "main"}, true, "")
		if err := os.Symlink("cfg/servers.json", filepath.Join(r.app, ".mcp.json")); err != nil {
			t.Fatal(err)
		}
		r.told(copilotServersHeldBack)
		r.write(t, "good", "main")
		r.told(copilotServersAreBack)
		r.write(t, "app/cfg/servers.json", "branch")
		r.until(t, false, "after the file a link leads to changed")
	})
}

// AN ENTRY ANOTHER RUN PUTS BACK in a config.json two boxes share, while this run's
// checkout is held, goes at the main agent's next rest, each time: the one ask that
// follows a change by itself could take out the first alone.
//
// Mutation: ask only as a change lands, and the second stays.
func TestACopilotRunTakesTheTrustOutAgainWhereAnotherRunPutItBack(t *testing.T) {
	t.Parallel()
	r := newCopilotServers(t, map[string]string{".mcp.json": "main"}, true, "")
	r.write(t, "app/.mcp.json", "branch")
	r.told(copilotServersHeldBack)
	r.until(t, false, "after the change")
	for range 2 {
		r.write(t, "home/config.json", copilotServersConfig(r.app, copilotServersElse))
		r.call("onSessionEnd", "")
		r.until(t, false, "after the rest")
	}
}

// SOMEBODY'S OWN ENTRY IS NEVER TAKEN OUT: where the start found no entry of the
// engine's, a change is the person's answer still.
//
// Mutation: take out the checkout's entry whoever wrote it.
func TestACopilotRunLeavesAPersonsOwnTrustAlone(t *testing.T) {
	t.Parallel()
	r := newCopilotServers(t, map[string]string{".mcp.json": "main"}, false, "")
	r.write(t, "app/.mcp.json", "branch")
	for _, hook := range []string{"onPostToolUse", "onSessionEnd"} {
		if got := r.call(hook, ""); got != "" {
			t.Errorf("the agent is told %q", got)
		}
	}
	r.until(t, true, "after the change")
}

// WHERE NO WATCH CAN BE SET THE TRUST IS OUT FOR THE WHOLE OF EVERY REST, in which
// Copilot alone would hear a sub-agent's change, and back as the agent goes on.
//
// Nor is the helper asked then, whose yes could not count and would hold up the next.
//
// Mutations, each red: rest with the trust in; ask at rest.
func TestACopilotRunThatCannotWatchRestsUntrusted(t *testing.T) {
	t.Parallel()
	r := newCopilotServers(t, map[string]string{".mcp.json": "main"}, true, "", copilotServersDeaf)
	for range 2 {
		if got := r.call("onPostToolUse", ""); got != "" {
			t.Errorf("the agent is told %q", got)
		}
		r.until(t, true, "at work")
		r.call("onSessionEnd", "")
		r.until(t, false, "at rest")
		r.write(t, "gate", "")
		r.call("onPostToolUse", "sub-1")
		if r.asking() != "" {
			t.Fatal("the helper is asked at rest")
		}
		if err := os.Remove(filepath.Join(r.dir, "gate")); err != nil {
			t.Fatal(err)
		}
		r.until(t, false, "after a sub-agent's tool at rest")
		r.event("assistant.turn_start", "", nil)
		r.until(t, true, "as the agent goes on")
	}
}

// copilotServersDeaf is an environment in which no directory can be watched.
const copilotServersDeaf = "NODE_OPTIONS=--import=data:text/javascript,import%20fs%20from%20%22node:fs%22;" +
	"import%20{syncBuiltinESMExports}%20from%20%22node:module%22;" +
	"fs.watch=()=>{throw%20new%20Error(%22no%20watch%22)};syncBuiltinESMExports()"

// NOR DOES A VERDICT STILL BEING TAKEN AS THE AGENT RESTS LEAVE IT IN, though it is a yes.
//
// Mutation: go by the verdict alone.
func TestACopilotRunThatCannotWatchRestsUntrustedUnderALateYes(t *testing.T) {
	t.Parallel()
	r := newCopilotServers(t, map[string]string{".mcp.json": "main"}, true, "", copilotServersDeaf)
	r.write(t, "app/.mcp.json", "branch")
	r.told(copilotServersHeldBack)
	r.write(t, "gate", "")
	r.write(t, "app/.mcp.json", "main")
	giveUp := time.After(12 * time.Second) //fixedwait:liveness
	for rested := false; ; {
		if asking := r.asking(); asking != "" {
			if !rested {
				r.call("onSessionEnd", "")
				rested = true
			}
			r.answer(t, asking)
		}
		if strings.Contains(r.call("onPostToolUse", ""), copilotServersAreBack) {
			if !rested {
				t.Fatal("the verdict came before the rest")
			}
			break
		}
		select {
		case <-giveUp:
			t.Fatal("the verdict never came")
		case <-time.After(10 * time.Millisecond): //fixedwait:liveness
		}
	}
	r.until(t, false, "after a yes that came at rest")
	if err := os.Remove(filepath.Join(r.dir, "gate")); err != nil {
		t.Fatal(err)
	}
	r.event("assistant.turn_start", "", nil)
	r.until(t, true, "as the agent goes on")
}
