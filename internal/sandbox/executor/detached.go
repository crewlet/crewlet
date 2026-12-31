package executor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"math"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/envfile"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/gitref"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

var log = logging.Get("sandbox.executor")

// deliveredRefs is what a run delivered as its own account names it — the
// branches it pushed, the pull or merge requests it opened — read from texts
// in the order given (the report before the harness's last message).
//
// The first text with `Delivered: <ref>` lines ([FindingsInstruction]) gives
// them all, in order: a branch or a URL on any host, since which hosts a box
// pushes to is the seat's setup's, never the engine's to list. Only where no
// text names one is a URL scraped by shape ([prPattern]), which cannot tell a
// pull request the run opened from one it only read. Refs stay byte for byte:
// the coordinator judges what the record can carry
// ([sandbox.Result.DeliveredRefs]), and a ref mended here would read as one
// somebody delivered.
func deliveredRefs(texts ...string) []string {
	for _, text := range texts {
		if refs := namedRefs(text); len(refs) > 0 {
			return refs
		}
	}
	for _, text := range texts {
		if refs := prPattern().FindAllString(text, -1); len(refs) > 0 {
			return refs
		}
	}
	return nil
}

// deliveredLine is one line naming a delivered ref — `Delivered: <ref>` — read
// whatever a report lays it out with: a list marker before it, emphasis
// around the label, any case. What follows the colon is [namedRef]'s to judge.
var deliveredLine = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(
		`(?im)^[ \t]*(?:[-*+][ \t]+|\d+[.)][ \t]+)?[*_]*delivered[*_]*[ \t]*:[*_]*[ \t]*(.*)$`)
})

// namedRefs is every ref a text names on a `Delivered:` line, in its order.
func namedRefs(text string) []string {
	var refs []string
	for _, m := range deliveredLine().FindAllStringSubmatch(text, -1) {
		if ref, ok := namedRef(m[1]); ok {
			refs = append(refs, ref)
		}
	}
	return refs
}

// namedRef is the ref a `Delivered:` line holds after its label, if any: a URL,
// bytes as they are ([deliveredRefs]), or a branch [gitref.ValidBranch] takes,
// unwrapped from backticks, emphasis, angle brackets and a closing full stop.
// Alone on its line, since "Delivered: the fix for the flake" is a sentence,
// not a branch; never a URL carrying a credential, which is a pasted remote.
func namedRef(rest string) (string, bool) {
	ref := strings.TrimSuffix(strings.TrimSpace(rest), ".")
	ref = strings.Trim(ref, "`*")
	if strings.HasPrefix(ref, "<") && strings.HasSuffix(ref, ">") {
		ref = ref[1 : len(ref)-1]
	}
	ref = strings.TrimSuffix(ref, ".")
	if ref == "" || strings.ContainsFunc(ref, unicode.IsSpace) {
		return "", false
	}
	if u, err := url.Parse(ref); err == nil && u.Scheme != "" && u.Host != "" {
		return ref, u.User == nil
	}
	return ref, gitref.ValidBranch(ref)
}

// prPattern is a pull or merge request's URL by its shape, on any host (see
// [deliveredRefs]): the fallback for an account that names no ref on a line of
// its own. It matches the path each forge uses — `/pull/N` (GitHub), `/pulls/N`
// (Gitea, Forgejo), `/-/merge_requests/N` (GitLab), `/pull-requests/N`
// (Bitbucket), `/pullrequest/N` (Azure DevOps) — over http or https, any port,
// never a host with credentials (a remote, not a ref); the number ends at a
// word boundary. Only a fallback, because a URL the run merely referenced reads
// exactly like one it opened.
var prPattern = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(
		`https?://[^\s/?#@:]+(?::\d+)?/[\w.\-/]+/(?:pull|pulls|pull-requests|pullrequest|merge_requests)/\d+\b`)
})

// Harness is what one harness contributes on top of the shared plumbing: its
// invocation, its config file, where its stdout lands and how its result is
// read back ([Output]), how its event stream is decoded ([Decoder]) and how its
// result is parsed. Everything else — the done marker that ends every run, the
// markers' places, teardown, question signalling, stream reading and bounds — is
// shared: a runner that could override it would be a second implementation of
// the completion protocol.
type Harness interface {
	// Name is the harness's config name: "claude-code", "codex", "opencode".
	Name() string

	// Session is the session req's run works in ([Session]), its ids in the
	// harness's own form and minted where new. Settled before the harness
	// starts, so even a run killed before it reported anything has one
	// ([sandbox.RunHandle.SessionID]).
	Session(req sandbox.RunRequest) Session

	// Script is the shell script of the headless run that works in session,
	// which Start writes to [Paths.HarnessScript] for the wrapper to run as a
	// file. The brief and system text are final (the base appended the report
	// instruction), except the notes instruction, which a harness that reads
	// notes adds where a note can reach its run ([noteReader]). System text goes
	// on the channel that adds to the harness's own system prompt, never into
	// the prompt it runs.
	Script(req sandbox.RunRequest, session Session, paths Paths, configPath string) string

	// Output is where the harness's stdout lands and how its result is read
	// back, declared so the shared wrapper and reads need not know which
	// harness they drive.
	Output(paths Paths) Output

	// Pins is every variable the wrapper sets for req's run to a value of its
	// own, OVER whatever the seat's role.sandbox.env, the image or a profile the
	// login shell sources set it to, exported after [Output.Unset] for its reason.
	Pins(ctx context.Context, req sandbox.RunRequest, paths Paths) []Pinned

	// Events is a new decoder for one of this harness's event streams, read
	// whole or followed across many reads ([Decoder]). Asked for the stream
	// only when [Output.Events] is set, and for a result file read apart from
	// it ([Runner.endsRun]).
	Events() Decoder

	// Parse maps this agent's RESULT, read whole, onto a result: the file
	// [Output.Result] names, or — for a harness whose result is its stream —
	// the stream's whole text, decoded from the bytes as read.
	Parse(result []byte) sandbox.Result

	// WriteConfig renders the agent's config file into the box and returns
	// the path the harness is pointed at, or "" when there is nothing to write.
	// It also writes the system text where the harness reads it from
	// ([Paths.System]) when there is any, and nothing when there is none.
	// session is the run's, named before it ([Harness.Session]).
	WriteConfig(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, session Session,
		paths Paths) (string, error)

	// MCPCallCeiling is how long the harness waits for one bridged call
	// whatever its box's settings say, or zero where nothing cuts a call short
	// of the wait those settings carry ([sandbox.MCPServer.CallTimeout], the
	// bridge's own bound). Every harness states it, with the reason at the
	// declaration; the bridge answers a call still running before it
	// (internal/api/mcpbridge, "A call longer than its harness waits").
	MCPCallCeiling() time.Duration

	// NamesTool reports whether name is how the harness shows its model tool, as
	// the MCP server the run names server lists it: what the bridge reads a tool the
	// run names in a call by ([sandbox.ToolNamer]). Every harness states it, where it
	// states how it names tools (toolnames.go); a name it cut to a length of its own
	// is none, since what the cut leaves does not say whose it was.
	NamesTool(name, server, tool string) bool

	// ResidentPeak is the most memory the harness's process tree holds in its
	// box, by the session its run resumes, as measured on its release, or a
	// stand-in naming why it was not measured (residentpeak.go).
	ResidentPeak() ResidentPeak
}

// Session is the harness session one run works in, as [Runner.Start] settles it
// before the harness starts ([Harness.Session]).
type Session struct {
	// ID is the session the run works in: the one it continues
	// ([sandbox.RunRequest.Resume]), or one minted for it.
	ID string

	// Continues says ID is an earlier run's session, which the run takes up,
	// rather than one it creates.
	Continues bool

	// Fresh is, for a run that continues ID, the session it starts in ID's
	// place where its box neither holds nor can restore ID: minted beside ID so
	// that start is a new conversation under a new id, never an empty one under
	// the old id, which a harness answers as if it remembered
	// ([sandbox.Result.Continued]). "" for a run that continues nothing.
	Fresh string

	// Replaces says the carried archive replaces the box's own copy of the
	// session even where that copy holds it ([sandbox.CarriedSession.Replace]):
	// the copy is one its harness was cut off in. False for a run carried no
	// archive, or one whose box keeps a copy that holds it.
	Replaces bool

	// DropsPlans says the run continues ID without its plans
	// ([sandbox.RunRequest.PlansReset]): a gate whose runner keeps them apart
	// ([sessionPlans]) removes them, restored or its box's own ([planDrop]).
	DropsPlans bool

	// Writer is the bare release that wrote the copy of ID the box holds, and
	// CarriedWriter the one that wrote the archive carried to it: what the script
	// holds the box's release to ([releaseRule.gate]). "" where it is not known,
	// which continues nothing.
	Writer, CarriedWriter string
}

// resumer is a harness that continues a session an earlier run reported, and
// wires its run to the session it started: a continuing run is handed the
// seat's tools under two bridge tokens, the continued session's and one for a
// fresh session its script may start instead ([sandbox.RunRequest.FreshWiring]);
// its [Harness.WriteConfig] writes both and its script installs the started
// one's, removing the other, before the harness starts. Otherwise a fresh
// session would reach the seat's tools as the continued one, held to that
// session's skill guard.
type resumer interface{ Resumes() bool }

// carrier is a harness whose session the runner carries between boxes
// ([sandbox.SessionArchive]): its run's script packs the session into
// [Paths.SessionCapture] once the harness exits, and restores one carried into
// [Paths.SessionCarried] before it starts. Optional: a run handed a session on
// a harness that is not one is refused, never started in a conversation its
// caller believes is the old one.
type carrier interface {
	// ArchiveFormat is the version of the layout the harness's script packs a
	// session in — the only one it restores.
	ArchiveFormat() int

	// VersionCommand is the command that prints the harness's release in a box.
	VersionCommand() string

	// Continues reports whether a session written by release writer, carried
	// from another box, can be continued by release box (each as `--version`
	// gave it), and if not, why, in a person's words: [carrier.ContinuesWriter]'s
	// answer, and the box's release held to the harness's own. A box release
	// that does not read refuses ([boxNamedNoRelease]): the box's harness is
	// one no rule here was read for.
	Continues(box, writer string) (bool, string)

	// ContinuesWriter is [carrier.Continues] judged of the writer alone, for a
	// reader with no box to ask ([Runner.Restores]).
	ContinuesWriter(writer string) (bool, string)

	// Pack is the script that packs session now, the same pack the run's
	// script makes once its harness exits, for a job that never got to
	// ([Runner.PackCapture]): one that is over or, where working says so, one
	// its box would not end, its harness still working — then held to a
	// stricter rule where a pack reads the harness's files beside it
	// ([claudeHeldTar]). Staged in staged ([Paths.SessionPackStaging]) and moved
	// over dest, this pack's own [Paths.SessionPackHeld] for its reader alone,
	// never [Paths.SessionCapture]; its digest kept the same way. Run in a login
	// shell with the box's bin directory first on PATH, as the wrapper runs.
	Pack(paths Paths, session, staged, dest string, working bool) string

	// layout is how the harness's archive is laid out, which the scrub a
	// capture streams it through reads and writes it as ([scrubArchive]).
	layout() archiveLayout

	// meter reads an archive of ArchiveFormat, as kept, for what its
	// session's last request carried, the harness's count of it and its
	// estimate of the next request ([newContextMeter]), session's as release
	// wrote it, within ctx and under large; err is the archive's own.
	meter(ctx context.Context, r io.Reader, session, release string, large *passBudget) (meterReading, error)

	// charges reports whether meter's count of session charges the bytes of
	// the member an archive of ArchiveFormat names so, as kept, where a scrub
	// that took bytes out of it would lower the count; an export's one
	// document is named "" ([scrubTally]).
	charges(session, member string) bool

	// transcript reads an archive of ArchiveFormat, decompressed, as the
	// session's transcript entries, handing each to b in recorded order until
	// ctx is done ([ReadTranscript]); kept beside packing, as reading the
	// harness's own record is the same knowledge.
	transcript(ctx context.Context, b *transcriptBuilder, archive io.Reader) error
}

// saver is a [carrier] whose session the engine packs while its run still
// works, as a save ([Runner.PackSave]): beside its harness, from outside the
// run's script, to a place of the save's own, named after its taker. Claude
// Code's session is files a pack beside the harness can read, in a store it
// takes no lock on; OpenCode's is exported by a private server beside the
// run's own, from the database both open in WAL mode with a busy timeout (the
// package doc's "An OpenCode session saved beside its running server");
// Antigravity CLI's store is copied with its write-ahead log and folded at its
// last commit by the note helper ([AntigravityCLI.PackSave]), a crash-
// consistent copy no SQLite reads beside the harness.
type saver interface {
	// PackSave is the script that packs rec's session now, beside a harness
	// that may still be working ([claudeHeldTar]), staged in staged
	// ([Paths.SessionSaveStaging]) and moved to dest ([Paths.SessionSave]) —
	// never [Paths.SessionCapture] nor a place another save moves over — its
	// digest kept as every pack's is. It ends as [carrier.Pack] does
	// ([packNothing] where the harness holds none of the session, [packFailed]
	// where no save was made, its error stream saying why), or [packNoRoom]
	// where its box lacks the memory to pack it now, and runs as it does; one
	// that could not check the session says so ([packUnchecked]). An error, and
	// no script, where the record alone refuses the save, which a saver judges
	// as the box holds it ([Runner.packNow]) before any script runs.
	PackSave(paths Paths, rec sessionRecord, staged, dest string) (string, error)
}

// sessionTotals is a harness whose result, on a run that continues a session,
// may state the session's spend rather than the run's: from the release
// TotalsRestored names, a continued session starts from the totals the job
// before saved. The runner keeps that job's result as the run starts
// ([Paths.BaseResult]) and charges the difference, unless the stream stated
// the run's own spend ([runSpender]), which is exact. Optional: OpenCode
// measures its session around the run in its own script instead
// ([openCodeUsageBefore]).
type sessionTotals interface {
	// TotalsRestored reports whether the harness release version, as its
	// `--version` printed it, restores a continued session's totals. A
	// version that cannot be read is taken for a current release.
	TotalsRestored(version string) bool
}

// straggler is a decoder whose runner's enforcer stops the run's sub-agents at its cap
// while the main agent's last request there is still out: how many more those made before
// their stop landed, none of them an overrun ([sandbox.RequestCount.Straggling]), 0 where
// the main agent gave no answer within the cap.
type straggler interface{ straggling() int }

// spendGapper is a decoder that knows where its run's spend could not be read
// whole: a record it could not read, a read past its bound, a usage it was
// never handed ([sandbox.Result.SpendGap]). Optional: one that cannot miss any
// states none. A request its harness never states a usage for is no gap: no
// read could have found it (docs/guides/budgets-and-spend.md), but one it lost
// and sent again, which every runner's collection marks ([lostShort]).
type spendGapper interface {
	// spendGap is that gap and its sentence, "" for none.
	spendGap() (types.SpendGap, types.SpendGapWhy)
}

// runSpender is a decoder that read the run's OWN spend off its stream: the
// figures its harness states for the calls this process made, which nothing a
// resume or a kill does to the session's totals can add to.
type runSpender interface {
	// runSpend is that spend, and whether the stream stated any.
	runSpend() (runSpend, bool)
}

// unheardSpender is a decoder whose run's spend it filled in from its harness's
// own store, where what it reads itself missed a response: Hermes's
// ([hermesRecord.hold]).
type unheardSpender interface {
	// unheardSpend is the responses filled in and what they spent, 0 for none,
	// and whether the store could not be held against what was heard.
	unheardSpend() (n int, spent runSpend, behind bool)
}

// contextReader is a decoder that reads off its run's stream what the newest
// request of the session the run worked in carried, for the measure of the copy
// the job's box holds as the job ends ([sandbox.Result.LastRequest]): Claude
// Code's off the main thread's assistant lines ([claudeEvents.measure]),
// OpenCode's off the pages of the session's messages its script asks its server
// for once the run has ended ([openCodeContext]).
type contextReader interface {
	// request is that measure, or why the stream gave none.
	request() contextRead
}

// enforcerReporter is a decoder that tells from its stream whether what holds
// the run to its cap in its box ran at all: Copilot's and Pi's extensions.
// unheld says why it did not, "" where it ran or the run had no cap. A REPORT
// NEVER OUTWEIGHS IT, as it does the harness's own words of a failure
// ([Runner.Collect]): the run went on with nothing holding it to its cap.
type enforcerReporter interface {
	unheld() string
}

// repliesAsked is a decoder whose harness asks again for a reply that was cut
// short, in a stream that does not say whether it was started over or continued.
type repliesAsked interface {
	askedReplies() askedReplies
}

// askedReplies is what an answer is joined of: what an earlier prompt's reply
// left of it, and the words of each request for the last one, in order.
type askedReplies struct {
	before string
	parts  []string
}

// replyRecorder is a harness whose session record tells the two apart: askedAgain
// is which of streamed the answer is made of, or an error where the record does
// not show it, and then the answer stays joined.
type replyRecorder interface {
	askedAgain(ctx context.Context, box sandbox.Sandbox, session string, streamed []string) ([]string, error)
}

