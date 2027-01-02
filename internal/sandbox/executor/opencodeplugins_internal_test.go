package executor

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// loggedOpenCode is, before [AskedOpenCode], a server that adds ~/log to OpenCode's log as it is told to end: what OpenCode
// logs reaches its file up to a second later, or at its end. It adds what npm may fetch for it to ~/npm.
const loggedOpenCode = `logs="${XDG_DATA_HOME:-$HOME/.local/share}/opencode/log"
case "$*" in serve*) case "${ends-}${OPENCODE_CONFIG_CONTENT-}" in '{'*'"crewlet:the-rules-of-the-run"'*)
  echo "offline ${npm_config_offline-unset}, retries ${npm_config_fetch_retries-unset}, timeout ${npm_config_fetch_timeout-unset}" >> "$HOME/npm"
  echo 'server listening on http://127.0.0.1:4243'; echo 'server password pw-asked'
  trap 'kill "$slept"; mkdir -p "$logs"; cat "$HOME/log" >> "$logs/opencode.log"; exit 0' TERM
  sleep 600 & slept=$!; wait "$slept" ;; esac ;; esac
`

// A PLUGIN THAT DOES NOT COME COSTS AN OPENCODE RUN THAT PLUGIN ALONE. A launch asks first what the box has, and no registry,
// so that answer's word on the run's agent is not read, nor a package it names as failed taken for lost. Then it has those
// fetched, each tried once, for ten seconds, where the box sets no bounds of its own, and WAITS UNTIL EACH HAS COME OR
// FAILED, which OpenCode's list tells only after it has named the others. The run's configuration denies those that did not
// come, under the two names a release may judge one by, so its first request waits for none; and its transcript names each
// plugin that did not load, by the document that brings it, with the cause OpenCode's log gives. WHAT CAME IS NOT DENIED, nor
// one of the same name, nor a plugin whose own setup failed, which a run may get right.
//
// Mutations, each red: go by the first list, which names them as failed, or by the next; read the agent's rules before the
// packages have come; give npm its own bounds, or ours over the box's, or let it fetch at first; deny none, or under one
// name; deny what came, by its name too, or a local one, or the question's own; read the log before the server has ended;
// drop a cause, or the document; take the line for OpenCode's.
func TestAPluginThatDoesNotComeCostsAnOpenCodeRunItAlone(t *testing.T) {
	t.Parallel()
	const docs = `docs='[{"type":"document","path":"/c/opencode.json","info":{"plugins":["good@1.0.0","@scope/no-such","-mine",{"package":"no-such@^1.2"},"*"]}},` +
		`{"type":"document","info":{"plugins":["good@2","@scope/no-such","late@1","came@1"]}}]'` + "\n"
	const plugins = `plugins='{"id":"good","source":{"type":"package","target":"good@1.0.0","version":"1.0.0"},"state":{"status":"active"}},
{"id":null,"source":{"type":"local","path":"/c/plugins/throws.ts"},"state":{"status":"failed","error":"Plugin failed to load","ref":"err_4d"}},
{"id":"opencode.tool.grep","source":{"type":"builtin"},"state":{"status":"failed","error":"Duplicate plugin ID: opencode.tool.grep"}},'
fetched='{"id":null,"source":{"type":"package","target":"@scope/no-such"},"state":{"status":"failed","error":"Plugin failed to load","ref":"err_1a"}},
{"id":null,"source":{"type":"package","target":"no-such@^1.2"},"state":{"status":"failed","error":"Plugin failed to load","ref":"err_2b"}},
{"id":null,"source":{"type":"package","target":"good@2"},"state":{"status":"failed","error":"Plugin failed to load","ref":"err_3c"}},
{"id":"late","source":{"type":"package","target":"late@1"},"state":{"status":"failed","error":"Error: no key\n    at setup (/c/late.js:3:9)"}},
{"id":"came","source":{"type":"package","target":"came@1"},"state":{"status":"active"}},'
fetches=3
[ "${npm_config_offline-}" != true ] || for at in @scope/no-such 'no-such@^1.2' good@2 late@1 came@1; do
  plugins=$plugins'{"id":null,"source":{"type":"package","target":"'$at'"},"state":{"status":"failed","error":"Plugin failed to load","ref":"err_0"}},'; done
case "$* $OPENCODE_CONFIG_CONTENT" in *agent.get*file:/crewlet/none*) ;; *agent.get*) echo '{"data":{"id":"build","permissions":[]}}'; exit 0 ;; esac
`
	const logged = `timestamp=2027-01-01T00:00:00.868Z level=WARN run=c7e73d2e message="failed to load plugin" target=@scope/no-such ref=err_1a ` +
		`cause="Cause([Fail(NpmInstallFailedError: Failed to install @scope/no-such: 404 Not Found - GET http://127.0.0.1:9/x - not_found (cause: r_: 404 Not Found))])" http.span=3 role=server
timestamp=2027-01-01T00:00:00.869Z level=WARN run=c7e73d2e message="failed to load plugin" target=no-such@^1.2 ref=err_2b ` +
		`cause="Cause([Fail(NpmInstallFailedError: Failed to install no-such@^1.2: it says \"no\" (cause: FetchError: no))])" http.span=3 role=server
timestamp=2027-01-01T00:00:00.870Z level=WARN run=c7e73d2e message="failed to load plugin" target=/c/plugins/throws.ts ref=err_4d cause="Cause([Die(Error: no luck today)])" role=server
`
	for name, c := range map[string]struct {
		env map[string]string
		npm string
	}{
		"the box sets no bounds": {npm: "offline true, retries unset, timeout unset\noffline unset, retries 0, timeout 10000\n"},
		"the box sets its own": {env: map[string]string{"npm_config_fetch_retries": "4", "NPM_CONFIG_FETCH_RETRIES": "5",
			"npm_config_fetch_timeout": "", "NPM_CONFIG_FETCH_TIMEOUT": "700", "npm_config_offline": "false"},
			npm: "offline true, retries 4, timeout \noffline false, retries 4, timeout 700\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := bringingBox(t, docs+plugins+loggedOpenCode)
			put(t, box.Home(), "log", logged)
			paths := PathsFor(box)
			if _, err := (OpenCode{}).WriteConfig(t.Context(), box, sandbox.RunRequest{Brief: "go", Env: c.env}, Session{}, paths); err != nil {
				t.Fatal(err)
			}
			if npm := readAt(box.Home() + "/npm"); npm != c.npm {
				t.Errorf("the questions' servers may fetch %q, want %q", npm, c.npm)
			}
			var cfg struct {
				Policies []openCodePolicyRule `json:"policies"`
			}
			if err := json.Unmarshal([]byte(readAt(paths.OpenCodeConfig())), &cfg); err != nil {
				t.Fatal(err)
			}
			var denied []string
			for _, p := range cfg.Policies {
				denied = append(denied, p.Action+" "+p.Resource+" "+p.Effect)
			}
			if want := []string{"plugin.use @scope/no-such deny", "plugin.use no-such@^1.2 deny", "plugin.use no-such deny",
				"plugin.use good@2 deny"}; !slices.Equal(denied, want) {
				t.Errorf("the run's configuration denies %q, want %q", denied, want)
			}
			d := &openCodeEvents{}
			if d.Line([]byte(readAt(paths.OpenCodePlugins()))); d.sawLine {
				t.Error("the engine's own line counts as one of OpenCode's")
			}
			said := d.Entries(true)
			if want := []string{
				"[note] the plugin /c/plugins/throws.ts, one of this box's own, did not load: no luck today",
				"[note] the plugin @scope/no-such, which /c/opencode.json switches on, did not load: Failed to install @scope/no-such: 404 Not Found - GET http://127.0.0.1:9/x - not_found",
				`[note] the plugin no-such@^1.2, which /c/opencode.json switches on, did not load: Failed to install no-such@^1.2: it says "no"`,
				"[note] the plugin good@2, which a sign-in's configuration switches on, did not load: Plugin failed to load",
				"[note] the plugin late@1, which a sign-in's configuration switches on, did not load: no key",
			}; !slices.Equal(said, want) {
				t.Errorf("the run's transcript says %q, want %q", said, want)
			}
		})
	}
}

