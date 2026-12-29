package prompts

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/org"
)

// The (human) marker is load-bearing: it is how an agent knows this
// colleague replies asynchronously over an external surface rather than
// running a turn.
func TestHumanSeatsAreMarkedInBothIdentityRenderings(t *testing.T) {
	t.Parallel()
	s := seatIn(mixedAcme(), "eng")
	contains(t, BuildExecutor(s, ExecutorInput{}).Text, "**Reports to:** Sarah Chen (human)")
	contains(t, BuildIdentityLine(s), "Sarah Chen (human)")
}

// A TITLE SAYS WHAT A SEAT DOES WHERE ITS NAME DOES NOT: wherever the prompt
// introduces a seat (itself, its manager, its reports, its roster), the title
// stands beside the name, so a lead whose reports are "Ada" and "Captain
// Biscuit" still knows which one writes the code.
func TestATitleStandsBesideTheNameWhereverASeatIsIntroduced(t *testing.T) {
	t.Parallel()
	o := &org.Organization{
		Roles: []*org.Role{
			{Name: "Sarah", Title: "Founder", Kind: org.KindHuman, DeclaredHandle: "sarah", Manages: []string{"grace"}},
		},
		Units: []*org.Unit{{
			Name: "Eng", Type: org.UnitTypeTeam, Lead: "grace",
			Roles: []*org.Role{
				{Name: "Grace", Title: "Engineering Manager", DeclaredHandle: "grace"},
				{Name: "Captain Biscuit", Title: "Software Engineer", DeclaredHandle: "biscuit"},
				{Name: "Ada", DeclaredHandle: "ada"},
			},
		}},
	}
	o.Name = "Acme"
	o.Normalize()

	report := seatIn(o, "biscuit")
	contains(t, BuildExecutor(report, ExecutorInput{}).Text,
		"You are **Captain Biscuit**, Software Engineer at **Acme**.",
		"**Reports to:** Grace (Engineering Manager)")
	contains(t, BuildIdentityLine(seatIn(o, "grace")),
		"You are **Grace**, Engineering Manager at **Acme** (reports to: Sarah (Founder, human)).")

	// A seat with no title reads exactly as before.
	contains(t, BuildIdentityLine(seatIn(o, "ada")), "You are **Ada** at **Acme**")

	lead := BuildExecutor(seatIn(o, "grace"), ExecutorInput{}).Text
	contains(t, lead,
		"Captain Biscuit (Software Engineer)",
		"- **Captain Biscuit**, Software Engineer (biscuit)",
		"- **Ada** (ada)")
}

func TestHumanColleaguesNoteAppearsOnlyInMixedOrgs(t *testing.T) {
	t.Parallel()
	mixed := BuildExecutor(seatIn(mixedAcme(), "eng"), ExecutorInput{}).Text
	contains(t, mixed, "## Human colleagues", "never by calling a meet", "They answer later",
		// Both markers, because the identity line and the roster mark a
		// person differently, and a note naming one would leave the other
		// unexplained.
		"(human)", "**human teammate**")

	// A pure-agent company's prompts are unchanged by the feature existing.
	excludes(t, BuildExecutor(engineer(), ExecutorInput{}).Text, "## Human colleagues")
}

// A human member's roster block renders their external identities and
// availability; how a reachable person is handed work is said ONCE, in the
// `## Human colleagues` note, not per profile out of the allowance.
func TestRosterRendersHumanMemberBlock(t *testing.T) {
	t.Parallel()
	o := &org.Organization{
		PeopleApps: map[string]org.PeopleApp{
			"lounge":    {Title: "Acme Lounge"},
			"acme":      {Title: "Acme", Mention: []string{"@[", "]"}},
			"acme_wiki": {Title: "Acme Wiki", AccountAt: "acme"},
		},
		Units: []*org.Unit{{
			Name: "Eng Team",
			Type: org.UnitTypeTeam,
			Lead: "lead",
			Roles: []*org.Role{
				{Name: "Lead", DeclaredHandle: "lead"},
				{
					Name: "Sarah Chen",
					Kind: org.KindHuman,
					Contact: &org.HumanContact{
						Accounts: map[string]string{"lounge": "u-sarah", "acme": "5b10-s"},
					},
					Availability: "CET business hours",
				},
				{Name: "Engineer", DeclaredHandle: "eng"},
			},
		}},
	}
	o.Name = "Acme"
	o.Normalize()
	p := BuildExecutor(seatIn(o, "lead"), ExecutorInput{}).Text

	contains(t, p, "**Sarah Chen** (sarah-chen) — **human teammate**")
	// Identities render generically, labelled by the app. An account at a
	// module is one at its products too and renders ONCE, under the module:
	// twice would read as two different accounts.
	contains(t, p, "Acme Lounge ID: u-sarah", "Acme ID: 5b10-s")
	excludes(t, p, "Acme Wiki ID:")
	contains(t, p, "Availability: CET business hours")
	if got := strings.Count(p, "PM tool"); got != 1 {
		t.Errorf("how to hand a person work is said %d times, want once — in the note", got)
	}
	// Agent members keep the plain rendering.
	contains(t, p, "**Engineer** (eng)")
}