// limitReporter is a decoder that keeps its run's last limit report line
// ([sandbox.Result.Limits]): Claude Code's `rate_limit_event`.
type limitReporter interface {
	limitReport() string
}

// reviewTeller is a decoder that reads off its run's stream what its harness's own review
// made of the run's steps ([sandbox.Result.Review]).
type reviewTeller interface {
	reviewed() sandbox.Review
}

// limitGate is a harness whose run's limit is its own word only where the
// harness itself failed the run on its vendor's API error, which its exit
// status names ([QwenCode.limitExit]): elsewhere the collection marks the
// run's ending as no limit ([sandbox.Result.NoLimitExit]), so a line the run's
// own output put in the stream (a box file its model can write) sits nothing
// out.
type limitGate interface {
	limitExit(code int) bool
}

// windowReporter is a decoder that reads off its run's stream the context
// window the run's harness reported holding its model to
// ([sandbox.Result.ReportedWindow]): Claude Code's off its result lines
// ([claudeEvents.reportedWindow]).
type windowReporter interface {
	reportedWindow() int64
}

// contextRead is what a [contextReader] read: the measure, its Tokens above
// zero where the stream gave one; else why it gave none, and whether that is a
// reading that failed (a stream of a shape this build does not read, which the
// collection says at warning) rather than a run that left nothing to read.
type contextRead struct {
	measure sandbox.RequestMeasure
	// first is the run's first request's figure ([sandbox.Result.FirstRequest]).
	first  int64
	why    string
	failed bool
}

// runSpend is what one run spent, as its harness stated it: the prompt not served
// from the cache, the cache's reads and writes, the reply, and the price.
type runSpend struct {
	input, cacheRead, cacheWrite, output int
	costUSD                              float64
}

// on is result charged s: the whole prompt, its cached shares beside it, the
// reply and the price — the convention every engine meter charges
// ([sandbox.Result.InputTokens]).
func (s runSpend) on(result sandbox.Result) sandbox.Result {
	result.CacheReadTokens = s.cacheRead
	result.CacheWriteTokens = s.cacheWrite
	result.InputTokens = s.input + s.cacheRead + s.cacheWrite
	result.OutputTokens = s.output
	result.CostUSD = s.costUSD
	return result
}

// covers reports whether s holds at least o's tokens of every kind, so that o is
// a part of what s counts.
func (s runSpend) covers(o runSpend) bool {
	return s.input >= o.input && s.cacheRead >= o.cacheRead && s.cacheWrite >= o.cacheWrite && s.output >= o.output
}

// less is result with what base stated taken off: a continued run's own spend
// where its harness stated the session's. A negative difference passes on for
// the coordinator to floor and report ([sandbox.Result]'s floor,
// sandbox_usage_negative), as every negative count is. The turn count is the
// process's own on every release, so it is never a difference.
func less(result, base sandbox.Result) sandbox.Result {
	result.InputTokens -= base.InputTokens
	result.OutputTokens -= base.OutputTokens
	result.CacheReadTokens -= base.CacheReadTokens
	result.CacheWriteTokens -= base.CacheWriteTokens
	result.CostUSD -= base.CostUSD
	return result
}

// noteReader is a harness that takes a person's notes to its run's turn between
// its own steps, where its launch wires them ([sandbox.RunRequest.Steer]), and
// tells its model so: NoteInstruction is that standing instruction
// ([ClaudeCodeSteerInstruction], [OpenCodeSteerInstruction]), the harness's own
// because where a note appears is the harness's to decide, and the harness adds
// it to the system text of a run its notes can reach ([withNoteInstruction]).
// Optional: a harness not taught to read notes (hooks, a plugin) must not claim
// to, and the instruction and the never-asked warning both follow this.
type noteReader interface{ NoteInstruction() string }

// Output is how the wrapper connects a harness's standard streams in the box —
// where its stdout lands, what its stdin reads — and how its result is read
// back.
type Output struct {
	// Stdout is the file the wrapper redirects the harness's stdout into.
	Stdout string

	// Events says Stdout is an EVENT STREAM, decoded a line at a time by
	// [Harness.Events] — never read whole, because it grows with every tool
	// call the run makes.
	Events bool

	// Result is the file the harness's result is read from, whole
	// ([Harness.Parse]), or "" when the result is the stream's own. Where it
	// differs from Stdout, the wrapper writes the stream's last line into it
	// after the harness exits (where a streaming harness puts its result), and
	// where the wrapper died first, the collection reads that line instead.
	Result string

	// Marks is a file the run's script leaves marks of its own in, which the
	// wrapper adds to the end of Stdout once it has copied Result, or "" for
	// none: printed by the script, a mark would be the last line, and so the
	// result. The read that stands in for the copy passes them over too
	// ([recordMarks.take]).
	Marks string

	// BriefOnStdin says the harness reads its brief on stdin, from a file Start
	// writes ([Paths.Brief]), rather than its argv: OpenCode re-quotes an argv
	// prompt, altering the quotes and code in a brief, while stdin arrives byte
	// for byte. Unset, stdin is /dev/null, so a headless agent never blocks on
	// input.
	BriefOnStdin bool

	// Unset is every variable the wrapper removes from the harness's
	// environment, from whatever source (role.sandbox.env, the image, a login
	// profile), because it switches off something the run depends on. Removed
	// in the wrapper, after the login shell sourced its profile: the one place
	// every source has been read.
	Unset []string
}

// Pinned is one variable the wrapper exports for its harness ([Harness.Pins]): its
// name, and its value as it is written, which the wrapper quotes.
type Pinned struct{ Name, Value string }

// Runner drives one harness through the detached lifecycle.
type Runner struct {
	harness Harness

	// failureBound is how much of the end of a run's error stream's
	// redaction a collection keeps, and the most a composed failure may be:
	// [sandbox.MaxFailureBytes] in every runner [New] builds, what the run's
	// record carries whole beside the coordinator's prefix; from the end, because a process's
	// conclusion is the last thing it prints. The engine's own sentences come
	// first and the stream gets what is left ([failureDetail]). A field so the
	// suite can stage a failure past it in kilobytes, not mebibytes.
	failureBound int

	// lineBound is the longest line of a run's event stream the runner
	// reads: [maxLineBytes] in every runner New builds, a field for the
	// failure bound's reason.
	lineBound int

	// now is the clock a pack's release is bounded by ([releaseContext]):
	// time.Now in every runner New builds, a field so the suite holds a
	// release's deadline to the one its rule gives exactly, not one moved by how
	// long the case has run (internal/fixedwait).
	now func() time.Time

	// memo is what a take's scrub learned of texts it found unchanged
	// ([scrubMemo]): the process's in every runner New builds, a field so a
	// case reads its own.
	memo *scrubMemo

	// keptText is the most text a take keeping its media apart keeps inline
	// ([mediaPlan.inlinePast]); zero is executorkeep.SessionMaxBytes, the text
	// bound. A field so a case refuses a whole archive's text in kilobytes
	// where its box held it within the bound ([sandbox.CarryFallback]).
	keptText int64

	// newTailRedaction is the stream a failure's tail is redacted through
	// ([Runner.tailRedaction]): nil, [redact.NewStream], in every runner New
	// builds; a field so a case stands a stream that refuses in a way no text
	// reaches.
	newTailRedaction func(io.Writer) tailStream
}

var _ sandbox.Runner = (*Runner)(nil)

// A runner names the key its harness hands each call's id under, or none
// ([Runner.CallIDMeta]).
var _ sandbox.CallIdentifier = (*Runner)(nil)

// And states how long its harness waits for one call ([Runner.MCPCallCeiling]).
var _ sandbox.CallCeilinged = (*Runner)(nil)

// Runner says whether its script asks what to do with work still running.
var _ sandbox.HoldAsker = (*Runner)(nil)

// Runner says how its harness shows its model a tool.
var _ sandbox.ToolNamer = (*Runner)(nil)

// And reads what its harness would ask a person at its terminal.
var _ sandbox.Prompter = (*Runner)(nil)

// New wraps a harness in the shared plumbing.
func New(harness Harness) *Runner {
	return &Runner{harness: harness, failureBound: sandbox.MaxFailureBytes, lineBound: maxLineBytes, now: time.Now,
		memo: processScrubMemo}
}

// Name is the harness's config name.
func (r *Runner) Name() string { return r.harness.Name() }

// ReadsNotes reports whether this runner's harness takes a person's notes between
// its steps — see [noteReader]. The coordinator asks it before it says a run
// that succeeded never asked for its notes (internal/sandbox).
func (r *Runner) ReadsNotes() bool { return r.noteInstruction() != "" }

// CallIDMeta is the `_meta` key this runner's harness sends each call's own id
// under, by which the bridge serving its box records each call
// ([sandbox.CallIdentifier]): the key the harness's built-in profile reads
// (harnessprofile's Requests.CallIDMeta) — `claudecode/toolUseId` for Claude
// Code, none for OpenCode, whose `_meta` carries no call id. The profile is the
// one place the key lives, so a harness taught one there is read here unchanged.
// Never an entry's `overrides`: those reach its runs on the engine host, while
// a box's runner is the harness's, shared by every entry; a wrong entry key
// would cost its box's calls their ids, each then read by its place as an
// older build's are.
func (r *Runner) CallIDMeta() string { return callIDKeys()[r.harness.Name()] }

// MCPCallCeiling is how long this runner's harness waits for one bridged call
// whatever its box's settings say, zero for no such ceiling
// ([Harness.MCPCallCeiling], [sandbox.CallCeilinged]).
func (r *Runner) MCPCallCeiling() time.Duration { return r.harness.MCPCallCeiling() }

// NamesTool reports whether name is how this runner's harness shows its model tool
// of server ([Harness.NamesTool], [sandbox.ToolNamer]).
func (r *Runner) NamesTool(name, server, tool string) bool {
	return r.harness.NamesTool(name, server, tool)
}

// Prompts reads and answers what this runner's harness would ask the person at its
// terminal, nil for one that hands no prompt over ([sandbox.Prompter]).
func (r *Runner) Prompts() sandbox.Prompts {
	if prompter, ok := r.harness.(sandbox.Prompter); ok {
		return prompter.Prompts()
	}
	return nil
}

// callIDKeys is the `_meta` key of each harness this build drives
// ([Names]), read off its built-in profile once: every launch asks.
var callIDKeys = sync.OnceValue(func() map[string]string {
	harnesses := Registered()
	keys := make(map[string]string, len(harnesses))
	for _, h := range harnesses {
		if p, ok := harnessprofile.Builtin(h.Name()); ok && p.Requests != nil {
			keys[h.Name()] = p.Requests.CallIDMeta
		}
	}
	return keys
})

// noteInstruction is the standing instruction about notes this runner's harness
// gives its runs, or "" for a harness that takes none — see [noteReader].
func (r *Runner) noteInstruction() string {
	if reader, ok := r.harness.(noteReader); ok {
		return reader.NoteInstruction()
	}
	return ""
}

// Install prepares the box: the artefact directory every file of a run's is
// written under ([Paths.WorkDir]), no other account's to write whatever the
// box's umask ([Paths.CodexSocket]), and the box's own bin directory first on
// the run's PATH ([Paths.BinDir]). The harness ships in the image, which makes
// a coding box a template rather than a per-run build, and provisioning (git
// auth, registry credentials, toolchains) is the launch's setup steps, which
// the manager applies after this returns.
func (r *Runner) Install(ctx context.Context, box sandbox.Sandbox) error {
	box = homeFiles(box)
	paths := PathsFor(box)
	return execOK(ctx, box, "mkdir -p "+shellword.Quote(paths.BinDir())+" && chmod go-w "+shellword.Quote(paths.WorkDir()),
		"preparing "+paths.BinDir())
}

// ClearArtifacts removes what a previous run left in a reused box but the
// checkout, the continued context and the reason to reuse it. Left, a done
// marker fires the completion poll at once, Collect reading the old result;
// hooks, and the relay's wirings ([Paths.BrowserRelay]), name a session the
// job's end closed; end-protocol records ([Paths.JobScript], [Paths.JobEnded])
// aim a request at another process or read as this run's; the session record,
// report, capture, saves and staging are collected as this run's or sit in
// the box; a fresh-session wiring ([Paths.MCPConfigFresh]) sits beside a run
// with none; the relay's log grows past its bound. Directories go whole, so
// nothing stale survives, and every file a run starts with is new to its box
// (across a VM mount a host-replaced file reads as missing for ~1 s). Never
// the session store a run continues, nor its [Paths.SessionDigests].
func (r *Runner) ClearArtifacts(ctx context.Context, box sandbox.Sandbox) ([]sandbox.HomeLeft, error) {
	box = homeFiles(box)
	return r.clear(ctx, box, false)
}

// clear is [Runner.ClearArtifacts], before a launch where launch is set: that
// clear alone removes what a home write killed between its stage and its
// rename left ([clearStaged]), every wrapper of the box done by then.
func (r *Runner) clear(ctx context.Context, box sandbox.Sandbox, launch bool) ([]sandbox.HomeLeft, error) {
	p := PathsFor(box)
	// The work directory is opened first, a run having perhaps locked it, ahead
	// of every step that reads or writes in it (a mend's record, a held home
	// file, a hold's pid); then a Stop hook, a turn's beat and a holds'
	// refresher the run's script left running are ended, waiting for their
	// last write ([holdStops], [heldRefreshStop]), so none marks or tries into
	// this job's files.
	if _, err := box.Exec(ctx, openWorkDir(p)+"\n"+holdStops(p)+heldRefreshStop(p), sandbox.ExecOptions{}); err != nil {
		return nil, fmt.Errorf("executor: opening the work directory and ending a prior run's holds: %w", err)
	}
	if launch {
		if err := clearStaged(ctx, box); err != nil {
			return nil, err
		}
	}
	var left []sandbox.HomeLeft
	// EVERY HARNESS'S, not this run's alone: the box may last have run another.
	// A home file a killed run left holding its settings, the bridge's token
	// among them, is put back first ([homeKeeper]).
	for _, h := range Registered() {
		if k, ok := h.(homeKeeper); ok {
			// A PUT-BACK THAT FAILS FAILS THE CLEAR: the home file would keep the
			// killed run's settings, its bridge token among them, for this run.
			// `che`: a file changed since that run died is said to have been ([heldEdited]).
			kept, err := homeRestored(ctx, box, h.Name(), "che=1; "+k.homeRestore(p))
			if err != nil {
				return nil, err
			}
			left = append(left, kept...)
		}
	}
	// What the clear keeps is left as its readers take it ([keptInShape]).
	// Each listed file goes whatever a run left at it or above it
	// ([clearLaunchFiles]); one that stays is Start's to name at its write.
	// Saves ([Paths.SessionSave]), pack staging ([Paths.SessionPackStaging]), an
	// end mark's leftovers ([holdEndedTemps]) and a killed write's
	// ([sandbox.StagedWrites]) are named per taker, pack
	// or write, so are matched by a glob outside the quotes, else one whose
	// writer stopped part way would stay for the box's life.
	// What a run staged in the home goes first, by its record ([homeStager]).
	work := shellword.Quote(p.WorkDir())
	cmd := "(" + keptInShape(keptRecords(p)) + "); "
	for _, h := range Registered() {
		if s, ok := h.(homeStager); ok {
			cmd += "(" + s.stagedGone(p) + "); "
		}
	}
	cmd += "(" + clearLaunchFiles(p.WorkDir(), r.launchClears(p)...) + "); {\n" +
		clearHomeDirs(p) + "}"
	for _, glob := range clearGlobs {
		cmd += "; rm -rf " + work + "/" + glob
	}
	if _, err := sourced(ctx, box, p, cmd); err != nil {
		return nil, fmt.Errorf("executor: clearing the prior run's artefacts: %w", err)
	}
	return left, nil
}

// clearHomeDirs is the shell removing every harness's [homeArtifactDirHolder]
// directories, each judged by where the directory it stands in really lies
// ([homeInsideShell]), so a link a run left in its place goes as one. NOT KNOWN TO
// BE INSIDE COUNTS AS OUTSIDE: what stands there may be a person's.
// One that stays fails no clear, as no listed file does.
func clearHomeDirs(p Paths) string {
	var b strings.Builder
	b.WriteString(homeInsideShell(p.Home))
	for _, h := range Registered() {
		if a, ok := h.(homeArtifactDirHolder); ok {
			for _, dir := range a.homeArtifactDirs(p) {
				b.WriteString("if crinhome " + shellword.Quote(path.Dir(dir)) + "; then (" + clearLaunchFiles(p.WorkDir(), dir) + "); fi\n")
			}
		}
	}
	return b.String()
}

// sourced runs script by the box's shell sourcing it from [Paths.ClearScript],
// for [Paths.Launch]'s reason: a step of the clear names the home's paths so
// many times that under a long home (3,800 bytes) it passes the one argument
// Linux takes. What stands at that place goes first, the work directory open
// by then ([Runner.ClearArtifacts]).
func sourced(ctx context.Context, box sandbox.Sandbox, p Paths, script string) (sandbox.ExecResult, error) {
	if _, err := box.Exec(ctx, clearLaunchFiles(p.WorkDir(), p.ClearScript()), sandbox.ExecOptions{}); err != nil {
		return sandbox.ExecResult{}, fmt.Errorf("executor: clearing the place of the clear's script: %w", err)
	}
	if err := box.WriteFile(ctx, p.ClearScript(), []byte(script)); err != nil {
		return sandbox.ExecResult{}, fmt.Errorf("executor: writing the clear's script: %w", err)
	}
	return box.Exec(ctx, ". "+shellword.Quote(p.ClearScript()), sandbox.ExecOptions{})
}

