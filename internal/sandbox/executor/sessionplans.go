package executor

import (
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A SESSION'S PLANS AND TASK LISTS travel with it ([sessionPlans]): a carry
// that left them behind would hand the next box a conversation referring to a
// list it no longer has. Each runner keeps them one of three ways, measured
// at its pin:
//   - PlanFiles: files beside its record, which its one pack carries as
//     members (so every take that packs the session takes them), and its
//     session gate restores with the record;
//   - PlanInRecord: inside the record the pack already carries;
//   - PlanNone: nowhere a carry could take: no such tool, or a store the
//     engine never writes (a harness's private database).
// A runner whose members change bumps its archive format.

// PlanKind is how a runner keeps a session's plans and task lists.
type PlanKind string

const (
	// PlanFiles keeps them in files beside the record, read as such ([ReadPlans]).
	PlanFiles PlanKind = "files"
	// PlanInRecord keeps them in the record, read as its newest plan call.
	PlanInRecord PlanKind = "in_record"
	// PlanNone keeps them nowhere a carry takes.
	PlanNone PlanKind = "none"
)

// PlanKinds are every kind a runner keeps its plans as.
var PlanKinds = []PlanKind{PlanFiles, PlanInRecord, PlanNone}

// Valid reports whether k is one of the kinds.
func (k PlanKind) Valid() bool { return slices.Contains(PlanKinds, k) }

// planStore is one runner's row of [sessionPlans].
type planStore struct {
	Kind PlanKind
	// Root is the directory the runner's archive members are named from,
	// which Paths are relative to: PlanFiles only.
	Root func(Paths) string
	// Paths are a PlanFiles runner's plan and task files.
	Paths []planPath
	// Tools are the calls a PlanInRecord runner's record writes its plans and
	// task lists with, as its transcript names them: the newest is the plan a
	// reader is shown ([ReadPlans]).
	Tools []string
	// Why is what was measured, at the release Fixture names.
	Why string
	// Fixture is the directory, under this package, holding what the
	// measurement found: "" only for a runner not measured, which Why says.
	Fixture string
}

// planPath is one plan or task file a PlanFiles runner keeps.
type planPath struct {
	// Pattern is relative to the row's Root, sessionToken standing for the
	// session's id; a trailing slash names a directory, packed whole, and a
	// last element holding `*` each plain file directly in its directory it
	// matches, as the shell globs it (no dot file).
	Pattern string
	// Format is what the file holds.
	Format string
}

// sessionToken stands for the session's id in a [planPath] pattern.
const sessionToken = "<s>"

// sessionPlans is every registered runner's plan store, keyed by its name
// (TestEveryRegisteredRunnerDeclaresItsPlanStore).
var sessionPlans = map[string]planStore{
	AntigravityCLIName: {Kind: PlanFiles, Root: Paths.AgyHome,
		Paths: []planPath{
			{Pattern: "brain/" + sessionToken + "/*.md", Format: "Markdown, an artifact the model wrote"},
			{Pattern: "brain/" + sessionToken + "/*.md.metadata.json", Format: "JSON, an artifact's metadata"},
		},
		Why: "1.5.30's write_file with ArtifactMetadata writes brain/<session>/task.md and " +
			"implementation_plan.md, each beside a .md.metadata.json, which a resume edits in place; restored into " +
			"a fresh home and resumed, an edit of task.md landed, and failed without them. Its update_steps steps " +
			"are in conversations/<session>.db and the transcript, which the pack carries. Media, scratch/, " +
			".user_uploaded/ and .system_generated/ stay behind: none is a plan, and the transcript there " +
			"travels as the record",
		Fixture: "testdata/agy/1.5.30/plans"},
	ClaudeCodeName: {Kind: PlanFiles, Root: Paths.ClaudeConfigDir,
		Paths: []planPath{{Pattern: "tasks/" + sessionToken + "/", Format: "JSON, a file a task, beside a lock"}},
		Why: "2.1.330 under -p with bypassPermissions offers TaskCreate, which writes tasks/<session>/<n>.json, and " +
			"never TodoWrite; plan mode, offered where its prompts reach a person, writes plans/<slug>.md, left " +
			"behind: the plan put to a person is in the transcript and beside its question, and 2.1.358 carried an " +
			"approved one out with its file gone (testdata/claude/2.1.358/prompts)",
		Fixture: "testdata/claude/2.1.330/plans"},
	CodexName: {Kind: PlanNone,
		Why:     "goal state lives in goals_1.sqlite; the active goal does not survive a carry",
		Fixture: "testdata/codex/0.171.0/plans"},
	CopilotName: {Kind: PlanNone,
		Why: "1.0.129 in prompt mode offers no plan tool; its todos are rows of session-state/<session>/session.db, " +
			"which is binary and refused by the pack (copilotPackAt); files/ is tracked in #2631",
		Fixture: "testdata/copilot/1.0.129/plans"},
	GrokName: {Kind: PlanInRecord, Tools: []string{"TodoWrite", "CreatePlan"},
		Why: "2.0.15's TodoWrite, CreateGoal and CreatePlan write agent-host/sessions/<session>/session.sqlite, " +
			"which the pack carries as the helper's snapshot; .cursor/plans/ is left behind: home-wide, " +
			"named by the plan",
		Fixture: "testdata/grok/2.0.15/plans"},
	HermesName: {Kind: PlanInRecord, Tools: []string{"todo_list"},
		Why: "0.23.3's todo_list call and result are messages of state.db, which the dump carries; restored into " +
			"a fresh home and resumed, todo_list answered the list",
		Fixture: "testdata/hermes/0.23.3/plans"},
	KimiName: {Kind: PlanInRecord, Tools: []string{"TodoList"},
		Why: "2.7.2's TodoList and CreateGoal write tools.update_store and goal.create records to " +
			"agents/main/wire.jsonl, which the pack carries",
		Fixture: "testdata/kimi/2.7.2/plans"},
	MuseName: {Kind: PlanInRecord, Tools: []string{"write_todos"},
		Why: "1.4.25's write_todos writes todo_snapshot_updated events to session.jsonl, which the pack carries; " +
			"goals.db stays behind: goal state lives in SQLite, so the active goal does not survive a carry",
		Fixture: "testdata/muse/1.4.25/plans"},
	OpenCodeName: {Kind: PlanNone,
		Why:     "2.3.2's build agent offers no todo or plan tool, and its API has no session.todo operation",
		Fixture: "testdata/opencode/2.3.2/plans"},
	PiName: {Kind: PlanNone,
		Why:     "1.6.0 offers read, bash, edit and write, no todo or plan tool",
		Fixture: "testdata/pi/1.6.0/plans"},
	QwenCodeName: {Kind: PlanFiles, Root: Paths.QwenDir,
		Paths: []planPath{{Pattern: "todos/" + sessionToken + ".json", Format: "JSON: planId, todos, sessionId"}},
		Why: "0.28.4 offers todo_write only where a settings tier sets tools.todoWrite.enabled (off by default), " +
			"which the run's system tier leaves unset, so the home's or the repository's settings decide; " +
			"todos/<session>.json, under the home's .qwen (QWEN_RUNTIME_DIR unset), is carried for a run they enable",
		Fixture: "testdata/qwen/0.28.4/plans"},
}

// planMembers is shell adding, to the positional parameters a pack tars
// relative to the runner's Root, each of runner's plan files the session "$s"
// names that the box holds as a plain file or directory, never a link: a line
// each, opened with indent.
func planMembers(runner string, paths Paths, indent string) string {
	row := sessionPlans[runner]
	if row.Kind != PlanFiles {
		return ""
	}
	q := shellword.Quote
	root := row.Root(paths)
	var b strings.Builder
	for _, p := range row.Paths {
		rel, test := planShellPath(p.Pattern)
		if dir, ok := planGlobDir(rel); ok {
			fmt.Fprintf(&b, "%sfor psm in %s/%s; do if [ -f \"$psm\" ] && [ ! -L \"$psm\" ]; then set -- \"$@\" %s/\"${psm##*/}\"; fi; done\n",
				indent, q(root), rel, dir)
			continue
		}
		fmt.Fprintf(&b, "%sif [ %s %s/%s ] && [ ! -L %s/%s ]; then set -- \"$@\" %s; fi\n",
			indent, test, q(root), rel, q(root), rel, rel)
	}
	return b.String()
}

// planRestore is an && chain moving runner's plan files for the session "$s"
// out of an archive unpacked under in (a shell word) into the box, each box
// copy of them removed first: the archive is the session as far as anything
// after it is told, so a file it does not hold is one the session does not
// have. True unless a removal or a move fails.
func planRestore(runner string, paths Paths, in string) string {
	row := sessionPlans[runner]
	if row.Kind != PlanFiles {
		return "true"
	}
	q := shellword.Quote
	root := row.Root(paths)
	steps := make([]string, 0, len(row.Paths))
	for _, p := range row.Paths {
		rel, test := planShellPath(p.Pattern)
		box, from := q(root)+"/"+rel, in+"/"+rel
		if dir, ok := planGlobDir(rel); ok {
			// Each a step of its own, so the chain is the loop's own word.
			steps = append(steps, fmt.Sprintf(`{ psr=; for psm in %[1]s; do if [ -f "$psm" ] || [ -L "$psm" ]; then rm -f "$psm" || psr=1; fi; done; `+
				`for psm in %[2]s; do if [ -f "$psm" ] && [ ! -L "$psm" ]; then { mkdir -p %[3]s && mv -f "$psm" %[3]s/; } || psr=1; fi; done; [ -z "$psr" ]; }`,
				box, from, q(root)+"/"+dir))
			continue
		}
		steps = append(steps, fmt.Sprintf(`{ rm -rf %[1]s && { [ ! %[3]s %[2]s ] || [ -L %[2]s ] || { mkdir -p "$(dirname %[1]s)" && mv -f %[2]s %[1]s; }; }; }`,
			box, from, test))
	}
	return strings.Join(steps, " && ")
}

// PlansResettable reports whether a person may reset the plans of a session
// runner wrote, and where not, why, in words a person reads: only a runner
// keeping them apart from its record ([PlanFiles]) can drop them before its
// harness starts, a record never being rewritten.
func PlansResettable(runner string) (bool, string) {
	row, known := sessionPlans[runner]
	switch {
	case !known:
		return false, fmt.Sprintf("this build runs no harness %q in a box", runner)
	case row.Kind == PlanInRecord:
		return false, "its plans are kept in the conversation record, which is never rewritten"
	case row.Kind == PlanNone:
		return false, "this harness keeps no plans"
	}
	return true, ""
}

// planDrop is shell removing each of runner's plan files the session "$s"
// names, wherever the box holds them: the gate's last step where a person
// reset the session's plans ([Session.DropsPlans]), so neither the restored
// copy nor the box's own reaches the harness. "" for a runner keeping none
// apart, whose plans are its record's ([PlanInRecord]) or nowhere.
func planDrop(runner string, paths Paths) string {
	row := sessionPlans[runner]
	if row.Kind != PlanFiles {
		return ""
	}
	q := shellword.Quote
	root := row.Root(paths)
	steps := make([]string, 0, len(row.Paths))
	for _, p := range row.Paths {
		rel, _ := planShellPath(p.Pattern)
		steps = append(steps, "rm -rf "+q(root)+"/"+rel)
	}
	return strings.Join(steps, "; ")
}

// planShellPath is a pattern as a shell word relative to its root, the
// session's id as "$s" and no trailing slash, and the test that finds it: -d
// for a directory, -f for a file or a glob's ([planGlobDir]).
func planShellPath(pattern string) (rel, test string) {
	test = "-f"
	if strings.HasSuffix(pattern, "/") {
		test, pattern = "-d", strings.TrimSuffix(pattern, "/")
	}
	return strings.ReplaceAll(pattern, sessionToken, `"$s"`), test
}

// planGlobDir is the directory, as a shell word relative to the root, of a
// shell path ([planShellPath]) whose last element is a glob; false for one
// naming a file or a directory.
func planGlobDir(rel string) (string, bool) {
	i := strings.LastIndex(rel, "/")
	if i < 0 || !strings.Contains(rel[i+1:], "*") {
		return "", false
	}
	return rel[:i], true
}

// planPresent is the shell test that the box holds the session's plan file
// rel names under root (shell words): one plain file a glob matches, or the
// file or directory, never a link.
func planPresent(root, rel, test string) string {
	if _, ok := planGlobDir(rel); ok {
		return fmt.Sprintf(`{ psq=; for psm in %s/%s; do if [ -f "$psm" ] && [ ! -L "$psm" ]; then psq=1; fi; done; [ -n "$psq" ]; }`,
			root, rel)
	}
	return fmt.Sprintf(`[ %s %s/%s ]`, test, root, rel)
}
