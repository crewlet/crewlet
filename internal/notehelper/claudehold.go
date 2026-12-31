package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
)

// claudeStream is what a Claude Code run's own stream (-stream, its stream-json
// with --include-hook-events) says that its Stop hook acts on, read on from
// where it last stopped: the background work as it stands, which goes on being
// listed while the hook waits, and what of it ended with its agent still to be
// told; every agent's model requests, which the run's cap counts together; and what
// the other hooks of this Stop did, since the harness starts them all at once and
// hands their answers over only once every one returned (measured on 2.1.310 and
// 2.1.358).
type claudeStream struct {
	mu   sync.Mutex
	tail *recordTail

	// answered is every agent's requests, by the id of the message that answered
	// each, and nameless how many a line answered that names none.
	answered map[string]bool
	nameless int

	// tasks is the last list of background work, and known every piece the stream
	// ever named, true for one whose end the harness tells its agent of.
	tasks []claudeTask
	known map[string]bool
	// untold is each piece of the main agent's that ended since its last request
	// went out, oldest first ([claudeStream.hears]). A sub-agent's own shell is
	// told of to that sub-agent alone, one that has finished too, which then works
	// again (measured on 2.1.310 and 2.1.358): so calls is the calls sub-agents
	// made, by which the stream names what each started, and theirs those pieces.
	untold        []string
	calls, theirs map[string]bool

	// The hooks of the last Stop: those that started and have not answered (this
	// one among them, which never has), and what the answered ones did. over is
	// that the Stop is an earlier one, its agent's next step or its result being
	// on the stream since.
	started map[string]bool
	stop    claudeStop
	over    bool
	// told is how many of the Stop's blocks its agent was told of, and blocks how
	// many of them an answered hook gave: one more told is a hook's that sends no
	// events, as a `prompt` or an `agent` one, and none of the run's own.
	told, blocks int
	// row is how many Stops in a row before this one a hook that is none of the
	// run's own kept from ending the turn, and silent whether in the last of them
	// that was one that sends no events.
	row    int
	silent bool
}

// claudeStop is what the other hooks of one Stop did: whether one handed its
// agent more to do, whether one that is none of the run's own did, and whether
// one ended the turn for good.
type claudeStop struct{ handed, foreign, ended bool }

// claudeTask is one piece of background work: as the Stop's input lists it (id,
// type, command) and as the stream does (task_id, task_type).
type claudeTask struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	Command     string `json:"command"`
	TaskID      string `json:"task_id"`
	TaskType    string `json:"task_type"`
	Description string `json:"description"`
	// Ambient is the harness's own housekeeping, a memory pass say, which only the
	// stream tells from work: it holds no run, and nobody is told of its end.
	Ambient bool `json:"ambient"`
}

// id is the one name both lists know t by.
func (t claudeTask) id() string { return t.ID + t.TaskID }

// shell reports whether t is a command, as a monitor's is: the stream lists one as
// that, and the input as `shell` on 2.1.310 and as `monitor` on 2.1.358.
func (t claudeTask) shell() bool {
	return t.Type == "shell" || t.Type == "monitor" && t.Command != "" || t.TaskType == "local_bash"
}

// held is t as the hold route takes it. A kind that is no shell holds the run as
// a sub-agent does, as the run's script reads one (internal/sandbox/executor's
// claudeOver).
func (t claudeTask) held() heldWork {
	w := heldWork{ID: t.id(), Kind: "subagent", Name: t.Command}
	if t.shell() {
		w.Kind = "shell"
	}
	if w.Name == "" {
		w.Name = t.Description
	}
	w.Name = holdName(w.Name)
	return w
}

func newClaudeStream(path string) *claudeStream {
	s := &claudeStream{started: map[string]bool{}, known: map[string]bool{}, answered: map[string]bool{},
		calls: map[string]bool{}, theirs: map[string]bool{}}
	s.tail = &recordTail{path: path, bound: engineLineBytes, long: s.long}
	return s
}

// read takes in what the stream says since the last read.
func (s *claudeStream) read() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tail.read(s.line)
}

