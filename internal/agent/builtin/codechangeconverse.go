package builtin

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/caveat"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/named"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/tools/argval"
	"github.com/crewlet/crewlet/internal/words"
)

// THE CONVERSATION WRITES (an ask for review, a review with its findings, a
// comment, its edit or delete and a thread's resolution, an answer to findings)
// are each ONE write of the change's conversation, decided by the repository's
// committing data node in one snapshot on the change's subject
// (gitlet.ConversationWrite, CodeWriter.Converse), whose writer stamps authors
// and ids. Each is a change write ([ChangeWrites]): admitted for every
// principal, judged where decided (rule D21), named by the same operation
// rule. The call reads the change ONCE and the write is decided at or past that
// read (ConversationWrite.Seen), so an unreached revision is unknown_revision.
// None names a version: asks and comments are additive, and a review judges
// the revision it names. A finding or anchored comment names the commit and
// blob its lines were read in, for gitlet.Reanchor ([conversing.anchor]).

// The conversation write tools' names: each is its authority row's action.
const (
	CodeRequestReviewTool   = string(authz.ActionCodeRequestReview)
	CodeReviewChangeTool    = string(authz.ActionCodeReviewChange)
	CodeCommentOnChangeTool = string(authz.ActionCodeCommentOnChange)
	CodeDeleteCommentTool   = string(authz.ActionCodeDeleteComment)
	CodeResolveFindingTool  = string(authz.ActionCodeResolveFinding)
)

// emptyTreeID is git's id of the tree with nothing in it, which git knows
// whether or not a repository stores it: the base a revision sharing no
// history with its target is read from, its change every file of its head.
const emptyTreeID = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// ---- one write of a change's conversation ----------------------------------- //

// conversing is one conversation-write call: its caller, repository and change
// ([changeRead]), its arguments, and its one read of the change (the row, with
// readiness where the write acts on it, the head revision, the read position).
type conversing struct {
	g      changeRead
	args   map[string]any
	change *gitlet.ChangeSummary
	head   gitlet.RevisionRow
	at     statelog.Position
}

// conversation binds the call's operation, resolves its repository and reads
// its change in the call's ONE linearizable read ([changeRead.ask]), IN BRIEF
// ([changeRead.head]): no conversation write needs the description, authors,
// counts or mergeability. judged reads it in detail ([changeRead.detail]) for
// the readiness a dequeue's queue precondition names.
func (d CodeDeps) conversation(ctx context.Context, turn *turnctx.Turn, tool string, c codeCaller,
	args map[string]any, name string, number int64, judged bool) (conversing, *tools.Result) {

	actor, bound := d.bindOperation(c.actor, tool, args)
	if bound != "" {
		r := failed(bound)
		return conversing{}, &r
	}
	c.actor = actor
	g := &changeRead{deps: d, turn: turn, tool: tool, c: c, name: name, number: number}
	if judged {
		detail, head, at, refusal := g.detail(ctx, statelog.Position{})
		if refusal != nil {
			return conversing{}, refusal
		}
		return conversing{g: *g, args: args, change: &detail.ChangeSummary, head: head, at: at}, nil
	}
	brief, head, at, refusal := g.head(ctx, statelog.Position{})
	if refusal != nil {
		return conversing{}, refusal
	}
	return conversing{g: *g, args: args, change: brief, head: head, at: at}, nil
}

// op is the call's operation: the one every write it makes is named by.
func (cv conversing) op() string {
	return opIDFor(cv.g.c.actor, cv.g.tool, changeVerb, cv.g.repo.ID, cv.args)
}

// send has the committing data node decide w under the call's operation, at or
// past the call's read of the change.
func (cv conversing) send(ctx context.Context, w gitlet.ConversationWrite) (gitlet.ConversationResult,
	*tools.Result) {

	w.OpID, w.Seen = cv.op(), cv.at
	return cv.decided(ctx, w)
}

// wrote is the record a write to cv's change wrote ([changeRecord]): an ask for
// review or a thread's resolution as much as a comment, since a wake answering
// one is about what the turn wrote, though neither is an outcome of the turn's.
func (cv conversing) wrote() types.WrittenRecord {
	if cv.change == nil {
		return types.WrittenRecord{}
	}
	return changeRecord(cv.change.ID)
}

// posting is [posting] on cv's change.
func (cv conversing) posting(words string) func(tools.Result, error) (tools.Result, error) {
	return posting(named.ChangeRef(cv.g.repo.Name, cv.g.number), words)
}

