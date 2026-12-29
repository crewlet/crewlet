package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// WHAT ANTIGRAVITY CLI KEEPS OF A CONVERSATION, read by a run's hooks and its script,
// measured on 1.5.30 and 1.6.4. Each, the main agent's and every sub-agent's alike, is
// a directory of agy's `brain` named by its id, and in that one's `.system_generated`:
// its transcript, a line a step, appended as each is done; its messages; and a file for
// each sub-agent it started. Nothing else there names what a conversation has running.
// OF ITS TWO TRANSCRIPTS THE ONE NAMED `full`, which its hooks are handed: the other cuts
// the middle out of every text and argument past some 4,000 characters, an answer's too.

// agyKeptDir is that directory of one conversation.
type agyKeptDir string

// agyKept is the conversation id's under brain.
func agyKept(brain, id string) agyKeptDir {
	return agyKeptDir(filepath.Join(brain, id, ".system_generated"))
}

func (k agyKeptDir) transcript() string {
	return filepath.Join(string(k), "logs", "transcript_full.jsonl")
}
func (k agyKeptDir) messages() string { return filepath.Join(string(k), "messages") }

// agyBrainOf is the `brain` the transcript a hook names lies in.
func agyBrainOf(transcript string) string {
	return filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(transcript))))
}

// agyLine is the part of a transcript line that is read. A `PLANNER_RESPONSE` is one
// request's reply, its usage the prompt without its cached part and the reply with its
// thinking in it; a `CHECKPOINT` states the summary requests' summed. Each call of a
// reply is answered by a `GENERIC` step, in the reply's order right after it: `RUNNING`
// for one gone to the background, never rewritten, else how it ended. What agy says to
// the agent is a `SYSTEM_MESSAGE`.
type agyLine struct {
	Index     int       `json:"step_index"`
	Source    string    `json:"source"`
	Type      string    `json:"type"`
	Status    string    `json:"status"`
	Content   string    `json:"content"`
	Error     string    `json:"error"`
	Input     int       `json:"input_tokens"`
	CacheRead int       `json:"cache_read_tokens"`
	Output    int       `json:"output_tokens"`
	Calls     []agyCall `json:"tool_calls"`
}

// The transcript's types and the states of a step that are read: `CANCELED` is of a command
// that died on a signal, `INVALID` of a call whose arguments or tool agy refused, and any
// but `DONE` of a reply that broke off.
const (
	agyReplied    = "PLANNER_RESPONSE"
	agySummarised = "CHECKPOINT"
	agyTold       = "SYSTEM_MESSAGE"
	agyRefusal    = "ERROR_MESSAGE"
	agyStepped    = "GENERIC"
	agyAsked      = "USER_INPUT"
	agyWhole      = "DONE"
	agyRunning    = "RUNNING"
	agyCanceled   = "CANCELED"
)

// agyCall is a call of a reply's.
type agyCall struct {
	Name string                     `json:"name"`
	Args map[string]json.RawMessage `json:"args"`
}

// arg is c's argument name, "" for none: its words, or, of one that is no text, its JSON.
func (c agyCall) arg(name string) string {
	var said string
	if json.Unmarshal(c.Args[name], &said) == nil {
		return said
	}
	return string(c.Args[name])
}

// The tools whose calls are told apart: a job set, a background task asked after or killed,
// a message to another conversation, and a sub-agent started.
const (
	agyScheduleTool = "schedule"
	agyManageTool   = "manage_task"
	agySendTool     = "send_message"
	agySpawnTool    = "invoke_subagent"
)

// agyTaskKind is what a background task is: a command, or a job its agent set, for once or
// for every time its cron expression names.
type agyTaskKind string

const (
	agyCommand agyTaskKind = "command"
	agyTimer   agyTaskKind = "timer"
	agyCron    agyTaskKind = "cron"
)

// agyTask is a background task a conversation started, by the id agy gives it,
// `<conversation>/task-<step>`: the call that did, nil for one unknown; its command or its
// job's words; whether its agent said it is a daemon, a command or a cron agy never waits
// for; and whose message ends a one-time timer before its time, [agyAnyone] for whoever's,
// "" and `never` for nobody's.
type agyTask struct {
	id     string
	step   int
	of     *agyCall
	kind   agyTaskKind
	daemon bool
	name   string
	until  string
}

// agyAnyone is a timer's `TimerCondition` that a message of anyone's meets.
const agyAnyone = "any"

