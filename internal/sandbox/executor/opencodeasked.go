package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/words"
)

// A LAUNCH ASKS THE BOX'S OPENCODE WHAT IT BRINGS OF ITS OWN, before it writes the run's
// configuration over that: its documents, its plugins, and the rules of the agent the run
// is. ONE PRIVATE SERVER, ASKED ONCE ITS PLUGINS HAVE STARTED: an agent file's rules are
// laid by one of them, and a run hands its brief to none that waits on one. OpenCode's own
// `debug agents` gives them five seconds, past which 2.7.0 answers nothing, so a plugin
// that takes seven stopped every launch, and 2.3.2 what there is, an agent file's deny left
// out; and a run of 2.3.2 whose plugin never started waited to its time limit (measured).

// openCodeHome is what the box's OpenCode says it brings; the zero value is a box with no
// opencode, whose script refuses it.
type openCodeHome struct {
	// docs is its configuration documents, lowest first.
	docs []openCodePolicyDoc
	// plugins is every plugin it loaded or failed to, its built-in ones among them.
	plugins []openCodePlugin
	// before and after are the run's agent's rules that stand before and after those the
	// run states for every agent ([openCodeRunsPlace]).
	before, after []openCodePolicyRule
	// agentless says that it has no agent of the run's name: an agent file switches it off,
	// say, or a document takes out the plugins that bring OpenCode's own.
	agentless bool
	// steps is how many requests the box lets that agent make, 0 where it says none.
	steps int
	// missing is the plugins the box brings that did not load, and denied the packages among them,
	// which the run's OpenCode is not to ask for again ([openCodeDenied]).
	missing, denied []openCodeMissing
}

// rules is the run's agent's rules as OpenCode resolves them where the run states top for
// every agent. They hold those of an agent file, which config.get does not list
// (`.opencode/agent/` or `agents/build.md`, measured on 2.3.2).
func (h openCodeHome) rules(top []openCodePolicyRule) []openCodePolicyRule {
	return slices.Concat(h.before, top, h.after)
}

// openCodeReaders begins the id of each plugin OpenCode reads its configuration by, one a
// setting: `opencode.config.instruction`, say.
const openCodeReaders = "opencode.config."

// standsIn is the box's plugin that took the place of one of those, which then does not load.
// THE RUN WOULD GO ON WITHOUT WHAT THAT ONE READS, AND SAY NOTHING: its whole system text
// (`.instruction`), its agent's rules (`.agent`), its skills (`.skill`, on 2.3.2 alone), while
// without `.provider` each run ends (measured on 2.3.2 and 2.7.0). Any other plugin of
// OpenCode's a person may replace so.
func (h openCodeHome) standsIn() (openCodePlugin, bool) {
	for _, p := range h.plugins {
		if p.Source.Type == "builtin" || !strings.HasPrefix(p.ID, openCodeReaders) {
			continue
		}
		if slices.ContainsFunc(h.plugins, func(own openCodePlugin) bool {
			return own.Source.Type == "builtin" && own.ID == p.ID && own.State.Status == "failed"
		}) {
			return p, true
		}
	}
	return openCodePlugin{}, false
}

// openCodeRunReaders are those of them that read what a run's configuration states, each of
// which every run does ([OpenCode.WriteConfig]).
var openCodeRunReaders = []string{"agent", "compaction", "instruction", "mcp", "skill"}

// Two more plugins of OpenCode's own that a run works by: openCodeAgents brings the agent it
// is, and openCodeSkillTool is the tool its model loads a skill with.
const (
	openCodeAgents    = "opencode.agent"
	openCodeSkillTool = "opencode.tool.skill"
)

// takenOut is the `plugins` entry of the box's documents that takes out the plugin id of
// OpenCode's own, and its document; "" where none does. OPENCODE'S OWN LIST DECIDES: a
// later entry may have brought the plugin back, and one that is missing though no entry
// names it is a release's without it.
func (h openCodeHome) takenOut(id string) (doc, entry string) {
	if slices.ContainsFunc(h.plugins, func(p openCodePlugin) bool { return p.ID == id }) {
		return "", ""
	}
	for _, d := range slices.Backward(h.docs) {
		for _, raw := range slices.Backward(d.Info.Plugins) {
			var said string
			if json.Unmarshal(raw, &said) != nil {
				continue
			}
			if pattern, out := strings.CutPrefix(said, "-"); out && openCodeIDMatches(pattern, id) {
				return d.Path, said
			}
		}
	}
	return "", ""
}

