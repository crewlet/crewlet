// Package assistantapi is the Dashboard Assistant's HTTP surface: a person's
// conversations, the turns they ask in them, each turn's live stream, Stop,
// the export of a table a turn showed, and the files a conversation keeps
// (ADR-0050, ADR-0051, ADR-0053).
//
// # A PERSON'S, ON A GRANT THEY CARRY
//
// Every route is mounted through the authority table with one of the
// assistant's five verbs: the conversation routes with `assistant.converse`
// or `assistant.conversation.read`, and the decision routes ([Decisions])
// with `assistant.approve` (a page's claim and report too),
// `assistant.decline` or `assistant.conversation.audit_read`. All five are
// human-only, need a person present and are never the assistant's own, so a
// machine token (a service account's too), an agent seat and a request riding
// an assistant grant are refused before a handler runs. The compliance read's
// class is admin's, with a recent proof, and its handlers ask nothing more of
// the reader. The other four are everybody's, so a Tier A token, presented or
// through its session, reaches their handlers. On the conversation routes,
// what a person is beyond that is asked of the one predicate the guard derives
// a grant by (iam.SignedInPerson, through internal/assistant), answered `403
// assistant_not_available` naming the reason `/viewer` gives, but for a kept
// file's download, which asks nothing more: it opens only the caller's own
// file, and answers anybody else `404 not_found`. Approving, declining and a
// page's claim and report ask no such rule, since only a person who converses
// holds a proposal: the approver's own check
// (internal/assistant/proposal/approval) answers a Tier A token acting as
// itself, which is no person, `403 assistant_not_available` (`not_a_person`),
// and one bound to a seat, a person to it holding no proposal of its own,
// `404 not_found`.
//
// # SOMEBODY ELSE'S CONVERSATION DOES NOT EXIST
//
// Ownership is not a class: every read and write is keyed on the caller, and a
// conversation, a turn or a card that is somebody else's is `404 not_found`,
// exactly as one that never existed (ADR-0053). No route takes an owner.
//
// # THE TURN'S GRANT IS DERIVED FROM THE REQUEST THAT ASKED IT
//
// Asking a question derives a READ grant from that very request
// (auth.Delegations), which the turn's every tool call carries through the
// API's own handler. The assistant holds the grant's handle and never its
// token, and the grant dies with the turn, its session, or twenty minutes
// (exec.ReadLifetime, the longest a turn may run), whichever is first.
//
// # A FILE IS TYPED BY ITS BYTES
//
// An upload is the raw body, its declared type never what it is kept as: the
// bytes are sniffed against the attachable image types, so HTML named `.png`
// is `415 assistant_file_refused`, and the body is bounded at
// wire.FileMaxBytes, refused by its declared length before it is read whole.
// Every download is an attachment of the sniffed type with `nosniff`,
// `Content-Security-Policy: sandbox` and `private, no-store`, so a kept file is
// never rendered as a page of this origin. An administrator's compliance
// download is recorded and audited exactly as the transcript's compliance read
// is.
//
// # A CONDITION OF THE NODE IS TOLD AS ONE
//
// A condition ([operator.AnswerCondition]) is `503 unavailable` in a person's
// words, and anything no condition claims is `500 internal_error`. A write
// whose outcome is unknown answers `outcome: unknown` with its key; a read
// whose own write nobody can confirm is `503 unavailable` under a wait, since
// asking again settles it. `assistant_unavailable` is the assistant's own
// reasons and carries no Retry-After. A transcript read re-checks its cards
// against the apps the reader holds now.
//
// # THE STREAM
//
// `GET .../stream` is a server-sent event stream read over fetch, in the
// protocol's one encoding (internal/assistant/wire): a frame per event, a
// keepalive comment every fifteen seconds, and resumption by Last-Event-ID.
// A client that falls 512 frames behind is disconnected rather than dropped
// from, and resumes. It ends with the session it was opened in ([Hold]).
package assistantapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/proposal/approval"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
)