// agyStarted finds a background task's start in a step's content, and agyCancelled the one
// a call of manage_task killed in its answer.
var (
	agyStarted   = regexp.MustCompile(`Tool is running as a background task with task id: ([^\s"]+)\n`)
	agyCancelled = regexp.MustCompile(`(?m)^Task "([^"]+)" cancelled\.$`)
)

// agyConversation reads one conversation, on from where it last stopped.
type agyConversation struct {
	kept agyKeptDir
	tail *recordTail
	// each, where it is set, is handed every step read, with the call it answers, nil for
	// none, and ended every background task that is over, with what its agent was told it
	// came to, "" for a job, of which agy says nothing.
	each  func(s agyLine, of *agyCall)
	ended func(t agyTask, result string)

	// calls is those of the last reply by the step that answers each, and open how many no
	// step answers yet; replied is that reply's step, -1 for none.
	calls         map[int]agyCall
	open, replied int
	order         []string
	tasks         map[string]agyTask
	// told is the step each sub-agent's last word stands at, and asked the one it was last
	// sent a message in.
	told, asked map[string]int
	// answered is whether the agent has answered, by its last step ([agyConversation.answers]).
	answered bool
}

// newAgyConversation reads kept past the bytes from, an earlier run's.
func newAgyConversation(kept agyKeptDir, from int64) *agyConversation {
	return &agyConversation{kept: kept, tail: &recordTail{path: kept.transcript(), off: from}, replied: -1,
		tasks: map[string]agyTask{}, told: map[string]int{}, asked: map[string]int{}}
}

// read reads the transcript's new lines, none for one agy has not begun yet.
func (c *agyConversation) read() error {
	err := c.kept.unlinked(c.tail.path)
	if err == nil && c.tail.off < 0 {
		err = errAgyUnmeasured
	}
	if err == nil {
		err = c.tail.read(c.line)
	}
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return fmt.Errorf("a conversation's transcript could not be read: %w", err)
}

// unlinked is an error where a link stands on the way down to path, below k, from agy's
// `brain`, or that cannot be told. AGY MAKES NONE, so what one leads to may be another
// run's, and no harness's record is read by one (internal/sandbox/executor's
// recordunread.go). `brain` itself may be a person's link.
func (k agyKeptDir) unlinked(path string) error {
	brain := filepath.Dir(filepath.Dir(string(k)))
	for at := path; at != brain; at = filepath.Dir(at) {
		switch info, err := os.Lstat(at); {
		case errors.Is(err, os.ErrNotExist): // or a link above it leads nowhere
		case err != nil:
			return err
		case info.Mode()&os.ModeSymlink != 0:
			return fmt.Errorf("%s %w", at, errAgyLinked)
		}
	}
	return nil
}

// length is how long the conversation's transcript is, 0 for none, or [agyUnmeasured].
func (k agyKeptDir) length() int64 {
	var at os.FileInfo
	err := k.unlinked(k.transcript())
	if err == nil {
		at, err = os.Lstat(k.transcript())
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		return 0
	case err != nil || !at.Mode().IsRegular():
		return agyUnmeasured
	}
	return at.Size()
}

// agyUnmeasured is the length of a transcript whose own could not be told as the run began.
// NONE OF IT IS READ: what an earlier run asked would be counted as this one's.
const agyUnmeasured = -1

var (
	errAgyLinked     = errors.New("is a link, which Antigravity CLI makes none of")
	errAgyUnmeasured = errors.New("its length could not be told as the run began")
)

// line reads one step.
func (c *agyConversation) line(raw []byte) {
	var s agyLine
	if json.Unmarshal(raw, &s) != nil {
		c.answered = false
		return
	}
	c.answered = c.answers(s)
	var of *agyCall
	switch {
	case s.Type == agyReplied:
		c.repliedAt(s)
	case s.Type == agyStepped:
		if call, ok := c.calls[s.Index]; ok {
			of = &call
			c.open--
			c.cancelled(s, call)
		}
		if s.Status == agyRunning {
			c.started(s, of)
		}
	}
	if c.each != nil {
		c.each(s, of)
	}
	if strings.HasPrefix(s.Source, "SYSTEM") {
		c.handed(s)
	}
}

// agyFramed opens, in a step of its own, what agy hands its agent, and agyStopFrame heads
// there a Stop hook's reason to go on, a note's or the engine's (measured on 1.5.30 and
// 1.6.4).
const (
	agyFramed    = "\n<SYSTEM_MESSAGE>\n"
	agyStopFrame = "Stop hook blocked termination: "
)

