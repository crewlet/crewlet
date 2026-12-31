package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

func init() { Register(Pi{}) }

// PiName is this runner's config name.
const PiName = "pi"

// Pi drives the Pi Coding Agent headless (`pi --mode json -p`, the brief on
// stdin), measured on 1.6.0. Its model is reached through the run ENVIRONMENT
// (the provider's own key variable) or the login its agent directory keeps
// ([Paths.PiAgentDir]). Everything the run adds to pi is ONE
// EXTENSION (pi_extension.mjs, [Pi.WriteConfig]): the seat's MCP servers, its
// standing instructions, its turn cap, notes and skill loads. Its session is one
// file at one path ([Paths.PiSessionFile], [piSessionGate], [piPack]). A run
// loads what a person's session loads: its working directory trusted
// (`--approve`), the agent directory's own config beside the run's. Pi has no
// approval layer, so the run is fully permissioned by construction.
type Pi struct{}

var (
	_ Harness               = Pi{}
	_ resumer               = Pi{}
	_ carrier               = Pi{}
	_ saver                 = Pi{}
	_ inboxDelivery         = Pi{}
	_ recordConfirmer       = Pi{}
	_ threadHarness         = Pi{}
	_ mainThreadHarness     = Pi{}
	_ noteReader            = Pi{}
	_ notesOffExplainer     = Pi{}
	_ artifactDirHolder     = Pi{}
	_ homeArtifactDirHolder = Pi{}
	_ inPlaceGate           = Pi{}
	_ sessionJudge          = Pi{}
	_ skillHolder           = Pi{}
	_ recordTrimmer         = Pi{}
)

// NewPi returns the runner.
func NewPi() *Runner { return New(Pi{}) }

// Name is the harness's key in the runner registry.
func (Pi) Name() string { return PiName }

// MCPCallCeiling is none: the server's `timeout` carries the bridge's own
// bound ([piMCP]), and a 1040-second call under a 1050-second one was answered
// whole (measured on 1.6.0).
func (Pi) MCPCallCeiling() time.Duration { return 0 }

// NamesTool is `mcp__<server>__<tool>`, the server's name [underscored] (measured on
// 1.6.0), cut past 64 characters; whether a tool's is was not measured, so both are read.
func (Pi) NamesTool(name, server, tool string) bool {
	shown := underscored(server)
	return name == mcpToolName(shown, tool) || name == mcpToolName(shown, underscored(tool))
}

// ResidentPeak is measured on 1.6.0 (residentpeak.go): MiB at
// one turn, then resuming 16, 64, 128 and 256 MiB of session.
func (Pi) ResidentPeak() ResidentPeak { return measuredPeak("1.6.0", 121, 231, 507, 909, 1511) }

// resumesOnLaunchRoute: measured on 1.6.0 ([launchRouted]): created on a
// models.json provider whose baseUrl was stub A, `--session` on its file with
// it at stub B, with another provider name, and with both configured and
// `--model` naming B's; each resumed request (1935 bytes, the first run's
// prompt in it) reached B.
func (Pi) resumesOnLaunchRoute() bool { return true }

// Resumes says Pi continues a session it reported: `--session` on a file the
// box holds continues it (measured on 1.6.0).
func (Pi) Resumes() bool { return true }

// NoteInstruction is the standing instruction about notes ([PiSteerInstruction]).
func (Pi) NoteInstruction() string { return PiSteerInstruction }

// HandsSkills reports that a Pi run takes skills of its own: a directory per
// skill under [Paths.PiSkills], named `crewlet:<name>` (pi warns of the colon
// and loads it, measured on 1.6.0), whose loads the extension reports.
func (Pi) HandsSkills() bool { return true }

// piSupported is the Pi release this runner is written for, its profile's
// executor floor ([runnerFloor]), every behaviour here measured on it (the
// boundary hooks the notes are handed over at, the extension's MCP registration,
// the session format): an older release is refused at the run's start, a newer
// one runs, and it is the oldest whose sessions are continued ([Pi.releases]).
func piSupported() string { return runnerFloor(PiName) }

// Session is the session a Pi run works in ([Harness.Session]): the one it
// continues, or a new one under a UUID minted for it (pi takes the id its
// file's header names), and, for a run that continues one, a second UUID for
// the session it starts instead where its box holds that one neither way.
func (Pi) Session(req sandbox.RunRequest) Session {
	if req.Resume != "" {
		return Session{ID: req.Resume, Continues: true, Fresh: uuid.NewString(),
			Replaces: req.Carried != nil && req.Carried.Replace}
	}
	return Session{ID: uuid.NewString()}
}

// Script is the run as ONE SCRIPT ([piScript]), so the wrapper's redirections
// (the brief on stdin, the stream, the error file) reach each step.
func (Pi) Script(req sandbox.RunRequest, session Session, paths Paths, configPath string) string {
	return piScript(req, session, paths, configPath, sandbox.JobStopGrace)
}

// piExtensionMark is the type of the line a run's script prints before its
// harness starts ([piScript]): the run loads the extension, which says it ran
// ([piArmedType]). A stream that has the line and lacks the extension's word
// ran without the seat's tools, notes or cap ([piEvents.Result]).
const piExtensionMark = "crewlet.extension"

// piShellsEvent is the type of the line a run's script adds to its stream for
// the commands its agent left running, which end with the run ([Paths.PiLeft]).
const piShellsEvent = "crewlet.pi_shells"

