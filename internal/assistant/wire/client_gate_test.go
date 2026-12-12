package wire_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/redact"
)

// closedSets is every closed set the dashboard declares, by the TypeScript
// union that holds it.
func closedSets() map[string][]string {
	return map[string][]string{
		"AssistantEventKind":        strs(wire.EventKinds),
		"AssistantTurnState":        strs(wire.TurnStates),
		"AssistantStatusState":      strs(wire.StatusStates),
		"AssistantStepState":        strs(wire.StepStates),
		"AssistantCardKind":         strs(wire.CardKinds),
		"AssistantProposalState":    strs(wire.ProposalStates),
		"AssistantProposalScope":    strs(wire.ProposalScopes),
		"AssistantProposalRisk":     strs(wire.ProposalRisks),
		"AssistantChangeKind":       strs(wire.ChangeKinds),
		"AssistantWordOp":           strs(wire.WordOps),
		"AssistantColumnType":       strs(wire.ColumnTypes),
		"AssistantAlign":            strs(wire.Aligns),
		"AssistantNoticeTone":       strs(wire.NoticeTones),
		"AssistantPlanStepKind":     strs(wire.PlanStepKinds),
		"AssistantPlanStepState":    strs(wire.PlanStepStates),
		"AssistantPlanCheckOutcome": strs(wire.PlanCheckOutcomes),
		"AssistantPlanRunOutcome":   strs(wire.PlanRunOutcomes),
		"AssistantPlanSource":       strs(wire.PlanSources),
		"AssistantPlanCopyOrigin":   strs(wire.PlanCopyOrigins),
		"AssistantPlanMode":         strs(wire.PlanModes),
		"AssistantPlanWatch":        strs(wire.PlanWatches),
		"AssistantErrorCode":        strs(wire.ErrorCodes),
		"AssistantResourceKind":     strs(wire.ResourceKinds),
		"AssistantViewerReason":     strs(wire.ViewerReasons),
		"AssistantActionConfirm":    strs(wire.ActionConfirms),
		"AssistantActionState":      strs(wire.ActionStates),
		"AssistantMessageRole":      strs(wire.MessageRoles),
		"AssistantOpenReason":       strs(wire.OpenReasons),
		"AssistantDraftKind":        strs(wire.DraftKinds),
		"AssistantDraftFieldKind":   strs(wire.DraftFieldKinds),
		"AssistantViewRole":         strs(wire.ViewRoles),
		"AssistantViewFieldKind":    strs(wire.ViewFieldKinds),
		"AssistantRecordNoun":       strs(wire.RecordNouns),
		"AssistantTurnMode":         strs(wire.TurnModes),
		"AssistantBriefTone":        strs(wire.BriefTones),
		"AssistantBriefActionKind":  strs(wire.BriefActionKinds),
		"AssistantTitleSource":      strs(wire.TitleSources),
		"AssistantBrowserCall":      strs(wire.BrowserCalls),
		"AssistantBrowserCode":      strs(wire.BrowserCodes),
		"AssistantPlanAct":          strs(wire.PlanActs),
		// A proposal's taint is the surface its outside text came from.
		"AssistantTaintSource": strs(provenance.Sources),
		// --- a question's attachments ---
		"AssistantAttachmentMediaType": wire.AttachmentMediaTypes,
	}
}

// THE DASHBOARD KNOWS EVERY ASSISTANT CLOSED SET THE ENGINE SENDS, AND NO OTHER
// MEMBER.
//
// A member only the engine knows is a frame, a card or a state the drawer
// draws as nothing, or narrows wrongly; one only the dashboard knows is a
// branch nothing ever takes. Mutation: add a member to any Go set and its
// union fails here until contract/assistant.ts names it.
func TestTheDashboardKnowsEveryAssistantClosedSet(t *testing.T) {
	t.Parallel()
	tree := clientsource.Tree(t)
	for union, engine := range closedSets() {
		client, err := clientsource.Union(tree, union)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range engine {
			if !slices.Contains(client, m) {
				t.Errorf("the engine sends %s %q and contract/assistant.ts does not name it",
					union, m)
			}
		}
		for _, m := range client {
			if !slices.Contains(engine, m) {
				t.Errorf("contract/assistant.ts names %s %q, which the engine never sends",
					union, m)
			}
		}
	}
}