// An unresolved ${VAR} is omitted, never rendered verbatim: a literal
// "${JANE_ID}" in a roster is a mention that can never match an account, and
// the failure surfaces as a person who mysteriously never gets pinged.
func TestRosterOmitsUnresolvedContactReferences(t *testing.T) {
	t.Parallel()
	o := &org.Organization{
		Name:       "Acme",
		PeopleApps: onTheLounge(),
		Units: []*org.Unit{{
			Name: "Eng Team",
			Type: org.UnitTypeTeam,
			Lead: "lead",
			Roles: []*org.Role{
				{Name: "Lead", DeclaredHandle: "lead"},
				{
					Name:    "Sarah Chen",
					Kind:    org.KindHuman,
					Contact: &org.HumanContact{Accounts: map[string]string{"lounge": "${SARAH_ACCOUNT_ID}"}},
				},
			},
		}},
	}
	o.Normalize()
	seat := seatIn(o, "lead")

	excludes(t, BuildExecutor(seat, ExecutorInput{}).Text, "${SARAH_ACCOUNT_ID}", "Acme Lounge ID:")

	seat.Env = func(name string) (string, bool) {
		return "acc-resolved", name == "SARAH_ACCOUNT_ID"
	}
	contains(t, BuildExecutor(seat, ExecutorInput{}).Text, "Acme Lounge ID: acc-resolved")
}

// A seat missing its chart renders the phase contract and no identity,
// rather than taking the turn down: a prompt without an identity line is
// degraded, a panicking prompt builder is a dead turn.
func TestZeroSeatRendersTheContractWithoutPanicking(t *testing.T) {
	t.Parallel()
	var s Seat
	contains(t, BuildExecutor(s, ExecutorInput{}).Text, "## Your turn")
	contains(t, BuildReview(s, ReviewInput{}).Text, "## REVIEW phase")
	excludes(t, BuildExecutor(s, ExecutorInput{}).Text, "## Your Identity")
}

// A PERSON WITH NO CHAT ACCOUNT HAS NOBODY TO @-MENTION — ON A VENDOR'S CHAT.
//
// A human seat may hold no contact identity (signs in to the dashboard, never
// joined the chat); a roster telling an agent to mention them addresses a handle
// resolving to nobody, which reads to everyone else as work handed over. The
// company is VALIDATED first, so the case certifies a state a company can be
// in. The engine's own chat is the next case.
func TestRosterOffersNoMentionForAPersonWithNoChatAccount(t *testing.T) {
	t.Parallel()
	o := &org.Organization{
		Name:       "Acme",
		PeopleApps: onTheLounge(),
		Units: []*org.Unit{{
			Name: "Eng Team",
			Type: org.UnitTypeTeam,
			Lead: "lead",
			Roles: []*org.Role{
				{Name: "Lead", DeclaredHandle: "lead"},
				{
					Name:    "Jane Founder",
					Kind:    org.KindHuman,
					Contact: &org.HumanContact{},
				},
			},
		}},
	}
	o.Normalize()
	if err := o.Validate(); err != nil {
		t.Fatalf("a chart holding a person with no chat account is refused: %v", err)
	}
	p := BuildExecutor(seatIn(o, "lead"), ExecutorInput{}).Text

	contains(t, p, "**Jane Founder** (jane-founder) — **human teammate**")
	excludes(t, p, "Crewlet ID:", "crewlet")
	contains(t, p, "nobody to @-mention", "assign their work to them in the PM tool")

	// A colleague WITH a reachable account is mentioned as the note says,
	// and the profile says nothing that would contradict it.
	o.Units[0].Roles[1].Contact.Accounts = map[string]string{"lounge": "u-jane"}
	o.Normalize()
	with := BuildExecutor(seatIn(o, "lead"), ExecutorInput{}).Text
	contains(t, with, "Acme Lounge ID: u-jane", "Reach them with an @-mention")
	excludes(t, with, "nobody to @-mention")
}

