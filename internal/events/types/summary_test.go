package types

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
)

// The summary and actor assertions are stated through the envelope rather than
// against the payload methods, because the envelope is what every consumer
// calls and where the fallbacks live.

func summaryOf(payload events.Payload, source string) string {
	event := events.NewFrom(payload, events.TraceContext{})
	event.Source = source
	return event.Summary()
}

func actorOf(payload events.Payload, source string) string {
	event := events.NewFrom(payload, events.TraceContext{})
	event.Source = source
	return event.Actor()
}

func TestSummaries(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		payload events.Payload
		source  string
		want    string
	}{{
		name:    "org names itself",
		payload: OrgStarted{OrgName: "Acme"},
		want:    "Organization 'Acme' started",
	}, {
		name:    "a stop mirrors the start",
		payload: OrgStopped{OrgName: "Acme"},
		want:    "Organization 'Acme' stopped",
	}, {
		name:    "a fire names the seat and the schedule it came from",
		payload: TaskAssigned{RoleName: "Dev", TaskID: "T-42", Schedule: "weekly-report"},
		want:    "Dev was assigned scheduled work weekly-report",
	}, {
		name:    "a turn reports its model and token total",
		payload: AgentTurnCompleted{RoleName: "CTO", Model: "gpt-4o", TotalTokens: 500},
		want:    "CTO completed LLM turn (gpt-4o, 500 tokens)",
	}, {
		name: "a prompt measurement names the tool array it was offered",
		payload: PromptSize{
			RoleName: "CTO", Phase: PhaseExecute, ApproximateTokens: 7400,
			SystemBytes: 21000, UserBytes: 800, ToolCount: 12, ToolBytes: 8200,
		},
		want: "CTO execute prompt ~7400 tokens (12 tool definitions, 8200 bytes)",
	}, {
		name: "a phase that was offered no tools says so",
		payload: PromptSize{
			RoleName: "CTO", Phase: PhaseExecute, ApproximateTokens: 5400,
			SystemBytes: 21000, UserBytes: 800,
		},
		want: "CTO execute prompt ~5400 tokens (0 tool definitions, 0 bytes)",
	}, {
		// A TURN'S END IN WORDS: it read "completed turn (failed)", a turn
		// called completed and failed in one line, with the outcome's wire
		// value in brackets.
		name:    "a failed turn is said to have failed, not to have completed",
		payload: TurnCompleted{RoleName: "Agent DevRel", ReviewOutcome: "failed"},
		want:    "Agent DevRel's turn failed",
	}, {
		name:    "a turn that is done is finished",
		payload: TurnCompleted{RoleName: "Agent DevRel", ReviewOutcome: "done"},
		want:    "Agent DevRel finished a turn",
	}, {
		name:    "a turn that goes again says so",
		payload: TurnCompleted{RoleName: "Agent DevRel", ReviewOutcome: "self_iterate"},
		want:    "Agent DevRel finished a turn and goes again",
	}, {
		name:    "a skipped turn says nothing was asked of it",
		payload: TurnCompleted{RoleName: "Agent DevRel", ReviewOutcome: "skipped"},
		want:    "Agent DevRel skipped a turn that asked nothing of it",
	}, {
		name:    "an outcome this build does not know is a finished turn, never its value",
		payload: TurnCompleted{RoleName: "Agent DevRel", ReviewOutcome: "newer_outcome"},
		want:    "Agent DevRel finished a turn",
	}, {
		name: "a failed turn says why it stopped",
		payload: AgentTurnCompleted{
			RoleName: "CTO", Failed: true, ErrorKind: "rate_limit",
		},
		want: "CTO turn failed (rate_limit)",
	}, {
		// The item is what a line about a turn beginning is read for, and
		// its KEY is the word a person knows it by.
		name: "a turn's start names the item it is on",
		payload: AgentTurnStarted{RoleName: "CTO",
			WorkItem: &WorkItem{Backend: WorkWorklet, ID: "7c1e", Key: "ENG-412"}},
		want: "CTO started a turn on ENG-412",
	}, {
		name: "a resumed segment says it resumed",
		payload: AgentTurnStarted{RoleName: "CTO", Resumed: true,
			WorkItem: &WorkItem{Backend: WorkWorklet, ID: "7c1e", Key: "ENG-412"}},
		want: "CTO resumed a turn on ENG-412",
	}, {
		// An item a tracker gave no label is still named, by the one
		// identity every backend has, rather than by nothing.
		name:    "an item with no key is named by its ref",
		payload: AgentTurnStarted{RoleName: "CTO", WorkItem: &WorkItem{Backend: WorkJira, ID: "10042"}},
		want:    "CTO started a turn on jira:10042",
	}, {
		name:    "a job that finished says so of its seat's executor",
		payload: ExecutorFinished{RoleName: "Dev"},
		want:    "Dev's executor finished",
	}, {
		// It may still be at work, so nothing says that it finished.
		name:    "a job given up with its box out of reach is not said to have finished",
		payload: ExecutorFinished{RoleName: "Dev", Unreached: true},
		want:    "Dev's executor could not be reached",
	}, {
		name:    "a turn on no item claims none",
		payload: AgentTurnStarted{RoleName: "CTO"},
		want:    "CTO started a turn",
	}, {
		name:    "an exhausted chain counts what it tried",
		payload: LLMUnavailable{RoleName: "Engineer", ProviderChain: []string{"openai", "anthropic"}},
		want:    "LLM unavailable for Engineer (2 providers tried)",
	}, {
		name:    "a chain of one counts one provider",
		payload: LLMUnavailable{RoleName: "Engineer", ProviderChain: []string{"anthropic"}},
		want:    "LLM unavailable for Engineer (1 provider tried)",
	}, {
		// The dashboard builds a branded badge from notification_source, so the
		// summary leads with the human and never repeats the integration name.
		name:    "an inbound message leads with sender and subject",
		payload: ExternalNotification{NotificationSource: "slack", Sender: "alice", Subject: "Need a hand"},
		want:    "Message from alice: Need a hand",
	}, {
		// A first-party sender is a seat's handle; the name the company knows
		// it by is what a turn's title says.
		name: "an inbound message leads with its sender's name where it has one",
		payload: ExternalNotification{
			NotificationSource: "tracker", Sender: "riley-ops", SenderName: "Riley Chen",
			Subject: "ENG-1 created",
		},
		want: "Message from Riley Chen: ENG-1 created",
	}, {
		name: "a coalesced digest leads with its latest sender's name",
		payload: ExternalNotification{
			NotificationSource: "chat", Sender: "riley-ops", SenderName: "Riley Chen",
			Messages: []CoalescedMessage{{Sender: "max-k"}, {Sender: "riley-ops"}},
		},
		want: "2 messages from Riley Chen",
	}, {
		name:    "a senderless notification still renders",
		payload: ExternalNotification{NotificationSource: "jira"},
		want:    "Notification",
	}, {
		name:    "a subject with no sender",
		payload: ExternalNotification{NotificationSource: "jira", Subject: "ACME-1"},
		want:    "Notification: ACME-1",
	}, {
		name: "a coalesced digest counts its constituents",
		payload: ExternalNotification{
			NotificationSource: "slack", Sender: "alice", Subject: "Thread",
			Messages: []CoalescedMessage{{Sender: "alice"}, {Sender: "bob"}},
		},
		want: "2 messages from alice: Thread",
	}, {
		name:    "a phase that ran in a box is badged with its harness",
		payload: AgentPhaseCompleted{RoleName: "Dev", Phase: PhaseExecute, Harness: "claude-code"},
		want:    "Dev execute [sandbox:claude-code]",
	}, {
		name:    "a phase that names its box and no harness is still badged",
		payload: AgentPhaseCompleted{RoleName: "Dev", Phase: PhaseExecute, SandboxID: "sb-1"},
		want:    "Dev execute [sandbox:?]",
	}, {
		name:    "a phase reports its structured decision",
		payload: AgentPhaseCompleted{RoleName: "Dev", Phase: PhaseReview, Decision: "self_iterate", Model: "gpt-4o", TotalTokens: 12},
		want:    "Dev review → self_iterate (gpt-4o, 12 tokens)",
	}, {
		name:    "a failed phase names its error kind",
		payload: AgentPhaseCompleted{RoleName: "Dev", Phase: PhaseExecute, Failed: true, ErrorKind: "rate_limit"},
		want:    "Dev execute ✗ failed (rate_limit)",
	}, {
		// The harness and the tokens: which run it was, and what it cost.
		name: "a collected launch names its harness and what it spent",
		payload: ExecutorCollected{RoleName: "Dev", Harness: "claude-code",
			InputTokens: 9000, OutputTokens: 700, TotalTokens: 9700},
		want: "Dev's executor launch was collected (claude-code, 9700 tokens)",
	}, {
		name:    "a failed launch names its error kind",
		payload: ExecutorCollected{RoleName: "Dev", Failed: true, ErrorKind: "launch_failed"},
		want:    "Dev's executor launch failed (?, launch_failed)",
	}, {
		// WHAT A REFUSED ANSWER CAME TO IS ROUNDED UP, so a byte past the
		// bound never reads as the bound itself, and the bound named is the
		// one the route's answer was held to. AND A REFUSED REPLY SAYS WHAT
		// IS RECORDED OF IT: refused, its executor to be resumed told so
		// (ADR-0114), never told already, which a let-go before any turn
		// told it would leave false. Mutation: state the figure in
		// kept.Size and the reply reads "512 KiB, past the 512 KiB"; word
		// both routes alike and an answer by turn names a record it never
		// weighed, or a refused reply a question still waiting for a
		// shorter one, which nothing is.
		name: "a reply a byte past what its run's record carries reads past it",
		payload: ExecutorAnswered{RoleName: "Dev", Via: AnswerViaChat, Outcome: AnswerTooLarge,
			AnswerBytes: 512<<10 + 1, AnswerMaxBytes: 512 << 10},
		want: "Dev was answered with a reply of 513 KiB, past the 512 KiB its executor's record can " +
			"carry as an answer, so the reply was refused; its executor is resumed told it did not " +
			"reach it, to ask again for less or carry on without it",
	}, {
		// A REFUSED REPLY LET GO OF SAYS SO, as a refusal no turn told the
		// run of: the reply goes back to the seat and the question waits
		// again, which the too_large record before it did not say
		// (ADR-0114). Mutation: word a chat `declined` as an answer the
		// executor could not carry on with, and the feed keeps "is resumed
		// told" for a run waiting on its question again.
		name: "a refused reply let go of says the question waits again",
		payload: ExecutorAnswered{RoleName: "Dev", Via: AnswerViaChat, Outcome: AnswerDeclined,
			AnswerBytes: 3 << 20, AnswerMaxBytes: 512 << 10},
		want: "Dev was answered with a reply of 3.0 MiB, too large for its executor to take, and the " +
			"executor could not be resumed told so: the reply goes back to the seat as the message it " +
			"was, and the question waits for an answer again",
	}, {
		name: "an answer by turn past a page names what an answer may be",
		payload: ExecutorAnswered{RoleName: "Dev", Via: AnswerViaOperator, Outcome: AnswerTooLarge,
			AnswerBytes: 16<<10 + 1, AnswerMaxBytes: 16 << 10},
		want: "Dev was answered with an answer of 17 KiB, past the 16 KiB an answer may be; the " +
			"question is still waiting for a shorter one",
	}, {
		// A WITHDRAWN QUESTION WAS NOBODY'S ANSWER (ADR-0213), and the record
		// names both ends that withdraw one, since it does not say which.
		// Mutation: let it fall through to "was answered", and the feed says a
		// person answered a question nobody did; name the cap alone, and a
		// deadline's reads as a cap's.
		name:    "a question withdrawn at the turn's cap or deadline reads as no answer",
		payload: ExecutorAnswered{RoleName: "Dev", Outcome: AnswerWithdrawn},
		want: "Dev had its executor's question withdrawn unanswered: the executor was ended at its " +
			"turn's cap or wall-clock deadline, and no answer is waited for",
	}, {
		name:    "a guard breach names the invariant",
		payload: TurnGuardBreach{RoleName: "Dev", Kind: GuardStall, Detail: "unchanged artifact"},
		want:    "Dev guard stall: unchanged artifact",
	}, {
		name:    "a prefetch summary counts its blocks",
		payload: PrefetchSummary{RoleName: "Dev", ThreadContextHit: true, SystemsHit: true},
		want:    "Dev prefetch: 2/3 hits",
	}, {
		// THE DENOMINATOR IS THE NUMBER OF BLOCKS, and it was a literal
		// beside a hand-written list with nothing holding the two
		// together. A count that goes on saying one number after a block
		// lands or leaves reads to an operator as a turn that hit
		// everything — or, on a turn that hit them all, as "4/3".
		name: "every block hit counts, and the denominator follows",
		payload: PrefetchSummary{RoleName: "Dev",
			ThreadContextHit: true, OpenAsksHit: true, SystemsHit: true},
		want: "Dev prefetch: 3/3 hits",
	}, {
		name:    "a config revision names its summary",
		payload: ConfigRevisionActivated{RevisionID: "r-2", RevisionSummary: "add engineer"},
		want:    "Config revision activated: add engineer",
	}, {
		name:    "an applied revision",
		payload: ConfigRevisionApplied{RevisionID: "r-2", Status: ApplyOK},
		want:    "Config revision r-2 applied",
	}, {
		name:    "a failed apply names the error",
		payload: ConfigRevisionApplied{RevisionID: "r-2", Status: ApplyError, Error: "bad dsn"},
		want:    "Config revision r-2 failed: bad dsn",
	}, {
		// RoundNum is 0-based, and -1 on the opening update every phase
		// publishes before its first provider call. Both were rendered wrong:
		// the sentinel reached the line as "round -1", and the first real round
		// printed no round at all.
		name:    "the opening update reports no round yet",
		payload: AgentTurnProgress{RoleName: "Dev", Phase: PhaseExecute, RoundNum: -1},
		want:    "Dev working (execute)",
	}, {
		name:    "the first completed round is round 1",
		payload: AgentTurnProgress{RoleName: "Dev", Phase: PhaseExecute, RoundNum: 0},
		want:    "Dev working (execute, round 1)",
	}, {
		name:    "later rounds count on from there",
		payload: AgentTurnProgress{RoleName: "Dev", Phase: PhaseReview, RoundNum: 2},
		want:    "Dev working (review, round 3)",
	}, {
		name: "a sign-in names its method and its second factor",
		payload: IAMSessionStarted{Login: "jane.doe", Method: SignInPassword,
			SecondFactor: FactorTOTP},
		want: "jane.doe signed in (password and authenticator app)",
	}, {
		// THE WORDS A PERSON READS, never the wire values.
		name:    "a token's sign-in names the method in words",
		payload: IAMSessionStarted{Login: "token:ci", Method: SignInToken},
		want:    "token:ci signed in (API token)",
	}, {
		name: "a mint names the credential in words",
		payload: IAMCredentialMinted{Credential: "c-1", Kind: CredentialTOTP,
			Owner: "p-1"},
		want: "Authenticator app created for p-1",
	}, {
		name:    "a revocation of an unnamed kind still reads as a sentence",
		payload: IAMCredentialRevoked{Credential: "c-1", Owner: "p-1"},
		want:    "A credential revoked for p-1",
	}, {
		name:    "a device added says whose",
		payload: IAMDeviceAdded{Device: "d-1", Person: "p-1", Login: "jane.doe"},
		want:    "jane.doe turned notifications on in a browser",
	}, {
		name:    "a device removed says who",
		payload: IAMDeviceRemoved{Device: "d-1", Person: "p-1", By: "jane.doe", OperatorID: "pat:c-1"},
		want:    "jane.doe turned notifications off in one of their browsers",
	}, {
		name:    "a sign-out nobody could be named for names no author",
		payload: IAMSessionEnded{Person: "p-1", Lineage: "0192aabbccddeeff", Reason: EndLogout},
		source:  "node-a",
		want:    "Session 0192aabb of p-1 ended (logout)",
	}, {
		name:    "a sign-out everywhere says every session",
		payload: IAMSessionEnded{Person: "p-1", Reason: EndLogoutAll, By: "jane.doe"},
		want:    "Every session of p-1 ended (logout_all)",
	}, {
		// THE COUNT IS EVERY SOURCE'S, and the one that sent most of it
		// leads, because that is what a reader of the feed sorts by.
		name: "a minute of failures counts every source and leads with the busiest",
		payload: IAMLoginFailures{Sources: []SourceFailures{
			{Source: "203.0.113.9", Failures: 6}, {Source: "198.51.100.4", Failures: 1}}},
		want: "7 failed attempt(s) in one minute from 2 source(s); most from 203.0.113.9 (6)",
	}, {
		name: "the overflow counts what came from sources past the cap",
		payload: IAMLoginFailures{Sources: []SourceFailures{{Failures: 2}},
			Overflow: 900},
		want: "902 failed attempt(s) in one minute from 1 source(s); most from an " +
			"unidentified client (2); 900 more from other addresses",
	}, {
		name: "an unverifiable record names the key and what the node holds",
		payload: RecordUnverifiable{Domain: "iam", KeyID: "k3",
			Held: []string{"k2", "k1"}},
		want: `iam record signed under key "k3", which this node does not hold ` +
			`(it holds k1, k2); nothing under it is applied until it does`,
	}, {
		name:    "a frame that is not a frame names no key",
		payload: RecordTampered{Domain: "tracker", Position: "CREWLET_TRACKER_LOG@1:918"},
		want:    "tracker record at CREWLET_TRACKER_LOG@1:918 fails its signature under no key (not a signed frame); the applier stopped",
	}, {
		name:    "a spent recovery code says how many are left",
		payload: IAMRecoveryCodeUsed{Login: "jane.doe", Remaining: 0},
		want:    "jane.doe used a recovery code (0 left)",
	}, {
		// WHAT IT MEANS, because the reader acts on the password.
		name: "a second factor at its ceiling says the password is known",
		payload: IAMSecondFactorThrottled{Person: "p-1", Login: "jane.doe",
			Remote: "203.0.113.9"},
		want: "Too many wrong two-step codes for jane.doe, the last from " +
			"203.0.113.9. Someone may know their password.",
	}, {
		name:    "a reset link issued says it is a reset",
		payload: IAMPasswordResetIssued{Person: "p-1", Credential: "c-1"},
		want:    "Password reset link issued for p-1",
	}, {
		// A FIRST LINK IS NOT A RESET: there was no password to reset.
		name:    "a first password link says it is the first",
		payload: IAMPasswordResetIssued{Person: "p-1", Credential: "c-1", First: true},
		want:    "First password link issued for p-1",
	}, {
		name:    "a reset spent says what it ended",
		payload: IAMPasswordReset{Person: "p-1", Login: "jane.doe"},
		want: "jane.doe set a new password with a reset link and was signed " +
			"out everywhere",
	}, {
		// AND A FIRST PASSWORD ENDS NOTHING, so it does not claim to.
		name:    "a first password spent claims to end nothing",
		payload: IAMPasswordReset{Person: "p-1", Login: "jane.doe", First: true},
		want:    "jane.doe set their first password",
	}, {
		name:    "a grant change lists both directions",
		payload: IAMGrantsChanged{Person: "p-1", Added: []string{"admin"}, Removed: []string{"worklet", "doclet"}},
		want:    "Access for p-1 changed: +admin; -worklet, -doclet",
	}, {
		name:    "a skip names the seat and the reason",
		payload: NotificationSkipped{Handle: "swe", Reason: "human seat", NotificationSource: "jira"},
		want:    "Skipped for swe: human seat",
	}, {
		// The detail rides apart from the reason on the record, and
		// beside it on the line: which payload a parser refused is what
		// an operator reads the skip for.
		name: "a skip's detail follows its reason",
		payload: NotificationSkipped{Reason: "parse failed", Detail: "no issue in the payload",
			NotificationSource: "jira"},
		want: "Skipped: parse failed: no issue in the payload",
	}, {
		name: "an import's end names its source and what landed",
		payload: CodeImported{RepoName: "web", URL: "https://example.com/acme/web.git", Chunks: 2, Refs: 1001,
			Bytes: 4096, DefaultBranch: "main"},
		want: "system imported web from https://example.com/acme/web.git: 1001 ref(s), 4096 bytes in 2 chunk(s)",
	}, {
		name: "an import ended short says so",
		payload: CodeImported{RepoName: "web", URL: "https://example.com/acme/web.git", DefaultBranch: "main",
			Error: "blob 0123abcd is past code.limits.max_blob_bytes"},
		want: "system imported web from https://example.com/acme/web.git: 0 ref(s), 0 bytes in 0 chunk(s), " +
			"ended short of its source",
	}}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := summaryOf(tc.payload, tc.source); got != tc.want {
				t.Errorf("summary = %q, want %q", got, tc.want)
			}
		})
	}
}

