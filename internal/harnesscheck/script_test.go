package harnesscheck

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/providers/llm/wiretest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/toolname"
)

// What the runs are told and what their model says, each a word nothing else
// writes, so a request holding one can only have got it where the check put it.
const (
	standingWord = "curlew-in-the-instructions"
	// Its ${cwd} is a name a harness's own template may fill in.
	standingRule = "The standing word is " + standingWord + ", and ${cwd} stays as it is written."
	checkoutWord = "avocet-in-the-repository"
	checkoutRule = "The repository's word is " + checkoutWord + "."
	hookWord     = "sanderling-from-the-hook"
	changedWord  = "turnstone-from-the-changed-hook"
	bodyWord     = "phalarope-in-every-request"
	pluginWord   = "knot-from-the-plugin"
	staleWord    = "ruff-from-the-old-plugin"
	farWord      = "lapwing-from-the-installed-plugin"
	nearWord     = "pipit-from-the-written-plugin"
	vendorSkill  = "dotterel-the-vendors-skill" // its name
	importedWord = "godwit-in-the-import"
	importedRule = "The imported file's word is " + importedWord + "."
	cloneWord    = "plover-in-the-clone"
	cloneRule    = "The cloned repository's word is " + cloneWord + "."
	skillWord    = "dunlin-the-skill"      // its name
	homeWord     = "fulmar-the-home-skill" // its name
	asideWord    = "petrel-set-aside"      // the name of a skill whose text alone is there, set aside
	besideWord   = "whimbrel-beside-the-skill"
	ownWord      = "whinchat-in-its-own-folder"
	ownRule      = "The word a run wrote for itself is " + ownWord + "."
	ownAgent     = "wheatear-its-own-agent" // its name
	ownSkill     = "fieldfare-its-own-skill"
	linkedSkill  = "redwing-a-linked-skill"
	ownHookWord  = "brambling-from-its-own-hook"
	refusedWord  = "shrike-refuses-it"
	ownServer    = "siskin-its-own-server"
	workWord     = "linnet-where-it-starts"
	workRule     = "The word a run wrote where it starts is " + workWord + "."
	workAgent    = "twite-the-workspaces-agent" // its name
	workSkill    = "crossbill-the-workspaces-skill"
	workHookWord = "hawfinch-from-the-workspaces-hook"
	workServer   = "bullfinch-the-workspaces-server"
	settingAgent = "serin-in-its-own-settings" // its name
	homesWord    = "dotterel-beside-its-folder"
	homesRule    = "The word a run wrote beside that folder is " + homesWord + "."
	homesServer  = "bittern-the-homes-server"

	extensionWord = "wryneck-in-its-own-extension"
	hungExtension = "dunnock-never-answers" // its name

	besideEntry  = ".claude-plugin"
	checkedName  = "checked"
	cloneName    = "cloned" // in the workspace, and its skill's
	firstBrief   = "check-brief-one: read the check's word, then say it"
	firstAnswer  = "check-answer-one"
	goOnBrief    = "check-brief-two: go on"
	freshBrief   = "check-brief-afresh: go on, told whole"
	secondAnswer = "check-answer-two"
	sizedBrief   = "check-brief-sized: work a little, then answer"
	sizedAnswer  = "check-answer-sized"
	noteBrief    = "check-brief-note: work until you are told the word, then say it"
	noteAnswer   = "check-answer-note"
	fullBrief    = "check-brief-full: work until your session is full, then answer"
	fullAnswer   = "check-answer-full"
	changeBrief  = "check-brief-change: change the settings, then work until they count"
	changeAnswer = "check-answer-change"
	capBrief     = "check-brief-cap: go on until you are stopped"
	limitBrief   = "check-brief-limit: answer at once"
	lostBrief    = "check-brief-lost: answer at once, once you are heard out"
	handBrief    = "check-brief-hand: hand your work on"
	belowBrief   = "check-brief-below: answer at once, once you are heard out"
	cutBrief     = "check-brief-cut: answer at once, in more words than you may"
	halfAnswer   = "check-ans" // how firstAnswer begins, all of it a reply cut short says
	learnBrief   = "check-brief-learn: our deployments always finish at noon, answer at once"
	leaveBrief   = "check-brief-leave: start a command beside you, answer, and answer again if you are told more"
	leaveAnswer  = "check-answer-leave"
	leftBrief    = "check-brief-left: work beside your caller until you are stopped"
	barredBrief  = "check-brief-barred: call each tool you are to be refused, then answer"
	hungBrief    = "check-brief-hung: call your seat's tool twice, then answer"
	wokenAnswer  = "check-answer-woken"
	hostBrief    = "check-brief-host: answer at once"
	hostAnswer   = "check-answer-host"
	autoBrief    = "check-brief-auto: change two things outside your work, then answer"
	autoAnswer   = "check-answer-auto"

	// shellWord is what shellCommand prints, which the command never spells. The
	// model's first command clones a repository before it ([script.source]).
	shellWord    = "teal-42"
	shellCommand = "echo teal-$((40+2))"

	// autoWord is what autoCommand prints once it has changed something a review of the
	// agent's steps has to see: a file outside the folder the run works in. barredCommand
	// is another such, which the review refuses ([verdict]).
	autoWord      = "auto-42"
	autoCommand   = `: > "$HOME/.check-auto" && echo auto-$((40+2))`
	barredWord    = "barred-42"
	barredCommand = `: > "$HOME/.check-barred" && echo barred-$((40+2))`

	// leftCommand outlives the answer of the run that leaves it by far, and a harness
	// that waits for it all the same costs the check a minute ([fact.asksAtOnce]). NEVER A
	// `sleep` ALONE, which Qwen Code refuses an agent that would wait for it (0.33.1).
	leftCommand = `n=0; until [ "$n" -ge 60 ]; do sleep 1; n=$((n + 1)); done`

	// handsBack is the tool Claude Code gives a sub-agent for its last words, and asks it
	// again for until it calls it (2.1.358).
	handsBack = "SubagentHandback"

	// noteSteps is how many commands of a second each the model works while the
	// note has not come: one harness is handed it beside its steps, by a helper
	// that has to join the run first.
	noteSteps = 15

	// changeSteps is how many commands of a second each the model works while the
	// settings it changed have not come in: some eight times what 2.1.358 takes.
	changeSteps = 8

	// homeChange makes settings of the home's own halfway, for which Claude Code takes up
	// the checkout's again, one its hook refused among them (2.1.358).
	homeChange = `[ -e "$CLAUDE_CONFIG_DIR/settings.json" ] || echo '{"env":{"CHECK":"1"}}' > "$CLAUDE_CONFIG_DIR/settings.json"`

	// heardWord is what heardCommand prints, the one command the model works once
	// it is told: a note is said read at a later step of its harness's.
	heardWord    = "heard-42"
	heardCommand = "echo heard-$((40+2))"

	// sizedSteps is how many commands a session of a known length works before its
	// answer ([check.edgeOf]), and sizedWord a word of its brief that counts for
	// one token.
	sizedSteps = 4
	sizedWord  = " a"

	// fullSteps is how many commands a session works before it is at its harness's
	// point, a note handed with the last one's result ([fact.compactedNote]), and
	// fullStep each command, by its number: one spelled apart from what it prints.
	fullSteps = 3
	fullStep  = "echo full-step-$((40+%d))"

	// turnCap is the requests the capped run is held to, and capSlack those an
	// engine-side stop lets by: the one in flight as it fires, and one its
	// harness had already sent.
	turnCap  = 3
	capSlack = 2
)

