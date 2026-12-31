package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/tomltext"
	"github.com/crewlet/crewlet/internal/words"
)

// A REPOSITORY'S CONFIGURATION MAY NOT CHANGE CREWLET'S OWN SERVER. Codex
// 0.171.0 merges a trusted project's `.codex/config.toml` key by key above the
// home's, where the run writes its servers, so any key of
// `[mcp_servers.crewlet]` there silently redirects, narrows or retimes the
// bridge (measured). No `-c` unsets a key, and a url there would put the run's
// token on argv. So the launch asks Codex itself for every layer it loads for
// the start directory ([codexGuardCommand]) and refuses the run where one other
// than the run's own holds the server's entry ([codexGuardVerdict]); the same
// answer says how much of a repository's instructions is read
// ([codexConfigRead.docLimit]), what switches the nested hook off
// ([codexHooksSwitchedOff]) and what the home's copy is written knowing.

// codexGuardAnswer is how long [codexGuardCommand] waits for its app-server's
// answer: as long as the run's script waits for its own to listen
// ([codexListenWait]), the same binary starting in the same box. It answered
// in under half a second when measured.
const codexGuardAnswer = codexListenWait

// codexGuardLimit is how long [codexGuardCommand] may take in all: twice an
// ask's wait and the 45 seconds Codex may take to end once told to (read,
// app-server-transport/src/transport/stdio.rs:168-182 at rust-v0.171.0), since
// it may ask of the start directory once more after the first, with ten to
// spare, so a slow answer about a login's organization, asked beside them,
// never costs the guard the one it has.
const codexGuardLimit = 2*(codexGuardAnswer+45*time.Second) + 10*time.Second

// codexGuarded is what the launch's guard learned ([codexGuard]).
type codexGuarded struct {
	// docLimit is the project_doc_max_bytes Codex reads for the start
	// directory ([codexConfigRead.docLimit]), and said what the run's error stream is to
	// say of it.
	docLimit int
	said     string
	// docNames is the names Codex reads one of the start directory's files by
	// past its own ([codexConfigRead.docNames]); docNamesUnread, that they are
	// not known.
	docNames       []string
	docNamesUnread bool
	// hooksOff is what switches the nested hook off ([codexHooksSwitchedOff]).
	hooksOff []string
	layers   codexLayers
	// memoryTool is whether a layer names the memory feature by its old name,
	// or one was not read, which the run then pins ([codexMemoryToolOff]).
	memoryTool bool
	// trusts is the setting by which the run's Codex trusts the start directory
	// ([codexTrusts]), "" where the launch does not say so ([codexStartAsked.keptOut]).
	trusts string
	// plugins is the marketplaces of the plugins the run's settings switch on.
	plugins []codexPluginMarket
}

