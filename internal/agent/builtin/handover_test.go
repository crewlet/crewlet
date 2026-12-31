package builtin_test

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/advisor"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/skills"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifacts/commentanchor"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/codesearch"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/worklet"
)

// handsOverWords is every tool, on either surface, whose answer hands a model
// words somebody else wrote, beside the case that holds its labels: the
// surface, the writers and the trust on each fence, and the envelope. A case
// is `<TestName>` or `<TestName>/<subtest>`, and must exist.
//
// The sweep decides membership and this table only follows it: a tool the
// sweep finds handing words over that is missing here fails until its case is
// written, and an entry that hands nothing over fails until it goes. Never a
// hand-kept list: the reads somebody remembers are not the reads there are.
var handsOverWords = map[string]string{
	builtin.ListRunsTool:             "TestListRunsHandsATitleOverInTheFenceOfWhatItsTurnWasAsked",
	builtin.AnswerExecutorTool:       "TestEveryUntrustedReadIsFenced/answer_executor",
	builtin.AnswerMeetOutcomeTool:    "TestAMeetsWordsReachAModelFencedAsTheirWritersWords/answer_meet_outcome",
	builtin.CodeBlameTool:            "TestEveryUntrustedReadIsFenced/code_blame",
	builtin.CodeCherryPickTool:       "TestEveryUntrustedReadIsFenced/code_cherry_pick",
	builtin.CodeDiffTool:             "TestEveryUntrustedReadIsFenced/code_diff",
	builtin.CodeGetChangeTool:        "TestEveryUntrustedReadIsFenced/code_get_change",
	builtin.CodeGetCheckFailuresTool: "TestACheckLogIsFenced",
	builtin.CodeGetRepoTool:          "TestEveryUntrustedReadIsFenced/code_get_repo",
	builtin.CodeListChangesTool:      "TestEveryUntrustedReadIsFenced/code_list_changes",
	builtin.CodeListReposTool:        "TestEveryUntrustedReadIsFenced/code_list_repos",
	builtin.CodeLogTool:              "TestEveryUntrustedReadIsFenced/code_log",
	builtin.CodeReadTool:             "TestEveryUntrustedReadIsFenced/code_read",
	builtin.CodeRevertTool:           "TestEveryUntrustedReadIsFenced/code_revert",
	builtin.CloseMeetTool:            "TestAMeetsWordsReachAModelFencedAsTheirWritersWords/close_meet",
	builtin.CodeSearchTool:           "TestCodeSearchHitsAreFenced",
	builtin.CommentOnPageTool:        "TestEveryUntrustedReadIsFenced/comment_on_page",
	worklet.DescribeProjectTool:      "TestEveryUntrustedReadIsFenced/describe_project",
	builtin.FleetHealthTool:          "TestEveryUntrustedReadIsFenced/fleet_health",
	builtin.GetArtifactTool:          "TestEveryArtifactToolResultIsFenced/get_artifact",
	builtin.GetPageTool:              "TestEveryUntrustedReadIsFenced/get_page",
	builtin.GetWorkItemTool:          "TestEveryUntrustedReadIsFenced/get_work_item",
	builtin.LeaveMeetTool:            "TestAMeetsWordsReachAModelFencedAsTheirWritersWords/leave_meet",
	builtin.ListArtifactsTool:        "TestEveryArtifactToolResultIsFenced/list_artifacts",
	builtin.ListArtifactCommentsTool: "TestAThreadsWordsReachAModelFenced",
	builtin.ListChannelsTool:         "TestEveryUntrustedReadIsFenced/list_channels",
	builtin.ListPagesTool:            "TestEveryUntrustedReadIsFenced/list_pages",
	builtin.ListSessionsTool:         "TestEveryUntrustedReadIsFenced/list_sessions",
	builtin.ListFollowUpsTool:        "TestEveryUntrustedReadIsFenced/list_followups",
	worklet.ListProjectFilesTool:     "TestEveryUntrustedReadIsFenced/list_project_files",
	worklet.ListProjectsTool:         "TestEveryUntrustedReadIsFenced/list_projects",
	builtin.ListWorkItemsTool:        "TestEveryUntrustedReadIsFenced/list_work_items",
	worklet.ListWorkViewsTool:        "TestEveryUntrustedReadIsFenced/list_work_views",
	worklet.MyWorkTool:               "TestEveryUntrustedReadIsFenced/my_work",
	builtin.PublishArtifactTool:      "TestEveryArtifactToolResultIsFenced/publish_artifact on a stale base",
	builtin.QueryArtifactDataTool:    "TestEveryDataToolResultIsFenced",
	builtin.ReadArtifactDataTool:     "TestEveryDataToolResultIsFenced",
	builtin.ReadChannelTool:          "TestEveryUntrustedReadIsFenced/read_channel",
	builtin.ReadEmailTool:            "TestEachEmailOfAConversationSaysWhoseItIs",
	builtin.ListEmailsTool:           "TestTheListOfConversationsSaysWhoseWordsItHolds",
	builtin.SignUpEmailTool:          "TestWhatASiteSentIsNobodysOrder",
	builtin.ReadMeetTool:             "TestAMeetsWordsReachAModelFencedAsTheirWritersWords/read_meet",
	builtin.ReadSessionTool:          "TestEveryUntrustedReadIsFenced/read_session",
	worklet.ReadProjectFileTool:      "TestEveryUntrustedReadIsFenced/read_project_file",
	builtin.SearchKnowledgeTool:      "TestSearchKnowledgeFencesWhatAPageSays",
	builtin.SearchMessagesTool:       "TestEveryUntrustedReadIsFenced/search_messages",
	builtin.SearchWorkItemsTool:      "TestEveryUntrustedReadIsFenced/search_work_items",
	builtin.SpeakInMeetTool:          "TestAMeetsWordsReachAModelFencedAsTheirWritersWords/speak_in_meet",
	worklet.TaskActivityTool:         "TestEveryUntrustedReadIsFenced/task_activity",
	chatlet.UpdateChannelTool:        "TestEveryUntrustedReadIsFenced/update_channel",
	builtin.WaitForBrowserTool:       "TestAHandBackNoteReachesTheModelFencedAsAColleaguesWords",
	builtin.WaitInMeetTool:           "TestAMeetsWordsReachAModelFencedAsTheirWritersWords/wait_in_meet",
	worklet.WorkInboxTool:            "TestEveryUntrustedReadIsFenced/work_inbox",

	builtin.TrustRepositoryConfigTool: "TestATrustsAnswerNamesTheRepositoryAsItsOwnersWords",
}