// decided stamps w's asker, ceiling and written-for together from the call's
// caller (the ceiling from its own bound carrier, never from tool arguments),
// then validates it as every change writer does (ConversationWrite.Validate),
// so a write no node would decide is refused naming its field before routing.
func (cv conversing) decided(ctx context.Context, w gitlet.ConversationWrite) (gitlet.ConversationResult,
	*tools.Result) {

	g := cv.g
	w.Asker, w.Ceiling, w.WrittenFor = g.c.asker, g.c.write, g.c.actor.WrittenFor
	if err := w.Validate(); err != nil {
		r := codeWriteFailure(ctx, g.tool, g.c.actor, g.repo.Name, err)
		return gitlet.ConversationResult{}, &r
	}
	res, err := g.deps.Writer.Converse(ctx, w)
	if err != nil {
		r := g.deps.failedWrite(ctx, g.turn, g.tool, g.c, g.repo, w.OpID, err)
		return gitlet.ConversationResult{}, &r
	}
	commit(g.turn, res.Outcome, conversed(w), cv.wrote())
	if res.Refusal != "" {
		r := conversationRefused(g.tool, res)
		return gitlet.ConversationResult{}, &r
	}
	switch res.Outcome {
	case statelog.OutcomeApplied, statelog.OutcomePending:
		return res, nil
	case statelog.OutcomeUnknown:
		r := unknownWrite(g.c.actor, g.tool, fmt.Sprintf("the write of %s's conversation landed", g.ref()), w.OpID,
			false, unknownNext(false, sameCall(g.c.actor, g.tool), fmt.Sprintf("Read %s with %s", g.ref(),
				CodeGetChangeTool), "the same write would be made twice"))
		return gitlet.ConversationResult{}, &r
	}
	r := faulted(ctx, g.tool, fmt.Errorf("builtin: Gitlet answered a conversation write with outcome %q "+
		"and no refusal", res.Outcome), fmt.Sprintf("%s could not tell what became of the write: %s.", g.tool,
		faultSaid))
	return gitlet.ConversationResult{}, &r
}

// codeConversationAnswer is a conversation write's answer: its outcome, the id
// it made (a review's findings' ids in the order raised) and, for a comment
// that also set its thread, what became of that.
type codeConversationAnswer struct {
	Repo          string           `json:"repo"`
	RenamedTo     string           `json:"renamed_to,omitempty"`
	RedirectUntil time.Time        `json:"redirect_until,omitzero"`
	Change        string           `json:"change"`
	Outcome       statelog.Outcome `json:"outcome"`
	Unchanged     bool             `json:"unchanged,omitempty"`
	ID            string           `json:"id,omitempty"`
	Findings      []string         `json:"findings,omitempty"`
	Position      string           `json:"position,omitempty"`
	// ThreadResolved is the state the call left the thread in, ThreadNotSet
	// why it left it unchanged; the comment stands either way.
	ThreadResolved *bool  `json:"thread_resolved,omitempty"`
	ThreadNotSet   string `json:"thread_not_set,omitempty"`
	OpID           string `json:"op_id,omitempty"`
}

// answerOf is res as the call answers it.
func (cv conversing) answerOf(res gitlet.ConversationResult) codeConversationAnswer {
	g := cv.g
	return codeConversationAnswer{Repo: g.repo.Name, RenamedTo: g.repo.Redirect, RedirectUntil: g.repo.RedirectUntil,
		Change: g.ref(), Outcome: res.Outcome, Unchanged: res.Unchanged, ID: res.ID, Findings: res.FindingIDs,
		Position: positionText(res.Position), OpID: g.c.actor.Operation}
}

// page renders an answer, every string defused as every code answer's is.
func (cv conversing) page(ctx context.Context, out codeConversationAnswer) (tools.Result, error) {
	return newForeignRead(cv.g.turn, cv.g.c.asker.Seat).page(ctx, cv.g.tool, out, "")
}

// conversationClass is a conversation refusal's class on [changeClass]'s
// reading: a rule of the change refusing the caller FORBIDDEN; an unreached
// revision STALE_VERSION; a state somebody must change (closed, merged,
// archived) CONFLICT; what is gone NOT_FOUND; what another call fixes INVALID;
// what waiting clears UNAVAILABLE. superseded is the home's own refusal, never
// a caller's, and has none.
func conversationClass(r gitlet.ConversationRefusal) (tools.Refusal, bool) {
	switch r {
	case gitlet.ConversationRefusalNotPermitted, gitlet.ConversationRefusalOwnChange,
		gitlet.ConversationRefusalNotAuthor, gitlet.ConversationRefusalNotRaiser:
		return tools.RefusalForbidden, true
	case gitlet.ConversationRefusalRepoArchived:
		return tools.RefusalConflict, true
	case gitlet.ConversationRefusalUnknownRevision:
		return tools.RefusalStaleVersion, true
	case gitlet.ConversationRefusalChangeClosed, gitlet.ConversationRefusalChangeMerged:
		return tools.RefusalConflict, true
	case gitlet.ConversationRefusalRepoDeleted, gitlet.ConversationRefusalChangeNotFound,
		gitlet.ConversationRefusalThreadGone, gitlet.ConversationRefusalCommentGone,
		gitlet.ConversationRefusalFindingGone:
		return tools.RefusalNotFound, true
	case gitlet.ConversationRefusalNoReviewer, gitlet.ConversationRefusalTooManyReviewers,
		gitlet.ConversationRefusalTooManyFindings:
		return tools.RefusalInvalid, true
	case gitlet.ConversationRefusalBusy, gitlet.ConversationRefusalNotApplied, gitlet.ConversationRefusalUnavailable:
		return tools.RefusalUnavailable, true
	}
	return "", false
}