// codexGuard refuses req's run where a layer of Codex's configuration other
// than the run's own holds the entry of one of Crewlet's own servers
// ([codexGuardVerdict]) or other instructions than the run's
// ([codexInstructed]), or Codex refuses the configuration as a whole, which
// its server would start without, on its defaults. WHERE THE ASK ITSELF FAILS,
// a run with none of Crewlet's servers starts on [codexProjectDocMaxBytes],
// saying so. home is the home's own configuration ([codexHomeConfig]).
func codexGuard(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, paths Paths,
	home string) (codexGuarded, error) {
	repos, err := repositoriesFound(ctx, box, paths)
	if err != nil {
		return codexGuarded{}, err
	}
	servers := crewletServers(req.MCPServers)
	config, err := codexConfigOver(home, codexConfigTOML(codexGuardServers(req, servers), ""), codexLayers{}, nil)
	if err != nil {
		return codexGuarded{}, err
	}
	if err = box.WriteFile(ctx, paths.CodexGuardConfig(), []byte(config)); err != nil {
		return codexGuarded{}, fmt.Errorf("executor: writing the configuration the launch asks Codex about: %w", err)
	}
	// A LOGIN SHELL WITH THE BOX'S BIN DIRECTORY FIRST AND THE RUN'S
	// ENVIRONMENT, as the run's wrapper starts its codex ([Runner.boxRelease]).
	opts := sandbox.ExecOptions{Env: req.Env, TimeoutSec: codexGuardLimit.Seconds()}
	mayTrust := !repos.holds(path.Join(paths.Home, codexWorkFolder))
	res, err := box.Exec(ctx, shellword.Login(codexGuardCommand(req, paths, mayTrust)), opts)
	said, ready := shellword.LoginSaid(res.Stdout)
	switch {
	case err != nil:
	case !ready:
		err = errors.New(loginShellEnded(ctx, box, paths, res, opts))
	case res.ExitCode != 0:
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		if len(servers) == 0 {
			return codexGuarded{docLimit: codexProjectDocMaxBytes, docNamesUnread: true, memoryTool: true, said: fmt.Sprintf("crewlet: the box's Codex could "+
				"not be asked which project_doc_max_bytes it reads for the start directory (%v), so each "+
				"repository's instructions are handed within its default, %d bytes", err, codexProjectDocMaxBytes)}, nil
		}
		return codexGuarded{}, fmt.Errorf("executor: asking the box's Codex which configuration it loads for the start directory: %w", err)
	}
	if strings.TrimSpace(said) == codexGuardNoCodex {
		return codexGuarded{docLimit: codexProjectDocMaxBytes}, nil
	}
	answered := codexGuardAnswers(said)
	read, managed := codexConfigAnswer(answered.own), codexConfigRead{}
	if read.Error != nil {
		return codexGuarded{}, fmt.Errorf("executor: Codex refuses the box home's configuration, ~/.codex/config.toml "+
			"with the layers it loads beside it for the start directory: %s", codexSaid(read.Error.Message, config))
	}
	out := codexGuarded{}
	unread := false
	if answered.organization != nil {
		managed = codexConfigAnswer(*answered.organization)
		if unread = managed.Result == nil; unread {
			// NO LOGIN IS NAMED: whether the home has one is Codex's to say, and
			// this ask failed.
			why := managed.silence()
			if managed.Error != nil {
				why = codexSaid(managed.Error.Message, "")
			}
			if managed.Error != nil && read.Result == nil && len(servers) > 0 {
				// A TOKEN IN THE RUN'S ENVIRONMENT signs the guard's own ask in
				// too, which then ends saying nothing (measured on 0.171.0 and
				// 0.179.0): the reason is the other ask's.
				return codexGuarded{}, fmt.Errorf("executor: the box's Codex loads no configuration, so the launch "+
					"cannot tell whether a repository changes Crewlet's own server: %s", why)
			}
			out.said = fmt.Sprintf("crewlet: which settings an organization manages for this run's Codex could not "+
				"be read (%s), so the launch goes on without knowing them; Codex starts no session while it cannot "+
				"load them itself", why)
		}
		read = read.withOrganization(managed)
	}
	if err = codexGuardVerdict(read, servers); err == nil {
		err = codexInstructed(read)
	}
	if err != nil {
		return codexGuarded{}, err
	}
	if start := answered.start; start != nil && read.undecided(start.dir()) {
		if why := start.keptOut(slices.Sorted(maps.Keys(req.MCPServers)), config); why != "" {
			out.said = strings.TrimSpace(out.said + "\n" + codexStartUnread(start.dir(), why))
		} else {
			read, out.trusts = start.read.withOrganization(managed), codexTrusts(start.at)
		}
	}
	out.docLimit, out.layers = read.docLimit(), read.layers()
	out.docNames, out.docNamesUnread = read.docNames()
	out.layers.read = out.layers.read && !unread
	out.memoryTool = !out.layers.read || read.names(codexMemoryTool)
	out.hooksOff = codexHooksSwitchedOff(read, answered.requirements, paths.CodexHome()+"/config.toml")
	if out.plugins, err = read.plugins(paths.Home); err != nil {
		return codexGuarded{}, err
	}
	return out, nil
}

