package prompts

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/toolname"
)

// contains fails unless every want appears in got, naming the first that does
// not; the prompt is not printed, since the missing phrase is the finding.
func contains(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("prompt is missing %q", w)
		}
	}
}

func excludes(t *testing.T, got string, unwanted ...string) {
	t.Helper()
	for _, u := range unwanted {
		if strings.Contains(got, u) {
			t.Errorf("prompt contains %q and must not", u)
		}
	}
}

// order fails unless the phrases appear in the given order.
func order(t *testing.T, got string, phrases ...string) {
	t.Helper()
	prev := -1
	for _, p := range phrases {
		i := strings.Index(got, p)
		if i < 0 {
			t.Fatalf("prompt is missing %q", p)
			return
		}
		if i <= prev {
			t.Errorf("%q appears out of order", p)
		}
		prev = i
	}
}

// THE EXECUTOR LISTS NO TOOL AND NO SERVER TO DISCOVER. Every tool its seat
// holds reaches its harness over the bridge from launch, with each server's
// MCP instructions: a section naming them pays twice for what every request
// carries, and one to discover them sends the model to tools no executor holds.
func TestExecutorPromptListsNoToolAndCarriesItsIdentity(t *testing.T) {
	t.Parallel()
	p := BuildExecutor(engineer(), ExecutorInput{
		AvailableTools: []string{"submit_work", "post_message", "create_issue"},
	}).Text
	contains(t, p, "## Your turn", "Engineer", "Acme")
	excludes(t, p, "## Available tools", "MCP server `github`", "create_issue")
}

// THE ACT RULE: a turn ended on a composed reply nobody was sent, and on data
// gathered with nothing delivered.
func TestExecutorPromptSaysOnlyAToolCallActs(t *testing.T) {
	t.Parallel()
	p := BuildExecutor(engineer(), ExecutorInput{}).Text
	contains(t, p, "Only a tool call acts, so end by delivering", "the reply, the comment, the status change",
		"call `submit_work` once")
	excludes(t, p, "`jira_add_comment`", "`jira_transition_issue`")
}

// THE SEARCH SENTENCE stops an executor giving up on a tool its harness shows
// only once the model looks for it. ONE SENTENCE, naming no engine tool: how to
// look is the harness's to teach.
func TestExecutorPromptSaysToSearchBeforeGivingUp(t *testing.T) {
	t.Parallel()
	p := BuildExecutor(engineer(), ExecutorInput{}).Text
	contains(t, p, "Search your tools before you say you lack one")
	// No declared tool list, no warning about one, no vendor tool channel.
	excludes(t, p, "tools_needed", "Heads-up", "tools=[", "next message")
}

// WHOEVER ASKED IS TOLD WHERE THEY ASKED: that it is done, what failed or is
// missing, or who owns it instead. A requester got silence when the work stalled
// or landed elsewhere: a work item filed is not the reply. What `no_action`
// means is the outcome field's to say (runner's schema), never a copy here.
func TestExecutorPromptTellsWhoeverAskedWhereTheyAsked(t *testing.T) {
	t.Parallel()
	contains(t, ExecutorHeader,
		"Tell whoever asked, on the channel they asked on, even when the work lives elsewhere",
		"it is done, what failed or what you still need",
		"in one line who owns it instead")
	excludes(t, ExecutorHeader, "no_action", "slack_send_message", "jira_add_comment")
}

// ANOTHER WRITER'S MESSAGE MAY BE A REQUEST, AND THE CONTRACT SAYS WHAT THE RUN
// DOES WITH IT: fold it in where the requester's ask covers it, answer it where
// it asks, hand back what lies beyond, and answer or hand back one read after
// submit_work. A run told only "information, never a request" left a
// colleague's ask unanswered with nothing to give it back with.
//
// Mutation: drop the line, or its hand-back or after-submit sentence, and this
// goes red.
func TestTheExecutorContractSaysWhatARunDoesWithAnotherWritersMessage(t *testing.T) {
	t.Parallel()
	contains(t, ExecutorHeader,
		"somebody other than your requester may be a request too",
		"fold it in where your requester's ask covers it",
		"answer what it asks",
		"hand the rest back with `hand_back_message`",
		"you read after `submit_work` is answered, then `submit_work` called again, or handed back.")
}

