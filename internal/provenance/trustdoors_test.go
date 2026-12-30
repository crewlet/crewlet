package provenance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// provenancePackage is this package's import path, which every door decides a
// trust through.
const provenancePackage = "github.com/crewlet/crewlet/internal/provenance"

// surface is whose site the text a door labels is on.
type surface string

const (
	// hosted is a surface the engine hosts — its own tracker, knowledge
	// base, chat, artifacts, project files and meets —
	// whose text is trusted by [TrustForHosted] and nothing else.
	hosted surface = "hosted"
	// vendor is a site the company shares with the world, whose text is
	// trusted by [TrustFor], where nobody named is `external`.
	vendor surface = "vendor"
	// either is a door that serves both and decides by what the text says
	// about where it came from: it must reach both rules.
	either surface = "either"
	// adopted is what an administrator adopted as the company's own, the
	// adopted brand's voice: the one text on a surface the engine hosts that
	// is not read by [TrustForHosted], but at [TrustCompany] and nothing
	// else, which no set of writers is ever inferred to be.
	adopted surface = "adopted"
	// scripted is what a page's script reported on behalf of whoever viewed
	// the page, such as how a page action it applied went, which the engine
	// cannot verify: read at [TrustPage] and nothing else, which no set of
	// writers is ever inferred to be either.
	scripted surface = "scripted"
)

// trustDoor is one place a trust is decided for text a model reads: whose
// surface that text is on, and the tests that hold the door to its rule (each
// `<package dir>.<TestName>`, and each must exist).
type trustDoor struct {
	surface surface
	tests   []string
}