// piScript is a Pi run's script, giving its harness stop to go once asked to
// end: the end protocol (end.go); the release read, a pre-release or one older
// than [piSupported] refused; the extension's mark ([piExtensionMark]); the
// session named, its file's header written or its archive restored
// ([piSessionGate]), and recorded ([Paths.SessionRecord]); the harness run
// under the end protocol ([launchHarness]); and its session packed
// ([piCapture]), exiting with the harness's status.
//
// THE BRIEF IS NOT ON ITS COMMAND LINE: print mode with no message reads stdin,
// which the wrapper points at the brief's file. THE SYSTEM TEXT IS NOT EITHER:
// the extension adds it as a prompt section of its own, on every run.
func piScript(req sandbox.RunRequest, session Session, paths Paths, extension string, stop time.Duration) string {
	q := shellword.Quote
	parts := []string{"pi", "--mode", "json", "-p",
		// THE WORKING DIRECTORY TRUSTED, as a person answering pi's prompt
		// trusts it: a repository's .pi settings, MCP servers, extensions,
		// skills, prompts and system-prompt files load beside the agent
		// directory's. Pi only creates the directory a sessionDir setting
		// names: the run's session is its own file.
		// PI'S MCP SUPPORT IS ITS OWN, on unless a settings file takes it away,
		// which the extension refuses rather than the launch loading it back
		// (mcpRemovedBy in pi_extension.mjs; 1.6.0).
		"--approve"}
	// VERBATIM, as the pi entry names it in pi's own terms (provider/id).
	if req.Model != "" {
		parts = append(parts, "--model", q(req.Model))
	}
	if req.Effort != "" {
		parts = append(parts, "--thinking", q(req.Effort))
	}
	if extension != "" {
		parts = append(parts, "-e", q(extension))
	}
	if len(req.Skills) > 0 {
		parts = append(parts, "--skill", q(paths.PiSkills()))
	}
	// THE CHECKOUTS' SKILLS IN A DIRECTORY OF THEIR OWN ([Pi.checkoutHome]), so
	// the seat's stays its skills alone, each of which the extension reports.
	parts = append(parts, "--skill", q(paths.PiCheckoutSkills()), `"$@"`)

	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	b.WriteString(endPrologue(paths, stop))
	b.WriteString(endHarness(""))
	b.WriteString(piReleaseRead)
	b.WriteString(piReleaseParse())
	b.WriteString(piReleaseRefusal())
	if extension != "" {
		line(`printf '%%s\n' %s`, q(piMarkLine()))
	}
	b.WriteString(piHeader)
	line(`set --`)
	b.WriteString(piSessionGate(session, paths, req.FreshWiring != nil && extension != ""))
	line(`printf 'id %%s\ncontinued %%s\nwhy %%s\nunchecked %%s\nrelease %%s\n' "$s" "$k" "$w" "$u" "$v" > %s`,
		q(paths.SessionRecord()))
	// THE CHECKOUTS IN THE WORKSPACE ([Pi.checkoutHome]), and once
	// pi has stopped, on a failure before and on a teardown's signal, their
	// state ended and what a firing left out said, each step whatever came of
	// the other ([everyStep]).
	home := Pi{}.checkoutHome(paths)
	line(`piput() { %s; }`, home.ended(Pi{}.homeRestore(paths)))
	line(`piquit() { trap '' USR1; trap - EXIT TERM INT HUP; end "$harness"; harness=; piput; exit "$1"; }`)
	line(`trap piput EXIT; trap 'piquit 143' TERM; trap 'piquit 130' INT; trap 'piquit 129' HUP`)
	line(`mkdir -p %s %s || exit 1`, q(paths.PiAgentDir()), q(paths.PiCheckoutSkills()))
	b.WriteString(home.gate())
	b.WriteString(serversReady(paths, paths.PiNoteHelper(), req.MCPServers))
	b.WriteString(launchHarness(strings.Join(parts, " "), paths))
	b.WriteString(serversSaid(paths, req.MCPServers))
	// What the agent left running, once pi has stopped. A teardown says nothing
	// of it: its signal reaches the job's every process, those commands too.
	line(`[ ! -s %[1]s ] || cat %[1]s`, q(paths.PiLeft()))
	line(`piput; trap - EXIT TERM INT HUP`)
	b.WriteString(piCapture(paths))
	line(`exit "$code"`)
	return b.String()
}

// piMarkLine is the [piExtensionMark] line.
func piMarkLine() string { return fmt.Sprintf(`{"type":%q}`, piExtensionMark) }

// piReleaseRead reads the box's `pi --version` once, as v.
const piReleaseRead = "v=$(pi --version < /dev/null 2> /dev/null)\n"

// piReleaseParse reads v as [releaseOf] does ([bareReleaseShell]): n is the
// bare release, "" for a pre-release or none; its numbers are a, b and c; and
// `at`, [claudeRelease]'s, is false for a release that does not read. Built
// when a script is, never at init.
func piReleaseParse() string {
	return bareReleaseShell("n") + `a=${n%%.*}; r=${n#*.}; b=${r%%.*}; c=${r##*.}
[ ${#a} -le 9 ] && [ ${#b} -le 9 ] && [ ${#c} -le 9 ] || n=
at() { [ -n "$n" ] && { [ "$a" -gt "$1" ] || { [ "$a" -eq "$1" ] && { [ "$b" -gt "$2" ] || { [ "$b" -eq "$2" ] && [ "$c" -ge "$3" ]; }; }; }; }; }
`
}

// piReleaseRefusal ends the run before anything starts on a box whose Pi names
// no release ([piReleaseParse]: a pre-release is none) or one older than
// [piSupported], saying what it printed and which it needs. A newer one runs.
func piReleaseRefusal() string {
	return fmt.Sprintf(`[ -n "$n" ] || { echo "crewlet: this box's pi --version printed '$v', which names no release the pi runner reads (a bare MAJOR.MINOR.PATCH, never a pre-release); it supports Pi %[1]s: install that release in the box image" >&2; exit 1; }
at %[2]s || { echo "crewlet: this box runs Pi $n, older than %[1]s, the release this build supports: install %[1]s in the box image" >&2; exit 1; }
`, piSupported(), floorArgs(piSupported()))
}