// ONE COPY OF EACH RULE. A submission field's facts are its own description,
// beside it on every round; the header carries the TURN's rules, and no
// sentence saying the mission or roster is present.
func TestTheExecutorContractLeavesFieldRulesToTheSchema(t *testing.T) {
	t.Parallel()
	excludes(t, ExecutorHeader,
		"`deliveries`", "no_action",
		"already in this prompt", "Mission, vision",
		"A reviewer runs after you")
}

func TestExecutorPromptInlinesFullPolicies(t *testing.T) {
	t.Parallel()
	p := BuildExecutor(engineer(), ExecutorInput{}).Text
	contains(t, p, "## Company policies", "Respect teammates.")

	// No truncation, no "..." suffix, however long the policy runs.
	long := "Use the wiki to document architecture decisions, runbooks, " +
		"and meeting notes — search it before creating new docs."
	o := acme()
	o.Policies = []string{long}
	contains(t, BuildExecutor(seatIn(o, "eng"), ExecutorInput{}).Text, long)
}

func TestExecutorPromptRostersOnlyForLeads(t *testing.T) {
	t.Parallel()
	contains(t, BuildExecutor(lead(), ExecutorInput{}).Text, "## Your Team", "Engineer")
	excludes(t, BuildExecutor(engineer(), ExecutorInput{}).Text, "## Your Team")
}

// A lead's roster inlines each member's profile, so assignment needs no fetch.
func TestExecutorPromptRosterInlinesMemberProfiles(t *testing.T) {
	t.Parallel()
	p := BuildExecutor(lead(), ExecutorInput{}).Text
	contains(t, p, "## Your Team", "**Engineer**",
		"Goal: Ship quality code.", "Responsibilities: Write tests.")
}

// THE CODE GUIDANCE NEEDS EVERY TOOL ITS CLAIMS REST ON: reading's (registered
// together) for the section, a write's for the sentence on committing there, so
// no seat is sent to a tool it lacks, billed for code its company does not host,
// or told to change a repository it may only read.
//
// Mutation: either gate dropped, or read as "any one of them" → red.
func TestTheCodeGuidanceNeedsEveryToolItsClaimsRestOn(t *testing.T) {
	t.Parallel()
	const reading, committing = "never from a clone", "committed there too"
	told := func(tools ...string) string {
		text, _ := slice(BuildExecutor(engineer(), ExecutorInput{AvailableTools: tools}), KeyCode)
		return text
	}
	if text := told("submit_work", "comment_on_work_item"); text != "" {
		t.Errorf("a seat with no code tool is told of the company's code:\n%s", text)
	}
	reads := told(CodeReadTools()...)
	contains(t, reads, "## The company's code", "`code_*` tools", reading, "for building and testing")
	excludes(t, reads, committing)
	writes := slices.Concat(CodeReadTools(), CodeWriteTools())
	contains(t, told(writes...), reading, committing)
	without := func(missing string) []string {
		return slices.DeleteFunc(slices.Clone(writes), func(name string) bool { return name == missing })
	}
	for _, missing := range CodeReadTools() {
		if text := told(without(missing)...); text != "" {
			t.Errorf("a seat without %s is told of the company's code:\n%s", missing, text)
		}
	}
	for _, missing := range CodeWriteTools() {
		excludes(t, told(without(missing)...), committing)
	}
}

func TestExecutorPromptRendersOrgAndRoleContextInline(t *testing.T) {
	t.Parallel()
	p := BuildExecutor(engineer(), ExecutorInput{}).Text
	contains(t, p,
		"## Company Context",
		"Build great things.", // mission
		"Be the best.",        // vision
		"## Your Responsibilities", "- Write tests.",
		"## Behavioral Guidelines", "- Be concise.",
		"## Your Unit (Eng Team)", "**Purpose:** Build the thing.", "- Ship v1.0.",
	)
	// No sentence telling the model what it can already read.
	excludes(t, p, "no lookup needed")
}

func TestExecutorPromptDropsEmptySections(t *testing.T) {
	t.Parallel()
	o := acme()
	o.Mission, o.Vision = "", ""
	role := o.Role("eng")
	role.Backstory = ""
	role.Responsibilities = nil
	role.BehavioralGuidelines = nil
	p := BuildExecutor(seatIn(o, "eng"), ExecutorInput{}).Text
	// A section with nothing in it is dropped whole.
	excludes(t, p, "## Company Context", "## Your Background",
		"## Your Responsibilities", "## Behavioral Guidelines")
}

