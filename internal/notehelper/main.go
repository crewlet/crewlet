// Command notehelper hands a person's notes to a harness that has neither a
// hook route nor a plugin to take them: a small static program the engine
// writes into the box beside the harness at each launch, and the run's script
// starts before the harness and stops with it.
//
//	notehelper -adapter codex-app-server -socket $RUN/codex.sock \
//	    -thread-file $RUN/thread.id -notes-env CREWLET_NOTES_URL \
//	    -step-cap 200 -cap-marker $RUN/capped \
//	    -skills-env CREWLET_SKILLS_URL -skills-dir $CODEX_HOME/skills \
//	    -skill-digest crewlet:deploy=<sha256 hex>
//
// Beside the notes it bounds a turn, reports skill loads and tells what hooks
// kept from the model (codexkept.go), for a harness that does none of it
// itself; each part runs only where its flags ask.
//
// or, for a harness whose hook runs it once per firing (once.go):
//
//	notehelper -adapter muse-hook -config $RUN/muse-take.json -slot 1
//	notehelper -adapter grok-hook -config $RUN/grok-take.json
//
// # What it does
//
// It polls the bridge's notes route OUTBOUND, as OpenCode's plugin does
// (internal/sandbox/executor's opencode_steer.js; internal/api/mcpbridge's
// SteerPattern), and hands each note it is served, oldest first, to the
// harness through the ADAPTER -adapter names. The loop, its pauses and its
// shutdown are the helper's and name no harness ([harness]); an adapter is
// one harness's way in. A later harness with neither route adds an adapter,
// never a second program.
//
// # It confirms nothing
//
// The helper never posts the route's read. The engine confirms a note from the
// harness's own record of the run (internal/sandbox/executor's
// recordConfirmer), never from the helper's word, so there is one confirm
// path. A note the harness refused is logged and handed over again on a later
// poll (the bridge serves it until the run's record shows it); one it took is
// not asked for again, since the cursor passes it.
//
// # The routes are secrets
//
// The notes, skill and hold routes carry the run's bridge token in their paths
// (mcpbridge.SteerURL, mcpbridge.SkillURL, mcpbridge.HoldURL), so each is read
// from the variable -notes-env, -skills-env or -hold-env or the file -hold-file
// names, never from the command line, which any process in the box reads, and
// never printed: an error names the route, never its address ([route.scrub]).
//
// # When it polls
//
// Only while the harness takes a note now ([harness.ready]: for Codex, a turn
// in flight), as OpenCode's plugin polls only while its session runs: a note
// served after the run's last turn waits on the run's record for its review,
// never in the helper. The pauses are the plugin's: a failed poll or refused
// note waits a second, doubling to thirty, reset by the next success, and a
// poll that handed nothing over starts the next no sooner than a second after
// it began, so no answer makes the helper loop.
//
// # The step cap
//
// -step-cap N ends a run that goes on past its Nth model response, counted
// over all its turns, a note's included, and never a context compaction's: the
// adapter counts the responses ([events]), and once the turn shows it goes on
// the helper writes -cap-marker, by a rename, and then interrupts the turn
// ([stepCap]); a turn started after that is interrupted as it starts. An Nth
// response that called no tool may be the answer, so it fires nothing.
// The marker says the cap fired, never that a turn was cut short: one may
// complete before the interrupt reaches it, and the run reads its cap only
// where its record says the interrupt aborted it. An interrupt that fails is
// asked again at the turn's next item or response. -interrupt-once stands in
// for a helper that ended before its turn did: it joins, interrupts the turn
// in flight and exits, saying whether it cut one short, and the run's guard
// stops the harness where it did not, so killing the helper never leaves a
// turn without its bound.
//
// # Skill loads
//
// With -skills-env, -skills-dir and a -skill-digest per skill the helper
// reports each load of one of the run's skills to the skill route, as
// OpenCode's plugin does ([reporter]): a load is what the adapter can prove the
// model read whole as the runner installed it (for Codex, a command whose
// output's SHA-256 is the one -skill-digest names for that SKILL.md, on the
// command line the runner fixed before the model ran, [appServer.completed]),
// and nothing else is one, so the bridge's guard fails closed on everything
// the helper cannot prove.
//
// # Once per firing
//
// A harness whose hooks run a program (Muse Code's, Grok Build's) runs the
// helper once per firing instead (once.go): it takes the run's notes over the
// bridge's steer_take, hands the answer over through the adapter, and exits 0
// whatever happened, so a firing never stops the harness; a take the harness
// never got is told again. A run continuing a Codex session runs it as
// codex-renew (codexrenew.go; below), then codex-resume (codexresume.go); a
// Codex run on an API key runs it as codex-sign-in first (codexsignin.go),
// every one as codex-hooks before its server starts (codexhooks.go), after
// codex-plugins where it has plugins (codexplugins.go), and codex-memories
// waits for Codex's memory (codexmemories.go).
//
// # Checkouts in the workspace
//
// Every clone goes into the box's workspace W, wherever the run's harness
// starts, and none loads of it all that a session started in it would, so the
// helper hands each checkout directly under W (a directory or a link to one,
// holding .git, its name with no leading dot or control character) its
// instructions and skills once its clone has finished (checkoutclone.go;
// checkout.go) and its skills
// and the names of its files left out fit what the firing has left, else at a
// later firing. Its logic names no harness; a runner gives it a spec:
//   - `instructions`: slots, in order, within `limit`, the harness's own bound
//     in bytes on what a session started in the checkout reads of them (Codex:
//     project_doc_max_bytes), omitted for a harness with none, a file the limit
//     cuts spending all of it; `firingLimit`, a nested firing's bound on its
//     checkouts' files, each framed, those that fit handed whole, the rest left
//     out whole and named for the model (Grok and Pi set none). A list of file
//     names relative to a checkout's root hands its first regular file (Codex:
//     [["AGENTS.override.md","AGENTS.md"]]). A tree, {"tree": <dir>, "suffix":
//     <s>, "form": <harness>, "scoped": {"keys": [...], "whole": [...]}}, hands
//     each file below dir whose name ends in s, whole, apart by a blank line,
//     walked depth first, a directory's entries by name in byte order, a file
//     link followed while it stays in the checkout, and `scoped` leaving out a
//     file its harness loads only lazily, on a path its frontmatter names:
//     frontmatter is a line `---` first, after an optional BOM, to the next
//     `---` line, and the first of keys present in it holds an entry outside
//     whole. Each form is its harness's walk of .claude/rules (measured).
//     `copilot` (1.0.129): s in any case, dot entries skipped, a directory link
//     never followed; keys read as its line reader reads them, a case-exact
//     `<key>:` line, indentation trimmed, whose value, split on `,` or read as
//     `[a, b]`, quotes trimmed, is the entries. `claude` (2.1.310): s in its
//     own case, dot entries walked, a directory link, dir itself included,
//     followed while it stays in the checkout, each directory once, an empty
//     file skipped; frontmatter read as YAML, a file whose frontmatter is not
//     valid YAML left out (it never loads), a key's value a string or a list's
//     strings, split on `,`, trimmed, its other entries and another kind
//     holding none. `qwen` (0.28.4, .qwen/rules): as `claude`, but no link
//     followed at all, each file's body without frontmatter or HTML comments,
//     none if empty, and `paths` read as Qwen Code reads them (qwenrule.go).
//     `grok` (1.0): files directly in dir, dot files too, s in any case, a file
//     link inside followed, none scoped. `agy` (1.5.30): as `grok`, s
//     case-exact, no link, a file only if always_on (agyrule.go).
//     A tree past 8 directories deep, 1,024 entries or 32 MiB is left out
//     whole, said, though Copilot walks 9 levels and Claude Code 10 at least
//     (measured). Names as {"names": [...],
//     "inside": true} follow a link only inside the checkout, "once" on
//     either kind hands no file an earlier slot did, by real path (Grok's),
//     and names' "skipBlank" skips a blank file (Kimi's);
//     `importInstructions` for a harness that reads them itself (Claude Code):
//     each file one `@<path>` import, or its text below `linked` for a
//     checkout linked from elsewhere, listed in state/add-dirs
//     (checkoutimport.go);
//   - `skillDirs`: the checkout's skill directories, an earlier one winning a
//     name (Codex: [".codex/skills",".agents/skills"]), each skill a
//     directory directly in one. {"dir": <d>, "recursive": true} walks d as
//     Pi 1.6.0 does (measured): a directory holding SKILL.md is a skill and
//     ends the descent, dot directories and node_modules are skipped, and a
//     skill reached twice, by real path, is copied once, and of two of one
//     name, the first, the other left out, said; past 8 directories deep,
//     4,096 directories read or 1,024 skills it is left out whole, said. Pi
//     also follows a link out of the checkout, lists a loose root `.md` skill,
//     and honours .gitignore, .ignore and .fdignore; the walk does none of
//     these. As Grok 1.0 walks: "through" on below a skill, "every" into
//     dot directories and node_modules, "depth" N no deeper (6 for Grok and
//     OpenCode);
//     {"dir": <d>, "commands": true} each `*.md` directly in d, dot files
//     too, as a skill named by its file less `.md`. Grok follows a link out
//     too; the walks do not;
//   - `listedAs`: a harness's listing rule, "grok" (Grok 1.0's,
//     checkoutgrok.go), "kimi" (Kimi 2.7.2's, kimirepo.go), "opencode"
//     (OpenCode 2.3.2's, opencoderepo.go) or "muse" (Muse 1.4.25's,
//     checkoutmuse.go); a home skill (of `skills` or `homeSkills`) taking a
//     copy's listed name leaves it out, said (checkouthomeskills.go); Muse
//     lists a plugin's skill as `plugin:<id>:<skill>`, no copy's (rows p1-p3);
//   - `skills`: the run's skills directory each skill is copied into whole,
//     links followed while they stay in the checkout, within one firing's
//     bound, as `<tag>:<skill>` (`skillSep` `-` joining them for Qwen Code,
//     whose runner names its own skills so; at most 64 characters) with its
//     frontmatter's name rewritten to that, never over one already there, built in
//     state/staging (or, where the state is on another filesystem than the
//     skills, beside the skills directory's real path), outside every skills
//     directory, and moved into place by one rename replacing nothing;
//     `copied`: the file each copy is listed in before it is written, and off
//     again where it never lands, for the runner's next launch to remove
//     (checkoutcopy.go); `share`: how a copy is held beside a directory
//     other runs use (copyshare.go); `reserved`: the tags no checkout takes
//     (the seats' namespace; Muse's `bundled`, `plugin`: rows p2, p5). A tag
//     is the checkout's name lower-cased, a byte outside [a-z0-9] a hyphen,
//     `-2`, `-3`... where taken.
//
// checkout-launch runs once, before the harness: its -config is the spec with
// `workdir` (W), `state` (the run's checkout state, remade per run), `agents`
// (the file it replaces with a section per checkout, "for `<name>` with root <path>" and
// its instructions, which the runner places where its harness reads them) and
// `first` (the repositories the run pushes to, handed first; the rest by name),
// and `nestedSkillsOnly` for a nested adapter that hands no instructions (its
// spec names none). Its `budget` (Hermes's, hermesrepo.go, needing `gated`;
// Muse's, checkoutmuse.go) bounds the sections with what loads beside them;
// `skipped` lines go to the skip log; `repoConfig` gates roots
// (checkoutrepoconfig.go), or a start in a checkout (copilotstart.go:
// checkout-start prints it if its config loads, copilot-held judges it mid-run,
// copilot-untrust ends its trust; claudestart.go: claude-sign-in, claude-change,
// claude-distrust, claude-plugins; claudelaunch.go: claude-launch, every start's).
// It keeps what it handed in state/launched.json, for
// copilot-launch (copilotrepo.go). It writes state/nested.json, the -config of
// the harness's nested adapter, which the run's post-tool hook runs after each
// of the main loop's tool calls: it claims each checkout that appeared since,
// once, under state's lock, copies its skills, and writes in its harness's
// shape what the harness does not load itself: codex-nested the instructions
// and the skills' listing (name, description, the copy's SKILL.md) as its
// hook's context; claude-nested the listing alone, and nothing for a subagent's
// call; qwen-nested each instruction file and rule framed as Qwen Code frames a
// context file, then the listing; grok-nested each file as Grok's
// `## From: <path>` within its hook cut of 10,000 code points, checkouts whole
// while they fit, the rest named by path; agy-nested each in agy's
// `<RULE[path]>`, as a system message; muse-nested as codex-nested in Muse's
// rules-file wrap, in its 16,384-byte hook bound, main loop only (muserepo.go);
// pi-nested as codex-nested with each file in Pi's
// `<project_instructions path=...>`, on stdout for the run's extension to add
// to the tool's result (Pi lists no skill it did not start with and loads
// instructions only as it starts, measured on 1.6.0), within -room (pirepo.go);
// copilot-nested the listing alone, added the same way; kimi-nested as
// pi-nested, for Kimi's `<!-- From: ... -->`, steered in by the run's driver;
// opencode-nested as pi-nested, after OpenCode's `Instructions from: <path>`. A
// nested hook only adds to the launch: a run whose settings switch it off
// starts, its skip log saying so once; only losing a contract hook (notes,
// skill loads) refuses. Grok's stays registered, as Grok 1.0 skips it itself
// (measured). A harness taking checkouts adds a nested adapter, never a second
// core; its runner holds the home file and the copies
// (internal/sandbox/executor's checkoutHome). What a nested firing leaves out
// (a skill whose name the home's skills hold, one that leads out of its
// checkout, a tree past a bound) is a line each on its stderr, in its answer,
// and in state/skipped under the lock, which the runner's script prints to the
// run's error stream once the harness has stopped, since no harness shows a
// hook's stderr; checkout-launch's stderr is the run's own. The runner's
// restore marks the state ended, after which a firing claims nothing. A killed
// run's log is dropped unprinted by the next gate (its lines were in its
// firings' answers).
//
// # A continued Codex session's standing instructions
//
// Codex records the client's developer_instructions once, in the developer
// message its first turn's context opens with, and a resume replays that
// message from the rollout: the resumed thread's configuration never reaches
// the model again, whether config.toml's or thread/resume's
// developerInstructions (both measured on 0.171.0 through the app-server: a
// resume records only world-state changes, and the client's instructions are
// none). turn/start sets only a collaboration mode's instructions, another
// section, and `exec --remote`, which drives the run, resumes with the thread
// id alone. So codex-renew, run by the session gate before the app-server
// starts, rewrites each item the rollout records them in (content kind
// generic.developer_instructions, at any depth: a compaction's replacement
// history too) to the run's text, every other line byte for byte, its line
// count kept, by a rename over the file. A rollout recording none, which
// resumed would hand the model no standing instructions at all, is refused, and
// the run starts a session of its own.
//
// # The Codex bridge check
//
// A Codex run's script runs the helper once as codex-bridge (codexbridge.go)
// after its app-server listens and before `codex exec` starts the thread, and
// the run does not start unless it exits 0. Codex 0.171.0 hands its model a
// server's tools in namespace `mcp__<server>`, the server's name cleaned (each
// character outside [A-Za-z0-9_] made `_`, no prefix where it then opens with
// `mcp__`), under each tool's cleaned name. Two servers whose namespaces clean
// alike BOTH get a hashed namespace; of two tools whose namespace and name
// join to one spelling, one is hashed (codex-rs/codex-mcp/src/tools.rs). So a
// server `mcp__crewlet` or `mcp::crewlet` from any layer renames the engine's
// own `mcp__crewlet` namespace, and a server `crewle` listing `tsubmit_work`
// renames its `submit_work` to `submit_work_<hash>` (measured), each unseen. The
// helper reads Codex's effective configuration with its layers (config/read, from
// the thread's working directory) and the tools of the bridge and of each server
// whose namespace could spell one of them (mcpServerStatus/list by `serverName`,
// which starts that server alone; of all where a plugin may be on), names them
// as Codex does, and refuses whatever would hide or rename a bridge's tool,
// naming the server and its layer ([bridgeRefusals], [placeRefusals]), and each
// feature that could ([codexRenamingFeatures]), which the run pins off where no
// managed layer turns it on.
//
// # A rollout a person's Codex compressed
//
// Codex 0.171.0 behind its local_thread_store_compression feature, a person's
// opt-in left as it is, compresses at its start each rollout untouched for 7
// days to `<name>.zst` beside it, and writes it plain again before appending
// to it. The gate's cut and renew, the run's start in the rollout and every
// pack read the plain file before Codex runs, so codex-materialize writes
// plain, first, every compressed rollout of the thread under -sessions as
// Codex would ([materializeRollout]).
//
// # Exit
//
// Serving a harness, 0 on SIGTERM or SIGINT and once its connection closes; 1
// when the harness cannot be reached; 2 for a command line or environment it
// cannot run with; checkout-launch exits 1 where it wrote no instructions,
// codex-renew where it renewed none, codex-hooks where Codex listed none,
// codex-sign-in, codex-bridge and codex-resume where the run may not start or
// it cannot tell, codex-settle, codex-end-work and codex-memories where they
// cannot tell what still runs, copies-retake where it could not look,
// settings-back where it could not tell (10 for a copy to change, 11 for one to
// go), muse-approved where Muse Code saved no approval, codex-hold and
// hermes-hold 3 where the harness's server is gone with the work the run held
// or takes no dial, hold-stdio 1 where it cannot tell the plugin the run ends,
// codex-materialize where a compressed rollout is left, agy-save where it wrote
// no store, repo-config where it printed no trust. A route that refuses the
// helper (401 or 404: its token no longer resolves, or no such route) ends only
// what that route is for, logged: the notes route its polls, the skill route
// its reports. -interrupt-once exits 0 once it interrupted the turn in flight,
// 3 where none was, 1 where it cannot tell; codex-alive 0 where a dial is
// taken, 3 where it is refused or the socket is gone, 1 where it cannot tell.
// Errors go to stderr.
//
// # Its builds
//
// Built per box arch wherever the engine is built, never committed: the
// release archives carry the builds beside the binary, the image under
// /usr/local/share/crewlet, and the engine reads the one for a box's arch at
// each launch (./helperbuild has the recipe, internal/sandbox/executor where
// it looks). Beyond the standard library it links what #1818 forbids
// hand-rolling: golang.org/x/net/websocket, github.com/klauspost/compress/zstd,
// gopkg.in/yaml.v3 and github.com/BurntSushi/toml, and boxrun.go's harness
// run.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/crewlet/crewlet/internal/notehelper/helpersource"
)