// THE DASHBOARD BOUNDS THE ASSISTANT AT THE ENGINE'S OWN LIMITS.
//
// The composer and the frame hold a question and a page context to these
// before anything is sent, so a person is told the bound where they are
// typing; a figure copied there and changed here would hold back what the
// engine takes, or send what it refuses. Mutation: change InputMaxRunes and
// ASSISTANT_INPUT_MAX_RUNES fails.
func TestTheDashboardBoundsTheAssistantAtTheEnginesLimits(t *testing.T) {
	t.Parallel()
	tree := clientsource.Tree(t)
	for name, want := range map[string]string{
		"ASSISTANT_PROTOCOL_VERSION":            strconv.Itoa(wire.ProtocolVersion),
		"ASSISTANT_INPUT_MAX_RUNES":             strconv.Itoa(wire.InputMaxRunes),
		"ASSISTANT_REDACTION_MARKER":            redact.Marker,
		"ASSISTANT_BROWSER_MAX_SITES":           strconv.Itoa(wire.BrowserMaxSites),
		"ASSISTANT_BROWSER_OUTLINE_MAX_BYTES":   strconv.Itoa(wire.BrowserOutlineMaxBytes),
		"ASSISTANT_BROWSER_MAX_TABS":            strconv.Itoa(wire.BrowserMaxTabs),
		"ASSISTANT_BROWSER_SITE_MAX_BYTES":      strconv.Itoa(wire.BrowserSiteMaxBytes),
		"ASSISTANT_BROWSER_PAGE_URL_MAX_BYTES":  strconv.Itoa(wire.BrowserPageURLMaxBytes),
		"ASSISTANT_BROWSER_SELECTION_MAX_BYTES": strconv.Itoa(wire.BrowserSelectionMaxBytes),
		"ASSISTANT_BROWSER_FILE_NAME_MAX_BYTES": strconv.Itoa(wire.BrowserFileNameMaxBytes),
		"ASSISTANT_BROWSER_MAX_FILES":           strconv.Itoa(wire.BrowserMaxFiles),
		"ASSISTANT_PLAN_LABEL_DONE":             wire.PlanLabelDone,
		"ASSISTANT_PLAN_LABEL_SHOW_FIELD":       wire.PlanLabelShowField,
		"ASSISTANT_PLAN_LABEL_PREPARE":          wire.PlanLabelPrepare,
		"ASSISTANT_PLAN_LABEL_APPROVE":          wire.PlanLabelApprove,
		"ASSISTANT_PLAN_LABEL_DO_IT":            wire.PlanLabelDoIt,
		"ASSISTANT_PLAN_LABEL_CHECK":            wire.PlanLabelCheck,
		"ASSISTANT_HELD_FILES_MAX":              strconv.Itoa(wire.HeldFilesMax),
		"ASSISTANT_PLAN_LABEL_OPEN":             wire.PlanLabelOpen,
		"ASSISTANT_PLAN_LABEL_AUTO":             wire.PlanLabelAuto,
		"ASSISTANT_PLAN_LABEL_GUIDE":            wire.PlanLabelGuide,
		"ASSISTANT_PLAN_LABEL_CONTINUE":         wire.PlanLabelContinue,
		"ASSISTANT_PLAN_LABEL_RETRY":            wire.PlanLabelRetry,
		"ASSISTANT_PLAN_LABEL_REOPEN":           wire.PlanLabelReopen,
		"ASSISTANT_PLAN_RUNS_BY_ITSELF":         strconv.Itoa(wire.PlanRunsByItself),
		"ASSISTANT_PLAN_WATCH_ASK_AFTER_MS":     strconv.FormatInt(wire.PlanWatchAskAfter.Milliseconds(), 10),
		"ASSISTANT_PLAN_CHECK_GAP_MS":           strconv.FormatInt(wire.PlanCheckGap.Milliseconds(), 10),
		"ASSISTANT_BROWSER_CLAIM_WINDOW_MS":     strconv.FormatInt(proposal.BrowserClaimWindow.Milliseconds(), 10),
		"ASSISTANT_BROWSER_STEP_WINDOW_MS":      strconv.FormatInt(proposal.BrowserStepWindow.Milliseconds(), 10),
		"ASSISTANT_BROWSER_HANDOFF_WINDOW_MS":   strconv.FormatInt(proposal.BrowserHandoffWindow.Milliseconds(), 10),
		"ASSISTANT_PAGE_CONTEXT_MAX_BYTES":      strconv.Itoa(wire.PageContextMaxBytes),
		"ASSISTANT_PAGE_CONTEXT_MAX_RESOURCES":  strconv.Itoa(wire.PageContextMaxResources),
		"ASSISTANT_PAGE_CONTEXT_MAX_ACCEPTS":    strconv.Itoa(wire.PageContextMaxAccepts),
		"ASSISTANT_PAGE_DRAFT_MAX_FIELDS":       strconv.Itoa(wire.PageDraftMaxFields),
		"ASSISTANT_PAGE_DRAFT_VALUE_MAX_RUNES":  strconv.Itoa(wire.PageDraftValueMaxRunes),
		"ASSISTANT_PAGE_DRAFT_HELP_MAX_RUNES":   strconv.Itoa(wire.PageDraftHelpMaxRunes),
		"ASSISTANT_PAGE_DRAFT_LABEL_MAX_RUNES":  strconv.Itoa(wire.PageDraftLabelMaxRunes),
		"ASSISTANT_PAGE_DRAFT_HINT_MAX_RUNES":   strconv.Itoa(wire.PageDraftHintMaxRunes),
		"ASSISTANT_PAGE_DRAFT_SECRET_PATH":      wire.PageDraftSecretPath,
		"ASSISTANT_PAGE_VIEW_MAX_BYTES":         strconv.Itoa(wire.PageViewMaxBytes),
		"ASSISTANT_PAGE_VIEW_MAX_NODES":         strconv.Itoa(wire.PageViewMaxNodes),
		"ASSISTANT_PAGE_VIEW_NAME_MAX_RUNES":    strconv.Itoa(wire.PageViewNameMaxRunes),
		"ASSISTANT_PAGE_VIEW_ERROR_MAX_RUNES":   strconv.Itoa(wire.PageViewErrorMaxRunes),
		"ASSISTANT_AUDIT_REASON_MAX_RUNES":      strconv.Itoa(wire.AuditReasonMaxRunes),
		"ASSISTANT_KEEPALIVE_SECONDS":           strconv.Itoa(wire.KeepaliveSeconds),
		"ASSISTANT_ACTION_CONTEXT_INVALIDATE":   wire.ActionContextInvalidate,
		"ASSISTANT_DIGEST_PREFIX":               wire.DigestPrefix,
		// --- a page action's report ---
		"ASSISTANT_ACTION_REPORT_LINE_MAX_BYTES": strconv.Itoa(wire.ActionReportLineMaxBytes),
		// --- a page context's grammars and its strings' bounds ---
		"ASSISTANT_PAGE_SCREEN_PATTERN":            wire.PageScreenPattern,
		"ASSISTANT_PAGE_KEY_PATTERN":               wire.PageKeyPattern,
		"ASSISTANT_PAGE_TITLE_MAX_RUNES":           strconv.Itoa(wire.PageTitleMaxRunes),
		"ASSISTANT_TITLE_MAX_RUNES":                strconv.Itoa(wire.TitleMaxRunes),
		"ASSISTANT_PAGE_VALUE_MAX_BYTES":           strconv.Itoa(wire.PageValueMaxBytes),
		"ASSISTANT_PAGE_ID_MAX_BYTES":              strconv.Itoa(wire.PageIDMaxBytes),
		"ASSISTANT_PAGE_MAP_MAX_KEYS":              strconv.Itoa(wire.PageMapMaxKeys),
		"ASSISTANT_PAGE_DRAFT_FILE_NAME_MAX_BYTES": strconv.Itoa(wire.PageDraftFileNameMaxBytes),
		// --- a schema's bounds, which every action's arguments are held within ---
		"ASSISTANT_ACTION_ARGS_MAX_BYTES":             strconv.Itoa(wire.ActionArgsMaxBytes),
		"ASSISTANT_ACTION_ARGS_MAX_MEMBERS":           strconv.Itoa(wire.ActionArgsMaxMembers),
		"ASSISTANT_ACTION_ARGS_MAX_ENUM":              strconv.Itoa(wire.ActionArgsMaxEnum),
		"ASSISTANT_ACTION_ARGS_DESCRIPTION_MAX_RUNES": strconv.Itoa(wire.ActionArgsDescriptionMaxRunes),
		"ASSISTANT_FILE_MAX_BYTES":                    strconv.Itoa(wire.FileMaxBytes),
		"ASSISTANT_ATTACHMENTS_PER_TURN":              strconv.Itoa(wire.AttachmentsPerTurn),
	} {
		got, err := clientsource.Scalar(tree, name)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("contract/assistant.ts says %s = %s; the engine's is %s", name, got, want)
		}
	}
}