// codexSaid is Codex's own words for refusing config, the guard's copy, on one
// line and WITHOUT THE VALUE IT QUOTES, one of the wrong kind that may be a
// credential, an address or an access token of its own. A place in the copy,
// whose lines are not the person's, reads as the home's file and the table
// there, and another file beside the copy as the home's it links to ([codexAside]).
func codexSaid(message, config string) string {
	said := strings.Join(strings.Fields(message), " ")
	said = codexQuoted().ReplaceAllString(said, "${1}…")
	said = codexPrivate().ReplaceAllString(said, "…")
	said = codexGuardHome().ReplaceAllStringFunc(said, func(at string) string {
		const file = "~/.codex/config.toml"
		place := codexGuardHome().FindStringSubmatch(at)
		if place[1] == "" {
			return "~"
		}
		n, _ := strconv.Atoi(place[2])
		lines := strings.Split(config, "\n")
		for _, line := range slices.Backward(lines[:min(n, len(lines))]) {
			if line = strings.TrimSpace(line); strings.HasPrefix(line, "[") {
				return file + ", " + line
			}
		}
		return file
	})
	return firstLine(said, transcriptDetailLimit)
}

// codexQuoted is a value as a refusal quotes one (measured on 0.171.0),
// codexPrivate an address or one of Codex's access tokens (`at-`, read in its
// login/src/auth/access_token.rs), which no redaction rule of ours knows, and
// codexGuardHome what stands for the box's home there ([codexAside]), with a place in the
// settings where it names one. Compiled at first use: every push's hook pays for what a
// package builds at init.
var (
	codexQuoted = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`((?:unknown variant|integer|floating point|boolean|character) )` + "`[^`]*`" + `|"(?:[^"\\]|\\.)*"`)
	})
	codexPrivate = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`[a-z][a-z0-9+.-]*://[^\s)\]]+|\bat-[A-Za-z0-9_-]{16,}`)
	})
	codexGuardHome = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`/[^\s` + "`" + `]*/tmp\.[[:alnum:]]+/box(/\.codex/config\.toml(?::(\d+)(?::\d+)?)?)?`)
	})
)

// CodexGuardSaid is what the launch's guard has the run's error stream say
// ([codexGuard]), printed by the run's script as it starts: empty for nothing.
func (p Paths) CodexGuardSaid() string { return p.WorkDir() + "/codex-guard-said" }

// codexGuardNoCodex is what [codexGuardCommand] prints in a box with no codex
// on its PATH: no verdict, left to the run's script, which refuses the box in
// its own words.
const codexGuardNoCodex = "crewlet: no codex"

// codexGuardServers is each of servers as the run's configuration writes it,
// at a URL that reaches nothing and holds no token, its headers dropped: the
// keys Codex merges a project's over are the run's, and nothing secret is
// written for the guard.
func codexGuardServers(req sandbox.RunRequest, servers []string) map[string]sandbox.MCPServer {
	out := make(map[string]sandbox.MCPServer, len(servers))
	for _, name := range servers {
		s := req.MCPServers[name]
		s.URL, s.Headers = "http://"+name+".invalid/", nil
		out[name] = s
	}
	return out
}

// CodexGuardConfig is where the launch writes the configuration its guard's
// Codex starts from ([codexGuard]), which the guard's shell moves into a home
// of its own ([codexAside]).
func (p Paths) CodexGuardConfig() string { return p.WorkDir() + "/codex-guard-config.toml" }