// answers reports whether the agent has answered, s its last step: with words that called
// no tool, and nothing since but what agy does of itself, its word on what ended, a summary
// of its own, or the end of a turn refused on [overWords]. A Stop hook's reason to go on is
// somebody's word to it.
func (c *agyConversation) answers(s agyLine) bool {
	switch _, said, _ := strings.Cut(s.Content, agyFramed); {
	case s.Type == agyReplied:
		return s.Status == agyWhole && s.Content != "" && len(s.Calls) == 0
	case s.Type == agyTold && !strings.HasPrefix(said, agyStopFrame),
		s.Type == agyRefusal && s.Error == overWords, s.Type == agySummarised:
		return c.answered
	}
	return false
}

// repliedAt keeps the reply s, whole or cut off, and the calls it makes, one a step after
// it.
func (c *agyConversation) repliedAt(s agyLine) {
	c.calls, c.open = make(map[int]agyCall, len(s.Calls)), len(s.Calls)
	for i, call := range s.Calls {
		c.calls[s.Index+1+i] = call
		if call.Name == agySendTool {
			c.asked[call.arg("Recipient")] = s.Index
		}
	}
	if s.Status == agyWhole {
		c.replied = s.Index
	}
}

// handed reads the message agy handed the agent in s: the tasks it is the end of, and whose
// word it is.
func (c *agyConversation) handed(s agyLine) {
	m, ok := agyHandedIn(s.Content)
	if !ok {
		return
	}
	for _, t := range c.running() {
		if result, over := t.endedBy(m); over {
			c.over(t, result)
		}
	}
	c.told[m.from()] = s.Index
}

// cancelled ends the job that s, the answer to the call of, says its agent killed. NOTHING
// ELSE SAYS SO: of a command killed agy tells the agent as of any that ends.
func (c *agyConversation) cancelled(s agyLine, of agyCall) {
	said := agyCancelled.FindStringSubmatch(s.Content)
	if of.Name != agyManageTool || said == nil {
		return
	}
	if t, runs := c.tasks[said[1]]; runs && t.kind != agyCommand {
		c.over(t, "")
	}
}

// over is the end of the background task t.
func (c *agyConversation) over(t agyTask, result string) {
	delete(c.tasks, t.id)
	if c.ended != nil {
		c.ended(t, result)
	}
}

// heard reports whether the agent replied since it had word of its sub-agent id's end, or
// of whatever that one last told it, and has sent it nothing since.
func (c *agyConversation) heard(id string) bool {
	at, told := c.told[id]
	asked, sent := c.asked[id]
	return told && c.replied > at && (!sent || asked < at)
}

// unanswered reports whether a request of the conversation's has no answer, its hooks
// having last said t. ONLY A WHOLE REPLY ANSWERS ONE: a reply that broke off is asked for
// again with no hook fired. Nor does a compaction fire one, whose summary requests go out
// once every call of a reply is answered (both measured on 1.5.30).
func (c *agyConversation) unanswered(t agyTurn) bool {
	return t.Asking && (c.replied < t.From || c.open == 0 && len(c.calls) > 0)
}

// started keeps the background task the step s says runs, of the call it answers. ONE
// NO CALL IS KNOWN FOR IS A COMMAND, which holds its conversation, as every one but a
// job and a daemon does.
func (c *agyConversation) started(s agyLine, of *agyCall) {
	m := agyStarted.FindStringSubmatchIndex(s.Content)
	if m == nil {
		return
	}
	t := agyTask{id: s.Content[m[2]:m[3]], step: s.Index, of: of, kind: agyCommand}
	t.name = strings.TrimPrefix(s.Content[m[1]:], "Task Description: ")
	t.name, _, _ = strings.Cut(t.name, "\nTask logs are available at: ")
	if of != nil {
		t.daemon = of.arg("IsDaemon") == "true"
	}
	switch {
	case of == nil || of.Name != agyScheduleTool:
	case of.arg("CronExpression") != "":
		t.kind = agyCron
		t.name = of.arg("CronExpression") + " (recurring): " + of.arg("Prompt")
	default:
		t.kind = agyTimer
		t.name = agyAfter(of.arg("DurationSeconds")) + " (once): " + of.arg("Prompt")
		t.until = of.arg("TimerCondition")
	}
	if _, seen := c.tasks[t.id]; !seen {
		c.order = append(c.order, t.id)
	}
	c.tasks[t.id] = t
}