// piHeader defines the script's `piheader ID`, which prints the header line a
// Pi session file opens with (session format version 3: type, version, id,
// timestamp, cwd), naming the run's working directory as pi names it: a
// session is continued only in the directory its header names, and `--session`
// on a file holding the header alone starts the session under that id
// (measured on 1.6.0). The directory as a JSON string, its backslashes and
// quotes escaped; one holding a control character, which no header names
// plainly, refuses the run.
const piHeader = `pd=$PWD
case "$pd" in *[[:cntrl:]]*) echo 'crewlet: the run'"'"'s working directory holds a control character, which a Pi session cannot name, so the run does not start' >&2; exit 1;; esac
pd=$(printf '%s' "$pd" | sed 's/\\/\\\\/g; s/"/\\"/g')
piheader() { printf '{"type":"session","version":3,"id":"%s","timestamp":"%s","cwd":"%s"}\n' "$1" "$(date -u +%Y-%m-%dT%H:%M:%S.000Z)" "$pd"; }
`

// piConversation is how a session file's first message line opens, which the
// gate looks for: a file holding no message (a header alone, from a run cut off
// before its brief was written) holds no conversation to continue.
const piConversation = `{"type":"message"`

// piHolds is a test that file, a shell word, holds a conversation ([piConversation]).
func piHolds(file string) string {
	return fmt.Sprintf("grep -qF %s %s 2> /dev/null", shellword.Quote(piConversation), file)
}

// piWholeProgram exits 0 where pi would continue the session file its first
// argument names, under the id its second gives, with no message lost, and
// [piDamaged] where it would not: another header, a parent missing or named by none
// on the way from its last entry to the root (null for a root), or an empty message
// there, on which pi ends. NO MESSAGE IS LOST above the first, the system message, nor
// past what the newest compaction kept; but there pi starts from its default tools, so
// the session's are printed for `--tools`: the compaction's own, as later ones changed
// them, and the rest of [piTools] as off. READ AS PI READS IT: lines end at a newline
// alone, and one that does not parse is passed over. Any other exit is no answer.
// AN ENTRY OF A KIND PI DOES NOT KNOW IS LEFT OUT without a word (1.6.0 and 1.11.0): how
// many the model would be told are none of [piKinds] is printed last, after a space, and
// a session with nothing else to tell is no whole one.
const piWholeProgram = `const fs = require("fs"), [, file, id] = process.argv, up = new Map()
const own = "` + piTools + `".split(" "), kinds = "` + piKinds + `".split(" ")
let head, last, first
const names = (tools) => (Array.isArray(tools) ? tools : []).map((tool) => String(tool?.name))
const entry = (line) => {
  const text = line.toString()
  let e
  try { e = JSON.parse(text) } catch { return }
  if (!e) return
  if (head === undefined) head = e
  else if (e.type !== "session") {
    const message = e.type === "message", said = message && e.message?.role === "system" ? e.message : undefined
    if (message) first ??= { id: e.id, whole: said?.sections?.preamble !== undefined && said.toolsAdded !== undefined }
    up.set(e.id, last = { id: e.id, parent: e.parentId, void: message && e.message == null,
      odd: !kinds.includes(e.type), told: message ? !said : "` + piTold + `".split(" ").includes(e.type),
      system: said && { added: names(said.toolsAdded), removed: names(said.toolsRemoved) },
      ...(e.type === "compaction" && { kept: e.firstKeptEntryId ?? null,
        tools: e.systemMessage && names(e.systemMessage.toolsAdded) }) })
  }
}
const fd = fs.openSync(file, "r"), piece = Buffer.alloc(1 << 20)
let parts = []
for (let n; (n = fs.readSync(fd, piece, 0, piece.length, null)) > 0;) {
  let from = 0
  for (let at; (at = piece.subarray(0, n).indexOf(10, from)) !== -1; from = at + 1) {
    parts.push(piece.subarray(from, at))
    entry(Buffer.concat(parts))
    parts = []
  }
  parts.push(Buffer.from(piece.subarray(from, n)))
}
entry(Buffer.concat(parts))
let whole = head !== undefined && head.type === "session" && head.id === id
let kept, tools, system = false, reached = false, begun = false, odd = 0, told = false
const later = []
for (let e = last; whole && e !== undefined; e = e.parent === null ? undefined : (e.parent && up.get(e.parent)) || null) {
  if (!e || e.seen || e.void) {
    whole = !e && (begun ? kept === undefined || reached : reached && (tools !== undefined || !system))
    if (whole && !begun && tools) {
      const active = new Set(tools)
      for (const { added, removed } of later.reverse()) {
        for (const name of removed) active.delete(name)
        for (const name of added) active.add(name)
      }
      // Named alone and exactly, as pi takes them: a comma ends a name.
      whole = [...active].every((name) => /^[^\s,*]+$/.test(name))
      const off = own.filter((name) => !active.has(name))
      process.stdout.write([...[...active].map((name) => "+" + name), ...off.map((name) => "-" + name)].join(","))
    }
    break
  }
  e.seen = true
  if (!reached) {
    if (e.odd) odd++
    told ||= e.told
  }
  if (e.system) {
    system = true
    if (kept === undefined) later.push(e.system)
  }
  if (kept === undefined) ({ kept, tools } = e)
  reached ||= kept !== undefined && e.id === kept
  begun ||= first?.whole && e.id === first.id
}
if (odd > 0 && !told) whole = false
if (whole && odd > 0) process.stdout.write(" " + odd)
process.exitCode = whole ? 0 : 40`

// piKinds is every kind of entry pi knows in a session's file, on 1.6.0 and 1.11.0
// alike (read in both), and piTold those but a message it tells the model of.
const (
	piKinds = "message thinking_level_change model_change usage compaction branch_summary custom " +
		"custom_message label session_info context_edit"
	piTold = "compaction branch_summary custom_message"
)

// piTools is every tool pi itself brings on [piSupported], its `allToolNames`: one a
// session never had is named nowhere in its file.
const piTools = "read bash powershell edit write grep find ls"

// piDamaged is what [piWholeProgram] exits with on a session pi would not
// continue whole: none of the statuses node ends with by itself.
const piDamaged = 40