// conversationRefused is a conversation write the change's writer refused, in
// its class, with the decide's own sentence and what to do about it.
func conversationRefused(tool string, res gitlet.ConversationResult) tools.Result {
	cause := writeRefusalError(string(res.Refusal), res.Detail)
	said := fmt.Sprintf("%s wrote nothing: %s (%s).", tool, res.Detail, res.Refusal)
	class, known := conversationClass(res.Refusal)
	if !known {
		return refusedBy(tools.RefusalInternalError, cause, said+" "+faultSaid+".")
	}
	switch class {
	case tools.RefusalStaleVersion:
		said += fmt.Sprintf(" Read the change again with %s: the node that decided has not reached what you read.",
			CodeGetChangeTool)
	case tools.RefusalUnavailable:
		said += " Nothing was written; make the same call again — it is the same write."
	case tools.RefusalForbidden:
		said += " That is a rule of the change, so the same call is refused again."
	case tools.RefusalConflict:
		said += fmt.Sprintf(" That is the change's or the repository's state, which the sentence names: read "+
			"the change again with %s before you decide, since the same call does not land while it stands.",
			CodeGetChangeTool)
	default:
		said += " The same call is refused again; change what it asks for."
	}
	return toPerson(refusedBy(class, cause, said), conversationRefusalWords(res.Refusal))
}

// conversationRefusalWords is a person's words for own_change, the one
// conversation refusal the change page's controls reach (when the person became
// an author since the page's read). Every other one keeps its code's own
// sentence, ADR-0060's floor: not_permitted has four rules, and its sentence
// names none of them.
func conversationRefusalWords(refusal gitlet.ConversationRefusal) caveat.Refusal {
	if refusal == gitlet.ConversationRefusalOwnChange {
		return caveat.ReviewOfYourOwnChange()
	}
	return caveat.Refusal{}
}

// ---- anchoring lines --------------------------------------------------------- //

// anchorAt is one place a call anchors lines: a file of the revision, on one
// side of its diff.
type anchorAt struct {
	path string
	side gitlet.Side
}

// anchored is where a revision's lines were read: the commit each side's
// lines are in, and the blob each anchored file is on its side.
type anchored struct {
	commit map[gitlet.Side]string
	blob   map[anchorAt]string
}

// anchor reads where rev's lines are for each place: its head on the new side,
// its recorded base on the old (refused as code_get_change's files are while
// the base is unrecorded, and on the old side of a revision sharing no history
// with its target, whose base holds nothing), and each file's blob from ONE
// diff read by object id kept to those files, at the floor of the records that
// moved its head and target.
// A file the revision does not change, or absent on the named side, is
// refused: findings and anchored comments are about the change's own lines.
func (cv conversing) anchor(ctx context.Context, rev gitlet.RevisionRow, at []anchorAt) (anchored, *tools.Result) {
	g := cv.g
	old := slices.ContainsFunc(at, func(a anchorAt) bool { return a.side == gitlet.SideOld })
	if refusal := g.recorded(cv.change, rev, old); refusal != nil {
		return anchored{}, refusal
	}
	base := rev.Facts.BaseOID
	out := anchored{commit: map[gitlet.Side]string{gitlet.SideNew: rev.Head, gitlet.SideOld: base},
		blob: map[anchorAt]string{}}
	if base == "" {
		base = emptyTreeID
	}
	var paths []string
	for _, a := range at {
		if !slices.Contains(paths, a.path) {
			paths = append(paths, a.path)
		}
	}
	slices.Sort(paths)
	files := map[string]gitlet.DiffFile{}
	q := gitlet.GitQuery{Kind: gitlet.GitDiff, RepoID: g.repo.ID, Fresh: g.floor(rev),
		Diff: &gitlet.DiffQuery{Base: base, Head: rev.Head, Paths: paths}}
	// Even within gitlet.MaxDiffPaths files, long paths can fill a page, so
	// the read follows each page's Next.
	for {
		page, refusal := g.deps.gitRead(ctx, g.turn, g.tool, g.c, g.repo, q)
		if refusal != nil {
			return anchored{}, refusal
		}
		if page.Diff == nil {
			r := faulted(ctx, g.tool, fmt.Errorf("builtin: Gitlet answered %s's diff with no diff", g.ref()),
				fmt.Sprintf("%s could not read revision %d of %s: %s.", g.tool, rev.N, g.ref(), faultSaid))
			return anchored{}, &r
		}
		for _, f := range page.Diff.Files {
			files[f.Path] = f
		}
		if page.Next == "" || len(page.Diff.Files) == 0 {
			break
		}
		q.Cursor = page.Next
	}
	for _, a := range at {
		f, changed := files[a.path]
		blob := f.NewOID
		if a.side == gitlet.SideOld {
			blob = f.OldOID
		}
		switch {
		case !changed:
			r := failed(fmt.Sprintf("%s: revision %d of %s does not change %s: a finding and an anchored comment "+
				"are about the change's own lines — say what concerns another file in the review's summary or a "+
				"comment of its own.", g.tool, rev.N, g.ref(), a.path))
			return anchored{}, &r
		case blob == "" && a.side == gitlet.SideNew:
			r := failed(fmt.Sprintf("%s: %s is deleted at revision %d of %s, so its lines are on side %s.",
				g.tool, a.path, rev.N, g.ref(), gitlet.SideOld))
			return anchored{}, &r
		case blob == "":
			r := failed(fmt.Sprintf("%s: %s is new in revision %d of %s, so its lines are on side %s.", g.tool,
				a.path, rev.N, g.ref(), gitlet.SideNew))
			return anchored{}, &r
		}
		out.blob[a] = blob
	}
	return out, nil
}

