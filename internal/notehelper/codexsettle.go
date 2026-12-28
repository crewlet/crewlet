package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

// runCodexSettle is -adapter codex-settle. Codex 0.171.0's `exec --remote`
// returns once the run's own turn completes, its sub-agents still working on
// the app-server (measured), so the run's script runs this then: the run's
// thread off -thread-file, the app-server over -socket, every thread whose
// parent chain leads to the run's read until none is active (once, -once).
// It prints `spawned <n> active <m> undelivered <u> steps <s>`: those
// threads, those working, those that worked in this run whose result reached
// no request ([settled.undelivered]), and the steps of the run (-rollout
// past its first -after lines) and its sub-agents ([settled.steps]); with -undelivered, then
// `delivered <d>`, how many that file's threads (last undelivered) are no
// longer, the file then holding those now. 0 once printed, else 1.
func runCodexSettle(ctx context.Context, f flags, _ io.Reader, stdout, stderr io.Writer,
	_ func(string) string) int {
	if f.socket == "" || f.threadFile == "" || f.rollout == "" || f.after < 0 {
		fmt.Fprintln(stderr, "notehelper: codex-settle takes -socket, the app-server's unix socket, "+
			"-thread-file, the file holding the run's thread id, -rollout, its rollout, and -after, the lines "+
			"of it an earlier run wrote")
		return exitUsage
	}
	thread, err := readThread(f.threadFile)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: %v\n", err)
		return exitError
	}
	conn, err := dialSocket(ctx, f.socket, defaultPacing)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: %v\n", err)
		return exitError
	}
	spawned, active, err := settle(ctx, conn, thread, f.once, defaultPacing)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: the run's sub-agents: %v\n", err)
		return exitError
	}
	s, err := readSettled(thread, f.rollout, f.after, spawned)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: %v\n", err)
		return exitError
	}
	owed := s.undelivered()
	line := fmt.Sprintf("spawned %d active %d undelivered %d steps %d", len(spawned), active, len(owed),
		s.steps())
	if f.undelivered != "" {
		delivered, err := lastOwed(f.undelivered, owed)
		if err != nil {
			fmt.Fprintf(stderr, "notehelper: the threads last found undelivered, -undelivered %s: %v\n", f.undelivered, err)
			return exitError
		}
		line += fmt.Sprintf(" delivered %d", delivered)
	}
	fmt.Fprintln(stdout, line)
	return exitDone
}

// lastOwed is how many of the threads the file at path holds, one a line,
// are not in owed, the threads undelivered now, which it then holds instead:
// the results a further turn delivered, where the file held those before it.
func lastOwed(path string, owed []string) (int, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the run's own record, in its work directory
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	delivered := 0
	for id := range strings.FieldsSeq(string(raw)) {
		if !slices.Contains(owed, id) {
			delivered++
		}
	}
	next := path + ".next"
	if err := os.WriteFile(next, []byte(strings.Join(owed, "\n")), 0o600); err != nil {
		return 0, err
	}
	return delivered, os.Rename(next, path)
}

// settled is a run's rollout, past the lines an earlier run wrote, and its
// sub-agent threads with each one's rollout, read whole.
type settled struct {
	thread  string
	run     rolloutRead
	spawned map[string]loadedThread
	own     map[string]rolloutRead
}