// readersOut is each entry that takes out some of [openCodeRunReaders], with what it takes.
func (h openCodeHome) readersOut() []string {
	out := map[string][]string{}
	for _, reader := range openCodeRunReaders {
		if doc, entry := h.takenOut(openCodeReaders + reader); entry != "" {
			by := fmt.Sprintf("%s's plugins entry %q", doc, entry)
			out[by] = append(out[by], openCodeReaders+reader)
		}
	}
	said := make([]string, 0, len(out))
	for _, by := range slices.Sorted(maps.Keys(out)) {
		said = append(said, by+" takes out OpenCode's own "+words.And(out[by]))
	}
	return said
}

// openCodeStopped is why no run works in a box for what it brings its OpenCode, said after "the
// box's OpenCode": left is why a file that does it is not kept ([openCodeFaults]), plugins
// what the box's folders hold, and packages what its documents name, where one of them may do it.
type openCodeStopped struct {
	error
	left     executorkeep.LeftOutReason
	plugins  []string
	packages []openCodeMissing
}

// openCodePlugin is one entry of plugin.list's answer. Of two with one id the first loads
// and the other is listed as failed: some of OpenCode's own, then the box's files, then
// those its configuration names, the highest document's last, then the rest of its own
// (measured on 2.3.2 and 2.7.0).
type openCodePlugin struct {
	ID     string `json:"id"`
	Source struct {
		Type   string `json:"type"`
		Path   string `json:"path"`   // a local one's
		Target string `json:"target"` // a package's
	} `json:"source"`
	State struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Ref    string `json:"ref"` // of what the log says of it
	} `json:"state"`
}

// unloaded is a plugin that did not load, one whose setup alone failed having its id.
func (p openCodePlugin) unloaded() bool { return p.State.Status == "failed" && p.ID == "" }

// inPlaceOf is what p, the box's, does to the plugin of its id, named by theirs.
func (p openCodePlugin) inPlaceOf(theirs string) string {
	return fmt.Sprintf("the box's plugin %s has the id %q of %s, which then does not load",
		cmpOr(p.Source.Path, p.Source.Target, "of the source "+p.Source.Type), p.ID, theirs)
}

// openCodeRunsPlace is the rule the question's own configuration holds where the run's
// states its rules for every agent: OpenCode lays a document's after every lower one's and
// before any agent's own, and ours is the highest (measured on 2.3.2 and 2.7.0). So one
// server answers the documents those rules are made of ([openCodePersonsRules]) and where
// they will stand. It allows what nothing names.
var openCodeRunsPlace = openCodePolicyRule{Action: "*", Resource: "crewlet:the-rules-of-the-run", Effect: "allow"}

// The waits of the question. openCodeStartedWait is for the server to listen and to have
// started its plugins: A MINUTE, what the run's own server gets to listen alone, since a
// launch that gives up is refused, where a point unread ([openCodeSettleWait]) costs a
// summary. openCodeAskedWait bounds the whole in the box as well
// ([sandbox.BoundedInBox]): that wait, two answers at their bound ([openCodeCallWait]), the
// server's stop at its own ([sandbox.JobStopGrace]), and five seconds for the shell.
const (
	openCodeStartedWait = openCodeListenWait
	openCodeAskedWait   = openCodeStartedWait + 2*openCodeCallWait + sandbox.JobStopGrace + 5*time.Second
)

// openCodeAskedTimes is the waits the question's script runs at.
func openCodeAskedTimes() openCodeTimes {
	t := openCodeRunTimes()
	t.listen = openCodeStartedWait
	return t
}

// openCodeSaidMax is how much of what a server or a failed call said is read, from its
// start ([saidShell]).
const openCodeSaidMax = 400

// openCodeAsked asks the box's OpenCode what it brings, in the run's environment and
// without the run's own configuration. One that does not say refuses the run, naming what
// stopped it: without the documents and the rules, the run would override every deny of a
// person's.
func openCodeAsked(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, paths Paths) (openCodeHome, error) {
	return openCodeQuestion{env: req.Env, fetches: true, times: openCodeAskedTimes()}.ask(ctx, box, paths)
}