// ON THE ENGINE'S OWN CHAT, A PERSON ANSWERS TO THEIR SEAT'S HANDLE.
//
// Chatlet reads a handle: `@jane-founder` in a room reaches the seat's holder
// and `send_dm` opens a conversation, with no vendor account behind either. So
// the person with no contact identity above is addressable there, not "nobody
// to @-mention", which would route everything through the PM tool. A
// code-host account stays listed beside the handle. The profile names the
// handle only; reaching and handing work is the `## Human colleagues` note's,
// which on Chatlet names the handle and `send_dm`.
func TestRosterOffersAPersonsHandleOnChatlet(t *testing.T) {
	t.Parallel()
	o := &org.Organization{
		Name: "Acme",
		Units: []*org.Unit{{
			Name: "Eng Team",
			Type: org.UnitTypeTeam,
			Lead: "lead",
			Roles: []*org.Role{
				{Name: "Lead", DeclaredHandle: "lead"},
				{
					Name:    "Jane Founder",
					Kind:    org.KindHuman,
					Contact: &org.HumanContact{},
				},
			},
		}},
	}
	o.Normalize()
	if err := o.Validate(); err != nil {
		t.Fatalf("a chart holding a person with no chat account is refused: %v", err)
	}
	seat := seatIn(o, "lead")
	seat.Chatlet = true
	p := BuildExecutor(seat, ExecutorInput{}).Text

	contains(t, p, "**Jane Founder** (jane-founder) — **human teammate**",
		"  - Chat: @jane-founder", "mention them by the @handle their profile gives",
		"`send_dm`")
	excludes(t, p, "nobody to @-mention", "Working with them")

	// AND AN ACCOUNT ON AN APP IS STILL LISTED, beside the handle.
	o.PeopleApps = map[string]org.PeopleApp{"hub": {Title: "Acme Hub", Mention: []string{"@", ""}}}
	o.Units[0].Roles[1].Contact.Accounts = map[string]string{"hub": "jane"}
	o.Normalize()
	seat = seatIn(o, "lead")
	seat.Chatlet = true
	with := BuildExecutor(seat, ExecutorInput{}).Text
	contains(t, with, "Acme Hub ID: jane", "  - Chat: @jane-founder")
	excludes(t, with, "nobody to @-mention", "Working with them")
}

// A PERSON IS NAMED ON A CONNECTED APP AS ITS MODULE SAYS, beside each of their
// accounts, two that read alike among them. An account where nobody can be named
// gives an agent nobody to mention.
func TestRosterTellsHowToNameAPersonOnAConnectedApp(t *testing.T) {
	t.Parallel()
	contact := &org.HumanContact{}
	o := &org.Organization{
		Name: "Acme",
		PeopleApps: map[string]org.PeopleApp{
			"desk":    {Title: "Acme Desk"},
			"tracker": {Title: "Acme Tracker", Mention: []string{"@[", "]"}},
		},
		Units: []*org.Unit{{
			Name: "Eng Team",
			Type: org.UnitTypeTeam,
			Lead: "lead",
			Roles: []*org.Role{
				{Name: "Lead", DeclaredHandle: "lead"},
				{Name: "Jane Founder", Kind: org.KindHuman, Contact: contact},
			},
		}},
	}
	told := func(accounts map[string]string) string {
		contact.Accounts = accounts
		o.Normalize()
		return BuildExecutor(seatIn(o, "lead"), ExecutorInput{}).Text
	}
	p := told(map[string]string{"tracker": "jane"})
	contains(t, p, "  - Acme Tracker ID: jane", "  - To mention them on Acme Tracker, write: @[jane]")
	excludes(t, p, "nobody to @-mention")

	p = told(map[string]string{"desk": "jane"})
	contains(t, p, "  - Acme Desk ID: jane", "nobody to @-mention")
	excludes(t, p, "To mention them on")

	contains(t, told(map[string]string{"desk": "jane", "tracker": "jane"}), "  - Acme Tracker ID: jane", "  - Acme Desk ID: jane")
}