// WHICH ENTRIES OF `plugins` HAVE A PACKAGE FETCHED, as OpenCode tells them apart (2.3.2 and 2.7.0): a text, or an object's
// `package`, that is no path and names none of the plugins already there. AN OBJECT TAKES NONE OUT, whatever its `package`
// begins with; and a blank name is a package's that never comes, not that of a plugin the list gives no package for.
//
// Mutations, each red: take an object's `-x` for a removal; take a path, a removal, a pattern or an id of OpenCode's own for a
// package; drop a blank one, or find it in the list.
func TestWhichPluginEntriesHaveAPackageFetched(t *testing.T) {
	t.Parallel()
	for entry, fetched := range map[string][]string{`"good@1"`: {"good@1"}, `{"package":"@scope/good"}`: {"@scope/good"},
		`{"package":"-x"}`: {"-x"}, `""`: {""}, `" "`: {" "}, `"-x"`: nil, `"-"`: nil, `"*"`: nil, `"mine.*"`: nil, `"there"`: nil,
		`"opencode.plan"`: nil, `"/a"`: nil, `"./a"`: nil, `"../a"`: nil, `"~/a"`: nil, `"file:///a"`: nil, `{"package":"./a"}`: nil} {
		var docs []openCodePolicyDoc
		if err := json.Unmarshal([]byte(`[{"path":"/c/opencode.json","info":{"plugins":[`+entry+`]}}]`), &docs); err != nil {
			t.Fatal(err)
		}
		var waits []string
		for _, lacks := range openCodeLacks(docs, []openCodePlugin{{ID: "there"}}) {
			waits = append(waits, lacks.plugin)
		}
		if !slices.Equal(waits, fetched) {
			t.Errorf("of the plugins entry %s a launch waits for %q, want %q", entry, waits, fetched)
		}
	}
}

