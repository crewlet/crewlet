package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"log"
	"path"
	"strings"
)

// THE GROK BUILD HOOK ADAPTER (-adapter grok-hook), a one-shot one: each hook
// in the run's settings runs the helper once per firing, the hook's JSON on
// stdin (measured on Grok Build 2.0.15, whose input carries these snake_case fields beside its own). PostToolUse and PostToolUseFailure
// take at the bridge's after-a-batch boundary, Stop at the finish, the answer
// on stdout under the firing's event, the token on stderr; with -skill-loads,
// a PostToolUse of read_file that returned a run's skill whole as written
// ([grokSkillLoaded]) reports it loaded first. A step's firings, one per call,
// take what waits, then only what came since (measured). A subagent's calls
// fire them too, under the child's session id, the main session's under the
// id `-s` or `-r` named (measured): only a firing in the session -thread-file
// names, the run's own, takes or reports, since a child's context is not the
// main agent's and only the main record confirms a take.

// grokInputBytes bounds the hook's input read: a PostToolUse carries the call's
// output, whose size is the tool's.
const grokInputBytes = 64 << 20

// grokHookInput is the part of a Grok Build hook's input the adapter reads.
type grokHookInput struct {
	Event     string `json:"hook_event_name"`
	ToolName  string `json:"tool_name"`
	ToolInput struct {
		TargetFile string `json:"target_file"`
	} `json:"tool_input"`
	ToolResponse struct {
		FileContent struct {
			RawOutput *string `json:"raw_output"`
		} `json:"FileContent"`
	} `json:"tool_response"`
	Cwd        string     `json:"cwd"`
	Session    string     `json:"session_id"`
	Reason     string     `json:"reason"`
	Said       string     `json:"last_assistant_message"`
	Tasks      []grokTask `json:"backgroundTasks"`
	Transcript string     `json:"transcriptPath"`
}

// runGrokHook is one firing: the exit status, the answer on stdout and the take's
// token on stderr. Every failure exits 0 with nothing on stdout, so the harness
// goes on with nothing handed over and the note is told again.
func runGrokHook(ctx context.Context, f flags, stdin io.Reader, stdout, stderr io.Writer,
	getenv func(string) string) int {
	return grokHook(ctx, f, stdin, stdout, stderr, getenv, hookAsk)
}

