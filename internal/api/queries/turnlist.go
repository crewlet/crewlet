// The list of turns — the one view of a working company that did not exist.

package queries

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/store"
)

// turns lists one row per unit of agent work, newest first.
//
// A TURN IS THE UNIT OF WORK THIS ENGINE DOES (a wake, a decision, some tool
// rounds, a reply) and everything else is a projection of one. This is the
// LIST of them, so no client folds the raw event feed, where a turn straddling
// two pages appears twice.
//
// THE CURSOR IS ON THE TURN, not on an event: a keyset on any one event pages
// a turn twice. It is OPAQUE ([turnCursor]).
//
// ONE SEAT'S TURNS ARE ITS TRAIL, and every seat's are the company's — see
// [Sources.trailOf], which decides both before anything is read.
func (s Sources) turns(ctx context.Context, p Params) (any, error) {
	q := store.TurnQuery{
		SinceDays: p.Int("days", 0),
		Model:     strings.TrimSpace(p.String("model")),
		// EVERY ATTEMPT AT ONE TRIGGER. A turn id names one run now, so
		// a redelivered trigger is several rows here — and this is how a
		// reader asks for the others. See ADR-0017.
		WorkKey: strings.TrimSpace(p.String("work_key")),
		// THE TURNS THAT CALLED AN MCP SERVER'S TOOLS, or one of them, off
		// the tally each turn's ending states ([store.TurnQuery.Server]).
		Server: strings.TrimSpace(p.String("server")),
		Tool:   strings.TrimSpace(p.String("tool")),
		Limit:  p.Int("limit", 0),
	}
	if q.Tool != "" && q.Server == "" {
		// A TOOL IS ONE SERVER'S: two servers can offer one name, and a
		// filter that matched either would list turns the caller did not
		// ask about.
		return nil, fmt.Errorf("%w: tool=%s names no server; name the server it is "+
			"one of with server=", ErrBadParams, q.Tool)
	}
	// FAILED IS THREE-VALUED, and the third value is the default: nil is
	// every turn, true is the ones that carried a failure, false is the
	// ones that did not. Folding the absent case into `false` would make
	// an unparameterised list hide every failing turn — which is the one
	// an operator opens this screen for.
	if raw := strings.TrimSpace(p.String("failed")); raw != "" {
		switch raw {
		case "true":
			yes := true
			q.Failed = &yes
		case "false":
			no := false
			q.Failed = &no
		default:
			return nil, badParams("failed", raw, []string{"true", "false"})
		}
	}
	// THE ORDER, a closed set the store owns: newest first, or the most
	// tokens first — the spend screen's "which turns cost the most", which
	// the daily usage rows cannot answer because they hold no turn.
	if raw := strings.TrimSpace(p.String("sort")); raw != "" {
		q.Sort = store.TurnSort(raw)
		if !q.Sort.Valid() {
			return nil, badParams("sort", raw, names(store.TurnSorts))
		}
	}
	// ONE SEAT'S TURNS, by its HANDLE and nothing else, resolved through
	// the chart to the agent id every row of its turns carries. The list
	// took a role name and a raw agent id instead, so the sidebar's seat
	// rows — which link here with `seat=<handle>` — landed on every seat's
	// turns, and a role name could not tell apart two unit seats stamped
	// from one template. See [Sources.seatAgentID].
	agentID, principal, err := s.trailOf(ctx, "turns", p)
	if err != nil {
		return nil, err
	}
	q.AgentID = agentID
	// THE TURNS ON ONE WORK ITEM, by its identity across trackers — see
	// workItemParam for why a malformed one is refused rather than matched.
	item, err := workItemParam(p)
	if err != nil {
		return nil, err
	}
	// AND ONLY FOR WHOEVER THE TRACKER SHOWS A TASK TO. [turnsFor] withholds
	// the item each turn was charged to from anybody else, and a filter by
	// that item would hand it straight back: which of an agent's turns were
	// on ENG-42 is the tracker's fact, asked of the trail. Refused naming the
	// tracker rather than dropped, because the unfiltered page answers a
	// different question from the one that was asked.
	if item != "" && !authz.Shows(principal, authz.KindTask) {
		return nil, NewRefusal("turns on a work item", authz.Decision{
			Reason: authz.ReasonNoGrant, Grants: []iam.Grant{authz.AppFor(authz.KindTask)}})
	}
	q.WorkItem = item
	// THE TURNS ONE OBJECT STARTED, by its identity `<kind>:<id>`: "which
	// turn did this message start". Refused for an object of an app the
	// reader does not hold, for the work item's reason above: which turn a
	// message started is the chat's fact as much as the trail's.
	origin, err := originParam(p)
	if err != nil {
		return nil, err
	}
	if kind := originObject(origin); origin != "" && !authz.Shows(principal, kind) {
		return nil, NewRefusal("turns an object started", authz.Decision{
			Reason: authz.ReasonNoGrant, Grants: []iam.Grant{authz.AppFor(kind)}})
	}
	q.Origin = origin
	// THE WINDOW AS TWO INSTANTS ON THE TURN'S START, or as whole days back
	// from now — never both, since one would silently lose. `days` alone
	// cannot name a window in the past: a bar picked three days ago was
	// answered with the last day's turns, every one outside it.
	since, err := instantParam(p, "since")
	if err != nil {
		return nil, err
	}
	until, err := instantParam(p, "until")
	if err != nil {
		return nil, err
	}
	if p.Has("days") && (!since.IsZero() || !until.IsZero()) {
		return nil, fmt.Errorf("%w: name the window by days or by since and until, "+
			"not both", ErrBadParams)
	}
	if !since.IsZero() && !until.IsZero() && !since.Before(until) {
		return nil, fmt.Errorf("%w: since=%s is not before until=%s. The window "+
			"starts at since and ends before until", ErrBadParams,
			since.Format(time.RFC3339), until.Format(time.RFC3339))
	}
	q.Since, q.Until = since, until
	before, err := turnCursorParam(p)
	if err != nil {
		return nil, err
	}
	q.Before = before
	if q.Sort == store.TurnSortTokens && before != nil {
		// A RANKING HAS NO POSITION TO RESUME FROM, and paging one by
		// start time would mix two orders on one screen.
		return nil, fmt.Errorf("%w: sort=%s is a ranking and takes no before=; "+
			"narrow the window with days= instead", ErrBadParams, q.Sort)
	}

	// UNPINNED: the fleet reads its fleet time once and hands that pair to
	// every node ([eventfan.Fleet.Turns]), so no node cuts its own window.
	page, coverage, err := s.Events.Turns(ctx, q)
	if err != nil {
		return nil, err
	}
	words := s.emailWords()
	out := words.noted(map[string]any{"turns": words.turns(ctx, turnsFor(page.Turns, principal)), "next": nil,
		"coverage": coverage})
	if page.Next != nil {
		// THE CURSOR THE CALLER RESUMES FROM, echoed rather than left for
		// a client to assemble — the same rule the event list follows,
		// because a client that built it from the last row's fields would
		// be reimplementing the one thing that must not drift. It is the
		// FLEET's, and so it can be present on an empty page: when a
		// node holding more than its page stopped before any turn above
		// it could be shown, the cursor is where that node stopped rather
		// than the end.
		out["next"] = encodeTurnCursor(*page.Next)
	}
	return out, nil
}

