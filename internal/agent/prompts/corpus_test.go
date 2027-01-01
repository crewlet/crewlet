package prompts

import (
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/runstep"
	"github.com/crewlet/crewlet/internal/toolname"
)

// The REAL-SHAPED inputs the outline tests build every prompt from: embedded
// content carries headings of its own, as production content does, so an
// outline guessed from `##` lines is caught; and multi-byte text (em dashes,
// accents, emoji), so a boundary measured in runes or off by a byte lands
// inside a character and is caught.

// chatTrigger is a chat notification body as internal/notify renders one: the
// message, a heading of its own in it, then the engine's own section INSIDE the
// body.
const chatTrigger = "Ana (@ana) in #eng — \"can you post the deploy summary? 🚀\n" +
	"## Shipped\n" +
	"- v2.3, this morning\n" +
	"- café rollout finished — naïve cache warmed ✅\"\n" +
	"\n## Triage: decide BEFORE replying\n" +
	"Whom does the message ask to act?\n" +
	"- **You** (`@lead`, or your role): answer.\n"

// prTrigger is a code-host trigger whose description is a markdown document
// with a top-level title of its own.
const prTrigger = "Review requested on crewlet/api#42 by @bo\n\n" +
	"# Add rate limiting to the ingest path\n\n" +
	"## Why\nBursts of 10k events/s — the p99 jumped to 4 s.\n\n" +
	"## How\n- token bucket per tenant\n- 429 with Retry-After 🧯\n"

// producedReport is an executor's final prose that is itself a document.
const producedReport = "Posted the summary.\n\n## Summary\n- deploy 2.3 shipped ✅\n" +
	"- one flaky test — `TestIngest` — quarantined\n\n## Next\nwatch p99 → 200 ms"

// iterationLedger is the prior-work ledger's shape: one `###` entry per round.
const iterationLedger = "### Round 1 — sent back\n" +
	"- `slack_history` (read) → success\n" +
	"- `slack_post` → success: \"## Deploy 2.3 — done 🎉\"\n" +
	"### Round 2\n- `ticket_create` → error: field \"résumé\" is required\n"

// richSeat is the lead of a mixed company, so every identity section the
// executor renders has something to say. Seats are named by handle, a seat's
// identity (ADR-0013), never by display name.
func richSeat() Seat {
	o := &org.Organization{
		Name:     "Acme — Zürich",
		Mission:  "Build great things 🚀.",
		Vision:   "Be the best.",
		Policies: []string{"Respect teammates.", "No secrets in code — ever."},
		Units: []*org.Unit{{
			Name:    "Eng Team",
			Type:    org.UnitTypeTeam,
			Purpose: "Build the thing.",
			Lead:    "lead",
			Goals:   []string{"Ship v1.0.", "Keep p99 < 200 ms."},
			Channel: "C_ENG",
			Roles: []*org.Role{
				{
					Name:                 "Engineering Lead",
					DeclaredHandle:       "lead",
					Goal:                 "Lead the engineering team.",
					Backstory:            "Ran platform at a fintech — twelve years.",
					Responsibilities:     []string{"Guide the team.", "Own incidents."},
					BehavioralGuidelines: []string{"Be concise.", "Cite the ticket."},
					Manages:              []string{"eng", "sarah-chen"},
					MCPEnv: org.MCPEnv{
						"tracker": {"token": "x"},
						"github":  {"Authorization": "Bearer x"},
					},
				},
				{
					Name:             "Engineer",
					DeclaredHandle:   "eng",
					Goal:             "Ship quality code.",
					Backstory:        "Self-taught; loves Go.",
					Responsibilities: []string{"Write tests."},
				},
				{
					Name:           "Sarah Chen",
					DeclaredHandle: "sarah-chen",
					Kind:           org.KindHuman,
					Contact:        &org.HumanContact{Accounts: map[string]string{"lounge": "acc-human"}},
					Availability:   "CET business hours",
				},
			},
		}},
	}
	o.Normalize()
	return seatIn(o, "lead")
}