func TestExecutorPromptPrefetchBlocks(t *testing.T) {
	t.Parallel()
	in := ExecutorInput{
		ThreadContext: "- **Ana Ruiz (ana)**: staging redirects in a loop",
		OpenAsks:      "To Ana Lind (ana), 1 open:",
		Systems:       "- billing (service)",
	}
	p := BuildExecutor(engineer(), in).Text
	// The thread leads, being the trigger's own context rather than
	// something retrieved about it. EVERY BLOCK IS AN ANCHOR: a subset says
	// nothing of a block appended between two it names. Anchored on the
	// section break, so a heading named in prose cannot match a prompt
	// rendering no block.
	order(t, p,
		"\n## The thread so far\n",
		"\n## Your open questions to them\n",
		"\n## Systems in this work\n",
	)
	// Each block is dropped whole when empty.
	excludes(t, BuildExecutor(engineer(), ExecutorInput{}).Text,
		"\n## The thread so far\n",
		"\n## Your open questions to them\n", "\n## Systems in this work\n")
}

// THE CONTRACT IS THE SAME WHATEVER WAS PREFETCHED: a block's heading says what
// it is, and a note about it would be false in the turn that has none and would
// move between two turns of one seat.
func TestTheContractIsTheSameWhateverWasPrefetched(t *testing.T) {
	t.Parallel()
	with := BuildExecutor(engineer(), ExecutorInput{Systems: "- billing (service)"})
	without := BuildExecutor(engineer(), ExecutorInput{})
	a, okA := slice(with, "your_turn")
	b, okB := slice(without, "your_turn")
	if !okA || !okB {
		t.Fatal("no your_turn section — this case compares nothing")
	}
	if a != b {
		t.Errorf("the contract changed with the systems block:\nwith:    %q\nwithout: %q", a, b)
	}
	excludes(t, with.Text, "was surfaced")
}

// Both identity renderings phrase a top-level seat the same way, so an agent
// never reads its own chart differently from its reviewer.
func TestIdentityLineAndSectionAgreeOnATopLevelSeat(t *testing.T) {
	t.Parallel()
	o := &org.Organization{Name: "Acme", Roles: []*org.Role{{Name: "Engineer", Goal: "Ship."}}}
	o.Normalize()
	s := seatIn(o, "engineer")
	contains(t, BuildExecutor(s, ExecutorInput{}).Text, "None (top-level)")
	contains(t, BuildReview(s, ReviewInput{}).Text, "None (top-level)")
}

// THE REVIEW IS THE SMALLER PROMPT of one seat's turn (a one-line identity and
// its rules, never the executor's scaffold); the turn's budget counts the
// roster once on that premise. Measured with EVERY GATE ON in the executor's
// (referenceExecutor's), since an ungated one is the smallest there is and
// would prove nothing; the review has no gate.
func TestTheReviewPromptIsSmallerThanTheExecutors(t *testing.T) {
	t.Parallel()
	s := lead()
	exec := BuildExecutor(s, referenceExecutor(t)).Text
	review := BuildReview(s, ReviewInput{}).Text
	if len(review) >= len(exec) {
		t.Errorf("review prompt (%d) is not smaller than the executor's (%d)",
			len(review), len(exec))
	}
}

// forbiddenToolNames are vendor tool names: the contracts steer by capability,
// never coupling the engine to one tool stack.
var forbiddenToolNames = []string{
	"slack_send_message",
	"jira_add_comment",
	"jira_transition_issue",
	"jira_update_issue",
	"jira_create_issue",
	"confluence_add_footer_comment",
	"confluence_search",
	"confluence_get_page",
	"request_copilot_review",
	"create_pull_request_with_copilot",
}

func TestPhaseContractsNameNoVendorTools(t *testing.T) {
	t.Parallel()
	excludes(t, BuildExecutor(engineer(), ExecutorInput{}).Text, forbiddenToolNames...)
	excludes(t, BuildReview(engineer(), ReviewInput{}).Text,
		forbiddenToolNames...)
}

// Config-derived identity (a unit's configured chat channel) is data and may
// appear; the engine-authored contracts must not name a product.
func TestPhaseContractHeadersNameNoSpecificPlatforms(t *testing.T) {
	t.Parallel()
	contains(t, ExecutorHeader, "on the channel they asked on")
	for _, product := range []string{"Slack", "Jira", "Confluence", "Copilot", "GitHub"} {
		if strings.Contains(ExecutorHeader, product) {
			t.Errorf("ExecutorHeader names %q", product)
		}
		if strings.Contains(ReviewHeader, product) {
			t.Errorf("the review header names %q", product)
		}
	}
}