// EVERY TOOL THAT HANDS A MODEL SOMEBODY ELSE'S WORDS IS FENCED, AND THE SET OF THEM
// IS DERIVED (ADR-0040). Every tool on both surfaces is called once over stores where
// every declared field ([provenance.FieldTag]) and every body held outside a record
// spells the reader's closer and a forged opener. A string holding the reader's token
// must be one whole fence opening no marker, no other string may open or close one,
// an answer carrying the words carries the envelope (or, as prose, a fence), and each
// writer the turn is said to have read is a seat by its handle or names none. A tool
// the sweep cannot reach fails rather than drops out of the set ([handsOverWords]).
//
// Mutation: answer list_work_items through jsonAnswer, drop answer_executor's
// foreignRead, name a meet's writer by its key, or add or delete an entry.
func TestEveryToolThatHandsOverSomebodysWordsIsFenced(t *testing.T) {
	t.Parallel()
	calls := sweepCalls(t)
	var mu sync.Mutex
	found := map[string][]string{}
	cases := caseNames(t)
	// Judged once every call ends, as a cleanup: a sequential group around the calls
	// would take a parallel slot again after them, behind every test queued.
	t.Cleanup(func() {
		if t.Failed() {
			// A failed call leaves the set short: comparing would blame its
			// tool as a stale entry rather than the call.
			return
		}
		for tool, via := range found {
			if _, held := handsOverWords[tool]; !held {
				t.Errorf("%s hands a model words somebody else wrote (%v) and no case holds what "+
					"it reads them as: write one — the surface, the writers and the trust on "+
					"each fence, and the envelope — and add it to handsOverWords", tool, via)
			}
		}
		for tool, test := range handsOverWords {
			if _, carried := found[tool]; !carried {
				t.Errorf("%s is in handsOverWords, and no call of it hands over anybody's words: "+
					"drop its entry, or give the rig what it would hand over", tool)
			}
			if !cases[test] {
				t.Errorf("%s is held by %s, which is no test or subtest in this package", tool, test)
			}
		}
		// AND THE ONE TEST OF READS HOLDS ONLY READS THAT HAND WORDS OVER, so a
		// case for a tool that hands nothing over is not mistaken for one.
		for name := range cases {
			sub, ok := strings.CutPrefix(name, "TestEveryUntrustedReadIsFenced/")
			if !ok {
				continue
			}
			tool, _, _ := strings.Cut(sub, " ")
			tool, _, _ = strings.Cut(tool, "'")
			if _, carried := found[tool]; !carried {
				t.Errorf("TestEveryUntrustedReadIsFenced has a case %q for %s, whose answer hands "+
					"over nobody's words", sub, tool)
			}
		}
	})
	for _, c := range calls {
		t.Run(c.name(), func(t *testing.T) {
			t.Parallel()
			r := newSweepRig(t)
			got, err := r.call(t, c)
			if err != nil {
				t.Fatalf("the call ended with %v", err)
			}
			switch {
			case c.refused != "" && (!got.Failed || tools.RefusalOf(got) != c.refused):
				t.Fatalf("answered %v %q, want a %s refusal", tools.RefusalOf(got), got.Output, c.refused)
			case c.refused == "" && got.Failed:
				t.Fatalf("the sweep could not reach the answer, so it cannot say whether the "+
					"tool hands over somebody's words — give the call what it needs in "+
					"sweepArgs or the rig: %s", got.Output)
			}
			for _, a := range got.Read {
				if a.Seat != "" && !iam.ValidSeatHandle(a.Seat) {
					t.Errorf("the turn is said to have read %q, which is no seat's handle: name the seat that wrote it",
						a.Seat)
				}
			}
			sweepHeld(t, got.Output)
			if sweepDefused(t, got.Output) {
				mu.Lock()
				found[c.tool] = append(found[c.tool], c.name())
				mu.Unlock()
			}
		})
	}
}

// AND THE ARGUMENTS THE SWEEP CALLS WITH ARE ALL FOR TOOLS IT CALLS: an entry
// for a tool gone from both surfaces is an entry nothing reads.
func TestTheSweepsArgumentsAreForRegisteredTools(t *testing.T) {
	t.Parallel()
	r := newSweepRig(t)
	for name := range r.args {
		_, seat := r.seat.Lookup(name)
		_, operator := r.operator.Lookup(name)
		if !seat && !operator {
			t.Errorf("the sweep holds arguments for %s, which neither surface registers", name)
		}
	}
}

// sweepCall is one call the sweep makes: a tool on a surface, with the rig's
// arguments for it, or a variant's — a second answer the same tool gives.
type sweepCall struct {
	surface string
	tool    string
	variant string
	args    map[string]any
	// refused is the refusal the variant is answered with, where the answer
	// that hands words over IS a refusal (a stale publish).
	refused tools.Refusal
	// job is the executor's job the call is made from, as its bridge names it
	// (turnctx.WithJob): "" for every call but the one a tool that waits on
	// its job's browser needs.
	job string
}

func (c sweepCall) name() string {
	if c.variant == "" {
		return c.surface + "/" + c.tool
	}
	return c.surface + "/" + c.tool + "/" + c.variant
}

// sweepVariants are the answers a tool gives besides its ordinary one that
// hand words over: a thread rather than a room, a stale publish's live
// version, each part of a change past its summary, a page of a check's kept
// log, a revert's and a pick's conflict, whose marked text is the
// repository's, and a colleague's sessions rather than the runs around.
func sweepVariants(r *sweepRig) []sweepCall {
	changePart := func(part string) sweepCall {
		args, _ := holdingCall(builtin.CodeGetChangeTool)
		args["part"] = part
		if part == "diff" {
			args["file"] = "a.txt"
		}
		return sweepCall{tool: builtin.CodeGetChangeTool, variant: part, args: args}
	}
	checkLog := func() sweepCall {
		args, _ := holdingCall(builtin.CodeGetCheckFailuresTool)
		args["cursor"] = firstLogPage
		return sweepCall{tool: builtin.CodeGetCheckFailuresTool, variant: "log", args: args}
	}
	conflict := func(tool string) sweepCall {
		args, _ := holdingCall(tool)
		args["branch"] = sweepConflicted
		return sweepCall{tool: tool, variant: "conflict", refused: tools.RefusalInvalid, args: args}
	}
	return []sweepCall{
		{tool: builtin.ReadChannelTool, variant: "thread",
			args: map[string]any{"channel": chatRoomID, "thread": "m1"}},
		{tool: builtin.PublishArtifactTool, variant: "stale base", refused: tools.RefusalStaleVersion,
			args: map[string]any{"artifact": r.artifact, "base_version": 1, "content": "<p>plain</p>"}},
		changePart("findings"), changePart("reviews"), changePart("comments"), changePart("diff"),
		changePart("checks"), checkLog(),
		conflict(builtin.CodeRevertTool), conflict(builtin.CodeCherryPickTool),
		{tool: builtin.ListRunsTool, variant: "sessions", args: map[string]any{"handle": "agent-ceo"}},
	}
}