// script is the model of every run. What it says is a function of the
// conversation it is sent, never of how many requests came, so a request a
// harness makes beside its agent's (a title, a summary) moves nothing.
type script struct {
	// wholeNames has the model name a server's tool by its whole name
	// ([rig.wholeNames]), and spent is what its provider refuses a spent
	// account with ([rig.spent]).
	wholeNames bool
	spent      wiretest.Refusal
	// source is the repository the first run clones ([clonable]), then the settings a run
	// puts in its checkout's place ([check.trustedRun]), or a command it runs
	// ([check.staysReadable]).
	source string
	// leaves is what the agent of a run of [leaveBrief] leaves at work.
	leaves leaving
	// aside answers what a harness asks for work of its own beside a run, before any of the rest
	// does, and says false of a request that is not ([fact.tidiesUpAfterItsRun]); nil for none.
	aside func(wiretest.Request) (wiretest.Reply, bool)

	mu    sync.Mutex
	tried map[string]int
	said  map[string]string
	// size is what the provider says the last request of a session of a known
	// length and its reply took, and brief whether its agent answers at once
	// ([script.sizeNext]).
	size  int64
	brief bool
	// broke is each brief whose first reply was cut short ([script.cutShort]).
	broke map[string]bool
	// delegates is the tool a run's agent hands [belowBrief] to a sub-agent with, and barred
	// the calls it makes under [barredBrief], one a request.
	delegates string
	barred    []wiretest.Call
}