// shapes is every wire shape the dashboard declares, by its TypeScript name.
func shapes() map[string]reflect.Type {
	return map[string]reflect.Type{
		"AssistantFrame":               reflect.TypeFor[wire.Frame](),
		"AssistantConversationEvent":   reflect.TypeFor[wire.ConversationEvent](),
		"AssistantPageContextEvent":    reflect.TypeFor[wire.PageContextEvent](),
		"AssistantPageChip":            reflect.TypeFor[wire.PageChip](),
		"AssistantStatusEvent":         reflect.TypeFor[wire.StatusEvent](),
		"AssistantDeltaEvent":          reflect.TypeFor[wire.DeltaEvent](),
		"AssistantStepEvent":           reflect.TypeFor[wire.StepEvent](),
		"AssistantStepRequest":         reflect.TypeFor[wire.StepRequest](),
		"AssistantRefusal":             reflect.TypeFor[wire.Refusal](),
		"AssistantCardEvent":           reflect.TypeFor[wire.CardEvent](),
		"AssistantActionEvent":         reflect.TypeFor[wire.ActionEvent](),
		"AssistantInvalidate":          reflect.TypeFor[wire.Invalidate](),
		"AssistantDoneEvent":           reflect.TypeFor[wire.DoneEvent](),
		"AssistantErrorEvent":          reflect.TypeFor[wire.ErrorEvent](),
		"AssistantSnapshotEvent":       reflect.TypeFor[wire.SnapshotEvent](),
		"AssistantCard":                reflect.TypeFor[wire.Card](),
		"AssistantTableCard":           reflect.TypeFor[wire.TableCard](),
		"AssistantColumn":              reflect.TypeFor[wire.Column](),
		"AssistantExports":             reflect.TypeFor[wire.Exports](),
		"AssistantLink":                reflect.TypeFor[wire.Link](),
		"AssistantOutside":             reflect.TypeFor[wire.Outside](),
		"AssistantEntityCard":          reflect.TypeFor[wire.EntityCard](),
		"AssistantFact":                reflect.TypeFor[wire.Fact](),
		"AssistantEntityItem":          reflect.TypeFor[wire.EntityItem](),
		"AssistantNoun":                reflect.TypeFor[wire.Noun](),
		"AssistantProposalCard":        reflect.TypeFor[wire.ProposalCard](),
		"AssistantChange":              reflect.TypeFor[wire.Change](),
		"AssistantWord":                reflect.TypeFor[wire.Word](),
		"AssistantReceipt":             reflect.TypeFor[wire.Receipt](),
		"AssistantRef":                 reflect.TypeFor[wire.Ref](),
		"AssistantPart":                reflect.TypeFor[wire.Part](),
		"AssistantPageActionRef":       reflect.TypeFor[wire.PageActionRef](),
		"AssistantTechnicalRequest":    reflect.TypeFor[wire.TechnicalRequest](),
		"AssistantFailure":             reflect.TypeFor[wire.Failure](),
		"AssistantOpenInAppCard":       reflect.TypeFor[wire.OpenInAppCard](),
		"AssistantOpenOutsideCard":     reflect.TypeFor[wire.OpenOutsideCard](),
		"AssistantPlanCard":            reflect.TypeFor[wire.PlanCard](),
		"AssistantPlanRevision":        reflect.TypeFor[wire.PlanRevision](),
		"AssistantPlanSeat":            reflect.TypeFor[wire.PlanSeat](),
		"AssistantPlanGoal":            reflect.TypeFor[wire.PlanGoal](),
		"AssistantPlanDropped":         reflect.TypeFor[wire.PlanDropped](),
		"AssistantPlanChange":          reflect.TypeFor[wire.PlanChange](),
		"AssistantPlanStep":            reflect.TypeFor[wire.PlanStep](),
		"AssistantPlanCopy":            reflect.TypeFor[wire.PlanCopy](),
		"AssistantPlanCheck":           reflect.TypeFor[wire.PlanCheck](),
		"AssistantPlanBrowser":         reflect.TypeFor[wire.PlanBrowser](),
		"AssistantPlanRun":             reflect.TypeFor[wire.PlanRun](),
		"AssistantTurnBrowser":         reflect.TypeFor[wire.TurnBrowser](),
		"AssistantTurnAsked":           reflect.TypeFor[wire.TurnAsked](),
		"AssistantBrowserRequest":      reflect.TypeFor[wire.BrowserRequest](),
		"AssistantHeldFile":            reflect.TypeFor[wire.HeldFile](),
		"AssistantPlanBrowserIdentity": reflect.TypeFor[wire.PlanBrowserIdentity](),
		"AssistantBrowserReport":       reflect.TypeFor[wire.BrowserReport](),
		"AssistantBrowserContext":      reflect.TypeFor[wire.BrowserContext](),
		"AssistantBrowserPage":         reflect.TypeFor[wire.BrowserPage](),
		"AssistantBrowserTab":          reflect.TypeFor[wire.BrowserTab](),
		"AssistantPlanClaim":           reflect.TypeFor[wire.PlanClaim](),
		"AssistantPlanStepRequest":     reflect.TypeFor[wire.PlanStepRequest](),
		"AssistantErrorCard":           reflect.TypeFor[wire.ErrorCard](),
		"AssistantNoticeCard":          reflect.TypeFor[wire.NoticeCard](),
		"AssistantOversizeCard":        reflect.TypeFor[wire.OversizeCard](),
		"AssistantBriefCard":           reflect.TypeFor[wire.BriefCard](),
		"AssistantBriefScope":          reflect.TypeFor[wire.BriefScope](),
		"AssistantBriefNeed":           reflect.TypeFor[wire.BriefNeed](),
		"AssistantBriefAction":         reflect.TypeFor[wire.BriefAction](),
		"AssistantBriefPoint":          reflect.TypeFor[wire.BriefPoint](),
		"AssistantBriefSource":         reflect.TypeFor[wire.BriefSource](),
		"AssistantPageContext":         reflect.TypeFor[wire.PageContext](),
		"AssistantActionArgs":          reflect.TypeFor[wire.ActionArgs](),
		"AssistantResource":            reflect.TypeFor[wire.Resource](),
		"AssistantResourceRef":         reflect.TypeFor[wire.ResourceRef](),
		"AssistantPageDraft":           reflect.TypeFor[wire.PageDraft](),
		"AssistantDraftField":          reflect.TypeFor[wire.DraftField](),
		"AssistantDraftFileRef":        reflect.TypeFor[wire.DraftFileRef](),
		"AssistantPageView":            reflect.TypeFor[wire.PageView](),
		"AssistantViewNode":            reflect.TypeFor[wire.ViewNode](),
		"AssistantVersioned":           reflect.TypeFor[wire.Versioned](),
		"AssistantTurnRequest":         reflect.TypeFor[wire.TurnRequest](),
		"AssistantTurnInput":           reflect.TypeFor[wire.TurnInput](),
		"AssistantTurnAccepted":        reflect.TypeFor[wire.TurnAccepted](),
		"AssistantProposalDecision":    reflect.TypeFor[wire.ProposalDecision](),
		"AssistantProposalAnswer":      reflect.TypeFor[wire.ProposalAnswer](),
		"AssistantProposalRef":         reflect.TypeFor[wire.ProposalRef](),
		"AssistantActionReport":        reflect.TypeFor[wire.ActionReport](),
		"AssistantActionAnswer":        reflect.TypeFor[wire.ActionAnswer](),
		"AssistantStopAnswer":          reflect.TypeFor[wire.StopAnswer](),
		"AssistantPurgeAnswer":         reflect.TypeFor[wire.PurgeAnswer](),
		"AssistantAuditReadRequest":    reflect.TypeFor[wire.AuditReadRequest](),
		"AssistantConversationList":    reflect.TypeFor[wire.ConversationList](),
		"AssistantConversationCreated": reflect.TypeFor[wire.ConversationCreated](),
		"AssistantConversationSummary": reflect.TypeFor[wire.ConversationSummary](),
		"AssistantTranscript":          reflect.TypeFor[wire.Transcript](),
		"AssistantMessage":             reflect.TypeFor[wire.Message](),
		"AssistantOpenTurn":            reflect.TypeFor[wire.OpenTurn](),
		"AssistantAuditRead":           reflect.TypeFor[wire.AuditRead](),
		"AssistantTurnOutcome":         reflect.TypeFor[wire.TurnOutcome](),
		"AssistantViewerAssistant":     reflect.TypeFor[wire.ViewerAssistant](),
		"AssistantViewerModel":         reflect.TypeFor[wire.ViewerModel](),
		"AssistantConversationRename":  reflect.TypeFor[wire.ConversationRename](),
		"AssistantModelNotice":         reflect.TypeFor[wire.ModelNotice](),
		// --- a question's attachments ---
		"AssistantFileRef":    reflect.TypeFor[wire.FileRef](),
		"AssistantFileStored": reflect.TypeFor[wire.FileStored](),
	}
}

