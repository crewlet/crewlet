package executor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/programtest"
)

// copilotServersRig is a run's trusted start checkout, app, beside the config.json
// that trusts it, and the probe of the extension that holds its servers. Its note
// helper trusts app where its .mcp.json reads as in the file good, or neither is
// there, and then writes config.json as a start does.
type copilotServersRig struct {
	*copilotProbe
	dir, app, config string
	reloads          int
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
	r.write(t, "whole.json", copilotServersConfig(r.app, copilotServersElse))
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
if [ -e good ]; then cmp -s good app/.mcp.json; else [ ! -e app/.mcp.json ]; fi || exit 0
cp whole.json home/next && mv home/next home/config.json || exit 1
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

// until waits for config.json to list app, or not to, with nothing else of it
// changed, and no hook of the extension called.
func (r *copilotServersRig) until(t *testing.T, listed bool, when string) {
	t.Helper()
	want := copilotServersConfig(r.app, copilotServersElse)
	if !listed {
		want = strings.Replace(want, `["`+r.app+"\",\n    \""+copilotServersElse+`"]`, `["`+copilotServersElse+`"]`, 1)
	}
	giveUp := time.After(8 * time.Second) //fixedwait:liveness
	for got := ""; ; {
		if raw, err := os.ReadFile(r.config); err == nil {
			got = string(raw)
		}
		if got == want {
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

// told is what the main agent is told at one of its next tool calls, waited for.
func (r *copilotServersRig) told(want string) {
	r.t.Helper()
	giveUp := time.After(8 * time.Second) //fixedwait:liveness
	for {
		if got := r.call("onPostToolUse", ""); strings.Contains(got, want) {
			return
		} else if got != "" {
			r.t.Fatalf("the agent is told %q, want %q", got, want)
		}
		select {
		case <-giveUp:
			r.t.Fatalf("the agent is never told %q", want)
		case <-time.After(10 * time.Millisecond): //fixedwait:liveness
		}
	}
}

const (
	copilotServersHeldBack = "are held back"
	copilotServersAreBack  = "its MCP servers are back"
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

// A YES TO FILES THAT CHANGED BEFORE IT CAME IS NONE: the verdict is taken again.
//
// Mutation: take none again.
func TestACopilotRunsServersStayOutUnderAYesToWhatStoodBefore(t *testing.T) {
	t.Parallel()
	r := newCopilotServers(t, map[string]string{".mcp.json": "main"}, true, "")
	r.write(t, "app/.mcp.json", "branch")
	r.told(copilotServersHeldBack)
	r.write(t, "late", "")
	r.write(t, "app/.mcp.json", "main")
	giveUp := time.After(12 * time.Second) //fixedwait:liveness
	for old := ""; ; {
		switch asking := r.asking(); {
		case asking != "" && old != "":
			r.answer(t, asking) // the verdict taken again
			r.until(t, false, "after the change under the verdict")
			return
		case asking != "":
			old = asking
			r.write(t, "app/.mcp.json", "branch")
			r.call("onPostToolUse", "")
			r.write(t, "gate", "")
			r.answer(t, old)
		}
		if got := r.call("onPostToolUse", ""); got != "" {
			t.Fatalf("the agent is told %q", got)
		}
		select {
		case <-giveUp:
			t.Fatal("the verdict is not taken again")
		case <-time.After(10 * time.Millisecond): //fixedwait:liveness
		}
	}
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
// Mutation: rest with the trust in.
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
		r.call("onPostToolUse", "sub-1")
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