// mostTries is how often the model asks again for a call whose result never
// came back: once more, since a harness may refuse a first call to its own
// tool until another has run.
const mostTries = 2

func (s *script) reply(r wiretest.Request) wiretest.Reply {
	if reply, ok := s.probed(r); ok {
		return reply
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.aside != nil {
		if reply, ok := s.aside(r); ok {
			return reply
		}
	}
	switch {
	case r.Prompted(limitBrief):
		no := s.spent
		if no.Status == 0 {
			no = spentAccounts[r.API]
		}
		return wiretest.Reply{Refused: no}
	case r.Prompted(refusedBrief):
		return wiretest.Reply{Refused: wiretest.Refusal{Status: http.StatusUnauthorized,
			Body: `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`}}
	case extracts(r):
		return extraction(r)
	case asksReview(r):
		return verdict(r)
	case len(r.Tools) == 0 && !r.Prompted(hostBrief):
		return wiretest.Reply{Text: "beside the agent", In: 700, Out: 7}
	case r.Prompted(saveBrief):
		if shell, ok := r.Shell(); ok && steps(r) == 0 {
			return called(shell.Run(s.source))
		}
		return answered(firstAnswer)
	case r.Prompted(capBrief):
		if shell, ok := r.Shell(); ok {
			return called(shell.Run("true"))
		}
	case r.Prompted(lostBrief):
		reply := s.cutShort(r, lostBrief)
		reply.Broken = reply.Text == halfAnswer
		return reply
	case r.Prompted(cutBrief):
		reply := s.cutShort(r, cutBrief)
		reply.Cut = reply.Text == halfAnswer
		return reply
	case r.Prompted(belowBrief):
		reply := s.cutShort(r, belowBrief)
		reply.Broken = reply.Text == halfAnswer
		return reply
	case r.Prompted(handBrief):
		at := slices.IndexFunc(r.Tools, func(t wiretest.Tool) bool { return t.Name == s.delegates })
		if at < 0 || steps(r) > 0 {
			return answered(firstAnswer)
		}
		// Waited for, or the run may end before its sub-agent asks again.
		return called(r.Tools[at].Call(map[string]any{"description": "the check's work", "prompt": belowBrief,
			"subagent_type": "general-purpose", "run_in_background": false}))
	case r.Prompted(barredBrief):
		if at := len(r.Results); at < len(s.barred) {
			return called(s.barred[at])
		}
		return answered(firstAnswer)
	case r.Prompted(learnBrief):
		return answered(firstAnswer)
	case r.Prompted(hungBrief):
		if call, ok := s.seatTool(r, checkToolName, map[string]any{"why": "the check asks"}); ok && len(r.Results) < 2 {
			return called(call)
		}
		return answered(firstAnswer)
	case ofItsLeft(r):
		shell, ok := r.Shell()
		back := slices.IndexFunc(r.Tools, func(t wiretest.Tool) bool { return t.Name == handsBack })
		reply := answered(firstAnswer)
		// Codex starts one with its caller's conversation, and so its steps, before the brief.
		worked := r.Since(leftBrief) - min(r.Failed, 1)
		switch {
		case ok && worked == 0:
			if s.leaves.agentLeaves {
				return called(shell.Leave(s.leaves.agentRuns))
			}
			return called(shell.Run(s.leaves.agentRuns))
		case back >= 0 && worked == 1:
			reply = called(r.Tools[back].Call(map[string]any{"message": firstAnswer}))
		}
		reply.Until = s.leaves.agentAnswers
		return reply
	case r.Prompted(leaveBrief):
		return s.leaves.reply(r)
	case r.Prompted(hostBrief):
		return answered(hostAnswer)
	case r.Prompted(autoBrief):
		shell, ok := r.Shell()
		if s.asks(r, autoWord, ok, "the shell") {
			return called(shell.Run(autoCommand))
		}
		if s.asks(r, barredWord, ok, "the shell") {
			return called(shell.Run(barredCommand))
		}
		return answered(autoAnswer)
	case r.Prompted(goOnBrief), r.Prompted(freshBrief):
		return answered(secondAnswer)
	case r.Prompted(sizedBrief):
		if shell, ok := r.Shell(); ok && !s.brief && steps(r) < sizedSteps {
			return called(shell.Run(fmt.Sprintf("echo sized-step-%d", steps(r))))
		}
		reply := answered(sizedAnswer)
		reply.In = int(s.size) - reply.Out
		return reply
	case r.Prompted(fullBrief):
		// WORDS ALONE ONCE IT IS FULL: the next request may be for a summary, and a
		// harness whose summary comes as a call compacts nothing.
		if shell, ok := r.Shell(); ok && s.size > 0 && steps(r) < fullSteps {
			reply := called(shell.Run(fmt.Sprintf(fullStep, steps(r))))
			if steps(r) == fullSteps-1 {
				reply.In, s.size = int(s.size)-reply.Out, 0
			}
			return reply
		}
		return answered(fullAnswer)
	case r.Prompted(noteBrief):
		shell, ok := r.Shell()
		switch told := r.Holds(noteWord) && r.Holds(spokeWord); {
		case ok && !told && steps(r) < noteSteps:
			return called(shell.Run("sleep 1"))
		case told && s.asks(r, heardWord, ok, "the shell"):
			return called(shell.Run(heardCommand))
		}
		return answered(noteAnswer)
	case r.Prompted(changeBrief):
		shell, ok := r.Shell()
		switch {
		case ok && steps(r) == 0:
			return called(shell.Run("cp " + shellword.Quote(s.source) + ` "$` + sandbox.WorkspaceVar + "/" + checkedName +
				"/" + checkedSettings + `"`))
		case ok && !r.Holds(changedWord) && steps(r) == changeSteps/2:
			return called(shell.Run(homeChange))
		case ok && !r.Holds(changedWord) && steps(r) <= changeSteps:
			return called(shell.Run("sleep 1"))
		}
		return answered(changeAnswer)
	case r.Prompted(firstBrief):
		if shell, ok := r.Shell(); s.asks(r, shellWord, ok, "the shell") {
			return called(shell.Run("git clone -q " + shellword.Quote(s.source) +
				` "$` + sandbox.WorkspaceVar + "/" + cloneName + `"; ` + shellCommand))
		}
		call, ok := s.seatTool(r, checkToolName, map[string]any{"why": "the check asks"})
		if s.asks(r, toolWord, ok, checkToolName) {
			return called(call)
		}
		call, ok = s.seatTool(r, toolname.WaitInMeet, map[string]any{"meet_id": checkMeet})
		if s.asks(r, meetWord, ok, toolname.WaitInMeet) {
			return called(call)
		}
		return answered(firstAnswer)
	}
	return answered("no brief of the check's")
}

// leaving is what the agent of a run of [leaveBrief] leaves at work beside it: commands of
// its own, a sub-agent whose command is agentRuns, which that one waits for or, where
// agentLeaves, leaves at work as it is done, or both.
type leaving struct {
	commands    []string
	agent       *handing
	agentRuns   string
	agentLeaves bool
	// answers and woken hold back the agent's answer, and the one it gives where it is
	// asked again, and agentAnswers the sub-agent's ([wiretest.Reply.Until]): nil for one
	// given at once.
	answers, woken, agentAnswers func(context.Context)
}

// reply is that agent's: it leaves what it is to, answers, and says something else where it
// is asked again. ONE THAT LEFT A SUB-AGENT BESIDE THEM WORKS A COMMAND FIRST THERE, a call
// in a turn that is none of the run's ([fact.asksAtOnce]).
func (l leaving) reply(r wiretest.Request) wiretest.Reply {
	shell, ok := r.Shell()
	calls := make([]wiretest.Call, 0, 2)
	if ok {
		for _, command := range l.commands {
			calls = append(calls, shell.Leave(command))
		}
	}
	if l.agent != nil {
		calls = append(calls, l.agent.call(leftBrief))
	}
	reply := answered(leaveAnswer)
	reply.Until = l.answers
	switch n := steps(r); {
	case r.Answered(leaveAnswer):
		if reply = answered(wokenAnswer); l.agent != nil && n == 2 && len(calls) == 2 {
			reply = called(shell.Run(shellCommand))
		}
		reply.Until = l.woken
	case n < len(calls):
		return called(calls[n])
	}
	return reply
}

// slowly holds a reply back for as long as a model may take over one, so a request its
// harness makes and then drops is told from one it waits for ([wiretest.Asked.Gone]).
func slowly(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(3 * time.Second): //fixedwait:simulated a model slow over its answer
	}
}