// piUnchecked is what a run's session record says where [piWholeProgram] could
// not be run to its end, which continues the session: only a file read to be
// damaged is given up.
const piUnchecked = "the Pi session it continues was not checked for damage: this box's node could not read it"

// piUnknownKinds is what it says, before how many, of a session continued with entries
// of a kind outside [piKinds] among those the model would be told.
const piUnknownKinds = "Pi may leave out part of the session it continues, whose entries of a kind this engine does not know number "

// piSavedUnchecked is what a pack on demand says of a session it packed unread
// ([packUnchecked]), before why.
const piSavedUnchecked = "the Pi session it packs was not checked for damage: "

// piEarlier and piBehind are what it says where one of the box's copy and the
// archive carried to it cannot be continued and gives way to the other, which does
// not end as it does: the model is not told what the one continued lacks.
const (
	piEarlier = "this box's copy of the Pi session was damaged, so the run continues from one saved in an earlier run, " +
		"and what the session did after that may be missing"
	piBehind = "the archive of the Pi session carried to this box could not be used, so the run continues from this box's own " +
		"copy, and what the session did after that may be missing"
)

// piSessionGate is the part of a run's script that names the session its
// harness runs in (s), whether it continues the one asked (k) and, where it
// could not, why (w), adding `--session` on its file (f). As
// [claudeSessionGate]: the box's copy is continued unless a carried archive
// holds what it does not; that archive is restored once it holds the session
// with a conversation in it, its digest recorded; else the minted session
// starts, its file a header alone, and says why. ONE READ TO BE DAMAGED GIVES WAY
// TO THE OTHER ([piWholeProgram], [piEarlier], [piBehind]).
//
// A RESTORED FILE NAMES THIS BOX'S WORKING DIRECTORY in its header, written
// again: pi continues a session only where its header says it was. NO LINE IS
// CUT: pi skips a torn one and ends the file with a break before it appends.
func piSessionGate(session Session, paths Paths, rewired bool) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	start := func(why string) {
		line(`%sif ! { mkdir -p %s && piheader "$s" > "$f"; }; then echo 'crewlet: the Pi session'"'"'s file could not be written, so the run does not start' >&2; exit 1; fi`,
			why, q(paths.PiSessions()))
	}
	if !session.Continues {
		line(`s=%s k=no w= u= f=%s`, q(session.ID), q(paths.PiSessionFile(session.ID)))
		start("")
		line(`set -- "$@" --session "$f"`)
		return b.String()
	}
	staged := paths.SessionStaging()
	carried := q(paths.SessionCarried())
	from := q(staged + "/in/.pi/sessions/" + session.ID + ".jsonl")
	line(`piwhole() {`)
	line(`  u=`)
	line(`  %s`, piWhole("a", `"$1"`))
	line(`  case $? in 0) ;; %d) return 1;; *) u=%s a=;; esac`, piDamaged, q(piUnchecked))
	line(`  case $a in *' '*) u=%s${a##* } a=${a%% *};; esac`, q(piUnknownKinds))
	line(`}`)
	// Whether the session's file here and the archive's end in one line: then
	// neither held anything after the other.
	line(`pisame() { [ "$(tail -n 1 "$f" | cksum)" = "$(tail -n 1 %s 2> /dev/null | cksum)" ]; }`, from)
	line(`pirestore() {`)
	line(`  rm -rf %s && mkdir -p %s %s || return 1`, q(staged), q(staged+"/in"), q(paths.PiSessions()))
	line(`  tar -xzf %s -C %s < /dev/null > /dev/null 2>&1 || return 1`, carried, q(staged+"/in"))
	line(`  [ ! -L %s ] && [ ! -L %s ] && [ -f %s ] && [ ! -L %s ] || return 1`,
		q(staged+"/in/.pi"), q(staged+"/in/.pi/sessions"), from, from)
	line(`  piwhole %s || { e='its archive is damaged'; return 1; }`, from)
	line(`  grep -qF %s %s && head -n 1 %s | grep -qF %s || return 1`, q(piConversation), from, from,
		q(`"id":"`+session.ID+`"`))
	line(`  if ! head -n 1 %s | grep -qF "\"cwd\":\"$pd\"}"; then { piheader "$s" && tail -n +2 %s; } > %s.next && mv -f %s.next %s || return 1; fi`,
		from, from, from, from, from)
	line(`  [ -z "$m" ] || pisame || o=%s`, q(piEarlier))
	// THE BOX'S OWN COPY GOES only now, once the archive is known to hold a
	// conversation.
	line(`  mv -f %s "$f"`, from)
	line(`}`)
	line(`s=%s k=yes w= u= a= h= b= d= m= e= o= f=%s`, q(session.ID), q(paths.PiSessionFile(session.ID)))
	line(`if grep -qF %s "$f" 2> /dev/null; then h=1; fi`, q(piConversation))
	line(`if [ -s %s ]; then d=$(cksum < %s 2> /dev/null) || d=; fi`, carried, carried)
	if session.Replaces {
		line(`if [ -n "$h" ] && [ -s %s ]; then h=; fi`, carried)
	} else {
		// Its copy, b, stands by where the archive holds what it does not.
		line(`if [ -n "$h" ] && [ -n "$d" ] && ! grep -qxF "$s $d" %s 2> /dev/null; then h= b=1; fi`,
			q(paths.SessionDigests()))
	}
	damaged := `m='its copy in this box is damaged, and '`
	line(`if [ -n "$h" ] && ! piwhole "$f"; then h= %s; fi`, damaged)
	// THE COPY STANDING BY is held to the rule too, its own writer's.
	line(`if [ -n "$b" ]; then`)
	b.WriteString(bareReleaseShell("rv") + Pi{}.releases().judge(session.Writer))
	line(`[ -z "$w" ] || b= w=; fi`)
	b.WriteString(Pi{}.releases().gate(session, paths))
	line(`if [ -n "$m" ] && [ ! -s %s ]; then w="${m}no archive of it was carried here"; fi`, carried)
	line(`if [ -z "$w" ] && [ -z "$h" ]; then`)
	line(`  if ! command -v tar > /dev/null 2>&1 || ! command -v gzip > /dev/null 2>&1; then e='this box has no tar and gzip to restore its archive with'`)
	line(`  elif ! pirestore; then e="${e:-its archive could not be restored}"`)
	// Continued only once its digest is recorded and read back, for
	// [claudeSessionGate]'s reason.
	line(`  elif ! { %s; }; then w=%s`, recordDigest(paths, "s"), q(restoreDigestUnrecorded))
	line(`  fi`)
	// NOT RESTORED, for whatever reason: the box's own copy, where one stands by.
	line(`  if [ -n "$e" ]; then`)
	line(`    w=$e`)
	line(`    if [ -n "$b" ]; then if piwhole "$f"; then w=; pisame || o=%s; else %s; fi; fi`, q(piBehind), damaged)
	line(`    [ -z "$w" ] || w="$m$w"`)
	line(`  fi`)
	line(`  rm -rf %s`, q(staged))
	line(`fi`)
	line(`rm -f %s`, carried)
	line(`if [ -z "$w" ]; then`)
	line(`  [ -z "$o" ] || u="$u${u:+; }$o"`)
	line(`  [ -z "$u" ] || printf 'crewlet: %%s\n' "$u" >&2`)
	line(`  set -- "$@" --session "$f"`)
	line(`  [ -z "$a" ] || set -- "$@" --tools "$a"`)
	if rewired {
		line(`  rm -f %s`, q(paths.PiExtensionFresh()))
	}
	line(`else`)
	line(`  s=%s k=no u= f=%s`, q(session.Fresh), q(paths.PiSessionFile(session.Fresh)))
	line(`  printf '%%s%%s\n' %s "$w" >&2`, q("crewlet: this run was asked to continue the Pi session "+
		session.ID+", and starts a new session, "+session.Fresh+", instead: "))
	start("  ")
	line(`  set -- "$@" --session "$f"`)
	line(`  [ ! -s %s ] || exec < %s`, q(paths.FreshBrief()), q(paths.FreshBrief()))
	if rewired {
		// THE NEW SESSION WIRED TO ITS OWN TOKEN, the bridge's, the notes
		// route's and the skill route's alike, or not started:
		// [claudeSessionGate]'s reason.
		line(`  mv -f %s %s || { echo 'crewlet: the new session could not be wired to the tools of its seat, so the run does not start' >&2; exit 1; }`,
			q(paths.PiExtensionFresh()), q(paths.PiExtension()))
	}
	line(`fi`)
	return b.String()
}