// made is [capSteps]'s count: every agent's requests the stream shows, over all the
// run's turns, as internal/sandbox/executor's claudeEvents.Requests counts them. It
// shows one as it is answered, so none counted is still under way.
func (s *claudeStream) made() (int, bool, error) {
	if err := s.read(); err != nil {
		return 0, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.answered) + s.nameless, false, nil
}

// waits is the ids of what ended with its agent not told yet ([claudeStream.untold]).
func (s *claudeStream) waits() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.untold)
}

// others is what the Stop's other hooks did so far, and how many still run.
func (s *claudeStream) others() (did claudeStop, running int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.did(), max(len(s.started)-1, 0)
}

// did is what the Stop's other hooks did, those that send no events among them.
func (s *claudeStream) did() claudeStop {
	did := s.stop
	if s.told > s.blocks {
		did.handed, did.foreign = true, true
	}
	return did
}

// blocked is how many Stops in a row before this one were kept from ending the
// turn by a hook that is none of the run's own, and whether the last was by one
// that sends no events, whose answer nothing says is still to come.
func (s *claudeStream) blocked() (row int, silent bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.row, s.silent
}

// work is what still runs: the stream's last list, a shell under the command the
// Stop's input names it by, and what that input lists and the stream never named.
func (s *claudeStream) work(stop []claudeTask) []heldWork {
	s.mu.Lock()
	defer s.mu.Unlock()
	named := map[string]string{}
	for _, t := range stop {
		named[t.id()] = t.held().Name
	}
	work := []heldWork{}
	for _, t := range s.tasks {
		w := t.held()
		if name := named[w.ID]; name != "" {
			w.Name = name
		}
		w.Wakes = t.shell() && s.theirs[w.ID]
		if w.ID != "" && !t.Ambient {
			work = append(work, w)
		}
	}
	for _, t := range s.unnamed(stop) {
		work = append(work, t.held())
	}
	return work
}

// unnamed is what the Stop's input lists and the stream never named: its line is
// still to come, or its kind is one the stream leaves out. It stands as the input
// has it until the stream says it ended. Were that never said, the agent is asked
// at the engine's next check, and the Stop after that lists what runs afresh.
func (s *claudeStream) unnamed(stop []claudeTask) []claudeTask {
	return slices.DeleteFunc(slices.Clone(stop), func(t claudeTask) bool {
		_, known := s.known[t.id()]
		return known || t.id() == ""
	})
}

// missing is how many pieces of stop the stream never named.
func (s *claudeStream) missing(stop []claudeTask) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.unnamed(stop))
}

// ends takes in that a piece ended, which its harness tells the agent whose call
// started it.
func (s *claudeStream) ends(id, call string) {
	if s.known[id] && !s.calls[call] && !slices.Contains(s.untold, id) {
		s.untold = append(s.untold, id)
	}
}

// hears takes in that the main agent's next request goes out, which hands it every
// end so far: with a tool's results, whose hooks answered, or as the turn the
// harness opens on them, one for all. A BLOCK'S TURN HANDS OVER NONE until it asks
// for a tool, or is over (2.1.310 and 2.1.358, each case).
func (s *claudeStream) hears() { s.untold = nil }

// agents reports whether a sub-agent works in the background.
func (s *claudeStream) agents() bool {
	return slices.ContainsFunc(s.tasks, func(t claudeTask) bool { return !t.shell() && !t.Ambient })
}