// trustDoors is EVERY function (or package-level value) in the tree outside
// this package that decides a trust — calls one of [TrustFor],
// [TrustForPartial], [LabelFor], [EnvelopeFor], [TrustForHosted] or
// [LabelForHosted], writes a [Label] literal with a trust in it, or uses one
// of the trust levels as a value — keyed `<file>:<name>`. A door anywhere else
// fails the gate below until somebody says whose surface its text is on.
//
// It exists because the same page reached a seat by two doors and was trusted
// two ways: a wake whose record named nobody read `external` (lane b's rule for
// a vendor's payload) while the same page as a search hit read `colleague`.
// There is one rule for a surface the engine hosts, and every door to one
// takes it.
var trustDoors = map[string]trustDoor{
	"internal/notify/bodyfence.go:Label": {either, []string{
		// Every wake surface, an unnamed writer read by who hosts it.
		"internal/engine.TestEveryWakeSurfaceReadsAnUnnamedWriterByWhoHostsIt",
		"internal/engine.TestEveryWakeSurfaceFencesWhatSomebodyWrote",
		"internal/notify.TestAHostedSurfaceVouchesForAWriterItsRecordDoesNotName",
	}},
	"internal/agent/prefetch/thread.go:threadLabel": {either, []string{
		"internal/agent/prefetch.TestAThreadsUnnamedSenderIsReadByWhoHostsIt",
	}},
	"internal/agent/builtin/fence.go:label": {hosted, []string{
		"internal/agent/builtin.TestEveryUntrustedReadIsFenced",
		"internal/agent/builtin.TestAReadNamingNoWriterIsAColleagues",
		// A hand-back's note, as wait_for_browser tells it.
		"internal/agent/builtin.TestAHandBackNoteReachesTheModelFencedAsAColleaguesWords",
	}},
	// A colleague's words in a meet: its call, and each message.
	"internal/events/types/meet.go:ColleagueLabel": {hosted, []string{
		"internal/engine.TestEveryWakeTypeFencesSomebodyElsesWords",
		"internal/events/types.TestAMeetsStartFencesTheCallersWords",
	}},
	// A person's words in a meet, which they are no member of.
	"internal/events/types/meet.go:PersonLabel": {hosted, []string{
		"internal/agent/prompts.TestWhatAPersonSaysInAMeetIsToldAsAPersons",
		"internal/agent/builtin.TestEveryUntrustedReadIsFenced",
	}},
	// A due item's wait, in the words of whoever set it on the item.
	"internal/events/types/task.go:waitLabel": {hosted, []string{
		"internal/engine.TestEveryWakeTypeFencesSomebodyElsesWords",
		"internal/pickup.TestADueItemIsHandedToABusySeatOnItsLane",
	}},
	// The page text a comment's wake quotes, an artifact's file nobody named.
	"internal/artifactsdomain/prompt.go:Build": {hosted, []string{
		"internal/engine.TestEveryWakeSurfaceFencesWhatSomebodyWrote",
		"internal/artifactsdomain.TestACommentsPromptSaysWhereItWasMadeAndHowToAnswer",
	}},
	"internal/doclet/search.go:HitLabel": {hosted, []string{
		"internal/doclet.TestANativeHitIsAColleaguesPageWithNobodyNamed",
	}},
	"internal/module/connection/knowledge.go:Search": {vendor, []string{
		"internal/module/connection.TestASearchShowsNoSkillAndNothingOutsideTheScope",
	}},
	"internal/agent/builtin/artifacts_brand.go:CallForTurn": {adopted, []string{
		"internal/agent/builtin.TestTheBrandVoiceArrivesFencedAsTheCompanys",
	}},
	"internal/assistant/catalog/api.go:read": {hosted, []string{
		"internal/assistant/catalog.TestAGenericReadIsFencedAtTheTrustItsRouteEarns",
	}},
	"internal/assistant/catalog/api.go:trustOf": {vendor, []string{
		// The routes whose answers carry a vendor's chat and what quoted it,
		// and any answer carrying an executor's question (Executor); every
		// other route's answer is knowledgeTrust's to decide.
		"internal/assistant/catalog.TestAGenericReadIsFencedAtTheTrustItsRouteEarns",
		"internal/agent/builtin.TestAnExecutorsAskIsReadAtOneTrustThroughEveryDoor",
	}},
	"internal/assistant/catalog/research.go:fetchWebPage": {vendor, []string{
		"internal/assistant.TestATurnReadsAFewPagesFencedAsTheSites",
		"internal/assistant.TestAProposalAfterOutsideTextIsTainted",
	}},
	// The same page, where the engine's fetch stands in for a harness's own.
	"internal/providers/llm/harness/enginefetch.go:readPage": {vendor, []string{
		"internal/providers/llm/harness.TestTheEnginesFetchHandsOverAPageAsItsAuthorsWords",
		"internal/providers/llm/harness.TestAFetchedPageNeverSpeaksOutsideItsFence",
	}},
	// A page the person's desktop browser shows, a vendor's site (ADR-0186).
	"internal/assistant/catalog/browser.go:buildBrowserTools": {vendor, []string{
		"internal/assistant/catalog.TestABrowserStepNeverTakesAnAddressACredentialOrTheScope",
	}},
	// The page in front, the person's own tab on a vendor's site (ADR-0187).
	"internal/assistant/catalog/browser.go:buildUseTabTool": {vendor, []string{
		"internal/assistant.TestAPageInFrontTheEngineNeverUsesBindsNothing",
		"internal/assistant.TestAPageInFrontAskedAfterAPagesTextIsMarkedUntrusted",
	}},
	"internal/assistant/browsertabs.go:tabsResult": {vendor, []string{
		"internal/assistant.TestAValueFromAnotherTabCarriesTheEnginesRecordOfItsRead",
	}},
	// The page the person added with the composer's "Browser:" chip (ADR-0187).
	"internal/assistant/browsercontext.go:browserNowBlock": {vendor, []string{
		"internal/assistant.TestTheBrowserChipSendsThePageAsTheSitesWordsAndTaintsTheTurn",
	}},
	"internal/assistant/service.go:start": {vendor, []string{
		"internal/assistant.TestTheBrowserChipSendsThePageAsTheSitesWordsAndTaintsTheTurn",
	}},
	// A site the person allowed outside a plan step, a vendor's site (ADR-0187).
	"internal/assistant/catalog/browser.go:openTool": {vendor, []string{
		"internal/assistant/catalog.TestBrowserOpenOpensOnlyAPublicSite",
		"internal/assistant.TestASiteAskedAfterAPagesTextIsMarkedUntrusted",
	}},
	// The sentences of an installed module's file (ADR-0186).
	"internal/assistant/plan/words.go:authoredTrust": {vendor, []string{
		"internal/assistant/plan.TestAModulesSentencesAreFencedWhereverAPlanIsTold",
		"internal/assistant.TestAModulesWordsReachTheModelOnlyAsItsAuthors",
	}},
	"internal/assistant/browserlook.go:earlierActsTrust": {vendor, []string{
		"internal/assistant.TestAnActAfterACancelledActWaitsForARead",
	}},
	"internal/assistant/browser.go:refusalTrust": {vendor, []string{
		"internal/assistant.TestASeatStepsRunIsToldTheVendorsRefusalOnlyAsTheVendors",
	}},
	"internal/assistant/browser.go:browserResult": {vendor, []string{
		"internal/assistant.TestPageTextInTheBrowserCannotTriggerAnEngineWrite",
		"internal/assistant.TestADownloadedFileReachesTheTurnByNameAndNeverItsBytes",
	}},
	"internal/assistant/catalog/research.go:searchWeb": {vendor, []string{
		"internal/assistant.TestATurnSearchesAFewTimesFencedAsTheSites",
		"internal/assistant.TestAProposalAfterOutsideTextIsTainted",
	}},
	// One atlas entry says its sources: a vendor's where an integration or a
	// repository's files are among them, the company's own words otherwise.
	"internal/assistant/catalog/atlas.go:atlasEntryTrust": {either, []string{
		"internal/assistant/catalog.TestAnAnswerIsFencedAtTheTrustItsTextEarns",
	}},
	"internal/assistant/catalog/cardwords.go:knowledgeTrust": {either, []string{
		// Doclet's pages by the hosted rule and a connected knowledge base's
		// as a vendor's, as each backend labels its own hits.
		"internal/assistant/catalog.TestAnAnswerIsFencedAtTheTrustItsTextEarns",
	}},
	// A repository's bytes, which the engine hosts and nobody a read can
	// name wrote: read by provenance.Repository through every door, and
	// costed by the same label where a log's or a blame's pages are cut.
	// THE ATLAS'S ENTRIES A TURN'S ASK NAMES, in its prompt: the engine's own
	// text by the hosted rule, a vendor's listing in it by the vendor's.
	"internal/agent/prefetch/systems.go:systems": {either, []string{
		"internal/agent/prefetch.TestTheSystemsBlockIsFencedAtTheLeastTrustItsWritersEarn",
	}},
	// WHAT A VENDOR LISTED INTO THE ATLAS, which nobody the read can name
	// wrote: an entry's other sources are the engine's own, read through
	// the hosted door above.
	"internal/agent/builtin/atlas.go:attribute": {vendor, []string{
		"internal/agent/builtin.TestAVendorsListingInTheAtlasIsAnOutsidePartysText",
		"internal/agent/builtin.TestAnAtlasAnswerSaysWhoWroteWhatItCarries",
	}},
	"internal/agent/builtin/fence.go:fenceRepository": {vendor, []string{
		"internal/agent/builtin.TestEveryUntrustedReadIsFenced",
	}},
	// The repository's names a seat's trust of its config echoes.
	"internal/agent/builtin/repoconfigtrust.go:repositoryAnswer": {vendor, []string{
		"internal/agent/builtin.TestATrustsAnswerNamesTheRepositoryAsItsOwnersWords",
	}},
	// The repositories' names, paths and link targets the note helper lists
	// for a run whose checkouts' config did not load.
	"internal/notehelper/checkoutrepoconfig.go:list": {vendor, []string{
		"internal/notehelper.TestTheListFencesTheRepositoriesWords",
	}},
	// What a Codex run's sub-agent answered, as the turn that hears of it is told.
	"internal/notehelper/codexhanded.go:words": {vendor, []string{
		"internal/notehelper.TestAMessageHandsOverWhatEachSubAgentAnswered",
	}},
	"internal/gitlet/query/page.go:init": {vendor, []string{
		"internal/agent/builtin.TestAGitAnswerFitsOneToolAnswer",
		"internal/agent/builtin.TestEveryUntrustedReadIsFenced",
	}},
	// AN EXECUTOR'S ASK, a harness's words, through every door it
	// reaches a model by: answer_executor's receipt, and the answer of the
	// assistant's write that sends it.
	"internal/agent/builtin/answerexecutor.go:answerReceipt": {vendor, []string{
		"internal/agent/builtin.TestEveryUntrustedReadIsFenced",
		"internal/agent/builtin.TestAnExecutorsAskIsReadAtOneTrustThroughEveryDoor",
	}},
	// WHAT A SEAT'S KEPT SESSION HOLDS, read back by the seat through its
	// session tools: a harness's record of a past run, by the one rule for it
	// (ExecutorSession), whose every door is this one.
	"internal/agent/builtin/sessions.go:sessionLabel": {vendor, []string{
		"internal/agent/builtin.TestEveryUntrustedReadIsFenced",
	}},
	// WHAT THE ADVISOR'S MODEL READS OF THE COMPANY, and what it wrote of it before: a logged
	// error quotes a vendor, a work item what a customer typed, and no read says which, so all
	// of it is an outsider's.
	"internal/advisor/modelpass/reading.go:fenced": {vendor, []string{
		"internal/advisor/modelpass.TestALookReadsEveryAnswerAsSomebodyElsesWords",
		"internal/advisor/modelpass.TestADeepRunReadsEveryAnswerAsSomebodyElsesWords",
		"internal/advisor/modelpass.TestThePassReadsAFindingAModelWroteAsSomebodyElsesWords",
		"internal/advisor/modelpass.TestAReportsSummaryIsKeptOnlyWhereItsNumbersAreTheReports",
		"internal/advisor/modelpass.TestATakeoverReadsWhatTheRunBeforeWroteAsSomebodyElsesWords",
	}},
	"internal/assistant/catalog/writes.go:answersRun": {vendor, []string{
		"internal/agent/builtin.TestAnExecutorsAskIsReadAtOneTrustThroughEveryDoor",
		"internal/assistant.TestARunAnswersReceiptIsReadAtTheRunsTrust",
	}},
	// HOW ASK CREWLET IS ASKED TO WRITE: the company's, adopted for everybody,
	// and the person's own, kept under their seat.
	"internal/assistant/prompt.go:companyInstructionsFence": {adopted, []string{
		"internal/assistant.TestInstructionsAreFencedBelowEveryRule",
	}},
	"internal/assistant/prompt.go:personInstructionsFence": {hosted, []string{
		"internal/assistant.TestInstructionsAreFencedBelowEveryRule",
	}},
	"internal/assistant/prompt.go:pageFence": {hosted, []string{
		"internal/assistant.TestThePageContextIsFencedAndARemovedPageIsAbsent",
		"internal/assistant.TestTheOpenDraftReachesTheModelFencedAndRedacted",
	}},
	"internal/assistant/resume.go:answerTrust": {hosted, []string{
		// The engine's own records, unless the write's catalogue tool says
		// its answer carries an executor's words (writes.go:answersRun).
		"internal/assistant.TestAnApprovalResumesTheParkedTurn",
		"internal/assistant.TestARunAnswersReceiptIsReadAtTheRunsTrust",
	}},
	"internal/assistant/resume.go:pageReport": {scripted, []string{
		"internal/assistant.TestAResumedTurnRunsOnTheScreenTheDecisionWasMadeFrom",
	}},
	// The seat's earlier sessions its harness searches inside the box, named in
	// its memory's provenance: kept sessions (ExecutorSession), at the least
	// trust, since each holds the words of whoever wrote to its turn.
	"internal/sandbox/searched.go:sessionsRead": {vendor, []string{
		"internal/sandbox.TestARunHandedTheSeatsSessionsCountsTheSeatAmongItsMemorysAuthors",
	}},
	// HOW A CONVERSATION'S EARLIER TURNS ENDED, as the engine recorded each
	// on the executor log and the next turn's brief tells it: what the turn
	// was asked, what its reviewer and its executor wrote, a stop's reason
	// and the engine's accounts of what failed or was not kept. No surface's
	// record a writer vouches for: each account quotes what a box, a tool or
	// a person wrote, and the ask's writer is one the row does not keep, so
	// every one is read at the least trust, decided there and never inferred
	// from whoever wrote it, as an executor's words are (Executor).
	"internal/agent/prompts/endings.go:endingAccounts": {vendor, []string{
		"internal/agent/prompts.TestAConversationsEndingsAreFencedUnderTheTurnsToken",
	}},
	// THE TASKS A WORKING SEAT'S RUNS WERE ASKED, as its intake reads them beside
	// the new work (ADR-0169): each as its run's record keeps it, a harness-side
	// record whose writer the row does not keep, so by the rule for a kept
	// session (ExecutorSession), read at the least trust.
	"internal/agent/prompts/intake.go:intakeRun": {vendor, []string{
		"internal/agent/prompts.TestAnIntakeReadsEveryWordSomebodyWroteInItsFence",
	}},
	// THE RUNS AROUND AN EXECUTOR'S RUN (ADR-0176): another run's task, as
	// its record keeps what its turn was asked (ExecutorSession), read at the
	// least trust; and how a run waited for ended, its reviewer's account as
	// the executor log keeps it.
	"internal/engine/runsaround.go:aroundOf": {vendor, []string{
		"internal/engine.TestARunIsShownItsOwnSeatsRunsWhole",
	}},
	// A COLLEAGUE'S ENDED SESSIONS, as a run that may meet them about one is
	// shown them (ADR-0176): by the same rule.
	"internal/engine/seatsessions.go:endedAround": {vendor, []string{
		"internal/engine.TestARunIsShownAColleaguesSessionsAMeetCanBeAbout",
	}},
	// A FOLLOW-UP'S TASK, as its fire's brief hands it back to the seat that
	// scheduled it (ADR-0212): its own model's earlier words, so the rule for
	// a kept session (ExecutorSession), read at the least trust.
	"internal/events/types/task.go:Quoted": {vendor, []string{
		"internal/events/types.TestAFollowUpsTaskIsFencedAsTheSeatsOwnEarlierWords",
	}},
	// THE WORK A RUN'S AGENT LEFT RUNNING, as the note that asks about it names
	// it: command lines and sub-agents' names, a harness's words (Executor).
	"internal/engine/runhold.go:holdMessage": {vendor, []string{
		"internal/engine.TestTheNamesOfHeldWorkAreFenced",
	}},
	// A LOST SESSION'S NEWEST SUMMARY, as a brief hands it to the run that does
	// not continue that session (ADR-0073's amendment): its harness's model's
	// account of a past run, written from tool output and people's words, so
	// the rule for a kept session (ExecutorSession), read at the least trust,
	// fenced under the turn's token and never told as instructions.
	"internal/agent/prompts/lostsession.go:LostSessionSection": {vendor, []string{
		"internal/agent/prompts.TestTheLostSessionSectionHandsTheSummaryFenced",
		"internal/agent/prompts.TestASummarysOwnFenceIsDefused",
		"internal/agent/runner.TestABriefTellsTheSessionItDoesNotContinue",
	}},
	// THE STEPS OF A RUN ITS ROUND'S REVIEWER IS TOLD: what its commands were
	// and printed, a kept session's words (ExecutorSession), at the least trust.
	"internal/agent/prompts/review.go:RunSteps": {vendor, []string{
		"internal/agent/prompts.TestAStepsWordsStayInsideTheirFence",
	}},
	"internal/agent/runner/asked.go:waited": {vendor, []string{
		"internal/agent/runner.TestAWaitedRunsAccountIsToldInItsFence",
	}},
	// The cards an assistant conversation's earlier messages showed, as its
	// summary call reads them: the record keeps no writer, so the least trust.
	"internal/assistant/summary.go:summaryRequest": {vendor, []string{
		"internal/assistant.TestASummaryReadsWhatItsMessagesShowedFencedUnderATokenOfItsOwn",
	}},
	// The same messages read back by read_conversation: the person's words on
	// the surface the engine hosts, and Ask Crewlet's at the least trust, from
	// the page their turn read where it read one.
	"internal/assistant/recall.go:recallPage": {either, []string{
		"internal/assistant.TestARecalledAnswerIsFencedAsWhatItsTurnReadAcrossARecall",
		"internal/assistant.TestRecalledWordsAreReadAsOutsideText",
	}},
	// An agent's list of its conversations by email: with whom, and about what.
	"internal/agent/builtin/emaillist.go:CallForTurn": {vendor, []string{
		"internal/agent/builtin.TestTheListOfConversationsSaysWhoseWordsItHolds",
	}},
	// What an agent wrote first and by whose order, in the wake of what came of it. Either can hold a
	// stranger's words.
	"internal/emailwake/prompt.go:fenced": {vendor, []string{
		"internal/emailwake.TestAnAnswerToAFirstEmailBringsWhatTheAgentWrote",
		"internal/emailwake.TestWhatBecameOfAFirstEmailGoesToWhoeverAskedForIt",
	}},
	// AN EMAIL, as the model that checks it reads it (ADR-3915): one that came in, whose writer is
	// outside the engine whoever he is, and one an agent wrote, with the order and what it read,
	// any of which may hold a stranger's words.
	"internal/email/mailcheck/in.go:questionIn": {vendor, []string{
		"internal/email/mailcheck.TestAnEmailsWordsStayInTheirFence",
	}},
	"internal/email/mailcheck/out.go:partsOf": {vendor, []string{
		"internal/email/mailcheck.TestNobodyElseWritesARemark",
		"internal/email/mailcheck.TestTheWritersWordsNeverReachTheOutgoingCheck",
	}},
	// The same email, as its agent reads the conversation back: an outsider's, a system's or a
	// site's. A colleague's words and the agent's own go by the hosted rule there (fence.go:label).
	"internal/agent/builtin/emailread.go:emailsRead": {vendor, []string{
		"internal/agent/builtin.TestEachEmailOfAConversationSaysWhoseItIs",
	}},
	// What a site sent to whoever signs up there.
	"internal/agent/builtin/emailsignup.go:came": {vendor, []string{
		"internal/agent/builtin.TestWhatASiteSentIsNobodysOrder",
	}},
	// A person's note handing a seat's browser back to its agent.
	"internal/browser/control/words.go:noteLabel": {hosted, []string{
		"internal/browser/control.TestTheWordsNeutraliseTheHolderAndFenceTheNoteAsAColleaguesWords",
	}},
	// The tabs a seat's browser reported a person's hold opened and closed,
	// each a page's title and origin, as wait_for_browser tells them.
	"internal/agent/builtin/waitbrowser.go:waitAnswer": {vendor, []string{
		"internal/agent/builtin.TestAHandBackNoteReachesTheModelFencedAsAColleaguesWords",
	}},
	// The line a plan recorded for a browser run, written after the page.
	"internal/assistant/recall.go:runRecalled": {vendor, []string{
		"internal/assistant.TestARecalledAnswerIsFencedAsWhatItsTurnReadAcrossARecall",
	}},
	// A read back taints its turn at the trust its page fenced it at.
	"internal/assistant/recall.go:recall": {vendor, []string{
		"internal/assistant.TestRecalledWordsAreReadAsOutsideText",
	}},
}