// piWhole runs [piWholeProgram] over file, a shell word, for the session s names,
// what it prints in the variable into. Inside braces, so a shell that says a
// child was killed, naming the whole program, says it to nobody.
func piWhole(into, file string) string {
	return fmt.Sprintf(`{ %s=$(node -e %s %s "$s" < /dev/null); } 2> /dev/null`, into, shellword.Quote(piWholeProgram), file)
}

// piArchiveFormat is the layout a Pi run packs its session in ([piPack]) and
// the one it restores ([piSessionGate]): one gzipped tar of one member named
// relative to the run's home, `.pi/sessions/<session>.jsonl`, the session, which
// a resume takes up on its own (measured on 1.6.0), whole or, past the bound,
// cut to what that resume loads ([Pi.trimRecord]). A change is a new format.
const piArchiveFormat = 1

// ArchiveFormat is the layout a Pi run packs its session in ([carrier]).
func (Pi) ArchiveFormat() int { return piArchiveFormat }

// VersionCommand prints a box's Pi release ([carrier]).
func (Pi) VersionCommand() string { return "pi --version" }

// layout is a Pi archive's: a gzipped tar of the session's file.
func (Pi) layout() archiveLayout { return archiveTar }

// charges is false: its meter counts nothing ([carrier.charges]).
func (Pi) charges(string, string) bool { return false }

// releases is which releases of Pi continue a session ([releaseRule]).
func (Pi) releases() releaseRule { return releaseRule{harness: "Pi", floor: piSupported()} }

// Continues is the rule of [Pi.releases] on a session carried to box ([carrier]).
func (p Pi) Continues(box, writer string) (bool, string) { return p.releases().continues(box, writer) }

// ContinuesWriter is [Pi.Continues] judged of the writer alone ([carrier]).
func (p Pi) ContinuesWriter(writer string) (bool, string) { return p.releases().writer(writer) }

// meter is the take's meter of a Pi archive ([carrier.meter]): no figure.
// This build reads no count or estimate of a Pi session's next request off
// its archive; a Pi run's window is read off its own records at collection.
// The archive is left to the caller, which drains it ([startMeter]).
func (Pi) meter(context.Context, io.Reader, string, string, *passBudget) (meterReading, error) {
	return meterReading{}, nil
}

// piCapture is the part of a run's script that packs its session once its
// harness has exited ([piPack]), trimmed by the box's release, n ([trimRelVar]).
func piCapture(paths Paths) string {
	return "unchecked=\n" + trimRelVar + "=$n\n" + piPack(paths, packAt{staged: paths.SessionStaging(), dest: paths.SessionCapture()})
}

// piPack is ONE PACK, the run's end's, a pack on demand's and a save's, at the
// bounds a take keeps ([trimAt]): [piPackAt].
func piPack(paths Paths, at packAt) string { return piPackAt(paths, at, trimAt()) }