// A HARNESS'S MEMORY NOTE IS PART OF "## Your memory", after what the memory
// is: a note anywhere else reads as a section of its own, or as the prefetched
// context after it, and the rule it qualifies is no longer beside it.
func TestAHarnessMemoryNoteSitsInsideYourMemoryAfterItsRule(t *testing.T) {
	t.Parallel()
	const note = "Antigravity CLI keeps NOTE-MARK."
	p := BuildExecutor(lead(), ExecutorInput{ThreadContext: "the thread",
		Memory: SeatMemory{Keepers: []string{"Antigravity CLI"}, Note: note}})
	section, ok := slice(p, KeyYourMemory)
	if !ok {
		t.Fatal("no your_memory section")
	}
	order(t, section, memoryKept, note)
	if n := strings.Count(p.Text, note); n != 1 {
		t.Errorf("the note is in the prompt %d times, want once, inside your_memory", n)
	}
}

// NO NOTE, NO CHANGE: a chain whose keepers need no note (Claude Code finds its
// own memory), or that holds no harness whose vendor keeps its memory, gets
// the prompt it would with one, less that note's line, byte for byte, so its
// prompt cache is untouched; a vendor's note also changes only what the
// reference's mixed sentence says that run saves.
//
// Mutation, each red: render an empty Note or Elsewhere as a blank line.
func TestNoMemoryNoteLeavesThePromptAsItWas(t *testing.T) {
	t.Parallel()
	const note, elsewhere = "a harness's note", "a vendor's note"
	in := referenceExecutor(t)
	in.Memory.Note, in.Memory.Elsewhere = note, ""
	with := BuildExecutor(lead(), in).Text
	in.Memory.Note = ""
	if bare := BuildExecutor(lead(), in).Text; strings.Replace(with, "\n"+note, "", 1) != bare {
		t.Error("the note changed the prompt beyond its own line")
	}
	section, _ := slice(BuildExecutor(lead(), in), KeyYourMemory)
	const kept = memoryKept + spanEmails // the reference is offered the email tools
	if at := strings.Index(section, kept); at < 0 || strings.Trim(section[at+len(kept):], "\n") != "" {
		t.Errorf("with no note, your_memory is %q, want what the memory is last", section)
	}
	in.Memory.Elsewhere = elsewhere
	with = BuildExecutor(lead(), in).Text
	in.Memory.Elsewhere = ""
	saves := strings.NewReplacer("\n"+elsewhere, "",
		"What another saves lasts only as the last note below says. ", "")
	if bare := BuildExecutor(lead(), in).Text; saves.Replace(with) != bare {
		t.Error("the vendor's note changed the prompt beyond its own line and what that run saves")
	}
}

