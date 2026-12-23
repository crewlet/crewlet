package gitlab

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
)

// Routing a code host.
//
// A DIRECTED event (assignee added, reviewer requested, your name written)
// names its recipient in the payload: no reads, survives a lapsed credential.
//
// THREAD ACTIVITY (comment, close, merge, approval) concerns everyone taking
// part, who is NOT in the payload. It takes one REST lookup per event and
// without one degrades to the payload's assignees, costing reach only on the
// watching layer.
//
// Mentions stay TEXT-EXTRACTED: a mention is a directed ask with its own
// prompt, and GitLab adds it to the participants through a job racing the hook.

// Routing reasons, doubling as the event types the prompt dispatches on.
//
// They read as "<object>.<what happened>" because that is what the recipient
// needs to know first, and they are the third-party app's own event vocabulary
// wherever GitLab has one.
const (
	IssueAssigned  = "issue.assigned"
	IssueMention   = "issue.mention"
	IssueClosed    = "issue.close"
	MRAssigned     = "merge_request.assigned"
	MRReview       = "merge_request.review_requested"
	MRMention      = "merge_request.mention"
	NoteMention    = "note.mention"
	NoteComment    = "note.comment"
	PipelineFailed = "pipeline.failed"
)

// mrStateChange builds the reason for a merge request's own state moving.
//
// Derived rather than tabulated, because the set is GitLab's and it grows:
// an approval rule added in a later release produces "merge_request.<action>"
// with no code change here, and the prompt's default branch already reads
// any of them as thread activity.
func mrStateChange(action string) string { return "merge_request." + action }

// mrStateActions are the merge request actions that concern the whole
// thread.
//
// Everything else an update hook can carry — a label, a milestone, a draft
// flag — is bookkeeping: it changes the item without asking anyone for
// anything, and routing it produces turns triaging "somebody added a label".
var mrStateActions = map[string]bool{
	"approval": true, "approved": true,
	"unapproval": true, "unapproved": true,
	"merge": true, "close": true,
}

// Participants lists everyone taking part in an issue or merge request:
// author, assignees, reviewers, commenters, and anyone previously mentioned.
//
// A seam because it needs the API and a credential, and the routing rules
// are worth testing without either.
type Participants interface {
	// Of returns lowercased usernames. Kind is "issue" or
	// "merge_request".
	Of(ctx context.Context, projectID int, kind string, iid int) ([]string, error)
}

// ParserOptions configure a [Parser].
type ParserOptions struct {
	// Participants is the thread fan-out. Nil degrades every watching
	// event to the payload's assignees, which is what a company with no
	// integrations.gitlab.token gets.
	Participants Participants
}

// Parser turns one GitLab webhook into the notifications it implies.
type Parser struct{ participants Participants }

// NewParser builds the parser.
//
// No required options, and no error: unlike the tracker, nothing here needs
// an instance URL — GitLab puts a full, absolute url on every object it
// sends, so a link is read rather than built.
func NewParser(opts ParserOptions) *Parser {
	return &Parser{participants: opts.Participants}
}

// Source implements [notify.Parser].
func (p *Parser) Source() string { return Backend }

// target is one recipient and why; takesPart says the thread alone brought them
// here ([Parser.thread]), so what happened is told of an item they take part in,
// never of theirs ([TakesPartField]).
type target struct {
	username, reason string
	takesPart        bool
}

// fanout names a thread whose participants should hear this event.
type fanout struct {
	kind   string
	iid    int
	reason string
}

// Parse implements [notify.Parser].
func (p *Parser) Parse(ctx context.Context, w types.RawWebhook, reg *notify.Registry) ([]notify.Routed, error) {
	h, err := decode(w)
	if err != nil {
		return nil, err
	}

	var (
		targets []target
		fan     fanout
	)
	switch h.Kind {
	case "issue":
		targets, fan = routeIssue(h)
	case "merge_request":
		targets, fan = routeMergeRequest(h)
	case "note":
		targets, fan = routeNote(h)
	case "pipeline":
		targets = routePipeline(h)
	default:
		// Push, tag, wiki, deployment, release, emoji — none of them
		// names a party to notify. An emoji award is the near miss: it
		// carries the awarder as the actor and the awardable without a
		// username, so there is nobody to tell even though something
		// clearly happened.
		return nil, nil
	}
	if len(targets) == 0 && fan.reason == "" {
		return nil, nil
	}

	targets = append(targets, p.thread(ctx, h, fan)...)
	return notify.Sequence(build(h, targets, reg), notify.Sequenced{At: sequencedAt(h), Late: EventHorizon}), nil
}