// piPackAt packs the session s names into at.staged and moves it over at.dest,
// its digest kept ([packDigest]) and its trim past trim said beside it
// ([trimTar], [trimMarked]): its file alone. A pack beside a working harness
// is held to [claudeHeldTar]'s rule; the file is append-only. A FILE READ TO BE
// DAMAGED IS NOT PACKED ([piWholeProgram]), as a write a full disk cut short
// leaves it: its archive would be the newest, and the last good one stands. So
// would one of no conversation ([piConversation]), which is nothing to pack.
// One that could not be read is packed, unchecked then saying why, as is one
// unchecked already says why not to read.
func piPackAt(paths Paths, at packAt, trim trimPoints) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	home := paths.Home
	line(`if %s; then`, piHolds(q(home)+`/.pi/sessions/"$s".jsonl`))
	line(`  pis=0; if [ -z "$unchecked" ]; then %s; pis=$?; fi`, piWhole("piw", q(home)+`/.pi/sessions/"$s".jsonl`))
	line(`  case $pis in 0|%d) ;; *) unchecked="this box's node could not read it";; esac`, piDamaged)
	line(`  if [ "$pis" -eq %d ]; then`, piDamaged)
	line(`    echo "crewlet: the session $s was not packed to be continued in another box: its file is damaged" >&2`)
	line(`  elif command -v tar > /dev/null 2>&1 && command -v gzip > /dev/null 2>&1; then`)
	line(`    set -- .pi/sessions/"$s".jsonl`)
	tar := fmt.Sprintf(`{ tar -czf %s -C %s "$@" < /dev/null > /dev/null 2> %s; t=$?; [ "$t" = 0 ] || { [ "$t" = 1 ] && grep -q 'changed as we read it' %s; }; }`,
		q(at.staged+"/capture"), q(home), q(at.staged+"/error"), q(at.staged+"/error"))
	if at.working {
		tar = claudeHeldTar(home, at.staged)
	}
	tar = trimTar(Pi{}, trim, q(home), `.pi/sessions/"$s".jsonl`, at.staged, tar)
	line(`    rm -rf %s; if mkdir -p %s && %s && %s && %s && mv -f %s %s; then packed=1; %s; else echo "crewlet: the session $s was not packed to be continued in another box: $(cat %s 2> /dev/null)" >&2; fi`,
		q(at.staged), q(at.staged), tar, packDigest(paths, "s", at.staged), packUnmark(at.dest),
		q(at.staged+"/capture"), q(at.dest), trimMarked(at.dest)+"; "+wholeKept(paths, "s", at.staged, at.dest),
		q(at.staged+"/error"))
	line(`    rm -rf %s`, q(at.staged))
	line(`  else`)
	line(`    echo 'crewlet: this box has no tar and gzip, so the session was not packed to be continued in another box' >&2`)
	line(`  fi`)
	line(`fi`)
	return b.String()
}

// Pack packs session now ([carrier]), as a run's script does once its harness
// exits, into staged and over dest: [packNothing] where the box holds no
// conversation of it, [packFailed] where no archive was made.
func (Pi) Pack(paths Paths, session, staged, dest string, working bool) string {
	return piOnDemand(paths, session, "", packAt{staged: staged, dest: dest, working: working})
}

// PackSave packs a save of rec's session beside a harness that may still be
// working ([saver]): the file is append-only, so the rule of a pack beside a
// working harness holds it ([claudeHeldTar]). The record refuses no save, nor does
// a box that lacks the memory to check the file beside the run: the pack itself
// takes some 11 MiB, so it is packed UNCHECKED and says so, and the launch that
// continues it checks it.
func (Pi) PackSave(paths Paths, rec sessionRecord, staged, dest string) (string, error) {
	room := sandbox.MemoryDomainScript + "\n" + saveRoom("check", piSaveNeedFactor, piSaveNeedBase) + "\n" +
		fmt.Sprintf(`short=$(crewlet_memory 2> /dev/null | crewlet_save_fits "$(crewlet_size %s)" 2>&1) || unchecked=${short#crewlet: }`+"\n",
			shellword.Quote(paths.PiSessionFile(rec.id)))
	return piOnDemand(paths, rec.id, room, packAt{staged: staged, dest: dest, working: true}), nil
}

// piSaveNeedFactor and piSaveNeedBase are the memory a Pi save's check
// ([piWholeProgram]) is held to need: once its session's bytes plus 96 MiB. It
// peaked at 42 MiB on a session of a few lines and, on lines of 320 bytes, the
// costliest measured, at 72 MiB for 16 MiB, 113 for 64, 142 for 128 and 248 for 256.
const (
	piSaveNeedFactor = 1
	piSaveNeedBase   = 96 << 20
)

// piOnDemand is a pack the engine makes of session outside the run's own
// script, at at, after room, a script's lines that may set unchecked, why its
// file is not to be read. What a pack made unread is said on its stdout
// ([packUnchecked]).
func piOnDemand(paths Paths, session, room string, at packAt) string {
	return "s=" + shellword.Quote(session) + " packed= unchecked=\n" +
		fmt.Sprintf("%s || exit %d\n", piHolds(shellword.Quote(paths.PiSessionFile(session))), packNothing) +
		room +
		piPack(paths, at) +
		fmt.Sprintf("[ -n \"$packed\" ] || exit %d\n", packFailed) +
		fmt.Sprintf(`[ -z "$unchecked" ] || printf '\n%%s%%s%%s\n' %s %s "$unchecked"`+"\n",
			shellword.Quote(packUncheckedMark), shellword.Quote(piSavedUnchecked))
}

// Output is where a job writes under `--mode json`: its stream is its result,
// decoded whole or followed ([piEvents]). The brief on stdin.
func (Pi) Output(paths Paths) Output {
	return Output{Stdout: paths.Result(), Events: true, BriefOnStdin: true}
}

