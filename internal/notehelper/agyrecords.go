package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// WHAT A RUN'S STREAM LEAVES OUT, written on once Antigravity CLI is gone
// (-adapter agy-records). agy streams the main agent's steps alone, in order and none past
// the first still running, so a command or a job left running keeps back every later step,
// the answer among them; and it says nowhere what a sub-agent asked (measured on 1.5.30 and
// 1.6.4). Each conversation's transcript has them all. THE STEPS ARE WRITTEN AS THE STREAM
// WOULD HAVE THEM, so internal/sandbox/executor reads one form, under an event of ours, so a
// kept stream tells agy's own from these. A sub-agent's go without its words and what its
// tools were given and printed: they are counted, never shown.

// The events the records are written under: a step, the sub-agents whose end the main agent
// never read of, and how the run was ended with what it left running.
const (
	agyStepEvent   = "crewlet.step"
	agyAgentsEvent = "crewlet.agents"
	agyOverEvent   = "crewlet.over"
)

// The marks internal/sandbox/executor reads of a record that could not be read
// (unreadRecordMark) and of a request with no answer as the run ended (unansweredMark).
const (
	recordUnreadMark = `{"type":"crewlet.record_unread"}`
	unansweredMark   = `{"type":"crewlet.request_unanswered"}`
)

// agyStreamed is a step as Antigravity CLI streams one, of the fields
// internal/sandbox/executor's agyStep reads.
type agyStreamed struct {
	Conversation string            `json:"conversation_id"`
	Index        int               `json:"step_index"`
	State        string            `json:"state"`
	Type         string            `json:"step_type"`
	Text         string            `json:"text_delta,omitempty"`
	Tool         string            `json:"tool_name,omitempty"`
	Info         *agyStreamedTool  `json:"tool_info,omitempty"`
	Usage        *agyStreamedUsage `json:"usage,omitempty"`
}

type agyStreamedTool struct {
	Name       string                     `json:"name"`
	Parameters map[string]json.RawMessage `json:"parameters,omitempty"`
	Output     string                     `json:"output,omitempty"`
	Error      *agyStreamedError          `json:"error,omitempty"`
}

type agyStreamedError struct {
	Message string `json:"message"`
}

type agyStreamedUsage struct {
	Input     int `json:"input_tokens"`
	Output    int `json:"output_tokens"`
	CacheRead int `json:"cache_read_tokens"`
}

// The stream's states of a step: one that runs, one that is done, and one that failed.
const (
	agyActive = "ACTIVE"
	agyDone   = "DONE"
	agyFailed = "ERROR"
)

// streamed is the step s of the call it answers, nil for none, as the stream states it;
// false for one whose stream step says nothing, as of a message handed to the agent.
func (s agyLine) streamed(conversation string, of *agyCall) (agyStreamed, bool) {
	step := agyStreamed{Conversation: conversation, Index: s.Index, State: agyDone}
	switch {
	case s.Status == agyRunning:
		step.State = agyActive
	case s.Status == agyWhole, s.Status == agyCanceled && s.Type == agyStepped:
	default:
		step.State = agyFailed
	}
	switch s.Type {
	case agyReplied, agySummarised:
		step.Type, step.Text = "agent_response", s.Content
		if s.Type == agySummarised {
			step.Type, step.Text = "checkpoint", ""
		}
		step.Usage = &agyStreamedUsage{Input: s.Input, Output: s.Output, CacheRead: s.CacheRead}
	case agyRefusal:
		step.Type = "error_message"
	case agyAsked:
		step.Type = "user_input"
	case agyStepped:
		step.call(of)
		switch step.State {
		case agyDone:
			step.Info.Output = agyPrinted(s.Content)
		case agyFailed:
			step.Info.Error = &agyStreamedError{Message: s.Error}
		}
	default:
		return step, false
	}
	return step, true
}

// call has the step be of the call, nil for one nothing names.
func (s *agyStreamed) call(of *agyCall) {
	s.Type, s.Info = "tool", &agyStreamedTool{}
	if of == nil {
		return
	}
	if of.Name == agySpawnTool {
		s.Type = "subagent"
	}
	s.Tool, s.Info.Name = of.Name, of.Name
	s.Info.Parameters = make(map[string]json.RawMessage, len(of.Args))
	for name, given := range of.Args {
		s.Info.Parameters[name] = agyShown(given)
	}
}

// agyShownRunes is how many characters of a text among a call's arguments agy's stream
// shows, an ellipsis for the rest (measured on 1.5.30 and 1.6.4).
const agyShownRunes = 512