// The exit statuses (the package doc's "Exit").
const (
	exitDone  = 0
	exitError = 1
	exitUsage = 2
	// exitNothing is -interrupt-once finding no turn in flight: nothing was
	// cut short, so the next turn would start with no helper bounding it; and
	// claude-init finding a stream past where its init event stands.
	exitNothing = 3
	// exitLost is codex-hold, codex-alive or hermes-hold finding the harness's
	// server gone: the work the run held went with it, so nothing the engine
	// says can be acted on.
	exitLost = 3
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	code, once := runOnce(ctx, os.Args[1:], os.Getenv, os.Stdin, os.Stdout, os.Stderr)
	if !once {
		code = run(ctx, os.Args[1:], os.Getenv, os.Stderr, defaultPacing)
	}
	stop()
	os.Exit(code)
}

// adapters is every harness the helper can hand a note to, by -adapter.
var adapters = map[string]func(ctx context.Context, f flags, p pacing, ev events) (harness, error){
	"codex-app-server": openAppServer,
}

// flags is the command line.
type flags struct {
	adapter, socket, threadFile, notesEnv string
	stepCap                               int
	capMarker                             string
	interruptOnce                         bool
	skillsEnv, skillsDir                  string
	digests                               digestFlag
	// joined is the file written once the helper has joined the harness's
	// session, for a script that starts the turn after it: a turn started then
	// is learnt from its own notice, one under way only from the harness's
	// list of turns, which for Codex can lack it ([appServer.listed]).
	joined string
	// skills is the run's skills as -skills-dir and -skill-digest name them,
	// set before the adapter opens: no flag of its own.
	skills skillSet

	// A one-shot adapter's (once.go): the take config's file, whether the
	// hook reports skill loads and whether it takes no notes, and the hook's
	// place among the run's hooks, which keeps each hook's command its own.
	config                string
	skillLoads, loadsOnly bool
	slot                  int
	// pi-nested's and hermes-nested's: the characters the answer, or the
	// tool's result, has left; hermes-peek's: the skip log's line for each
	// checkout still waiting as the run ends.
	room int
	left bool
	// codex-renew's: the rollout of the session the run continues.
	rollout string
	// codex-materialize's: Codex's sessions directory, and the thread whose
	// compressed rollouts it writes plain. thread is codex-memories' too: the
	// run's.
	sessions, thread string
	// hooksKept is the file taking what hooks kept from the run's model
	// ([sayKept]), and args codex-hooks': the command line of the server it asks.
	hooksKept string
	args      []string
	// copilot-launch's: how many launch sets it keeps (-1, all), or the file
	// naming those it keeps.
	keep int
	kept string
	// agy-save's: the conversation's store, and the file its save is written to.
	db, out string
	// claude-memory's: the hook event it fires at, left its look before the run.
	event string
	// repo-config's: the harness whose config it digests, and a directory of
	// the checkout; settings-back's: the harness whose settings file it settles.
	harness, dir string
	// settings-back's: the start of the records' names of the file's runs, the mark that the
	// home had none, the file as it stands, copied, and the file itself, beside kept,
	// the home's own as held, home, the box's own, say, what to call the file, and out.
	base, none, now, file string
	// settings-kept's and settings-left's: the records of what every launch wrote there, and,
	// settings-back's too, those of the box's own.
	wrote, mine, half string
	// settings-put's, settings-swap's and settings-mode's: the number of the file at file, the mode it has to have to be
	// given another, and the one it is given.
	number, was, mode string
	// muse-approved's: the plugin whose approval it takes from now into kept.
	plugin string
	// codex-settle's: read the run's sub-agents once rather than until none
	// works, the lines of -rollout an earlier run wrote, the file keeping whose
	// results the run's turns were handed, and the one for the brief of the turn that
	// hands over more. after and handed are codex-hold's too, and once codex-memories':
	// look once rather than until the memory is written.
	once             bool
	after            int
	handed, followUp string
	// codex-hold's, hermes-hold's and hold-stdio's: the variable holding the
	// hold route, the record of its tries, where what the engine says is kept,
	// the last of it the run's agent was given, the run's cap and the turns it
	// has taken, whether its agent has a turn, whether its harness tells the
	// agent of each sub-agent's end, and whether it can give a resting agent no
	// note.
	holdEnv, tries, say  string
	said, limit, turns   int
	working, tells, deaf bool
	// hermes-hold's: the file the runner's plugin says the run's state in; and agy's
	// one-shots': the directory its hooks do ([agyState]).
	state string
	// agy-over's: how many commands agy runs, and whether to take the run's end.
	shells int
	take   bool
	// agy-copies': the run directory, thread being the run's conversation.
	run string
	// A Stop hook's ask's and hook-beat's ([stopAsk]): the file holding the hold
	// route; the hook's limit in its harness, in seconds; the file naming the
	// turn's beat; the file marked as the engine ends the run, and the
	// harness's stdout, whose size the mark records ([markEnded]); the file
	// naming the main record and its lines at the launch; the file marked
	// while a Stop is in flight; the nonces the beat and the hook are named by
	// ([procMark]); and where the run's requests are counted ([capSteps]), home the
	// box's own. log is grok-hook's, Grok's own, with stream and daemonStart
	// ([grokNotices]).
	holdFile                string
	hookSeconds             int
	beat, ended, report     string
	pointer, asking         string
	beatNonce, askingNonce  string
	stream, childLines      string
	daemonStart, daemonLogs string
	home, log               string
}