// revisionOf is the revision a call judges: the head, or the one `revision`
// names, read at session floored at the call's read of the change.
func (cv conversing) revisionOf(ctx context.Context, n int64) (gitlet.RevisionRow, *tools.Result) {
	if n == 0 || n == cv.head.N {
		return cv.head, nil
	}
	return cv.g.revision(ctx, n, cv.change.Revision, cv.at)
}

// sideArg is a side a call names, new where it names none.
func sideArg(tool, field string, raw string) (gitlet.Side, *tools.Result) {
	side := gitlet.Side(strings.TrimSpace(raw))
	if side == "" {
		return gitlet.SideNew, nil
	}
	if !side.Valid() {
		r := failedArg(field, fmt.Sprintf("%s: %s is %s (old is the revision's base and new its head), not %q.", tool, field,
			words.Or(gitlet.Sides()), clip(string(side))))
		return "", &r
	}
	return side, nil
}

// revisionArg is a call's `revision`, 0 for the change's head.
func revisionArg(tool string, args map[string]any) (int64, *tools.Result) {
	n := int64(argInt(args, "revision", 0))
	if n < 0 {
		r := failedArg("revision", fmt.Sprintf("%s: `revision` counts from 1; leave it out for the change's latest.", tool))
		return 0, &r
	}
	return n, nil
}

// handlesArg is a list of handles a call names — refused where one is no
// seat's handle or the list is past gitlet.MaxReviewersPerChange.
func handlesArg(tool, arg string, args map[string]any) ([]string, *tools.Result) {
	handles := argStrings(args, arg)
	if len(handles) > gitlet.MaxReviewersPerChange {
		r := failedArg(arg, fmt.Sprintf("%s: `%s` names %d, past the %d a change asks at once.", tool, arg, len(handles),
			gitlet.MaxReviewersPerChange))
		return nil, &r
	}
	for _, h := range handles {
		if !org.ValidHandle(h) {
			r := failedArg(arg, fmt.Sprintf("%s: `%s` names %q, which is no seat's handle.", tool, arg, clip(h)))
			return nil, &r
		}
	}
	return handles, nil
}

// ---- code_request_review ------------------------------------------------------ //

type codeRequestReview struct{ deps CodeDeps }

var _ tools.SeatCallable = (*codeRequestReview)(nil)

func (t *codeRequestReview) Name() string { return CodeRequestReviewTool }

func (t *codeRequestReview) Description() string {
	return "Ask `reviewers` to review a change, or `withdraw` an ask. A seat asked must review the repository and " +
		"not have written the change; a person may always be asked."
}

func (t *codeRequestReview) Parameters() map[string]any {
	return t.deps.ops.param(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"repo":      changeRepoParam(),
			"change":    changeParam(),
			"reviewers": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"withdraw":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"note":      map[string]any{"type": "string"},
		},
		"required": []string{"change"},
	})
}

func (t *codeRequestReview) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *codeRequestReview) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	tool := t.Name()
	c, refusal := t.deps.writeCaller(ctx, turn, tool)
	if refusal != nil {
		return *refusal, nil
	}
	name, number, refusal := changeArg(tool, args)
	if refusal != nil {
		return *refusal, nil
	}
	reviewers, refusal := reviewersArg(tool, "reviewers", args, c.asker)
	if refusal != nil {
		return *refusal, nil
	}
	withdraw, refusal := handlesArg(tool, "withdraw", args)
	if refusal != nil {
		return *refusal, nil
	}
	if len(reviewers)+len(withdraw) == 0 {
		return failed(fmt.Sprintf("%s needs `reviewers` to ask, or `withdraw` to take an ask back.", tool)), nil
	}
	cv, refusal := t.deps.conversation(ctx, turn, tool, c, args, name, number, false)
	if refusal != nil {
		return *refusal, nil
	}
	ask := gitlet.ReviewerRequest{RepoID: cv.g.repo.ID, ChangeID: cv.change.ID, Withdraw: withdraw,
		Note: argString(args, "note")}
	for _, h := range reviewers {
		ask.Request = append(ask.Request, gitlet.Reviewer{Handle: h})
	}
	res, refusal := cv.send(ctx, gitlet.ConversationWrite{Reviewers: &ask})
	if refusal != nil {
		return *refusal, nil
	}
	return cv.page(ctx, cv.answerOf(res))
}

// ---- code_review_change ------------------------------------------------------- //

type codeReviewChange struct{ deps CodeDeps }

var _ tools.SeatCallable = (*codeReviewChange)(nil)

func (t *codeReviewChange) Name() string { return CodeReviewChangeTool }