// listedSeat is the seat a TRAIL LISTING (`turns`, `phases`, `meets`) is
// narrowed to by `seat=`, by its handle, decided before anything is read; and
// the principal the answer is shown to.
//
// ONE SEAT'S TURNS, PHASES AND MEETS ARE ITS TRAIL, read by whoever reads that
// seat's trail ([authz.ActionSeatTrailRead]: an admin, or the seat's lead).
// EVERY SEAT'S AT ONCE is the company-wide trail ([Sources.companyTrail]),
// which no lead's relation reaches: a listing naming no seat is every seat.
func (s Sources) listedSeat(ctx context.Context, what string, p Params) (string, iam.Principal, error) {
	handle := strings.TrimSpace(p.String("seat"))
	if handle == "" {
		principal, company, err := s.companyTrail(ctx, what)
		if err == nil && !company.Allowed {
			err = NewRefusal(what, company)
		}
		return "", principal, err
	}
	principal, how := iam.From(ctx)
	if how == iam.Unknown {
		return "", principal, unresolved(ctx, what)
	}
	return handle, principal, s.mayRead(ctx, principal, authz.ActionSeatTrailRead, handle)
}

// trailOf is [Sources.listedSeat] for a listing whose rows are filed under the
// seat's agent id.
//
// DECIDED BEFORE THE HANDLE IS RESOLVED, so a seat the caller may not read is
// refused in the same words whether or not it is an agent's.
func (s Sources) trailOf(ctx context.Context, what string, p Params) (string, iam.Principal, error) {
	handle, principal, err := s.listedSeat(ctx, what, p)
	if err != nil || handle == "" {
		return "", principal, err
	}
	agentID, err := s.seatAgentID(handle)
	return agentID, principal, err
}