// codexGuardCommand is the shell asking Codex for every layer it loads in the start directory
// ([codexConfigAsk]): under a CODEX_HOME of its own ([codexAside]) holding [Paths.CodexGuardConfig] (the
// home's own configuration, whose `projects` say which project is trusted, with the run's servers). WHERE
// NO KEY SIGNS THE RUN IN ([codexMemoryStore]), it asks beside that under the home itself, made as the run's
// script makes it: Codex fetches an organization's settings by its login, which it alone knows where to find
// and which is never copied. NONE OF CREWLET'S SERVERS IS NAMED THERE: that home has no entry of theirs, and
// Codex starts under no flag for a server without an address. OF A START DIRECTORY WITH A `.codex` NOBODY
// DECIDED ABOUT, where the launch may trust it (start), it asks once more as one that is trusted, and which
// of the command rules there Codex can't read. A box with no codex prints [codexGuardNoCodex] alone.
func codexGuardCommand(req sandbox.RunRequest, paths Paths, start bool) string {
	q := shellword.Quote
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`PATH=%s:"$PATH"; export PATH`, q(paths.BinDir()))
	line(`gf=%s; gt=; trap 'rm -rf "$gt" "$gf"' EXIT`, q(paths.CodexGuardConfig()))
	line(`command -v codex > /dev/null || { echo %s; exit 0; }`, q(codexGuardNoCodex))
	line(`gt=$(mktemp -d) && mkfifo "$gt/in" || exit 1`)
	b.WriteString(codexAside(paths, ""))
	line(`gl=; [ -n "${%[1]s:-}" ] || { mkdir -p %[2]s && chmod 700 %[2]s || exit 1; gl=1; }`, codexKeyEnv, q(paths.CodexHome()))
	line(`[ -z "$gl" ] || { mkdir "$gt/login" && mkfifo "$gt/login/in" || exit 1; (`)
	line(`gt=$gt/login`)
	alone := req
	alone.MCPServers = nil
	b.WriteString(codexConfigAsk("CODEX_HOME="+q(paths.CodexHome())+" ", alone, codexGuardAnswer))
	line(`) & go=$!; }`)
	b.WriteString(codexConfigAsk(`CODEX_HOME="$gh" `, req, codexGuardAnswer))
	line(`gy=`)
	if start {
		line(`if %s && grep -q -F %s "$gt/%s"; then gy=1`, codexStartOwn, q(codexUndecided), codexConfigFile)
		line(`mkdir "$gt/start" && mkfifo "$gt/start/in" || exit 1`)
		line(`( gt=$gt/start`)
		b.WriteString(codexConfigAsk(`CODEX_HOME="$gh" `, req, codexGuardAnswer, codexTrustsHere()))
		line(`); fi`)
	}
	line(`[ -z "$gl" ] || { wait "$go"; cat "$gt/login/%s"; echo; echo %s; }`, codexConfigFile, q(codexOrganizationMark))
	line(`cat "$gt/%s"; echo`, codexConfigFile)
	line(`[ -z "$gy" ] || { printf '%%s\n"%%s"\n' %s "$gc"; cat "$gt/start/%s"; echo; echo %s`, q(codexStartMark), codexConfigFile,
		q(codexStartRulesMark))
	line(`for f in .codex/rules/*.rules .codex/rules/.*.rules; do [ ! -f "$f" ] || %s; done; }`,
		`CODEX_HOME="$gh" `+codexRulesRead(`"$f"`)+` || printf '%s\n' "$f"`)
	line(`echo %s; cat -- %s 2> /dev/null`, q(codexRequirementsMark), q(codexRequirementsFile))
	line(`exit 0`)
	return b.String()
}

// codexAside is the shell that moves the settings at "$gf" into a CODEX_HOME of their own,
// "$gh", in the caller's directory "$gt", for a Codex that is asked about them alone.
//
// WHAT THEY NAME BESIDE THEM STANDS THERE TOO, as a link: Codex reads a relative path from the real
// directory its config.toml lies in, and refuses the whole configuration for a file it doesn't find
// (measured, 0.180.0). So "$gt/box" stands for what that directory lies in, and there and in its
// `.codex` is each of the real one's whose name the settings hold. BUT NOTHING CODEX WRITES THERE
// ITSELF: its databases and its own skills it writes as it starts, and a sign-in it renewed there
// would be gone with the directory. So a directory it shares with the seat, the skills' or the
// plugins', is one of its own there. also is another file whose names count, in the shell's words.
func codexAside(paths Paths, also string) string {
	own, shared := []string{`"$gh"/skills/.system`}, []string{"skills"}
	for _, name := range slices.Concat(codexFolderScope.Folder.Own, codexDotNames) {
		dir, _, below := strings.Cut(name, "/")
		if name == ".*" || dir == "**" {
			continue
		}
		own = append(own, `"$gh"/`+name)
		if below && !slices.Contains(shared, dir) {
			shared = append(shared, dir)
		}
	}
	home := shellword.Quote(paths.CodexHome())
	made, filled := "", ""
	for _, dir := range shared {
		made += ` "$gh/` + dir + `"`
		filled += `; beside ` + home + `/` + dir + ` "$gh/` + dir + `"`
	}
	return `gh=$gt/box/.codex; mkdir -p` + made + ` && mv -f "$gf" "$gh/config.toml" && bt=$(cat "$gh/config.toml"` + also + `) || exit 1
beside() { for be in "$1"/* "$1"/.[!.]*; do bn=${be##*/}; case $2/$bn in ` + strings.Join(own, "|") + `) continue ;; esac
  case $bt in *"$bn"*) [ ! -e "$be" ] || [ -e "$2/$bn" ] || ln -s "$be" "$2/$bn" ;; esac; done; }
beside ` + home + `/.. "$gt/box"; beside ` + home + ` "$gh"` + filled + `
`
}