// openCodeQuestion is one such question: the environment it is asked in, what its shell does
// before OpenCode starts ([openCodeStarted]), whether the packages the box lacks are fetched for
// it, the waits it runs at, and, as ask goes on, the packages it waits for, what the list names
// once they are fetched ([openCodeFetched]), and those OpenCode is kept from loading.
type openCodeQuestion struct {
	env     map[string]string
	before  string
	fetches bool
	times   openCodeTimes
	lacking []openCodeMissing
	fetched []string
	without []openCodeMissing
}

// ask asks q of box until the answer is what its run will have: again where the box lacks packages,
// once those have come or failed, or, where q fetches none, without them; and again where its plugins
// never start, without the packages it may be for. A git source, or an address that drops what it is
// sent, outlasts every bound npm has ([openCodeFetchOnce]), and a run goes without a package rather than
// not at all. ONE MINUTE FETCHES FOR THEM ALL: a question that goes without some fetches no more, so
// what comes after one that holds the minute goes too.
func (q openCodeQuestion) ask(ctx context.Context, box sandbox.Sandbox, paths Paths) (openCodeHome, error) {
	var refused error // for what q goes without
	for {
		home, err := q.once(ctx, box, paths)
		stopped, is := errors.AsType[openCodeStopped](err)
		lacking := q.lacks(home)
		switch {
		case is && len(stopped.packages) > 0:
			refused, q.without = err, slices.Concat(q.without, stopped.packages)
			q.fetches, q.lacking = false, nil
			continue
		case err != nil && !is && refused != nil:
			return home, refused
		case err != nil:
			return home, err
		case len(lacking) > 0 && q.fetches:
			q.fetches, q.lacking, q.fetched = false, lacking, openCodeFetched(home.docs, lacking)
			continue
		case len(lacking) > 0:
			q.without = lacking
			continue
		}
		left := slices.DeleteFunc(q.without, func(p openCodeMissing) bool { // an entry that names a plugin by its id
			return slices.ContainsFunc(home.plugins, func(there openCodePlugin) bool { return there.ID == p.plugin })
		})
		home.missing, home.denied = slices.Concat(left, home.missing), slices.Concat(left, home.denied)
		return home, nil
	}
}

// lacks is the packages home's box does not have ([openCodeLacks]), none where q waited for them or
// went without. WHAT SUCH A BOX SAYS OF THE RUN'S AGENT IS NO ANSWER: OpenCode takes that agent down and
// up again as it starts a package it fetched meanwhile, and one that hangs there left the agent without
// its rules (measured on 2.3.2 and 2.7.0).
func (q openCodeQuestion) lacks(home openCodeHome) []openCodeMissing {
	if len(q.lacking) > 0 || len(q.without) > 0 {
		return nil
	}
	return openCodeLacks(home.docs, home.plugins)
}

// once asks q of box, ending there at [openCodeAskedWait].
func (q openCodeQuestion) once(ctx context.Context, box sandbox.Sandbox, paths Paths) (openCodeHome, error) {
	const asking = "executor: asking the box's OpenCode what configuration, rules and plugins it brings"
	dir := paths.OpenCodePoint()
	opts := sandbox.ExecOptions{Env: q.env, TimeoutSec: openCodeAskedWait.Seconds()}
	res, err := box.Exec(ctx, sandbox.BoundedInBox(shellword.Login(openCodeAskedScript(paths, dir, q)),
		openCodeAskedWait), opts)
	if err != nil {
		clearPointAnswers(ctx, box, dir)
		return openCodeHome{}, fmt.Errorf(asking+": %w", err)
	}
	said, ready := shellword.LoginSaid(res.Stdout)
	if !ready {
		return openCodeHome{}, fmt.Errorf(asking+": %s", loginShellEnded(ctx, box, paths, res, opts))
	}
	listing, unread := readOpenCodeListing(said)
	if unread == nil && len(listing.statuses) == 0 && res.ExitCode == 0 { // no opencode, or a double of a box
		return openCodeHome{}, nil
	}
	defer clearPointAnswers(ctx, box, dir)
	if !listing.whole {
		why := saidBy(res.Stderr)
		if unread != nil {
			why = ": " + unread.Error()
		}
		return openCodeHome{}, fmt.Errorf(asking+" ended at exit %d%s", res.ExitCode, why)
	}
	if listing.left != "" {
		log.WarnContext(ctx, "opencode_database_left_alone", "sandbox_id", box.ID(),
			"opencode_db", firstLine(listing.left, transcriptDetailLimit), "why", "OPENCODE_DB leads out of the box's home, "+
				"or through a link the box cannot follow, so the run does not use it")
	}
	home, err := q.home(ctx, box, dir, listing)
	if err != nil {
		return openCodeHome{}, fmt.Errorf("executor: the box's OpenCode %w", err)
	}
	return home, nil
}