// clearGlobs is what the clear removes by a glob in the work directory, each
// named per taker, pack or write ([Runner.ClearArtifacts]).
var clearGlobs = append([]string{saveFiles, packStagingFiles, holdEndedTemps, openCodeCallFiles}, sandbox.StagedWrites...)

// launchClears is every file and directory the clear before a launch removes
// by name ([Runner.ClearArtifacts]): a job's own, and each harness's, whichever
// the box last ran.
func (r *Runner) launchClears(p Paths) []string {
	out := r.harness.Output(p)
	files := []string{p.Done(), p.ExitCode(), p.MemoryBefore(), p.MemoryAfter(), p.Result(), p.Findings(), p.Brief(), p.FreshBrief(), p.RefusedBrief(), p.MeetTold(), p.System(),
		p.BaseResult(),
		p.Launch(), p.HarnessScript(), p.ClearScript(), p.SessionRecord(), p.SessionRecord() + ".next", p.SessionReport(), p.sessionReportStaging(), p.SessionCarried(),
		p.MCPConfig(), p.MCPConfigFresh(), p.MCPServers(),
		p.BrowserRelay(), p.BrowserRelayContinued(), p.BrowserRelayFresh(), p.BrowserRelayLog(),
		p.JobScript(), p.JobScript() + ".next", p.JobEnded(), p.JobEnded() + ".next", p.HeldRefresh(), p.HeldRefresh() + ".next", p.JobClaim(), p.JobRefused(), p.SessionAsked(),
		p.CountRecord(), p.CountRecord() + ".next", p.Over(), p.RunSkillsUnchanged(),
		// THE ERROR STREAM TOO, and the event stream below, so each job
		// writes them as new files: a `>` into the last job's would cut it
		// under a read of it still under way, which then joins two jobs'
		// bytes ([sandbox.ChangeOf]).
		p.Err()}
	files = append(files, packFiles(p.SessionCapture())...)
	files = append(files, p.holdFiles()...)
	files = append(files, p.passFiles()...)
	for i := range executorkeep.SearchedMaxSessions {
		files = append(files, p.SessionSearched(i))
	}
	dirs := []string{p.CommitAttribution(), p.SessionStaging(), p.ProgramStaging(), p.RunSkillsStaged()}
	for _, h := range Registered() {
		if a, ok := h.(artifactHolder); ok {
			files = append(files, a.artifactFiles(p)...)
		}
		if a, ok := h.(artifactDirHolder); ok {
			dirs = append(dirs, a.artifactDirs(p)...)
		}
		// A run's checkout state is remade by every launch's gate, which reads
		// none of an earlier run's once the clear has put its home back.
		if c, ok := h.(checkoutHolder); ok {
			dirs = append(dirs, c.checkoutHome(p).state)
		}
	}
	// The event stream, where it lives apart from the result (which is
	// listed): a new file for the job, as the error stream is, and no peek
	// between the clear and the start shows the last job's as this one's.
	if out.Stdout != p.Result() {
		files = append(files, out.Stdout)
	}
	return append(files, dirs...)
}

// ForgetSessions readies a box to be kept after its turn for its
// conversation's next turn (ADR-0204): what [Runner.ClearArtifacts] removes,
// and what it leaves for a run continuing in place, the box's
// [Paths.SessionDigests]: that next turn continues the session kept on the
// log, which replaces the box's copy ([sandbox.CarriedSession.Replace]), so
// the box holds no record of a session of its own; and the capture, an
// archive no credential scan reads into, goes with the rest.
func (r *Runner) ForgetSessions(ctx context.Context, box sandbox.Sandbox) error {
	box = homeFiles(box)
	left, err := r.ClearArtifacts(ctx, box)
	if err != nil {
		return err
	}
	// NO LAUNCH OF ITS OWN to say it in: logged, with the box.
	for _, h := range left {
		log.WarnContext(ctx, "executor_clear_left_home", "harness", h.Harness, "what", h.What,
			"sandbox_id", box.ID())
	}
	p := PathsFor(box)
	res, err := box.Exec(ctx, clearLaunchFiles(p.WorkDir(), p.SessionDigests()), sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return fmt.Errorf("executor: forgetting the box's session digests: %w", err)
	}
	return nil
}

// execOK runs cmd in box, an error saying doing where it does not exit 0.
func execOK(ctx context.Context, box sandbox.Sandbox, cmd, doing string) error {
	res, err := box.Exec(ctx, cmd, sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return fmt.Errorf("executor: %s: %w", doing, err)
	}
	return nil
}

// shellQuoteAll is paths quoted for sh, one word each, space-separated.
func shellQuoteAll(paths []string) string {
	quoted := make([]string, len(paths))
	for i, path := range paths {
		quoted[i] = shellword.Quote(path)
	}
	return strings.Join(quoted, " ")
}

// Start launches the harness detached and returns its handle.
//
// The job runs uncapped: no wall-clock timer stops it, so a long run may
// finish. On a clean exit the shell writes the exit code into the exit-code
// file and the done marker (non-empty, for the reason on [Paths.Done]). Its
// stdin is closed, or is the brief's file, which ends: with no timer, a
// headless agent blocked on input would hang forever.
func (r *Runner) Start(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest) (_ sandbox.RunHandle, err error) {
	box = homeFiles(box)
	if c, ok := r.harness.(resumer); req.Resume != "" && (!ok || !c.Resumes()) {
		return sandbox.RunHandle{}, fmt.Errorf("executor: %s cannot continue an earlier "+
			"session, and this run asks it to", r.harness.Name())
	}
	// A session id names files in the box and was read back from a box a run's
	// agent could write, so one that is no id a harness mints is refused rather
	// than handed to the run's script as a path.
	if req.Resume != "" && !sandbox.ValidSessionID(req.Resume) {
		return sandbox.RunHandle{}, fmt.Errorf("executor: the session this run continues, %q, is "+
			"not a session id a harness names", req.Resume)
	}
	if err = r.refuseCarried(req); err != nil {
		return sandbox.RunHandle{}, err
	}
	if err = r.refuseSearched(req); err != nil {
		return sandbox.RunHandle{}, err
	}
	if err = r.refuseSkills(req); err != nil {
		return sandbox.RunHandle{}, err
	}
	// A SECOND WIRING IS A CONTINUING RUN'S ALONE: a run that starts a session
	// of its own has one session, and the other token written into its box
	// would be one its model could read and dial as a session it is not in.
	if req.FreshWiring != nil && req.Resume == "" {
		return sandbox.RunHandle{}, fmt.Errorf("executor: this run starts a session of its own and was " +
			"handed a second wiring for one, which only a run that continues a session is handed")
	}
	// AND IT NAMES A BROWSER RELAY UNDER BOTH TOKENS OR NEITHER: under one
	// alone, the session its box started could be the one with no relay, its
	// browser's screen never leaving the box (an engine bug, never a box's).
	if f := req.FreshWiring; f != nil && f.Browser.Set() != req.Browser.Set() {
		return sandbox.RunHandle{}, fmt.Errorf("executor: this run was handed a browser relay's wiring under " +
			"one of its two bridge tokens alone, and is handed one under both or neither")
	}
	// A HOME THE HARNESS DOES NOT RUN OVER REFUSED FIRST, before the clear
	// writes in it.
	if err = r.refuseHome(ctx, box); err != nil {
		return sandbox.RunHandle{}, err
	}
	paths := PathsFor(box)
	// What the session had spent ([sessionTotals]), read before the clear
	// removes it, from the box a continued session lives in: the one its
	// previous job ran in.
	base, err := r.baseResult(ctx, box, paths, req)
	if err != nil {
		return sandbox.RunHandle{}, err
	}
	// Where the last run's harness said it kept its memory, read before the
	// clear removes its stream, and kept for the next launch ([Runner.lastStated]).
	stated, err := r.lastStated(ctx, box, paths)
	if err != nil {
		return sandbox.RunHandle{}, err
	}
	// Which release wrote the copy the box holds, read before the clear removes
	// the last run's record of it.
	writer, unknown, err := r.heldWriter(ctx, box, req)
	if err != nil {
		return sandbox.RunHandle{}, err
	}
	// The artefacts are cleared unconditionally rather than only on a reuse
	// path: the runner cannot tell a fresh box from a reused one, and
	// clearing a fresh box's absent files costs one exec.
	homeLeft, err := r.clear(ctx, box, true)
	if err != nil {
		return sandbox.RunHandle{}, err
	}
	if len(base) > 0 {
		if err = box.WriteFile(ctx, paths.BaseResult(), base); err != nil {
			return sandbox.RunHandle{}, fmt.Errorf("executor: keeping the session's spend so far: %w", err)
		}
	}
	// The carried session, written after the clear (which removes a previous
	// carried archive) and streamed, never held: an archive grows with its
	// session, and a node restoring many seats' sessions would hold each whole.
	// The run's script restores it, or leaves a box that holds it as it is.
	if c := req.Carried; c != nil {
		if err = box.WriteStream(ctx, paths.SessionCarried(), c.Body); err != nil {
			return sandbox.RunHandle{}, fmt.Errorf("executor: writing the session carried "+
				"into the box: %w", err)
		}
	}
	// AND THE SEAT'S OTHER SESSIONS ITS HARNESS SEARCHES, each opened as it is
	// written: one that cannot be is dropped, and the run starts without it.
	var notWritten []executorkeep.SearchedLeftOut
	req.Searched, notWritten = writeSearched(ctx, box, paths, req.Searched)
	// The session the run works in, named before the harness starts
	// ([Harness.Session]).
	session := r.harness.Session(req)
	session.DropsPlans = session.Continues && req.PlansReset
	session.Writer = writer
	if req.Carried != nil {
		session.CarriedWriter = releaseOf(req.Carried.Archive.Version)
		// A COPY NOBODY KNOWS THE WRITER OF gives way to the archive, whose
		// writer is known: alone, it is not continued at all.
		session.Replaces = session.Continues && (session.Replaces || unknown)
	}
	// Final before the config is written, which is where a harness writes the
	// system text from; the notes instruction is the harness's to add
	// ([noteReader]).
	req.System = finalSystem(req.System, paths, req.ReportedRepos)
	// Every address of the job's as this box dials it, under either of its tokens.
	// Here, because every run reaches its harness's config through this one call.
	req = req.DialledFrom(box)
	// THE SEAT'S MEMORY SCOPE EMPTIED BEFORE THE CONFIG IS WRITTEN, so what the
	// config delivers into it is all it holds when the launch lists it, and is
	// never taken for the seat's ([Runner.restoreMemory]); what the box's setup
	// left there listed first, before anything of the seat's is in the box
	// ([memorySetup]), for the clear to keep and the record to carry.
	//
	// RESTORED BEFORE IT where the config is made of a file the seat has a part
	// of, which it could not hold otherwise ([memoryStore.Composes]): such a
	// harness's config writes into the scopes what its row names by itself alone
	// ([memoryStore.Installs]).
	setup, err := r.clearMemory(ctx, box, paths, req, stated)
	if err != nil {
		return sandbox.RunHandle{}, err
	}
	// A START THAT FAILS FROM HERE ON PUTS BACK what WriteConfig held of the
	// box home and wrote there, WriteConfig's own failure included: a run that
	// never started has no script to, and a shared hold it kept would keep the
	// person's own from going back for every other run holding the file.
	defer func() {
		if err != nil {
			err = r.putBackUnstarted(context.WithoutCancel(ctx), box, paths, err)
		}
	}()
	var memoryLaunch string
	row, _ := memoryOf(r.harness.Name())
	if row.Composes != nil {
		if memoryLaunch, err = r.restoreMemory(ctx, box, paths, req, setup); err != nil {
			return sandbox.RunHandle{}, err
		}
	}
	configPath, err := r.harness.WriteConfig(ctx, box, req, session, paths)
	if err != nil {
		return sandbox.RunHandle{}, err
	}
	if err = writeRelayWirings(ctx, box, paths, req); err != nil {
		return sandbox.RunHandle{}, err
	}
	if row.Composes == nil {
		if memoryLaunch, err = r.restoreMemory(ctx, box, paths, req, setup); err != nil {
			return sandbox.RunHandle{}, err
		}
	}
	// THE CREDIT ON THE RUN'S COMMITS, where its request asks for it: the
	// hook here, and the wrapper pointing git at it ([installAttribution]).
	hooks := ""
	if req.Attribution != nil {
		if err = installAttribution(ctx, box, paths, *req.Attribution); err != nil {
			return sandbox.RunHandle{}, err
		}
		hooks = paths.GitHooks()
	}
	out := r.harness.Output(paths)
	inner := withBoxBin("sh "+shellword.Quote(paths.HarnessScript()), paths)
	script, err := wrapperScript(inner, out, r.movedPins(setup.placing, paths, r.harness.Pins(ctx, req, paths)), paths, hooks, directHosts(req), req.Env, req.Held)
	if err != nil {
		return sandbox.RunHandle{}, err
	}
	if out.BriefOnStdin {
		brief, fresh, refused := req.Brief, req.FreshBrief, req.RefusedBrief
		if _, ok := r.harness.(commandReader); ok {
			brief, fresh, refused = briefNotACommand(brief), briefNotACommand(fresh), briefNotACommand(refused)
		}
		if err = box.WriteFile(ctx, paths.Brief(), []byte(brief)); err != nil {
			return sandbox.RunHandle{}, fmt.Errorf("executor: writing the brief: %w", err)
		}
		// AND THE BRIEF A SESSION OF ITS OWN IS HANDED, for a run that
		// continues one: its script points its harness at it where it starts
		// a new session in the one's place ([sandbox.RunRequest.FreshBrief]).
		if session.Continues && fresh != "" {
			if err = box.WriteFile(ctx, paths.FreshBrief(), []byte(fresh)); err != nil {
				return sandbox.RunHandle{}, fmt.Errorf("executor: writing the brief a new session is handed: %w", err)
			}
		}
		// AND THAT BRIEF TOLD UNDER A REFUSAL, for a script that refuses to
		// resume the session ([sandbox.RunRequest.RefusedBrief]).
		if session.Continues && refused != "" {
			if err = box.WriteFile(ctx, paths.RefusedBrief(), []byte(refused)); err != nil {
				return sandbox.RunHandle{}, fmt.Errorf("executor: writing the brief a refused session's run is handed: %w", err)
			}
		}
	}

	if told := meetTold(req.Brief); told != "" {
		if err = box.WriteFile(ctx, paths.MeetTold(), []byte(told)); err != nil {
			return sandbox.RunHandle{}, fmt.Errorf("executor: writing what the brief tells of a meet: %w", err)
		}
	}

	// A login shell, because a harness installed through nvm, asdf or similar
	// is on PATH only after a profile a login shell sources. So PATH inside is
	// the profile's, which is why the box's bin directory is prepended inside
	// the script ([withBoxBin]): an export around it would be replaced. The
	// wrapper reaches the shell as a file it sources, and the harness's script
	// the wrapper as a file it runs, never either as an argument
	// ([Paths.Launch], [Paths.HarnessScript]).
	if err = box.WriteFile(ctx, paths.HarnessScript(),
		[]byte(r.harness.Script(req, session, paths, configPath))); err != nil {
		return sandbox.RunHandle{}, fmt.Errorf("executor: writing the harness's script: %w", err)
	}
	if err = box.WriteFile(ctx, paths.Launch(), []byte(script)); err != nil {
		return sandbox.RunHandle{}, fmt.Errorf("executor: writing the run's script: %w", err)
	}
	// NOTHING OF THE JOB HAS RUN until here, whatever failed above ([sandbox.RunRequest.Begin]).
	if req.Begin != nil {
		if err = req.Begin(ctx); err != nil {
			return sandbox.RunHandle{}, err
		}
	}
	// NOT [shellword.Login]: the job's output is the run's own stream, read whole.
	pid, err := box.StartBackground(ctx, "sh -lc "+shellword.Quote(". "+shellword.Quote(paths.Launch())),
		sandbox.ExecOptions{Env: req.Env})
	if err != nil {
		return sandbox.RunHandle{}, fmt.Errorf("executor: starting %s: %w", r.harness.Name(), err)
	}
	log.InfoContext(ctx, "harness_started", "harness", r.harness.Name(), "pid", pid,
		"session", session.ID, "continues", session.Continues, "carried", req.Carried != nil)
	return sandbox.RunHandle{CommandID: pid, SessionID: session.ID, FreshSessionID: session.Fresh,
		MemoryLaunch: memoryLaunch, SearchedNotWritten: notWritten, HomeLeft: homeLeft}, nil
}