// sequencedAt is GitLab's instant for a delivery that adds to a thread: a
// note's creation (a comment on an issue, a merge request, a commit or a
// snippet), to the millisecond from GitLab 19.0 and the second before it. An
// issue's, a merge request's or a pipeline's own event is no message in a
// thread, so it keeps its receipt. Not the webhook-timestamp header, which is
// when this copy was SENT. GitLab retries no delivery; a resend, within
// [EventHorizon], carries the same body.
func sequencedAt(h hook) time.Time {
	if h.Kind == "note" {
		return h.Attrs.CreatedAt.Time
	}
	return time.Time{}
}

// routeIssue handles an issue's own lifecycle.
func routeIssue(h hook) ([]target, fanout) {
	var out []target
	switch h.Attrs.Action {
	case "update":
		out = append(out, targetsOf(added(h.Changes.Assignees), IssueAssigned)...)
		out = append(out, targetsOf(freshMentions(h), IssueMention)...)

	case "open", "reopen":
		out = append(out, targetsOf(usernames(h.Assignees), IssueAssigned)...)
		out = append(out, targetsOf(freshMentions(h), IssueMention)...)
		// NO FAN-OUT ON OPEN. A fresh issue's participants are its
		// author, its assignees and its description mentions — the
		// author is the actor, and the other two are already above. A
		// lookup here would spend a request to learn what the payload
		// just said.

	case "close":
		// A person closing an issue an agent is working on has to reach
		// that agent, and the message is "stop". This is the one issue
		// event where the watching layer earns its request.
		out = append(out, targetsOf(usernames(h.Assignees), IssueClosed)...)
		return out, fanout{kind: "issue", iid: h.Attrs.IID, reason: IssueClosed}
	}
	return out, fanout{}
}

// routeMergeRequest handles a merge request's own lifecycle.
func routeMergeRequest(h hook) ([]target, fanout) {
	action := h.Attrs.Action
	var out []target
	switch {
	case action == "update":
		out = append(out, targetsOf(added(h.Changes.Reviewers), MRReview)...)
		out = append(out, targetsOf(added(h.Changes.Assignees), MRAssigned)...)
		out = append(out, targetsOf(freshMentions(h), MRMention)...)

	case mrStateActions[action]:
		// The author reports back to whoever asked for the change; the
		// reviewer's follow-up closes it out. The payload's assignees
		// are the degraded fallback and a reliable one here: in the
		// agent model the agent that opens a merge request assigns
		// itself, and the author's USERNAME is not in this hook at all —
		// only author_id.
		reason := mrStateChange(action)
		out = append(out, targetsOf(usernames(h.Assignees), reason)...)
		return out, fanout{kind: "merge_request", iid: h.Attrs.IID, reason: reason}

	case action == "open" || action == "reopen":
		out = append(out, targetsOf(usernames(h.Reviewers), MRReview)...)
		out = append(out, targetsOf(usernames(h.Assignees), MRAssigned)...)
		out = append(out, targetsOf(freshMentions(h), MRMention)...)
		if action == "reopen" {
			// Reopening wakes the THREAD, not just the named
			// parties: everyone who took part before the merge
			// request was closed has a stake in it being live again.
			return out, fanout{kind: "merge_request",
				iid: h.Attrs.IID, reason: mrStateChange("reopen")}
		}
	}
	// An unrecognised action — an auto-merge, a draft toggle a later
	// release names differently — reaches nobody rather than everybody.
	return out, fanout{}
}

// routeNote handles a comment.
func routeNote(h hook) ([]target, fanout) {
	text := h.Attrs.Note
	out := targetsOf(Mentions(text), NoteMention)

	var (
		item noteable
		kind string
	)
	switch strings.ToLower(h.Attrs.NoteableType) {
	case "mergerequest":
		item, kind = h.MergeRequest, "merge_request"
	case "issue":
		item, kind = h.Issue, "issue"
	default:
		// A comment on a snippet or a commit. The mentions above still
		// route — being named is being named — but there is no thread
		// to fan out to.
		return out, fanout{}
	}
	out = append(out, targetsOf(usernames(item.Assignees), NoteComment)...)
	return out, fanout{kind: kind, iid: item.IID, reason: NoteComment}
}