// openCodeAskedScript is the one exec q runs, its answers left in dir: after q's before, a
// server ([openCodeStarted]) asked config.get as it listens, since it answers before its
// plugins have started and names those a document configures, were none to start, and the
// run's agent once they have. Each line it prints is the question's ([readOpenCodeListing]).
func openCodeAskedScript(paths Paths, dir string, q openCodeQuestion) string {
	times := q.times
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`PATH=%s:"$PATH"; export PATH; command -v opencode > /dev/null 2>&1 || { echo end; exit 0; }`, shellword.Quote(paths.BinDir()))
	b.WriteString(saidShell)
	own := map[string]any{"permissions": openCodeRuleList([]openCodePolicyRule{openCodeRunsPlace})}
	if len(q.without) > 0 {
		own["policies"] = openCodeRuleList(openCodeDenied(q.without, nil))
	}
	npm, settled := openCodeFetchNone, openCodeAnyPlugin
	if len(q.lacking) > 0 {
		own["plugins"] = []string{openCodeNowhere}
		npm, settled = openCodeFetchOnce, openCodeNamesPattern(q.fetched)
	}
	b.WriteString(openCodeUnder(own))
	b.WriteString(openCodeOwnData(paths))
	line(`sd=; [ -z "$croleft" ] || printf 'left %%s\n' "$croleft"`)
	ask := func(name, operation string) string {
		return fmt.Sprintf(`bounded asked %d - opencode api --server "$url" %s > "$d/%s" 2> "$d/%[3]s.said"; c=$?; `+
			`echo "status %[3]s $c"; [ "$c" = 0 ] || sd="$d/%[3]s.said"`, secs(times.call), operation, name)
	}
	b.WriteString(openCodeStarted(paths, dir, times, npm+q.before, settled, ask("config", "config.get")+`; [ "$c" = 0 ] || break; `))
	line(`if [ "$settled" = 0 ]; then %s; [ "$c" = 0 ] || %s; fi`, ask("agent", "agent.get --param agentID="+openCodeAgent), openCodeEnded)
	line(`[ -n "$sd" ] || [ "$settled" = 0 ] || sd="$d/server"; [ -n "$spid" ] || sd="$d/server"`)
	line(`if [ -n "$sd" ]; then %s`, openCodePluginFiles())
	// A server's first lines say where it listens and its password, which no message may carry.
	line(`  printf 'said %%s\n' "$(grep -v '^server ' "$sd" | %s | tr '\n' ' ')"; fi`, saidStart(openCodeSaidMax))
	line(`end "$spid"; spid=`)
	b.WriteString(openCodeLoggedLoads)
	line(`echo end; exit 0`)
	return b.String()
}

// openCodeAnyPlugin is the pattern of a plugin.list answer that names any plugin, which it does once
// all those the box has have started.
const openCodeAnyPlugin = `*'"data":['[!]]*`

// openCodeNamesPattern is the pattern of one that names any of targets, which hold nothing JSON escapes.
func openCodeNamesPattern(targets []string) string {
	var patterns []string
	for _, target := range targets {
		patterns = append(patterns, "*"+shellword.Quote(`"target":"`+strings.Join(strings.Fields(target), "")+`"`)+"*")
	}
	return strings.Join(patterns, " | ")
}