// An unregistered type still summarises: the envelope title-cases its type
// string, which is what a node one version behind shows for an event it has
// never heard of.
func TestUnknownTypeSummarisesFromItsTypeString(t *testing.T) {
	t.Parallel()
	event := &events.Event{Type: "some_custom_event"}
	if got := event.Summary(); got != "Some Custom Event" {
		t.Errorf("summary = %q, want %q", got, "Some Custom Event")
	}
}

// No summary may say nothing, and none may open with a blank actor slot.
//
// A leading space is the specific failure mode of porting an actor-led
// f-string: " completed task T-42" is what interpolating an unresolved actor
// produces. An empty line is the other one — "" is the contract's
// defer-to-default signal, so an accidental one silently replaces a real
// summary with the title-cased type string.
//
// Asserted through the envelope, twice: with a publisher (the ordinary case)
// and with nothing at all, where the chain bottoms out at the engine itself.
// Both must produce a line, for a zero payload and a populated one alike.
func TestEverySummaryIsSpoken(t *testing.T) {
	t.Parallel()
	for _, prototype := range catalogue() {
		t.Run(prototype.EventType(), func(t *testing.T) {
			t.Parallel()
			for _, source := range []string{"engine", ""} {
				for _, payload := range []events.Payload{prototype, filled(prototype)} {
					got := summaryOf(payload, source)
					if strings.TrimSpace(got) == "" {
						t.Errorf("%T with source %q summarises to nothing", payload, source)
					}
					if strings.HasPrefix(got, " ") {
						t.Errorf("%T with source %q opens with a blank slot: %q",
							payload, source, got)
					}
				}
			}
		})
	}
}