// putBackUnstarted puts back what the harness's run held of the box home and
// wrote there ([Runner.putBackRun]) where the run failed to start from
// [Harness.WriteConfig] on, answering err with what would not go back joined
// to it. Only once its job is known not to run: a box's start can fail after
// the job began (an exec cut off once the job was backgrounded, an unrecorded
// group the box then kills), and a put-back under a running harness would give
// the person's own back for the harness to write over. So it takes the job's
// claim ([Paths.JobClaim]) first; where the job took it, the job is ended first
// ([Runner.endBegun]): its caller abandons the box, killing it with no trap
// run and no clear to follow.
func (r *Runner) putBackUnstarted(ctx context.Context, box sandbox.Sandbox, paths Paths, err error) error {
	if _, keeps := r.harness.(homeKeeper); !keeps {
		return err
	}
	claim, claimErr := box.Exec(ctx, jobClaim(paths), sandbox.ExecOptions{})
	if claimErr != nil {
		return errors.Join(err, fmt.Errorf("executor: the box home's own files the run held were not put back, "+
			"as whether its job began could not be read; the box's next clear puts them back: %w", claimErr))
	}
	if claim.ExitCode != 0 {
		if endErr := r.endBegun(ctx, box, paths); endErr != nil {
			return errors.Join(err, fmt.Errorf("executor: the job had begun as its start failed, and %w, so the "+
				"box home's own files it held were not put back: the box's next clear puts them back, or, the box "+
				"gone, the next hold of a shared file once the run's lapsed", endErr))
		}
	}
	return errors.Join(err, r.putBackRun(ctx, box, paths))
}

// putBackRun puts back the files of the box home the harness's run held
// ([homeKeeper]), as the clear does for every harness
// ([Runner.ClearArtifacts]). What a lost record leaves of the run's is logged:
// the launch that failed has no transcript to say it.
func (r *Runner) putBackRun(ctx context.Context, box sandbox.Sandbox, paths Paths) error {
	k, ok := r.harness.(homeKeeper)
	if !ok {
		return nil
	}
	left, err := homeRestored(ctx, box, r.harness.Name(), k.homeRestore(paths))
	for _, l := range left {
		log.WarnContext(ctx, "executor_home_left", "harness", l.Harness, "what", l.What)
	}
	return err
}

// endBegunPoll is how often [Runner.endBegun] reads a begun job's end: each
// read is one exec in the box (tens of milliseconds in a container, a hundred
// or more in a pod), at most fifty over the [sandbox.JobKillWait] it waits.
const endBegunPoll = 200 * time.Millisecond

// endBegun ends a job that began though its start failed, which answered no
// handle, through its end protocol ([Runner.AskEnd]). It refuses the job
// ([Paths.JobRefused]) and only then reads the script it published: with none,
// a script that begins later finds itself refused before its harness, so there
// is nothing to wait for. One published is asked to end by the box's last job
// ([sandbox.Sandbox.EndJob]), and is ended once its wrapper marks its end
// ([Paths.Done]: a [harnessOver] may be followed by the script's next harness)
// within [sandbox.JobKillWait], its harness's stop and the kernel's. One no
// process of the job any more (its box killed it) is ended.
func (r *Runner) endBegun(ctx context.Context, box sandbox.Sandbox, paths Paths) error {
	var asked time.Time
	tick := time.NewTicker(endBegunPoll)
	defer tick.Stop()
	for {
		res, err := box.Exec(ctx, refuseJob(paths), sandbox.ExecOptions{})
		if err == nil && res.ExitCode != 0 {
			err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
		}
		if err != nil {
			return fmt.Errorf("it could not be refused, nor its end read: %w", err)
		}
		if strings.TrimSpace(res.Stdout) == "done" {
			return nil
		}
		if asked.IsZero() {
			if strings.TrimSpace(res.Stdout) == "" {
				return nil
			}
			script, ok := parseJobScript(res.Stdout)
			if !ok {
				return fmt.Errorf("its script's record %q names no script to end", firstLine(res.Stdout, transcriptDetailLimit))
			}
			switch err := box.EndJob(ctx, "", script); {
			case errors.Is(err, sandbox.ErrNotJobProcess):
				return nil
			case err != nil:
				return fmt.Errorf("its script could not be asked to end: %w", err)
			}
			asked = time.Now()
		}
		if time.Since(asked) >= sandbox.JobKillWait {
			return fmt.Errorf("it did not end within %s of being asked", sandbox.JobKillWait)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("its end was not waited for: %w", context.Cause(ctx))
		case <-tick.C:
		}
	}
}

// refuseJob is the shell refusing the job ([Paths.JobRefused]), then printing
// `done` where its wrapper marked its end ([isDone]), else the script it
// published ([Paths.JobScript]), else what the marker holds, nothing for a job
// that published neither.
func refuseJob(paths Paths) string {
	q := shellword.Quote
	return ": > " + q(paths.JobRefused()) + " || exit 1; ebm=$(cat " + q(paths.Done()) + " 2> /dev/null); case $ebm in ''|" +
		harnessOver + ") cat " + q(paths.JobScript()) + ` 2> /dev/null || printf %s "$ebm";; *) echo done;; esac`
}

// writeSearched writes each of searched into box, the i-th written at
// [Paths.SessionSearched](i), each opened only as it is written and streamed
// as the carried session is, and answers those written and those not. One
// whose open or write fails is dropped, whatever it left at its path removed,
// and named with why, so its run searches the rest.
func writeSearched(ctx context.Context, box sandbox.Sandbox, paths Paths,
	searched []sandbox.SearchedSession) ([]sandbox.SearchedSession, []executorkeep.SearchedLeftOut) {

	var written []sandbox.SearchedSession
	var dropped []executorkeep.SearchedLeftOut
	for _, s := range searched {
		at := paths.SessionSearched(len(written))
		body, err := s.Open(ctx)
		if err == nil {
			err = errors.Join(box.WriteStream(ctx, at, body), body.Close())
		}
		if err == nil {
			written = append(written, s)
			continue
		}
		_, rmErr := box.Exec(context.WithoutCancel(ctx), "rm -f "+shellword.Quote(at), sandbox.ExecOptions{})
		log.WarnContext(ctx, "executor_searched_session_unwritten", "session", s.Archive.SessionID,
			"turn", s.Turn, "error", redact.Secrets(errors.Join(err, rmErr).Error()))
		dropped = append(dropped, executorkeep.SearchedLeftOut{Turn: s.Turn, Session: s.Archive.SessionID,
			Why: executorkeep.SearchedNotWritten})
	}
	return written, dropped
}

// writeRelayWirings writes where the run's browser relay posts, as
// browser.RelayWiring, for its script's relay step ([relayStep]): nothing for
// a run whose browser relays no screen; a run of one session's
// [Paths.BrowserRelay]; a continuing run's two, one under each of its bridge
// tokens, of which its script keeps the one for the session its box started.
func writeRelayWirings(ctx context.Context, box sandbox.Sandbox, paths Paths, req sandbox.RunRequest) error {
	if !req.Browser.Set() {
		return nil
	}
	type wiring struct {
		file  string
		route sandbox.BrowserWiring
	}
	files := []wiring{{paths.BrowserRelay(), req.Browser}}
	if f := req.FreshWiring; f != nil {
		files = []wiring{{paths.BrowserRelayContinued(), req.Browser}, {paths.BrowserRelayFresh(), f.Browser}}
	}
	for _, w := range files {
		body, err := json.Marshal(browser.RelayWiring{V: browser.RelayWiringVersion, URL: w.route.URL, Job: w.route.Job})
		if err != nil {
			return fmt.Errorf("executor: encoding the browser relay's wiring: %w", err)
		}
		if err = box.WriteFile(ctx, w.file, body); err != nil {
			return fmt.Errorf("executor: writing the browser relay's wiring: %w", err)
		}
	}
	return nil
}

// refuseCarried is why req's carried session ([sandbox.RunRequest.Carried])
// cannot be restored by this runner, or nil where there is none or it can: a
// harness that carries no session, an archive another harness wrote or another format
// lays out, one that is not the session the run continues, or one with no
// bytes. Refused rather than started: a run handed a session to continue, that
// could only start a new one, would be answered as if it remembered.
func (r *Runner) refuseCarried(req sandbox.RunRequest) error {
	c := req.Carried
	if c == nil {
		return nil
	}
	carries, ok := r.harness.(carrier)
	switch {
	case !ok:
		return fmt.Errorf("executor: %s carries no session between boxes, and this run was "+
			"handed one", r.harness.Name())
	case c.Archive.Harness != r.harness.Name():
		return fmt.Errorf("executor: the carried session was written by %q, and this run is on "+
			"%s: a session is continued only by the harness that wrote it", c.Archive.Harness, r.harness.Name())
	case c.Archive.Format != carries.ArchiveFormat():
		return fmt.Errorf("executor: the carried session's archive is format %d, and this build "+
			"restores %s's format %d alone", c.Archive.Format, r.harness.Name(), carries.ArchiveFormat())
	case req.Resume == "" || c.Archive.SessionID != req.Resume:
		return fmt.Errorf("executor: the carried session %q is not the one this run continues (%q)",
			c.Archive.SessionID, req.Resume)
	case c.Body == nil:
		return fmt.Errorf("executor: the carried session %q has no archive to restore",
			c.Archive.SessionID)
	}
	return nil
}

// refuseSearched refuses a run handed the seat's other sessions
// ([sandbox.RunRequest.Searched]) that its harness does not search, more than
// [executorkeep.SearchedMaxSessions], or one another harness or format wrote:
// each is taken into the store as its harness writes one.
func (r *Runner) refuseSearched(req sandbox.RunRequest) error {
	if len(req.Searched) == 0 {
		return nil
	}
	carries, ok := r.harness.(sessionSearcher)
	switch {
	case !ok:
		return fmt.Errorf("executor: %s searches no other session, and this run was handed some", r.harness.Name())
	case len(req.Searched) > executorkeep.SearchedMaxSessions:
		return fmt.Errorf("executor: this run was handed %d other sessions to search, past the %d one is handed",
			len(req.Searched), executorkeep.SearchedMaxSessions)
	}
	for _, s := range req.Searched {
		switch {
		case s.Archive.Harness != r.harness.Name() || s.Archive.Format != carries.ArchiveFormat():
			return fmt.Errorf("executor: the searched session %q is %q's format %d, and this run takes %s's "+
				"format %d alone", s.Archive.SessionID, s.Archive.Harness, s.Archive.Format, r.harness.Name(),
				carries.ArchiveFormat())
		case !sandbox.ValidSessionID(s.Archive.SessionID):
			return fmt.Errorf("executor: the searched session %q is not a session id a harness names",
				s.Archive.SessionID)
		case s.Open == nil:
			return fmt.Errorf("executor: the searched session %q has no archive to take in", s.Archive.SessionID)
		}
	}
	return nil
}

// openWorkDir is the shell opening the box's work directory where a run
// locked it, never through a link: the box's own user may chmod what it owns.
func openWorkDir(p Paths) string {
	work := shellword.Quote(p.WorkDir())
	return "if [ -d " + work + " ] && [ ! -L " + work + " ]; then chmod u+rwx -- " + work + " 2>/dev/null; fi"
}

// baseResult is the result the job before req left in box, for a run that
// continues its session on a harness whose result may state the session's spend
// ([sessionTotals]), and "" for every other run.
//
// One the box cannot give back is no base: the run still starts (it is the
// work a person waits for), charged what its harness states and logged so an
// overcharge has a cause on record. A read that failed outright fails the
// start, for the launch to retry. A box a session was carried into
// ([sandbox.RunRequest.Carried]) is expected to hold none, as carrying needs a
// release that states each run's own spend ([claudeCarryFloor]). A job before
// that stopped before its result was charged nothing, so the base it kept is
// carried forward and the next result is charged its calls too.
func (r *Runner) baseResult(ctx context.Context, box sandbox.Sandbox, paths Paths, req sandbox.RunRequest) ([]byte, error) {
	if _, totals := r.harness.(sessionTotals); !totals || req.Resume == "" {
		return nil, nil
	}
	out := r.harness.Output(paths)
	if out.Result == "" {
		return nil, nil
	}
	// A WORK DIRECTORY OR RESULT THE RUN LOCKED would hide the base, and the
	// session's whole spend would be charged again: opened first, as the clear
	// opens the directory, each result where it is a file of the box's own.
	open := openWorkDir(paths)
	for _, f := range []string{out.Result, paths.BaseResult()} {
		q := shellword.Quote(f)
		open += "; if [ -f " + q + " ] && [ ! -L " + q + " ]; then chmod u+r -- " + q + " 2>/dev/null; fi"
	}
	if _, err := box.Exec(ctx, open, sandbox.ExecOptions{}); err != nil {
		return nil, fmt.Errorf("executor: opening the work directory before reading the session's spend: %w", err)
	}
	raw, refusal, err := readWholeBytes(ctx, box, out.Result, "the result the job before it left")
	if err != nil {
		return nil, fmt.Errorf("executor: reading what the continued session had spent: %w", err)
	}
	if refusal == "" && r.statesTotalsOf(raw, req.Resume) {
		return raw, nil
	}
	blank := len(bytes.TrimSpace(raw)) == 0
	if refusal == "" && blank && req.Carried != nil {
		return nil, nil
	}
	if req.Carried == nil {
		kept, keptRefusal, err := readWholeBytes(ctx, box, paths.BaseResult(), "the base the job before it kept")
		if err != nil {
			return nil, fmt.Errorf("executor: reading what the continued session had spent: %w", err)
		}
		if keptRefusal == "" && r.statesTotalsOf(kept, req.Resume) {
			return kept, nil
		}
	}
	if refusal == "" && !blank {
		refusal = "it is no result of the session this run continues"
	}
	log.WarnContext(ctx, "harness_session_spend_unread", "harness", r.harness.Name(),
		"detail", "this run continues a session, and the result the job before it left "+
			"could not be read, so the run is charged the spend its harness states, which counts "+
			"the session's earlier jobs again", "refusal", refusal)
	return nil, nil
}

// statesTotalsOf reports whether raw is a harness result naming session, so
// what it states is that session's totals.
func (r *Runner) statesTotalsOf(raw []byte, session string) bool {
	if len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	got := r.harness.Parse(raw).SessionID
	return sandbox.ValidSessionID(got) && got == session
}

// ownSpend is result charged what this run spent ([sessionTotals],
// [runSpender]): the spend its own stream stated, where it stated any; else,
// for a run that continued a session on a harness that restores its totals,
// the result less the base kept when the run took it up ([Paths.BaseResult]);
// else the result as stated, which is the run's own. Only a run that did
// continue its session, as its script recorded ([sessionRecord]), and whose
// result states that session's totals has the base taken off: one that started
// a new session, or stopped before its result, would be charged below nothing.
func (r *Runner) ownSpend(base *piece, result sandbox.Result, streamed *runSpend, rec sessionRecord,
	stated string) (sandbox.Result, error) {

	if streamed != nil {
		return streamed.on(result), nil
	}
	totals, ok := r.harness.(sessionTotals)
	if !ok || !rec.continued || base == nil {
		return result, nil
	}
	raw, refusal, err := base.whole()
	if err != nil {
		return sandbox.Result{}, err
	}
	if refusal != "" || len(bytes.TrimSpace(raw)) == 0 {
		// NO BASE: a run that started a session of its own, or one whose
		// base could not be kept ([Runner.baseResult] said so).
		return result, nil
	}
	if !totals.TotalsRestored(rec.release) {
		return result, nil
	}
	// Only a result naming the base's own session (stated) has them taken off:
	// one that stopped before its result states none.
	parsed := r.harness.Parse(raw)
	if !sandbox.ValidSessionID(stated) || stated != parsed.SessionID {
		return result, nil
	}
	return less(result, parsed), nil
}

// jobClaim is the shell taking a launch's claim ([Paths.JobClaim]) by an
// exclusive create, failing where another took it: the job's wrapper as it
// begins, or a failed start's put-back ([Runner.putBackUnstarted]).
func jobClaim(paths Paths) string {
	return "( set -C; : > " + shellword.Quote(paths.JobClaim()) + " ) 2> /dev/null"
}

// wrapperScript is the shell line a job runs under: the harness with its stdout
// and stderr redirected, then its result, its exit code and its done marker.
//
// The exit status is the harness's own: read into code before anything else
// runs, with the result line copied after the harness exits rather than piped
// beside it, since a plain `sh` has no pipefail. hooks is the directory the
// run's git takes its hooks from ([attributionExports]), or "" for a run that
// credits nothing; direct the hosts its harness reaches past any proxy
// ([noProxyExports]); env the job's own environment ([boxExports]). A pin no
// assignment can carry ([envfile.FormatAssignment]) refuses the run before its
// job starts.
func wrapperScript(inner string, out Output, pins []Pinned, paths Paths, hooks string,
	direct []string, env, held map[string]string) (string, error) {
	stdin := "/dev/null"
	if out.BriefOnStdin {
		stdin = shellword.Quote(paths.Brief())
	}
	switches, err := harnessSwitches(out, pins)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	// THE JOB'S CLAIM FIRST, so a start whose failure put the run's home back
	// first never runs its harness ([Runner.putBackUnstarted]).
	b.WriteString(jobClaim(paths) + " || exit 1; ")
	b.WriteString(switches + boxExports(env, held))
	// AFTER THE PROFILE, BEFORE THE HARNESS, for the reason the unset is: an
	// entry exported around the shell would be replaced by a profile that
	// sets the count.
	if hooks != "" {
		b.WriteString(attributionExports(hooks))
	}
	b.WriteString(noProxyExports(direct))
	// THE JOB'S MEMORY DOMAIN EITHER SIDE OF ITS HARNESS, so a kill the kernel
	// made for memory meanwhile is told from any other end ([Paths.MemoryBefore]).
	fmt.Fprintf(&b, "%s\ncrewlet_memory > %s 2>/dev/null; ", sandbox.MemoryDomainScript,
		shellword.Quote(paths.MemoryBefore()))
	fmt.Fprintf(&b, "%s < %s > %s 2> %s; code=$?; crewlet_memory > %s 2>/dev/null; ",
		inner, stdin, shellword.Quote(out.Stdout), shellword.Quote(paths.Err()),
		shellword.Quote(paths.MemoryAfter()))
	if out.Result != "" && out.Result != out.Stdout {
		fmt.Fprintf(&b, "tail -n 1 %s > %s; ", shellword.Quote(out.Stdout), shellword.Quote(out.Result))
	}
	if out.Marks != "" {
		fmt.Fprintf(&b, "[ ! -s %[1]s ] || cat %[1]s >> %[2]s; ", shellword.Quote(out.Marks), shellword.Quote(out.Stdout))
	}
	fmt.Fprintf(&b, "echo $code > %s; echo $code > %s",
		shellword.Quote(paths.ExitCode()), shellword.Quote(paths.Done()))
	return b.String(), nil
}