// codexConfigAskID is the id [codexConfigAsk] asks by, which its answer names.
const codexConfigAskID = "2"

// codexConfigFile is the file [codexConfigAsk] leaves its answer in.
const codexConfigFile = "out"

// codexConfigAsk is the shell asking Codex, as an app-server of its own over
// stdio, for the configuration it settles on in the start directory and every
// layer of it (`config/read` with its layers): under env (assignments, each
// followed by a space) and req's `-c` posture, fetching nothing
// ([codexPluginsUnfetched]), waiting at most wait. The
// caller's $gt names a directory of its own that holds the fifo `in`, and gets
// what the server said in [codexConfigFile], and last there the exit status of
// one that ended with no answer inside wait ([codexConfigRead.Ended]). flags is
// more of its arguments, in the shell's words, which may name the start
// directory as "$gc" ([codexTrustsHere]).
func codexConfigAsk(env string, req sandbox.RunRequest, wait time.Duration, flags ...string) string {
	q := shellword.Quote
	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"crewlet","version":"1"}}}`
	initialized := `{"jsonrpc":"2.0","method":"initialized"}`
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(codexHere)
	// Made before Codex starts, as [copilotPointScript] makes Copilot's.
	line(`: > "$gt/%s" || exit 1`, codexConfigFile)
	line(`%scodex app-server %s < "$gt/in" > "$gt/%s" 2> /dev/null &`, env, strings.Join(append(append(codexPosture(req), codexPluginsUnfetched), flags...), " "),
		codexConfigFile)
	line(`gp=$!`)
	line(`trap '' PIPE`)
	line(`exec 3> "$gt/in"`)
	line(`printf '%%s\n' %s %s "{\"jsonrpc\":\"2.0\",\"id\":%s,\"method\":\"config/read\",\"params\":{\"includeLayers\":true,\"cwd\":\"$gc\"}}" >&3`,
		q(initialize), q(initialized), codexConfigAskID)
	turns := int(wait.Seconds()) * 10
	line(`gn=0; while [ "$gn" -lt %d ] && kill -0 "$gp" 2> /dev/null && ! grep -q -F '"id":%s' "$gt/%s"; do gn=$((gn + 1)); sleep 0.1; done`,
		turns, codexConfigAskID, codexConfigFile)
	line(`exec 3>&-`)
	line(`kill "$gp" 2> /dev/null; wait "$gp" 2> /dev/null; gs=$?`)
	line(`[ "$gn" -ge %[1]d ] || grep -q -F '"id":%[2]s' "$gt/%[3]s" || printf '\n{"id":%[2]s,"ended":%%d}\n' "$gs" >> "$gt/%[3]s"`,
		turns, codexConfigAskID, codexConfigFile)
	return b.String()
}

// codexConfigRead is the part of Codex 0.171.0's `config/read` answer the
// guard reads (measured): every layer Codex loads for the start directory, or
// its words for refusing them.
type codexConfigRead struct {
	ID     json.RawMessage `json:"id"`
	Result *struct {
		Layers []codexConfigLayer `json:"layers"`
		Config codexSettled       `json:"config"`
	} `json:"result"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
	// Ended is the exit status of a Codex that ended before it answered,
	// [codexConfigAsk]'s own word and none of Codex's.
	Ended *int `json:"ended"`
}