// piRouting is every variable 1.6.0's provider modules, and the cloud SDKs they
// call, read where a model's calls go from: Azure's address or resource name, a
// cloud's region, project or profile and its file, the SDKs' endpoints for Bedrock
// and Vertex, a Cloudflare account and gateway, Kimi's sign-in host, a llama.cpp
// server. Any credential-named variable signs a run in (env_sign_in). No other
// provider's address moves by one: with no network, ANTHROPIC_BASE_URL,
// OPENAI_BASE_URL and OPENROUTER_BASE_URL at a stand-in, its models still dialled
// their own hosts.
var piRouting = routes(roleEndpoint,
	"AWS_CONFIG_FILE", "AWS_DEFAULT_REGION", "AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_BEDROCK_RUNTIME",
	"AWS_PROFILE", "AWS_REGION", "AZURE_OPENAI_BASE_URL", "AZURE_OPENAI_RESOURCE_NAME",
	"CLOUDFLARE_ACCOUNT_ID", "CLOUDFLARE_GATEWAY_ID", "GCLOUD_PROJECT", "GOOGLE_CLOUD_LOCATION",
	"GOOGLE_CLOUD_PROJECT", "GOOGLE_VERTEX_BASE_URL", "KIMI_CODE_OAUTH_HOST", "KIMI_OAUTH_HOST", "LLAMA_BASE_URL")

// routing answers [router] with [piRouting].
func (Pi) routing() []routeVar { return piRouting }

// Pins is the run's state directory and posture, over whatever the seat's env,
// the image or a profile set: PI_CODING_AGENT_DIR ([Paths.PiAgentDir]); and no
// network of pi's own at start (no catalogue refresh, version check or
// telemetry).
func (Pi) Pins(_ context.Context, _ sandbox.RunRequest, paths Paths) []Pinned {
	return []Pinned{
		{Name: "PI_CODING_AGENT_DIR", Value: paths.PiAgentDir()},
		{Name: "PI_OFFLINE", Value: "1"},
		{Name: "PI_SKIP_VERSION_CHECK", Value: "1"},
		{Name: "PI_TELEMETRY", Value: "0"},
	}
}

// Events is a new decoder for one stream, read whole or followed ([Decoder]).
func (Pi) Events() Decoder { return &piEvents{} }

// Parse decodes a whole stream already in hand: the result of a run whose
// result IS its stream.
func (Pi) Parse(stdout []byte) sandbox.Result { return decodeAll(&piEvents{}, stdout) }

// readsCommands marks Pi as running a brief that begins with `/` as a command:
// it trims its stdin, then runs an extension's command of that name with no
// model asked at all, or puts a skill's (`/skill:<name>`) or a prompt
// template's text in the brief's place (1.11.0's code).
func (Pi) readsCommands() {}

// WriteConfig writes what a Pi run adds to pi, beside whatever the agent
// directory and the working directory hold: the run's skills
// ([Paths.PiSkills]) and its extension ([Paths.PiExtension]), returned as the
// file `-e` names, with a fresh session's copy beside it
// ([sandbox.RunRequest.FreshWiring]). What an earlier run wrote the clear
// removes first ([Pi.artifactDirs]).
func (p Pi) WriteConfig(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, _ Session,
	paths Paths) (string, error) {
	box = homeFiles(box)
	skills := make(map[string]string, len(req.Skills))
	for _, s := range req.Skills {
		file, err := skillFile(s.Listed(), s.Description, s.Body)
		if err != nil {
			return "", err
		}
		at := paths.PiSkills() + "/" + s.Listed() + "/SKILL.md"
		if err = box.WriteFile(ctx, at, file); err != nil {
			return "", fmt.Errorf("executor: writing the run's skill %q: %w", s.Listed(), err)
		}
		skills[at] = s.Listed()
	}
	// THE NOTE HELPER IN EVERY BOX ITS MACHINE HAS A BUILD FOR, which hands
	// the checkouts in the workspace theirs ([Pi.checkoutHome]); a box
	// with none starts without them, its gate saying so, unless the run asks
	// how it ends, which it asks through the helper.
	var nested *piNestedHand
	noHelper := writeNoteHelper(ctx, box, paths.PiNoteHelper())
	switch {
	case noHelper == nil:
		nested = piNested(paths)
	case errors.Is(noHelper, errNoHelperBuild) && piWiredToHold(req):
		return "", fmt.Errorf("executor: a Pi run that asks how it ends asks through the note helper: %w", noHelper)
	case !errors.Is(noHelper, errNoHelperBuild):
		return "", noHelper
	}
	served, err := runServers(ctx, box, paths,
		serversTaken{helper: paths.PiNoteHelper(), noHelper: noHelper, drops: true, private: true}, req.MCPServers)
	if err != nil {
		return "", err
	}
	// WHAT THE EXTENSION IMPORTS, for every run: an import that names no file
	// has pi load no extension at all.
	for at, source := range map[string][]byte{paths.PiHold(): piHold, paths.PiHoldClient(): holdClient} {
		if err := box.WriteFile(ctx, at, source); err != nil {
			return "", fmt.Errorf("executor: writing what the Pi run's extension imports: %w", err)
		}
	}
	launch := p.checkoutHome(paths).launchConfig(paths, piCheckouts(), req.ReportedRepos)
	if err := box.WriteFile(ctx, paths.PiCheckoutLaunch(), launch); err != nil {
		return "", fmt.Errorf("executor: writing what hands the run's repositories their instructions: %w", err)
	}
	if err := p.writeExtension(ctx, box, paths, paths.PiExtension(), req, served, req.Steer,
		req.SkillLoads, req.Hold, skills, nested); err != nil {
		return "", err
	}
	if f := req.FreshWiring; f != nil {
		if err := p.writeExtension(ctx, box, paths, paths.PiExtensionFresh(), req, freshServers(f.MCPServers, served),
			f.Steer, f.SkillLoads, f.Hold, skills, nested); err != nil {
			return "", err
		}
	}
	return paths.PiExtension(), nil
}

// piMCPFiles is the `mcp.json` files pi 1.6.0 reads servers from, whose
// entry wins over a server an extension registers under its name: the agent
// directory's, and the trusted working directory's `.pi/mcp.json`, which the
// extension resolves against its own.
func piMCPFiles(paths Paths) []string {
	return []string{paths.PiAgentDir() + "/mcp.json", ".pi/mcp.json"}
}