// sweepCalls is every registered tool on each surface, and each variant on
// each surface that registers its tool.
func sweepCalls(t *testing.T) []sweepCall {
	t.Helper()
	r := newSweepRig(t)
	var out []sweepCall
	for _, surface := range []string{"seat", "operator"} {
		reg := r.registry(surface)
		for _, name := range reg.Names() {
			c := sweepCall{surface: surface, tool: name, args: r.args[name]}
			// A PERSON'S VERB ON A SEAT'S SURFACE is refused by the table
			// before anything is read.
			if human, _ := authz.HumanOnlyOf(authz.Action(name)); human && surface == "seat" {
				c.refused = tools.RefusalForbidden
			}
			// AND AN OWN-SEAT VERB NAMING ANOTHER SEAT, as the sweep's call
			// does for the person who takes it on the operator's surface.
			if own, _ := authz.SeatOwnOf(authz.Action(name)); own && surface == "seat" {
				c.refused = tools.RefusalForbidden
			}
			// A CALL HELD FOR APPROVAL is refused bare before it reads
			// anything; once approved it answers as code_merge_change does.
			if name == builtin.AskToMergeTool || name == builtin.AskToDeployTool {
				c.refused = tools.RefusalForbidden
			}
			// A WAIT acts for the job that calls, which the sweep's turn names
			// none of, and answers nobody's words.
			if name == builtin.WaitForRunTool {
				c.refused = tools.RefusalUnavailable
			}
			// A WAIT FOR A HAND-BACK is made from the job whose browser it
			// waits on, which names it, a trust from the job whose seat trusts,
			// and a meet's call from the job in it.
			if name == builtin.WaitForBrowserTool || name == builtin.TrustRepositoryConfigTool ||
				slices.Contains(builtin.MeetToolNames(), name) {
				c.job = sweepJob
			}
			out = append(out, c)
		}
		for _, v := range sweepVariants(r) {
			if _, held := reg.Lookup(v.tool); held {
				v.surface = surface
				out = append(out, v)
			}
		}
	}
	if len(out) < 100 {
		t.Fatalf("the sweep has %d calls to make — the rig registered too little to "+
			"certify anything", len(out))
	}
	return out
}

// sweepRig is every tool this build registers, on both surfaces, over stores
// whose every declared field holds the sweep's words.
type sweepRig struct {
	turn     *turnctx.Turn
	mailed   *turnctx.Turn // the one that an email started
	seat     *tools.Registry
	operator *tools.Registry
	args     map[string]map[string]any
	artifact string
}

// sweepSessionTurn is the turn of the session the rig's seat keeps: one id for
// every rig, since the calls the sweep makes are named from one rig and made
// on another.
const sweepSessionTurn = "0193f3c4-1d2e-7a8b-9c0d-1e2f3a4b5c6d"

// sweepWords marks the words the rig's stores hold, so an answer that carries
// them is found whatever else it carries.
const sweepWords = "SWEEP-WORDS"

// sweepJob is the executor's job the sweep's wait for a hand-back is made
// from ([sweepCall.job]).
const sweepJob = "0193f3c4-1d2e-7a8b-9c0d-1e2f3a4b5c6e"

