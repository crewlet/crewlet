package executor

import (
	"errors"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// AskedOpenCode is the part of a stand-in `opencode` that answers a launch's question
// ([openCodeAsked]) as 2.3.2 and 2.7.0 do (measured), told from the run's own calls by the
// rule that marks where the run's stand: a server of its own, asked for its plugins, its
// documents and the run's agent. What the box brings is in the stand-in's variables: docs,
// a JSON array; plugins and before, a comma after each entry, and after, one before each;
// agentless, where no agent build is left; steps, the most requests an agent file gives it;
// looks, the empty answers before the plugins have started, one by default; fetched, as plugins,
// the packages it lacks, listed with a question's own ([openCodeNowhere]) after the fetches
// answers, one by default, that name the others alone; ends, the exit its server ends with once
// it was asked for them, which then never start, said what it says.
const AskedOpenCode = `case "${OPENCODE_CONFIG_CONTENT-}" in *'"crewlet:the-rules-of-the-run"'*)
  asked="$HOME/.crewlet/opencode-point/asked"; echo "$*" >> "$asked"
  case "$*" in
  'serve --hostname 127.0.0.1 --port 0')
    echo 'server listening on http://127.0.0.1:4243'; echo 'server password pw-asked'
    [ -n "${ends-}" ] || exec sleep 600
    until grep -q plugin.list "$asked"; do sleep 0.05; done; echo "${said-}"; exit "$ends" ;;
  esac
  [ "${OPENCODE_PASSWORD-}" = pw-asked ] || { echo 'the server rejected the password' >&2; exit 1; }
  case "$*" in
  'api --server http://127.0.0.1:4243 plugin.list')
    n=$(($(grep -c plugin.list "$asked") - ${looks:-1})); come=
    if [ "$n" -gt "${fetches:-1}" ]; then come=${fetched-}
      case "${nowhere-listed}$OPENCODE_CONFIG_CONTENT" in listed*'"file:/crewlet/none"'*)
        come="$come"'{"id":null,"source":{"type":"package","target":"file:/crewlet/none"},"state":{"status":"failed","error":"Plugin failed to load","ref":"err_0"}},' ;; esac; fi
    if [ -n "${ends-}" ] || [ "$n" -le 0 ]; then echo '{"data":[]}'; else
      printf '{"data":[%s{"id":"opencode.tool.shell","source":{"type":"builtin"},"state":{"status":"active"}}]}' "${plugins-}$come"; fi ;;
  'api --server http://127.0.0.1:4243 config.get')
    own='{"type":"document","info":'"$OPENCODE_CONFIG_CONTENT"'}'
    case "${docs:-[]}" in '[]') printf '[%s]' "$own" ;; *) printf '%s,%s]' "${docs%]}" "$own" ;; esac ;;
  'api --server http://127.0.0.1:4243 agent.get --param agentID=build')
    [ -z "${agentless-}" ] || { printf '{"_tag":"AgentNotFoundError","agentID":"build","message":"Agent not found: build"}'; exit 1; }
    most=; [ -z "${steps-}" ] || most='"steps":'"$steps,"
    printf '{"data":{"id":"build",%s"permissions":[%s{"action":"*","resource":"crewlet:the-rules-of-the-run","effect":"allow"}%s]}}' "$most" "${before-}" "${after-}" ;;
  *) exit 3 ;;
  esac
  exit 0 ;;
esac
`

// bringingBox is a box whose `opencode` runs more and then [AskedOpenCode].
func bringingBox(t *testing.T, more string) sandbox.Sandbox {
	t.Helper()
	box, paths := directBoxHere(t)
	WriteHostProgram(t, paths.BinDir()+"/opencode", "#!/bin/sh\n"+more+"\n"+AskedOpenCode)
	return box
}

// askedClock is a question's clock that moves eight seconds a call of the box's `opencode`, each a line of its
// ~/calls. Where that server ends by itself it stands still: the end alone is waited for, however late a busy
// machine comes to it.
func askedClock(ends bool) string {
	if ends {
		return "echo 1000000"
	}
	return `echo $((1000000 + 8 * $(wc -l < "$HOME/calls")))`
}

// ONE SERVER ANSWERS WHAT A LAUNCH ASKS THE BOX'S OPENCODE, once its plugins have started,
// under every shell a box may have: the documents without the question's own, whole however
// long (a box's command is heard for its first 256 KiB alone), the plugins, and the rules of
// the run's agent, parted where the run's own will stand. Nothing of it stays in the box, its
// server included.
//
// SO IT IS WHERE ITS DOCUMENTS NAME NO PACKAGE IT LACKS: one the box has, a plugin by its id, a path, and one that
// its own policies deny are fetched by no question.
//
// Mutations, each red: ask for the agent before the plugins have started; read the answers off the
// command's output; keep the question's document; part the rules one off; leave the answers
// or the server; ask again for one of those packages.
func TestOneServerAnswersWhatALaunchAsksTheBoxsOpenCode(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("You build, and say so. ", 15_000) // 345 KB
	forEachBoxShell(t, func(t *testing.T, sh shellHere) {
		plain := bringingBox(t, `echo "$*" >> "$HOME/calls"; [ "$1" != serve ] || echo $$ > "$HOME/server"
docs=$(cat "$HOME/docs")
plugins='{"id":"mine","source":{"type":"local","path":"/c/plugins/mine.ts"},"state":{"status":"active"}},
{"id":"there","source":{"type":"package","target":"there@1.0.0"},"state":{"status":"active"}},'
before='{"action":"edit","resource":"*","effect":"deny"},' after=',{"action":"shell","resource":"rm *","effect":"ask"}'`)
		home := plain.Home()
		put(t, home, "docs", `[{"type":"document","path":"/c/opencode.json","info":{"agents":{"plan":{"system":"`+long+`"}},`+
			`"plugins":["mine","there@1.0.0","./notes","denied@1"],"policies":[{"action":"plugin.use","resource":"denied*","effect":"deny"}]}},`+
			`{"type":"directory","path":"/c"}]`)
		box := underShellBox{homeBox: asHomeBox(plain), argv: sh.argv}
		got, err := openCodeAsked(t.Context(), box, sandbox.RunRequest{}, PathsFor(box))
		if err != nil {
			t.Fatal(err)
		}
		if len(got.docs) != 2 || got.docs[0].Path != "/c/opencode.json" || got.docs[1].Path != "/c" || got.agentless {
			t.Errorf("the box brings %d documents, %+.300v, want its two", len(got.docs), got.docs)
		}
		if len(got.plugins) != 3 || got.plugins[0].ID != "mine" || got.plugins[0].Source.Path != "/c/plugins/mine.ts" {
			t.Errorf("the box brings the plugins %+v, want mine, the one there and a built-in one", got.plugins)
		}
		top := openCodePolicyRule{Action: "*", Resource: "*", Effect: "allow"}
		var rules []string
		for _, r := range got.rules([]openCodePolicyRule{top}) {
			rules = append(rules, r.Action+" "+r.Resource+" "+r.Effect)
		}
		if want := []string{"edit * deny", "* * allow", "shell rm * ask"}; !slices.Equal(rules, want) {
			t.Errorf("under the run's rules its agent has %q, want %q", rules, want)
		}
		const api = "api --server http://127.0.0.1:4243 "
		if calls, want := readAt(home+"/calls"), strings.Join([]string{"serve --hostname 127.0.0.1 --port 0", api + "config.get",
			api + "plugin.list", api + "plugin.list", api + "agent.get --param agentID=build", ""}, "\n"); calls != want {
			t.Errorf("the box's OpenCode was asked %q, want %q", calls, want)
		}
		if _, err := os.Stat(PathsFor(box).OpenCodePoint()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the answers still stand in the box: %v", err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(readAt(home + "/server")))
		if err != nil || !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			t.Errorf("the question's server, pid %d (%v), still runs", pid, err)
		}
	})
}

// A BOX'S SLOW PLUGINS ARE WAITED FOR, AND THOSE THAT NEVER START STOP THE RUN BY NAME: every
// session in such a box waits for them, so its run would say nothing until its time limit.
// The refusal names every plugin the box brings, as files and in its documents, since OpenCode
// does not say which one it waits for, but the packages, which it was asked without by then. So
// it is where one ends OpenCode, with what was said last. On a clock that moves eight seconds a
// call, under the ten one may take.
//
// Mutations, each red: give the plugins five seconds; go on where they have not started; name none of a
// document or under a dot name, or a removal but a bare `-`, or a file or folder OpenCode doesn't load, or a
// package that was ruled out; blame plugins where the server never listened or there are none; take a server
// that ended for one that waits; drop what it said; name none in the place of what reads a run's configuration,
// or refuse one in another's; name nowhere it has skills from, or any where OpenCode ended.
func TestPluginsThatNeverStartStopARunByName(t *testing.T) {
	t.Parallel()
	plugins := map[string]string{".config/opencode/plugins/slow.ts": "", ".opencode/plugins/.hidden.js": "",
		"workspace/.opencode/plugin/mine/index.js": "", ".config/opencode/plugins/other.mjs": ""} // it loads no .mjs
	theirs := map[string]string{"workspace/elsewhere/plugins/theirs.ts": ""}
	maps.Copy(theirs, plugins)
	named := []string{"/.config/opencode/plugins/slow.ts", "/.opencode/plugins/.hidden.js", "/workspace/.opencode/plugin/mine",
		"/c/notes"}
	const docs = `docs='[{"type":"document","path":"/c/opencode.json","info":{"plugins":["/c/notes","other@1.2.3","-other"]}}]'` + "\n"
	const waited, unruled = "had not started its plugins after 1m0s", `echo '{"data":{"id":"build","permissions":[]}}'; exit 0`
	const fetching = `docs='[{"type":"document","path":"/c/opencode.json","info":{"skills":["https://a.example/s","~/mine","HTTP://b.example"]}},
{"type":"document","path":"/d/opencode.json","info":{"skills":["http://c.example/"]}}]'` + "\n"
	const from = `/c/opencode.json's skills name "https://a.example/s", "~/mine" and "HTTP://b.example", /d/opencode.json's skills name ` +
		`"http://c.example/": remove an address that does not answer, or a directory of more than OpenCode can look through`
	at := func(call, does string) string { return `case "$*" in *` + call + "*) " + does + " ;; esac" }
	for name, c := range map[string]struct {
		standIn string
		files   map[string]string
		env     map[string]string
		wants   []string // none is a run that starts
		not     string
	}{
		"start after 48 s": {standIn: docs + "looks=4", files: plugins},
		"never start":      {standIn: docs + "looks=1000", files: plugins, wants: append(named, waited), not: "other"},
		"none of its own": {standIn: "looks=1000", wants: []string{waited, "; fix that opencode or its configuration"},
			not: "the box brings"},
		"none, and skills from elsewhere": {standIn: fetching + "looks=1000", wants: []string{waited, from}, not: "the box brings"},
		"some, and skills from elsewhere": {standIn: fetching + "looks=1000", files: plugins,
			wants: append(named[:3:3], waited, "ends OpenCode; "+from)},
		"skills from elsewhere, and one ends OpenCode": {standIn: fetching + "ends=7", files: plugins,
			wants: append(named[:3:3], "ended by itself as it started (exit 7)"), not: "example"},
		"a bare dash": {standIn: strings.Replace(docs, `"-other"`, `"-"`, 1) + "looks=1000", wants: []string{waited, `the box brings the plugins "/c/notes" and "-": `}},
		"those of the folders it reads alone": {standIn: "looks=1000", files: theirs,
			env:   map[string]string{"OPENCODE_CONFIG_DIR": "elsewhere", "OPENCODE_CONFIG_PROJECT_DISABLE": "True"},
			wants: []string{`"elsewhere/plugins/theirs.ts": remove or mend`}, not: `" and "`},
		"one ends OpenCode": {standIn: docs + "ends=7 said='no such key'", files: plugins,
			wants: append(named, `ended by itself as it started (exit 7: "no such key")`), not: "other"},
		"one ends OpenCode, unsaid": {standIn: docs + "ends=7", files: plugins,
			wants: append(named, "ended by itself as it started (exit 7)")},
		"one ends OpenCode as it answers": {files: plugins, standIn: docs + `case "$*" in
serve*) echo $$ > "$HOME/server" ;; *agent.get*) kill -KILL "$(cat "$HOME/server")"; echo refused >&2; exit 1 ;; esac`,
			wants: append(named, "ended by itself as it started (exit 137")},
		"the server never listens": {standIn: `[ "$1" != serve ] || { echo starting; exec sleep 600; }`, files: plugins,
			wants: []string{`did not start within 1m0s: "starting"; fix that opencode or its configuration`}, not: "slow.ts"},
		"no documents": {standIn: at("config.get", `echo 'no such call' >&2; exit 1`),
			wants: []string{"gave no configuration documents", `(exit 1: "no such call")`}},
		"documents cut off": {standIn: at("config.get", `printf '[{"type":'; exit 0`),
			wants: []string{"gave an answer to `opencode api config.get` that does not read"}},
		"no rules": {standIn: at("agent.get", `echo 'no such call' >&2; exit 1`),
			wants: []string{"gave no rules of its agent build", `(exit 1: "no such call")`}},
		"rules cut off": {standIn: at("agent.get", `printf '{"data":{'; exit 0`),
			wants: []string{"gave an answer to `opencode api agent.get` that does not read"}},
		"rules without the run's": {standIn: at("agent.get", unruled),
			wants: []string{"puts none of a run's own permission rules on its agent build; fix that opencode or its configuration"}},
		"a plugin in place of OpenCode's own": {standIn: at("agent.get", unruled) + `
plugins='{"id":"opencode.tool.shell","source":{"type":"local","path":"/c/shell.ts"},"state":{"status":"failed"}},
{"id":"opencode.config.agent","source":{"type":"local","path":"/c/agent.ts"},"state":{"status":"active"}},
{"id":"opencode.config.agent","source":{"type":"builtin"},"state":{"status":"failed"}},'`,
			wants: []string{`the box's plugin /c/agent.ts has the id "opencode.config.agent" of OpenCode's own, which then ` +
				"does not load; remove that plugin"}},
		"one in place of what reads the run's system text": {standIn: `
plugins='{"id":"opencode.config.instruction","source":{"type":"local","path":"/c/words.ts"},"state":{"status":"active"}},
{"id":"opencode.config.instruction","source":{"type":"builtin"},"state":{"status":"failed"}},'`,
			wants: []string{"would not read all of a run's own configuration", `the box's plugin /c/words.ts has the id "opencode.config.instruction"`}},
		"one in place of a part no run needs": {standIn: `
plugins='{"id":"opencode.browser","source":{"type":"local","path":"/c/browser.ts"},"state":{"status":"active"}},
{"id":"opencode.browser","source":{"type":"builtin"},"state":{"status":"failed"}},'`},
		"another agent's rules": {standIn: at("agent.get", `echo '{"data":{"id":"plan","permissions":[]}}'; exit 0`),
			wants: []string{"gave no rules of its agent build"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := bringingBox(t, `echo "$*" >> "$HOME/calls"`+"\n"+c.standIn)
			put(t, box.Home(), "calls", "")
			for rel, body := range c.files {
				put(t, box.Home(), rel, body)
			}
			times := openCodeAskedTimes()
			times.clock = askedClock(strings.Contains(c.standIn, "ends="))
			if name == "the server never listens" { // it is asked nothing
				times.clock = `echo >> "$HOME/calls"; ` + times.clock
			}
			_, err := openCodeQuestion{env: c.env, times: times}.ask(t.Context(), box, PathsFor(box))
			if len(c.wants) == 0 {
				if err != nil {
					t.Fatalf("the run is refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("the run starts")
			}
			for _, want := range c.wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal does not say %q:\n%v", want, err)
				}
			}
			if c.not != "" && strings.Contains(err.Error(), c.not) {
				t.Errorf("the refusal says %q:\n%v", c.not, err)
			}
			if _, err := os.Stat(PathsFor(box).OpenCodePoint()); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the answers still stand in the box: %v", err)
			}
		})
	}
}