// agyShown is a call's argument as the stream shows one: each text in it cut.
func agyShown(given json.RawMessage) json.RawMessage {
	var value any
	if len(given) <= agyShownRunes || json.Unmarshal(given, &value) != nil {
		return given
	}
	shown, _ := json.Marshal(agyCut(value)) // read from JSON, so it is written as it
	return shown
}

// agyCut is value with each text in it cut to [agyShownRunes].
func agyCut(value any) any {
	switch v := value.(type) {
	case string:
		if text := []rune(v); len(text) > agyShownRunes {
			return string(text[:agyShownRunes]) + "…"
		}
	case []any:
		for i := range v {
			v[i] = agyCut(v[i])
		}
	case map[string]any:
		for name := range v {
			v[name] = agyCut(v[name])
		}
	}
	return value
}

// agyPrinted is what a step's tool printed: its content past the two times agy opens it with.
func agyPrinted(content string) string {
	for _, stamp := range []string{"Created At: ", "Completed At: "} {
		if strings.HasPrefix(content, stamp) {
			_, content, _ = strings.Cut(content, "\n")
		}
	}
	return content
}

// agyStream is what a run's stream has of its main agent's steps: the conversation it is,
// and which steps it showed the start and the end of.
type agyStream struct {
	root         string
	begun, ended map[int]bool
}

// agyStepHead finds a step's index and state in the head of its line.
var agyStepHead = regexp.MustCompile(`"step_index":(\d+),"state":"([A-Z]+)"`)

// readAgyStream reads the stream at path, a line too long to be read whole by its head.
func readAgyStream(path string) (agyStream, error) {
	shown := agyStream{begun: map[int]bool{}, ended: map[int]bool{}}
	tail := &recordTail{path: path, long: func(head, _ []byte) {
		if at := agyStepHead.FindSubmatch(head); at != nil {
			index, _ := strconv.Atoi(string(at[1]))
			shown.step(index, string(at[2]))
		}
	}}
	err := tail.read(func(line []byte) {
		var e struct {
			Event        string       `json:"event"`
			Conversation string       `json:"conversation_id"`
			Step         *agyStreamed `json:"step_update"`
		}
		switch {
		case json.Unmarshal(line, &e) != nil:
		case e.Event == "init":
			shown.root = cmp.Or(e.Conversation, shown.root)
		case e.Event == "step_update" && e.Step != nil:
			shown.step(e.Step.Index, e.Step.State)
		}
	})
	return shown, err
}

// step keeps that the stream showed the step at index in state.
func (a agyStream) step(index int, state string) {
	if state == agyActive {
		a.begun[index] = true
	} else {
		a.ended[index] = true
	}
}

// runAgyRecords writes what the stream (-stream) of the run whose hooks kept -state leaves
// out of its conversations in -dir to stdout, that stream.
func runAgyRecords(_ context.Context, f flags, _ io.Reader, stdout, stderr io.Writer, _ func(string) string) int {
	if f.state == "" || f.dir == "" || f.stream == "" {
		fmt.Fprintln(stderr, "notehelper: agy-records takes -state, the run's state directory, -dir, Antigravity CLI's "+
			"conversations, and -stream, the run's stream")
		return exitUsage
	}
	shown, err := readAgyStream(f.stream)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: the run's stream could not be read: %v\n", err)
		return exitError
	}
	brain, err := openAgyBrain(f.dir, agyState(f.state))
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: %v\n", err)
		return exitError
	}
	r := agyRecords{brain: brain, shown: shown, out: stdout, past: map[string]bool{}}
	if shown.root != "" {
		r.main()
	}
	r.over()
	if r.failed != nil {
		fmt.Fprintf(stderr, "notehelper: the run's records could not be written whole: %v\n", r.failed)
		return exitError
	}
	return exitDone
}

// agyRecords writes the records of one run.
type agyRecords struct {
	brain *agyBrain
	shown agyStream
	out   io.Writer
	past  map[string]bool // the conversations written
	// waits is whether a request had no answer, unread whether a conversation could not be
	// read, and failed the first write that did not go through.
	waits, unread bool
	failed        error
}

// says writes one line, v's JSON.
func (r *agyRecords) says(v any) {
	line, err := json.Marshal(v)
	if err == nil {
		_, err = r.out.Write(append(line, '\n'))
	}
	r.failed = cmp.Or(r.failed, err)
}