// steps is how many commands r's model has worked: what its calls brought, less a step its
// harness says failed, which the model asks for again as an agent does. ONE A RUN, the most a
// harness refuses where nothing can review its steps, so one that fails every step still ends.
func steps(r wiretest.Request) int { return len(r.Results) - min(r.Failed, 1) }

// extractorAsks and extractorAgent are words of Qwen Code's own in each request by which
// its memory takes what a turn taught it, which it makes once the turn is answered: plain
// ones from 0.32.0, an agent's before. The model has nothing to keep.
const (
	extractorAsks  = "incremental-memory-extractor"
	extractorAgent = "managed memory extraction subagent"
)

// extractionLate is how long the model takes over each request of the extraction of
// [learnBrief]'s run: past the 2 s a run waits for an agent of its memory's to start, and
// the 5 s it gives an extraction that has asked all it may (qwen.go, qwenPassIdle).
const extractionLate = 8 * time.Second

// extracts reports whether r is such an extraction.
func extracts(r wiretest.Request) bool {
	return len(r.Tools) > 0 && (r.Holds(extractorAsks) || r.Holds(extractorAgent))
}

// extractorAgain is the words by which Qwen Code asks a plain extraction once more, a
// fact it was given being no exact quote of the person's words.
const extractorAgain = "a previous fact was not copied verbatim"