// richSkills is a catalogue of two skills on every phase, so the reviewer's
// skill section renders.
func richSkills() *fakeCatalogue {
	all := []Phase{PhaseExecute, PhaseReview}
	return &fakeCatalogue{skills: []fakeSkill{
		{key: "chat-conventions", summary: "How we post — threads, never top-level 🧵",
			mcpServer: "tracker", phases: all},
		{key: "pr-etiquette", summary: "Link the ticket.\nSquash on merge.",
			tool: "read_file", mcpServer: "github", phases: all},
	}}
}

// richExecutorInput fills every block the executor renders, each carrying a
// heading of its own the way real retrieved content does.
func richExecutorInput() ExecutorInput {
	return ExecutorInput{
		AvailableTools: []string{
			"read_file", "comment_on_work_item",
			// The code tools, so the read and write guidance they gate renders.
			"code_resolve", "code_read", "code_diff", "code_compare", "code_landed_in", "code_log", "code_blame",
			"code_get_change", "code_search", "code_commit_files", "code_create_repo",
		},
		// call_meet, so the meet contract renders, and the email tools for their rules.
		OfferedTools:  []string{toolname.CallMeet, toolname.SendEmail, toolname.CloseEmail},
		ThreadContext: "- Ana: ## not a heading of ours\n- Bo: ok",
		OpenAsks:      "To Ana Lind (ana), 1 open:\n- ACME-12 \"Ship it\": \"Merge now?\"",
		Systems:       "- orders-db (datastore, on/ssh/db-1/postgres/5432): confirmed; runs_on db-1",
		Access: "## Your access\nWhat you can reach with your own credentials now.\n" +
			"- GitHub (acme/api): Contents Read and write. Not in your Crewlet grant: Workflows.",
	}
}

// anasHold is a person's hold of the agent's browser, released.
var anasHold = BrowserHold{Seat: "ana", From: time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC),
	To: time.Date(2026, 10, 1, 9, 4, 0, 0, time.UTC), EndedBy: coord.ControlReleased}

// testsStep is a test run that failed, then worked, late in a run; its last line
// is what a test run ends on.
var testsStep = runstep.Step{Tool: "Bash", Call: "go test ./...", Made: 3, Failed: 2, Worked: true, At: 4, Of: 40,
	First: "exit code 1: --- FAIL: TestA", Last: "FAIL a 0.1s"}

// frozenBoundary fences the same words the same way in every prompt built.
const frozenBoundary = provenance.Boundary("ABCDEFGHIJKLMNOP")

func richReviewInput() ReviewInput {
	return ReviewInput{
		Intent:            "Post the deploy summary — in the thread.",
		Outcome:           "delivered",
		Evidence:          "## Blocked\nno write tool",
		OpenQuestions:     "Which channel next week? 🤔",
		Produced:          producedReport,
		ToolLog:           "- `slack_post` → success",
		RunSteps:          RunSteps([]runstep.Step{testsStep}, 2, "swe", frozenBoundary),
		BrowserHolds:      BrowserHolds("", []BrowserHold{anasHold}, 1),
		RefusedReplies:    RefusedReplies([]RefusedReply{{Messages: 2, Bytes: 600 << 10, MaxBytes: 512 << 10}}),
		EarlierIterations: iterationLedger,
		Delivered:         DeliveredRefs([]string{"acme/api#41 — fix the flake 🧪"}, 2),
		Skills:            richSkills(),
		MCPServers:        []string{"tracker", "github"},
	}
}

func richUserMessage() UserMessage {
	return UserMessage{
		TaskDescription: chatTrigger,
		PriorWork:       iterationLedger,
		Endings: turnWords.header + "\n\n### Turn t-1, which ended 2026-10-01T09:00:00Z\nIt completed.\n" +
			"What its reviewer said landed:\n\"## Done ✅\"",
		CapabilityChanges: "## What changed since your last turn\nYour access changed.\n" +
			"- AWS: your Crewlet grant now sets your level to Secure (was Operate).",
	}
}