func newSweepRig(t *testing.T) *sweepRig {
	t.Helper()
	turn, b := readerTurn(t)
	// THE TURN AS THE ENGINE BUILDS ONE: a code tool resolves a repository
	// through its lookups, and a code write derives its operation from its
	// run id and work start.
	turn.Lookups, turn.Holds, turn.Calls = turnctx.NewLookups(), turnctx.NewHolds(nil), turnctx.NewCallLog()
	turn.RunID, turn.WorkSince = statelog.NewOpID(time.Now(), ""), time.Now().UTC().Truncate(time.Second)
	words := sweepWords + " " + attack(b, "somebody's words")

	trk := newFakeTracker()
	trk.tasks["ENG-5"] = worklet.TaskDetail{
		Task: worklet.Task{ID: "id-5", Key: "ENG-5", Project: "ENG",
			Status: worklet.StatusTodo, StatusGroup: worklet.GroupNotStarted,
			Removed: &worklet.Tombstone{By: "ops", At: fakeAt}},
		Complete: true,
	}
	for k, d := range trk.tasks {
		poison(t, reflect.ValueOf(&d).Elem(), words)
		trk.tasks[k] = d
	}
	poison(t, reflect.ValueOf(&trk.activity).Elem(), words)
	poison(t, reflect.ValueOf(&trk.myWork).Elem(), words)
	poison(t, reflect.ValueOf(&trk.projects).Elem(), words)
	poison(t, reflect.ValueOf(&trk.project).Elem(), words)
	poison(t, reflect.ValueOf(&trk.viewListing).Elem(), words)
	poison(t, reflect.ValueOf(&trk.thread).Elem(), words)
	inbox := worklet.InboxAnswer{}
	poison(t, reflect.ValueOf(&inbox).Elem(), words)
	trk.inbox = &inbox
	trk.ranked = []worklet.Ranked{{ID: "i1", Key: "ENG-1"}}
	poison(t, reflect.ValueOf(&trk.ranked).Elem(), words)

	kb := newFakeKB()
	poison(t, reflect.ValueOf(&kb.page).Elem(), words)

	talk := newFakeChat()
	poison(t, reflect.ValueOf(&talk.room).Elem(), words)
	talk.transcript = []chatlet.MessageView{{Message: chatlet.Message{ID: "m1", ChannelID: chatRoomID,
		Author: "jane", AuthorKind: chatlet.AuthorHuman}}}
	poison(t, reflect.ValueOf(&talk.transcript).Elem(), words)
	talk.replies = []chatlet.MessageView{{Message: chatlet.Message{ID: "m2", ChannelID: chatRoomID,
		Author: "agent-ceo", AuthorKind: chatlet.AuthorAgent}}}
	poison(t, reflect.ValueOf(&talk.replies).Elem(), words)
	talk.rootBody = words
	talk.last = &chatlet.MessagePreview{}
	poison(t, reflect.ValueOf(talk.last).Elem(), words)
	talk.hits = []search.ChatHit{{MessageID: "m1", ChannelID: chatRoomID, Snippet: words}}

	files, objects := newFakeFiles(), newFakeObjects()
	obj, err := objects.Put(t.Context(), strings.NewReader(words), 1<<20, objstore.PutMeta{})
	if err != nil {
		t.Fatal(err)
	}
	file := worklet.File{Project: "ENG", Path: "notes.md", ContentType: "text/markdown; charset=utf-8",
		Hash: obj.Hash, Size: obj.Size, Object: obj.Key, Version: 1,
		CreatedBy: "founder", UpdatedBy: "agent-ceo"}
	poison(t, reflect.ValueOf(&file).Elem(), words)
	files.files["ENG/notes.md"] = file

	// AN ARTIFACT AT ITS SECOND VERSION, so a publish naming the first is the
	// stale one that is handed the live text back.
	arts := newFakeArtifacts()
	h := arts.seed("agent-cto", iam.ActorAgent, cto,
		[]artifacts.Share{shareWith("founder", artifacts.RoleEditor),
			{Audience: artifacts.Audience{Kind: artifacts.AudienceCompany}, Role: artifacts.RoleEditor}},
		[2]string{"index.html", "<p>first</p>"})
	arts.republish(h.ID, founder, [2]string{"index.html", words})
	arts.mu.Lock()
	held := arts.heads[h.ID]
	held.Capabilities = []artifacts.Capability{artifacts.CapabilityAssets}
	poison(t, reflect.ValueOf(&held).Elem(), words)
	arts.heads[h.ID] = held
	arts.mu.Unlock()
	// A THREAD ON IT, its quote and its remark the sweep's words.
	thread := arts.comment(h.ID, commentanchor.Whole(), words, remark("founder", iam.ActorHuman, words))
	// A FOLDER EVERYBODY MAY FILE IN, so filing and making a subfolder reach
	// their answers.
	arts.folder("f-marketing", "", "Marketing", "founder", iam.ActorHuman, companyShare)

	data := newFakeData()
	data.collection("notes", artifacts.ReadAll)
	row, err := json.Marshal(map[string]string{"note": words})
	if err != nil {
		t.Fatal(err)
	}
	data.row("notes", "d1", founder, string(row))

	// GITLET: the scratch repository [holdingCall] names, its change !7, and
	// writes that land but for a revert or pick onto [sweepConflicted]; a code
	// search and a check's kept log holding the sweep's words; and the
	// placement a purge's answer names.
	host := sweepGitletHost(t, words)
	codeWire := writeDeps(host, sweepCodeWrites(words))
	codeWire.Searcher = &codeSearches{answer: func(int, codesearch.Query) (codesearch.Answer, error) {
		hit := searchHit(host.detail.Name, "a.txt", 2, words)
		hit.Before, hit.After = []string{words}, []string{words}
		return codesearch.Answer{Hits: []codesearch.Hit{hit}}, nil
	}}
	codeWire.Logs = &checkLogs{text: words}
	codeWire.Placement = purgePlacement{}

	// A SESSION THE SEAT KEPT, its row's every declared field and its
	// transcript's one message the sweep's words.
	kept := newKeptSessions(t)
	session := kept.keepTurn(t, "agent-cto", sweepSessionTurn, "chat:room", words)
	poison(t, reflect.ValueOf(&session).Elem(), words)
	kept.replace("agent-cto", session.Turn, &session)

	// A FOLLOW-UP THE SEAT SCHEDULED, its row's every declared field the
	// sweep's words.
	pending := executordomain.FollowUp{ID: uuid.New(), Handle: "agent-cto", Turn: sweepSessionTurn,
		Cron: "0 9 * * 1", Until: fakeAt.Add(24 * time.Hour), Next: fakeAt.Add(time.Hour)}
	poison(t, reflect.ValueOf(&pending).Elem(), words)
	followUps := &followUpLedger{pending: map[string][]executordomain.FollowUp{"agent-cto": {pending}}}

	// AN EMAIL, its text and every field that its row declares the sweep's
	// words, and the turn that it started: in the others no email is answered,
	// and in this one no person is asked.
	came, emails := email.Message{Kind: email.KindMail, State: email.StateHanded, Party: partyOf(t, email.WhoOutsider)}, &shelf{}
	poison(t, reflect.ValueOf(&came).Elem(), words)
	came = emails.puts(came, words)
	// AND ONE OF A SITE THAT THE AGENT SIGNS UP AT, which nobody has taken yet.
	ofSite := email.Message{Kind: email.KindMail, State: email.StateAccepted, Party: partyOf(t, email.WhoSite)}
	poison(t, reflect.ValueOf(&ofSite).Elem(), words)
	emails.puts(ofSite, words)
	mailed := *turn
	mailed.ConversationKey, mailed.WakeIDs = types.EmailConversation(came.Thread), []string{came.ID.String()}
	mailed.WorkingFor = types.OutsiderOf(came.Thread)

	deps := builtin.Deps{
		Sessions:   kept.deps(),
		FollowUps:  followUps.deps(),
		Email:      emailDepsOver(emails),
		Emails:     emailPastOver(&heldRows{}),
		ToolSkills: sweepToolSkills{}, Knowledge: sweepSearcher{words: words},
		Work: builtin.WorkDeps{
			Fleet:  fleettime.New(nil, nil),
			Reader: trk, Writer: trk.as, Search: trk, Inbox: trk,
			ProjectWriter: func(builtin.Actor) builtin.ProjectWriter { return trk },
			Merges:        trk.merges, Moves: trk.moves, Dependencies: trk.depends,
			Files: files, FileWriter: files.as, Objects: objects,
			Grants: &fakeGrantDesk{company: hubCompany(t, "")},
		},
		Pages:        builtin.PageDeps{Reader: kb, Writer: kb},
		Artifacts:    artifactDeps(arts, artifactChart{}, requesters{}),
		ArtifactData: artifactDataDeps(data),
		Chat:         chatDeps(talk),
		Code:         codeWire,
		Authorize:    builtin.Decide(chartLeads, fleettime.New(nil, nil)),
	}
	seat := tools.NewRegistry()
	if _, err := builtin.Register(seat, deps); err != nil {
		t.Fatal(err)
	}
	// AND THE TOOLS FOR THE RUNS AROUND AN EXECUTOR'S RUN, which the engine
	// hands its surface outside the registry: a run beside the caller's of the
	// same requester carries the sweep's words in its title.
	for _, tool := range builtin.NewRunTools(sweepRuns{}) {
		if err := seat.RegisterWith(tool, tools.OriginBuiltin, tools.Annotations{}); err != nil {
			t.Fatal(err)
		}
	}
	// AND THE MEET TOOLS, handed to an executor's surface outside the registry
	// too: what a meet hands back carries the sweep's words in every field its
	// records declare.
	for _, entry := range builtin.NewMeetTools(sweepMeets{words: words}) {
		if err := seat.RegisterWith(entry.Tool, entry.Origin, entry.Annotations); err != nil {
			t.Fatal(err)
		}
	}
	// AND A BROWSER SEAT'S WAIT FOR A HAND-BACK, handed to its executor's
	// surface outside the registry too: the end it answers carries the
	// sweep's words in every field its record declares.
	handedBack := control.Ends{Outcome: control.OutcomeEnded, Next: "plain"}
	poison(t, reflect.ValueOf(&handedBack).Elem(), words)
	if err := seat.RegisterWith(builtin.NewWaitForBrowser(sweepBrowserWaits{ends: handedBack}),
		tools.OriginBuiltin, tools.Annotations{}); err != nil {
		t.Fatal(err)
	}
	// AND AN EXECUTOR'S TRUST OF A CHECKOUT'S CONFIG, handed to its surface
	// outside the registry too: the trust it answers carries the sweep's
	// words in the repository's name, key and branch.
	if err := seat.RegisterWith(builtin.NewTrustRepositoryConfig(sweepRepoTrusts{words: words}),
		tools.OriginBuiltin, tools.Annotations{}); err != nil {
		t.Fatal(err)
	}

	// THE OPERATOR CATALOGUE OVER THE SAME STORES, acting as whoever the
	// request's principal is, with every seam it alone has wired.
	company := organization(t)
	w := newLedgerFake(statelog.OutcomeApplied)
	op := operatorDeps(t)
	op.Org = func() *org.Organization { return company }
	op.Work.Reader, op.Work.Writer, op.Work.Search, op.Work.Inbox = trk, trk.as, trk, trk
	op.Work.Merges, op.Work.Moves, op.Work.Dependencies = trk.merges, trk.moves, trk.depends
	op.Work.ProjectWriter = func(builtin.Actor) builtin.ProjectWriter { return trk }
	op.Work.ViewWriter = func(builtin.Actor) builtin.ViewWriter { return w }
	op.Work.CatalogueWriter = func(builtin.Actor) builtin.CatalogueWriter { return w }
	op.Work.TrashWriter = func(builtin.Actor) builtin.TrashWriter { return w }
	op.Work.Placer = func(builtin.Actor) builtin.WorkPlacer { return w }
	op.Work.Files, op.Work.FileWriter, op.Work.Objects = files, files.as, objects
	op.Work.Actor = builtin.PrincipalActor
	op.Pages = deps.Pages
	op.Pages.Actor = builtin.PrincipalPageActor
	op.Knowledge = deps.Knowledge
	op.Artifacts, op.ArtifactData = deps.Artifacts, deps.ArtifactData
	op.Chat = deps.Chat
	op.Chat.Cursors, op.Chat.Actor = fakeCursors{}, builtin.PrincipalChatActor
	op.Code = codeWire
	op.Code.Actor = builtin.PrincipalActor
	op.Health.Code = op.Code
	// A NODE WHOSE ENGINE CAN'T START, its entry's every declared field the sweep's words.
	failing := failedNode("node-c", "plain", fakeAt, op.Health.Clock)
	poison(t, reflect.ValueOf(&failing).Elem(), words)
	op.Health.Away = awayRecord{nodes: []coord.NodeAway{failing}}
	op.Pauses.Org = op.Org
	op.PlanResets.Org = op.Org
	op.SeatMemory.Org = op.Org
	op.FollowUps.Org = op.Org
	// A SCHEDULE TO RUN NOW, on the seat the sweep names, and a runner that
	// sends it: what the answer carries is the seats it reached.
	company.Role("agent-ceo").Schedules = append(company.Role("agent-ceo").Schedules,
		org.Schedule{Name: "standup", Cron: "0 9 * * *", Task: "plain"})
	op.ScheduleRuns = builtin.ScheduleRunDeps{Runner: sendingRunner{}, Org: op.Org,
		Actor: builtin.PrincipalActor}
	// THE RUN RECORDS the operator's steer_turn reads first, where a note
	// waits once the turn has launched its executor: "turn-1" has none,
	// so the note goes to the fleet's scatter.
	op.Steer.Runs = &runRecords{}
	op.Runs.Desk = &deskFake{runs: map[string]sandbox.PendingRun{"turn-1": {TurnID: "turn-1",
		Status: sandbox.StatusAwaiting, AgentHandle: "agent-cto", AgentID: ctoSeat(t).String(),
		Requester: "founder", Audience: "founder", Question: words, LaunchID: "launch-turn-1"}}}
	operator := tools.NewRegistry()
	for _, tool := range builtin.OperatorTools(op) {
		if err := operator.RegisterWith(tool, tools.OriginBuiltin,
			builtin.AnnotationsFor(tool.Name())); err != nil {
			t.Fatal(err)
		}
	}

	args := sweepArgs(h.ID.String())
	maps.Copy(args, commentSweepArgs(h.ID.String(), thread))
	args[builtin.ReadSessionTool] = map[string]any{"turn_id": sweepSessionTurn}
	maps.Copy(args, everyWriteCall)
	maps.Copy(args, codeSweepArgs())
	maps.Copy(args, atlasSweepCalls())
	maps.Copy(args, meetSweepArgs())
	// NO RENAME, which is the container's lead's: the sweep's chart leads
	// projects and nothing else, and a save is what is being swept.
	args[builtin.SavePageTool] = map[string]any{"page": "p1", "base_version": 4, "body": "plain"}
	return &sweepRig{turn: turn, mailed: &mailed, seat: seat, operator: operator, args: args, artifact: h.ID.String()}
}