// openCodeStarted is the shell that starts one private server for the engine's questions,
// its files in dir, and waits until plugin.list's answer, without its blanks, is one of the
// pattern started, or times.listen is over, where `settled` is not 0; `url` is the server's
// address, empty where it never listened, `spid` its pid, empty where it ended, and `logged`
// how many lines OpenCode's log held before it. before is what runs ahead of the server, npm's
// bounds first ([openCodeFetchNone]), and heard once it listens. It prints `status plugins`,
// `status listens` for one that did, and `status ended` with its exit for one that ended.
//
// OpenCode's own `models` and `debug agents` wait for the list to name any too
// ([openCodeAnyPlugin]). `--standalone` starts a server a call, so no wait there holds.
func openCodeStarted(paths Paths, dir string, times openCodeTimes, before, started, heard string) string {
	const srv = `"$d/server"`
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`unset OPENCODE_PASSWORD OPENCODE_SERVER_PASSWORD endasked`)
	b.WriteString(endFunction(times.stop) + goneFunction + openCodeServerGone)
	b.WriteString(openCodeBounded(paths, times))
	line(`d=%s; ( %s ) && mkdir -p "$d" || exit 70`, shellword.Quote(dir), clearLaunchFiles(paths.WorkDir(), dir))
	b.WriteString(before)
	line(`url= settled=1; from=$(%s); %s`, times.clock, openCodeLogHeld)
	line(`opencode serve --hostname 127.0.0.1 --port 0 < /dev/null > %s 2>&1 &`, srv)
	line(`spid=$!; trap 'unbound; end "$spid"' EXIT; trap 'exit 143' TERM; trap 'exit 130' INT; trap 'exit 129' HUP`)
	line(`until gone "$spid"; do`)
	line(`  crewlet_since from; [ "$ce" -lt %d ] || break`, secs(times.listen))
	line(`  if [ -n "$url" ]; then`)
	line(`    cl=$((%d - ce)); [ "$cl" -le %d ] || cl=%[2]d`, secs(times.listen), secs(times.call))
	line(`    bounded point "$cl" - opencode api --server "$url" plugin.list > "$d/started" 2> /dev/null && `+
		`case "$(tr -d '[:space:]' < "$d/started")" in %s) settled=0; break;; esac`, started)
	line(`  elif %s; then`, openCodeListens(srv))
	line(`    %s; %scontinue`, openCodeAddress(srv), heard)
	line(`  fi`)
	line(`  sleep 0.1`)
	line(`done`)
	line(`echo "status plugins $settled"; [ -z "$url" ] || echo 'status listens 0'`)
	line(`[ "$settled" = 0 ] || %s`, openCodeEnded)
	return b.String()
}

// openCodeEnded is the shell that says with what exit the server of [openCodeStarted] ended,
// where it did ([openCodeServerGone]).
const openCodeEnded = `! servergone || echo "status ended $sx"`

// openCodePluginFiles is the shell that prints each folder OpenCode looks for plugins in,
// `dir`, and each plugin there, `plugin`: a directory of any name, or a file whose name ends
// in `.js` or `.ts`. The folders are the global one, or the one the box's environment names in
// its place, and `.opencode` from the start directory up, unless that environment switches the
// project's off (read in 2.3.2 and 2.7.0).
func openCodePluginFiles() string {
	return `crplugins() { echo "dir $1"; for p in "$1"/plugin/* "$1"/plugin/.[!.]* "$1"/plugin/..?* "$1"/plugins/* "$1"/plugins/.[!.]* "$1"/plugins/..?*; do
case $p in *.js | *.ts) [ -e "$p" ] ;; *) [ -d "$p" ] ;; esac && echo "plugin $p"; done; }
crplugins "${OPENCODE_CONFIG_DIR:-${XDG_CONFIG_HOME:-$HOME/.config}/opencode}"
` + dirUp + `w=$PWD; case ${OPENCODE_CONFIG_PROJECT_DISABLE-${OPENCODE_DISABLE_PROJECT_CONFIG-}} in 1 | [Tt][Rr][Uu][Ee]) ;;
*) while :; do crplugins "$w/.opencode"; [ "$w" = / ] && break; dirup "$w"; w=$dru; done ;; esac`
}

// openCodeSignedDoc is where a document without a path stands: OpenCode takes it from the sign-in
// of an organization's account, or of an origin that delivers one (read in 2.7.0).
const openCodeSignedDoc = "a sign-in's configuration"