// routePipeline handles a build.
//
// FAILURES ONLY, and only the actor. A green pipeline is not news, and the
// person whose push turned it red is the one who has to fix it — which is
// why this is the one event in the integration that deliberately reaches its
// own actor. The override lives on the prompt (see [Prompt.WakesActor]), so
// the exception is stated once where the spine reads it rather than
// implemented here as a flag the guard has to be told about.
func routePipeline(h hook) []target {
	if h.Attrs.Status != "failed" || h.actor() == "" {
		return nil
	}
	return targetsOf([]string{h.actor()}, PipelineFailed)
}

// thread is the participants fan-out.
//
// PURELY ADDITIVE over the directed targets: the dedupe below keeps the
// first, higher-signal reason per person, so a mentioned participant is
// still woken as a mention. Best effort in every direction — no lookup, a
// failed lookup, an unknown project — because losing reach on the watching
// layer is a smaller harm than a delivery that raises.
func (p *Parser) thread(ctx context.Context, h hook, fan fanout) []target {
	if p.participants == nil || fan.kind == "" || fan.iid == 0 || fan.reason == "" {
		return nil
	}
	projectID := h.projectID()
	if projectID == 0 {
		log.WarnContext(ctx, "gitlab_thread_project_unknown", "kind", fan.kind, "iid", fan.iid)
		return nil
	}
	people, err := p.participants.Of(ctx, projectID, fan.kind, fan.iid)
	if err != nil {
		log.WarnContext(ctx, "gitlab_participants_unavailable", "project", projectID,
			"kind", fan.kind, "iid", fan.iid, "error", err.Error())
		return nil
	}
	out := targetsOf(people, fan.reason)
	for i := range out {
		out[i].takesPart = true
	}
	return out
}

// freshMentions are the description mentions this event newly introduces.
//
// On open and reopen every mention in the description is fresh. On UPDATE
// only the ones the edit ADDED count, which is GitLab's own semantics:
// re-saving a description does not re-notify the people it already named,
// and a parser that ignored the diff would ping every named person on every
// typo fix.
func freshMentions(h hook) []string {
	if h.Attrs.Action != "update" {
		return Mentions(h.Attrs.Description)
	}
	before := map[string]bool{}
	for _, name := range Mentions(h.Changes.Description.Previous) {
		before[name] = true
	}
	var fresh []string
	for _, name := range Mentions(h.Changes.Description.Current) {
		if !before[name] {
			fresh = append(fresh, name)
		}
	}
	return fresh
}

func targetsOf(names []string, reason string) []target {
	out := make([]target, 0, len(names))
	for _, name := range names {
		out = append(out, target{username: name, reason: reason})
	}
	return out
}

// build turns the target list into one notification per recipient.
//
// THE SINGLE CHOKE POINT where every fan-out meets the parties the engine can
// route to: non-seat contributors would each cost an undeliverable warning and
// a skip record. ONE gate, so the counter below sees every drop.
//
// FIRST REASON PER PERSON WINS and targets arrive in priority order, so a
// mentioned assignee is woken once, as a mention. The ACTOR is not filtered
// here: the spine suppresses it, knowing the exception ([Prompt.WakesActor])
// and resolving actors across identity namespaces.
//
// A NIL REGISTRY LETS EVERYTHING THROUGH, for routing-rule tests.
func build(h hook, targets []target, reg *notify.Registry) []notify.Routed {
	var (
		out     []notify.Routed
		seen    = map[string]bool{}
		dropped int
	)
	for _, t := range targets {
		if t.username == "" || seen[t.username] {
			continue
		}
		seen[t.username] = true
		if reg != nil {
			if _, ok := reg.ByExternalID(Backend, t.username); !ok {
				dropped++
				continue
			}
		}
		out = append(out, notify.Routed{
			Inbound: inbound(h, t),
			To:      notify.Recipient{ExternalIDs: []string{t.username}},
		})
	}
	if dropped > 0 {
		log.Debug("gitlab_outsiders_dropped", "count", dropped, "kind", h.Kind)
	}
	return out
}