// -- Document structure ---------------------------------------------------

// heading is one ATX heading a builder emitted: its level and its words.
type heading struct {
	level int
	text  string
}

// headingsIn reads the ATX headings out of a rendered prompt, skipping
// anything inside a fenced block — a tool catalogue carries shell samples,
// and `# install deps` is a comment rather than a section.
func headingsIn(prompt string) []heading {
	var out []heading
	fence := ""
	for line := range strings.SplitSeq(prompt, "\n") {
		if fence != "" {
			if strings.HasPrefix(line, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			fence = line[:3]
			continue
		}
		hashes := len(line) - len(strings.TrimLeft(line, "#"))
		if hashes == 0 || hashes > 6 || !strings.HasPrefix(line[hashes:], " ") {
			continue
		}
		out = append(out, heading{level: hashes, text: strings.TrimSpace(line[hashes:])})
	}
	return out
}

// EVERY SECTION OF A PHASE PROMPT IS A SIBLING.
//
// These documents are flat: policies are not part of the identity, nor the
// tool catalogue of the turn contract. A single `#` over a run of `##` says
// otherwise to every reader: the model, anything summarising one, and the
// dashboard's prompt outline. Asserted because nothing else would notice.
func TestEveryHeadingAPromptBuilderEmitsIsASibling(t *testing.T) {
	t.Parallel()
	seat := lead()
	// Zero inputs, so every heading counted below is one a builder in this
	// package wrote — not one a caller passed in a catalogue or a skill body.
	for name, prompt := range map[string]string{
		"executor": BuildExecutor(seat, ExecutorInput{}).Text,
		"review":   BuildReview(seat, ReviewInput{}).Text,
	} {
		found := headingsIn(prompt)
		// Guard the guard: a builder that emitted no heading at all would
		// satisfy "every heading is level 2" without meaning anything.
		if len(found) == 0 {
			t.Errorf("%s: no headings at all — this case would pass on an empty prompt", name)
		}
		for _, h := range found {
			if h.level != 2 {
				t.Errorf("%s: %q is an h%d among siblings at h2 — it claims the "+
					"sections after it are part of it", name, h.text, h.level)
			}
		}
	}
}

// THE ASK IS A SECTION OF THE MESSAGE, NOT A LINE INSIDE THE BLOCK ABOVE IT:
// as a bare label under the earlier turns' heading, the newest thing anybody
// said would be filed under that account. Every block here is a peer.
func TestTheUserMessagesBlocksAreAllPeers(t *testing.T) {
	t.Parallel()
	msg := BuildPhaseUserMessage(UserMessage{
		TaskDescription: "THE-ASK",
		PriorWork:       "PRIOR-WORK",
		Endings:         turnWords.header + "\n\nHOW-EARLIER-TURNS-ENDED",
	}).Text
	var levels []int
	var texts []string
	for _, h := range headingsIn(msg) {
		levels = append(levels, h.level)
		texts = append(texts, h.text)
	}
	if !slices.Contains(texts, "Task") {
		t.Fatalf("the ask has no heading of its own: %q", texts)
	}
	for i, level := range levels {
		if level != 2 {
			t.Errorf("%q is an h%d — the message's blocks are peers", texts[i], level)
		}
	}
}

// A SEAT WHOSE CONTACT IDENTITIES THE DIRECTORY WITHHOLDS RENDERS NONE.
//
// A suspended person's chat message already resolves to an outside party; a
// roster still printing their account would have an agent DM somebody the
// company off-boarded. The seat stays (its work waits for the next holder),
// and the prompt does not say WHY: a person's standing is not an agent's
// business. The control is the same roster with nothing withheld.
func TestRosterRendersNoIdentityForAWithheldSeat(t *testing.T) {
	t.Parallel()
	o := &org.Organization{
		Name:       "Acme",
		PeopleApps: onTheLounge(),
		Units: []*org.Unit{{
			Name: "Eng Team",
			Type: org.UnitTypeTeam,
			Lead: "lead",
			Roles: []*org.Role{
				{Name: "Lead", DeclaredHandle: "lead"},
				{
					Name: "Sarah Chen", Kind: org.KindHuman,
					Contact:      &org.HumanContact{Accounts: map[string]string{"lounge": "acc-human"}},
					Availability: "CET business hours",
				},
			},
		}},
	}
	o.Normalize()
	seat := seatIn(o, "lead")

	contains(t, BuildExecutor(seat, ExecutorInput{}).Text, "Acme Lounge ID: acc-human")

	seat.Withheld = func(handle string) bool { return handle == "sarah-chen" }
	p := BuildExecutor(seat, ExecutorInput{}).Text
	contains(t, p, "**Sarah Chen** (sarah-chen) — **human teammate**",
		"cannot be reached on any chat or code-host account",
		"in the PM tool, assigned to the seat",
		"Availability: CET business hours")
	excludes(t, p, "acc-human", "Acme Lounge ID:", "nobody to @-mention",
		"suspended", "removed", "retired")
}

// A SEAT THAT CAN ASK IS TOLD WHEN TO ASK FOR A DECISION, AND TO STOP.
//
// The ask's shape is the `decision` argument's own schema, which reaches the
// model with the tool, so the section must not list it again; it says when to
// ask and that asking ends the branch (a seat that carried on has decided for
// the person). Gated on the tool it names: a seat without it is told nothing.
func TestTheExecutorIsToldToAskAndStopOnTheBranch(t *testing.T) {
	t.Parallel()
	asking := BuildExecutor(engineer(), ExecutorInput{
		AvailableTools: []string{"comment_on_work_item"},
	}).Text
	contains(t, asking,
		"## When a decision is not yours to make",
		"an `ask` and a `decision`",
		"`comment_on_work_item`", "`create_work_item`",
		"the answers you expect, the one you recommend and why",
		"Don't choose for them", "then end the turn. Their answer wakes you.")
	excludes(t, asking, "Two to four options", "`approver`", "`contributor`")
	// AFTER THE CONTRACT, which it qualifies, and before the tools.
	if strings.Index(asking, "## When a decision") < strings.Index(asking, "## Your turn") {
		t.Error("the escalation guidance renders before the turn contract it qualifies")
	}
	excludes(t, BuildExecutor(engineer(), ExecutorInput{
		AvailableTools: []string{"post_message"},
	}).Text, "## When a decision is not yours to make")
}

// A TURN THAT ASKS NOBODY IS TOLD THAT AND NOTHING OF HOW TO ASK, whatever its surface
// holds: every such call is refused. Nor does it choose for whoever decides: what needs
// them is left undone and said, in no more words than how to ask takes.
//
// Mutation: gate the statement on the comment tool, or render both.
func TestATurnThatAsksNobodyIsToldToLeaveTheDecisionUndone(t *testing.T) {
	t.Parallel()
	for name, tools := range map[string][]string{"with the comment tool": {"comment_on_work_item", "ask_and_wait"},
		"with neither": {"post_message"}} {
		p := BuildExecutor(engineer(), ExecutorInput{AvailableTools: tools, AsksNobody: true})
		told, ok := slice(p, "escalation")
		if !ok {
			t.Fatalf("%s: the turn is not told that nobody is asked", name)
		}
		contains(t, told, "## When a decision is not yours to make", "An email started this work, so nobody is asked in it",
			"Don't choose for them either, and change nothing the work doesn't ask for",
			"say in `submit_work` what you left undone and whose decision it is")
		excludes(t, p.Text, "Ask the person who decides", "`ask`", "Their answer wakes you", "park on a person's answer")
		contains(t, p.Text, "with what you actually did.\n")
	}
	contains(t, BuildExecutor(engineer(), ExecutorInput{}).Text, "unless you park on a person's answer")
	asking := strings.Join(BuildEscalationSection([]string{escalationTool}, false), "\n")
	if nobody := strings.Join(BuildEscalationSection(nil, true), "\n"); len(nobody) > len(asking) {
		t.Errorf("a turn that asks nobody is told in %d bytes, more than the %d the budgets are measured with",
			len(nobody), len(asking))
	}
}