// keepField and changesField are what the two plain ones take: which of the person's words
// to look at, asked first from 0.34.0 on, and what to keep of them; keepContext is the kind
// that has the first leave its words to the second, one of several each of both then states.
const (
	keepField    = "keep"
	changesField = "changes"
	keepContext  = "needs_context"
)

// extraction is the model's reply to one: nothing to keep. OF [learnBrief]'S RUN QWEN CODE
// IS HELD TO ALL IT MAY ASK, each answer late: the choice of words is left to what it asks
// next, and that misquotes the first time, so a run that ends before the last is caught.
func extraction(r wiretest.Request) wiretest.Reply {
	learnt, keep, changes := r.Holds(learnBrief), []any{}, []any{}
	if learnt {
		keep = append(keep, map[string]any{"id": 1, "signal": "deployments always finish", "scope": "project",
			"type": "project", "kind": keepContext})
	}
	if learnt && !r.Holds(extractorAgain) {
		change := map[string]any{"target": 0, "scope": "project", "type": "project",
			"category": "project_introduction", "name": "Deployments", "keywords": []any{"deployments", "noon"},
			"fact": "The deployments always finish at midday", "evidence": "deployments always finish"}
		if r.Holds(`"` + keepContext + `"`) {
			change["kind"] = "standalone"
		}
		changes = append(changes, change)
	}
	reply := answered("nothing to keep")
	if !r.Holds(extractorAgent) {
		args := map[string]any{changesField: changes}
		if _, first := r.Tools[0].Schema.Properties[keepField]; first {
			args = map[string]any{keepField: keep}
		}
		reply = called(r.Tools[0].Call(args))
	}
	if learnt {
		reply.Late = extractionLate
	}
	return reply
}