// AN ENTRY THAT NAMES NO PLUGIN IS TOLD AS IT STANDS THERE. Mutation: tell its name as any other's, and the note names
// nothing.
func TestAPluginOfNoNameIsToldAsItsEntryStands(t *testing.T) {
	t.Parallel()
	for name, said := range map[string]string{"": `""`, " ": `" "`, "-x": `-x`} {
		notes := openCodeMissingNotes([]openCodeMissing{{plugin: name, by: "/c/opencode.json", why: "404"}})
		if want := []string{"the plugin " + said + ", which /c/opencode.json switches on, did not load: 404"}; !slices.Equal(notes, want) {
			t.Errorf("of the plugin %q a transcript says %q, want %q", name, notes, want)
		}
	}
}

// A PACKAGE THAT NEVER COMES COSTS A RUN ITSELF AND THOSE AFTER IT, NOT THOSE BEFORE: npm's own bounds end no fetch from git,
// nor from an address that drops what it is sent, and OpenCode fetches one after another. A launch waits a minute for them
// all, goes by what the question's own server has logged of each, and asks once more without those that failed, the one still
// fetched and those it had not come to, each named with why. Where every one had come, one of them holds OpenCode as it
// starts, or ends it, and they all go, as what may stop it; so do all a box's documents name where it is one the box has, but
// for an entry that names another plugin by its id. WHERE THEY ARE NOT WHAT STOPS IT the run is refused, and where the last
// question is not answered the refusal before it stands. A take's question waits for none: it asks without them.
//
// Mutations, each red: refuse at the first stop; go without all of them, or with the one still fetched, or one after it; name
// none, or not which one it was; go by what an earlier server logged; keep them where all had come; deny a plugin that is
// there; fetch again for what is left; take the last question's failure for the answer; fetch for a take, or take its
// answer from a box that still fetches; say of one that did not come that it stops OpenCode, or of one that does nothing.
func TestAnOpenCodeRunGoesWithoutPackagesThatNeverCome(t *testing.T) {
	t.Parallel()
	const brings = `docs='[{"type":"document","path":"/c/opencode.json","info":{"plugins":["mine","first@1","no-such@1","github:owner/slow#main","after@1"]}}]'
mine='{"id":"mine","source":{"type":"local","path":"/c/mine.ts"},"state":{"status":"active"}},'
first='{"id":"first","source":{"type":"package","target":"first@1"},"state":{"status":"active"}},'
plugins=$mine; asks=$OPENCODE_CONFIG_CONTENT; fetches=1000
`
	// The question that goes without the three, and the one that goes without all.
	const three = `*'"resource":"no-such@1"'*'"resource":"github:owner/slow#main"'*'"resource":"after@1"'*) plugins=$mine$first; `
	const all = `*'"resource":"first@1"'*'"resource":"no-such@1"'*'"resource":"github:owner/slow#main"'*'"resource":"after@1"'*) `
	const at = "timestamp=2027-01-01T00:00:00.1Z level="
	const loading, failed = at + `INFO run=1 msg="loading plugin" id=`, at + `WARN run=1 message="failed to load plugin" target=`
	const late, still = "OpenCode was still fetching github:owner/slow#main after 1m0s", "OpenCode was still starting the box's packages after 1m0s"
	const ended = `with the box's packages OpenCode ended by itself as it started (exit 7: "gone")`
	without := func(why ...string) []openCodeMissing {
		names := []string{"first@1", "no-such@1", "github:owner/slow#main", "after@1"}[4-len(why):]
		var gone []openCodeMissing
		for i, name := range names {
			gone = append(gone, openCodeMissing{plugin: name, by: "/c/opencode.json", why: why[i], stops: why[i] == still || why[i] == ended})
		}
		return gone
	}
	for name, c := range map[string]struct {
		standIn string
		log     string
		take    bool
		gone    []openCodeMissing
		servers int
		refused string
	}{
		"one is still fetched": {standIn: `case $asks in ` + three + `;; esac`, servers: 3,
			log:  loading + "/c/mine.ts entrypoint=x\n" + loading + "first@1 entrypoint=x\n" + failed + `no-such@1 ref=err_1 cause="Cause([Fail(Error: 404)])"` + "\n",
			gone: without("Cause([Fail(Error: 404)])", late, late)},
		"all had come": {standIn: `case $asks in ` + all + `;; esac`, servers: 3,
			log:  loading + "first@1 x=1\n" + loading + "no-such@1 x=1\n" + loading + `"github:owner/slow#main" x=1` + "\n" + loading + "after@1 x=1\n",
			gone: without(still, still, still, still)},
		"one ends OpenCode": {standIn: `case $asks in ` + all + `;; *file:/crewlet/none*) ends=7 said=gone ;; esac`, servers: 3,
			log:  failed + "first@1 cause=offline\n" + failed + "after@1 cause=offline\n", // the first question's server's
			gone: without(ended, ended, ended, ended)},
		"one the box has never starts": {standIn: `case $asks in ` + all + `;; *) looks=1000 ;; esac`, servers: 2,
			gone: without(still, still, still, still)},
		"one that came never starts": {standIn: `case $asks in *'"resource":"no-such@1"'*'"resource":"first@1"'*) ;; ` + three + `looks=1000 ;; esac`,
			servers: 4, log: loading + "first@1 x=1\n" + failed + "no-such@1 cause=gone\n",
			gone: append(without("gone", late, late), without(still, "", "", "")[0])},
		"the last question is not answered": {standIn: `case $asks in ` + three + `case "$*" in *config.get*) echo 'no such call' >&2; exit 1 ;; esac ;; esac`,
			servers: 3, log: loading + "first@1 x=1\n" + failed + "no-such@1 x=1\n",
			refused: `; the box brings the plugins "mine", "first@1", "no-such@1", "github:owner/slow#main" and "after@1": `},
		"a take asks": {take: true, servers: 2, gone: without("", "", "", ""),
			standIn: `case "$* $asks" in *'"resource":"first@1"'*) ;; *agent.get*) echo '{"data":{"id":"build","permissions":[]}}'; exit 0 ;; esac`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := bringingBox(t, `echo "$*" >> "$HOME/calls"`+"\n"+brings+c.standIn+"\n"+loggedOpenCode)
			put(t, box.Home(), "calls", "")
			put(t, box.Home(), "log", c.log)
			put(t, box.Home(), ".local/share/opencode/log/opencode.log", failed+"first@1 cause=old\n"+loading+
				"github:owner/slow#main x=1\n"+loading+"after@1 x=1\n")
			times := openCodeAskedTimes()
			times.clock = askedClock(strings.Contains(c.standIn, "ends="))
			home, err := openCodeQuestion{fetches: !c.take, times: times}.ask(t.Context(), box, PathsFor(box))
			if servers := strings.Count(readAt(box.Home()+"/calls"), "serve "); servers != c.servers {
				t.Errorf("the box was asked %d times, want %d", servers, c.servers)
			}
			if _, err := os.Stat(PathsFor(box).OpenCodePoint()); !os.IsNotExist(err) {
				t.Errorf("the answers still stand in the box: %v", err)
			}
			if c.refused != "" {
				if err == nil || !strings.Contains(err.Error(), c.refused) {
					t.Fatalf("the run is refused with %v, want %q", err, c.refused)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(home.missing, c.gone) {
				t.Errorf("the run goes without %+v, want %+v", home.missing, c.gone)
			}
			if !slices.Equal(home.denied, c.gone) {
				t.Errorf("its configuration denies %+v, want %+v", home.denied, c.gone)
			}
			if len(home.docs) != 1 || len(home.docs[0].Info.Policies) != 0 {
				t.Errorf("the box brings the documents %+v, want its one, without the question's", home.docs)
			}
		})
	}
}

// A QUESTION READS ITS OWN SERVER'S LINES OF OPENCODE'S LOG ALONE, UNDER EVERY AWK A BOX MAY HAVE: those past the ones it
// held before, were it a box's first, and of them those of a plugin that loads or failed to.
//
// Mutations, each red: count none before; take a log that is not there yet for one without an end; read either kind alone.
func TestAnOpenCodeQuestionReadsItsOwnServersLog(t *testing.T) {
	t.Parallel()
	const log, at = ".local/share/opencode/log/opencode.log", "timestamp=2027-01-01T00:00:00.1Z level="
	const own = at + `INFO run=2 msg="loading plugin" id=b@1 x=1` + "\n" + at + `WARN run=2 message="failed to load plugin" target=c@1 cause=no` + "\n"
	forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
		for name, before := range map[string]string{"the box's first": "", "one after another": at + `INFO run=1 msg="loading plugin" id=a@1 x=1` + "\n"} {
			home := t.TempDir()
			if before != "" {
				put(t, home, log, before)
			}
			put(t, home, "own", own+at+"INFO run=2 msg=initialized\n")
			script := "unset XDG_DATA_HOME; HOME=$PWD d=$PWD settled=1; " + openCodeLogHeld + "\n" +
				`mkdir -p .local/share/opencode/log; cat own >> ` + log + "\n" + openCodeLoggedLoads
			if out, errText, code := codexShell(t, home, awk.with(script)); code != 0 || out != "status log 0\n" || errText != "" {
				t.Errorf("%s: the log's reading says %q and %q (exit %d)", name, out, errText, code)
			}
			if got := readAt(home + "/log"); got != own {
				t.Errorf("%s: of the log\n%s the question reads\n%s, want its own\n%s", name, readAt(home+"/"+log), got, own)
			}
		}
	})
}