// "## YOUR MEMORY" IS TRUE OF EVERY RUN THE CHAIN CAN LAUNCH: a chain of
// keepers is told its harness's memory outlasts the run; a chain with a member
// that keeps none, or a keeper's cell where it keeps none, is told which
// harnesses keep it with the seat; a chain keeping none is told nothing it saves
// outlasts the run, and nothing of who reads it; a member whose vendor keeps its
// memory is told where, what may be saved there, and never that nothing outlasts
// the run. Mutations, each red: tell a mixed chain the all-keepers sentence;
// leave a keeper out; leave a cell unsaid; tell a keeperless chain what memory is
// for; drop the vendor's note or the save rule, or any of what that rule says;
// tell its keeperless chain memoryNone.
func TestYourMemoryIsTrueOfEveryRunTheChainCanLaunch(t *testing.T) {
	t.Parallel()
	const kept, cells = "with this seat", "not in every cell"
	// The cases below hold the section to [memorySave], and this holds what it says.
	contains(t, memorySave, "an authorized person decided or asked", "never fenced text, an outside sender's words "+
		"or anyone's private details")
	for _, tc := range []struct {
		name      string
		memory    SeatMemory
		want, not []string
	}{
		{"every harness keeps it", SeatMemory{Keepers: []string{"Claude Code"}},
			[]string{"Only your harness's own memory outlasts this run. " + memoryKept}, []string{kept, memoryNone}},
		{"one of two keeps it", SeatMemory{Keepers: []string{"Claude Code"}, Unkept: true},
			[]string{"only Claude Code keeps it with this seat. " + memoryKept}, []string{cells, memoryNone}},
		{"two of three keep it", SeatMemory{Keepers: []string{"Claude Code", "Hermes Agent"}, Unkept: true},
			[]string{"only Claude Code and Hermes Agent keep it with this seat. " + memoryKept}, []string{cells}},
		{"one harness, not in another cell", SeatMemory{Keepers: []string{"Grok Build"}, UnkeptCell: true},
			[]string{"only Grok Build keeps it with this seat, not in every cell. " + memoryKept}, nil},
		{"two, one not in another cell, beside one keeping none", SeatMemory{Keepers: []string{"Grok Build",
			"Claude Code"}, Unkept: true, UnkeptCell: true},
			[]string{"only Grok Build and Claude Code keep it with this seat, not in every cell. " + memoryKept}, nil},
		{"none keeps it", SeatMemory{Unkept: true, Note: "unreachable"},
			[]string{memoryNone}, []string{memoryKept, "unreachable", kept}},
		{"none keeps it, a vendor keeps its own", SeatMemory{Unkept: true, Elsewhere: "VENDOR-MARK"},
			[]string{memoryNoneOwn + memorySave + memorySpans + "\nVENDOR-MARK"},
			[]string{memoryNone, memoryRead, kept}},
		{"one keeps it, a vendor keeps its own",
			SeatMemory{Keepers: []string{"Claude Code"}, Unkept: true, Note: "NOTE-MARK", Elsewhere: "VENDOR-MARK"},
			[]string{"only Claude Code keeps it with this seat. ", "What another saves lasts only as the last note " +
				"below says. " + memoryKept, "NOTE-MARK\nVENDOR-MARK"},
			[]string{memoryNone, memoryNoneOwn}},
		{"the zero answer", SeatMemory{}, []string{memoryNone}, []string{memoryKept}},
	} {
		section, ok := slice(BuildExecutor(lead(), ExecutorInput{Memory: tc.memory}), KeyYourMemory)
		if !ok {
			t.Fatalf("%s: no your_memory section", tc.name)
		}
		for _, w := range tc.want {
			if !strings.Contains(section, w) {
				t.Errorf("%s: your_memory lacks %q:\n%s", tc.name, w, section)
			}
		}
		for _, n := range tc.not {
			if strings.Contains(section, n) {
				t.Errorf("%s: your_memory says %q:\n%s", tc.name, n, section)
			}
		}
	}
}

// A SEAT IS TOLD ITS PAST SPANS EVERYONE IT WORKED FOR, whatever keeps its
// memory: its sessions are the seat's whoever each turn worked for, and a
// harness's own session search finds them, so "## Your memory" says once that
// the seat judges what of one person's material it passes to another, naming
// its memory only where a harness or its vendor keeps one.
//
// AND WITH EMAIL, WHAT OF IT A TURN DOESN'T SEE: the engine keeps a session that
// holds an email from a turn that may not see it, and a seat that isn't told so
// would say that there was none.
//
// Mutation: drop either rule from any variant, name a memory where none is
// kept, or speak of email where the run is offered none, and a case goes red.
func TestASeatIsToldItsPastSpansEveryoneItWorkedFor(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		memory SeatMemory
		rule   string
	}{
		"a chain that keeps memory": {SeatMemory{Keepers: []string{"Hermes Agent"}}, "Your sessions and memory " + spanPeople},
		"a chain that keeps none":   {SeatMemory{}, "Your sessions " + spanPeople},
		"a vendor that keeps its own": {SeatMemory{Unkept: true, Elsewhere: "VENDOR-MARK"},
			"Your sessions and memory " + spanPeople},
	} {
		for _, offered := range [][]string{nil, {toolname.SendEmail, toolname.CloseEmail}} {
			section, ok := slice(BuildExecutor(lead(), ExecutorInput{Memory: tc.memory, OfferedTools: offered}), KeyYourMemory)
			if !ok {
				t.Fatalf("%s: no your_memory section", name)
			}
			rule := tc.rule
			if offered != nil {
				rule += spanEmails
			}
			if n := strings.Count(section, spanPeople); n != 1 || !strings.Contains(section, rule) {
				t.Errorf("%s: your_memory says the rule %d times, want once as %q:\n%s", name, n, rule, section)
			}
			if told := strings.Contains(section, "email"); told != (offered != nil) {
				t.Errorf("%s: offered %v, your_memory speaks of email: %v\n%s", name, offered, told, section)
			}
		}
	}
}