func (r *sweepRig) registry(surface string) *tools.Registry {
	if surface == "operator" {
		return r.operator
	}
	return r.seat
}

// call makes one sweep call: on a seat's surface in a turn of agent-cto's, and on
// the operator catalogue as the founder outside any turn, freshly
// re-authenticated so a step-up gesture (a purge) reaches its answer.
func (r *sweepRig) call(t *testing.T, c sweepCall) (tools.Result, error) {
	t.Helper()
	entry, ok := r.registry(c.surface).Lookup(c.tool)
	if !ok {
		t.Fatalf("%s is not registered on the %s surface", c.tool, c.surface)
	}
	if c.surface == "operator" {
		founder, _ := iam.From(personBoundTo("founder", iam.AllGrants...))
		founder.ReauthAt = fleettime.New(nil, nil).LapseIn(time.Hour)
		return entry.Tool.Call(withRequestKey(iam.WithPrincipal(context.Background(), founder), request(5)),
			c.args)
	}
	turn := r.turn
	if slices.Contains([]string{builtin.SendEmailTool, builtin.ReadEmailTool, builtin.CloseEmailTool}, c.tool) {
		turn = r.mailed
	}
	ctx := turnctx.WithPrincipal(t.Context(), turn)
	if c.job != "" {
		ctx = turnctx.WithJob(ctx, c.job)
	}
	if tool, ok := entry.Tool.(tools.SeatCallable); ok {
		return tool.CallForTurn(ctx, turn, c.args)
	}
	return entry.Tool.Call(ctx, c.args)
}

// commentSweepArgs are the comment tools' calls, on the sweep's thread.
func commentSweepArgs(artifact string, th artifactsdomain.CommentThread) map[string]map[string]any {
	ref := map[string]any{"artifact": artifact, "thread": th.ID.String(), "remark": th.Remarks[0].ID.String()}
	return map[string]map[string]any{
		builtin.ListArtifactCommentsTool:   {"artifact": artifact, "status": "all"},
		builtin.CommentOnArtifactTool:      {"artifact": artifact, "body": "plain", "asks": false},
		builtin.ResolveArtifactCommentTool: {"artifact": artifact, "thread": th.ID.String(), "version": 2},
		builtin.EditArtifactCommentTool:    {"artifact": ref["artifact"], "thread": ref["thread"], "remark": ref["remark"], "body": "plain"},
		builtin.RemoveArtifactCommentTool:  ref,
	}
}