// home reads the answers [openCodeAskedScript] left in dir, or says, after "the box's
// OpenCode", why there are none: a server that did not start, one a plugin stopped, or a
// call that failed.
func (q openCodeQuestion) home(ctx context.Context, box sandbox.Sandbox, dir string, listing openCodeListing) (openCodeHome, error) {
	var home openCodeHome
	answer := func(name, call string, into any) error {
		raw, err := pointAnswer(ctx, box, dir+"/"+name)
		if err == nil {
			err = strictJSON(raw, into)
		}
		if err != nil {
			return fmt.Errorf("gave an answer to `opencode api %s` that does not read: %w", call, err)
		}
		return nil
	}
	config, asked := listing.statuses["config"]
	if asked && config == 0 {
		if err := answer("config", "config.get", &home.docs); err != nil {
			return home, err
		}
		home.docs = slices.DeleteFunc(home.docs, func(d openCodePolicyDoc) bool { // the question's own
			return slices.Contains(d.Info.Permissions, openCodeRunsPlace)
		})
		for i := range home.docs {
			home.docs[i].Path = cmpOr(home.docs[i].Path, openCodeSignedDoc)
		}
	}
	var loads map[string]openCodeLoad
	if _, logged := listing.statuses["log"]; logged {
		if said, err := pointAnswer(ctx, box, dir+"/log"); err == nil {
			loads = openCodeLoads(said)
		}
	}
	if _, ended := listing.statuses["ended"]; ended || listing.statuses["plugins"] != 0 && config == 0 {
		return home, q.unstarted(listing, home.docs, loads)
	}
	if config != 0 {
		return home, fmt.Errorf("gave no configuration documents for `opencode api config.get` (exit %d%s), so the run "+
			"cannot keep a person's own permission rules and policies; fix that opencode or its configuration", config,
			saidBy(listing.said))
	}
	var started struct {
		Data []openCodePlugin `json:"data"`
	}
	if err := answer("started", "plugin.list", &started); err != nil {
		return home, err
	}
	home.plugins = started.Data
	if len(q.lacks(home)) > 0 {
		return home, nil
	}
	home.missing, home.denied = openCodeUnloaded(home.plugins, home.docs, loads)
	if p, stands := home.standsIn(); stands {
		return home, openCodeStopped{left: executorkeep.LeftOverrules, error: fmt.Errorf("would not read all of a run's own "+
			"configuration: %s; remove that plugin", p.inPlaceOf("OpenCode's own"))}
	}
	if out := home.readersOut(); len(out) > 0 {
		return home, openCodeStopped{left: executorkeep.LeftOverrules, error: fmt.Errorf("would not read all of a run's own "+
			"configuration: %s; remove that entry", strings.Join(out, "; "))}
	}
	var agent struct {
		Tag  string `json:"_tag"`
		Data struct {
			ID          string               `json:"id"`
			Steps       int                  `json:"steps"`
			Permissions []openCodePolicyRule `json:"permissions"`
		} `json:"data"`
	}
	code := listing.statuses["agent"]
	err := answer("agent", "agent.get", &agent)
	rules := agent.Data.Permissions
	place := slices.Index(rules, openCodeRunsPlace)
	home.steps = agent.Data.Steps
	switch {
	case code != 0 && err == nil && agent.Tag == "AgentNotFoundError":
		home.agentless = true
	case code == 0 && err != nil:
		return home, err
	case code == 0 && agent.Data.ID == openCodeAgent && place < 0:
		return home, errors.New("puts none of a run's own permission rules on its agent " + openCodeAgent +
			"; fix that opencode or its configuration")
	case code != 0 || agent.Data.ID != openCodeAgent:
		return home, fmt.Errorf("gave no rules of its agent %s for `opencode api agent.get` (exit %d%s), so the run cannot "+
			"keep a person's own permission rules; fix that opencode or its configuration", openCodeAgent, code,
			saidBy(listing.said))
	default:
		for i := range rules {
			rules[i].doc = "OpenCode's own rules for the agent " + openCodeAgent
		}
		home.before, home.after = rules[:place], rules[place+1:]
	}
	return home, nil
}