func (t *codeReviewChange) Description() string {
	return "Review a change's revision — its latest unless `revision` names one — in ONE record: a `verdict`, a " +
		"`summary`, `findings` on lines the revision changes, and `carries`, your own standing findings that still " +
		"stand; reviewing a later revision supersedes every other one of yours. A blocker holds the change until " +
		"dismissed or not carried."
}

func (t *codeReviewChange) Parameters() map[string]any {
	enum := func(values []string) map[string]any { return map[string]any{"type": "string", "enum": values} }
	return t.deps.ops.param(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"repo":     changeRepoParam(),
			"change":   changeParam(),
			"revision": map[string]any{"type": "integer"},
			"verdict":  enum(spelled(gitlet.Verdicts())),
			"summary":  map[string]any{"type": "string"},
			"findings": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":       map[string]any{"type": "string"},
						"side":       sideParam(),
						"line_start": map[string]any{"type": "integer"},
						"line_end":   map[string]any{"type": "integer"},
						"severity":   enum(spelled(gitlet.Severities())),
						"category":   enum(spelled(gitlet.Categories())),
						"title":      map[string]any{"type": "string"},
						"body":       map[string]any{"type": "string"},
						"suggestion": map[string]any{"type": "string",
							"description": "The lines to put in place of line_start..line_end."},
					},
					"required": []string{"path", "line_start", "severity", "category", "title"},
				},
			},
			"carries": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		},
		"required": []string{"change", "verdict"},
	})
}

// sideParam is a side argument as the conversation writes describe it.
func sideParam() map[string]any {
	return map[string]any{"type": "string", "enum": spelled(gitlet.Sides()),
		"description": "new (the revision's head, the default) or old (its base)."}
}

func (t *codeReviewChange) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *codeReviewChange) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	tool := t.Name()
	c, refusal := t.deps.writeCaller(ctx, turn, tool)
	if refusal != nil {
		return *refusal, nil
	}
	name, number, refusal := changeArg(tool, args)
	if refusal != nil {
		return *refusal, nil
	}
	n, refusal := revisionArg(tool, args)
	if refusal != nil {
		return *refusal, nil
	}
	review, places, refusal := reviewArgs(tool, args)
	if refusal != nil {
		return *refusal, nil
	}
	said := []string{review.Summary}
	for _, f := range review.Findings {
		said = append(said, f.Title, f.Body)
	}
	if review.Mentions, refusal = t.deps.mentionsOf(tool, said...); refusal != nil {
		return *refusal, nil
	}
	cv, refusal := t.deps.conversation(ctx, turn, tool, c, args, name, number, false)
	if refusal != nil {
		return *refusal, nil
	}
	rev, refusal := cv.revisionOf(ctx, n)
	if refusal != nil {
		return *refusal, nil
	}
	if len(review.Findings) > 0 {
		//nolint:govet // shadow: `x, refusal := f()` declares x too; see .golangci.yml
		lines, refusal := cv.anchor(ctx, rev, places)
		if refusal != nil {
			return *refusal, nil
		}
		for i := range review.Findings {
			f := &review.Findings[i]
			f.CommitOID, f.BlobOID = lines.commit[f.Side], lines.blob[anchorAt{path: f.Path, side: f.Side}]
		}
	}
	review.RepoID, review.ChangeID, review.Revision = cv.g.repo.ID, cv.change.ID, rev.N
	if turn != nil && c.asker.Kind == gitlet.PrincipalAgent {
		review.TurnID, review.Model = turn.RunID, gitlet.FitProvenance(toolloop.CallModel(ctx))
	}
	res, refusal := cv.send(ctx, gitlet.ConversationWrite{Review: &review})
	if refusal != nil {
		return *refusal, nil
	}
	return cv.posting(review.Summary)(cv.page(ctx, cv.answerOf(res)))
}

