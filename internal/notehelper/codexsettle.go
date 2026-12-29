package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// CODEX HAS TWO KINDS OF SUB-AGENT, its multi_agent_version v1 and v2, and a run's go
// by its model: v2 for nearly all of its own on 0.171.0 and 0.180.0, v1 for one it
// does not list. A v1 one goes by its thread's id, stays loaded once it rests, and
// its result is in its caller's rollout at once. A v2 one goes by a path among the
// run's agents, may be unloaded as it rests, and opens its rollout with a copy of
// its caller's lines; its result waits in its caller's memory for a request that one
// makes inside a turn after its first, or for its turn's end. Measured, v1 on
// 0.171.0 and v2 on both.

// runCodexSettle is -adapter codex-settle. Codex's `exec --remote` returns once
// the run's own turn completes, its sub-agents still working on the app-server
// (measured on 0.171.0 and 0.180.0), so the run's script runs this then: the
// run's thread off -thread-file, the app-server over -socket, the run's
// sub-agents looked at until none works (once, -once). It prints `spawned <n>
// active <m> undelivered <u> steps <s>`: them, those working, those whose result
// reached no request ([settled.undelivered], -handed what the run's turns were
// handed), and the steps of the run (-rollout past its first -after lines) and of
// them ([settled.steps]). With -follow-up, that file is then the brief of the turn
// that hands over the results none was handed yet ([settled.hand]), or gone where
// there is none. 0 once printed, else 1.
func runCodexSettle(ctx context.Context, f flags, _ io.Reader, stdout, stderr io.Writer,
	_ func(string) string) int {
	if f.socket == "" || f.threadFile == "" || f.rollout == "" || f.after < 0 || f.handed == "" {
		fmt.Fprintln(stderr, "notehelper: codex-settle takes -socket, the app-server's unix socket, "+
			"-thread-file, the file holding the run's thread id, -rollout, its rollout, -after, the lines "+
			"of it an earlier run wrote, and -handed, the file keeping what the run's turns were handed")
		return exitUsage
	}
	line, err := settleRun(ctx, f, defaultPacing)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: the run's sub-agents: %v\n", err)
		return exitError
	}
	fmt.Fprintln(stdout, line)
	return exitDone
}