// unstarted is why no session in the box works, after "the box's OpenCode": its server ended
// by itself, never listened, or had not started its plugins when q's wait was over. WHICH
// PLUGIN IT IS, OPENCODE DOES NOT SAY: it names one it loads and none it waits for (read in
// 2.3.2 and 2.7.0), so every one the box brings is named, but for those q went without, and each
// address it asks for skills as it starts ([openCodeSkillAddresses]). Of the packages q waited for its
// log says more ([openCodeQuestion.uncome]).
func (q openCodeQuestion) unstarted(listing openCodeListing, docs []openCodePolicyDoc, loads map[string]openCodeLoad) error {
	ended, over := listing.statuses["ended"]
	_, listened := listing.statuses["listens"]
	why := fmt.Sprintf("had not started its plugins after %s, and every session there waits for them", q.times.listen)
	its := fmt.Sprintf("OpenCode was still starting the box's packages after %s", q.times.listen) // a package's
	switch {
	case over:
		why = fmt.Sprintf("ended by itself as it started (exit %d%s)", ended, saidBy(listing.said))
		its = "with the box's packages OpenCode " + why
	case !listened:
		why = fmt.Sprintf("did not start within %s%s", q.times.listen, saidBy(listing.said))
	}
	plugins := slices.Clone(listing.plugins)
	for _, d := range docs {
		for _, raw := range d.Info.Plugins {
			if name, err := openCodePluginNamed(raw); err == nil && !strings.HasPrefix(name, "-") &&
				!slices.ContainsFunc(q.without, func(p openCodeMissing) bool { return p.plugin == name }) {
				plugins = append(plugins, name)
			}
		}
	}
	var holds []string
	if len(plugins) > 0 {
		holds = append(holds, "the box brings the plugins "+words.And(plugins)+": remove or mend the one that never "+
			"finishes its setup, or that ends OpenCode")
	}
	if addresses := openCodeSkillAddresses(docs); len(addresses) > 0 && !over {
		holds = append(holds, strings.Join(addresses, ", ")+": remove an address that does not answer, since OpenCode "+
			"waits for it as it starts")
	}
	if !listened || len(holds) == 0 { // it loads a plugin only once it listens
		return errors.New(why + "; fix that opencode or its configuration")
	}
	packages := q.uncome(loads, its, over)
	if len(q.lacking) == 0 {
		packages = slices.DeleteFunc(openCodePackages(docs), func(p openCodeMissing) bool {
			return slices.ContainsFunc(q.without, func(gone openCodeMissing) bool { return gone.plugin == p.plugin })
		})
		for i := range packages {
			packages[i].why = its
		}
	}
	return openCodeStopped{left: executorkeep.LeftInvalid, plugins: listing.plugins, packages: packages,
		error: errors.New(why + "; " + strings.Join(holds, "; "))}
}

// openCodeSkillAddresses is each of docs that names an address in `skills`, with those. OPENCODE ASKS EACH
// BEFORE ANY SESSION STARTS: one that refuses costs itself alone, and one that never answers holds every
// session of the box (measured on 2.3.2 and 2.7.0). No other document can take one out again.
func openCodeSkillAddresses(docs []openCodePolicyDoc) []string {
	var said []string
	for _, d := range docs {
		var named []string
		for _, from := range d.Info.Skills { // a directory's path has no such scheme
			if at, err := url.Parse(from); err == nil && (at.Scheme == "http" || at.Scheme == "https") {
				named = append(named, from)
			}
		}
		if len(named) > 0 {
			said = append(said, d.Path+"'s skills name "+words.And(named))
		}
	}
	return said
}

// uncome is the packages q waited for that its run goes without, by what the server's log says of them
// ([openCodeLoad]): those that failed, the one it was fetching as the wait ran out, and those after
// that one, which it had not come to. Where it was fetching none, or ended, one of those that came
// holds or ends it as it starts, so they all go, with starting for why.
func (q openCodeQuestion) uncome(loads map[string]openCodeLoad, starting string, ended bool) []openCodeMissing {
	var gone, came []openCodeMissing
	fetching := ""
	for _, p := range q.lacking {
		load, logged := loads[p.plugin]
		switch {
		case load.failed:
			p.why = load.why
		case logged || ended:
			p.why = starting
			came = append(came, p)
			continue
		default:
			fetching = cmpOr(fetching, p.plugin)
			p.why = fmt.Sprintf("OpenCode was still fetching %s after %s", fetching, q.times.listen)
		}
		gone = append(gone, p)
	}
	if fetching == "" {
		gone = append(gone, came...)
	}
	return gone
}

// saidBy is what a server or a call that failed said, for the end of its exit.
func saidBy(said string) string {
	if said = strings.TrimSpace(said); said == "" {
		return ""
	}
	return fmt.Sprintf(": %q", firstLine(redact.Secrets(said), transcriptDetailLimit))
}