// reviewArgs is the review a call asks for, its findings' commits and blobs
// left for [conversing.anchor], and the places they anchor, or a refusal before
// anything is read. Limits beyond a field's shape (a title's bytes) are the
// change writer's rule, which [conversing.decided] holds before routing.
func reviewArgs(tool string, args map[string]any) (gitlet.Review, []anchorAt, *tools.Result) {
	review := gitlet.Review{Verdict: gitlet.Verdict(strings.TrimSpace(argString(args, "verdict"))),
		Summary: argString(args, "summary"), Carries: argStrings(args, "carries")}
	if !review.Verdict.Valid() {
		r := failed(fmt.Sprintf("%s needs `verdict`: one of %s.", tool, words.Or(gitlet.Verdicts())))
		return gitlet.Review{}, nil, &r
	}
	raw, _ := argval.List(args["findings"])
	if len(raw) > gitlet.MaxFindingsPerReview {
		r := failed(fmt.Sprintf("%s: %d findings, past the %d one review raises: split them into two reviews of "+
			"the same revision, which supersede nothing of each other.", tool, len(raw), gitlet.MaxFindingsPerReview))
		return gitlet.Review{}, nil, &r
	}
	var places []anchorAt
	for i, entry := range raw {
		m, ok := argval.Object(entry)
		if !ok {
			r := failed(fmt.Sprintf("%s: findings[%d] is not an object of `path`, `line_start`, `severity`, "+
				"`category` and `title`.", tool, i))
			return gitlet.Review{}, nil, &r
		}
		at := fmt.Sprintf("findings[%d]", i)
		side, refusal := sideArg(tool, at+".side", argString(m, "side"))
		if refusal != nil {
			return gitlet.Review{}, nil, refusal
		}
		f := gitlet.Finding{Path: strings.TrimSpace(argString(m, "path")), Side: side,
			LineStart: argInt(m, "line_start", 0), LineEnd: argInt(m, "line_end", 0),
			Severity: gitlet.Severity(strings.TrimSpace(argString(m, "severity"))),
			Category: gitlet.Category(strings.TrimSpace(argString(m, "category"))),
			Title:    argString(m, "title"), Body: argString(m, "body")}
		if f.LineEnd == 0 {
			f.LineEnd = f.LineStart
		}
		// A null `suggestion` is none, as argval.Object reads every null
		// member; a list or an object is refused.
		if s, present := m["suggestion"]; present {
			text, ok := argval.String(s)
			if !ok {
				r := failed(fmt.Sprintf("%s: %s.suggestion is the lines to put in place of the finding's, as text.",
					tool, at))
				return gitlet.Review{}, nil, &r
			}
			f.Suggestion = &text
		}
		switch {
		case f.Path == "":
			r := failed(fmt.Sprintf("%s: %s names no `path`: the file its lines are in.", tool, at))
			return gitlet.Review{}, nil, &r
		case f.LineStart < 1 || f.LineEnd < f.LineStart:
			r := failed(fmt.Sprintf("%s: %s's lines %d to %d: a finding's lines count from 1, the last at or past "+
				"the first.", tool, at, f.LineStart, f.LineEnd))
			return gitlet.Review{}, nil, &r
		case !f.Severity.Valid():
			r := failed(fmt.Sprintf("%s: %s.severity is one of %s.", tool, at, words.Or(gitlet.Severities())))
			return gitlet.Review{}, nil, &r
		case !f.Category.Valid():
			r := failed(fmt.Sprintf("%s: %s.category is one of %s.", tool, at, words.Or(gitlet.Categories())))
			return gitlet.Review{}, nil, &r
		}
		review.Findings = append(review.Findings, f)
		places = append(places, anchorAt{path: f.Path, side: f.Side})
	}
	return review, places, nil
}

// ---- code_comment_on_change --------------------------------------------------- //

type codeCommentOnChange struct{ deps CodeDeps }

var _ tools.SeatCallable = (*codeCommentOnChange)(nil)

func (t *codeCommentOnChange) Name() string { return CodeCommentOnChangeTool }

func (t *codeCommentOnChange) Description() string {
	return "Comment on a change: a thread of its own — on a line, with `anchor` — or a reply to a `thread` or a " +
		"`finding`. With `thread`, `resolve` marks the thread resolved (true) or open again (false), after the " +
		"reply where there is one. `edit` makes `body` the words of a comment of your own."
}

func (t *codeCommentOnChange) Parameters() map[string]any {
	return t.deps.ops.param(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"repo":    changeRepoParam(),
			"change":  changeParam(),
			"body":    map[string]any{"type": "string"},
			"thread":  map[string]any{"type": "string", "description": "A thread's first comment's id."},
			"finding": map[string]any{"type": "string", "description": "A finding's id."},
			"anchor": map[string]any{"type": "object", "properties": map[string]any{
				"revision": map[string]any{"type": "integer"}, "path": map[string]any{"type": "string"},
				"side": sideParam(), "line": map[string]any{"type": "integer"}},
				"required": []string{"path", "line"}},
			"resolve": map[string]any{"type": "boolean"},
			"edit":    map[string]any{"type": "string", "description": "A comment's id."},
		},
		"required": []string{"change"},
	})
}

func (t *codeCommentOnChange) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

// anchorArg is a comment's `anchor`, nil where the call names none.
type anchorArg struct {
	Revision int64  `json:"revision"`
	Path     string `json:"path"`
	Side     string `json:"side"`
	Line     int    `json:"line"`
}