// agyAfter is a one-time timer's wait as a job is named by, `in 5m0s`.
func agyAfter(seconds string) string {
	n, err := strconv.Atoi(seconds)
	if err != nil {
		return "later"
	}
	return "in " + (time.Duration(n) * time.Second).String()
}

// running is the tasks the transcript says run, in the order they started: one whose end
// waits for the agent ([agyTask.over]) is among them until it is handed it.
func (c *agyConversation) running() (running []agyTask) {
	for _, id := range c.order {
		if t, runs := c.tasks[id]; runs {
			running = append(running, t)
		}
	}
	return running
}

// works reports whether the task is work its agent is taken to wait for: a command, and
// neither a daemon nor a job.
func (t agyTask) works() bool { return t.kind == agyCommand && !t.daemon }

// agyEnded matches what agy says to its agent of a command that ended, killed or not, and
// agyCronDone of a cron that sent the last message its agent asked for.
var agyEnded = regexp.MustCompile(`^Task id "[^"]+" (?:finished|was canceled)(?: with result:\n)?`)

const agyCronDone = "Cron schedule completed"

// endedBy reports whether the message m, handed to the task's agent or waiting for it, is
// the task's end, and what it came to. A one-time timer ends as it is sent, or with another's
// message its agent named, handed over and of the priority that opens a turn: agy says
// nowhere that one ended so, and sets none on a message that came before it (measured on
// 1.5.30 and 1.6.4).
func (t agyTask) endedBy(m agyMessage) (result string, over bool) {
	switch {
	case t.kind == agyTimer:
		named := t.until == agyAnyone || t.until != "" && t.until == m.Sender
		return "", m.Sender == t.id || named && m.Priority == agyOpensTurn
	case m.Sender != t.id:
		return "", false
	case t.kind == agyCron:
		return "", strings.HasPrefix(m.Content, agyCronDone)
	}
	said := agyEnded.FindString(m.Content)
	result = m.Content[len(said):]
	if log := strings.LastIndex(result, "\nLog: "); log >= 0 {
		result = result[:log] // the line naming the log agy keeps of it
	}
	return result, said != ""
}

// over reports whether one of waiting, the messages that wait for the task's agent, is its
// end.
func (t agyTask) over(waiting []agyMessage) bool {
	return slices.ContainsFunc(waiting, func(m agyMessage) bool {
		_, over := t.endedBy(m)
		return over
	})
}

// agyMessage is the part that is read of a message agy has for a conversation's agent: a
// file `<id>.json` in its messages, and until the agent is handed it an empty one of the
// same id in `undelivered/`. A task's names its id as Sender; a sub-agent's end is said by
// `system`, whose Content names it, unless the sub-agent wrote to its parent itself.
type agyMessage struct {
	Sender   string `json:"sender"`
	Priority string `json:"priority"`
	Content  string `json:"content"`
}

// agySent is a message as a step has it once handed over, one a step, and agyIdled what agy
// says of a sub-agent that is done, failed or was refused, in a message to its parent.
var (
	agySent  = regexp.MustCompile(`(?s)(?:^|\n)\[Message\] timestamp=\S* sender=(\S+) priority=(\S*) content=(.*?)(?:\n</SYSTEM_MESSAGE>)?\s*$`)
	agyIdled = regexp.MustCompile(`^Subagent (\S+) `)
)

// agyHandedIn is the message the content of a step hands its agent, false for none.
func agyHandedIn(content string) (agyMessage, bool) {
	m := agySent.FindStringSubmatch(content)
	if m == nil {
		return agyMessage{}, false
	}
	return agyMessage{Sender: m[1], Priority: m[2], Content: m[3]}, true
}

// from is whose word m is: its sender's or, of what agy says itself of a sub-agent's end,
// that one's.
func (m agyMessage) from() string {
	if said := agyIdled.FindStringSubmatch(m.Content); said != nil && m.Sender == "system" {
		return said[1]
	}
	return m.Sender
}

// agyOpensTurn is the priority of a message agy opens a turn on, once its agent's Stop
// hook returns: what ended by itself or fired, and a command's notice that it still runs,
// which an agent asks for as it starts one. A command killed by a signal it did not
// handle is told at a lower one, which waits for the next turn something else opens.
const agyOpensTurn = "MESSAGE_PRIORITY_HIGH"

