package operator

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	crewletmcp "github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/tracing"
)

// The runtime audit: one persisted event per call a person makes through a
// running node that may have changed something. See [types.OperatorActed] for
// why it exists beside the history every tracker and page write already keeps.

// AuditPublisher is where an audit record goes: the node's own queue, whose
// publish listener writes the event store row on this node.
//
// Declared here, by the consumer, and exported because the API's backup route
// and the human write surface's tool-less verbs publish through [Audit] too —
// one construction of the envelope rather than several that could disagree
// about its source.
type AuditPublisher interface {
	Publish(ctx context.Context, topic string, ev *events.Event) error
}

// Publish publishes one runtime audit record, with the envelope's source set
// to [types.OperatorSource], and answers whether it was published: for a
// caller that must not go on without its record, as a gesture recorded before
// it begins.
//
// It outlives the request: WithoutCancel, because the record must be written
// EXACTLY when the caller has gone (a closed tab's call may still have
// landed), bounded by [AuditPublishBudget].
func Publish(ctx context.Context, pub AuditPublisher, data events.Payload) error {
	return PublishOnce(ctx, pub, data, Once{})
}

// Once is the identity a record of one fact is published under, which its
// caller derives from that fact: the event log keys a row on both, so the
// record published again, by a request asked again after its answer was lost
// or by another node, is the one row. The zero Once mints a record of its own.
type Once struct {
	ID uuid.UUID
	At time.Time
}

// PublishOnce is [Publish] under once.
func PublishOnce(ctx context.Context, pub AuditPublisher, data events.Payload, once Once) error {
	_, err := publish(ctx, pub, data, once)
	return err
}

// Audit is [Publish] for a call that has already happened, its failure
// logged.
//
// # A failure is logged, never answered
//
// The call has already happened: failing its answer would tell the caller a
// write that landed did not.
func Audit(ctx context.Context, pub AuditPublisher, data events.Payload) {
	if ev, err := publish(ctx, pub, data, Once{}); err != nil {
		log.ErrorContext(context.WithoutCancel(ctx), "operator_audit_not_published",
			"type", ev.Type, "actor", ev.Actor(), "error", err,
			"detail", "the call was made and its answer sent; only its "+
				"runtime audit record is missing from this node's event log")
	}
}

// AuditPublishBudget bounds publishing one runtime audit record, the event
// store's write its listener makes included, on a fresh context since the
// call's own may be spent: a few round trips to the broker, as a device
// sign-in's last write takes. One bound for every audit, a person's call's
// and the engine's own (an auto-acceptance, a seat's repository config
// trust) alike, rather than whatever the transport waits where a caller
// sets none (JetStream's request term).
const AuditPublishBudget = 10 * time.Second

// publish is [PublishOnce], answering the record it built: the one
// construction of a runtime audit record's envelope.
func publish(ctx context.Context, pub AuditPublisher, data events.Payload, once Once) (*events.Event, error) {
	ev := events.NewFrom(data, tracing.TraceOf(ctx))
	ev.Source = types.OperatorSource
	if once.ID != uuid.Nil {
		ev.ID, ev.Timestamp = once.ID, once.At.UTC()
	}
	publishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), AuditPublishBudget)
	defer cancel()
	return ev, pub.Publish(publishCtx, topics.Event(ev.Type), ev)
}

// Acted is one call's runtime audit record, built from the request's
// principal: who made it, through which credential, on which transport, the
// verb, the operation and what became of it.
//
// THE PRINCIPAL IS THE ONE THE REQUEST CARRIES, written down by
// [auth.AttributionOf] — [iam.ActorFor]'s three halves — so the audit row and
// every history row the call wrote name the same author, kind and credential.
//
// EXPORTED for the human write surface's tool-less verbs — a purge, a rename,
// a take-down — which make their writes without a tool and record the call
// through this same constructor rather than a copy of it.
func Acted(ctx context.Context, transport, verb, requestID string,
	outcome types.AuditOutcome, position, refusal string) types.OperatorActed {

	by := auth.AttributionOf(ctx)
	return types.NewOperatorActed(types.OperatorActed{
		ActorName: by.Name, ActorKind: string(by.Kind), OperatorID: by.OperatorID,
		Transport: transport, Tool: verb, RequestID: requestID,
		Outcome: outcome, Position: position, Refusal: refusal,
		Assistant: assistantRef(ctx),
	})
}

// assistantRef is the Dashboard Assistant's part in a call: what carried it
// when it came through an assistant grant, and nil for every other call. Read
// off the grant the request guard admitted, never off anything the call says,
// so a record can name a conversation only when a grant derived for that
// conversation carried the call.
func assistantRef(ctx context.Context) *types.AssistantRef {
	claims, ok := auth.AssistOf(ctx)
	if !ok {
		return nil
	}
	ref := &types.AssistantRef{
		ConversationID: claims.Conversation.String(), TurnID: claims.Turn.String(),
		GrantID: claims.Grant.String(), Session: claims.Credential,
	}
	if claims.Proposal != uuid.Nil {
		ref.ProposalID = claims.Proposal.String()
	}
	return ref
}