// Every payload that KNOWS a link of the chain must contribute it.
//
// Derived from the wire tags rather than from a list, because the failure it
// guards is a new event carrying a role and not implementing Roler: the seat
// would be invisible to the chain, its turns would be attributed to whatever
// published them, and nothing would fail — the summary would just quietly name
// the wrong party.
func TestPayloadsContributeWhatTheyKnow(t *testing.T) {
	t.Parallel()
	for _, prototype := range catalogue() {
		t.Run(prototype.EventType(), func(t *testing.T) {
			t.Parallel()
			payload := filled(prototype)
			fields := map[string]json.RawMessage{}
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatalf("remap: %v", err)
			}

			if value, carries := fields["role"]; carries {
				roler, ok := payload.(events.Roler)
				if !ok {
					t.Fatalf("%T carries a role but does not implement Roler", payload)
				}
				if quoted(roler.Role()) != string(value) {
					t.Errorf("Role() = %s, want the role field %s",
						quoted(roler.Role()), value)
				}
			}
			if value, carries := fields["agent_id"]; carries {
				identified, ok := payload.(events.AgentIdentified)
				if !ok {
					t.Fatalf("%T carries an agent id but does not implement AgentIdentified",
						payload)
				}
				if quoted(identified.AgentID()) != string(value) {
					t.Errorf("AgentID() = %s, want the agent_id field %s",
						quoted(identified.AgentID()), value)
				}
			}
		})
	}
}