// Service is the orchestrator as this surface calls it: *assistant.Service.
type Service interface {
	Eligible(p iam.Principal) (bool, wire.ViewerReason)
	ModelNotice(ctx context.Context, p iam.Principal) *wire.ModelNotice
	ReadsImages() bool
	AssignedModel() *wire.ViewerModel
	Expect()
	Conversations(ctx context.Context, p iam.Principal, cursor string, limit int, q string) (wire.ConversationList, error)
	Rename(ctx context.Context, p iam.Principal, id uuid.UUID, title, key string) (wire.ConversationSummary, error)
	Create(ctx context.Context, p iam.Principal, key string) (wire.ConversationSummary, error)
	Transcript(ctx context.Context, p iam.Principal, id uuid.UUID) (wire.Transcript, error)
	Clear(ctx context.Context, p iam.Principal, id uuid.UUID, key string) (wire.PurgeAnswer, error)
	Start(ctx context.Context, ts assistant.TurnStart) (wire.TurnAccepted, error)
	Stop(ctx context.Context, owner, turn uuid.UUID, key string) (wire.StopAnswer, error)
	Stream(ctx context.Context, owner, conversation, turn uuid.UUID, after uint64, w assistant.FrameWriter) error
	Table(ctx context.Context, p iam.Principal, card uuid.UUID) (wire.TableCard, error)
	PlanCardOf(ctx context.Context, p iam.Principal, card uuid.UUID) (assistantdomain.Card, error)
	Plan(ctx context.Context, p iam.Principal, card assistantdomain.Card, read exec.Grant,
		move assistant.PlanMove, step string, mode wire.PlanMode, key string) (wire.PlanCard, error)
	ChooseMode(ctx context.Context, p iam.Principal, card assistantdomain.Card, read exec.Grant,
		mode wire.PlanMode, seen int, key string) (wire.PlanCard, error)
	ClaimStep(ctx context.Context, p iam.Principal, card assistantdomain.Card, read exec.Grant,
		move assistant.PlanMove, step string, c wire.PlanClaim, key string) (wire.PlanCard, error)
}

var _ Service = (*assistant.Service)(nil)

// Tables writes a table card's stored snapshot as a file a person downloads,
// one format per method (internal/tabular, through one formula rule).
type Tables interface {
	CSV(w io.Writer, t wire.TableCard) error
	XLSX(w io.Writer, t wire.TableCard) error
}

// Options configure the surface. Every field but Now is REQUIRED.
type Options struct {
	Service Service
	// Grants derives a turn's read grant from the request that asked it,
	// the approval path's own ([Grants] over the node's delegations).
	Grants approval.Grants
	// Tables writes a table card's export.
	Tables Tables
	// Chart is the running company's lead relations, for the authority
	// table's guard.
	Chart authz.Chart
	// Decisions are the approval routes (approve, decline, a page action's
	// report, the compliance read), mounted beside the conversation routes
	// on the same authority table. Nil mounts none: a node with no approval
	// path, whose turns are offered no write.
	Decisions *Decisions
	// Files keeps a conversation's files ([assistant.Files]): the upload
	// and download routes are mounted over it. Nil mounts neither: a node
	// with no object store keeps no file.
	Files assistant.Files
	// Clock is the fleet's time a caller's step-up proof is judged on
	// (ADR-0203): the engine's FleetTime().
	Clock fleettime.Clock
	Now   func() time.Time
}

// Surface is the assistant's routes.
type Surface struct {
	svc       Service
	grants    approval.Grants
	tables    Tables
	chart     authz.Chart
	guard     authz.Guard
	decisions *Decisions
	files     assistant.Files
	now       func() time.Time
	clock     fleettime.Clock
	log       *slog.Logger
}

// New builds the surface, refusing a missing dependency by name.
func New(opts Options) (*Surface, error) {
	switch {
	case opts.Service == nil:
		return nil, errors.New("assistantapi: Options.Service is required")
	case opts.Grants == nil:
		return nil, errors.New("assistantapi: Options.Grants is required: a turn's every " +
			"call carries a grant derived from the request that asked it")
	case opts.Tables == nil:
		return nil, errors.New("assistantapi: Options.Tables is required")
	case opts.Chart == nil:
		return nil, errors.New("assistantapi: Options.Chart is required")
	case opts.Clock.IsZero():
		return nil, errors.New("assistantapi: Options.Clock is required: a step-up proof is " +
			"judged on the fleet's time; pass the engine's FleetTime()")
	}
	now := opts.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Surface{svc: opts.Service, grants: opts.Grants,
		tables: opts.Tables, chart: opts.Chart, guard: authz.ContextGuard(opts.Chart, opts.Clock),
		decisions: opts.Decisions, files: opts.Files,
		now: now, clock: opts.Clock, log: logging.Get("assistantapi")}, nil
}

// Hold is r's context, which ends too once the session that let r in has, and what
// lets go of it (stream.Service.While): a stream follows a turn for as long as it runs.
type Hold func(r *http.Request) (ctx context.Context, release func())