// AuditGesture publishes the runtime audit record of one call a surface made
// WITHOUT a tool — the human write surface's purge, rename, trash, restore,
// comment take-down and remark edit — read exactly as [Server.Dispatch] reads
// a tool's: a writer error through [ClassifyWrite], so it is `unknown` where
// the write may have landed, `refused` with its class where the domain or the
// authority table said no, and `failed` where the node broke — a fault, or
// nothing classified it; and the writer's own outcome and position where it
// answered.
func AuditGesture(ctx context.Context, pub AuditPublisher, transport, verb,
	key string, outcome statelog.Outcome, position statelog.Position, err error) {

	if err != nil {
		result := tools.Result{Failed: true, Cause: ClassifyWrite(err)}
		got, _, refusal := auditOutcome(verb, result, nil)
		Audit(ctx, pub, Acted(ctx, transport, verb, key, got, "", refusal))
		return
	}
	got := types.AuditOutcome(outcome)
	if outcome == "" {
		// A WRITE THAT CHANGED NOTHING APPENDED NOTHING, and is applied:
		// the state asked for already holds.
		got = types.AuditApplied
	}
	if !got.Valid() {
		got = types.AuditUnknown
	}
	at := ""
	if !position.IsZero() {
		at = position.String()
	}
	Audit(ctx, pub, Acted(ctx, transport, verb, key, got, at, ""))
}

// AuditRefusal publishes the runtime audit record of a call a surface refused
// on an authority decision it took ITSELF, before any writer or tool ran: a
// decision this node could not take is `refused` as `unavailable`, and every
// other is `refused` as `forbidden` — the classes a tool's own gate states for
// the same two answers.
func AuditRefusal(ctx context.Context, pub AuditPublisher, transport, verb,
	key string, undecided bool) {

	class := crewletmcp.RefusalForbidden
	if undecided {
		class = crewletmcp.RefusalUnavailable
	}
	Audit(ctx, pub, Acted(ctx, transport, verb, key, types.AuditRefused, "",
		string(class)))
}

// auditCall publishes one dispatched call's record.
//
// A PROVEN READ IS NOT AUDITED, and the dispatch does not call this for one: a
// row per question would bury the writes an audit is read for. A tool whose
// read-only hint is unknown is audited as the write it may be.
//
// A CALL THAT KEPT THE CALLER'S OWN BOOKKEEPING (a read cursor, an inbox's
// marks, their pins: [builtin.OwnBookkeeping], tools that take no name and so
// act for the caller alone) is the same record under [types.OwnRecordMarked],
// which the company's activity feed leaves out, or reading rooms would push
// out what the company did.
func (s *Server) auditCall(ctx context.Context, c Call, result tools.Result, err error) {
	s.audited(ctx, c, result, err, builtin.OwnBookkeeping(c.Tool))
}

// audited publishes one call's record: [types.OwnRecordMarked] where the call
// kept the caller's own bookkeeping, [types.OperatorActed] otherwise.
//
// A WRITE BY NAME ([Server.DispatchRecord]) IS NEVER "OWN": it names whose
// record it writes, and the person routes take somebody else's (an admin
// clearing a departed person's queue) as readily as the caller's, which is a
// gesture on a colleague's record and the company's to see.
func (s *Server) audited(ctx context.Context, c Call, result tools.Result, err error, own bool) {
	outcome, position, refusal := auditOutcome(c.Tool, result, err)
	acted := Acted(ctx, c.Transport, c.Tool, c.Key, outcome, position, refusal)
	if own {
		Audit(ctx, s.audit, types.NewOwnRecordMarked(types.OwnRecordMarked{OperatorActed: acted}))
		return
	}
	Audit(ctx, s.audit, acted)
}

// auditOutcome reads what became of one call, in the audit's vocabulary.
//
// THE SAME READING THE TRANSPORTS ANSWER WITH, so the record and the answer the
// caller was given cannot disagree: an interruption is `unknown`, because
// whether the write before it landed is exactly what nobody knows; a write the
// tool could not vouch for is `unknown` too ([crewletmcp.UnknownOf]); a
// classified refusal is `refused` with its class; an unclassified failure is
// `failed`, and so is a FAULT ([crewletmcp.RefusalInternalError]) — the node
// broke rather than turned the call down, which is the outcome `failed` names,
// and its reason is in the log rather than stated; and a success is the tool's
// own stated outcome and position ([receiptOf]), `unknown` for an outcome this
// build does not know.
func auditOutcome(name string, result tools.Result, err error) (
	types.AuditOutcome, string, string) {

	if err != nil {
		return types.AuditUnknown, "", ""
	}
	if crewletmcp.UnknownOf(result) {
		return types.AuditUnknown, "", ""
	}
	if result.Failed {
		class := crewletmcp.RefusalOf(result)
		if class.Valid() && class != crewletmcp.RefusalInternalError {
			return types.AuditRefused, "", string(class)
		}
		return types.AuditFailed, "", ""
	}
	answer := receiptOf(name, result)
	position := ""
	if answer.Position != nil {
		position = *answer.Position
	}
	outcome := types.AuditOutcome(answer.Outcome)
	if !outcome.Valid() {
		outcome = types.AuditUnknown
	}
	return outcome, position, ""
}