// member is one JSON member a Go shape carries, and whether it may be absent.
type member struct {
	name     string
	optional bool
}

// membersOf reads a struct's JSON members off its tags, by encoding/json's
// own rules: the tag's name, `omitempty` or `omitzero` as may-be-absent, and a
// field tagged "-" as no member at all.
func membersOf(t *testing.T, typ reflect.Type) []member {
	t.Helper()
	var out []member
	for i := range typ.NumField() {
		f := typ.Field(i)
		if !f.IsExported() {
			continue
		}
		tag, ok := f.Tag.Lookup("json")
		if !ok {
			t.Errorf("%s.%s carries no json tag, so its wire name is whatever Go "+
				"calls it", typ.Name(), f.Name)
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if name == "-" {
			continue
		}
		optional := slices.Contains(strings.Split(opts, ","), "omitempty") ||
			slices.Contains(strings.Split(opts, ","), "omitzero")
		out = append(out, member{name: name, optional: optional})
	}
	return out
}

// THE DASHBOARD SPEAKS THE ASSISTANT PROTOCOL: every shape carries the same
// members, with the same optionality, on both sides.
//
// The drawer is drawn from these interfaces, so a member the engine renames is
// one the drawer reads as absent forever, and a member the engine sends
// optionally that the client declares required is a crash on the first frame
// that leaves it out. Mutation: rename a json tag, or drop an omitempty, and
// its interface fails here.
func TestTheDashboardSpeaksTheAssistantProtocol(t *testing.T) {
	t.Parallel()
	tree := clientsource.Tree(t)
	for name, typ := range shapes() {
		client, err := clientsource.Interface(tree, name)
		if err != nil {
			t.Fatal(err)
		}
		declared := map[string]bool{}
		for _, m := range client {
			declared[m.Name] = m.Optional
		}
		engine := membersOf(t, typ)
		sent := map[string]bool{}
		for _, m := range engine {
			sent[m.name] = m.optional
			optional, ok := declared[m.name]
			switch {
			case !ok:
				t.Errorf("the engine sends %s.%s and contract/assistant.ts %s does not "+
					"declare it", typ.Name(), m.name, name)
			case optional != m.optional:
				t.Errorf("%s.%s is optional on the engine's side %v and on the "+
					"dashboard's %v; an omitempty field is an optional member",
					name, m.name, m.optional, optional)
			}
		}
		for _, m := range client {
			if _, ok := sent[m.Name]; !ok {
				t.Errorf("contract/assistant.ts %s declares %s, which the engine's %s "+
					"never sends", name, m.Name, typ.Name())
			}
		}
	}
}

// carriesJSON reports whether a struct is a wire shape: one whose fields name
// their JSON members. A struct with none, such as the stream decoder, is
// machinery rather than something sent.
func carriesJSON(st *ast.StructType) bool {
	for _, f := range st.Fields.List {
		if f.Tag != nil && strings.Contains(f.Tag.Value, `json:"`) {
			return true
		}
	}
	return false
}

// EVERY WIRE SHAPE IS HELD AGAINST THE CLIENT.
//
// The gate above holds the shapes it names, so a struct added to this package
// and left out of its table would reach the browser held by nothing. Read off
// the package's own source rather than a list, so the walk cannot share the
// table's omission. Mutation: add an exported struct to this package and this
// fails until the table names it.
func TestEveryWireShapeIsHeldAgainstTheClient(t *testing.T) {
	t.Parallel()
	held := map[string]bool{}
	for _, typ := range shapes() {
		held[typ.Name()] = true
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	found := 0
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(".", e.Name()), nil,
			parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				ts := spec.(*ast.TypeSpec)
				st, isStruct := ts.Type.(*ast.StructType)
				if !isStruct || !ts.Name.IsExported() || !carriesJSON(st) {
					continue
				}
				found++
				if !held[ts.Name.Name] {
					t.Errorf("wire.%s is a shape the engine sends and no gate holds it "+
						"against contract/assistant.ts: name it in shapes()", ts.Name.Name)
				}
			}
		}
	}
	if found < len(held) {
		t.Fatalf("the walk found %d shapes and the table holds %d, so it read less "+
			"than the package declares", found, len(held))
	}
}