// settleRun is the line codex-settle prints, its follow-up written.
func settleRun(ctx context.Context, f flags, p pacing) (string, error) {
	thread, err := readThread(f.threadFile)
	if err != nil {
		return "", err
	}
	conn, err := dialSocket(ctx, f.socket, p)
	if err != nil {
		return "", err
	}
	a, err := openAppSession(ctx, conn, "", p, events{}, skillSet{}, nil)
	if err != nil {
		return "", errors.Join(err, conn.Close())
	}
	defer a.close()
	var s settled
	for {
		if !f.once {
			if err = settle(ctx, a, thread, p); err != nil {
				return "", err
			}
		}
		if s, err = readRun(ctx, a, thread, f, !f.once, p); err != nil {
			return "", err
		}
		// ONE THAT STARTED SINCE is waited for as the others were.
		if f.once || s.active() == 0 {
			break
		}
	}
	if f.followUp != "" {
		if err = s.followUp(f.followUp, f.handed); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("spawned %d active %d undelivered %d steps %d", len(s.spawned), s.active(),
		len(s.undelivered()), s.steps()), nil
}

// settle reads the sub-agents of the run on thread off a until none is active. A
// pause between two reads is the pacing's waitFirst, doubling to its waitMost,
// the thread file's own: a thread's status is the app-server's.
func settle(ctx context.Context, a *appServer, thread string, p pacing) error {
	active := 0
	for wait := time.Duration(0); ; {
		threads, err := runThreads(ctx, a, thread)
		switch {
		case ctx.Err() != nil:
			// AN END MID-READ IS SAID AS ONE BETWEEN READS: the read that
			// was cut short knows no more than the last one did.
			return fmt.Errorf("ended with %d of them still working: %w", active, ctx.Err())
		case err != nil:
			return err
		}
		if active = countActive(threads); active == 0 {
			return nil
		}
		if wait = next(wait, p.waitFirst, p.waitMost); !sleep(ctx, wait) {
			return fmt.Errorf("ended with %d of them still working: %w", active, ctx.Err())
		}
	}
}

// readRun is the run on thread as its sub-agents stand ([readSettled]), with what
// its turns were handed (-handed). With whole it is read again, for up to the
// pacing's restMost, while one of its threads at rest has a task its rollout says
// no end of, or none it started ([settled.unended]): Codex tells its clients that
// a turn is over just before it writes so (0.180.0's source), and a sub-agent's
// thread rests until its first task starts.
func readRun(ctx context.Context, a *appServer, thread string, f flags, whole bool, p pacing) (settled, error) {
	handed, err := readHandedEnds(f.handed)
	if err != nil {
		return settled{}, err
	}
	find := func(id string) (loadedThread, error) { return threadOf(ctx, a, id) }
	for wait, waited := time.Duration(0), time.Duration(0); ; waited += wait {
		threads, lookErr := runThreads(ctx, a, thread)
		if lookErr != nil {
			return settled{}, lookErr
		}
		s, readErr := readSettled(thread, f.rollout, f.after, threads, find)
		if readErr != nil {
			return settled{}, readErr
		}
		s.handed = handed
		if !whole || waited >= p.restMost || !s.unended() {
			return s, nil
		}
		if wait = next(wait, p.waitFirst, p.waitMost); !sleep(ctx, wait) {
			return s, ctx.Err()
		}
	}
}

// settled is a run's rollout, past the lines an earlier run wrote, its
// sub-agent threads with each one's rollout, and which of their ends its turns
// were handed ([settled.hand]).
type settled struct {
	thread  string
	run     rolloutRead
	spawned map[string]loadedThread
	own     map[string]rolloutRead
	handed  map[string]handedEnd
}

// readSettled reads the run's rollout at path past its first after lines, and the
// rollout of each of threads, its sub-agents, that has written one. With find,
// which reads a thread by its id, so is each sub-agent those rollouts name beside
// them: Codex keeps a few v2 ones loaded and lists no other (measured).
func readSettled(thread, path string, after int, threads map[string]loadedThread,
	find func(id string) (loadedThread, error)) (settled, error) {
	run, err := readRollout(path, after)
	if err != nil {
		return settled{}, fmt.Errorf("the run's rollout -rollout %s: %w", path, err)
	}
	s := settled{thread: thread, run: run, spawned: map[string]loadedThread{}, own: map[string]rolloutRead{}}
	named := run.agents
	read := func(id string, t loadedThread) error {
		own, readErr := readRollout(t.Path, 0)
		// A sub-agent not yet started has written none.
		if readErr != nil && t.Path != "" && !errors.Is(readErr, os.ErrNotExist) {
			return fmt.Errorf("a sub-agent's rollout %s: %w", t.Path, readErr)
		}
		s.spawned[id], s.own[id], named = t, own, append(named, own.agents...)
		return nil
	}
	for id, t := range threads {
		if err = read(id, t); err != nil {
			return settled{}, err
		}
	}
	for asked := map[string]bool{thread: true}; find != nil && len(named) > 0; {
		id := named[0]
		named = named[1:]
		if _, held := s.spawned[id]; held || asked[id] {
			continue
		}
		asked[id] = true
		t, findErr := find(id)
		if unknownThread(findErr) {
			continue
		}
		if err = findErr; err == nil {
			err = read(id, t)
		}
		if err != nil {
			return settled{}, err
		}
	}
	return s, nil
}

// active is how many of the run's sub-agents work.
func (s settled) active() int { return countActive(s.spawned) }

// unended reports whether a thread of the run's at rest has a task its rollout
// says no end of, or a sub-agent's one none it started, in this run.
func (s settled) unended() bool {
	if s.run.ended == endOpen {
		return true
	}
	for id, t := range s.spawned {
		own := s.own[id]
		if !t.active() && (own.ended == endOpen || own.lastStarted.IsZero()) && !s.before(own) {
			return true
		}
	}
	return false
}

// before reports whether a sub-agent, own its rollout, has started no task in
// this run: one an earlier run spawned, resumed and given no work.
func (s settled) before(own rolloutRead) bool {
	return !own.lastStarted.IsZero() && own.lastStarted.Before(s.run.start)
}

// steps is the run's model responses, less those that made a compaction's
// summary ([rolloutRead.compacted]): its own, and its sub-agents' only
// under one of its own turns (their records' root_turn_id), the rule the
// live count's spawnedUnder reads them by: a sub-agent an earlier run spawned
// keeps that run's responses in its rollout, under that run's turns.
func (s settled) steps() int {
	n := s.run.steps
	for _, sub := range s.own {
		for root, k := range sub.under {
			if s.run.turns[root] {
				n += k
			}
		}
	}
	return n
}

// undelivered is the run's sub-agents that worked in this run and have a
// result, their newest, that reached no request, sorted. One idle since before
// the run owes nothing ([settled.before]), nor one an agent of the run
// interrupted at its newest task ([settled.interrupted]). Codex writes a finished
// sub-agent's result into its PARENT's rollout, the run's or another
// sub-agent's (measured), and any ancestor's look at it, a v1 wait_agent's or a v2
// list_agents', into that ancestor's (measured: the run's), so each is judged up its
// chain ([settled.readUp]), and by what the run's own turns were handed
// ([settled.heard]); one still active has none yet.
func (s settled) undelivered() []string {
	var owed []string
	for id, t := range s.spawned {
		own := s.own[id]
		if t.active() || !s.before(own) && !s.interrupted(id, own) && !s.readUp(id, own) && !s.heard(id, own) {
			owed = append(owed, id)
		}
	}
	slices.Sort(owed)
	return owed
}

// interrupted reports whether an agent of the run interrupted sub-agent id's
// newest task (own's), which then owes nobody its result: a v2 one's, since a v1
// one interrupted is given its next task at once.
func (s settled) interrupted(id string, own rolloutRead) bool {
	if own.ended != endAborted {
		return false
	}
	by := func(r rolloutRead) bool { at, ok := r.interrupted[id]; return ok && !at.Before(own.lastStarted) }
	return by(s.run) || slices.ContainsFunc(slices.Collect(maps.Values(s.own)), by)
}

// readUp reports whether one of child's ancestors, its parent up to the run,
// took child's newest result (own's) up: a delivery in its rollout with a
// response after it ([rolloutRead.delivered]). A reader not the run then
// owes its own result upward, judged as any sub-agent's. A chain that loops
// or leaves the threads held ends unread.
func (s settled) readUp(child string, own rolloutRead) bool {
	name := s.spawned[child].name(child)
	for at, n := s.spawned[child].Parent, 0; n <= len(s.spawned); n++ {
		if at == s.thread {
			return s.run.delivered(name, own)
		}
		if r, ok := s.own[at]; ok && r.delivered(name, own) {
			return true
		}
		reader, ok := s.spawned[at]
		if !ok {
			return false
		}
		at = reader.Parent
	}
	return false
}

// loadedThread is what thread/read says of a thread: its parent, its rollout,
// what it was first asked, its status (`active`, `idle`, `notLoaded` or
// `systemError`), and agent, the path a v2 sub-agent goes by (`/root/survey`), ""
// for a v1 one and for a thread no agent started.
type loadedThread struct {
	Parent  string `json:"parentThreadId"`
	Path    string `json:"path"`
	Preview string `json:"preview"`
	Status  struct {
		Type string `json:"type"`
	} `json:"status"`
	agent string
}

// agentPath is the path the sub-agent of a thread's source goes by, "" where the
// source, a word for a thread no agent started, names none.
func agentPath(source json.RawMessage) string {
	var of struct {
		SubAgent struct {
			Spawn struct {
				Path string `json:"agent_path"`
			} `json:"thread_spawn"`
		} `json:"subAgent"`
	}
	if json.Unmarshal(source, &of) != nil {
		return ""
	}
	return of.SubAgent.Spawn.Path
}

// active reports whether the thread has a turn under way, and unloaded whether
// the app-server has let it go: a sub-agent at rest, its commands ended with it.
func (t loadedThread) active() bool { return t.Status.Type == "active" }

func (t loadedThread) unloaded() bool { return t.Status.Type == "notLoaded" }

// name is what the run's agents and rollouts call the sub-agent of thread id: a v2
// one's path, else that id.
func (t loadedThread) name(id string) string { return cmp.Or(t.agent, id) }

// called is what a person is shown the sub-agent as: what it was asked, or, of a v2
// one, whose thread does not say (measured), the name its caller gave it.
func (t loadedThread) called() string {
	return cmp.Or(t.Preview, strings.TrimPrefix(t.agent, "/root/"))
}

// countActive is how many of threads are active.
func countActive(threads map[string]loadedThread) int {
	n := 0
	for _, t := range threads {
		if t.active() {
			n++
		}
	}
	return n
}

// runThreads is the sub-agents of the run on thread, by id, that the app-server
// holds (thread/loaded/list page by page, then thread/read of each), and those
// their parents' chains go through: one it has let go of, at rest, may have a
// sub-agent of its own still at work (measured on 0.180.0).
func runThreads(ctx context.Context, a *appServer, thread string) (map[string]loadedThread, error) {
	var ids []string
	cursor := ""
	for {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := a.call(ctx, "thread/loaded/list", params)
		if err != nil {
			return nil, fmt.Errorf("listing the app-server's threads: %w", err)
		}
		var page struct {
			Data       []string `json:"data"`
			NextCursor string   `json:"nextCursor"`
		}
		if err = json.Unmarshal(raw, &page); err != nil {
			return nil, fmt.Errorf("reading the app-server's threads: %w", err)
		}
		ids = append(ids, page.Data...)
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	threads := map[string]loadedThread{}
	for _, id := range ids {
		for at := id; at != "" && at != thread; at = threads[at].Parent {
			if _, read := threads[at]; read {
				break
			}
			t, err := threadOf(ctx, a, at)
			if at != id && unknownThread(err) {
				break
			}
			if err != nil {
				return nil, err
			}
			threads[at] = t
		}
	}
	spawned := map[string]loadedThread{}
	for id, t := range threads {
		if descends(id, thread, threads) {
			spawned[id] = t
		}
	}
	return spawned, nil
}

// threadOf is thread/read of id, one the app-server no longer holds too.
func threadOf(ctx context.Context, a *appServer, id string) (loadedThread, error) {
	raw, err := a.call(ctx, "thread/read", map[string]any{"threadId": id})
	if err != nil {
		return loadedThread{}, fmt.Errorf("reading thread %s: %w", id, err)
	}
	var read struct {
		Thread struct {
			loadedThread
			Source json.RawMessage `json:"source"`
		} `json:"thread"`
	}
	if err = json.Unmarshal(raw, &read); err != nil {
		return loadedThread{}, fmt.Errorf("reading thread %s: %w", id, err)
	}
	t := read.Thread.loadedThread
	t.agent = agentPath(read.Thread.Source)
	return t, nil
}

// unknownThread reports whether err is the app-server saying it has no such thread,
// an invalid request to it (0.180.0's source): a failure of its own is another code.
func unknownThread(err error) bool {
	var refused *rpcError
	return errors.As(err, &refused) && refused.Code == codeInvalidRequest
}

// descends reports whether id's parent chain in threads reaches root, a chain
// that loops or leaves threads never doing so.
func descends(id, root string, threads map[string]loadedThread) bool {
	for range len(threads) {
		t, ok := threads[id]
		if !ok || t.Parent == "" {
			return false
		}
		if t.Parent == root {
			return true
		}
		id = t.Parent
	}
	return false
}

// rolloutRead is what the lines of a rollout that are its thread's own say: its
// steps (each a model response, a token_usage_record line, that made no
// compaction's summary) and the place of the last response; each child's newest
// deliveries, by what the lines call it ([loadedThread.name]); the instant of its
// first line read (start) and of its newest task's start, and how that task ended
// and on what ([taskEnd]).
type rolloutRead struct {
	steps, lastResponse int
	// turns is each turn a response of the rollout's own thread was made in,
	// under each step a sub-agent made under a root thread's turn, by it, and
	// newest the root turn of the newest response, nil once a compaction took it.
	turns              map[string]bool
	under              map[string]int
	newest             *string
	deliveries         map[string][]delivery
	start, lastStarted time.Time
	result             carried
	ended              taskEnd
	// lines is how many whole lines the file has; task the line the newest task ended
	// at, or started at while none says its end; endAt where that end's line starts,
	// in bytes; and answered the line of the newest task that ended on no failure.
	// Each -1 where there is none.
	lines, task, answered int
	endAt                 int64
	// agents is each v2 sub-agent the lines name, by thread, and interrupted when this
	// thread's agent last interrupted each.
	agents      []string
	interrupted map[string]time.Time
}

// delivery is a child's end a rollout line handed its thread: the line's
// place, the status it carried, and its result ([carried]) where it carried
// a text (text).
type delivery struct {
	at     int
	status string
	result carried
	text   bool
}

// maxDeliveries is how many of a child's newest deliveries a rollout keeps:
// only its newest result is matched, and a later delivery holds it, so a
// handful bounds the read's memory whatever a child is handed.
const maxDeliveries = 8

// step counts a response as a step, made in turn under root ("" or turn for the
// rollout's own thread's).
func (r *rolloutRead) step(turn, root string) {
	r.steps++
	r.newest = &root
	if root == "" || root == turn {
		r.turns[turn] = true
		*r.newest = ""
		return
	}
	r.under[root]++
}

// compacted takes back the newest response, which made the summary: Codex
// writes the `compacted` line right after that response's record, and names it
// past what is read of a line ([rolloutHead]).
func (r *rolloutRead) compacted() {
	if r.newest == nil {
		return
	}
	r.steps--
	if *r.newest != "" {
		r.under[*r.newest]--
	}
	r.newest = nil
}

// deliver adds a delivery of child's result, the line's at at.
func (r *rolloutRead) deliver(at int, child string, d delivery) {
	d.at = at
	r.deliveries[child] = append(r.deliveries[child], d)
	r.deliveries[child] = r.deliveries[child][max(0, len(r.deliveries[child])-maxDeliveries):]
}

// delivered reports whether child's newest result, the one its own rollout
// own says its newest task ended on, reached a model request of the
// rollout's thread: a delivery that carried it with a response after it.
// Codex writes a finished child's result into its parent's rollout as it puts
// it in front of the model: a v1 one's in a user message `<subagent_notification>`
// naming its thread as agent_path, a v2 one's in an agent_message naming its path
// ([messagedResult]). An output names it too, the newest, even of a child that
// finished before the call: a v1 wait_agent's, a v2 list_agents'. None carries an
// id of the result (the child's turn), so the text is matched
// ([delivery.carries]); two identical results are one delivery, the main agent
// having got the same words. All measured.
func (r rolloutRead) delivered(child string, own rolloutRead) bool {
	return slices.ContainsFunc(r.deliveries[child], func(d delivery) bool { return d.at < r.lastResponse && d.carries(own) })
}

// ahead reports whether the rollout holds child's newest result past its last
// response: in the thread's history, for its next request to carry.
func (r rolloutRead) ahead(child string, own rolloutRead) bool {
	return slices.ContainsFunc(r.deliveries[child], func(d delivery) bool { return d.at > r.lastResponse && d.carries(own) })
}

// carries reports whether d carried the end the child's newest task ended on
// (own's): its text for a task that ended on one, a completed with none
// (null) for one that ended empty, an error for one that failed (the child's
// own record tells the two apart, measured), any but a completed for one that
// was stopped, any at all for an end unread, and none for one not told yet. Two
// equal outcomes are one delivery, the main agent having the same news:
// identical texts, two empty answers, or two failures.
func (d delivery) carries(own rolloutRead) bool {
	switch own.ended {
	case endText:
		return d.text && d.result.same(own.result)
	case endEmpty:
		return d.status == statusCompleted && !d.text
	case endFailed:
		return d.status == statusErrored
	case endAborted:
		return d.status != statusCompleted
	case endOpen:
		return false
	}
	return true
}

// rolloutHead is how much of a rollout line is read: a line's type and a
// notification's agent_path come first, and a result past it is never read. The
// first line is read to rolloutFirst: a sub-agent's holds its instructions, 27 KB
// of them on 0.171.0, before it says where its own lines start ([readRollout]).
const (
	rolloutHead  = 64 << 10
	rolloutFirst = 1 << 20
)

var (
	rolloutResponse = []byte(`"type":"token_usage_record"`)
	rolloutNotified = []byte(`<subagent_notification>`)
	rolloutStarted  = []byte(`"type":"task_started"`)
	rolloutDone     = []byte(`"type":"task_complete"`)
	rolloutAborted  = []byte(`"type":"turn_aborted"`)
	rolloutOutput   = []byte(`"type":"function_call_output"`)
	rolloutMessaged = []byte(`"type":"response_item","payload":{"type":"agent_message"`)
	rolloutActivity = []byte(`"item":{"type":"SubAgentActivity"`)
	// A compacted line holds the history it replaced, so only its head says it.
	rolloutCompacted = regexp.MustCompile(`^\{"timestamp":"[^"]*","ordinal":[0-9]+,"type":"compacted"`)
	rolloutTime      = regexp.MustCompile(`^\{"timestamp":"([^"]+)"`)
	rolloutOrdinal   = regexp.MustCompile(`^\{"timestamp":"[^"]*","ordinal":([0-9]+)`)
	rolloutHistory   = regexp.MustCompile(`"subagent_history_start_ordinal":([0-9]+)`)
	rolloutTurn      = regexp.MustCompile(`"turn_id":"([^"]+)"`)
	rolloutRoot      = regexp.MustCompile(`"root_turn_id":"([^"]+)"`)
)

// responseTurns is the turn a token_usage_record line's response was made
// in, and the root thread's turn it ran under ("" where it names none).
func responseTurns(head []byte) (turn, root string) {
	if m := rolloutTurn.FindSubmatch(head); m != nil {
		turn = string(m[1])
	}
	if m := rolloutRoot.FindSubmatch(head); m != nil {
		root = string(m[1])
	}
	return turn, root
}

// lineTime is the instant a rollout line opens with, zero where it names
// none Codex's way.
func lineTime(head []byte) time.Time {
	m := rolloutTime.FindSubmatch(head)
	if m == nil {
		return time.Time{}
	}
	at, err := time.Parse(time.RFC3339Nano, string(m[1]))
	if err != nil {
		return time.Time{}
	}
	return at
}

// lineNumber is the number re finds in a rollout line, 0 where it finds none.
func lineNumber(re *regexp.Regexp, head []byte) int {
	m := re.FindSubmatch(head)
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(string(m[1]))
	if err != nil {
		return 0
	}
	return n
}

// readRollout reads the rollout at path past its first after lines, each to
// [rolloutHead]. A v2 sub-agent's opens with a copy of its caller's, the caller's
// turns and results among them, and its first says which `ordinal` its own start at
// (measured): those before are passed over.
func readRollout(path string, after int) (rolloutRead, error) {
	read := rolloutRead{lastResponse: -1, task: -1, answered: -1, endAt: -1, deliveries: map[string][]delivery{},
		turns: map[string]bool{}, under: map[string]int{}, interrupted: map[string]time.Time{}}
	f, err := os.Open(path) //nolint:gosec // a rollout the run's app-server named, in the box's own home
	if err != nil {
		return read, err
	}
	defer func() { _ = f.Close() }()
	r := bufio.NewReaderSize(f, 64<<10)
	most, own := rolloutFirst, 0
	for i, next := 0, int64(0); ; i++ {
		head, size, err := readHead(r, most)
		at := next
		next += size
		switch {
		case errors.Is(err, io.EOF):
			// A LAST LINE WITH NO END is one Codex is still writing, or one a
			// kill left torn: neither a response nor a result yet.
			return read, nil
		case err != nil:
			return read, err
		case i == 0:
			most, own = rolloutHead, lineNumber(rolloutHistory, head)
		}
		read.lines = i + 1
		if i < after {
			continue
		}
		if i == after {
			read.start = lineTime(head)
		}
		if own > 0 && lineNumber(rolloutOrdinal, head) < own {
			continue
		}
		switch {
		case rolloutCompacted.Match(head):
			read.compacted()
		case bytes.Contains(head, rolloutStarted):
			read.lastStarted, read.task = lineTime(head), i
			read.result, read.ended, read.endAt = carried{}, endOpen, -1
		case bytes.Contains(head, rolloutDone):
			read.result, read.ended = lastMessage(head)
			read.task, read.endAt = i, at
			if read.ended != endFailed {
				read.answered = i
			}
		case bytes.Contains(head, rolloutAborted):
			read.result, read.ended, read.task, read.endAt = carried{}, endAborted, i, -1
		case bytes.Contains(head, rolloutResponse):
			read.lastResponse = i
			read.step(responseTurns(head))
		case bytes.Contains(head, rolloutActivity):
			read.acted(head)
		case bytes.Contains(head, rolloutMessaged):
			if child, d, ok := messagedResult(head); ok {
				read.deliver(i, child, d)
			}
		case bytes.Contains(head, rolloutOutput):
			for child, d := range toldResults(head) {
				read.deliver(i, child, d)
			}
		case bytes.Contains(head, rolloutNotified):
			if child, d, ok := notifiedResult(head); ok {
				read.deliver(i, child, d)
			}
		}
	}
}

// acted takes in what a line says an agent did with a v2 sub-agent: which it is, and
// when it was interrupted.
func (r *rolloutRead) acted(line []byte) {
	var did struct {
		Payload struct {
			Item struct {
				Kind   string `json:"kind"`
				Thread string `json:"agent_thread_id"`
			} `json:"item"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &did) != nil || did.Payload.Item.Thread == "" {
		return
	}
	id := did.Payload.Item.Thread
	if !slices.Contains(r.agents, id) {
		r.agents = append(r.agents, id)
	}
	if did.Payload.Item.Kind == "interrupted" {
		r.interrupted[id] = lineTime(line)
	}
}

// readHead reads one line of r, keeping its first most bytes, and is how many the
// line had; io.EOF with what it read where the line has no end.
func readHead(r *bufio.Reader, most int) ([]byte, int64, error) {
	var head []byte
	size := int64(0)
	for {
		chunk, err := r.ReadSlice('\n')
		size += int64(len(chunk))
		if len(head) < most {
			head = append(head, chunk[:min(len(chunk), most-len(head))]...)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return head, size, err
		}
	}
}