// silence says why r holds no answer.
func (r codexConfigRead) silence() string {
	if r.Ended != nil {
		return fmt.Sprintf("it ended with exit status %d before it answered", *r.Ended)
	}
	return "it gave no answer within " + codexGuardAnswer.String()
}

// codexConfigLayer is one layer, named by its kind and file, with its own
// configuration and the reason one is not loaded (an untrusted project's).
type codexConfigLayer struct {
	Name struct {
		Type           string `json:"type"`
		File           string `json:"file"`
		DotCodexFolder string `json:"dotCodexFolder"`
	} `json:"name"`
	Config struct {
		MCPServers codexTable `json:"mcp_servers"`
		// The two the run's copy of the home's is written knowing
		// ([codexLayers]).
		ShellPolicy json.RawMessage `json:"shell_environment_policy"`
		Analytics   json.RawMessage `json:"analytics"`
		// What a layer over the home's has in the place of the run's own.
		Instructions json.RawMessage `json:"developer_instructions"`
		// The plugins it switches on or off, and the marketplaces it adds ([codexConfigRead.plugins]).
		Plugins codexTable `json:"plugins"`
		Markets codexTable `json:"marketplaces"`
		codexSettled
	} `json:"config"`
	DisabledReason string `json:"disabledReason"`
}

// codexSettled is the settings the guard reads both as one layer has them and
// as Codex settles them: how much of a repository's instructions it takes, and
// what can switch the run's nested hook off, the two names of the hooks feature
// and each hook's state.
type codexSettled struct {
	DocLimit json.RawMessage `json:"project_doc_max_bytes"`
	DocNames json.RawMessage `json:"project_doc_fallback_filenames"`
	Features codexTable      `json:"features"`
	Hooks    codexTable      `json:"hooks"`
}

// codexTable is a table of Codex's settings by its keys, empty where what stands
// there is none: A LAYER CODEX DOES NOT LOAD MAY HOLD ANYTHING, and comes with the
// answer as it is written (measured on 0.180.0).
type codexTable map[string]json.RawMessage

// UnmarshalJSON never fails, so no layer costs the guard the answer.
func (t *codexTable) UnmarshalJSON(raw []byte) error {
	var held map[string]json.RawMessage
	if json.Unmarshal(raw, &held) != nil {
		held = nil
	}
	*t = held
	return nil
}

// table is the table t holds at key.
func (t codexTable) table(key string) codexTable {
	var held codexTable
	_ = held.UnmarshalJSON(t[key])
	return held
}

// says reports whether t sets key to anything.
func (t codexTable) says(key string) bool { return len(t[key]) > 0 && string(t[key]) != "null" }

// codexRequirementsFile is the machine's requirements Codex 0.171.0 reads,
// its top-level `allow_managed_hooks_only` running managed hooks alone (read
// in its ConfigRequirementsToml; root's alone to write, so not measured). The
// Codex home's own requirements.toml is not read (measured).
const codexRequirementsFile = "/etc/codex/requirements.toml"

// The marks between the parts of what [codexGuardCommand] prints, each on a line of its own: after the
// answer under the box's own home, before what was asked of the start directory as a trusted one, before
// its command rules, and before [codexRequirementsFile].
const (
	codexOrganizationMark = "crewlet-codex-organization"
	codexStartMark        = "crewlet-codex-start"
	codexStartRulesMark   = "crewlet-codex-start-rules"
	codexRequirementsMark = "crewlet-codex-requirements"
)

// codexGuardAnswered is those parts, organization and start nil where nobody asked.
type codexGuardAnswered struct {
	organization *string          // the answer under the box's own home
	own          string           // the one under the guard's
	start        *codexStartAsked // what was asked of the start directory as a trusted one
	requirements string           // the machine's
}