// run is the whole program: the exit status for args, the environment
// getenv reads, and stderr; ctx ends with a signal.
func run(ctx context.Context, args []string, getenv func(string) string, stderr io.Writer, p pacing) int {
	logger := log.New(stderr, "notehelper: ", log.LstdFlags|log.LUTC)
	var f flags
	set := flag.NewFlagSet("notehelper", flag.ContinueOnError)
	set.SetOutput(stderr)
	// The source this build was made from, and the release it was built for,
	// which also keeps the stamps in the binary for the engine to read
	// (internal/notehelper/helpersource).
	set.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "notehelper, built from %s", helpersource.Digest())
		if r := helpersource.Release(); r != "" {
			_, _ = fmt.Fprintf(stderr, " for %s", r)
		}
		_, _ = fmt.Fprintln(stderr, ":")
		set.PrintDefaults()
	}
	set.StringVar(&f.adapter, "adapter", "", "the harness to hand notes to: codex-app-server")
	set.StringVar(&f.socket, "socket", "", "the harness's unix socket")
	set.StringVar(&f.threadFile, "thread-file", "", "the file the run's script writes the harness's thread id to")
	set.StringVar(&f.notesEnv, "notes-env", "", "the environment variable holding the bridge's notes route")
	set.IntVar(&f.stepCap, "step-cap", 0, "end the run once it goes on past this many model responses, over all its turns (0: no cap)")
	set.StringVar(&f.capMarker, "cap-marker", "", "the file written, before the interrupt, when the step cap ends a turn")
	set.StringVar(&f.joined, "joined", "", "the file written once the helper has joined the harness's session")
	set.StringVar(&f.hooksKept, "hooks-kept", "", "the file told, as each turn ends, what hooks kept from the model in it")
	set.BoolVar(&f.interruptOnce, "interrupt-once", false, "interrupt the turn in flight, if any, and exit")
	set.StringVar(&f.skillsEnv, "skills-env", "", "the environment variable holding the bridge's skill route")
	set.StringVar(&f.skillsDir, "skills-dir", "", "the directory of the run's skills, one directory per skill holding its SKILL.md")
	f.digests = digestFlag{}
	set.Var(f.digests, "skill-digest", "name=sha256-hex: a skill's SKILL.md as the runner wrote it, once per skill")
	if err := set.Parse(args); err != nil {
		return exitUsage
	}
	open, ok := adapters[f.adapter]
	switch {
	case set.NArg() > 0:
		logger.Printf("unexpected arguments after the flags: %d", set.NArg())
		return exitUsage
	case !ok:
		logger.Printf("-adapter %q is not one the helper has; -help lists them", f.adapter)
		return exitUsage
	case f.interruptOnce:
		return interruptOnce(ctx, f, p, open, logger)
	case f.stepCap < 0:
		logger.Printf("-step-cap %d is below 0; 0 is no cap", f.stepCap)
		return exitUsage
	case f.capMarker != "" && f.stepCap == 0:
		logger.Print("-cap-marker is written only by a step cap: set -step-cap too")
		return exitUsage
	case (f.skillsEnv == "") != (f.skillsDir == "") || (f.skillsEnv == "") != (len(f.digests) == 0):
		logger.Print("-skills-env, -skills-dir and -skill-digest go together: the skill route, where the " +
			"skills are, and what the runner wrote there")
		return exitUsage
	case f.notesEnv == "" && f.stepCap == 0 && f.skillsEnv == "" && f.hooksKept == "":
		logger.Print("nothing to do: set -notes-env, -step-cap, -skills-env or -hooks-kept")
		return exitUsage
	}
	var poll *poller
	var skills *reporter
	for _, want := range []struct {
		env, name string
		set       func(*route)
	}{
		{f.notesEnv, "the notes route", func(r *route) { poll = &poller{r} }},
		{f.skillsEnv, "the skill route", func(r *route) { skills = newReporter(r) }},
	} {
		if want.env == "" {
			continue
		}
		raw := getenv(want.env)
		if raw == "" {
			logger.Printf("the environment variable %s holds no route; set it to %s", want.env, want.name)
			return exitUsage
		}
		r, err := newRoute(raw, want.name)
		if err != nil {
			logger.Printf("%s: %v", want.env, err)
			return exitUsage
		}
		want.set(r)
	}
	if f.skillsDir != "" {
		f.skills = skillSet{dir: f.skillsDir, digests: f.digests}
	}
	var ev events
	var capped *stepCap
	if f.stepCap > 0 {
		capped = newStepCap(f.stepCap, f.capMarker)
		ev.begin, ev.step, ev.item = capped.begin, capped.step, capped.item
	}
	if skills != nil {
		ev.skill = skills.loaded
	}
	if f.hooksKept != "" {
		ev.over = func(kept []hookKept) {
			if err := sayKept(f.hooksKept, getenv("HOME"), kept); err != nil {
				logger.Printf("saying what hooks kept from the model, at -hooks-kept %s: %v", f.hooksKept, err)
			}
		}
	}
	h, err := open(ctx, f, p, ev)
	switch {
	case ctx.Err() != nil:
		return exitDone
	case errors.Is(err, errUsage):
		logger.Print(err)
		return exitUsage
	case err != nil:
		logger.Print(err)
		return exitError
	}
	defer h.close()
	if f.joined != "" {
		if err = os.WriteFile(f.joined, nil, 0o600); err != nil {
			logger.Printf("saying the helper has joined, at -joined %s: %v", f.joined, err)
			return exitError
		}
	}
	work, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	if capped != nil {
		wg.Go(func() { capped.run(work, h, logger) })
	}
	if skills != nil {
		wg.Go(func() { skills.run(work, logger) })
	}
	defer func() {
		stop()
		wg.Wait()
	}()
	if poll != nil {
		err = (&loop{poll: poll, h: h, log: logger, pace: p}).run(ctx)
		switch {
		case ctx.Err() != nil, errors.Is(err, errGone):
			return exitDone
		case !errors.Is(err, errRefused):
			logger.Print(err)
			return exitError
		}
		// THE NOTES ROUTE ALONE REFUSED THE HELPER: its polls end, and the cap
		// and the skill reports go on, since a helper that ended would leave
		// the turn unbounded (the run's guard would stop it). Said in the one
		// line that names the refusal, so a reader knows the polls are over.
		logger.Printf("%v: note polling has ended; the step cap and skill reports go on", err)
	}
	// The helper caps and reports until the run is over.
	select {
	case <-h.gone():
	case <-ctx.Done():
	}
	return exitDone
}

// interruptOnce is -interrupt-once: join, interrupt the turn in flight and
// exit, 0 where it interrupted one, [exitNothing] where none was in flight,
// 1 where that cannot be known. The run's script runs it once the
// long-running helper has ended before the turn did, and stops the harness
// on anything but 0: a turn not yet started when the helper ended would run
// with no cap at all.
func interruptOnce(ctx context.Context, f flags, p pacing,
	open func(context.Context, flags, pacing, events) (harness, error), logger *log.Logger) int {
	h, err := open(ctx, f, p, events{})
	switch {
	case errors.Is(err, errUsage):
		logger.Print(err)
		return exitUsage
	case err != nil:
		logger.Print(err)
		return exitError
	}
	defer h.close()
	err = h.interrupt(ctx, "")
	switch {
	case err == nil:
		return exitDone
	case errors.Is(err, errNotNow):
		logger.Print("no turn was in flight to interrupt")
		return exitNothing
	default:
		logger.Print(err)
		return exitError
	}
}

// errUsage marks an adapter's refusal of the command line.
var errUsage = errors.New("usage")

// usageError is a refusal of the command line, worded for a person.
func usageError(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errUsage}, a...)...)
}