// readSettled reads the run's rollout at path past its first after lines,
// and the rollout of each of spawned that has written one.
func readSettled(thread, path string, after int, spawned map[string]loadedThread) (settled, error) {
	run, err := readRollout(path, after)
	if err != nil {
		return settled{}, fmt.Errorf("the run's rollout -rollout %s: %w", path, err)
	}
	s := settled{thread: thread, run: run, spawned: spawned, own: map[string]rolloutRead{}}
	for id, t := range spawned {
		sub, err := readRollout(t.Path, 0)
		if errors.Is(err, os.ErrNotExist) || t.Path == "" {
			continue // a sub-agent not yet started has written none
		}
		if err != nil {
			return settled{}, fmt.Errorf("a sub-agent's rollout %s: %w", t.Path, err)
		}
		s.own[id] = sub
	}
	return s, nil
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
// result, their newest, that reached no request, sorted. One idle since
// before the run (its newest task started before the run's first line: a
// thread an earlier run spawned, resumed and gave no work) owes nothing.
// Codex 0.171.0 writes a finished sub-agent's result into its PARENT's
// rollout, the run's or another sub-agent's (measured), and a wait_agent of
// any ancestor's reads it into that ancestor's (measured: the run's), so each
// is judged up its chain ([settled.readUp]); one still active has none yet.
func (s settled) undelivered() []string {
	var owed []string
	for id, t := range s.spawned {
		own := s.own[id]
		if t.Status.Type != "active" && !own.lastStarted.IsZero() && own.lastStarted.Before(s.run.start) {
			continue
		}
		if t.Status.Type == "active" || !s.readUp(id, own) {
			owed = append(owed, id)
		}
	}
	slices.Sort(owed)
	return owed
}

// readUp reports whether one of child's ancestors, its parent up to the run,
// took child's newest result (own's) up: a delivery in its rollout with a
// response after it ([rolloutRead.delivered]). A reader not the run then
// owes its own result upward, judged as any sub-agent's. A chain that loops
// or leaves the threads held ends unread.
func (s settled) readUp(child string, own rolloutRead) bool {
	for at, n := s.spawned[child].Parent, 0; n <= len(s.spawned); n++ {
		if at == s.thread {
			return s.run.delivered(child, own)
		}
		if r, ok := s.own[at]; ok && r.delivered(child, own) {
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

// settle reads the run's sub-agent threads over conn until none is active, or
// once: each the run spawned, by id, and how many are still active. A pause
// between two reads is the pacing's waitFirst, doubling to its waitMost, the
// thread file's own: a thread's status is the app-server's, and Codex 0.171.0
// keeps a finished one loaded, idle (measured).
func settle(ctx context.Context, conn net.Conn, thread string, once bool, p pacing) (map[string]loadedThread, int, error) {
	a, err := openAppSession(ctx, conn, "", p, events{}, skillSet{}, nil)
	if err != nil {
		_ = conn.Close()
		return nil, 0, err
	}
	defer a.close()
	seen, active := map[string]loadedThread{}, 0
	for wait := time.Duration(0); ; {
		threads, err := loadedThreads(ctx, a)
		if err != nil && ctx.Err() != nil {
			// ENDED MID-READ, as between two: the last read says how many worked.
			return seen, active, fmt.Errorf("ended with %d of them still working: %w", active, ctx.Err())
		}
		if err != nil {
			return seen, 0, err
		}
		active = 0
		for id, t := range threads {
			if id != thread && descends(id, thread, threads) {
				seen[id] = t
				if t.Status.Type == "active" {
					active++
				}
			}
		}
		if once || active == 0 {
			return seen, active, nil
		}
		wait = next(wait, p.waitFirst, p.waitMost)
		if !sleep(ctx, wait) {
			return seen, active, fmt.Errorf("ended with %d of them still working: %w", active, ctx.Err())
		}
	}
}

// loadedThread is what thread/read says of a thread: its parent, its rollout,
// what it was first asked, and its status (`active`, `idle`, `notLoaded` or
// `systemError`).
type loadedThread struct {
	Parent  string `json:"parentThreadId"`
	Path    string `json:"path"`
	Preview string `json:"preview"`
	Status  struct {
		Type string `json:"type"`
	} `json:"status"`
}

// loadedThreads is every thread the app-server holds, by id: thread/loaded/list
// page by page, then thread/read of each.
func loadedThreads(ctx context.Context, a *appServer) (map[string]loadedThread, error) {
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
	threads := make(map[string]loadedThread, len(ids))
	for _, id := range ids {
		raw, err := a.call(ctx, "thread/read", map[string]any{"threadId": id})
		if err != nil {
			return nil, fmt.Errorf("reading thread %s: %w", id, err)
		}
		var read struct {
			Thread loadedThread `json:"thread"`
		}
		if err = json.Unmarshal(raw, &read); err != nil {
			return nil, fmt.Errorf("reading thread %s: %w", id, err)
		}
		threads[id] = read.Thread
	}
	return threads, nil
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

// rolloutRead is what a rollout's lines say: its steps (each a model response,
// a token_usage_record line, that made no compaction's summary) and the place
// of the last response; each child's
// newest deliveries, notifications or wait_agent outputs, by the child's
// thread; the instant of its first line read (start) and of its newest
// task's start and end, and how that task ended and on what ([taskEnd]).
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

// deliver adds a delivery of child's result.
func (r *rolloutRead) deliver(child string, d delivery) {
	r.deliveries[child] = append(r.deliveries[child], d)
	r.deliveries[child] = r.deliveries[child][max(0, len(r.deliveries[child])-maxDeliveries):]
}

// delivered reports whether child's newest result, the one its own rollout
// own says its newest task ended on, reached a model request of the
// rollout's thread: a delivery that carried it with a response after it.
// Codex 0.171.0 writes a finished child's result into its parent's rollout,
// a user message `<subagent_notification>` naming the thread as agent_path,
// as it puts it in front of the model (measured); a wait_agent's output
// names it too, the newest, even of a child that finished before the call
// (measured). Neither carries an id of the result (the child's turn), so
// the text is matched ([delivery.carries]); two identical results are one
// delivery, the main agent having got the same words.
func (r rolloutRead) delivered(child string, own rolloutRead) bool {
	for _, d := range r.deliveries[child] {
		if d.at < r.lastResponse && d.carries(own) {
			return true
		}
	}
	return false
}

// carries reports whether d carried the end the child's newest task ended on
// (own's): its text for a task that ended on one, a completed with none
// (null) for one that ended empty, an error for one that failed (the child's
// own record tells the two apart, measured), and any for an end unread. Two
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
	}
	return true
}

// rolloutHead is how much of a rollout line is read: a line's type and a
// notification's agent_path come first, and a result past it is never read.
const rolloutHead = 64 << 10

var (
	rolloutResponse = []byte(`"type":"token_usage_record"`)
	rolloutNotified = []byte(`<subagent_notification>`)
	rolloutStarted  = []byte(`"type":"task_started"`)
	rolloutDone     = []byte(`"type":"task_complete"`)
	rolloutOutput   = []byte(`"type":"function_call_output"`)
	// A compacted line holds the history it replaced, so only its head says it.
	rolloutCompacted = regexp.MustCompile(`^\{"timestamp":"[^"]*","ordinal":[0-9]+,"type":"compacted"`)
	rolloutTime      = regexp.MustCompile(`^\{"timestamp":"([^"]+)"`)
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

// readRollout reads the rollout at path past its first after lines, each to
// [rolloutHead].
func readRollout(path string, after int) (rolloutRead, error) {
	read := rolloutRead{lastResponse: -1, deliveries: map[string][]delivery{}, turns: map[string]bool{},
		under: map[string]int{}}
	f, err := os.Open(path) //nolint:gosec // a rollout the run's app-server named, in the box's own home
	if err != nil {
		return read, err
	}
	defer func() { _ = f.Close() }()
	r := bufio.NewReaderSize(f, 64<<10)
	for i := 0; ; i++ {
		head, err := readHead(r)
		switch {
		case errors.Is(err, io.EOF):
			// A LAST LINE WITH NO END is one Codex is still writing, or one a
			// kill left torn: neither a response nor a result yet.
			return read, nil
		case err != nil:
			return read, err
		case i < after:
			continue
		case i == after && read.start.IsZero():
			read.start = lineTime(head)
		}
		switch {
		case rolloutCompacted.Match(head):
			read.compacted()
		case bytes.Contains(head, rolloutStarted):
			read.lastStarted = lineTime(head)
		case bytes.Contains(head, rolloutDone):
			read.result, read.ended = lastMessage(head)
		case bytes.Contains(head, rolloutResponse):
			read.lastResponse = i
			read.step(responseTurns(head))
		case bytes.Contains(head, rolloutNotified):
			if child, status, result, text, ok := notifiedResult(head); ok {
				read.deliver(child, delivery{at: i, status: status, result: result, text: text})
			}
		case bytes.Contains(head, rolloutOutput):
			for child, w := range waitedResults(head) {
				read.deliver(child, delivery{at: i, status: w.status, result: w.result, text: w.text})
			}
		}
	}
}

// readHead reads one line of r, keeping its first [rolloutHead] bytes; io.EOF
// with what it read where the line has no end.
func readHead(r *bufio.Reader) ([]byte, error) {
	var head []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(head) < rolloutHead {
			head = append(head, chunk[:min(len(chunk), rolloutHead-len(head))]...)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return head, err
		}
	}
}