// harnessSwitches is the shell that sets a harness's environment as its
// launch does, after the login shell's profile: every [Output.Unset] name
// removed, then every pin exported over what any source gave it. The one
// text the wrapper and every read of the harness's release run
// ([releaseAsk]).
func harnessSwitches(out Output, pins []Pinned) (string, error) {
	var b strings.Builder
	// A STATEMENT OF ITS OWN, before the harness's: an assignment prefix on the
	// command could only add to its environment, never remove from it.
	if len(out.Unset) > 0 {
		fmt.Fprintf(&b, "unset %s; ", strings.Join(out.Unset, " "))
	}
	// And the pins after the unsets, so each replaces what an earlier source
	// gave it, written as envfile writes an assignment, the one form a dotenv
	// reader and `source` agree on: a value either would misread is refused.
	for _, pin := range pins {
		line, err := envfile.FormatAssignment(pin.Name, pin.Value)
		if err != nil {
			return "", fmt.Errorf("executor: pinning %s for the harness: %w", pin.Name, err)
		}
		b.WriteString(line + "; ")
	}
	return b.String(), nil
}

// releaseAsk is h's version command (version) run in a box as h's launch runs
// h, under [unrequestedSwitches]: a read of the release precedes any run and
// no pin a request moves picks the release (package doc, "A box's release is
// pinned"), then what h's every start follows ([startsFrom]), or as h reads its
// own ([releaseReader]). A subshell, so the switches end with the read and a
// script that goes on sees its own environment.
func releaseAsk(ctx context.Context, h Harness, paths Paths, version string) (string, error) {
	switches, err := unrequestedSwitches(ctx, h, paths)
	if err != nil {
		return "", fmt.Errorf("executor: asking the box's %s for its release: %w", h.Name(), err)
	}
	if r, ok := h.(releaseReader); ok {
		return "(" + switches + r.releaseShell(paths) + ")", nil
	}
	if s, ok := h.(startsFrom); ok {
		switches += s.startsFrom(paths)
	}
	return "(" + switches + "exec " + version + " < /dev/null)", nil
}

// unrequestedSwitches are the [harnessSwitches] h's launch sets whatever its
// request: of h's [Harness.Output] and its pins for a request naming nothing,
// for a read of the box as h will start in it, before any run.
func unrequestedSwitches(ctx context.Context, h Harness, paths Paths) (string, error) {
	return harnessSwitches(h.Output(paths), h.Pins(ctx, sandbox.RunRequest{}, paths))
}

// finalSystem appends the report instruction, addressed at this box, to the
// run's standing instructions, naming which pushes the engine reports for it
// (native: the Gitlet repositories it may push to). Composed here because the
// findings path belongs to the box the run lands in, unknown when the request
// is built; on the system side because it is how every run works, not its task.
func finalSystem(system string, paths Paths, native []string) string {
	parts := make([]string, 0, 2)
	if system = strings.TrimSpace(system); system != "" {
		parts = append(parts, system)
	}
	parts = append(parts, strings.TrimSpace(FindingsInstruction(paths.Findings(), native)))
	return strings.Join(parts, "\n\n")
}

// withNoteInstruction is a run's final system text followed by its harness's
// instruction about notes ([noteReader]), the last of its standing
// instructions. The harness adds it, and only where a note can arrive, or it
// would describe a channel that never opens: whether one can is known only
// where the run starts, as a Claude Code box decides from its harness's
// release ([claudeNotesGate]).
func withNoteInstruction(system, instruction string) string {
	if system == "" {
		return instruction
	}
	return system + "\n\n" + instruction
}

// withBoxBin prepends the box's own bin directory ([Paths.BinDir]) to PATH for
// one command, so an executable a setup step installed there resolves ahead of
// the image's.
func withBoxBin(cmd string, paths Paths) string {
	return "PATH=" + shellword.Quote(paths.BinDir()) + `:"$PATH" ` + cmd
}

// Poll reports what is known of the detached job ([sandbox.JobState]) from two
// signals, since there is no run-time TTL and a finished or dead job must never
// wedge the run: the done marker, which the wrapper writes however the harness
// exits (ENDED); and, with none, the backend's account of the wrapper
// ([sandbox.Sandbox.Job]): a pid in the box's namespace or a reusable host pid,
// gone while an engine watched it (ENDED) or with the engine that last saw it
// (LOST), the marker read again before a job is answered lost. A failed read
// never skips the liveness probe, or a dead job would poll as running for good;
// its error is reported beside "running". A live wrapper is RUNNING, FINISHING
// once its harness says only its own passes run ([finisher]), or CLOSING once
// its harness is over ([harnessOver]): the engine times a script, never a
// harness.
func (r *Runner) Poll(ctx context.Context, box sandbox.Sandbox, handle sandbox.RunHandle) (sandbox.JobState, error) {
	box = homeFiles(box)
	paths := PathsFor(box)
	marker, readErr := box.ReadFile(ctx, paths.Done())
	if readErr == nil && isDone(marker) {
		return sandbox.JobEnded, nil
	}
	working := sandbox.JobRunning
	switch {
	case readErr != nil:
	case len(marker) > 0:
		working = sandbox.JobClosing
	default:
		// ITS AGENT DONE, its harness's own passes left ([finisher]): a marker
		// that cannot be read leaves it working, as one with no passes is.
		if _, finishing, err := r.PassMark(ctx, box, handle); err == nil && finishing {
			working = sandbox.JobFinishing
		}
	}
	if handle.CommandID == "" {
		return working, readErr
	}
	state, err := box.Job(ctx, handle.CommandID)
	if err != nil || !state.Over() {
		// An unreadable liveness probe is not proof of death, and declaring
		// the run over on one would collect a partial result from a job
		// that is still working. The next tick asks again.
		return working, readErr
	}
	if state == sandbox.JobLost {
		if again, err := box.ReadFile(ctx, paths.Done()); err == nil && isDone(again) {
			return sandbox.JobEnded, nil
		}
	}
	log.WarnContext(ctx, "harness_process_gone",
		"harness", r.harness.Name(), "pid", handle.CommandID, "job", string(state))
	return state, nil
}