// claudeLine is the part of a stream line read.
type claudeLine struct {
	Type    string  `json:"type"`
	Subtype string  `json:"subtype"`
	Parent  *string `json:"parent_tool_use_id"`
	Message struct {
		ID      string          `json:"id"`
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Tasks []claudeTask `json:"tasks"`
	// TaskID, Ambient and Call, the tool call that started it, are of a task's start
	// and its end (`task_started`, `task_notification`).
	TaskID  string `json:"task_id"`
	Ambient bool   `json:"ambient"`
	Call    string `json:"tool_use_id"`

	Event  string `json:"hook_event"`
	Hook   string `json:"hook_id"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
	Exit   int    `json:"exit_code"`
}

// calls is the ids of the tool calls l makes.
func (l claudeLine) calls() (ids []string) {
	var content []struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	}
	_ = json.Unmarshal(l.Message.Content, &content) // a message of plain text makes none
	for _, c := range content {
		if c.Type == "tool_use" {
			ids = append(ids, c.ID)
		}
	}
	return ids
}

// claudeBatchEvent is the harness's hook event after a step's tool calls, before the
// request that hands on their results.
const claudeBatchEvent = "PostToolBatch"

// claudeBlockTold begins what the agent is told of each Stop hook that blocked, on
// the stream as the block is given and once for each.
const claudeBlockTold = "Stop hook feedback:\n"

// tellsBlock reports whether l is that message.
func (l claudeLine) tellsBlock() bool {
	var content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	return json.Unmarshal(l.Message.Content, &content) == nil && len(content) > 0 &&
		content[0].Type == "text" && strings.HasPrefix(content[0].Text, claudeBlockTold)
}

func (s *claudeStream) line(raw []byte) {
	var l claudeLine
	if json.Unmarshal(raw, &l) != nil {
		return
	}
	switch {
	case l.Type == "assistant":
		if l.Message.Model != claudeSynthetic {
			s.answers(l.Message.ID)
		}
		if l.Parent == nil {
			s.over = true
			break
		}
		for _, id := range l.calls() {
			s.calls[id] = true
		}
	case l.Type == "user" && l.Parent == nil && l.tellsBlock():
		s.told++
	case l.Type == "user" && l.Parent == nil:
		s.hears()
	case l.Type == "result":
		s.over = true
		s.stop, s.row, s.told, s.blocks = claudeStop{}, 0, 0, 0
	case l.Type != "system":
	case l.Subtype == "init":
		s.over = true
		s.hears()
	case l.Subtype == "background_tasks_changed":
		s.tasks = l.Tasks
		for _, t := range l.Tasks {
			s.known[t.id()] = t.id() != "" && !t.Ambient
		}
	case l.Subtype == "task_started" && s.calls[l.Call]:
		s.theirs[l.TaskID] = true
	case l.Subtype == "task_notification":
		// THE END OF ONE NO LIST NAMED is said here all the same.
		if _, known := s.known[l.TaskID]; !known {
			s.known[l.TaskID] = !l.Ambient
		}
		s.ends(l.TaskID, l.Call)
	case l.Event == claudeBatchEvent && l.Subtype == "hook_response":
		// WITH A SUB-AGENT AT WORK these may be the hooks after its step, which the
		// line does not say.
		if !s.agents() {
			s.hears()
		}
	case l.Event != claudeFinishEvent:
	case l.Subtype == "hook_started":
		if s.over {
			if s.silent = s.told > s.blocks; s.did().foreign {
				s.row++
			} else {
				s.row = 0
			}
			s.started, s.stop, s.over = map[string]bool{}, claudeStop{}, false
			s.told, s.blocks = 0, 0
		}
		s.started[l.Hook] = true
	case l.Subtype == "hook_response" && s.started[l.Hook]:
		// AN EARLIER STOP'S HOOK that answers late, one that runs on in the
		// background, is none of this Stop's.
		delete(s.started, l.Hook)
		handed, blocks, ended := claudeHandsOver(l.Stdout, l.Exit)
		if blocks {
			s.blocks++
		}
		s.stop.handed = s.stop.handed || handed
		s.stop.ended = s.stop.ended || ended
		s.stop.foreign = s.stop.foreign || handed && !claudeOwnHook(l.Stdout, l.Stderr)
	}
}

// claudeSynthetic is the model of a message Claude Code wrote itself, which
// answers no request.
const claudeSynthetic = "<synthetic>"

// answers counts the request a message under id answered. A LINE A BLOCK: a message
// of several is several lines under one id, beside other agents'.
func (s *claudeStream) answers(id string) {
	if id == "" {
		s.nameless++
		return
	}
	s.answered[id] = true
}

// long takes in a line past the bound off its ends: a hook that printed as much
// answered, and blocks only by its status, since no answer that size is one. An
// assistant's answers the request its id names, and a user's is a tool's results.
func (s *claudeStream) long(head, tail []byte) {
	names := func(word string) bool {
		return bytes.Contains(head, []byte(word)) || bytes.Contains(tail, []byte(word))
	}
	switch {
	case names(`"subtype":"hook_response"`):
		_, rest, _ := bytes.Cut(head, []byte(`"hook_id":"`))
		id, _, _ := bytes.Cut(rest, []byte(`"`))
		if !s.started[string(id)] {
			return
		}
		delete(s.started, string(id))
		if bytes.Contains(tail, []byte(`"exit_code":2,`)) {
			s.stop.handed, s.stop.foreign = true, true
			s.blocks++
		}
	case names(`"text":"Stop hook feedback:\n`) && !names(`"tool_result"`):
		s.told++
	case names(`"type":"assistant"`):
		_, rest, _ := bytes.Cut(head, []byte(`"id":"`))
		id, _, _ := bytes.Cut(rest, []byte(`"`))
		s.answers(string(id))
		s.over = s.over || !names(`"parent_tool_use_id":"`)
	case names(`"type":"user"`) && !names(`"parent_tool_use_id":"`):
		s.hears()
	}
}