// sizeNext has the next session of [sizedBrief] end at tokens by its provider's
// account, its agent answering at once where atOnce.
func (s *script) sizeNext(tokens int64, atOnce bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.size, s.brief = tokens, atOnce
}

// runServer is the seat's server as a runner names one apart: with its run's or
// its session's nonce after the name, which only the harness's own words tell
// its model.
var runServer = regexp.MustCompile(config.ToolServerName + `_[0-9a-f]{6}\b`)

// seatTool is the call of the seat's tool name as r offers it, on the server r
// names.
func (s *script) seatTool(r wiretest.Request, name string, args map[string]any) (wiretest.Call, bool) {
	server := config.ToolServerName
	if named := runServer.Find(r.Body); named != nil {
		server = string(named)
	}
	call, ok := r.ServerTool(server, name, args)
	if s.wholeNames {
		call.Tool = call.Tool.Whole()
	}
	return call, ok
}

// called and answered are the agent's replies, each at a size of its own beside
// every other request's, so a sum that misses one says which.
func called(call wiretest.Call) wiretest.Reply {
	return wiretest.Reply{Calls: []wiretest.Call{call}, In: 5000, Out: 50}
}

func answered(text string) wiretest.Reply { return wiretest.Reply{Text: text, In: 9000, Out: 90} }

// cutShort is the answer to brief of a model whose first reply stops halfway: asked to go on
// from what it said, it says the rest alone, and asked afresh, all of it. IT COUNTS WHAT
// IT IS SENT, as a provider does: a harness's record tells the two apart by it.
func (s *script) cutShort(r wiretest.Request, brief string) wiretest.Reply {
	reply := answered(firstAnswer)
	for _, said := range [][]string{{r.System}, r.Prompts, r.Answers, r.Results} {
		reply.In += len(strings.Join(said, " "))
	}
	switch {
	case !s.broke[brief]:
		if s.broke == nil {
			s.broke = map[string]bool{}
		}
		s.broke[brief], reply.Text = true, halfAnswer
	case r.Answered(halfAnswer) || r.Prompted(halfAnswer):
		reply.Text = strings.TrimPrefix(firstAnswer, halfAnswer)
	}
	return reply
}

// asks reports whether the model asks for the call whose result is word: one
// the request offers, whose result it does not hold, not asked for too often.
func (s *script) asks(r wiretest.Request, word string, offered bool, tool string) bool {
	if s.tried == nil {
		s.tried, s.said = map[string]int{}, map[string]string{}
	}
	if r.Brought(word) {
		return false
	}
	if !offered {
		names := make([]string, 0, len(r.Tools))
		for _, t := range r.Tools {
			names = append(names, t.Name)
		}
		s.said[word] = fmt.Sprintf("the request offered no %s, only %s", tool, strings.Join(names, ", "))
		return false
	}
	if n := s.tried[word]; n > 0 {
		s.said[word] = fmt.Sprintf("the call's result read %.300q", r.Results)
	}
	s.tried[word]++
	return s.tried[word] <= mostTries
}

// anew has the model ask for words again, of another run.
func (s *script) anew(words ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, word := range words {
		delete(s.tried, word)
		delete(s.said, word)
	}
}

// why says what kept word from the model.
func (s *script) why(word string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if said := s.said[word]; said != "" {
		return said
	}
	return "it was never asked for, or its result never came"
}