// grokHook is [runGrokHook] asking through ask.
func grokHook(ctx context.Context, f flags, stdin io.Reader, stdout, stderr io.Writer,
	getenv func(string) string, ask stopAsk) int {

	logger := log.New(stderr, "notehelper: ", 0)
	raw, err := io.ReadAll(io.LimitReader(stdin, grokInputBytes))
	if err != nil {
		logger.Print("the hook's input could not be read")
		return exitDone
	}
	var in grokHookInput
	if json.Unmarshal(raw, &in) != nil {
		logger.Print("the hook's input is not the JSON object Grok Build hands a hook")
		return exitDone
	}
	cfg, err := readTakeConfig(f.config)
	if err != nil {
		logger.Print(err)
		return exitDone
	}
	// THE RUN'S OWN SESSION ALONE, for a load as for a note: a skill a
	// subagent read is in the child's context, never the main agent's.
	if f.threadFile == "" {
		logger.Print("nothing was taken or reported: the hook names no -thread-file, the run's own session")
		return exitDone
	}
	main, err := readThread(f.threadFile)
	switch {
	case err != nil:
		logger.Printf("nothing was taken or reported: %v", err)
		return exitDone
	case in.Session != main:
		return exitDone
	}
	took, cancel := context.WithTimeout(ctx, onceBudget)
	defer cancel()
	if f.skillLoads && in.Event == "PostToolUse" && in.ToolName == "read_file" {
		if skill := grokSkillLoaded(cfg.SkillsDir, f.digests, in); skill != "" {
			if err = reportLoad(took, cfg, skill); err != nil {
				logger.Printf("the skill load was not reported: %v", err)
			}
		}
	}
	if f.loadsOnly {
		return exitDone
	}
	// THE FINISH IS THE STOP THAT ENDED A TURN: the one 2.0.15 fires as it exits
	// ([grokShutdown]) is followed by no request, so it takes and asks nothing. A turn that
	// failed or was capped fires none (measured on 2.0.15 and 2.0.31).
	finish := in.Event == "Stop" && in.Reason != grokShutdown
	var boundary string
	switch {
	case in.Event == "PostToolUse" || in.Event == "PostToolUseFailure":
		boundary = boundaryBatch
	case finish:
		boundary = boundaryFinish
		defer ask.rest(f)()
		defer ask.leaves(ctx, f, func() hookLook { return newGrokWatch(in, f).look })
		if err = keepSaid(f, in.Said); err != nil {
			logger.Printf("the turn's last words could not be kept: %v", err)
		}
	default:
		return exitDone
	}
	steps := &capSteps{limit: f.limit, made: newGrokDaemonCount(f.daemonStart, f.daemonLogs, f.home, main).count}
	answer, token := "", ""
	if cfg.Endpoint != "" && (!finish || !stepsSpent(took, steps.left)) {
		if answer, token, err = ask.take(took, cfg, boundary); err != nil {
			logger.Printf("no note was taken: %v", err)
		}
	}
	cancel()
	if answer != "" {
		// THE FIRING'S OWN EVENT: Grok hands a PostToolUseFailure answer on under
		// its own name, and the bridge names one boundary for both.
		if in.Event == "PostToolUseFailure" {
			answer = strings.Replace(answer, `"hookEventName":"PostToolUse"`, `"hookEventName":"PostToolUseFailure"`, 1)
		}
		if !(takenNote{answer: answer, token: token}).write(stdout, stderr) {
			return exitDone
		}
		if finish {
			ask.given(ctx, f, readSaid(f.say), stderr)
		}
		return exitDone
	}
	if !finish || !hookHoldWired(f) {
		return exitDone
	}
	// GROK TELLS ITS AGENT ITSELF, in a turn it opens, but only once this hook returns
	// ([grokNotices]), so the hook answers nothing and lets it. Where that turn would have
	// no steps to act in, an end is reported untold, for the engine to judge.
	watch, g := newGrokWatch(in, f), f
	g.tells = true
	word, said := ask.ask(ctx, g, cfg, stderr, "grok-hook", byStepsLeft(steps.left, watch.asked, watch.short), steps)
	switch {
	case word.Do == doLet:
		ask.given(ctx, f, said, stderr)
	case word.Do == doNote && word.note.write(stdout, stderr):
		ask.given(ctx, f, said, stderr)
	case word.Do == "say" && writeBlock(stdout, "block", word.Say, 0):
		ask.handed(ctx, f, word, said, stderr)
	// NO TURN PAST THE END: one Grok would open at once, or with no steps to act in, never
	// comes while this hook stays. Any other end lets it go, as Grok saves the turn's memory
	// only once the turn is over (measured on 2.0.15 and 2.0.30).
	case word.Do == "end" && (fewerSteps(ctx, steps.left, toldSteps) || watch.notices.wait()):
		ask.stays(ctx, f)
	}
	return exitDone
}

// grokShutdown is the reason of the Stop 2.0.15 fires as it exits, after the
// one that ended the turn (measured): no request follows it, so a note it
// took would reach no model.
const grokShutdown = "shutdown"

// grokSkillLoaded is the listed name of the run's skill in's read returned
// whole, as the runner wrote it, and "" for any other read: the text read
// (`raw_output`) holds the SHA-256 -skill-digest names for that skill, so a
// partial read, one Grok cut, or a file the model rewrote is no load
// ([skillSet]).
func grokSkillLoaded(skills string, digests digestFlag, in grokHookInput) string {
	read := in.ToolResponse.FileContent.RawOutput
	skill := grokSkillRead(skills, in.Cwd, in.ToolInput.TargetFile)
	want, ok := digests[skill]
	if skill == "" || read == nil || !ok || sha256.Sum256([]byte(*read)) != want {
		return ""
	}
	return skill
}

// grokSkillRead is the listed name of the run's skill whose file file is,
// relative to cwd where it is not absolute, and "" for any other file: a skill
// is `<skills>/crewlet:<name>/SKILL.md`, skills the run's skills directory
// (takeConfig's SkillsDir), so a file of that shape anywhere else, a
// checkout's own `.grok/skills` among them, is no load.
func grokSkillRead(skills, cwd, file string) string {
	if skills == "" || file == "" {
		return ""
	}
	if !path.IsAbs(file) {
		file = path.Join(cwd, file)
	}
	dir, base := path.Split(path.Clean(file))
	if base != "SKILL.md" {
		return ""
	}
	parent, name := path.Split(strings.TrimSuffix(dir, "/"))
	if path.Clean(parent) != path.Clean(skills) || !strings.HasPrefix(name, "crewlet:") {
		return ""
	}
	return name
}
