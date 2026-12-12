package prompts

import (
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/org"
)

// The REAL-SHAPED inputs the outline tests build every prompt from: embedded
// content carries headings of its own, as production content does, so an
// outline guessed from `##` lines is caught; and multi-byte text (em dashes,
// accents, emoji), so a boundary measured in runes or off by a byte lands
// inside a character and is caught.

// chatTrigger is a chat notification body as internal/notify renders one: the
// message, then the engine's own sections INSIDE the body.
const chatTrigger = "Ana (@ana) in #eng — \"can you post the deploy summary? 🚀\"\n" +
	"\n## Triage — decide BEFORE replying\n" +
	"1. Is this addressed to you? If not, `no_action`.\n" +
	"2. Answer in the thread — never a new top-level post.\n" +
	"\n## Thread context\n" +
	"- Ana: we shipped v2.3 this morning\n" +
	"- Bo: café rollout finished — naïve cache warmed ✅\n"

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
	"### Round 2\n- `jira_create` → error: field \"résumé\" is required\n"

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
						"atlassian": {"token": "x"},
						"github":    {"Authorization": "Bearer x"},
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
					Contact: &org.HumanContact{
						SlackUserID: "U0HUMAN",
					},
					Availability: "CET business hours",
				},
			},
		}},
	}
	o.Normalize()
	return seatIn(o, "lead")
}

// richSkills is a catalogue with a required and an advisory skill on every
// phase, so each phase's skill section renders.
func richSkills() *fakeCatalogue {
	all := []Phase{PhaseExecute, PhaseReview, PhaseSubagent}
	return &fakeCatalogue{skills: []fakeSkill{
		{key: "chat-conventions", summary: "How we post — threads, never top-level 🧵",
			required: true, mcpServer: "atlassian", phases: all},
		{key: "pr-etiquette", summary: "Link the ticket.\nSquash on merge.",
			tool: "read_file", mcpServer: "github", phases: all},
	}}
}

// richExecutorInput fills every block the executor renders, each carrying a
// heading of its own the way real retrieved content does.
func richExecutorInput() ExecutorInput {
	return ExecutorInput{
		AvailableTools: []string{
			"read_file", "delegate", "comment_on_work_item",
			// The code tools, so the read and write guidance they gate renders.
			"code_resolve", "code_read", "code_diff", "code_compare", "code_landed_in", "code_log", "code_blame",
			"code_get_change", "code_search", "code_commit_files", "code_create_repo", "code_merge_change",
		},
		Workers:             "- `researcher` — digs; returns `findings`",
		CounterpartyProfile: "Ana prefers bullet points — and emoji 👍",
		SynthesizedSkills:   "## Deploy summaries\nLead with the version.",
		EpisodeRecall:       "### 2026-09-30 — deploy 2.2\nposted in #eng",
		PersonalMemory:      "# Diary\n- Ana likes threads",
		RelevantKnowledge:   "## Runbook: deploys\n1. tag\n2. ship 🚢",
		ThreadContext:       "- Ana: ## not a heading of ours\n- Bo: ok",
		OpenAsks:            "To Ana Lind (ana), 1 open:\n- ACME-12 \"Ship it\": \"Merge now?\"",
		Systems:             "- orders-db (datastore, on/ssh/db-1/postgres/5432): confirmed; runs_on db-1",
		Access: "## Your access\nWhat you can reach with your own credentials now.\n" +
			"- GitHub (acme/api): Contents Read and write. Not in your Crewlet grant: Workflows.",
	}
}

// anasHold is a person's hold of the agent's browser, released.
var anasHold = BrowserHold{Seat: "ana", From: time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC),
	To: time.Date(2026, 10, 1, 9, 4, 0, 0, time.UTC), EndedBy: coord.ControlReleased}

func richReviewInput() ReviewInput {
	return ReviewInput{
		Intent:            "Post the deploy summary — in the thread.",
		Outcome:           "delivered",
		Evidence:          "## Blocked\nno write tool",
		OpenQuestions:     "Which channel next week? 🤔",
		Produced:          producedReport,
		ToolLog:           "- `slack_post` → success",
		BrowserHolds:      BrowserHolds([]BrowserHold{anasHold}, 1),
		RefusedReplies:    RefusedReplies([]RefusedReply{{Messages: 2, Bytes: 600 << 10, MaxBytes: 512 << 10}}),
		EarlierIterations: iterationLedger,
		Delivered:         DeliveredRefs([]string{"acme/api#41 — fix the flake 🧪"}, 2),
		OffersA2A:         true,
		Skills:            richSkills(),
		MCPServers:        []string{"atlassian", "github"},
	}
}

func richSubagentInput() SubagentInput {
	return SubagentInput{
		ParentSystemPrompt: "You research incidents.\n\n## Steps\n1. read the timeline — all of it\n",
		AvailableTools:     []string{"read_file"},
		Discoverable:       "- `read_file` — read a file",
		Submits:            true,
		Skills:             richSkills(),
		MCPServers:         []string{"atlassian", "github"},
	}
}

func richUserMessage() UserMessage {
	return UserMessage{
		TaskDescription: chatTrigger,
		PriorWork:       iterationLedger,
		Endings: endingsHeader + "\n\n### Turn t-1, which ended 2026-10-01T09:00:00Z\nIt completed.\n" +
			"What its reviewer said landed:\n\"## Done ✅\"",
		CapabilityChanges: "## What changed since your last turn\nYour access changed.\n" +
			"- Cloudflare: your Crewlet grant now sets your level to Secure (was Operate).",
	}
}