// sweepArgs is what each tool the write table does not cover is called with:
// plain words, so whatever an answer carries of the sweep's came from a store.
func sweepArgs(artifact string) map[string]map[string]any {
	return map[string]map[string]any{
		builtin.AnswerExecutorTool:       {"turn_id": "turn-1", "launch_id": "launch-turn-1", "answer": "yes"},
		builtin.ArtifactFormatTool:       {"kind": "doc"},
		builtin.ArtifactMarkInboxTool:    {"read": []any{"r-1"}},
		builtin.AtlasGetTool:             {"name": "crewlet.acme.example"},
		builtin.AtlasTraceTool:           {"name": "crewlet.acme.example", "direction": "down"},
		builtin.CreateArtifactTool:       {"kind": "html", "title": "Plain title", "content": "<p>plain</p>"},
		builtin.CreateArtifactFolderTool: {"parent": "Marketing", "name": "Plain folder"},
		builtin.CloseEmailTool:           {"reason": "needs_no_answer"},
		worklet.DescribeProjectTool:      {"project": "ENG"},
		builtin.GetArtifactTool:          {"artifact": artifact},
		builtin.GetPageTool:              {"page": "p1"},
		worklet.GetPersonTool:            {"handle": "agent-ceo"},
		builtin.GetWorkItemTool:          {"item": "ENG-1"},
		worklet.ListProjectFilesTool:     {"project": "ENG"},
		worklet.ListWorkViewsTool:        {"container": "project:ENG"},
		builtin.LoadToolSkillTool:        {"key": "deploys"},
		builtin.LookupColleagueTool:      {"query": "agent-ceo"},
		builtin.MoveArtifactTool:         {"artifacts": []any{artifact}, "folder": "Marketing"},
		builtin.AtlasRefreshTool:         {"integration": "desk"},
		builtin.PauseSeatTool:            {"handle": "agent-ceo"},
		builtin.PublishArtifactTool:      {"artifact": artifact, "base_version": 2, "content": "<p>plain</p>"},
		builtin.QueryArtifactDataTool:    {"artifact": artifact, "collection": "notes"},
		builtin.ReadArtifactDataTool:     {"artifact": artifact, "collection": "notes"},
		builtin.ReadChannelTool:          {"channel": chatRoomID},
		worklet.ReadProjectFileTool:      {"project": "ENG", "path": "notes.md"},
		builtin.RequestAccessTool: {"item": "ENG-1", "ask": "founder", "access": string(advisor.AccessHealth),
			"why": "plain"},
		worklet.RemoveProjectFileTool:   {"project": "ENG", "path": "notes.md"},
		builtin.ResumeSeatTool:          {"handle": "agent-ceo"},
		builtin.RunScheduleTool:         {"scope_type": "role", "scope": "agent-ceo", "name": "standup"},
		builtin.ResetSessionPlansTool:   {"handle": "agent-ceo", "turn_id": "turn-1"},
		builtin.DeleteSeatMemoryTool:    {"handle": "agent-ceo", "harness": "claude-code", "path": "notes.md"},
		builtin.CancelFollowUpTool:      {"handle": "agent-ceo", "followup_id": "0192f3c4-1d2e-7a8b-9c0d-1e2f3a4b5c70"},
		builtin.ScheduleFollowUpTool:    {"task": "plain", "after": "2h"},
		builtin.SearchKnowledgeTool:     {"query": "deploy"},
		builtin.SendEmailTool:           {"text": "plain"},
		builtin.SignUpEmailTool:         {"site": "tool.example.com"},
		builtin.SearchMessagesTool:      {"text": "backoff"},
		builtin.SearchWorkItemsTool:     {"text": "checkout"},
		builtin.SetArtifactSchemaTool:   {"artifact": artifact, "collections": []any{map[string]any{"name": "notes"}}},
		builtin.ShareArtifactTool:       {"artifact": artifact, "to": "agent-ceo", "role": "viewer"},
		builtin.SteerTurnTool:           {"turn_id": "turn-1", "note": "plain"},
		builtin.SteerMeetTool:           {"meet_id": steeredMeet.String(), "message": "plain"},
		builtin.UnshareArtifactTool:     {"artifact": artifact, "from": "founder"},
		builtin.UpdateArtifactTool:      {"artifact": artifact, "icon": "chart"},
		builtin.UploadArtifactAssetTool: {"artifact": artifact, "name": "logo.png", "content": "iVBORw0KGgo=", "encoding": "base64"},
		worklet.WorkInboxTool:           {"handle": "agent-ceo"},
		builtin.WriteArtifactDataTool: {"artifact": artifact, "ops": []any{map[string]any{"op": "insert",
			"collection": "notes", "fields": map[string]any{"note": "plain"}}}},
		worklet.WriteProjectFileTool: {"project": "ENG", "path": "plain.md", "content": "plain"},

		builtin.TrustRepositoryConfigTool: sweepTrustArgs(),
	}
}

// codeSweepArgs is what each code tool is called with: [holdingCall]'s call
// on the scratch repository (a change read for its summary, the variants
// taking its parts; a diff for one file's patch), plus the person-only code
// writes and the operator's code and health reads, which [holdingCall] does
// not name.
func codeSweepArgs() map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, name := range slices.Concat(builtin.CodeToolNames(), []string{builtin.CodeSearchTool},
		builtin.CodeWrites()) {
		args, _ := holdingCall(name)
		if args == nil {
			args = map[string]any{}
		}
		out[name] = args
	}
	delete(out[builtin.CodeGetChangeTool], "part")
	out[builtin.CodeDiffTool]["file"] = "a.txt"
	repo := out[builtin.CodeGetRepoTool]["repo"]
	out[builtin.CodeImportRepoTool] = map[string]any{"name": "web", "url": "https://git.example.com/acme/web.git",
		"credential": "GITHUB_TOKEN", "owner": map[string]any{"kind": "unit", "ref": "eng"}}
	out[builtin.CodeReportCheckTool] = map[string]any{"repo": repo, "sha": mainOID, "checked_for": "main",
		"name": "lint", "status": "failed", "summary": "2 lint errors", "url": "https://ci.example.com/runs/1"}
	out[builtin.CodePurgeUnreachableTool] = map[string]any{"repo": repo}
	out[builtin.CodeMarkInboxTool] = map[string]any{"read": []any{"r-1"}}
	out[builtin.CodeMarkViewedTool] = map[string]any{"repo": repo, "change": "7",
		"viewed": []any{map[string]any{"path": "a.txt", "blob_oid": mainOID, "mode": "100644"}}}
	out[builtin.CodeRepoReadersTool] = map[string]any{"repo": repo}
	out[builtin.FleetHealthTool] = map[string]any{}
	out[builtin.CodeStatusTool] = map[string]any{}
	return out
}

// sweepConflicted is the branch a revert or a pick does not apply to on
// Gitlet in the rig: its engine write is answered a conflict whose marked text
// is the sweep's words ([sweepCodeWrites]).
const sweepConflicted = "conflicted"