// Collect reads the finished job's result out of the box. The event stream is
// decoded a line at a time ([eachLine]) and the error stream redacted from its
// start, its end kept ([Runner.readFailureTail]), so neither is refused for its size. A piece read
// whole (report, question, result line, exit code) past [sandbox.MaxFileBytes],
// or any piece whose path the box refused ([refusedPiecePath], which a retry
// would read again), degrades only itself: described, the run
// not a success, its tokens, refs and transcript still collected and charged.
// A read that fails is an error. Everything is redacted whole before anything
// is bounded, since a secret cut in two survives as fragments; report and
// failure leave whole, and the transcript as the record keeps it, its
// redaction streamed ([transcriptLines]): the coordinator bounds what is sent,
// in one place.
func (r *Runner) Collect(ctx context.Context, box sandbox.Sandbox, handle sandbox.RunHandle,
	answers *queue.AnswerBudget) (collected sandbox.Result, _ error) {
	box = homeFiles(box)
	paths := PathsFor(box)
	out := r.harness.Output(paths)
	// EVERY PIECE OPENED, WEIGHED AND HELD before any is read (collectpieces.go),
	// the event stream from the checkpoint the run's reading holds, MOVED here.
	pieces, openErr := r.openCollection(ctx, box, paths, out, r.checkpointOf(handle.Reading, out.keepsLast()))
	if openErr != nil {
		return sandbox.Result{}, openErr
	}
	pieces.recording()
	// What it gave up goes back with whatever it returns, a failure's
	// included, for the node that read the box to count.
	defer func() { collected.Withheld = pieces.withheld }()
	defer pieces.close()
	release, holdErr := holdCollection(ctx, answers, pieces)
	if holdErr != nil {
		return sandbox.Result{}, holdErr
	}
	defer release()
	var refused []string

	var (
		result sandbox.Result
		ended  bool
		// begun is [decodedStream.begun]; a harness with no stream shows no start.
		begun     = !out.Events
		spent     *runSpend
		request   contextRead
		window    int64
		limits    string
		requests  int
		main      int
		unheld    string
		inFlight  int
		undecided int
		// straggling is what the end of a run at rest lets past its cap, the stream's
		// beside it ([straggler]).
		straggling = handle.Straggling
		gap        types.SpendGap
		gapWhy     types.SpendGapWhy
		subagents  types.SubagentGap
		shells     []string
		more       int
		// review is [decodedStream.review].
		review sandbox.Review
		lost   lostSigns
		// noneAnswered is [decodedStream.noneAnswered].
		noneAnswered bool
		// told is [decodedStream.told].
		told string
		// storeBehind is [decodedStream.storeBehind].
		storeBehind bool
		// replies is [decodedStream.replies].
		replies askedReplies
		// stepsUnknown is a count that could not tell the agents' steps
		// ([errGrokUnmarked]).
		stepsUnknown bool
		// uncounted is a store that gave no count, which leaves the stream's:
		// requests, a session's title among them, and no agents' steps.
		uncounted bool
		// tally is the store's count where a log of its could not be told to
		// be the run's ([storeTally]).
		tally storeTally
		// recordUnheld is unheld set by a record the stream could not read
		// alone, which a store's count of the steps answers ([storeCounted]).
		recordUnheld bool
	)
	var last streamLast
	if out.Events {
		streamed, refusal, err := r.decodeStream(ctx, pieces, out.keepsLast())
		if err != nil {
			return sandbox.Result{}, err
		}
		if refusal != "" {
			refused = append(refused, refusal)
		}
		result, spent, request = streamed.result, streamed.spent, streamed.request
		gap, gapWhy, subagents = streamed.gap, streamed.gapWhy, streamed.subagents
		shells, more = streamed.shells, streamed.shellsMore
		review = streamed.review
		window, limits, ended, begun = streamed.window, streamed.limits, streamed.ended, streamed.begun
		requests, main = streamed.requests, streamed.main
		unheld, inFlight, straggling = streamed.unheld, streamed.inFlight, straggling+streamed.straggling
		undecided, last, lost = streamed.undecided, streamed.last, streamed.lost
		noneAnswered, told, storeBehind = streamed.noneAnswered, streamed.told, streamed.storeBehind
		replies = streamed.replies
		if n, s := streamed.unheard, streamed.unheardSpent; n > 0 {
			log.InfoContext(ctx, "harness_spend_unheard", "harness", r.harness.Name(), "requests", n, "input_tokens", s.input,
				"output_tokens", s.output, "cache_read_tokens", s.cacheRead, "cache_write_tokens", s.cacheWrite)
		}
		if streamed.unread != "" {
			pieces.withheld = append(pieces.withheld, sandbox.Withholding{Piece: sandbox.WithheldRequestRecord,
				Reason: streamed.unread})
			if handle.TurnCap > 0 && unheld == "" {
				unheld, recordUnheld = uncountedCap(handle.TurnCap, streamed.unread), true
			}
		}
	}
	// A JOB IN ITS PASSES IS JUDGED BY ITS STREAM, which its harness closed before
	// they began ([sandbox.RunHandle.InPasses]): what is read past here counts
	// the passes' requests too, and may be written as it is read.
	turn, turnUnheld := sandbox.RequestCount{Requests: requests, InFlight: inFlight, Undecided: undecided}, unheld
	// A HARNESS COUNTED OFF MORE THAN ITS STREAM ([countedBeside]) is held to its
	// cap by them all; a record that changed while it was read, or that the box
	// refused, counts nothing and is withheld.
	// ITS SPEND IS THE RECORD'S where the record states one ([chargedSpend]).
	doubted := 0
	if countedBeside(r.harness) {
		got, err := r.collectedRecords(ctx, box, sandbox.RequestCount{Requests: requests,
			Main: main, Undecided: undecided}, handle.TurnCap)
		if err != nil {
			return sandbox.Result{}, err
		}
		if got.unread != "" {
			pieces.withheld = append(pieces.withheld, sandbox.Withholding{Piece: sandbox.WithheldRequestRecord,
				Reason: got.unread})
		}
		if got.unmarked > 0 {
			log.InfoContext(ctx, "harness_requests_unmarked", "harness", r.harness.Name(), "requests", got.unmarked,
				"detail", "the run's record does not say whether these requests were agents' steps, so they were "+
					"charged and not counted as steps")
		}
		answered := requests
		if got.spent != nil {
			answered = max(answered, got.spent.requests)
		}
		var charge spendGap
		spent, charge = chargedSpend(spent, requests, got.spent)
		gap, gapWhy = charge.mark(spent, got.unread, gap, gapWhy)
		requests, undecided, doubted = got.count.Requests, got.count.Undecided, got.doubted
		if unheld == "" {
			unheld = got.unheld
		}
		// AND ITS HARNESS'S OWN TOTAL, where it keeps one ([chargedTotal]): none
		// yet of a harness still in its passes, which writes it as it exits.
		if t, ok := r.harness.(usageTotalled); ok && !handle.Finishing {
			total, err := t.usageTotal(ctx, box, paths, got.before)
			if err != nil {
				return sandbox.Result{}, err
			}
			spent, gap, gapWhy = markTotal(spent, answered, total.answered(got.spent), gap, gapWhy)
		}
	}
	// AND ONE WHOSE SESSION STORE DOES ([storeCounted]), asked as its live count
	// asks it.
	if sc, ok := r.harness.(storeCounted); ok {
		held, began, err := sc.storeRequests(ctx, box, paths)
		reason := unreadStore(err)
		switch {
		case errors.Is(err, errGrokUnmarked):
			// THE STEPS ARE UNKNOWN, never 0 and never the requests, so a cap is not
			// held, as for a record unread; a run that ended between its title's
			// answer and its first step reads so too. A run stopped or cut off
			// already failed on its ending, which this adds nothing to.
			stepsUnknown = true
			if handle.TurnCap > 0 && unheld == "" {
				unheld = uncountedCapWhat(handle.TurnCap, grokUnmarkedWhat)
			}
		case err == nil && began:
			// THE STORE COUNTED THE STEPS, so a record the stream could not read
			// leaves the spend short and withheld, never the cap unheld.
			requests, undecided = held.requests, 0
			if recordUnheld {
				unheld = ""
			}
			// A LOG THAT DOES NOT SAY WHOSE IT IS fails no run by itself: the cap is
			// judged by the steps known to be the run's, as the launching node's
			// watch judges it ([storeCount]), and the transcript names the log.
			if held.unplaced > 0 {
				tally = held
				kept := sandbox.Withholding{Piece: sandbox.WithheldRequestRecord, Reason: sandbox.WithheldRefused}
				if !slices.Contains(pieces.withheld, kept) {
					pieces.withheld = append(pieces.withheld, kept)
				}
			}
		case err == nil:
			// NOWHERE TO COUNT FROM: the run recorded no place it began, so the
			// stream's count stands, never none, and no cap is judged by it.
			uncounted = true
			if handle.TurnCap > 0 && unheld == "" {
				unheld = uncountedCap(handle.TurnCap, sandbox.WithheldRefused)
			}
		case reason == "":
			return sandbox.Result{}, err
		default:
			// THE STREAM'S COUNT STANDS, which no cap is judged by.
			uncounted = true
			pieces.withheld = append(pieces.withheld, sandbox.Withholding{Piece: sandbox.WithheldRequestRecord,
				Reason: reason})
			// ITS OWN WORD REPLACES what the stream's unread record said of the cap:
			// both are of the one record, and this names what could not be read.
			if handle.TurnCap > 0 && (unheld == "" || recordUnheld) {
				unheld = uncountedCap(handle.TurnCap, reason)
				var named *uncountedStore
				if errors.As(err, &named) {
					unheld = uncountedCapWhat(handle.TurnCap, named.what)
				}
			}
			if spent == nil && !gap.Gapped() {
				gap, gapWhy = types.SpendUnknown, types.SpendWhyRecordRefused
			}
		}
	}
	// AND ONE WHOSE BOX RECORDS EACH REQUEST AS IT IS SENT ([firingsBeside]),
	// counted as its live count and its hook count it; such a request with no
	// step states no spend, so the spend is judged off the count before it
	// ([silentZero]).
	charged := requests
	if fb, ok := r.harness.(firingsBeside); ok {
		got, reason, err := collectedFirings(ctx, box, fb, sandbox.RequestCount{Requests: requests, Main: main,
			InFlight: inFlight, Undecided: undecided})
		if err != nil {
			return sandbox.Result{}, err
		}
		if reason != "" {
			pieces.withheld = append(pieces.withheld, sandbox.Withholding{Piece: sandbox.WithheldRequestRecord,
				Reason: reason})
			if handle.TurnCap > 0 && unheld == "" {
				unheld = uncountedCap(handle.TurnCap, reason)
			}
		}
		requests, undecided = got.Requests, got.Undecided
	}
	// THE STREAM BEFORE THE RESULT FILE, marking its last whole line where it
	// may stand for the file ([Output.keepsLast]): that line, of the one read
	// checked to be one version of the stream, is all that stands in for it.
	if out.Result != "" {
		raw, refusal, err := pieces.result.whole()
		if err != nil {
			return sandbox.Result{}, err
		}
		if out.lastLineStandsIn(refusal, raw) && last.said() {
			// The result file holds the stream's last line, copied by the
			// wrapper after the harness exits. Where the file is empty (the
			// process group died) or refused, that line is read in its
			// place, so a streamed session is not "no output" and its spend
			// is charged; a refused file is still reported. Only where the
			// stream said something, and only its last WHOLE line of the one
			// read, read again from its open and checked to be the line that
			// read decoded ([streamLast.resultLine]).
			why := "was empty"
			if refusal != "" {
				refused = append(refused, refusal)
				why = "was refused"
			}
			if raw, refusal, err = last.resultLine(pieces.stream); err != nil {
				return sandbox.Result{}, err
			}
			log.WarnContext(ctx, "harness_result_from_stream", "harness", r.harness.Name(),
				"detail", "the result file "+why+", so the event stream's last line, which the "+
					"wrapper copies into it, was read in its place")
		}
		if refusal != "" {
			refused = append(refused, refusal)
		} else {
			parsed := r.harness.Parse(raw)
			if unparsedRefused(parsed) {
				pieces.result.withhold(sandbox.WithheldRefused, "")
			}
			if out.Events {
				parsed.Transcript = result.Transcript
				parsed.TranscriptElidedLines = result.TranscriptElidedLines
				parsed.TranscriptElidedBytes = result.TranscriptElidedBytes
				parsed.Steps, parsed.StepsDropped = result.Steps, result.StepsDropped
				parsed.ModelAnswered = result.ModelAnswered
			}
			result = parsed
			ended = ended || r.endsRun(raw)
		}
	}
	// What the session's newest request carried, off the stream, set once the
	// result is final: set above, it would be dropped wherever the result file
	// replaces the stream's result, as Claude Code's does.
	if out.Events {
		result.LastRequest, result.FirstRequest = r.lastRequest(ctx, request), request.first
		// And the window the run reported, here for the same reason: the
		// collected record states it, and nothing decides by it.
		result.ReportedWindow = window
		result.Limits = limits
		result.SubagentGap = subagents
		result.ShellsStopped, result.ShellsStoppedMore = shells, more
		result.Review = review
	}

	// Which session the run took up, as its script recorded before its harness
	// started ([Paths.SessionRecord]): its id, whether it continued, why it
	// started anew (the box's sentence, bounded where it enters the result,
	// [sandbox.BoundFellBack]), and the harness's release. A refused record is
	// a piece the run did not report.
	recorded, recordRefusal, err := pieces.record.text()
	if err != nil {
		return sandbox.Result{}, err
	}
	if recordRefusal != "" {
		refused = append(refused, recordRefusal)
	}
	rec := parseSessionRecord(recorded)
	// The harness's own session id only where it is one a harness mints
	// ([sandbox.ValidSessionID]), else the record's: what it printed is a box
	// file too, and the id is handed to a later run's script.
	stated := result.SessionID
	if !sandbox.ValidSessionID(result.SessionID) {
		result.SessionID = rec.id
	}
	// A MINTING HARNESS'S SESSION IS THE ONE ITS SCRIPT REPORTED, never one it
	// printed or its record names (minter.go): a refused report is a piece the
	// run did not report, so it collects no session and no capture, and the run
	// fails closed.
	if r.MintsSession() {
		minted, mintErr := r.reportedSession(ctx, box, paths, handle, rec)
		if errors.Is(mintErr, ErrSessionReport) {
			refused, minted = append(refused, mintErr.Error()), ""
		} else if mintErr != nil {
			return sandbox.Result{}, mintErr
		}
		result.SessionID, rec.id = minted, minted
	}
	result = r.saidOnce(ctx, box, result, replies)
	result.Continued, result.HarnessVersion = rec.continued, releaseOf(rec.release)
	result.FellBack = sandbox.BoundFellBack(rec.why)
	if result.FellBack != "" {
		result.FellBackRefusal = r.refusedAs(rec)
	}
	result.SearchSkipped = rec.searchSkipped()
	result.SearchUnremoved = rec.unremoved
	if result.Captured, err = r.captured(ctx, box, paths, rec); err != nil {
		return sandbox.Result{}, fmt.Errorf("executor: reading the session the box packed: %w", err)
	}

	// WHAT THIS RUN SPENT, never its session's: a harness that continued a
	// session can state the session's spend, and charged as it is, every
	// continued run would pay for the jobs before it again ([Runner.ownSpend]).
	result, err = r.ownSpend(pieces.base, result, spent, rec, stated)
	if err != nil {
		return sandbox.Result{}, fmt.Errorf("executor: reading what the run itself spent: %w", err)
	}
	if gap != "" {
		if gap == types.SpendUnknown && result.InputTokens+result.OutputTokens != 0 {
			// The result file stated what a stream not read could not.
			gap = types.SpendCut
		}
		result.SpendGap, result.SpendGapWhy = gap, gapWhy
	}

	// Whether the job was ended on request, as its script recorded
	// ([Paths.JobEnded]): such a run did not finish, whatever it wrote or exited
	// with (a harness may exit 0 on SIGTERM), so it is never a success and its
	// failure says so first. A word this build does not know is no end.
	endedText, refusal, err := pieces.ended.text()
	if err != nil {
		return sandbox.Result{}, err
	}
	if refusal != "" {
		refused = append(refused, refusal)
	}
	if ended := sandbox.JobEnd(strings.TrimSpace(endedText)); ended.Valid() {
		result.JobEnd = ended
	}

	// A REQUEST OUT AS ITS ANSWER IS READ IN FINISHING is one the harness is still
	// making, its passes' own: the collection at OVER says whether it was answered.
	if handle.Finishing {
		lost.unanswered, lost.subagentCut = false, false
	}
	result = neverAnswered(result, noneAnswered, lost)
	result = silentZero(result, spent, charged)
	// A REQUEST LOST AND SENT AGAIN, judged last and of what the run is charged:
	// a record that replaced the stream's figure states none of it either.
	started := recorded != "" || recordRefusal != ""
	result = lostShort(result, lostOn(r.harness.Name(), result, started, lost))
	// A HARNESS'S STORE BEHIND WHAT WAS HEARD speaks only where nothing else says
	// why the run is short: a kill leaves it so too, and names itself.
	if storeBehind && result.SpendGap == "" {
		result = lostShort(result, types.SpendWhyUsageTotalUnread)
	}

	// The transcript is the observability surface of an agent with no
	// telemetry: the parser's from streamed events, else the error stream's
	// end, read only where it is shown, and once for the failure detail too.
	if pieces.stderr.refusal != "" {
		refused = append(refused, pieces.stderr.refusal)
	}
	stderrTail := sync.OnceValues(func() (failureTail, error) {
		return r.readFailureTail(ctx, pieces.stderr, r.failureBound, handle.FailureReadBy)
	})
	if result.Transcript == "" {
		tail, tailErr := stderrTail()
		if tailErr != nil {
			return sandbox.Result{}, tailErr
		}
		result.Transcript = tail.transcript()
	}
	// UNDER WHAT ITS BRIEF TOLD OF A MEET, which no entry of its harness's opened.
	if told != "" {
		opening, elidedLines, elidedBytes := openingOf(told)
		result.Transcript = strings.TrimSpace(opening + "\n" + result.Transcript)
		result.TranscriptElidedLines += elidedLines
		result.TranscriptElidedBytes += elidedBytes
	}
	// AND WHAT THE CLEAR BEFORE ITS LAUNCH COULD NOT TAKE OUT of a harness's
	// home ([homeLeftNotes]), first, as the launch found it.
	if len(handle.HomeLeft) > 0 {
		result.Transcript = strings.TrimSpace(homeLeftNotes(paths, handle.HomeLeft) + result.Transcript)
	}

	code, wrapped, refusal, err := r.exitStatus(ctx, box, pieces, handle)
	if err != nil {
		return sandbox.Result{}, err
	}
	if refusal != "" {
		refused = append(refused, refusal)
	}
	crashed := code != "" && code != "0"
	// WHETHER A REQUEST CUT THE RUN OFF: one that ended only its harness's passes
	// came after its answer.
	cutOff := result.JobEnd != "" && !handle.InPasses

	// A KILL FOR MEMORY DURING THE JOB, as the kernel counted it in the job's
	// memory domain; the run ended at its ceiling where its harness was the
	// process killed (SIGKILL, status 137).
	result, refused, err = memoryKills(pieces.memory, result, refused, code)
	if err != nil {
		return sandbox.Result{}, err
	}
	// A LIMIT ONLY AT THE HARNESS'S OWN API FAILURE ([limitGate]); a status
	// that does not read is no such failure.
	if gate, ok := r.harness.(limitGate); ok {
		if n, convErr := strconv.Atoi(code); convErr != nil || !gate.limitExit(n) {
			result.NoLimitExit = true
		}
	}

	// WHETHER ITS HARNESS EXITED CLEANLY, for the session its script
	// packed after it whatever its status: one killed while the wrapper lived
	// on — a signal, its memory limit — may end mid-record, and so may one
	// whose status the box never recorded ([sandbox.Result.HarnessCutOff]).
	// A request that ended only its passes explains the wrapper's status, so
	// the turn's own is judged.
	result.HarnessCutOff = wrapped != "0"
	if handle.InPasses && result.JobEnd != "" {
		result.HarnessCutOff = code != "0"
	}
	result.ScriptFinished = wrapped != ""
	if handle.Finishing {
		// ITS ANSWER ALONE: the harness runs on, and its script packs the
		// session once it ends, which the collection at OVER reads.
		result.HarnessCutOff, result.ScriptFinished = false, false
	} else {
		// UNREAD IS NO FAILURE of the run, whose answer went out before it.
		passRaw, passErr := readMarker(ctx, box, paths.PassesEnded())
		if passErr == nil {
			result.Passes, passErr = parsePassesEnded(passRaw)
		}
		if passErr != nil {
			result.Passes = &sandbox.PassReport{Unread: passErr.Error()}
		}
	}

	// The findings file is the result carrier of record: the agent is asked to
	// write its report there, and it survives a process group that died before
	// the final message and a tool-only run that parses to no text. So it wins
	// for the text, and its presence means success unless the process crashed
	// or its harness never said how its run ended.
	findingsText, refusal, err := pieces.findings.text()
	if err != nil {
		return sandbox.Result{}, err
	}
	if refusal != "" {
		refused = append(refused, refusal)
	}
	findings := strings.TrimSpace(findingsText)
	// A HARNESS THAT NEVER SAID HOW ITS RUN ENDED did not finish it, whatever
	// it exited with or left behind ([Decoder.Ended]): a launcher an earlier
	// run replaced exits 0 having started nothing. It fails in its decoder's
	// words where they say why, else in [harnessNoResult], and a report it left
	// makes no success.
	if !ended {
		result.Success = false
		if strings.TrimSpace(result.Error) == "" {
			result.Error = harnessNoResult
		}
	}
	// KNOWN NOT TO HAVE STARTED ([sandbox.Result.NotStarted]): its harness exited
	// on a failure of its own, and everything it could have shown a turn or a
	// request in was read and shows neither. Or its own script ended before it
	// asked its harness for anything ([Paths.SessionAsked]), whatever records of
	// the run are then missing. ONE THAT ENDED ON WORDS counts only where its script
	// says that no request was sent ([noneSentMark]), and has no answer ([withoutAnswer]).
	if findings == "" && !result.Success && (strings.TrimSpace(result.Text) == "" || lost.noneSent) && crashed && !killedOutside(code) && !cutOff && !begun &&
		requests+undecided+doubted == 0 && len(refused) == 0 && !stepsUnknown {
		asked, unread, askedErr := readWhole(ctx, box, paths.SessionAsked(), "whether its harness was asked for the session")
		if askedErr != nil {
			return sandbox.Result{}, askedErr
		}
		result.NotStarted = asked == "" && unread == "" || result.SpendGap == "" ||
			slices.Contains(unsaidBeforeTurn, result.SpendGapWhy)
		result.SessionUnasked = result.NotStarted && asked == ""
		if result.NotStarted {
			result = withoutAnswer(result)
		}
	}
	// What the failure says after any piece that could not be read: the
	// harness's own account where the run reported something, and where it
	// produced nothing at all, the exit status, the harness's error and the
	// error stream.
	var said []string
	errStream, unread := "", int64(0)
	switch {
	case findings != "":
		// The report's refs before the message's, by one rule over both
		// ([deliveredRefs]), so neither's named refs are outranked by a pull
		// request the other only mentions.
		result.DeliveredRefs = deliveredRefs(findings, result.Text)
		result.Text = findings
		// A RUN ITS GUARD STOPPED stays failed whatever it reported
		// ([sandbox.Result.Unbridged]).
		if !crashed && ended && !result.Unbridged {
			result.Success = true
			result.Error = ""
		}
		said = append(said, result.Error)
	case !result.Success && strings.TrimSpace(result.Text) == "":
		// Nothing reported or parsed: surface the exit status, the harness's
		// error and the stderr, all three in that order, so the completion is
		// a real failure, not a silent stall, and a stray stderr warning never
		// displaces the harness's error. A run ended on request says its status
		// in saying so (below).
		if crashed && !cutOff {
			said = append(said, "the harness exited with status "+code)
		}
		tail, tailErr := stderrTail()
		if tailErr != nil {
			return sandbox.Result{}, tailErr
		}
		if h, ok := r.harness.(resumeRefuser); ok && rec.continued && result.NotStarted {
			if why, passes := refusedResume(h.resumeRefusals(), result.Error, tail.shown); why != "" {
				result.ResumeRefused, result.ResumeWithheld, result.Error = !passes, passes, why
			}
		}
		if h, ok := r.harness.(modelUnreacher); ok && result.NotStarted {
			result.ModelUnreached = refusedIn(h.unreached(), result.Error) || refusedIn(h.unreached(), tail.shown)
		}
		said = append(said, result.Error, tail.note())
		errStream, unread = strings.TrimSpace(tail.shown), tail.before
	default:
		said = append(said, result.Error)
	}

	// WHAT ITS LAUNCH COULD NOT CHECK OF ITS BOX, or may have lost, logged for
	// whoever runs the node: the run started all the same, and one that succeeds
	// shows its error stream to nobody. After the last read a collection can fail
	// in: one that fails is made again, and would say it twice.
	if rec.unchecked != "" {
		log.WarnContext(ctx, "harness_launch_unchecked", "harness", r.harness.Name(), "release", result.HarnessVersion,
			"detail", sandbox.BoundFellBack(rec.unchecked))
	}

	// A RUN ITS HARNESS ENDED WITHOUT CONNECTING ITS BRIDGE had none of its
	// seat's tools, so what it reported is no result ([bridgeUnconnected]); its
	// failure says so first. Not for a run ended on request or never ended,
	// whose own sentence says more of why nothing was listed.
	unbridged := handle.BridgeUnconnected && ended && !cutOff
	if unbridged {
		result.Success = false
	}
	if len(refused) > 0 {
		// A PIECE THAT COULD NOT BE READ IS A RUN THAT DID NOT FULLY REPORT,
		// so it does not read as a success whatever else it said — and the
		// reason is the first thing its failure says, because it is the one
		// a reader cannot find anywhere else.
		result.Success = false
	}
	// A RUN ENDED ON REQUEST says so before anything else, for the same
	// reason: nothing it wrote says it was stopped.
	var sentences []string
	if cutOff {
		result.Success = false
		sentences = append(sentences, endedSentence(result.JobEnd, code))
	}
	if unbridged && handle.BridgeHolderChanged {
		sentences = append(sentences, bridgeHolderLost)
	} else if unbridged {
		sentences = append(sentences, bridgeUnconnected)
	}
	// A RUN PAST ITS CAP fails next, whatever it reported: decided here, after
	// the report's success above and nowhere else, so no runner can let a
	// defeated cap collect as a success ([capVerdict]). A RUN ITS OWN ENFORCER
	// STOPPED ends on its round cap unless the count says it went past it; the
	// stop itself is kept either way ([sandbox.Result.StoppedAtCap]).
	count := sandbox.RequestCount{Requests: requests, InFlight: inFlight, Undecided: undecided}
	if handle.InPasses {
		count, unheld, doubted = turn, turnUnheld, 0
	}
	count.Straggling = straggling
	result.RoundCapped = result.StoppedAtCap
	// A COUNT THAT COULD NOT TELL THE STEPS judges nothing: the run's cap was
	// not held (unheld, above), and the transcript says the count is unknown.
	judged := handle.TurnCap
	if uncounted {
		judged = 0
	}
	if stepsUnknown && judged > 0 {
		judged = 0
		result.Transcript = strings.TrimSpace(activityline.Words(activityline.TagNote, grokUnmarkedNote) + "\n" +
			result.Transcript)
	}
	if tally.unplaced > 0 && handle.TurnCap > 0 {
		result.Transcript = strings.TrimSpace(activityline.Words(activityline.TagNote, grokUnplacedNote(tally)) + "\n" +
			result.Transcript)
	}
	if verdict, past := capVerdict(judged, count, result.StoppedAtCap); past {
		result.Success, result.TurnCapExceeded = false, verdict.exceeded
		result.RoundCapped = !verdict.exceeded
		sentences = append(sentences, verdict.sentence)
	}
	// AND A CAPPED RUN WHOSE COUNT MAY MISS REQUESTS in lines past the bound
	// ([Decoder.Undecided], or its record's) that could take it past its cap:
	// each such line hides one request at most, so a run within its cap with
	// all of them counted is judged within it. ONE PREDICATE with the
	// launching node's watch, which ends a run as soon as this would fail it
	// ([sandbox.RequestCount]). A COUNTER'S DOUBT is said as its own: requests
	// it was sent but could not count, at most as many as it holds ([keptCount]).
	switch {
	case count.Unjudged(judged) && doubted > 0:
		result.Success = false
		sentences = append(sentences, fmt.Sprintf("the run's turn cap of %d could not be judged: its count of %d "+
			"agent step(s) leaves out up to %d more its counter was sent but could not count", handle.TurnCap,
			count.Requests, doubted))
	case count.Unjudged(judged):
		result.Success = false
		sentences = append(sentences, fmt.Sprintf("the run's turn cap of %d could not be judged: %d line(s) of what "+
			"it was counted off, past the %s a line is read within, may hold an agent's step whose marker neither "+
			"end of the line showed", handle.TurnCap, count.Undecided, humanSize(int64(r.lineBound))))
	}
	// AND A RUN WHOSE CAP'S ENFORCER NEVER RAN, which a report made a success
	// above: a failure its decoder said is already among its sentences.
	if unheld != "" && result.Success {
		result.Success = false
		sentences = append(sentences, unheld)
	}
	sentences = append(append(sentences, refused...), said...)
	var once secretsOnce
	result.Error = failureDetail(sentences, errStream, unread, r.failureBound, once.of)

	result.Text = once.of(result.Text)
	result.Error = redact.Secrets(result.Error)
	// The refs too: a ref is whatever word the report put on its line,
	// and a word from inside the box can be a credential.
	for i, ref := range result.DeliveredRefs {
		result.DeliveredRefs[i] = redact.Secrets(ref)
	}
	// Whole up to the hold, as the report and the failure leave here: the
	// coordinator holds the transcript to the record's bound after redacting
	// it again ([sandbox.MaxRunTextBytes]).
	result.Transcript = redact.Secrets(result.Transcript)
	return result, nil
}