// WHAT A LAUNCH WAITS FOR IS WHAT THE BOX'S OPENCODE WILL NAME: a package of its own, which comes last, and where the box's
// policies deny that too, those they allow, as their entries write them. A package is waited for that one release alone
// takes for denied.
//
// Mutations, each red: wait for the question's own under every policy, by one of its names alone, or for none by name; leave
// a name's blanks or quotes to the shell; take one denied under one of its names for one that is never fetched.
func TestAnOpenCodeQuestionWaitsForAPackageItsPoliciesAllow(t *testing.T) {
	t.Parallel()
	const everyOther = `{"action":"plugin.use","resource":"*","effect":"deny"},{"action":"plugin.use","resource":"acme*","effect":"allow"},` +
		`{"action":"plugin.use","resource":"git+ssh://*","effect":"allow"}`
	for name, c := range map[string]struct {
		plugin, policies string
		own              bool // the question's own is listed
	}{
		"a range, every other denied":              {plugin: "acme@>=1 <2", policies: everyOther},
		"a quote, every other denied":              {plugin: "git+ssh://git@host/it's.git", policies: everyOther},
		"the question's own denied as written":     {plugin: "acme@1", policies: `{"action":"plugin.use","resource":"file:*","effect":"deny"}`},
		"the question's own denied by where it is": {plugin: "acme@1", policies: `{"action":"plugin.use","resource":"/crewlet/*","effect":"deny"}`},
		"denied with its version alone":            {plugin: "acme@1", policies: `{"action":"plugin.use","resource":"acme@1","effect":"deny"}`, own: true},
		"denied without it alone":                  {plugin: "acme@1", policies: `{"action":"plugin.use","resource":"acme","effect":"deny"}`, own: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			standIn, other := `echo "$*" >> "$HOME/calls"; docs=$(cat "$HOME/docs") fetched=$(cat "$HOME/fetched") nowhere=`+"\n", `"other@1",`
			if c.own {
				standIn, other = strings.Replace(standIn, " nowhere=", "", 1), "" // nothing else to fetch
			}
			box := bringingBox(t, standIn)
			put(t, box.Home(), "calls", "")
			put(t, box.Home(), "docs", `[{"type":"document","path":"/c/opencode.json","info":{"plugins":[`+other+`"`+c.plugin+`"],"policies":[`+
				c.policies+`]}}]`)
			put(t, box.Home(), "fetched", `{"id":"acme","source":{"type":"package","target":"`+c.plugin+`"},"state":{"status":"active"}},`)
			times := openCodeAskedTimes()
			times.clock = askedClock(false)
			home, err := openCodeQuestion{fetches: true, times: times}.ask(t.Context(), box, PathsFor(box))
			if err != nil {
				t.Fatal(err)
			}
			if len(home.missing) > 0 || !slices.ContainsFunc(home.plugins, func(p openCodePlugin) bool { return p.Source.Target == c.plugin }) {
				t.Errorf("the box brings the plugins %+v and goes without %+v, want %s among the first", home.plugins, home.missing, c.plugin)
			}
			if servers := strings.Count(readAt(box.Home()+"/calls"), "serve "); servers != 2 {
				t.Errorf("the box was asked %d times, want twice", servers)
			}
		})
	}
}