func (t *codeCommentOnChange) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	tool := t.Name()
	c, refusal := t.deps.writeCaller(ctx, turn, tool)
	if refusal != nil {
		return *refusal, nil
	}
	name, number, refusal := changeArg(tool, args)
	if refusal != nil {
		return *refusal, nil
	}
	body := argString(args, "body")
	thread, finding := strings.TrimSpace(argString(args, "thread")), strings.TrimSpace(argString(args, "finding"))
	resolve, resolving := argval.Bool(args["resolve"])
	var anchor *anchorArg
	if raw, ok := args["anchor"]; ok && raw != nil {
		anchor = &anchorArg{}
		if err := decodeArg(raw, anchor); err != nil {
			return failed(fmt.Sprintf("%s: `anchor` is {\"path\", \"line\", and optionally \"side\" and "+
				"\"revision\"}: %v.", tool, err)), nil
		}
	}
	saying := strings.TrimSpace(body) != ""
	editing := strings.TrimSpace(argString(args, "edit"))
	switch {
	case editing != "" && (!saying || thread != "" || finding != "" || anchor != nil || resolving):
		return failed(fmt.Sprintf("%s: `edit` names one comment, whose words become `body`; it takes no "+
			"`thread`, `finding`, `anchor` or `resolve`.", tool)), nil
	case !saying && !resolving:
		return failed(fmt.Sprintf("%s needs `body`, or `resolve` with a `thread`.", tool)), nil
	case resolving && thread == "":
		return failed(fmt.Sprintf("%s: `resolve` marks a thread, named by `thread`: a finding's is answered with "+
			"%s.", tool, CodeResolveFindingTool)), nil
	case anchor != nil && (!saying || thread != "" || finding != ""):
		return failed(fmt.Sprintf("%s: `anchor` places a thread's first comment on a line; a reply is about its "+
			"thread, and carries none.", tool)), nil
	}
	mentions, refusal := t.deps.mentionsOf(tool, body)
	if refusal != nil {
		return *refusal, nil
	}
	cv, refusal := t.deps.conversation(ctx, turn, tool, c, args, name, number, false)
	if refusal != nil {
		return *refusal, nil
	}
	if editing != "" {
		//nolint:govet // shadow: `x, refusal := f()` declares x too; see .golangci.yml
		res, refusal := cv.send(ctx, gitlet.ConversationWrite{CommentEdit: &gitlet.CommentEdit{RepoID: cv.g.repo.ID,
			ChangeID: cv.change.ID, CommentID: editing, Body: body}})
		if refusal != nil {
			return *refusal, nil
		}
		return cv.posting(body)(cv.page(ctx, cv.answerOf(res)))
	}
	if !saying {
		//nolint:govet // shadow: `x, refusal := f()` declares x too; see .golangci.yml
		res, refusal := cv.send(ctx, gitlet.ConversationWrite{ThreadResolve: &gitlet.ThreadResolve{RepoID: cv.g.repo.ID,
			ChangeID: cv.change.ID, ThreadID: thread, Resolved: resolve}})
		if refusal != nil {
			return *refusal, nil
		}
		out := cv.answerOf(res)
		out.ThreadResolved = &resolve
		return cv.page(ctx, out)
	}
	comment := gitlet.Comment{RepoID: cv.g.repo.ID, ChangeID: cv.change.ID, ParentID: thread, FindingID: finding,
		Body: body, Mentions: mentions}
	if turn != nil && c.asker.Kind == gitlet.PrincipalAgent {
		comment.TurnID = turn.RunID
	}
	if anchor != nil {
		if comment.Anchor, refusal = cv.anchorLine(ctx, tool, *anchor); refusal != nil {
			return *refusal, nil
		}
	}
	res, refusal := cv.send(ctx, gitlet.ConversationWrite{Comment: &comment})
	if refusal != nil {
		return *refusal, nil
	}
	out := cv.answerOf(res)
	if resolving {
		cv.setThread(ctx, res, thread, resolve, &out)
	}
	return cv.posting(body)(cv.page(ctx, out))
}

// anchorLine is a comment's anchor: a line of a file of a revision (the head
// unless named) on one side of its diff, with the blob it was read in.
func (cv conversing) anchorLine(ctx context.Context, tool string, a anchorArg) (*gitlet.CommentAnchor,
	*tools.Result) {

	side, refusal := sideArg(tool, "anchor.side", a.Side)
	if refusal != nil {
		return nil, refusal
	}
	if a.Revision < 0 || a.Line < 1 || strings.TrimSpace(a.Path) == "" {
		r := failed(fmt.Sprintf("%s: `anchor` names a file's `path` and a `line` from 1, and a `revision` from 1 "+
			"where it names one.", tool))
		return nil, &r
	}
	rev, refusal := cv.revisionOf(ctx, a.Revision)
	if refusal != nil {
		return nil, refusal
	}
	at := anchorAt{path: strings.TrimSpace(a.Path), side: side}
	lines, refusal := cv.anchor(ctx, rev, []anchorAt{at})
	if refusal != nil {
		return nil, refusal
	}
	return &gitlet.CommentAnchor{Revision: rev.N, Path: at.path, Side: side, Line: a.Line, BlobOID: lines.blob[at]},
		nil
}

// setThread marks the thread resolved or open once the comment is said
// (applied or pending), as a STEP of the comment's operation decided at or past
// the comment's record. Its failure is said beside the comment, never as the
// call's: the comment WAS said, and the same call again says it once.
func (cv conversing) setThread(ctx context.Context, said gitlet.ConversationResult, thread string, resolved bool,
	out *codeConversationAnswer) {

	g := cv.g
	w := gitlet.ConversationWrite{OpID: statelog.StepOpID(cv.op(), stepTwo), Seen: said.Position,
		ThreadResolve: &gitlet.ThreadResolve{RepoID: g.repo.ID, ChangeID: cv.change.ID, ThreadID: thread,
			Resolved: resolved}}
	if _, refusal := cv.decided(ctx, w); refusal != nil {
		out.ThreadNotSet = fmt.Sprintf("The comment WAS said, as %s, but marking its thread did not finish: %s",
			said.ID, refusal.Output)
		return
	}
	out.ThreadResolved = &resolved
}