// sweepGitletHost is [scratchHost]'s repository with change !7 (suggestions,
// a review and a comment) queued so a dequeue reaches its answer, and a Gitlet
// node answering by object id. Besides the declared fields poison fills, every
// body a code tool reads as somebody's words (descriptions, findings, reviews,
// comments, and git's file lines, patches, subjects and blame) holds the words.
func sweepGitletHost(t *testing.T, words string) *gitletHost {
	t.Helper()
	host := scratchHost(time.Hour)
	poison(t, reflect.ValueOf(&host.detail).Elem(), words)
	change := suggestedChange().queued()
	change.repo = host.detail.Name
	change.detail.Body = words
	for i := range change.findings {
		change.findings[i].Body = words
	}
	change.reviews = []gitlet.ReviewRow{{ID: "rv-1", Revision: 3, Reviewer: "founder", ReviewerKind: gitlet.PartyPerson,
		Verdict: gitlet.VerdictRequestChanges, Summary: words}}
	change.comments = []gitlet.CommentRow{{ID: "cm-1", ThreadID: "cm-1", Author: "agent-ceo",
		AuthorKind: gitlet.PartyAgent, Body: words}}
	poison(t, reflect.ValueOf(&change.detail).Elem(), words)
	poison(t, reflect.ValueOf(&change.findings).Elem(), words)
	poison(t, reflect.ValueOf(&change.reviews).Elem(), words)
	poison(t, reflect.ValueOf(&change.comments).Elem(), words)
	change.listing = []gitlet.ChangeSummary{change.detail.ChangeSummary}
	host.changes = change.read
	// A FAILED CHECK OF main, which also checks the change's head: its
	// summary, output tail and failure message are the tests' own output, as
	// its kept log ([checkLogs]) is.
	host.checks = []gitlet.CheckDetail{failedCheck(words, words, words, "a.go", len(words))}
	poison(t, reflect.ValueOf(&host.checks).Elem(), words)
	lines := strings.Count(words, "\n") + 1
	host.git = func(q gitlet.GitQuery) gitlet.GitAnswer {
		out := gitlet.GitAnswer{Kind: q.Kind, RepoID: q.RepoID, Position: codeAt(12)}
		switch q.Kind {
		case gitlet.GitBlob:
			out.Rev = blobOID
			out.Blob = &gitlet.BlobAnswer{Path: q.Blob.Path, OID: blobOID, Size: int64(len(words)), Lines: lines,
				StartLine: 1, EndLine: lines, Text: words}
		case gitlet.GitTree:
			out.Rev = mainOID
			out.Tree = &gitlet.TreeAnswer{Tree: blobOID, Entries: []gitlet.TreeEntry{}}
		case gitlet.GitDiff:
			// A PATCH IS ONE FILE'S, read by naming it; a stat names none.
			out.Diff = &gitlet.DiffAnswer{Base: q.Diff.Base, Head: q.Diff.Head, Files: []gitlet.DiffFile{}}
			if q.Diff.File != "" {
				out.Diff.Files = []gitlet.DiffFile{{Path: q.Diff.File, Status: "M"}}
				out.Diff.Patch = words
			}
		case gitlet.GitCompare:
			out.Compare = &gitlet.CompareAnswer{Base: q.Compare.Base, Head: q.Compare.Head, Files: []gitlet.DiffFile{}}
		case gitlet.GitLandedIn:
			out.LandedIn = &gitlet.LandedInAnswer{Commit: q.LandedIn.Commit, Target: q.LandedIn.Target,
				TargetOID: q.LandedIn.TargetOID, At: q.LandedIn.At, Landed: true}
		case gitlet.GitLog:
			out.Rev = q.Log.Rev
			out.Log = &gitlet.LogAnswer{Path: q.Log.Path, Scanned: 1, Commits: []gitlet.LogCommit{
				{OID: mainOID, Author: "Ana", Subject: words}}}
		case gitlet.GitBlame:
			out.Rev = q.Blame.Rev
			out.Blame = &gitlet.BlameAnswer{Path: q.Blame.Path, StartLine: 1, EndLine: 1, Lines: []gitlet.BlameLine{
				{Line: 1, Commit: mainOID, OrigLine: 1, Text: words}},
				Commits: map[string]gitlet.BlameCommit{mainOID: {Author: "Ana", Subject: words}}}
		}
		return out
	}
	return host
}

// sweepCodeWrites is Gitlet's writes, every one landing — but a revert
// or a pick onto [sweepConflicted], which git answers a conflict: the start of
// the file as it marked it, the sweep's words.
func sweepCodeWrites(words string) *codeWrites {
	return &codeWrites{write: func(w gitlet.EngineWrite) (gitlet.EngineWriteResult, error) {
		if (w.Kind == gitlet.WriteRevert || w.Kind == gitlet.WriteCherryPick) &&
			strings.HasSuffix(w.Ref, "/"+sweepConflicted) {
			return gitlet.EngineWriteResult{Refusal: gitlet.WriteConflict, Detail: "a.txt conflicts",
				Conflicts: []gitlet.Conflict{{Path: "a.txt", Kind: "CONFLICT (contents)", Base: blobOID,
					Ours: mainOID, Theirs: featureOID, Marked: words}}}, nil
		}
		return gitlet.EngineWriteResult{Outcome: statelog.OutcomeApplied, Commit: writtenOID,
			PushID: gitlet.WritePushID(w.OpID), Position: codeAt(13),
			Command: gitlet.Command{Ref: w.Ref, Old: w.ExpectedHead, New: writtenOID, Result: gitlet.ResultOK}}, nil
	}}
}

// sweepSearcher finds one page, whatever is asked: its title and its snippet
// are the sweep's words.
type sweepSearcher struct{ words string }

func (sweepSearcher) CanSearch(*org.Role, *org.Organization) bool { return true }

func (s sweepSearcher) Search(context.Context, knowledge.Query) knowledge.Result {
	return knowledge.Result{Hits: []knowledge.Hit{{Title: s.words, Snippet: s.words, PageID: "p1",
		Provenance: provenance.LabelForHosted("", provenance.SourcePageBody, nil, false)}}}
}

// sweepToolSkills holds one tool skill: the company's own instruction to its
// seats, which no fence holds (ADR-0040's "a schedule's task").
type sweepToolSkills struct{}

func (sweepToolSkills) Load(key string) (skills.Loaded, bool) {
	if key != "deploys" {
		return skills.Loaded{}, false
	}
	return skills.Loaded{Body: "# Deploys\n\nRun the checks first.", PageID: "s1", Title: "Deploys"}, true
}

func (sweepToolSkills) Keys() []string { return []string{"deploys"} }

// sweepHeld holds what a run is told of output where the call waited for a person's
// yes ([sandbox.HeldResult]): one fence of the prompt's own token round all of it, no
// remains of the reader's, and the words still there. HELD TO EVERY TOOL, not only the
// few that ask today: which one asks is a line in its definition.
func sweepHeld(t *testing.T, output string) {
	t.Helper()
	b := provenance.NewBoundary()
	result := sandbox.NewHeldResult(tokenIn(output), output, false)
	told := result.Told(b)
	if fences := provenance.Fences(told, b); len(fences) != 1 || fences[0] != told {
		t.Errorf("after a yes the answer is told outside one fence:\n%s", told)
	}
	if proseFencesIn(t, b, told); strings.Contains(told, provenance.NewEnvelope(provenance.TrustExternal, nil).Note) {
		t.Errorf("after a yes the answer still explains the fence it was read in:\n%s", told)
	}
	if len(output) < sandbox.MaxHeldResultBytes && strings.Contains(output, sweepWords) != strings.Contains(told, sweepWords) {
		t.Errorf("after a yes the answer lost its words:\n%s", told)
	}
}