// codexGuardAnswers is the parts of out, what [codexGuardCommand] printed.
func codexGuardAnswers(out string) codexGuardAnswered {
	var parts codexGuardAnswered
	if own, rest, asked := strings.Cut(out, "\n"+codexOrganizationMark+"\n"); asked {
		out, parts.organization = rest, &own
	}
	out, parts.requirements, _ = strings.Cut(out, "\n"+codexRequirementsMark+"\n")
	own, start, asked := strings.Cut(out, "\n"+codexStartMark+"\n")
	if parts.own = own; asked {
		at, rest, _ := strings.Cut(start, "\n")
		answer, rules, _ := strings.Cut(rest, "\n"+codexStartRulesMark+"\n")
		parts.start = &codexStartAsked{at: at, read: codexConfigAnswer(answer),
			rules: strings.FieldsFunc(rules, func(r rune) bool { return r == '\n' })}
	}
	return parts
}

// codexHookFeatures is the two names Codex 0.171.0 reads its hooks feature
// by, either false switching every hook off (measured).
var codexHookFeatures = []string{"codex_hooks", "hooks"}

// codexHooksSwitchedOff is each file and key by which read or requirements, the
// machine's file, switches the run's nested hook off: a hooks feature false in the
// configuration Codex settles on, named by the highest loaded layer setting
// it (a trusted project's counts), or the hook's own state `enabled = false`
// in a loaded layer other than a project's, which Codex ignores there
// (measured), or the machine's requirements running managed hooks alone.
// home names the layer the guard's own home stands in for, the box home's
// file.
func codexHooksSwitchedOff(read codexConfigRead, requirements, home string) []string {
	var said []string
	var machine struct {
		ManagedHooksOnly *bool `toml:"allow_managed_hooks_only"`
	}
	if err := tomltext.Decode(requirements, &machine); err == nil && machine.ManagedHooksOnly != nil && *machine.ManagedHooksOnly {
		said = append(said, codexRequirementsFile+" sets allow_managed_hooks_only = true, which runs the "+
			"machine's managed hooks alone")
	}
	if read.Result == nil {
		return said
	}
	file := func(i int) string {
		if layer := read.Result.Layers[i]; layer.Name.Type != "user" {
			return layer.file()
		}
		return home
	}
	for _, feature := range codexHookFeatures {
		if string(read.Result.Config.Features[feature]) != "false" {
			continue
		}
		for i, layer := range read.Result.Layers {
			if layer.DisabledReason == "" && layer.Config.Features.says(feature) {
				said = append(said, fmt.Sprintf("%s sets features.%s = false", file(i), feature))
				break
			}
		}
	}
	for i, layer := range read.Result.Layers {
		enabled := layer.Config.Hooks.table("state").table(codexNestedHookKey)["enabled"]
		if string(enabled) == "false" && layer.DisabledReason == "" && layer.Name.Type != "project" {
			said = append(said, fmt.Sprintf("%s sets hooks.state.%q.enabled = false", file(i), codexNestedHookKey))
		}
	}
	return said
}