// ---- code_delete_comment ------------------------------------------------------ //

type codeDeleteComment struct{ deps CodeDeps }

var _ tools.SeatCallable = (*codeDeleteComment)(nil)

func (t *codeDeleteComment) Name() string { return CodeDeleteCommentTool }

func (t *codeDeleteComment) Description() string {
	return "Delete a comment on a change: its words are cleared, and its place in its thread and every reply stay."
}

func (t *codeDeleteComment) Parameters() map[string]any {
	return t.deps.ops.param(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"repo":    changeRepoParam(),
			"change":  changeParam(),
			"comment": map[string]any{"type": "string", "description": "The comment's id."},
		},
		"required": []string{"change", "comment"},
	})
}

func (t *codeDeleteComment) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *codeDeleteComment) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	tool := t.Name()
	c, refusal := t.deps.writeCaller(ctx, turn, tool)
	if refusal != nil {
		return *refusal, nil
	}
	name, number, refusal := changeArg(tool, args)
	if refusal != nil {
		return *refusal, nil
	}
	comment := strings.TrimSpace(argString(args, "comment"))
	if comment == "" {
		return failed(fmt.Sprintf("%s needs `comment`: the id of the comment to delete, as %s answers it.", tool,
			CodeGetChangeTool)), nil
	}
	cv, refusal := t.deps.conversation(ctx, turn, tool, c, args, name, number, false)
	if refusal != nil {
		return *refusal, nil
	}
	res, refusal := cv.send(ctx, gitlet.ConversationWrite{CommentDelete: &gitlet.CommentDelete{
		RepoID: cv.g.repo.ID, ChangeID: cv.change.ID, CommentID: comment}})
	if refusal != nil {
		return *refusal, nil
	}
	return cv.page(ctx, cv.answerOf(res))
}

// ---- code_resolve_finding ----------------------------------------------------- //

type codeResolveFinding struct{ deps CodeDeps }

var _ tools.SeatCallable = (*codeResolveFinding)(nil)

func (t *codeResolveFinding) Name() string { return CodeResolveFindingTool }

func (t *codeResolveFinding) Description() string {
	return "Answer findings of a change: resolved, wont_fix or disputed (an author's answers, which leave a " +
		"blocker standing for its raiser to judge), or dismissed (its raiser's, a maintainer's or a person's, " +
		"which clears it)."
}

func (t *codeResolveFinding) Parameters() map[string]any {
	resolutions := []string{string(gitlet.FindingResolved), string(gitlet.FindingWontFix),
		string(gitlet.FindingDisputed), string(gitlet.FindingDismissed)}
	return t.deps.ops.param(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"repo":       changeRepoParam(),
			"change":     changeParam(),
			"findings":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"resolution": map[string]any{"type": "string", "enum": resolutions},
			"note":       map[string]any{"type": "string"},
			"commit":     codeRevArg("With resolved, the commit that answers them"),
		},
		"required": []string{"change", "findings", "resolution"},
	})
}

func (t *codeResolveFinding) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *codeResolveFinding) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	tool := t.Name()
	c, refusal := t.deps.writeCaller(ctx, turn, tool)
	if refusal != nil {
		return *refusal, nil
	}
	name, number, refusal := changeArg(tool, args)
	if refusal != nil {
		return *refusal, nil
	}
	ids := argStrings(args, "findings")
	resolution := gitlet.FindingState(strings.TrimSpace(argString(args, "resolution")))
	switch {
	case len(ids) == 0:
		return failed(fmt.Sprintf("%s needs `findings`: the ids of the findings it answers.", tool)), nil
	case len(ids) > gitlet.MaxFindingsPerReview:
		return failed(fmt.Sprintf("%s: %d findings, past the %d one answer names.", tool, len(ids),
			gitlet.MaxFindingsPerReview)), nil
	case !resolution.Resolution():
		return failed(fmt.Sprintf("%s needs `resolution`: resolved, wont_fix, disputed or dismissed.", tool)), nil
	}
	rev := strings.TrimSpace(argString(args, "commit"))
	cv, refusal := t.deps.conversation(ctx, turn, tool, c, args, name, number, false)
	if refusal != nil {
		return *refusal, nil
	}
	commit := ""
	if rev != "" {
		//nolint:govet // shadow: `x, refusal := f()` declares x too; see .golangci.yml
		resolved, refusal := t.deps.resolveRevs(ctx, turn, tool, cv.g.c, cv.g.repo, rev)
		if refusal != nil {
			return *refusal, nil
		}
		commit = resolved[0].oid
	}
	answer := gitlet.FindingResolve{RepoID: cv.g.repo.ID, ChangeID: cv.change.ID}
	for _, id := range ids {
		answer.Findings = append(answer.Findings, gitlet.FindingResolution{FindingID: id, Resolution: resolution,
			Note: argString(args, "note"), Commit: commit})
	}
	res, refusal := cv.send(ctx, gitlet.ConversationWrite{FindingResolve: &answer})
	if refusal != nil {
		return *refusal, nil
	}
	return cv.page(ctx, cv.answerOf(res))
}