// The rules each family is: the hosted rule's two functions, and the vendor
// rule's — whose levels a door writes as a value only where it is that rule —
// and the two levels no writer earns, each read only by the one door that
// knows its text is that: an adoption, and a page script's report.
var (
	hostedRule = []string{"TrustForHosted", "LabelForHosted"}
	// The vendor rule's, the one rule for a harness's words, which
	// are a vendor's model's whoever's seat the run works for (Executor) —
	// and what a seat's kept session holds, read back, a harness's record of
	// a past run (ExecutorSession) — and the one rule for a repository's
	// bytes, which nobody a read can name wrote (Repository).
	vendorRule = []string{"TrustFor", "TrustForPartial", "LabelFor", "EnvelopeFor", "Executor",
		"ExecutorSession", "Repository"}
	trustLevel   = []string{"TrustOwn", "TrustColleague", "TrustExternal"}
	adoptedLevel = []string{"TrustCompany"}
	pageLevel    = []string{"TrustPage"}
)

// EVERY DOOR THAT DECIDES A TRUST IS ACCOUNTED FOR, AND A DOOR TO A SURFACE
// THE ENGINE HOSTS TAKES THE ONE RULE (ADR-0040). The walk finds every site in
// the tree that decides how far a model may rely on text — a call of a rule, a
// label written with a trust, a level used as a value (a comparison decides
// nothing and is not one) — and requires each to be in [trustDoors]: a hosted
// door reaches [TrustForHosted] or [LabelForHosted] and no vendor rule or level
// literal, a vendor door the reverse, a door serving both reaches both, the
// door to what an administrator adopted writes [TrustCompany] and nothing
// else, the door to what a page's script reported writes [TrustPage] and
// nothing else, and no other door writes either; and each names tests that
// exist. It is the walk, not the table, that finds a new door, and every level
// is one the walk looks for.
func TestEveryTrustDecisionIsAccountedFor(t *testing.T) {
	t.Parallel()
	if got, want := len(trustLevel)+len(adoptedLevel)+len(pageLevel), len(Trusts); got != want {
		t.Fatalf("the walk looks for %d trust levels and the package declares %d, so a "+
			"door could write the new one as a value unseen: add its name to trustLevel, "+
			"or to a family of its own if no writer can earn it", got, want)
	}
	root := sourcetree.Root(t)
	found, parsed := trustDecisionSites(t, root)
	if parsed < 500 {
		t.Fatalf("parsed %d Go files — the walk certified nothing", parsed)
	}
	for site, uses := range found {
		door, ok := trustDoors[site]
		if !ok {
			t.Errorf("%s decides a trust (%v) nothing accounts for: say whose surface its "+
				"text is on — a surface the engine hosts takes TrustForHosted (ADR-0040) — "+
				"and add it to trustDoors with the tests that hold it", site, uses)
			continue
		}
		hostedUses, vendorUses, adoptedUses, pageUses := 0, 0, 0, 0
		for _, use := range uses {
			switch {
			case slices.Contains(hostedRule, use):
				hostedUses++
			case slices.Contains(adoptedLevel, use):
				adoptedUses++
			case slices.Contains(pageLevel, use):
				pageUses++
			default:
				vendorUses++
			}
		}
		if adoptedUses > 0 && door.surface != adopted {
			t.Errorf("%s decides by %v: TrustCompany is what an administrator adopted for "+
				"everybody, never what a surface's writers earn, and only the read of an "+
				"adoption takes it", site, uses)
		}
		if pageUses > 0 && door.surface != scripted {
			t.Errorf("%s decides by %v: TrustPage is what a page's script reported, which the "+
				"engine cannot verify, never what a surface's writers earn, and only the read "+
				"of such a report takes it", site, uses)
		}
		if pageUses > 0 && door.surface != scripted {
			t.Errorf("%s decides by %v: TrustPage is what a page's script reported, which the "+
				"engine cannot verify, never what a surface's writers earn, and only the read "+
				"of such a report takes it", site, uses)
		}
		switch door.surface {
		case hosted:
			if vendorUses > 0 || hostedUses == 0 {
				t.Errorf("%s is a door to a surface the engine hosts and decides by %v: it "+
					"takes TrustForHosted or LabelForHosted and nothing else", site, uses)
			}
		case vendor:
			if hostedUses > 0 || vendorUses == 0 {
				t.Errorf("%s is a door to a vendor's surface and decides by %v: the hosted "+
					"rule vouches for writers a vendor's site never can", site, uses)
			}
		case either:
			if hostedUses == 0 || vendorUses == 0 {
				t.Errorf("%s serves both kinds of surface and decides by %v: it must reach "+
					"the hosted rule and the vendor's", site, uses)
			}
		case adopted:
			if hostedUses > 0 || vendorUses > 0 || adoptedUses == 0 {
				t.Errorf("%s reads what an administrator adopted and decides by %v: it "+
					"takes TrustCompany and nothing else", site, uses)
			}
		case scripted:
			if hostedUses > 0 || vendorUses > 0 || adoptedUses > 0 || pageUses == 0 {
				t.Errorf("%s reads what a page's script reported and decides by %v: it "+
					"takes TrustPage and nothing else", site, uses)
			}
		default:
			t.Errorf("%s names no surface", site)
		}
		if len(door.tests) == 0 {
			t.Errorf("%s names no test that holds it", site)
		}
		for _, test := range door.tests {
			if !testExists(t, root, test) {
				t.Errorf("%s is held by %s, which does not exist", site, test)
			}
		}
	}
	for site := range trustDoors {
		if _, ok := found[site]; !ok {
			t.Errorf("%s no longer decides a trust: drop its entry or fix its name", site)
		}
	}
}