// capJudgment is [capVerdict]'s: which failure a run past its cap collects
// as, and the sentence that says so.
type capJudgment struct {
	exceeded bool
	sentence string
}

// capVerdict is the one verdict on a run whose count shows more model
// requests than the cap its launch handed it ([sandbox.RunHandle.TurnCap]),
// past false for a run within it or with none ([sandbox.RequestCount.Within]).
// THE ENGINE'S CAP over THE ENGINE'S COUNT, off the stream ([Decoder.Requests])
// or the record, store or firings that replace it, never what the box says of
// either: the count bounds a harness whose own enforcer died or ignored its cap,
// never a shell that rewrites what it counts (docs/concepts/code-sandbox.md,
// "What ends a run"). A run past it is NEVER A SUCCESS: past by no more than its
// runner's in-flight requests ([Decoder.InFlight]), with its enforcer's stop in
// its stream (stopped), it collects as stopped at its cap; else as past it
// ([sandbox.RequestCount.Exceeds], the launching node's watch's predicate too).
func capVerdict(turnCap int, count sandbox.RequestCount, stopped bool) (capJudgment, bool) {
	if count.Within(turnCap) {
		return capJudgment{}, false
	}
	if stopped && !count.Exceeds(turnCap) {
		return capJudgment{sentence: fmt.Sprintf("the run was stopped at its turn cap of %d: it took %d agent "+
			"steps, the last already begun as its harness was stopped", turnCap, count.Requests)}, true
	}
	return capJudgment{exceeded: true, sentence: fmt.Sprintf("the turn cap of %d was exceeded: the run took %d "+
		"agent steps", turnCap, count.Requests)}, true
}

// bridgeUnconnected is a run's failure where its harness ended it without ever
// listing the tools of the engine's own server, its bridge (internal/api/mcpbridge,
// connected.go, measured eager on every runner): the likely causes, and where they
// are told apart.
const bridgeUnconnected = "the run's harness never connected its Crewlet bridge (it never listed the " +
	"tools of Crewlet's own MCP server, `crewlet`), so the run had none of its seat's tools and what it " +
	"reported is no result. Likely, a settings file in the box (its home's, the repository's, or a " +
	"system-wide or managed one), a plugin or an extension switched that server off or put one of its own " +
	"under its name; else the bridge did not answer the harness's startup in time. See Code Sandbox, " +
	"\"The tool bridge\", in Crewlet's documentation"

// bridgeHolderLost is bridgeUnconnected for a run collected for another node
// than the one that launched it ([sandbox.RunHandle.BridgeHolderChanged]): the
// node that saw its harness list may be gone with what it saw, so the failure
// says what is known, never that the harness did not connect.
const bridgeHolderLost = "the node that served the run's bridge was lost before it recorded the connection: " +
	"the run's seat moved to another node after its launch, and the run's record holds no word that its " +
	"harness connected its Crewlet bridge (listed the tools of Crewlet's own MCP server, `crewlet`), so " +
	"whether the run had its seat's tools is unknown and what it reported is no result. See Code Sandbox, " +
	"\"The tool bridge\", in Crewlet's documentation"

// harnessNoResult is a run's failure where its harness exited without saying
// how its run ended and its decoder gave no reason of its own.
const harnessNoResult = "the harness exited without reporting how its run ended, so it produced no result"

// endsRun reports whether a result file read apart from the stream says the
// run ended ([Decoder.Ended]), fed whole to a fresh decoder: the file is the
// stream's last line, copied, and read to [sandbox.MaxFileBytes], where a
// stream line past [Runner.lineBound] is skipped unread.
func (r *Runner) endsRun(raw []byte) bool {
	dec := r.harness.Events()
	for line := range bytes.Lines(raw) {
		dec.Line(bytes.TrimRight(line, "\r\n"))
	}
	return dec.Ended()
}

// lastRequest is the measure read, which the collection carries back
// ([sandbox.Result.LastRequest]), saying why where there is none
// (`harness_context_unmeasured`): at warning where the reading failed against
// a stream of a shape this build does not read, since then every job of the
// release goes unmeasured; else at info. A relaunch that continues the copy
// the job's box holds is then held to the figure carried along the copy's
// lineage, or to none (internal/sandbox's measure.go).
func (r *Runner) lastRequest(ctx context.Context, read contextRead) sandbox.RequestMeasure {
	if read.measure.Tokens > 0 {
		return read.measure
	}
	why := read.why
	if why == "" {
		why = "the harness's event stream gives no measure of the session's newest request"
	}
	logAt := log.InfoContext
	if read.failed {
		logAt = log.WarnContext
	}
	logAt(ctx, "harness_context_unmeasured", "harness", r.harness.Name(), "detail", why,
		"outcome", "the job's record keeps the measure carried along its copy's lineage, or none")
	return sandbox.RequestMeasure{}
}

// endedSentence is what a run's failure opens with where its job was ended on
// request ([sandbox.Result.JobEnd]), its harness's exit status code where the
// box recorded one.
func endedSentence(ended sandbox.JobEnd, code string) string {
	const opening = "the run was ended on request before it finished: "
	switch ended {
	case sandbox.JobEndKilled:
		return opening + fmt.Sprintf("its harness did not stop within %s and was killed", sandbox.JobStopGrace)
	case sandbox.JobEndBefore:
		return opening + "before its harness started"
	}
	if code == "" {
		return opening + "its harness was told to stop"
	}
	return opening + "its harness was told to stop and exited " + code
}

// AskEnd asks the job handle names to end ([sandbox.JobEnder]), sending the
// request through the box ([sandbox.Sandbox.EndJob]) to the script whose end
// protocol it recorded ([Paths.JobScript]). A script that recorded no protocol
// this build speaks (an older build's, one not yet at its first line, a record
// not `1 <pid>` with a pid above 1) is asked nothing and answered
// [sandbox.EndUnheard], and a pid the box says is no process of the job
// [sandbox.EndGone]: the read kills such a job instead. The record is parsed,
// never handed on as text.
func (r *Runner) AskEnd(ctx context.Context, box sandbox.Sandbox, handle sandbox.RunHandle) (sandbox.EndAsk, error) {
	box = homeFiles(box)
	paths := PathsFor(box)
	recorded, refusal, err := readWhole(ctx, box, paths.JobScript(), "the end protocol its script recorded")
	if err != nil {
		return "", fmt.Errorf("executor: reading the end protocol the job's script recorded: %w", err)
	}
	script, ok := parseJobScript(recorded)
	if refusal != "" || !ok {
		return sandbox.EndUnheard, nil
	}
	switch err := box.EndJob(ctx, handle.CommandID, script); {
	case err == nil:
		return sandbox.EndAsked, nil
	case errors.Is(err, sandbox.ErrNotJobProcess):
		log.InfoContext(ctx, "harness_end_unheard", "harness", r.harness.Name(), "pid", script,
			"error", err.Error())
		return sandbox.EndGone, nil
	default:
		return "", fmt.Errorf("executor: asking %s's script to end its job: %w", r.harness.Name(), err)
	}
}

var _ sandbox.JobEnder = (*Runner)(nil)

// parseJobScript reads a script's record of its end protocol
// ([Paths.JobScript]): `1 <pid>`, one line, the protocol this build speaks and
// a pid above 1 — false for anything else.
func parseJobScript(recorded string) (int, bool) {
	fields := strings.Fields(recorded)
	if len(fields) != 2 || fields[0] != strconv.Itoa(jobScriptProtocol) {
		return 0, false
	}
	pid, err := strconv.Atoi(fields[1])
	if err != nil || pid < 2 {
		return 0, false
	}
	return pid, true
}

// failureDetail composes a run's failure: the engine's own sentences in order
// (an unreadable piece, the exit status, the harness's error), then as much of
// the error stream's end as bound ([Runner.failureBound]) leaves, with what was
// not shown said by size; unread is how much of the stream's start the read
// left. The whole is held to bound exactly, since the compactor refuses a
// failure past what it reads; only the stream gives way. Measured redacted, as
// it leaves: a marker can outgrow its credential, and a name ending one piece
// with its value opening the next (across the `:\n`) is one match neither
// holds, so the whole is redacted and measured and any excess comes off the
// stream's share, whose room also holds the mark [sandbox.KeepEnd] puts on a
// line too long to keep whole. secrets redacts the sentences joined ([secretsOnce]).
func failureDetail(sentences []string, errStream string, unread int64, bound int, secrets func(string) string) string {
	var parts []string
	for _, s := range sentences {
		if s = strings.TrimSpace(s); s != "" {
			parts = append(parts, s)
		}
	}
	head := secrets(strings.Join(parts, ":\n"))
	if errStream == "" {
		return head
	}
	sep := ""
	if head != "" {
		sep = ":\n"
	}
	// The note's widest form, so the one it gets always fits the room.
	room := bound - len(head) - len(sep) -
		(len(unreadNote(math.MaxInt64, false)) + len("\n")) - len(sandbox.KeepEndMark)
	for {
		kept, at := "", len(errStream)
		if room > 0 {
			kept, at = sandbox.KeepEnd(errStream, room)
		}
		if left := unread + int64(at); left > 0 {
			if kept == "" {
				kept = unreadNote(left, true)
			} else {
				kept = unreadNote(left, false) + "\n" + kept
			}
		}
		out := redact.Secrets(head + sep + kept)
		// Over only by what redaction added at a join, which the stream's
		// share gives back. The room shrinks on every pass, so this ends —
		// at the latest where the stream is given none, and what is left is
		// the engine's own account, which is never cut here.
		if len(out) <= bound || room <= 0 {
			return out
		}
		room -= len(out) - bound
	}
}

// secretsOnce is [redact.Secrets] of each text once a collection: a failed
// result's text is both its report and its harness's error, one string
// ([ClaudeCode.Parse]), and redacted for each it was copied twice.
type secretsOnce struct{ in, out []string }

// of is text redacted, as it was the first time where it was redacted before.
// A string compares to itself in constant time, so a text seen costs nothing.
func (s *secretsOnce) of(text string) string {
	for i, seen := range s.in {
		if seen == text {
			return s.out[i]
		}
	}
	redacted := redact.Secrets(text)
	s.in, s.out = append(s.in, text), append(s.out, redacted)
	return redacted
}

// unreadNote is the line standing where the start of the error stream was
// left out of a failure: none says nothing of it was shown at all.
func unreadNote(unread int64, none bool) string {
	if none {
		return fmt.Sprintf("(the error stream, %s, is not shown: the engine's own account of the "+
			"run fills what a run's record carries of its failure)", humanSize(unread))
	}
	return fmt.Sprintf("(the error stream's first %s are not shown: a run's failure shows the end of "+
		"its redaction, as much of it as a run's record carries beside the engine's own account)",
		humanSize(unread))
}

// decodeStream reads the event stream a collection opened under ctx, whose
// end fails it, no further than the size it was weighed at ([readStream]):
// through a fresh decoder from the first byte, or on from the checkpoint its
// open keeps ([collectionPieces.resumed]). It marks the last line where
// keepLast asks, which [Runner.Collect] reads again from the same open where
// the line stands for the result file. A stream still being written ends its
// transcript where its redaction settled; one cut or written over while read
// is refused, as one the box would not open ([refusedPiecePath]) is, either
// leaving its spend unknown.
func (r *Runner) decodeStream(ctx context.Context, pieces *collectionPieces, keepLast bool) (decodedStream, string,
	error) {
	stream := pieces.stream
	// REFUSED, it is on what the collection gave up, and the transcript has none.
	told, _, err := pieces.told.text()
	if err != nil {
		return decodedStream{}, "", err
	}
	if stream.refusal != "" {
		return decodedStream{subagents: types.SubagentUnknown, request: contextRead{why: "the run's event stream was not read: " +
			stream.refusal}, gap: types.SpendUnknown, gapWhy: types.SpendWhyStreamRefused, told: told}, stream.refusal, nil
	}
	if !keepLast {
		// Kept open where its last line may be read again ([streamLast]),
		// to the collection's own close.
		defer stream.close()
	}
	read := readStream(ctx, stream)
	events, outcome := r.newEventReading(keepLast), "none"
	events.transcript().opens(told)
	switch {
	case pieces.resumed != nil:
		events, outcome = *pieces.resumed.read, "resumed"
		// Nobody watches a collection: what its read writes is kept for
		// the record alone.
		events.transcript().unwatch()
		// THE LAST LINE BEFORE THE CHECKPOINT is all an open from it reads
		// again ([checkpoint.start]).
		if _, err = io.CopyN(io.Discard, read, events.lines.taken-stream.from); err != nil {
			return decodedStream{}, "", fmt.Errorf("executor: reading the event stream: %w", err)
		}
	case pieces.handed:
		outcome = "changed"
	}
	decoded, err := r.decodeLines(read, &events, read.whole)
	if err == nil {
		log.InfoContext(ctx, "executor_collection_resumed", "harness", r.harness.Name(), "outcome", outcome,
			"from", stream.from, "read", read.read, "size", stream.size)
	}
	switch {
	case err != nil:
		return decodedStream{}, "", err
	case read.change == sandbox.FileChanged:
		refusal := stream.withhold(sandbox.WithheldChanged, changedPiece(stream.path, stream.what,
			stream.from+read.read, stream.size))
		return decodedStream{subagents: types.SubagentUnknown, request: contextRead{why: "the run's event stream was not read: " + refusal},
			gap: types.SpendUnknown, gapWhy: types.SpendWhyStreamChanged, told: told}, refusal, nil
	case !read.whole():
		decoded.result.Transcript = strings.TrimSpace(unendedNote() + "\n" + decoded.result.Transcript)
		if !decoded.ended {
			decoded = decoded.unended()
			// ITS ANSWER AND ERROR MAY STILL GROW: a decoder joins them
			// across events (OpenCode's chunks of one message), so a later
			// event could join them and redact them otherwise. Withheld, not
			// shown as it stands; a stream that said how its run ended closed
			// them with that account ([Decoder.Ended]).
			decoded.result.Text, decoded.result.Error = "", unendedError
		}
	}
	return decoded, "", nil
}