// Routes mounts every route through the authority table with its verb, a stream held
// to its session by hold. A route mounted without a verb fails the boot.
func (s *Surface) Routes(mux authz.Mux, hold Hold) error {
	router := authz.NewRouter(mux, s.guard, s.clock)
	var failures []error
	mount := func(pattern string, a authz.Action, h http.HandlerFunc) {
		if err := router.Handle(pattern, authz.Policy{Action: a}, h); err != nil {
			failures = append(failures, err)
		}
	}
	read, converse := authz.ActionAssistantConversationRead, authz.ActionAssistantConverse
	mount("POST /assistant/opened", converse, s.opened)
	mount("GET /assistant/conversations", read, s.list)
	mount("POST /assistant/conversations", converse, s.create)
	mount("GET /assistant/conversations/{id}", read, s.transcript)
	mount("DELETE /assistant/conversations/{id}", converse, s.clear)
	mount("PATCH /assistant/conversations/{id}", converse, s.rename)
	mount("POST /assistant/conversations/{id}/turns", converse, s.ask)
	mount("GET /assistant/conversations/{id}/stream", read, func(w http.ResponseWriter, r *http.Request) {
		s.stream(w, r, hold)
	})
	mount("POST /assistant/turns/{id}/stop", converse, s.stop)
	mount("GET /assistant/cards/{id}/export.csv", read, s.exportCSV)
	mount("GET /assistant/cards/{id}/export.xlsx", read, s.exportXLSX)
	mount("GET /assistant/cards/{id}/plan", read, s.planRead)
	mount("POST /assistant/cards/{id}/plan/{move}", converse, s.planMove)
	if s.files != nil {
		mount(UploadPattern, converse, s.upload)
		mount(DownloadPattern, read, s.download)
	}
	if s.decisions != nil {
		if err := s.decisions.Mount(router); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// Viewer is the `assistant` member of `/viewer`: whether the Ask pill is lit
// for p, its model, whether p may assign it one, and the first reason it is
// not lit, in the order the reasons are checked: no model is assigned, the
// model is one no helper can run on, p is not a person in their own browser,
// the authority table refuses them the verb, or the model is known unusable
// now. The last is read from what the node already holds and never by calling
// a model, and only for a person the assistant would answer: anybody else
// learns nothing of its model's state.
func (s *Surface) Viewer(ctx context.Context, p iam.Principal) wire.ViewerAssistant {
	out := wire.ViewerAssistant{Model: s.svc.AssignedModel(), CanAssign: s.holds(ctx, p,
		authz.ActionConfigWrite)}
	if ok, reason := s.svc.Eligible(p); !ok {
		out.Reason = reason
		return out
	}
	if !s.allowed(ctx, p, authz.ActionAssistantConverse) {
		out.Reason = wire.ViewerNoPermission
		return out
	}
	if notice := s.svc.ModelNotice(ctx, p); notice != nil {
		out.Reason, out.Notice = wire.ViewerModelNotReady, notice
		return out
	}
	out.Available, out.ReadsImages = true, s.svc.ReadsImages()
	return out
}

// allowed is whether the authority table grants p the act now; a table that
// cannot decide grants nothing.
func (s *Surface) allowed(ctx context.Context, p iam.Principal, act authz.Action) bool {
	d := authz.Decide(ctx, p, act, authz.Object{}, s.chart, s.clock)
	return d.Allowed && d.Err == nil
}

// holds is whether p holds the act, perhaps after confirming who they are: a
// step-up is the one refusal a person clears on the way, as the write asks.
func (s *Surface) holds(ctx context.Context, p iam.Principal, act authz.Action) bool {
	d := authz.Decide(ctx, p, act, authz.Object{}, s.chart, s.clock)
	return d.Err == nil && (d.Allowed || d.Reason == authz.ReasonStepUp)
}

// maxBody bounds a request body: a question (4000 characters, at most
// 16 KiB) beside a page context (8 KiB), with room for the JSON around them.
const maxBody = 64 << 10

// decode reads a body into v within [maxBody] and refuses a protocol version
// this node does not speak.
func decode(w http.ResponseWriter, r *http.Request, v any, version func() int) bool {
	return readBodyWithin(w, r, v, maxBody) && speaks(w, version())
}

// eligible answers a caller the assistant is not available to, and reports
// whether the handler goes on.
func (s *Surface) eligible(w http.ResponseWriter, r *http.Request, p iam.Principal) bool {
	if ok, reason := s.svc.Eligible(p); !ok {
		s.fail(w, r, &assistant.NotAvailable{Reason: reason, Detail: iam.SignedInPerson(p)})
		return false
	}
	return true
}