// inbound assembles one recipient's copy.
//
// Built per recipient rather than once and shared, because the metadata
// carries the ROUTING REASON and the copies differ in it — a shared map
// would make every copy claim whichever reason was written last.
func inbound(h hook, to target) notify.Inbound {
	reason := to.reason
	meta := map[string]string{
		notify.ActorField: h.actor(),
		"actor_name":      h.User.Username,
		"event_type":      reason,
		"project":         h.Project.Path,
	}
	if id := h.projectID(); id != 0 {
		meta[ProjectIDField] = strconv.Itoa(id)
	}
	if to.takesPart {
		meta[TakesPartField] = "true"
	}
	subject, body := subjectAndBody(h)
	if body != "" {
		source, author := bodyProvenance(h)
		meta[notify.BodySourceField] = string(source)
		if author != "" {
			meta[notify.BodyAuthorField] = author
		}
	}
	if key, value := itemRef(h); key != "" {
		meta[key] = value
	}
	if h.Attrs.URL != "" {
		meta["url"] = h.Attrs.URL
	}
	in := notify.Inbound{
		Source: Backend, EventType: reason,
		Sender: h.User.Username, Subject: subject, Body: body, Metadata: meta,
		Happened: happenedTo(h, reason, subject, meta),
	}
	if h.Kind == "note" {
		// A NOTE JUST MADE, as [bodyProvenance] names an author for that
		// alone: an edit is whoever edited it.
		on, unplaced := h.Attrs.place()
		if in.Comment = notify.Commented(meta, body, on); in.Comment != nil {
			in.Comment.Unplaced = unplaced
		}
	}
	return in
}

// happenedTo states what an event that is no note did, for the recipient routed
// by reason ([did]), and nothing for one the prompt has no sentence for.
func happenedTo(h hook, reason, subject string, meta map[string]string) *types.NotificationEvent {
	item, title, commit := "Item", "Title", ""
	if reason == PipelineFailed {
		item, title, commit = "Merge request", "Pipeline", h.Attrs.SHA
	}
	return notify.HappeningAt(commit, happened(meta),
		types.NotificationFact{Label: item, Value: ItemRef(meta)},
		types.NotificationFact{Label: "Link", Value: meta["url"]},
		types.NotificationFact{Label: title, Value: subject})
}

// subjectAndBody is what the event is about, in the shape each kind carries.
func subjectAndBody(h hook) (string, string) {
	switch h.Kind {
	case "note":
		// The NOTE is the body and the noteable's title is the subject:
		// a comment's own "title" does not exist, and rendering the
		// issue's description here would bury what was just said.
		if item := noteableOf(h); item.Title != "" {
			return item.Title, h.Attrs.Note
		}
		return "Comment", h.Attrs.Note
	case "pipeline":
		return "Pipeline " + h.Attrs.Status, ""
	default:
		return h.Attrs.Title, h.Attrs.Description
	}
}

// bodyProvenance is what [subjectAndBody]'s body is and, where the payload says
// one person wrote every word of it, who.
//
// A NOTE IS A REMARK ON THE ITEM and an issue's or merge request's own text is
// its DESCRIPTION — the tracker's own two surfaces, since the engine charges
// both kinds of item to one work item. ITS AUTHOR ONLY WHERE THE TEXT IS FRESH:
// a note just created is its writer's (a release too old to say `action` sends
// a note hook only on a create), and an item's description is its opener's on
// the hook that opened it; an update is whoever made it, and a description on
// any later hook is the opener's first version and every edit since. A body
// nobody is named for is fenced as nobody's.
func bodyProvenance(h hook) (provenance.Source, string) {
	switch h.Kind {
	case "note":
		if action := strings.ToLower(h.Attrs.Action); action == "" || action == "create" {
			return provenance.SourceWorkComment, h.actor()
		}
		return provenance.SourceWorkComment, ""
	case "issue", "merge_request":
		if strings.ToLower(h.Attrs.Action) == "open" {
			return provenance.SourceWorkDescription, h.actor()
		}
	}
	return provenance.SourceWorkDescription, ""
}

// itemRef is the issue or merge request this event names, as a metadata key
// and value.
//
// The IID, never the global id: it is what a person sees, what the API takes
// on a project-scoped path, and what the conversation key is built from.
func itemRef(h hook) (string, string) {
	switch h.Kind {
	case "issue":
		return refOf("issue_iid", h.Attrs.IID)
	case "merge_request":
		return refOf("mr_iid", h.Attrs.IID)
	case "note":
		switch strings.ToLower(h.Attrs.NoteableType) {
		case "mergerequest":
			return refOf("mr_iid", h.MergeRequest.IID)
		case "issue":
			return refOf("issue_iid", h.Issue.IID)
		}
	case "pipeline":
		// A pipeline for a merge request names it; one for a branch
		// push names nothing, and that is the honest answer — there is
		// no item to go and read.
		return refOf("mr_iid", h.MergeRequest.IID)
	}
	return "", ""
}

func refOf(key string, iid int) (string, string) {
	if iid == 0 {
		return "", ""
	}
	return key, strconv.Itoa(iid)
}

func noteableOf(h hook) noteable {
	if strings.EqualFold(h.Attrs.NoteableType, "mergerequest") {
		return h.MergeRequest
	}
	return h.Issue
}