// turnsFor is a page of turns as p is shown it: each turn's work item — the
// task it was charged to — only where [authz.Shows] shows p a task (ADR-0033).
// A lead reads their agents' trail whether or not they use Worklet, and
// their agents' turns are not a way into it. A COPY wherever it changes
// anything.
func turnsFor(turns []store.Turn, p iam.Principal) []store.Turn {
	if turns == nil {
		return turns
	}
	tasks := authz.Shows(p, authz.KindTask)
	out := make([]store.Turn, len(turns))
	for i, turn := range turns {
		if !tasks {
			turn.WorkItem = nil
		}
		// WHAT STARTED IT, withheld by the same rule from whoever its
		// object's app does not show: a work item's key is the tracker's,
		// which chat message woke a seat is the chat's, and which change
		// woke it is Gitlet's.
		if turn.Origin != nil && !authz.Shows(p, originObject(store.OriginRef(
			turn.Origin.Kind, turn.Origin.ID))) {
			turn.Origin = nil
		}
		out[i] = turn
	}
	return out
}

// originParam reads `origin=<kind>:<id>`, refusing one that names no object
// rather than matching nothing.
func originParam(p Params) (string, error) {
	raw := strings.TrimSpace(p.String("origin"))
	if raw == "" {
		return "", nil
	}
	kind, id, _ := strings.Cut(raw, ":")
	if store.OriginRef(kind, id) == "" {
		return "", fmt.Errorf("%w: origin=%q names no object. Send `<kind>:<id>`, "+
			"for example `chat_message:<message id>` or `work_item:<key>`",
			ErrBadParams, raw)
	}
	return raw, nil
}

// originObject is the kind of row an origin names, as the authority table
// decides who is shown it: a work item is the tracker's task, a chat message
// is a message, a change on Gitlet is Gitlet's change (ADR-0110: which change
// woke a seat names it, and its repository, to whoever reads the turn), and a
// schedule or a meet's call is the trail's own. So is an email's, whose id
// tells nothing and opens it to nobody who may not read it anyway.
func originObject(origin string) authz.ObjectKind {
	kind, _, _ := strings.Cut(origin, ":")
	switch kind {
	case types.OriginWorkItem:
		return authz.KindTask
	case types.OriginChatMessage:
		return authz.KindMessage
	case types.OriginCodeChange:
		return authz.KindChange
	}
	return ""
}

// A PAGE OF TURNS RESUMES FROM AN OPAQUE CURSOR: `before` takes exactly the
// `next` token a page answered.
//
// OPAQUE, unlike the event list's `before_time`/`before_id`, because the
// position is not a row's own fields: a page resumes from where its last turn
// is LISTED (the earliest start at which any node's page lists it, not
// necessarily its `started_at`) and from that turn's id, without which two
// turns a microsecond either side of the cut were one position. The cursor
// can also stand on an empty page, which is no row. Its content is the
// listing instant and the turn id in URL-safe base64; a token this endpoint
// did not hand out is refused as `bad_params`.
func encodeTurnCursor(c store.TurnCursor) string {
	return base64.RawURLEncoding.EncodeToString(
		[]byte(c.Start.UTC().Format(time.RFC3339Nano) + " " + c.TurnID))
}

// turnCursorParam reads `before`, or nil when it is absent.
func turnCursorParam(p Params) (*store.TurnCursor, error) {
	raw := strings.TrimSpace(p.String("before"))
	if raw == "" {
		return nil, nil
	}
	refused := badParams("before", raw, []string{"the `next` a page of turns answered"})
	body, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, refused
	}
	stamp, id, found := strings.Cut(string(body), " ")
	if !found || id == "" {
		return nil, refused
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return nil, refused
	}
	return &store.TurnCursor{Start: at.UTC(), TurnID: id}, nil
}