// unended is d of a stream that had not said how its run ended: what the run
// spent since was not read either, so its spend is at least what it stated so
// far, or unknown, unless its decoder found a gap of its own.
func (d decodedStream) unended() decodedStream {
	if d.gap != "" {
		return d
	}
	d.gap, d.gapWhy = types.SpendUnknown, types.SpendWhyStreamUnended
	if d.spent != nil {
		d.gap = types.SpendCut
	}
	return d
}

// silentZero is result, charged by a harness that stated no spend of its own
// (spent nil), marked unknown where its stream shows requests and it was
// charged nothing: a usage line that went missing is never read as free.
func silentZero(result sandbox.Result, spent *runSpend, requests int) sandbox.Result {
	if result.SpendGap != "" || spent != nil || requests <= 0 || result.InputTokens+result.OutputTokens != 0 {
		return result
	}
	result.SpendGap = types.SpendUnknown
	result.SpendGapWhy = types.SpendWhyNothingStated
	return result
}

// unendedError is the failure of a run whose event stream was still being
// written, and had not said how the run ended, when its collection read it.
const unendedError = "the run's event stream was still being written when the collection read it, and had " +
	"not said how the run ended, so what it said so far is not shown"

// decodeLines decodes an event stream's lines from stream through events, on
// from where it stands, its unended last line a line only where whole says the
// stream ended; where it did not, its transcript ends where its redaction
// settled. A checkpoint that read the stream to its end already holds its
// account ([eventReading.end]): the open is read on to its end alone, for
// whole to tell what became of the file.
func (r *Runner) decodeLines(stream io.Reader, events *eventReading, whole func() bool) (decodedStream, error) {
	if events.account != nil {
		if _, err := io.Copy(io.Discard, stream); err != nil {
			return decodedStream{}, fmt.Errorf("executor: reading the event stream: %w", err)
		}
		return *events.account, nil
	}
	if err := events.feed(bufio.NewReaderSize(stream, lineChunkBytes), false); err != nil {
		return decodedStream{}, fmt.Errorf("executor: reading the event stream: %w", err)
	}
	if !whole() {
		return events.decodedOf(false), nil
	}
	events.end()
	return *events.account, nil
}

// saidOnce is result with its answer less what its harness started over
// ([replyRecorder]), which the transcript's last line says: its entries were
// shown as the run went, so none is taken back. A record that does not show it
// takes nothing out.
func (r *Runner) saidOnce(ctx context.Context, box sandbox.Sandbox, result sandbox.Result,
	replies askedReplies) sandbox.Result {

	recorder, ok := r.harness.(replyRecorder)
	if !ok || len(replies.parts) < 2 || result.Text == "" {
		return result
	}
	kept, err := recorder.askedAgain(ctx, box, result.SessionID, replies.parts)
	if err != nil {
		log.WarnContext(ctx, "harness_reply_asked_again_unread", "harness", r.harness.Name(), "replies", len(replies.parts),
			"error", err, "detail", "the answer keeps every part of a reply its harness asked for again, so it may "+
				"say some of it twice")
		return result
	}
	if len(kept) == len(replies.parts) {
		return result
	}
	result.Text = strings.TrimSpace(replies.before + strings.Join(kept, ""))
	result.DeliveredRefs = deliveredRefs(result.Text)
	result.Transcript = strings.TrimSpace(result.Transcript + "\n" + replyAgainNote())
	return result
}

// replyAgainNote says that the answer leaves out a reply the transcript shows.
func replyAgainNote() string {
	return activityline.Words(activityline.TagNote, "the model's reply was cut short, at its length limit or by a "+
		"broken stream, and asked for again: the answer holds the later reply, not the one before it")
}

// checkpoint is a live reading's event stream as its collection goes on from
// it ([sandbox.RunHandle.Reading]): its decoding, and the file it read as the
// reading's last open found it.
type checkpoint struct {
	read *eventReading
	id   sandbox.FileIdentity
}

// checkpointOf is the checkpoint reading holds for r's collection, nil where
// it holds none r can go on from: another runner's reading, one with no
// version of the stream begun, or one decoded otherwise (another harness, line
// bound or last-line marking).
func (r *Runner) checkpointOf(reading sandbox.LiveReading, keepLast bool) *checkpoint {
	f, ok := reading.(*follower)
	if !ok || f.runner.harness.Name() != r.harness.Name() || !f.events.began || f.events.id.Absent {
		return nil
	}
	read := &f.events.decoded
	if read.bound != r.lineBound || (read.last != nil) != keepLast {
		return nil
	}
	return &checkpoint{read: read, id: f.events.id}
}

// start is where a collection's open goes on from: the checkpoint's place, or
// the stream's last line where it was marked before it, so the open reads it
// again ([streamLast.resultLine]) for at most a line's bound.
func (c *checkpoint) start() int64 {
	at := c.read.lines.taken
	if l := c.read.last; l != nil && l.n > 0 && l.off < at {
		at = l.off
	}
	return at
}

// fits reports whether an open of size bytes the body reads is of the file the
// checkpoint read, not cut or written over since its last open, and holds what
// it read: all of it, and no more, where it read the stream to its end.
func (c *checkpoint) fits(body io.Reader, size int64) bool {
	id, named := sandbox.IdentityOf(body)
	at := c.read.lines.taken
	return named && c.id.SameFile(id) && c.id.Change(id) != sandbox.FileChanged && at <= size &&
		(c.read.account == nil || at == size)
}

// decodedStream is what a run's event stream said: the result as its decoder
// read it, the stream's last line, the run's own spend where the stream stated
// it ([runSpender]), nil where it stated none, and what the session's newest
// request carried where the stream read one ([contextReader]).
type decodedStream struct {
	result  sandbox.Result
	last    streamLast
	spent   *runSpend
	request contextRead
	// window is the context window the run reported ([windowReporter]).
	window int64
	// limits is the run's last limit report line ([limitReporter]).
	limits string
	// ended is whether the stream said how the run ended ([Decoder.Ended]), and
	// begun whether its harness's turn began, or may have ([turnWatch]).
	ended, begun bool
	// requests is the model requests the stream shows ([Decoder.Requests]), and
	// main its main agent's, where it tells them apart ([mainRequester]).
	requests, main int
	// unheld is why what holds the run to its cap never ran
	// ([enforcerReporter]), "" where it ran.
	unheld string
	// straggling is the stream's ([straggler]).
	straggling int
	// inFlight is the requests the runner's enforcer cannot stop
	// ([Decoder.InFlight]); undecided the skipped lines that may hold a
	// request the count could not read ([Decoder.Undecided]).
	inFlight, undecided int
	// gap and gapWhy are how the spend read off the stream falls short
	// ([spendGapper], [Runner.decodeStream]).
	gap    types.SpendGap
	gapWhy types.SpendGapWhy
	// subagents is how the run's answer falls short of its sub-agents' work
	// ([subagentGapper]), unknown where the stream was not read.
	subagents types.SubagentGap
	// shells and shellsMore are the background shells the run's end stopped, as
	// its result names them ([shellsStopper]).
	shells     []string
	shellsMore int
	// review is what its harness's own review made of the run's steps ([reviewTeller]).
	review sandbox.Review
	// unread is why the run's records were not read whole, as its script said or
	// left unsaid ([recordMarks]), "" where they were: its requests and spend are
	// lower bounds.
	unread sandbox.WithheldReason
	// lost is what the run said of the requests its harness lost ([lostSignsOf]).
	lost lostSigns
	// noneAnswered is whether it said that none of its requests was answered
	// ([noneAnswerer]).
	noneAnswered bool
	// told is what its transcript was to open with, where its harness gave it no entry
	// to open before ([transcriptLines.opens]).
	told string
	// unheard is the responses only the harness's own store held, and
	// unheardSpent what they spent ([unheardSpender]).
	// storeBehind says the store could not be held against the stream.
	unheard      int
	unheardSpent runSpend
	storeBehind  bool
	// replies is what the answer is joined of ([repliesAsked]).
	replies askedReplies
}

// streamLast is where an event stream's last line, as `tail -n 1` would copy
// it into a result file, stood in the collection's one read of the stream: its
// offset and length and a keyed hash of its bytes, or the size of one too long
// to read and the bound it was past. The line itself is not held: a stand-in
// reads it again from the same open ([streamLast.resultLine]).
type streamLast struct {
	lineAt
	seed  maphash.Seed
	bound int
	// end is the line the run ended on ([streamLast.settle]).
	end lineAt
}

// lineAt is where a line stood, with its bytes' hash or the size of one too long to read.
type lineAt struct {
	off, n  int64
	sum     uint64
	skipped int64
}

// endPasser is a decoder whose stream may go on past the line its run ended on: whether
// the newest line is such an end, or ends what came after one ([streamLast]). OPTIONAL.
type endPasser interface{ atEnd() (ended, passed bool) }

// settle keeps the last line as the one the run ended on, or has that one back in place
// of a last line of what the stream went on to.
func (l *streamLast) settle(ended, passed bool) {
	switch {
	case ended:
		l.end = l.lineAt
	case passed:
		l.lineAt = l.end
	}
}

// mark makes line, from off in the stream, the last line.
func (l *streamLast) mark(off int64, line []byte) {
	l.off, l.n, l.sum, l.skipped = off, int64(len(line)), maphash.Bytes(l.seed, line), 0
}

// skip makes a line of n bytes past bound the last line.
func (l *streamLast) skip(n int64, bound int) { l.n, l.skipped, l.bound = 0, n, bound }

// said reports whether the stream ended on anything at all: a line, or one
// too long to read.
func (l streamLast) said() bool { return l.n > 0 || l.skipped > 0 }

// keepsLast reports whether a collection marks the event stream's last whole
// line as it decodes it, for where it stands in for the result file
// ([Output.lastLineStandsIn]): a result file of its own beside a stream the
// wrapper copied the line from. Read again from the same open, at most a
// line's bound, and counted in the collection's weight
// ([collectionPieces.weight]), never by path, which could read another job's
// file.
func (o Output) keepsLast() bool { return o.Events && o.Result != "" && o.Result != o.Stdout }

// lastLineStandsIn reports whether the stream's last line is read in place of
// the result file ([Runner.Collect]): the file, read as raw or refused, is
// empty or refused, and is a file of its own beside a stream the wrapper copied
// the line from.
func (o Output) lastLineStandsIn(refusal string, raw []byte) bool {
	return o.keepsLast() && (refusal != "" || len(bytes.TrimSpace(raw)) == 0)
}

// resultLine is the stream's last line read in place of the result file, again
// from stream's open ([sandbox.ReadAgain]): the line, or a refusal where it was
// past what one line of a stream may hold, as the copy itself would have been
// past what a result file is read to, or where it is not the line the one read
// decoded. It is only that line where its bytes hash as they did and the file
// is the version the read read, or that version appended to: an open that
// cannot read again stands nothing in.
func (l streamLast) resultLine(stream *piece) ([]byte, string, error) {
	if l.skipped > 0 {
		return nil, fmt.Sprintf("the result its harness printed (the last line of %s, read in place of "+
			"the result file) is %s, past the %s one line of a run's output may hold, "+
			"so it was not read", stream.path, humanSize(l.skipped), humanSize(int64(l.bound))), nil
	}
	line := make([]byte, l.n)
	n, err := sandbox.ReadAgain(stream.body, line, l.off-stream.from)
	switch {
	case errors.Is(err, sandbox.ErrCannotReadAgain):
		return nil, stream.withhold(sandbox.WithheldChanged, fmt.Sprintf("the last line of %s, read in "+
			"place of the result file, could not be read again from the collection's read of it, so it "+
			"was not read", stream.path)), nil
	case int64(n) < l.n:
		// Short of what the one read read: the file was cut since.
		return nil, stream.withhold(sandbox.WithheldChanged, lineChanged(stream.path)), nil
	case err != nil && !errors.Is(err, io.EOF):
		return nil, "", fmt.Errorf("executor: reading the event stream's last line again: %w", err)
	}
	change, err := sandbox.ChangeOf(stream.body)
	if err != nil {
		return nil, "", fmt.Errorf("executor: telling whether the event stream changed since it was read: %w", err)
	}
	// AN APPEND IS NO CHANGE TO THE LINE only where its bytes are the ones
	// read: a stream grown past its open tells nothing of a write within it.
	if change == sandbox.FileChanged || maphash.Bytes(l.seed, line) != l.sum {
		return nil, stream.withhold(sandbox.WithheldChanged, lineChanged(stream.path)), nil
	}
	return line, "", nil
}

// lineChanged describes an event stream's last line that is no longer the one
// its collection's read decoded when read again in place of the result file.
func lineChanged(path string) string {
	return fmt.Sprintf("the last line of %s, read again in place of the result file, was not the line "+
		"the collection had read (the stream was cut or written over since), so it was not read", path)
}

// readWhole reads a file meant to be read whole, answering a file past
// [sandbox.MaxFileBytes], or a path the box refused ([refusedPiecePath]), with a
// REFUSAL — a sentence saying what it was — rather than an error, so the piece
// degrades and the collection does not.
func readWhole(ctx context.Context, box sandbox.Sandbox, path, what string) (string, string, error) {
	raw, refusal, err := readWholeBytes(ctx, box, path, what)
	return string(raw), refusal, err
}

// readWholeBytes is [readWhole] as the box read it, for a reader that decodes
// the bytes ([Harness.Parse]) rather than holding them as text beside a copy.
func readWholeBytes(ctx context.Context, box sandbox.Sandbox, path, what string) ([]byte, string, error) {
	raw, err := box.ReadFile(ctx, path)
	if refusal, _ := refusedPiecePath(err, path, what); refusal != "" {
		return nil, refusal, nil
	}
	var tooLarge *sandbox.FileTooLargeError
	switch {
	case errors.As(err, &tooLarge):
		return nil, refusedPiece(ctx, box, path, what, tooLarge.Limit), nil
	case err != nil:
		return nil, "", err
	}
	return raw, "", nil
}

// refusedPiecePath describes a piece whose path the box refused, and why: it
// is not a regular file ([sandbox.ErrNotRegularFile]), or the box would not
// follow it ([sandbox.PathRefusedError]). "" for any other answer.
//
// A refusal rather than an error, because what the path names is the box's
// doing and a retry reads it again: an error would retry the collection until
// the run settled as lost, uncharged and unrecorded, over a pipe the agent
// made where its report goes.
func refusedPiecePath(err error, path, what string) (string, sandbox.WithheldReason) {
	var notRegular *sandbox.NotRegularFileError
	var refused *sandbox.PathRefusedError
	switch {
	case errors.As(err, &notRegular):
		return fmt.Sprintf("%s (%s) %s", what, refusedAt(path, notRegular.Path), notRegular.Reason()),
			sandbox.WithheldNotRegular
	case errors.As(err, &refused):
		return fmt.Sprintf("%s (%s) %s", what, refusedAt(path, refused.Path), refused.Reason()),
			sandbox.WithheldUnreachable
	}
	return "", ""
}

// refusedAt is path as its refusal names it: through a link out of the home
// the refusal is the target's, its Path the target, so both are named, the
// path asked first, never the target alone.
func refusedAt(path, target string) string {
	if path == "" || target == "" || target == path {
		return path
	}
	return path + ", a link to " + target
}

// refusedRecord is why a count's or a total's read failed where the box
// answered and no retry would read it: [refusedPiecePath]'s refusals, and a
// file past the box's whole-read cap. "" for a box that did not answer.
func refusedRecord(err error) sandbox.WithheldReason {
	if errors.Is(err, sandbox.ErrFileTooLarge) {
		return sandbox.WithheldTooLarge
	}
	_, reason := refusedPiecePath(err, "", "")
	return reason
}

// refusedPiece describes a file the engine would not read whole, by its size
// and the cap the box refused it at — [sandbox.MaxFileBytes] on every box the
// engine builds, read off the refusal rather than restated here.
func refusedPiece(ctx context.Context, box sandbox.Sandbox, path, what string, limit int) string {
	size := "past " + humanSize(int64(limit))
	if end, err := box.ReadTail(ctx, path, 0); err == nil && end.Size > 0 {
		size = humanSize(end.Size)
	}
	return fmt.Sprintf("%s (%s) is %s, past the %s the engine reads back from a box whole, "+
		"so it was not read", what, path, size, humanSize(int64(limit)))
}

// memoryKills is result with the kills the kernel made for memory in the job's
// domain while its harness ran, read off the script's two records of it.
func memoryKills(records [2]*piece, result sandbox.Result, refused []string,
	code string) (sandbox.Result, []string, error) {

	var read [2]sandbox.MemoryDomain
	for i, record := range records {
		text, refusal, err := record.text()
		if err != nil {
			return sandbox.Result{}, nil, err
		}
		if refusal != "" {
			refused = append(refused, refusal)
		}
		read[i] = sandbox.ParseMemoryDomain(text)
	}
	if killed, ok := sandbox.KilledBetween(read[0], read[1]); ok && killed > 0 {
		result.MemoryKills, result.MemoryBytes = killed, read[1].Ceiling()
		result.OutOfMemory = code == harnessKilled
	}
	return result, refused, nil
}

// harnessKilled is the status a shell gives a child SIGKILL ended: 128 + 9.
const harnessKilled = "137"