func quoted(s string) string {
	out, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(out)
}

// The actor chain, pinned link by link. It is one order resolved in one place,
// and these are the questions it answers.
func TestActorChain(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		payload events.Payload
		source  string
		want    string
	}{{
		name: "an explicit override beats everything below it",
		// An inbound message's actor is the human who sent it. Without the
		// override the envelope reports a Slack message's actor as
		// "notification_service.slack" — a machine name in a column of human
		// ones, beside a badge already built from the same string.
		payload: ExternalNotification{
			NotificationSource: "slack", Sender: "Dana", Agent: "a1",
		},
		source: "notification_service.slack",
		want:   "Dana",
	}, {
		name:    "the payload's role beats the publisher",
		payload: TaskAssigned{RoleName: "Engineer", Agent: "a1"},
		source:  "task_engine",
		want:    "Engineer",
	}, {
		name:    "the publisher beats the agent id",
		payload: TaskAssigned{Agent: "a1"},
		source:  "task_engine",
		want:    "task_engine",
	}, {
		// The tail. A seat whose role and publisher are both unset is still
		// attributable, which is the whole reason the chain has a fourth link.
		name:    "the agent id answers when role and publisher are both empty",
		payload: TaskAssigned{Agent: "a1"},
		want:    "a1",
	}, {
		name:    "an override that names nobody defers to the chain",
		payload: ExternalNotification{NotificationSource: "slack", Agent: "a1"},
		source:  "notification_service.slack",
		want:    "notification_service.slack",
	}, {
		name:    "an override, no publisher, and only an agent id",
		payload: ExternalNotification{NotificationSource: "slack", Agent: "a1"},
		want:    "a1",
	}, {
		name:    "nothing at all is the engine itself",
		payload: ScheduledTaskFired{},
		want:    "system",
	}}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := actorOf(tc.payload, tc.source); got != tc.want {
				t.Errorf("actor = %q, want %q", got, tc.want)
			}
		})
	}
}