// A PATTERN THAT DENIES A PACKAGE HITS NO PLUGIN OF THE RUN'S OWN, whatever the package is called: a policy's resource is
// matched as a glob, and the run's plugins are paths.
//
// Mutations, each red: deny a name as it is; cut a scope's own `@`.
func TestADeniedPackageIsNoPatternOverTheRunsPlugins(t *testing.T) {
	t.Parallel()
	var packages []openCodeMissing
	for _, name := range []string{"*/opencode-count", "pkg@*", "@scope/pkg", "@scope/pkg@1"} {
		packages = append(packages, openCodeMissing{plugin: name})
	}
	var resources []string
	denied := openCodeDenied(packages, nil)
	for _, r := range denied {
		resources = append(resources, r.Resource)
	}
	if want := []string{"?/opencode-count", "pkg@?", "pkg", "@scope/pkg", "@scope/pkg@1", "@scope/pkg"}; !slices.Equal(resources, want) {
		t.Errorf("denied %q, want %q", resources, want)
	}
	docs := []openCodePolicyDoc{{Type: "document"}}
	docs[0].Info.Policies = denied
	for _, own := range openCodeAnyRun(Paths{Home: "/home/agent"}, openCodeHome{}).plugins {
		if r, hit := openCodePolicyDenies(docs, "plugin.use", own); hit {
			t.Errorf("%q denies the run's plugin %s", r.Resource, own)
		}
	}
}