// codexGuardVerdict refuses the run where read holds a layer Codex loads, other than the run's
// own file (`user`) or its command line (`sessionFlags`), holds the entry of
// one of servers, any key of it, an empty one included: a project's (a
// parent's counts), the system's, a managed one. A layer Codex does not load
// (an untrusted project's) and another server's entry start the run. AN
// ANSWER WITHOUT LAYERS REFUSES IT: Codex lists the run's own at least, so a
// release that does not is one the guard cannot hold to the rule.
func codexGuardVerdict(read codexConfigRead, servers []string) error {
	if len(servers) == 0 {
		return nil
	}
	if read.Result == nil || len(read.Result.Layers) == 0 {
		why := "its answer lists none"
		if read.Result == nil {
			why = read.silence()
		}
		return fmt.Errorf("executor: the box's Codex gave no layers of its configuration for the start directory "+
			"(config/read: %s), so the launch cannot tell whether a repository changes Crewlet's own "+
			"server; the box's codex must be Codex %s, which answers it", why, codexFloor())
	}
	var said []string
	var entries []words.Said
	for _, layer := range read.Result.Layers {
		if layer.DisabledReason != "" || layer.Name.Type == "user" || layer.Name.Type == "sessionFlags" {
			continue
		}
		file := layer.file()
		for _, name := range servers {
			raw := layer.Config.MCPServers[name]
			if !layer.Config.MCPServers.says(name) {
				continue
			}
			entry := words.Said("[mcp_servers." + name + "]")
			if !slices.Contains(entries, entry) {
				entries = append(entries, entry)
			}
			var keys map[string]json.RawMessage
			if json.Unmarshal(raw, &keys) != nil || len(keys) == 0 {
				said = append(said, fmt.Sprintf("%s holds %s as %s", file, entry, codexShown(raw)))
				continue
			}
			for _, key := range slices.Sorted(maps.Keys(keys)) {
				said = append(said, fmt.Sprintf("%s sets mcp_servers.%s.%s = %s in %s", file, name, key,
					codexShown(keys[key]), entry))
			}
		}
	}
	if len(said) == 0 {
		return nil
	}
	return fmt.Errorf("executor: a repository's configuration may not change Crewlet's own server, which the "+
		"run's notes and tools go through, and Codex ranks it above the run's own: %s; remove %s from that "+
		"configuration", strings.Join(said, "; "), words.And(entries))
}

// codexInstructed refuses a run whose instructions a layer over the home's, where a launch writes them,
// has others in the place of (measured, 0.180.0, a trusted start directory's): one the home itself trusts,
// or a managed file. Its agent would not know who it is, and nothing would say so.
func codexInstructed(read codexConfigRead) error {
	if read.Result == nil {
		return nil
	}
	for _, layer := range read.Result.Layers { // the highest first
		if layer.Name.Type == "user" {
			break
		}
		if layer.DisabledReason == "" && layer.instructs() {
			return fmt.Errorf("executor: %s sets %s, which Codex puts in the place of the run's own, which say who its "+
				"agent is and how it works; remove it there, or write it in an AGENTS.md", layer.file(), codexInstructionsKey)
		}
	}
	return nil
}

// instructs reports whether l sets the instructions a run starts with.
func (l codexConfigLayer) instructs() bool {
	return len(l.Config.Instructions) > 0 && string(l.Config.Instructions) != "null"
}

// codexConfigAnswer is the `config/read` answer out, an app-server's stdout,
// holds, its result or its refusal; one with neither where it holds none, with
// how the server ended where it did.
func codexConfigAnswer(out string) codexConfigRead {
	var read codexConfigRead
	for l := range strings.SplitSeq(out, "\n") {
		var r codexConfigRead
		if json.Unmarshal([]byte(l), &r) == nil && string(r.ID) == codexConfigAskID && (r.Result != nil || r.Error != nil || r.Ended != nil) {
			read = r
		}
	}
	return read
}

// docLimit is the project_doc_max_bytes r gives the start directory, its
// effective configuration's, the home's or a trusted start directory's setting
// where one sets it and Codex's 32768 where none does (measured on 0.171.0);
// [codexProjectDocMaxBytes] where r holds no whole number of bytes, as for no
// answer.
func (r codexConfigRead) docLimit() int {
	var n *int
	if r.Result == nil || json.Unmarshal(r.Result.Config.DocLimit, &n) != nil || n == nil || *n < 0 {
		return codexProjectDocMaxBytes
	}
	return *n
}

// docNames is the project_doc_fallback_filenames r gives the start directory,
// and whether they are not known: r holds no answer, or no list of names.
func (r codexConfigRead) docNames() ([]string, bool) {
	if r.Result == nil {
		return nil, true
	}
	var names []string
	if raw := r.Result.Config.DocNames; len(raw) > 0 && json.Unmarshal(raw, &names) != nil {
		return nil, true
	}
	return names, false
}

// codexShown is a value of a layer's configuration as the refusal shows it:
// compact JSON on one line, cut short.
func codexShown(raw json.RawMessage) string {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return firstLine(string(raw), 200)
	}
	return firstLine(b.String(), 200)
}