// claudeHandsOver reports whether a Stop hook that printed stdout and left with
// exit gave its agent more to do (a block, or context, which goes on the turn as
// a block does), whether that was a block, and whether it ended the turn for good
// (`continue: false`).
func claudeHandsOver(stdout string, exit int) (handed, blocks, ended bool) {
	var answer struct {
		Decision string `json:"decision"`
		Continue *bool  `json:"continue"`
		Output   struct {
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if json.Unmarshal([]byte(stdout), &answer) != nil {
		return exit == 2, exit == 2, false
	}
	blocks = exit == 2 || answer.Decision == "block"
	return blocks || answer.Output.Context != "", blocks, answer.Continue != nil && !*answer.Continue
}

// claudeOwnHook reports whether a hook's answer is one of the run's own: the
// bridge's, by the token each hands with its notes
// (internal/sandbox/executor's claudeTakeToken), or this program's, by its name
// before what it says.
func claudeOwnHook(stdout, stderr string) bool {
	return strings.Contains(stdout, "[crewlet take ") || strings.HasPrefix(stderr, "notehelper: ")
}

// errHookLets ends the ask of a hook that is to let its harness go on: Claude
// Code itself tells its agent of what ended, and hands it what another hook
// answered, as Antigravity CLI hands it a message of a command's ([agyWatch.asked])
// and Grok Build opens a turn on each end ([grokWatch.asked]), but each only once
// the hook returns.
var errHookLets = errors.New("the harness has something of its own to tell its agent")

// doLet is the word of an ask [errHookLets] ended: never the engine's.
const doLet = "let"

// claudeLook is what still runs of stop, the work the Stop's input lists, until an
// end waits to be told or another hook handed something over ([errHookLets]). For an
// agent too short of steps to hear of an end (short), each is reported untold
// instead, for the engine to judge. It says once that some of stop is on no list of
// the stream's.
func claudeLook(s *claudeStream, stop []claudeTask, short func(context.Context) bool, logger *log.Logger) hookLook {
	said := false
	return func(ctx context.Context) ([]heldWork, error) {
		if err := s.read(); err != nil {
			return nil, err
		}
		waits := s.waits()
		tells := len(waits) > 0 && !short(ctx)
		if did, _ := s.others(); tells || did.handed || did.ended {
			return nil, errHookLets
		}
		if unnamed := s.missing(stop); unnamed > 0 && !said {
			said = true
			logger.Printf("claude-hook: %d of the %d pieces of background work Claude Code hands its hook are not "+
				"on its stream (yet); they hold the run as the hook was handed them", unnamed, len(stop))
		}
		work := s.work(stop)
		for _, id := range waits {
			work = append(work, heldWork{ID: id, untold: true})
		}
		return work, nil
	}
}