// waiting is the messages that wait for the conversation's agent. One that cannot be
// read yet, its mark written first, waits for the next look.
func (k agyKeptDir) waiting() ([]agyMessage, error) {
	marks, err := os.ReadDir(filepath.Join(k.messages(), "undelivered"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // none was ever written
	}
	if err != nil {
		return nil, fmt.Errorf("a conversation's messages could not be read: %w", err)
	}
	var waiting []agyMessage
	for _, mark := range marks {
		if m, ok := readAgyMessage(filepath.Join(k.messages(), mark.Name()+".json")); ok {
			waiting = append(waiting, m)
		}
	}
	return waiting, nil
}

// agyOpens reports whether agy opens a turn on one of waiting.
func agyOpens(waiting []agyMessage) bool {
	return slices.ContainsFunc(waiting, func(m agyMessage) bool { return m.Priority == agyOpensTurn })
}

// readAgyMessage reads one message file, false for one that is not whole.
func readAgyMessage(path string) (m agyMessage, ok bool) {
	return m, readAgyFile(path, &m)
}

// readAgyFile reads the JSON file at path into v, and reports whether it was whole.
func readAgyFile(path string, v any) bool {
	f, err := openRegular(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, hookLineBytes))
	return err == nil && json.Unmarshal(raw, v) == nil
}

// agyChild is a sub-agent a conversation started: its own conversation's id, the name it
// goes by, whether its parent killed it, when its file was last written, and its parent's
// directory.
type agyChild struct {
	id     string
	name   string
	killed bool
	step   int
	at     time.Time
	parent agyKeptDir
}

// tells reports whether m is the word of c's end its parent gets: agy's, or its own.
func (c agyChild) tells(m agyMessage) bool { return m.from() == c.id }

// children is the sub-agents the conversation started, in that order, off the file agy
// keeps of each, which says `SUBAGENT_STATE_KILLED` of one killed and of every other,
// done or not, `SUBAGENT_STATE_ALIVE`.
func (k agyKeptDir) children() ([]agyChild, error) {
	dir := filepath.Join(string(k), "subagents")
	err := k.unlinked(dir)
	var files []os.DirEntry
	if err == nil {
		files, err = os.ReadDir(dir)
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("a conversation's sub-agents could not be read: %w", err)
	}
	var children []agyChild
	for _, file := range files {
		id, ok := strings.CutSuffix(file.Name(), ".json")
		if !ok || !agyPlainID.MatchString(id) {
			continue
		}
		c := agyChild{id: id, parent: k}
		if at, err := file.Info(); err == nil {
			c.at = at.ModTime()
		}
		var said struct {
			Descriptor struct {
				Type string `json:"typeName"`
				Role string `json:"role"`
			} `json:"subagentDescriptor"`
			State string `json:"state"`
			Step  int    `json:"spawnStepIndex"`
		}
		if readAgyFile(filepath.Join(dir, file.Name()), &said) {
			c.name = holdName(cmp.Or(said.Descriptor.Role, said.Descriptor.Type))
			c.killed, c.step = said.State == "SUBAGENT_STATE_KILLED", said.Step
		}
		children = append(children, c)
	}
	slices.SortStableFunc(children, func(a, b agyChild) int { return cmp.Compare(a.step, b.step) })
	return children, nil
}

// agyBrain is the conversations of one run as its hooks and its script read them.
type agyBrain struct {
	dir   string
	state agyState
	known agyLaunched
	read  map[string]*agyConversation
}

// openAgyBrain is dir's, for the run whose hooks keep state.
func openAgyBrain(dir string, state agyState) (*agyBrain, error) {
	known, err := readAgyLaunched(state)
	if err != nil {
		return nil, err
	}
	return &agyBrain{dir: dir, state: state, known: known, read: map[string]*agyConversation{}}, nil
}

// conversation is the reader of id's, past what stood of it as the run began.
func (b *agyBrain) conversation(id string) *agyConversation {
	c, ok := b.read[id]
	if !ok {
		c = newAgyConversation(agyKept(b.dir, id), b.known[id])
		b.read[id] = c
	}
	return c
}

// agyBegins is how long a sub-agent is taken to be starting, before its first request.
// ITS FILE COMES FIRST, about 0.7 s ahead (measured on 1.5.30); one that never asks, its
// start lost, would hold its run for ever. agyTells is how long one that is done is taken
// to be at work still while its parent has no word of it: its hook says it is done before
// agy, which waits for the hook, writes that word, and a run whose every sub-agent is done
// with nothing for its main agent to read is one that is over.
const (
	agyBegins = time.Minute
	agyTells  = 10 * time.Second
)

