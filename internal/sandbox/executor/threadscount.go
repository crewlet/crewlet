package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A HARNESS THAT KEEPS A RECORD FOR EACH OF ITS AGENTS (Muse Code's
// session.jsonl, Kimi Code's wire.jsonl, Claude Code's transcripts) is counted
// off all of them: the main agent's, named in [Paths.CountRecord], and each
// sub-agent's, named as the run starts it ([threadRecords]). Its cap holds each
// agent apart, so only their sum says what the run asked its model.

// threadRecords is where a harness keeps its sub-agents' records, and how they
// are counted.
type threadRecords struct {
	// names is the file the script names them in, each on a line of its own,
	// `<lines before the launch> <path>`.
	names func(Paths) string
	// holds reports whether path is a sub-agent's record where the harness
	// keeps them: beside the main agent's, root, or anywhere it keeps one for a
	// count that reads no root (""). The run can write the names too.
	holds func(paths Paths, root, path string) bool
	// record is one of them as a record, counted as the main agent's is.
	record recordCounted
}

// threadRecordsCount is the count off a run's agents' records: live, as they
// grow, and, for a harness whose collection reads them too
// ([childrenBesideStream]), whole.
type threadRecordsCount struct {
	// root is the main agent's record, nil for a harness whose stream counts
	// that agent; as is how each sub-agent's is read.
	root    *recordCount
	as      recordCount
	of      threadRecords
	spawned spawnedRecords
	most    sandbox.RequestCount
}

// threadRecordsOf is the count off root, the main agent's record, and its
// sub-agents' as of.
func threadRecordsOf(root *recordCount, of threadRecords) *threadRecordsCount {
	return &threadRecordsCount{root: root, of: of,
		as: recordCount{bound: root.bound, readBytes: root.readBytes, inFlight: root.inFlight}}
}

// Read implements [boxCount]: a record that could not be read fails the read,
// the others' count still standing.
func (c *threadRecordsCount) Read(ctx context.Context, box sandbox.Sandbox) (sandbox.RequestCount, error) {
	box = homeFiles(box)
	return c.read(ctx, box, false)
}

// read is [threadRecordsCount.Read]; with end the job is over, and each record
// is read as one version ([recordCount.oneVersion]).
func (c *threadRecordsCount) read(ctx context.Context, box sandbox.Sandbox, end bool) (sandbox.RequestCount, error) {
	records := []*recordCount{}
	if c.root != nil {
		records = append(records, c.root)
	}
	err := c.spawned.read(ctx, box, end, c.root, func() error {
		if c.root != nil && c.root.path == "" {
			return nil
		}
		under := ""
		if c.root != nil {
			under = c.root.path
		}
		return c.name(ctx, box, under, end)
	})
	requests, undecided := 0, c.spawned.past
	for _, r := range append(records, c.spawned.records...) {
		requests += r.most.Requests
		undecided += r.most.Undecided
	}
	c.most = sandbox.RequestCount{Requests: max(c.most.Requests, requests), InFlight: c.as.inFlight,
		Undecided: max(c.most.Undecided, undecided)}
	return c.spawned.unread(c.most), err
}

// name starts a count of each sub-agent's record the script newly named, held
// to its place: [spawnedRecordsMost] of them live, every one at the collection.
func (c *threadRecordsCount) name(ctx context.Context, box sandbox.Sandbox, root string, end bool) error {
	paths := PathsFor(box)
	raw, err := box.ReadFile(ctx, c.of.names(paths))
	if err != nil {
		return fmt.Errorf("executor: reading the names of the run's sub-agents' records: %w", err)
	}
	c.spawned.past = 0
	for line := range strings.SplitSeq(string(raw), "\n") {
		before, named, ok := strings.Cut(line, " ")
		skip := lineCount(before)
		if !ok || skip < 0 || !c.of.holds(paths, root, named) || c.spawned.followed(named) {
			continue
		}
		if !c.spawned.follow(&recordCount{harness: c.of.record, path: named, skip: skip, bound: c.as.bound,
			readBytes: c.as.readBytes, inFlight: c.as.inFlight}, end) {
			c.spawned.past++
		}
	}
	return nil
}

// partsUnder is p's parts below the directory under, false where it is not
// below it or a part climbs, stays or names nothing, so it would clean to
// another path.
func partsUnder(under, p string) ([]string, bool) {
	rest, ok := strings.CutPrefix(p, under+"/")
	if !ok {
		return nil, false
	}
	parts := strings.Split(rest, "/")
	if slices.ContainsFunc(parts, func(part string) bool { return part == "" || part == "." || part == ".." }) {
		return nil, false
	}
	return parts, true
}

// threadsBesideStream is a [threadsCounted] harness whose stream shows its main
// agent's steps as they are made too, each a request its record shows as well,
// beside requests no step holds ([besideThreads]), so a record the script could
// not name costs nothing the stream shows.
type threadsBesideStream interface {
	threadsCounted
	// besideStream is the run's count, as its collection counts it, off the
	// main agent's steps its stream showed and its record began, and every
	// other request the records show.
	besideStream(streamed, recorded, beside int) int
}

// stepTally is a [recordTally] that tells its agent's steps among its requests.
type stepTally interface{ steps() int }

// besideThreads is the live count of a [threadsBesideStream] harness's run: root
// is the main agent's record's count, and threads every agent's.
type besideThreads struct {
	of      threadsBesideStream
	root    *recordCount
	threads boxCount
}

// Sources implements [sandbox.Counter].
func (besideThreads) Sources() (streamed, boxed bool) { return true, true }

// Read implements [sandbox.Counter]: the stream's main-agent steps
// ([sandbox.RequestCount.Main]) beside every agent's records.
func (b besideThreads) Read(ctx context.Context, box sandbox.Sandbox, stream sandbox.RequestCount) (sandbox.RequestCount, error) {
	box = homeFiles(box)
	threads, err := b.threads.Read(ctx, box)
	steps := b.root.steps()
	threads.Requests = b.of.besideStream(stream.Main, steps, threads.Requests-steps)
	return reachOf(stream, threads), err
}

// mainRequester is a decoder that tells its main agent's requests from its
// sub-agents' ([childrenBesideStream], [agentsRecorded]).
type mainRequester interface{ mainRequests() int }

// mainRequests is the main agent's own requests dec shows, 0 where it does not
// tell them apart ([sandbox.RequestCount.Main]).
func mainRequests(dec Decoder) int {
	if m, ok := dec.(mainRequester); ok {
		return m.mainRequests()
	}
	return 0
}

// childrenBesideStream is a harness whose stream shows every request of its main
// agent and not every one of its sub-agents', whose records show them all: its
// count, live and at its collection alike, is the stream's of the main agent
// ([sandbox.RequestCount.Main]) and the records' of the rest, or the stream's
// whole where that is larger.
type childrenBesideStream interface {
	childRecords() threadRecords
}

// childCounter is the live count of a [childrenBesideStream] harness's run.
type childCounter struct{ children *threadRecordsCount }

// childCounter is one count of the job off h's sub-agents' records, reading at
// most readBytes of each at a time.
func (r *Runner) childCounter(h childrenBesideStream, readBytes int64) childCounter {
	return childCounter{&threadRecordsCount{of: h.childRecords(), as: recordCount{bound: r.lineBound,
		readBytes: readBytes, inFlight: r.harness.Events().InFlight()}}}
}

// Sources implements [sandbox.Counter].
func (childCounter) Sources() (streamed, boxed bool) { return true, true }

// Read implements [sandbox.Counter]: a record that could not be read fails the
// read, the others' count still standing.
func (c childCounter) Read(ctx context.Context, box sandbox.Sandbox, stream sandbox.RequestCount) (sandbox.RequestCount, error) {
	box = homeFiles(box)
	return c.read(ctx, box, stream, false)
}

func (c childCounter) read(ctx context.Context, box sandbox.Sandbox, stream sandbox.RequestCount, end bool) (sandbox.RequestCount, error) {
	children, err := c.children.read(ctx, box, end)
	return besideMain(stream, children), err
}

// besideMain is a run's count off its stream and children, its sub-agents'
// apart: the stream's of the main agent and theirs, or the stream's whole where
// that is larger.
func besideMain(stream, children sandbox.RequestCount) sandbox.RequestCount {
	return reachOf(stream, sandbox.RequestCount{Requests: stream.Main + children.Requests, InFlight: stream.InFlight,
		Undecided: stream.Undecided + children.Undecided, Unread: stream.Unread + children.Unread,
		Unjudgeable: stream.Unjudgeable || children.Unjudgeable})
}

// agentsBeside is the live count of an [agentsRecorded] harness's run.
type agentsBeside struct{ record *recordCount }

// Sources implements [sandbox.Counter].
func (agentsBeside) Sources() (streamed, boxed bool) { return true, true }

// Read implements [sandbox.Counter]: a record that could not be read fails the
// read, the stream's count still standing.
func (c agentsBeside) Read(ctx context.Context, box sandbox.Sandbox, stream sandbox.RequestCount) (sandbox.RequestCount, error) {
	box = homeFiles(box)
	recorded, err := c.record.Read(ctx, box)
	return agentsCount(stream, recorded), err
}

// agentsCount is an [agentsRecorded] harness's count off its stream and what
// its record shows. A LINE THE RECORD LEFT UNREAD ENDS NO RUN: the stream shows
// the main agent's steps, so the line hides one step of a sub-agent's at most,
// and is likelier a side call or no request at all.
func agentsCount(stream, recorded sandbox.RequestCount) sandbox.RequestCount {
	return besideMain(stream, sandbox.RequestCount{Requests: recorded.Requests})
}

// threadsNamed defines the script's `crthreads`, which names every agent's
// record for the count: of the paths list prints, the one the shell pattern
// root matches in [Paths.CountRecord], once ("" for none), and every other in
// names, each with the lines it held as the run began off the file lines
// (`<lines> <path>`, one not listed holding none). Nothing is named where lines
// was not written: an earlier run's requests are never counted as this one's. A
// NAMING THAT WAS NOT WHOLE FAILS and leaves names as it stood, for the next to
// write: the count takes a record's lines once, as it is first named.
// INTO A FILE OF ITS OWN, any there unlinked: what a watcher killed past its
// grace left running writes on into that.
func threadsNamed(paths Paths, list, root, lines, names string) string {
	q := shellword.Quote
	pointer, lines, names := q(paths.CountRecord()), q(lines), q(names)
	name := `printf '%s %s\n' "${n:-0}" "$f" || break`
	if root != "" {
		name = `case "$f" in ` + root + `) [ -s ` + pointer + ` ] || { printf '%s\n%s\n' "$f" "${n:-0}" > ` + pointer +
			`.next && mv -f ` + pointer + `.next ` + pointer + `; } ;; *) ` + name + ` ;; esac`
	}
	return `crthreads() { crplain ` + lines + ` || return; rm -f ` + names + `.next; ` +
		eachWithLines(list, lines, `crplain "$f" || continue; `+name, "false") + ` > ` + names + `.next && mv -f ` + names + `.next ` + names + `; }
`
}

// eachWithLines is the shell that runs do for every path list prints, sorted,
// as f, with n the lines the file lines holds for it (`<lines> <path>`), "" for
// none. IN ONE PASS over both, sorted together as `<path>/<lines>` and
// `<path>/L`, a path's lines just before it: a watcher names a run's agents each
// second, and a session keeps those of all its runs. WHERE IT WAS NOT WHOLE it
// runs fail, and its status is fail's: a `!`, sorted ahead of every path, stops
// it where lines was not read, before a path is taken for one that held none,
// and only a `~`, sorted past them all, says every path was reached.
func eachWithLines(list, lines, do, fail string) string {
	return `{ { LC_ALL=C sed -n 's|^ *\([0-9][0-9]*\) \(.*\)$|\2/\1|p' ` + lines + ` || echo '!'; ` +
		`{ ` + list + `; } | LC_ALL=C sed 's|$|/L|' && echo '~'; } | LC_ALL=C sort | ` +
		`{ a= b= e=; while IFS= read -r f; do case $f in '!') break;; '~') e=1; continue;; esac; ` +
		`n=${f##*/}; f=${f%/*}; [ "$n" = L ] || { a=$n b=$f; continue; }; ` +
		`n=; [ "$f" != "$b" ] || n=$a; ` + do + `; done; [ -n "$e" ] || ` + fail + `; }; }`
}

// threadsWatch is the two parts of a run's script around its harness that keep
// `crthreads` ([threadsNamed]) named for the live count: a [watcher] started
// before the launch, every [spawnedRecordsPoll] seconds, and its stop.
func threadsWatch() (start, stop string) {
	return watcher("ctp", `while ! gone $$; do crthreads; `+watcherPoll+`; done`)
}

// KIMI CODE.

// kimiStepNeedle is what a wire.jsonl line that begins a step holds, one model
// request each, written as the request is made: 2.7.2 wrote as many as the
// stand-in was asked in fifteen runs, main agent and sub-agents alike, the one
// an end cut off included. A string's own quotes are escaped, so no tool's
// output or message holds it.
const (
	kimiLoopPrefix = `{"type":"context.append_loop_event"`
	kimiStepNeedle = `"event":{"type":"step.begin"`
)

// kimiRequest reports whether a wire.jsonl line is one of its agent's model
// requests: a step's beginning ([kimiStepNeedle]), or the usage of a
// compaction's, which no step holds (`usageScope: session`).
func kimiRequest(line []byte) bool {
	if bytes.HasPrefix(line, []byte(kimiLoopPrefix)) {
		return bytes.Contains(line, []byte(kimiStepNeedle))
	}
	var u struct {
		Type  string `json:"type"`
		Scope string `json:"usageScope"`
	}
	return bytes.HasPrefix(line, []byte(`{"type":"usage.record"`)) && json.Unmarshal(line, &u) == nil && u.Scope == "session"
}

// kimiStepBegun reports whether a wire.jsonl line begins one of its agent's
// steps, the [kimiRequest] that is a step: never a compaction's usage, which
// is spend.
func kimiStepBegun(line []byte) bool {
	return bytes.HasPrefix(line, []byte(kimiLoopPrefix)) && bytes.Contains(line, []byte(kimiStepNeedle))
}

// kimiMain is the main agent's id, the directory its record is in.
const kimiMain = "main"

// liveRecord implements [recordCounted]: the main agent's wire.jsonl, and its
// lines as the run began ([kimiThreads]).
func (Kimi) liveRecord(ctx context.Context, box sandbox.Sandbox, paths Paths) (string, int, bool, error) {
	return recordPlace{root: paths.KimiSessions(), depth: 4,
		name: regexp.MustCompile(`^wire\.jsonl$`)}.named(ctx, box, paths)
}

// recordTally implements [recordCounted].
func (Kimi) recordTally(context.Context, sandbox.Sandbox, Paths) (recordTally, error) {
	return &kimiWireCount{}, nil
}

// threadsCount implements [threadsCounted].
func (Kimi) threadsCount(root *recordCount) boxCount {
	return threadRecordsOf(root, threadRecords{names: Paths.KimiAgentRecords, holds: kimiAgentPlace, record: Kimi{}})
}

// besideStream implements [threadsBesideStream]: [kimiRequests].
func (Kimi) besideStream(streamed, recorded, beside int) int {
	return kimiRequests(streamed, recorded, beside)
}

// kimiAgentPlace reports whether p is a sub-agent's record of the session whose
// main agent's is root: `agents/<id>/wire.jsonl` beside it.
func kimiAgentPlace(_ Paths, root, p string) bool {
	agents, ok := strings.CutSuffix(root, "/"+kimiMain+"/wire.jsonl")
	if !ok {
		return false
	}
	parts, ok := partsUnder(agents, p)
	return ok && len(parts) == 2 && parts[0] != kimiMain && parts[1] == "wire.jsonl"
}

// kimiWireCount counts one agent's wire.jsonl as the collection counts the
// lines the script appends of it ([kimiRequest]): its steps ([stepTally]),
// never a compaction's usage, which is spend. A STEP OF A TURN THE DRIVER MAY REFUSE
// ([kimiTurnRefused]) COUNTS ONLY ONCE THE TURN IS SEEN TO GO ON: the watch keeps the
// most it ever counted and reads the record after the stream, so one cancelled in its
// request, counted for a moment, would end a run that had answered as past its cap.
type kimiWireCount struct {
	stepped int
	// unsure is whether the newest turn, each opened by its prompt's line, may be
	// refused, and held whether its newest step waits to be counted.
	unsure, held bool
}

func (k *kimiWireCount) Line(line []byte) { k.read(line, line) }

// Skipped judges a line too long to decode by its opening, where the wire names its
// type and an event's, and a turn's prompt by its end, past the text it was given.
func (k *kimiWireCount) Skipped(line LongLine) { k.read(line.Head, line.Tail) }

// read takes a line by its opening and its end.
func (k *kimiWireCount) read(head, tail []byte) {
	switch {
	case kimiStepBegun(head):
		if k.held || !k.unsure {
			k.stepped++
		}
		k.held = k.unsure
	case bytes.HasPrefix(head, []byte(`{"type":"turn.prompt"`)):
		k.unsure = slices.ContainsFunc(kimiRefusable, func(opener string) bool { return bytes.Contains(tail, []byte(opener)) })
	case bytes.HasPrefix(head, []byte(`{"type":"usage.record"`)) && bytes.Contains(tail, []byte(`"usageScope":"turn"`)):
		k.settle(true)
	case bytes.HasPrefix(head, []byte(`{"type":"turn.ended"`)):
		k.settle(!bytes.Contains(head, []byte(`"reason":"cancelled"`)))
	}
}

// settle ends the wait of the newest step's count: it counts, or its turn was cut in
// its request.
func (k *kimiWireCount) settle(counts bool) {
	if k.held && counts {
		k.stepped++
	}
	k.held = false
}

// kimiRefusable is what the line of a turn's prompt holds where the driver may refuse
// the turn (kimi_driver.js, opened): Kimi's own on a task's end or a cron job's fire,
// the engine's note and a checkout's hand. A string's own quotes are escaped, so no
// prompt's text holds one.
var kimiRefusable = []string{`"origin":{"kind":"task"`, `"origin":{"kind":"cron_job"`,
	`"promptId":"crewlet-hold-`, `"promptId":"crewlet-checkouts-`}

func (k *kimiWireCount) requests() int  { return k.stepped }
func (k *kimiWireCount) undecided() int { return 0 }
func (k *kimiWireCount) steps() int     { return k.stepped }

// kimiThreads is the part of a run's script that defines what its watcher names
// every agent's record by ([threadsNamed]): those of the run's session, once
// its driver reported it ([kimiSessionOf]), past the lines each held as the run
// began ([kimiLinesBefore]).
func kimiThreads(paths Paths) string {
	return threadsNamed(paths, strings.TrimSuffix(kimiSessionOf(paths), "\n")+`
[ -z "$s" ] || printf '%s\n' `+shellword.Quote(paths.KimiSessions())+`/*/"$s"/agents/*/wire.jsonl`,
		"*/agents/"+kimiMain+"/wire.jsonl", paths.KimiLinesBefore(), paths.KimiAgentRecords())
}

// CLAUDE CODE.

// claudeAgentName is a sub-agent's transcript's file name.
var claudeAgentName = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^agent-[0-9A-Za-z_-]+\.jsonl$`)
})

// childRecords implements [childrenBesideStream]. THE STREAM LEAVES OUT a
// foreground sub-agent's last reply and every request of a workflow's agents
// (measured on 2.1.310 and 2.1.330: 6 of 7, 12 of 14 and 4 of 8); their
// transcripts held every one. The main agent's transcript is never counted
// off: the stream shows its every reply, and the harness trims that file as it
// grows ([claudeLocalGCFloor]), never a sub-agent's.
func (ClaudeCode) childRecords() threadRecords {
	return threadRecords{names: Paths.ClaudeAgentRecords, holds: claudeAgentPlace, record: claudeAgentRecord{}}
}

// claudeAgentPlace reports whether p is a sub-agent's transcript: in its
// session's sidecar, `projects/<project>/<session>/subagents`, or, a workflow's
// agent's, in `workflows/<id>` there.
func claudeAgentPlace(paths Paths, _, p string) bool {
	parts, ok := partsUnder(paths.ClaudeConfigDir()+"/projects", p)
	return ok && (len(parts) == 4 || len(parts) == 6 && parts[3] == "workflows") && parts[2] == "subagents" &&
		claudeAgentName().MatchString(parts[len(parts)-1])
}

// claudeAgentRecord is a sub-agent's transcript as a record: its place is in the
// names the script wrote.
type claudeAgentRecord struct{}

// liveRecord implements [recordCounted]; a count of one starts at its path.
func (claudeAgentRecord) liveRecord(context.Context, sandbox.Sandbox, Paths) (string, int, bool, error) {
	return "", 0, false, nil
}

// recordTally implements [recordCounted].
func (claudeAgentRecord) recordTally(context.Context, sandbox.Sandbox, Paths) (recordTally, error) {
	return &claudeAgentCount{}, nil
}

// claudeAgentCount counts one sub-agent's transcript by the stream's rule
// ([claudeEvents.Requests]): each assistant message's id once, however many
// lines repeat it, never a `<synthetic>` one nor a compaction's.
//
// A FORK'S OPENS WITH ITS PARENT'S REPLY, the one that started it, between its
// `fork-context-ref` line and its first user line (measured on 2.1.310 and
// 2.1.330): the stream counts that one as the main agent's.
type claudeAgentCount struct {
	ids     idSet
	unread  int
	parents bool
}

// claudeForkRef is the type of the line a fork's transcript opens with.
const claudeForkRef = "fork-context-ref"

func (c *claudeAgentCount) Line(line []byte) {
	assistant := bytes.Contains(line, []byte(`"assistant"`))
	if !assistant && !c.parents && !bytes.Contains(line, []byte(claudeForkRef)) {
		return
	}
	var entry struct {
		Type    string `json:"type"`
		Message struct {
			ID    string `json:"id"`
			Model string `json:"model"`
		} `json:"message"`
	}
	switch err := json.Unmarshal(line, &entry); {
	case err != nil:
		if assistant {
			c.unread++
		}
	case entry.Type == claudeForkRef:
		c.parents = true
	case entry.Type == "user":
		c.parents = false
	case entry.Type == "assistant" && !c.parents && entry.Message.ID != "" && entry.Message.Model != claudeSynthetic:
		c.ids.add(entry.Message.ID)
	}
}

// claudeLongID is a reply's id where a transcript line opens its message with
// it, as 2.1.330 writes one.
var claudeLongID = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`"message":\{"id":"([0-9A-Za-z_-]+)"`)
})

// Skipped reads a reply too long to decode at its opening, where its message's
// id is; a reply whose opening names none may be a request of its own.
func (c *claudeAgentCount) Skipped(line LongLine) {
	switch id := claudeLongID().FindSubmatch(line.Head); {
	case bytes.Contains(line.Head, []byte(`"role":"user"`)):
		c.parents = false
	case c.parents:
	case bytes.Contains(line.Head, []byte(`"model":"`+claudeSynthetic+`"`)):
	case id != nil:
		c.ids.add(string(id[1]))
	case bytes.Contains(line.Head, []byte(`"role":"assistant"`)):
		c.unread++
	}
}

func (c *claudeAgentCount) requests() int  { return c.ids.len() }
func (c *claudeAgentCount) undecided() int { return c.unread }

// ClaudeThreadLines is where a Claude Code run's script records how many lines
// each sub-agent's transcript of a session it continues held as it began.
func (p Paths) ClaudeThreadLines() string { return p.WorkDir() + "/claude-thread-lines" }

// ClaudeAgentRecords is where a Claude Code run's script names its sub-agents'
// transcripts ([threadRecords.names]).
func (p Paths) ClaudeAgentRecords() string { return p.WorkDir() + "/claude-agent-records" }

// claudeThreads is the part of a run's script, once its session s is settled,
// that counts the lines every sub-agent's transcript of it holds already and
// defines what its watcher names them by ([threadsNamed]): no file where one could
// not be counted or its count not written, so none is named from wrong lines. BY
// NAME, NOT find: an image may hold none, and a session files an agent at two
// places alone.
func claudeThreads(paths Paths) string {
	q := shellword.Quote
	lines := q(paths.ClaudeThreadLines())
	dir := q(paths.ClaudeConfigDir()+"/projects") + `/*/"$s"/subagents`
	list := `printf '%s\n' ` + dir + `/agent-*.jsonl ` + dir + `/workflows/*/agent-*.jsonl`
	return unreadRecordShell + `{ ` + list + `; } | { cl=; while IFS= read -r f; do [ -f "$f" ] || continue; ` +
		`n=$(wc -l < "$f") && printf '%s %s\n' "${n##* }" "$f" || cl=1; done > ` + lines + `; [ -z "$cl" ] || rm -f ` + lines + `; }
` + threadsNamed(paths, list, "", paths.ClaudeThreadLines(), paths.ClaudeAgentRecords())
}