// piSettingsFiles is the settings files pi 1.6.0 merges, the trusted working
// directory's `.pi/settings.json` over the agent directory's: the extension
// names the one whose `codemode.mode` keeps the seat's tools from the model,
// or whose `defaultTools` keeps its skills from it.
func piSettingsFiles(paths Paths) []string {
	return []string{paths.PiAgentDir() + "/settings.json", ".pi/settings.json"}
}

// writeExtension writes the extension, wired to servers, steer's notes route,
// loads' skill route and the hold route ("" for none), with req's cap and
// nested's hand of a checkout cloned during the run (nil for none), to file:
// the seat's system text told of notes where the run is wired to them.
func (p Pi) writeExtension(ctx context.Context, box sandbox.Sandbox, paths Paths, file string,
	req sandbox.RunRequest, servers map[string]sandbox.MCPServer, steer sandbox.SteerWiring, loads sandbox.SkillWiring,
	hold string, skills map[string]string, nested *piNestedHand) error {

	system := req.System
	if steer.Set() {
		system = withNoteInstruction(system, p.NoteInstruction())
	}
	settings := piExtensionSettings{System: system, Cap: max(req.Limits.MaxTurns, 0),
		Required: piRequired(servers), MCPFiles: piMCPFiles(paths), SettingsFiles: piSettingsFiles(paths),
		Listed: len(skills) > 0, Checkouts: nested, Record: paths.SessionRecord(),
		Sections: paths.PiCheckoutSections(), AgentDir: paths.PiAgentDir(),
		Hold: holdSettingsOf(hold, paths.PiNoteHelper(), paths),
		Left: piLeft{File: paths.PiLeft(), Type: piShellsEvent, Max: sandbox.MaxShellsNamed}}
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		settings.Servers = append(settings.Servers, piServer{Name: name, Config: piMCP(servers[name])})
	}
	if steer.Set() {
		settings.Notes = steer.URL
	}
	if loads.Set() && len(skills) > 0 {
		settings.Skills, settings.SkillURL = skills, loads.URL
	}
	source, err := piExtension(settings)
	if err != nil {
		return err
	}
	if err = box.WriteFile(ctx, file, []byte(source)); err != nil {
		return fmt.Errorf("executor: writing the Pi run's extension: %w", err)
	}
	return nil
}

// piRequired is the servers a run fails without, the extension checking each
// offers a tool at its first turn: those the engine marks always loaded, the
// tool bridge's own server, which serves the seat's own tools. Another server
// may legitimately offer none.
func piRequired(servers map[string]sandbox.MCPServer) []string {
	out := []string{}
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		if servers[name].AlwaysLoaded {
			out = append(out, name)
		}
	}
	return out
}

// piMCP is one server as `pi.registerMcpServer` takes it (1.6.0): an HTTP
// server's url and headers (streamable HTTP), a command's command, args and
// env; every one declared to the model by name (`exposure: "direct"`; pi's
// default hides a server's tools behind one tool of its own); `timeout` in
// seconds where the engine sets a wait (a call is cancelled at it, measured).
func piMCP(s sandbox.MCPServer) map[string]any {
	var out map[string]any
	if s.Transport == sandbox.TransportHTTP {
		out = map[string]any{"url": s.URL}
		if len(s.Headers) > 0 {
			out["headers"] = s.Headers
		}
	} else {
		out = map[string]any{"command": s.Command, "args": s.Args}
		if len(s.Env) > 0 {
			out["env"] = s.Env
		}
	}
	out["exposure"] = "direct"
	if ms := waitMillis(s.CallTimeout); ms > 0 {
		out["timeout"] = int64(math.Ceil(float64(ms) / 1000))
	}
	return out
}

// piWiredToHold is whether the run asks the engine how it ends, under either of
// its job's bridge tokens ([sandbox.RunRequest.FreshWiring]).
func piWiredToHold(req sandbox.RunRequest) bool {
	return req.Hold != "" || req.FreshWiring != nil && req.FreshWiring.Hold != ""
}

// asksHold implements [holdAsker]: the extension asks, where the run has a hold
// route (pi_hold.mjs, through hold_client.mjs).
func (Pi) asksHold() {}

// artifactDirs is the directory a Pi run leaves in its box of its own, removed
// whole: the extension and skills.
func (Pi) artifactDirs(p Paths) []string { return []string{p.PiRun()} }

// homeArtifactDirs is the agent directory's `bin`, which pi puts first on its
// shell's PATH (a planted `rg` ran for the model's `rg`, measured on 1.6.0). Pi
// runs without `bin` and, offline, never fills it again. The rest of the agent
// directory is the home's own config, which loads as a person's session does.
func (Pi) homeArtifactDirs(p Paths) []string { return []string{p.PiAgentDir() + "/bin"} }

// notesOffWhy is what switches a Pi run's reading of notes off: the extension
// failing to load, which pi says on the run's error stream ("Extension error")
// and which fails the run ([piEvents.Result]). A release before [piSupported]
// runs nothing.
func (Pi) notesOffWhy() string {
	return "the run's extension failing to load, which pi names on the run's error stream"
}

// piChargeBytes is the fewest bytes a Pi session's brief is counted at a token:
// one, the most tokens any estimate can make of n bytes, since pi's own
// estimate is not read.
const piChargeBytes sandbox.Charge = 1

// sessionTraits is how a relaunch judges a Pi session, each value the one that
// never under-counts its next request, since pi compacts at a share of a model
// window it reads from its own catalogue, which this build does not. Its box
// says no point ([Runner.ReadBoxPoint] marks it unread), so the relaunch hands
// the summarized telling.
//   - CallKeyingNone: no reading of the session thins a telling;
//   - [piChargeBytes].
func (Pi) sessionTraits() sandbox.SessionTraits {
	return sandbox.SessionTraits{CallKeying: sandbox.CallKeyingNone, Charge: piChargeBytes}
}