// THE TAB ENDS A BROWSER STEP ON THE CODES THE ENGINE ENDS IT ON (ADR-0186).
// The tab lets go of its scope after a refusal with one of these codes, and
// the engine then offers no browser tool; a code only one side ends on leaves
// a model driving a scope the tab has dropped, or a scope nobody ends.
// Mutation: add a code to BrowserCode.Ends and this fails.
func TestTheTabEndsABrowserStepOnTheEnginesEndingCodes(t *testing.T) {
	t.Parallel()
	var want []string
	for _, c := range wire.BrowserCodes {
		if c.Ends() {
			want = append(want, string(c))
		}
	}
	body, err := clientsource.Literal(clientsource.Tree(t), "ASSISTANT_BROWSER_ENDING_CODES")
	if err != nil {
		t.Fatal(err)
	}
	if got := clientsource.Strings(body); !slices.Equal(slices.Sorted(slices.Values(got)),
		slices.Sorted(slices.Values(want))) {
		t.Errorf("contract/assistant.ts ASSISTANT_BROWSER_ENDING_CODES is %v, want exactly the "+
			"codes the engine ends a step on %v", got, want)
	}
}

// THE DASHBOARD SHOWS A PLAN'S QUESTION IN THE ENGINE'S WORDS (ADR-0186). The
// drawer draws a plan step question before its turn is read back, and the
// turn records the engine's own: a sentence changed on one side only shows
// one question as it is asked and another once the conversation is read
// again. Mutation: change one of wire.PlanAskQuestions and this fails.
func TestTheDashboardShowsAPlansQuestionInTheEnginesWords(t *testing.T) {
	t.Parallel()
	body, err := clientsource.Literal(clientsource.Tree(t), "ASSISTANT_PLAN_ASK_QUESTIONS")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := clientsource.Keys(body)
	if err != nil {
		t.Fatal(err)
	}
	values := clientsource.Strings(body)
	if len(keys) != len(values) {
		t.Fatalf("contract/assistant.ts ASSISTANT_PLAN_ASK_QUESTIONS has %d keys and %d strings: "+
			"write each question as one string literal", len(keys), len(values))
	}
	got := map[string]string{}
	for i, k := range keys {
		got[k] = values[i]
	}
	want := map[string]string{}
	for _, act := range wire.PlanAsks {
		want[string(act)] = wire.PlanAskQuestions()[act]
	}
	if !maps.Equal(got, want) {
		t.Errorf("contract/assistant.ts ASSISTANT_PLAN_ASK_QUESTIONS is %q, want the engine's %q",
			got, want)
	}
}