// agyStepLine is the line of [agyStepEvent].
type agyStepLine struct {
	Event string      `json:"event"`
	Step  agyStreamed `json:"step_update"`
}

// main writes the main agent's steps the stream has not, then every sub-agent's.
func (r *agyRecords) main() {
	conv := r.brain.conversation(r.shown.root)
	conv.each = func(s agyLine, of *agyCall) {
		step, ok := s.streamed(r.shown.root, of)
		if ok && !r.shown.ended[step.Index] && (step.State != agyActive || !r.shown.begun[step.Index]) {
			r.says(agyStepLine{Event: agyStepEvent, Step: step})
		}
	}
	conv.ended = func(t agyTask, result string) {
		if r.shown.ended[t.step] {
			return
		}
		step := agyStreamed{Conversation: r.shown.root, Index: t.step, State: agyDone}
		step.call(t.of)
		step.Info.Output = result
		r.says(agyStepLine{Event: agyStepEvent, Step: step})
	}
	r.reads(conv, r.shown.root)
	r.agents(conv)
	if r.waits {
		r.write(unansweredMark)
	}
	if r.unread {
		r.write(recordUnreadMark)
	}
}

// write writes one line as it stands.
func (r *agyRecords) write(line string) {
	_, err := io.WriteString(r.out, line+"\n")
	r.failed = cmp.Or(r.failed, err)
}

// reads reads the conversation id to its end, and then each of its sub-agents' the same.
func (r *agyRecords) reads(conv *agyConversation, id string) {
	r.past[id] = true
	said, at, err := r.brain.state.said(id)
	if err = cmp.Or(err, conv.read()); err != nil {
		r.unread = true
		return
	}
	r.waits = r.waits || !at.IsZero() && conv.unanswered(said)
	children, err := conv.kept.children()
	r.unread = r.unread || err != nil
	for _, c := range children {
		if r.past[c.id] {
			continue
		}
		sub := r.brain.conversation(c.id)
		sub.each = func(s agyLine, of *agyCall) {
			if step, ok := s.streamed(c.id, of); ok {
				r.says(agyStepLine{Event: agyStepEvent, Step: step.counted()})
			}
		}
		r.reads(sub, c.id)
	}
}

// counted is the step without its words, and what its tool was given and printed.
func (s agyStreamed) counted() agyStreamed {
	s.Text = ""
	if s.Info != nil {
		s.Info = &agyStreamedTool{Name: s.Info.Name, Error: s.Info.Error}
	}
	return s
}

// agyUnheard is a sub-agent whose end its main agent never read of, and whether it was at
// work still.
type agyUnheard struct {
	ID      string `json:"id"`
	Working bool   `json:"working,omitempty"`
}

// agents writes which of the main agent's sub-agents it never heard from. NOT ONE IT KILLED,
// whose answer it did not wait for, nor one of an earlier run's this one gave nothing to do.
func (r *agyRecords) agents(conv *agyConversation) {
	children, err := conv.kept.children()
	r.unread = r.unread || err != nil
	var unheard []agyUnheard
	for _, c := range children {
		if c.killed {
			continue
		}
		works, err := r.brain.works(c)
		said, at, serr := r.brain.state.said(c.id)
		r.unread = r.unread || err != nil || serr != nil
		_, earlier := r.brain.known[c.id]
		if works || !conv.heard(c.id) && (!earlier || !at.IsZero()) {
			unheard = append(unheard, agyUnheard{ID: c.id, Working: works && !said.Idle})
		}
	}
	if len(unheard) > 0 {
		r.says(struct {
			Event  string       `json:"event"`
			Agents []agyUnheard `json:"agents"`
		}{Event: agyAgentsEvent, Agents: unheard})
	}
}

// over writes how the run ended, where its stop ended it or it left something running: off
// what the stop found ([agyState.left]), or, of a run agy ended by itself, what its main
// agent's last rest had left, a daemon or the job that wakes one.
func (r *agyRecords) over() {
	s, line := r.brain.state, struct {
		Event   string `json:"event"`
		Stopped bool   `json:"stopped,omitempty"`
		agyLeft
	}{Event: agyOverEvent}
	if line.Stopped = readAgyFile(s.left(), &line.agyLeft); !line.Stopped {
		var rest agyRest
		if !readAgyFile(s.rest(), &rest) {
			return
		}
		line.agyLeft = rest.Left
	}
	if line.Stopped || len(line.Shells)+len(line.Scheduled) > 0 {
		r.says(line)
	}
}