// works reports whether the sub-agent c is at work, or is to be: in a turn of its own, or
// kept from its next request by the run's cap; at rest with a command, a job or a
// sub-agent of its own; about to have a turn, on a message that waits for it; or done, its
// parent yet to have word of it. Its parent has that only once none of the others holds
// (measured on 1.5.30, 1.6.4 and 1.6.5). A JOB IT SET IS WORK, as none of the main agent's
// is: its parent waits for what it has yet to say. One an earlier run started is at work
// only where this run gave it more to do: agy keeps its files in a home that is kept,
// `ALIVE`. One whose hooks do not fire, as where the run changed them, is judged by its
// transcript, begun, and its parent's word of it alone.
func (b *agyBrain) works(c agyChild) (bool, error) { return b.worksPast(c, map[string]bool{}) }

// worksPast is works, for a sub-agent of those in past.
func (b *agyBrain) worksPast(c agyChild, past map[string]bool) (bool, error) {
	if c.killed || past[c.id] {
		return false, nil
	}
	past[c.id] = true
	said, at, err := b.state.said(c.id)
	switch {
	case err != nil:
		return false, err
	case at.IsZero():
		if _, old := b.known[c.id]; old {
			return false, nil
		}
		if _, err = os.Lstat(agyKept(b.dir, c.id).transcript()); err == nil {
			return !c.toldSince(c.at), nil
		}
		return time.Since(c.at) < agyBegins, nil
	case said.Asking || said.Refused:
		return true, nil
	}
	conv := b.conversation(c.id)
	waiting, err := conv.kept.waiting()
	switch {
	case err != nil:
		return false, err
	case agyOpens(waiting):
		return true, nil
	case said.Idle:
		return time.Since(at) < agyTells && !c.toldSince(at), nil
	}
	if err = conv.read(); err != nil {
		return false, err
	}
	for _, t := range conv.running() {
		if !t.daemon && !t.over(waiting) {
			return true, nil
		}
	}
	return b.anyWorks(conv.kept, past)
}

// anyWorks reports whether a sub-agent the conversation kept started is at work, but one in
// past.
func (b *agyBrain) anyWorks(kept agyKeptDir, past map[string]bool) (bool, error) {
	children, err := kept.children()
	for _, c := range children {
		if err != nil {
			break
		}
		var works bool
		if works, err = b.worksPast(c, past); works {
			return true, nil
		}
	}
	return false, err
}

// each hands see every sub-agent under the conversation kept, theirs too, each once, until it
// answers true. NONE THAT WAS KILLED: no request of its is answered, and agy ends its
// commands with it (measured on 1.5.30 and 1.6.5).
func (b *agyBrain) each(kept agyKeptDir, see func(agyChild) (bool, error)) (bool, error) {
	seen := map[string]bool{}
	for under := []agyKeptDir{kept}; len(under) > 0; under = under[1:] {
		children, err := under[0].children()
		if err != nil {
			return false, err
		}
		for _, c := range children {
			if c.killed || seen[c.id] {
				continue
			}
			seen[c.id] = true
			if found, err := see(c); found || err != nil {
				return found, err
			}
			under = append(under, agyKept(b.dir, c.id))
		}
	}
	return false, nil
}

// asking reports whether a request of a sub-agent under the conversation kept has no answer
// yet.
func (b *agyBrain) asking(kept agyKeptDir) (bool, error) {
	return b.each(kept, func(c agyChild) (bool, error) {
		said, _, err := b.state.said(c.id)
		if err != nil || !said.Asking {
			return false, err
		}
		conv := b.conversation(c.id)
		if err = conv.read(); err != nil {
			return false, err
		}
		return conv.unanswered(said), nil
	})
}

// toldSince reports whether c's parent has had word of c's end since at, handed to it
// already or not.
func (c agyChild) toldSince(at time.Time) bool {
	files, err := os.ReadDir(c.parent.messages())
	if err != nil {
		return false
	}
	return slices.ContainsFunc(files, func(file os.DirEntry) bool {
		written, err := file.Info()
		if err != nil || written.ModTime().Before(at) || !written.Mode().IsRegular() {
			return false
		}
		m, ok := readAgyMessage(filepath.Join(c.parent.messages(), file.Name()))
		return ok && c.tells(m)
	})
}