// The resolved actor is what a summary leads with, whichever link produced it.
func TestSummaryLeadsWithTheResolvedActor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		payload events.Payload
		source  string
		want    string
	}{{
		name:    "from the payload's role",
		payload: TaskAssigned{RoleName: "Dev", TaskID: "T-42", Schedule: "weekly-report"},
		source:  "task_engine",
		want:    "Dev was assigned scheduled work weekly-report",
	}, {
		// The event that has no role of its own: the publisher is what
		// the chain resolves to, and the summary names it.
		name:    "from the publisher",
		payload: OrgStarted{},
		source:  "Acme",
		want:    "Organization 'Acme' started",
	}, {
		name:    "from the agent id, when nothing else names anyone",
		payload: TaskAssigned{Agent: "a1", TaskID: "T-42", Schedule: "weekly-report"},
		want:    "a1 was assigned scheduled work weekly-report",
	}, {
		// The payload's OWN sender beats the publisher, because a
		// message the bus published on somebody's behalf is still that
		// person's message.
		name: "from the payload's own sender",
		payload: MeetMessageSent{
			MeetID: uuid.MustParse("7f3c2a90-0000-4000-8000-000000000001"), Seq: 3, Sender: "PM",
		},
		source: "meet",
		want:   "PM said in meet 7f3c2a90-0000-4000-8000-000000000001 (message 3)",
	}}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := summaryOf(tc.payload, tc.source); got != tc.want {
				t.Errorf("summary = %q, want %q", got, tc.want)
			}
		})
	}
}