// trustDecisionSites is every `<file>:<name>` outside this package that
// decides a trust, with what it decides by, and how many files were parsed.
func trustDecisionSites(t *testing.T, root string) (map[string][]string, int) {
	t.Helper()
	found := map[string][]string{}
	parsed := 0
	err := sourcetree.Walk(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == "testdata" || name == "node_modules" ||
				name == "dashboard" || name == "static" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		parsed++
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "internal/provenance/") {
			return nil
		}
		alias := ""
		for _, imp := range file.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == provenancePackage {
				alias = "provenance"
				if imp.Name != nil {
					alias = imp.Name.Name
				}
			}
		}
		if alias == "" {
			return nil
		}
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if uses := trustUses(decl, alias); len(uses) > 0 {
					found[rel+":"+decl.Name.Name] = uses
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					if uses := trustUses(value, alias); len(uses) > 0 {
						for _, name := range value.Names {
							found[rel+":"+name.Name] = uses
						}
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking the tree: %v", err)
	}
	return found, parsed
}

// trustUses is every way node decides a trust through the package imported as
// alias: the rules it calls, `Label` for a label literal carrying a trust, and
// the levels it uses as a value. A level that is an operand of a comparison
// decides nothing and is left out.
func trustUses(node ast.Node, alias string) []string {
	compared := map[ast.Expr]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		if bin, ok := n.(*ast.BinaryExpr); ok && (bin.Op == token.EQL || bin.Op == token.NEQ) {
			compared[bin.X], compared[bin.Y] = true, true
		}
		return true
	})
	var uses []string
	ast.Inspect(node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if name, ok := selectorOf(n.Fun, alias); ok &&
				(slices.Contains(hostedRule, name) || slices.Contains(vendorRule, name)) {
				uses = append(uses, name)
			}
		case *ast.CompositeLit:
			if name, ok := selectorOf(n.Type, alias); ok && name == "Label" {
				for _, elt := range n.Elts {
					if kv, ok := elt.(*ast.KeyValueExpr); ok {
						if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Trust" {
							uses = append(uses, "Label")
						}
					}
				}
			}
		case *ast.SelectorExpr:
			if name, ok := selectorOf(n, alias); ok && !compared[n] &&
				(slices.Contains(trustLevel, name) || slices.Contains(adoptedLevel, name) ||
					slices.Contains(pageLevel, name)) {
				uses = append(uses, name)
			}
		}
		return true
	})
	return uses
}

// selectorOf is the name expr selects from the package imported as alias.
func selectorOf(expr ast.Expr, alias string) (string, bool) {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != alias {
		return "", false
	}
	return sel.Sel.Name, true
}