// sweepDefused holds output to the fence's property, whatever token it
// carries, and reports whether it carries the sweep's words: a JSON answer
// through [fencesIn] and the envelope, prose through [proseFencesIn].
func sweepDefused(t *testing.T, output string) bool {
	t.Helper()
	carries := strings.Contains(output, sweepWords)
	var answer map[string]any
	if json.Unmarshal([]byte(output), &answer) == nil {
		fencesIn(t, tokenIn(output), output)
		if _, labelled := answer["provenance"]; carries && !labelled {
			t.Errorf("the answer hands over somebody's words with no envelope saying whose:\n%s", output)
		}
		return carries
	}
	fences := proseFencesIn(t, tokenIn(output), output)
	if carries && fences == 0 {
		t.Errorf("the answer hands over somebody's words with no fence saying whose:\n%s", output)
	}
	return carries
}

// proseFencesIn is [fencesIn] for an answer written as prose: every marker in
// it is an opener or a closer of b, as many of each, and with those removed
// nothing left carries b or opens a marker. It answers the number of fences.
func proseFencesIn(t *testing.T, b provenance.Boundary, output string) int {
	t.Helper()
	openers := regexp.MustCompile(`\[untrusted:` + string(b) + ` [^\]\n]*\]`)
	closers := regexp.MustCompile(`\[/untrusted:` + string(b) + `\]`)
	opened, closed := len(openers.FindAllString(output, -1)), len(closers.FindAllString(output, -1))
	if opened != closed {
		t.Errorf("the answer opens %d fences and closes %d:\n%s", opened, closed, output)
	}
	rest := closers.ReplaceAllString(openers.ReplaceAllString(output, ""), "")
	if strings.Contains(strings.ToUpper(rest), string(b)) {
		t.Errorf("the answer carries its token outside a fence line:\n%s", output)
	}
	if markerShaped.MatchString(rest) {
		t.Errorf("the answer opens a marker outside a fence line:\n%s", output)
	}
	return opened
}

// poison fills every field v declares somebody's words ([provenance.FieldTag])
// with words — giving a list, a map or a pointer on the way to one an entry
// to hold them — so whatever a tool hands over of a record, the words are in
// it. v must be settable.
func poison(t *testing.T, v reflect.Value, words string) {
	t.Helper()
	poisonAt(t, v, words, 0)
}

// poisonDepth bounds the walk, which follows a record's own types: a record
// is a few levels deep, and a type that nests itself is filled this far.
const poisonDepth = 12

func poisonAt(t *testing.T, v reflect.Value, words string, depth int) {
	t.Helper()
	if depth > poisonDepth {
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			if !declares(v.Type().Elem(), map[reflect.Type]bool{}) {
				return
			}
			v.Set(reflect.New(v.Type().Elem()))
		}
		poisonAt(t, v.Elem(), words, depth+1)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			if !f.IsExported() {
				continue
			}
			if _, declared := f.Tag.Lookup(provenance.FieldTag); declared {
				fill(t, v.Field(i), words, f)
				continue
			}
			if declares(f.Type, map[reflect.Type]bool{}) {
				poisonAt(t, v.Field(i), words, depth+1)
			}
		}
	case reflect.Slice:
		if v.Len() == 0 {
			v.Set(reflect.Append(v, reflect.Zero(v.Type().Elem())))
		}
		for i := 0; i < v.Len(); i++ {
			poisonAt(t, v.Index(i), words, depth+1)
		}
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String {
			return
		}
		if v.IsNil() {
			v.Set(reflect.MakeMap(v.Type()))
		}
		if v.Len() == 0 {
			v.SetMapIndex(reflect.ValueOf("sweep").Convert(v.Type().Key()), reflect.Zero(v.Type().Elem()))
		}
		for _, k := range v.MapKeys() {
			entry := reflect.New(v.Type().Elem()).Elem()
			entry.Set(v.MapIndex(k))
			poisonAt(t, entry, words, depth+1)
			v.SetMapIndex(k, entry)
		}
	}
}

// fill sets one declared field to words, in whatever shape it holds text.
func fill(t *testing.T, v reflect.Value, words string, f reflect.StructField) {
	t.Helper()
	encoded, err := json.Marshal(words)
	if err != nil {
		t.Fatal(err)
	}
	isRaw := func(t reflect.Type) bool {
		return t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8
	}
	switch typ := v.Type(); {
	case typ.Kind() == reflect.String:
		v.SetString(words)
	case isRaw(typ):
		v.SetBytes(encoded)
	case typ.Kind() == reflect.Slice && typ.Elem().Kind() == reflect.String:
		v.Set(reflect.ValueOf([]string{words}).Convert(typ))
	case typ.Kind() == reflect.Map && typ.Key().Kind() == reflect.String:
		var entry reflect.Value
		switch elem := typ.Elem(); {
		case elem.Kind() == reflect.String:
			entry = reflect.ValueOf(words).Convert(elem)
		case elem.Kind() == reflect.Interface:
			entry = reflect.ValueOf(words)
		case isRaw(elem):
			entry = reflect.ValueOf(encoded).Convert(elem)
		default:
			t.Fatalf("%s is declared %s and holds %s, whose entries hold no text", f.Name,
				provenance.FieldTag, typ)
		}
		m := reflect.MakeMap(typ)
		m.SetMapIndex(reflect.ValueOf("sweep").Convert(typ.Key()), entry)
		v.Set(m)
	default:
		t.Fatalf("%s is declared %s and holds %s, which holds no text", f.Name,
			provenance.FieldTag, typ)
	}
}

// declares reports whether a value of typ can hold a declared field.
func declares(typ reflect.Type, seen map[reflect.Type]bool) bool {
	if seen[typ] {
		return false
	}
	seen[typ] = true
	switch typ.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		return declares(typ.Elem(), seen)
	case reflect.Struct:
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			if !f.IsExported() {
				continue
			}
			if _, declared := f.Tag.Lookup(provenance.FieldTag); declared || declares(f.Type, seen) {
				return true
			}
		}
	}
	return false
}

// caseNames is every test in this package and every subtest one names with a
// string literal, as `<TestName>` and `<TestName>/<subtest>`.
func caseNames(t *testing.T) map[string]bool {
	t.Helper()
	paths, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	fset := token.NewFileSet()
	for _, path := range paths {
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parsing %s: %v", path, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") {
				continue
			}
			out[fn.Name.Name] = true
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Run" {
					return true
				}
				if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if name, err := strconv.Unquote(lit.Value); err == nil {
						out[fn.Name.Name+"/"+name] = true
					}
				}
				return true
			})
		}
	}
	if len(out) < 100 || !slices.ContainsFunc(slices.Collect(maps.Keys(out)), func(n string) bool {
		return strings.HasPrefix(n, "TestEveryUntrustedReadIsFenced/")
	}) {
		t.Fatalf("read %d tests and subtests — the walk certified nothing", len(out))
	}
	return out
}
