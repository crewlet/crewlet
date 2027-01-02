package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// THE THREE RETENTION GESTURES THAT WRITE, over HTTP for one reason: each
// changes FLEET state held in the broker, and the default embedded broker has no
// client but the engine, so a CLI cannot reach it while that is UP
// (internal/queue/jetstream's StoreDirLock). `crewlet retention ack`, `evict`
// and `readmit` are clients of these routes.
//
// All are POSTs: each moves the trim's floor or whether a machine's records
// apply, so no proxy may retry nor a browser prefetch it. `admin` decides, by
// the authority table where [App.mountDeployment] mounts them (the two reads
// included); handlers resolve the caller for the audit line only.

// retentionWriter is the slice of the fleet these routes need.
//
// Declared here, by the consumer, and deliberately not [coord.Fleet]: a route
// that could also reach the activation pointer or the secret store would
// eventually be given a reason to.
type retentionWriter interface {
	PutBackupPoint(ctx context.Context, p coord.BackupPoint) error
}

// NodeGate is the eviction half, which is a RECORD on every identity-claiming
// log rather than a coordination write — one gesture, judged once, written to
// each log, and answered per log with the same three-valued outcome every other
// write has. See [engine.NodeGate].
//
// EXPORTED, unlike its neighbour, because the caller has to convert a typed
// nil to a genuine one before handing it over: a nil *engine.NodeGate inside a
// non-nil interface passes this route's own check and panics on the first
// press.
type NodeGate interface {
	// Evict answers a [*statelog.EvictionRefusal], wrapped, for a node
	// that still runs or comes back — which this route reports as a
	// refusal rather than a failure.
	//
	// THE REQUEST CARRIES WHO PRESSED, as the principal the guard
	// resolved, and every log's record is written AS them: an eviction's
	// history names the person, their kind and the credential they
	// pressed it through, where it used to name this node's own writer —
	// so "who stopped node-3 writing" had one answer, the node that
	// happened to serve the request. See [engine.GateRequest.By].
	Evict(ctx context.Context, req engine.GateRequest) (engine.GateResult, error)

	// CheckEviction says what evicting node comes to and writes nothing. It refuses a node as Evict does; that a log refuses, Evict alone says.
	CheckEviction(ctx context.Context, node string, force bool) (engine.EvictionCheck, error)

	// Readmit answers a [*statelog.ReadmissionRefusal], wrapped, for a node
	// below a trim floor it would be counted against — likewise a refusal.
	Readmit(ctx context.Context, req engine.GateRequest) (engine.GateResult, error)
}

// serveRetentionAck answers POST /worklet/retention/ack.
//
// It publishes an OPERATOR backup floor: that a copy reached wherever the
// policy says, which the engine cannot see. `?stream=` and `?position=` are
// required, none guessed: this moves the floor the trim deletes against. One
// log per acknowledgement ([coord.BackupPointKey]).
//
// `?taken_at=` IS WHEN THE COPY WAS TAKEN, RFC 3339 ([coord.BackupPoint.At]):
// the backup-age alarm ages the COPY, so a call-time default would clear it for
// a copy days old. Zero is refused as missing, a future instant (by this node's
// clock, no allowance) as impossible.
// AN OLDER COPY MAY REPLACE A NEWER ONE: falling back is conservative.
func (a *App) serveRetentionAck(w http.ResponseWriter, r *http.Request) {
	stream := r.URL.Query().Get("stream")
	position, err := strconv.ParseUint(r.URL.Query().Get("position"), 10, 64)
	if stream == "" || err != nil || position == 0 {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodePositionRequired, map[string]string{
			"detail": "name the stream and the sequence your copy reaches. An " +
				"acknowledgement moves the floor the trim deletes against, so " +
				"there's no value to guess",
		})
		return
	}
	raw := r.URL.Query().Get("taken_at")
	takenAt, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || takenAt.IsZero() {
		// THE VALUE AS RECEIVED, because the commonest way to send a valid
		// instant and have it refused is an offset's '+' left unescaped in
		// the query, which arrives as a space.
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeTakenAtRequired, map[string]string{
			"detail": fmt.Sprintf("name when your copy was taken in taken_at, as an RFC 3339 "+
				"instant such as 2026-11-17T03:00:00Z (received %q; an offset's + is sent as %%2B). "+
				"The backup's age is measured from it, so there's no value to guess", raw),
		})
		return
	}
	takenAt = takenAt.UTC()
	now := a.now().UTC()
	if takenAt.After(now) {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeTakenAtInFuture, map[string]string{
			"detail": fmt.Sprintf("taken_at %s is later than this node's clock, which reads %s. "+
				"Give when the copy was taken, by this node's clock",
				takenAt.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)),
		})
		return
	}
	generation, err := a.generationOf(stream)
	if err != nil {
		// A BARE SEQUENCE NAMES A NUMBER SPACE. Publishing one at the
		// wrong generation pins a position on a log that no longer
		// exists, which the trim reads as no acknowledgement at all —
		// so a stream this node does not run is refused rather than
		// acknowledged at some other log's generation.
		//
		// 404 AND NOT 503, which is the classification GET
		// /worklet/retention/reanchor already gives the same refusal from
		// the same call: nothing here is transient, and a 503 tells an
		// operator who typed the stream name wrong to wait and try the
		// identical request again.
		unknownStream(w, stream, err)
		return
	}
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	by := iam.ActorFor(caller)
	point := coord.BackupPoint{
		Owner: coord.OperatorBackupOwner,
		// DATED AT RECEIPT (internal/fleettime, "Converting at receipt"):
		// the person dates the copy by this node's clock, so its age on that
		// clock becomes a proof on the fleet's that no trim counts fresh late.
		At: a.fleet.WithinAtMost(fleettime.WindowClockErr).ProvedAgo(now.Sub(takenAt)),
		Streams: map[string]coord.Position{
			stream: {Stream: stream, Generation: generation, Seq: position},
		},
		// VERIFIED BY THE PERSON, which is the whole content of the
		// gesture: under `backup_floor: operator` the engine's own
		// verification is not what the policy trusts.
		Verified: true,
	}
	if err := a.retention.PutBackupPoint(r.Context(), point); err != nil {
		log.WarnContext(r.Context(), "api_retention_ack_failed", "stream", stream, "error", err)
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeAckFailed)
		return
	}
	log.InfoContext(r.Context(), "retention_acknowledged", "by", by.Name, "operator", by.OperatorID,
		"stream", stream, "position", position, "generation", generation, "taken_at", takenAt)
	writeJSON(w, http.StatusOK, map[string]any{
		"stream": stream, "position": position, "generation": generation, "taken_at": takenAt,
	})
}

// generationOf is the generation the NAMED stream's log stands at, taken from
// the domain this node is running rather than from the fleet's registers.
//
// The fleet's registers are keyed by DOMAIN and name no stream, and a reanchor
// moves ONE domain's generation, so none can answer per stream. A generation
// too HIGH is what this route prevents: the trim reads a point at or above its
// generation as covering the log ([statelog.TrimInputs]), so a neighbour's
// number would delete records the copy lacks. The running domain is the SAME
// number the trim compares; a node behind a reanchor answers LOW, which the
// trim's guard refuses. An unrun stream has no cursor and is REFUSED.
func (a *App) generationOf(stream string) (uint32, error) {
	// FROM MEMORY, never through the reanchor's status read: that one reads
	// the stream's creation instant LIVE from the broker, which this route
	// has no use for — and a broker that did not answer would then have
	// been reported as a stream name the operator mistyped.
	return a.stateLogs.StreamGeneration(stream)
}

// evictNode is the eviction's route, which answers `dry_run=true` as a check.
const evictNode = "POST /worklet/retention/evict/{node}"

// mountRetention registers the write half of the retention surface, through
// the mount [App.mountDeployment] hands it — which is what decides the grant.
//
// NO PURGE HERE: a work item's purge is `POST /worklet/items/{key}/purge` on the
// human write surface (internal/api/workapi), decided by
// [authz.ActionWorkPurge], its op id the `Idempotency-Key`.
func (a *App) mountRetention(mount func(string, authz.Effect, http.HandlerFunc)) {
	mount("POST /worklet/retention/ack", authz.EffectRewrites, a.serveRetentionAck)
	// AN EVICTION IS TAKEN BACK by a readmission, its inverse commit, so it
	// rewrites the node's standing rather than destroying it.
	mount(evictNode, authz.EffectRewrites, a.serveEviction)
	mount("POST /worklet/retention/readmit/{node}", authz.EffectRewrites, a.gate(false))
}

// callerOpID is the operation id a caller brought in `?op_id=`, or a fresh one
// named name where it brought none.
//
// A retry is only a retry under the SAME id: a gesture that came back `unknown`
// or partial is finished by sending the id it answered with; a fresh id is a
// second gesture. THE ID CARRIES THE INSTANT IT WAS MINTED, which the state log
// reads to decide whether its ledger can vouch for the retry ([statelog.NewOpID]).
//
// An id [statelog.CheckCallerOpID] refuses is answered `400 op_id_invalid` and
// false is returned, the response written; nothing is judged or written.
func callerOpID(w http.ResponseWriter, r *http.Request, name string) (string, bool) {
	opID := r.URL.Query().Get("op_id")
	if opID == "" {
		return statelog.NewOpID(time.Now(), name), true
	}
	if err := statelog.CheckCallerOpID(opID); err != nil {
		detail := "this isn't an operation id this engine would have minted"
		var refused *statelog.CallerOpIDError
		if errors.As(err, &refused) {
			detail = "the op_id " + refused.Fault
		}
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeOpIDInvalid,
			httpjson.Detail{"field": "op_id", "detail": detail + ". Send back the " +
				"op_id an earlier answer returned, unchanged, or leave it out to " +
				"start the gesture afresh"})
		return "", false
	}
	return opID, true
}

// unknownStream answers a gesture naming a stream this node does not run:
// `404 unknown_stream`, naming the streams it does ([engine.UnknownStreamError]).
func unknownStream(w http.ResponseWriter, stream string, err error) {
	detail, ok := statelog.Tell(err)
	if !ok {
		detail = fmt.Sprintf("%q isn't a log this node keeps", stream)
	}
	httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeUnknownStream,
		map[string]string{"detail": detail})
}

// gateVerb names a gate gesture in the fresh operation id it is minted under.
func gateVerb(evict bool) string {
	if evict {
		return "evict"
	}
	return "readmit"
}

// gateNoun names a gate gesture in a sentence.
func gateNoun(evict bool) string {
	if evict {
		return "eviction"
	}
	return "readmission"
}

// serveEviction answers POST /worklet/retention/evict/{node}: with what the eviction comes to where it's only asked that, which takes no
// confirmation and writes nothing, and else with the eviction.
func (a *App) serveEviction(w http.ResponseWriter, r *http.Request) {
	// THE CHECK BEFORE ANYTHING ELSE: one that is misread as the eviction evicts.
	check, ok := httpjson.Flag(w, r, authz.DryRunQuery, "dry_run=true says what evicting the node comes to and evicts nothing")
	switch {
	case !ok:
		return
	case !check:
		a.gate(true)(w, r)
		return
	}
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	node := r.PathValue("node")
	found, err := a.nodes.CheckEviction(r.Context(), node, r.URL.Query().Get("force") == "true")
	if refusal, ok := RenderGateRefusal(node, "", err); ok {
		logGateRefusal(iam.ActorFor(caller), node, err)
		delete(refusal.Fields, "op_id") // a check is no operation
		refusal.Write(w)
		return
	}
	if err != nil {
		log.WarnContext(r.Context(), "api_retention_check_failed", "node", node, "error", err)
		httpjson.FailWithFields(w, http.StatusInternalServerError, httpjson.CodeGateFailed, httpjson.Detail{"node": node,
			"detail": fmt.Sprintf("couldn't read what the eviction of %s comes to. Nothing was written; this node's log says what went wrong", node)})
		return
	}
	writeJSON(w, http.StatusOK, RenderEvictionCheck(found))
}

// gate answers the eviction and readmission routes.
//
// ONE HANDLER FOR BOTH: a readmission is the INVERSE COMMIT, so two handlers
// would copy one refusal vocabulary. The engine judges once and writes to every
// log the trim counts nodes on ([engine.NodeGate]). A refusal is a 409 with
// nothing written (a live presence lease unless `force=true`; a trim floor the
// node would be counted against), carrying its numbers and its remedy as
// `actions` ([statelog.GateAction]) beside `hint`. Past the judgement the
// answer is 200 and PER LOG ([GateAnswer], rendered only by [RenderGate]);
// `complete` says whether every log holds the record; one left unfinished
// carries `actions` (`retry_same_op`: resend with the `op_id` it answered with).
// A dropped request does not stop a gesture half-way ([engine.GateLogBudget]).
func (a *App) gate(evict bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		node := r.PathValue("node")
		// THE CONFIRMATION ECHOES THE NODE ID, the same shape the
		// destructive CLI gestures already use: an eviction stops a
		// machine's records applying and a readmission lets them apply
		// again, and neither is a value to get from a shell history.
		if node == "" || r.URL.Query().Get("confirm") != node {
			httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeConfirmRequired, map[string]string{
				"detail": "repeat the node id in ?confirm=. An eviction stops " +
					"that machine's records applying anywhere in the fleet",
			})
			return
		}
		caller, ok := auth.Caller(w, r)
		if !ok {
			return
		}
		by := iam.ActorFor(caller)
		// The node through [statelog.OpNamePart], because a node id may hold
		// the dot that begins a step in the grammar.
		opID, ok := callerOpID(w, r, gateVerb(evict)+"-"+statelog.OpNamePart(node))
		if !ok {
			return
		}
		req := engine.GateRequest{
			Node: node, OpID: opID, By: caller,
			Force: r.URL.Query().Get("force") == "true",
		}
		for _, raw := range r.URL.Query()["past"] {
			at, err := statelog.ParsePosition(raw)
			if err != nil {
				httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeBadParams, map[string]string{
					"detail": fmt.Sprintf("past names a record as an answer listed it, <stream>@<generation>:<sequence>, and %q isn't one", raw),
				})
				return
			}
			req.Past = append(req.Past, at)
		}
		var result engine.GateResult
		var err error
		if evict {
			result, err = a.nodes.Evict(r.Context(), req)
		} else {
			result, err = a.nodes.Readmit(r.Context(), req)
		}
		if refusal, ok := RenderGateRefusal(node, opID, err); ok {
			// A REFUSAL IS AN ANSWER, NOT A FAULT: nothing was judged, or
			// the judgement said no, and nothing was written anywhere. Its
			// body is rendered in one place for the reason the 200 is; what
			// is logged is this route's own.
			logGateRefusal(by, node, err)
			refusal.Write(w)
			return
		}
		if err != nil {
			// A FAULT NOTHING TOLD: every refusal above is rendered, and
			// past the judgement the gesture answers per log rather than
			// failing, so what reaches here stopped the judgement and
			// nothing was written. Its words are the log's.
			log.WarnContext(r.Context(), "api_retention_gate_failed", "node", node,
				"evict", evict, "op_id", opID, "error", err)
			httpjson.FailWithFields(w, http.StatusInternalServerError, httpjson.CodeGateFailed,
				httpjson.Detail{"detail": fmt.Sprintf("couldn't judge the %s of %s, so "+
					"nothing was written. Try again with the same op_id; this node's "+
					"log says what went wrong", gateNoun(evict), node),
					"node": node, "op_id": opID})
			return
		}
		answer := RenderGate(evict, result)
		log.InfoContext(r.Context(), "retention_gate", "by", by.Name, "operator", by.OperatorID,
			"node", node, "evict", evict, "force", req.Force, "past", req.Past, "op_id", answer.OpID,
			"complete", answer.Complete)
		writeJSON(w, http.StatusOK, answer)
	}
}

// stateLogs is the slice of the engine that a reanchor and a way back to the node's own snapshot need.
//
// Declared here, by the consumer: a route that could also reach the seat host
// or the config surface would eventually be given a reason to.
type stateLogs interface {
	Reanchor(ctx context.Context, req engine.ReanchorRequest) (engine.Reanchored, error)
	OwnSnapshotStatus(ctx context.Context, stream string) (engine.OwnSnapshot, time.Time, error)
	AdoptOwnSnapshot(ctx context.Context, req engine.OwnSnapshotRequest) (engine.OwnSnapshot, error)
	ReanchorStatusWithin(ctx context.Context, stream string, within time.Duration) (engine.ReanchorView, error)
	StreamGeneration(stream string) (uint32, error)
}

// mountStateLogs registers them, on every node: a reanchor is asked of the node
// whose rows it goes by.
func (a *App) mountStateLogs(mount func(string, authz.Effect, http.HandlerFunc)) {
	mount("GET /worklet/retention/reanchor", "", a.serveReanchorStatus)
	// A REANCHOR DECLARES EVERY POSITION BELOW ITS NEW GENERATION STALE, and
	// on a restored log discards what the restore did not hold.
	mount("POST /worklet/retention/reanchor", authz.EffectDestroys, a.serveReanchor)
	mount("GET /worklet/retention/adopt-snapshot", "", a.serveOwnSnapshot)
	// REWRITES, not destroys: it gives nothing up, and the reanchor after it asks about the rest.
	mount("POST /worklet/retention/adopt-snapshot", authz.EffectRewrites, a.serveAdoptSnapshot)
}

// reanchorCount is how long a reanchor's status counts what the reanchor would lose: half of the
// ten seconds an ordinary call has, the rest being for the reads before it.
const reanchorCount = 5 * time.Second

// serveReanchorStatus answers GET /worklet/retention/reanchor: the stream's own
// creation instant, which the confirmation has to echo, the case a reanchor would
// answer now ([statelog.ReanchorCase]) and the sequence the checkpoint would go to, or why
// there is nothing to re-anchor, or what comes before it (`barred`). The rest of the answer is [engine.ReanchorView]'s.
//
// A SEPARATE READ, so the confirmation says "I looked at the thing I am
// re-anchoring", not one call confirming against its own output.
//
// COUNTED FOR [reanchorCount] AT MOST, and `uncounted` says so, unless `whole=true` asks for the
// whole: the command does, and waits for it as it does for the transition.
func (a *App) serveReanchorStatus(w http.ResponseWriter, r *http.Request) {
	stream := r.URL.Query().Get("stream")
	if stream == "" {
		httpjson.Fail(w, http.StatusBadRequest, httpjson.CodeStreamRequired)
		return
	}
	within := reanchorCount
	if r.URL.Query().Get("whole") == "true" {
		within = 0
	}
	view, err := a.stateLogs.ReanchorStatusWithin(r.Context(), stream, within)
	switch {
	case errors.Is(err, engine.ErrUnknownStream):
		unknownStream(w, stream, err)
		return
	case errors.As(err, new(*statelog.UnopenedRecord)), errors.Is(err, statelog.ErrNoPlace):
		// ASKING AGAIN READS THE SAME, a record or a damaged row, so it says which one and what to do about it.
		log.WarnContext(r.Context(), "api_reanchor_status_unreadable", "stream", stream, "error", err)
		detail := map[string]string{}
		if said, told := statelog.Tell(err); told {
			detail["detail"] = said
		}
		httpjson.FailWith(w, http.StatusConflict, httpjson.CodeReanchorRefused, detail)
		return
	case err != nil:
		// THE LOG EXISTS, AND THE BROKER OR THIS NODE'S DATABASE DID NOT ANSWER. The instant is read
		// live, so this is the one failure here worth retrying — and
		// reporting it as an unknown stream sent an operator looking for a
		// typo in a name that was right.
		//
		// THE RETRY-AFTER IS THE UNDECIDED SCALE ([authz.RetryUndecidedSeconds])
		// and for its reason: what the caller waits for is one read of the
		// broker and the fleet's registers coming back — a store blip, not
		// an outage — and a longer hint leaves an operator waiting on a
		// status that could already answer.
		log.WarnContext(r.Context(), "api_reanchor_status_unreadable", "stream", stream, "error", err)
		httpjson.UnavailableWith(w, httpjson.CodeStreamUnreadable,
			authz.RetryUndecidedSeconds, httpjson.Detail{"detail": fmt.Sprintf(
				"couldn't read %s just now, so nothing was decided. Ask again in "+
					"a moment", stream)})
		return
	}
	answer := map[string]any{
		"stream": stream, "created_at": view.CreatedAt, "generation": view.Generation,
	}
	if view.Case != "" {
		answer["case"], answer["cursor"] = view.Case, view.Cursor
	} else if view.Refusal != "" {
		answer["nothing_to_reanchor"] = view.Refusal
	}
	if view.Discarding != "" {
		answer["discarding"] = view.Discarding
	}
	if view.Discards != nil {
		answer["discards"] = view.Discards
	}
	if view.Gone != nil {
		answer["gone"] = view.Gone
	}
	if view.Uncounted != "" {
		answer["uncounted"] = view.Uncounted
	}
	if view.Forcing != "" {
		answer["forcing"] = view.Forcing
	}
	if view.Barred != "" {
		answer["barred"] = view.Barred
	}
	if view.LeavesOut != "" {
		answer["leaves_out"] = view.LeavesOut
	}
	if view.GivesBack != "" {
		answer["gives_back"] = view.GivesBack
	}
	if view.Evicted != "" {
		answer["own_eviction"] = view.Evicted
	}
	if view.OwnCopy {
		answer["own_copy"] = true
	}
	if view.OwnSnapshot != nil {
		answer["own_snapshot"] = view.OwnSnapshot
	}
	writeJSON(w, http.StatusOK, answer)
}

// serveReanchor answers POST /worklet/retention/reanchor.
func (a *App) serveReanchor(w http.ResponseWriter, r *http.Request) {
	stream, confirm := r.URL.Query().Get("stream"), r.URL.Query().Get("confirm")
	if stream == "" || confirm == "" {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeConfirmRequired, map[string]string{
			"detail": "echo the stream's own created_at from GET " +
				"/worklet/retention/reanchor. A reanchor declares every position " +
				"below the new generation stale, and the confirmation is what " +
				"says you looked at the stream you're re-anchoring",
		})
		return
	}
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	by := iam.ActorFor(caller)
	plan, err := a.stateLogs.Reanchor(r.Context(), engine.ReanchorRequest{
		Stream: stream, Confirm: confirm, By: by,
		Force:   r.URL.Query().Get("force") == "true",
		Discard: r.URL.Query().Get("discard") == "true",
	})
	if err != nil {
		stopped := ""
		if plan.EmailStopped {
			stopped = ". The agents' email is stopped since: `crewlet email status` says why"
			if plan.EmailStoppedAlready {
				stopped = ". The agents' email was stopped already, and has to be looked at anew before that stop is lifted: " +
					"`crewlet email status` says why"
			}
		}
		reanchorRefused(w, r, "the reanchor", stream, by, err, stopped)
		return
	}
	log.WarnContext(r.Context(), "reanchored", "by", by.Name, "operator", by.OperatorID,
		"stream", stream, "generation", plan.Generation, "case", string(plan.Case),
		"cursor", plan.Cursor, "discarded", plan.Discarded != nil, "opener_gone", plan.OpenerGone, "gone", plan.Gone.String(), "lost", plan.Lost.String(),
		"given_up", words.And(givenUpNodes(plan.GivenUp)), "rows_unread", words.And(plan.Unread))
	writeJSON(w, http.StatusOK, RenderReanchor(stream, plan))
}

// RenderReanchor is the one rendering of what a reanchor of stream did: the route answers it, and the command prints from it.
func RenderReanchor(stream string, plan engine.Reanchored) map[string]any {
	answer := map[string]any{
		"stream": stream, "generation": plan.Generation, "case": plan.Case,
		"cursor": plan.Cursor,
	}
	if plan.Discarded != nil {
		// WHAT THE OPERATOR'S WORD DISCARDED, in the answer as well as the
		// audit row: the newest record it left applied on no node.
		answer["discarded"] = plan.Discarded
	}
	if plan.OpenerGone > 0 {
		answer["opener_gone"] = plan.OpenerGone
	}
	if plan.Gone != nil {
		answer["gone"] = plan.Gone
	}
	if len(plan.Lost) > 0 {
		// AS IT STOOD WHEN THE REANCHOR RAN. Each says whether anybody was asked: nobody is about what only evicted nodes may hold.
		answer["lost"] = plan.Lost
	}
	if plan.VoidOfEvicted > 0 {
		answer["void_of_evicted"] = plan.VoidOfEvicted
	}
	if plan.NewestVoid != nil {
		// NOBODY WAS ASKED, since evicting its writer gave it up, so the answer is what says it.
		answer["newest_void"], answer["void_writers"] = plan.NewestVoid, plan.VoidWriters
	}
	if plan.Refused != nil {
		answer["refused_behind"] = plan.Refused
	}
	if plan.ReadBefore != nil {
		answer["read_before"] = plan.ReadBefore
	}
	if len(plan.ServedBy) > 0 {
		// NO GENERATION WAS OPENED, for these nodes serve the log as it is.
		answer["served_by"] = plan.ServedBy
	}
	if len(plan.WritesWaitOn) > 0 {
		// IT ISN'T DONE: no node can write to the log while the rows of these count.
		answer["writes_wait_on"] = plan.WritesWaitOn
	}
	if len(plan.Evicted) > 0 {
		// WHO STAYS OUT of the generation it goes on in, which its own rows didn't say.
		answer["evicted"] = plan.Evicted
	}
	if plan.HoldsMore {
		answer["holds_more"] = true
	}
	if plan.Opens {
		// THE GENERATION IT IS OPENED OVER: the same case without it goes on in the open one.
		answer["over"] = plan.From
		if len(plan.Holders) > 0 {
			answer["holders"] = plan.Holders
		}
	}
	if plan.Then > 0 {
		// THE APPLIER STOPS THERE, so the operator hears of the second step from the first.
		answer["then"] = plan.Then
	}
	if plan.StillEvicted != nil {
		// THE OTHER LOGS GO ON REFUSING IT, which this answer is the first to say.
		answer["still_evicted"] = plan.StillEvicted
	}
	if plan.EmailStopped {
		answer["email_stopped"] = true
		if plan.EmailStoppedAlready {
			answer["email_stopped_already"] = true
		}
	}
	if len(plan.GivenUp) > 0 {
		// WHOM IT WENT PAST, as it stood when the reanchor ran: one can have come after the
		// refusal the operator read.
		answer["given_up"] = plan.GivenUp
	}
	if len(plan.Unread) > 0 {
		// WHOM IT WENT PAST UNSEEN: how far these had read, nobody can say.
		answer["rows_unread"] = plan.Unread
	}
	return answer
}

// serveOwnSnapshot answers GET /worklet/retention/adopt-snapshot: what this node would go back to, and the instant that
// confirms it.
func (a *App) serveOwnSnapshot(w http.ResponseWriter, r *http.Request) {
	stream := r.URL.Query().Get("stream")
	if stream == "" {
		httpjson.Fail(w, http.StatusBadRequest, httpjson.CodeStreamRequired)
		return
	}
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	own, created, err := a.stateLogs.OwnSnapshotStatus(r.Context(), stream)
	if err != nil {
		reanchorRefused(w, r, "a look at this node's snapshot", stream, iam.ActorFor(caller), err, "")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stream": stream, "created_at": created, "own_snapshot": own})
}

// serveAdoptSnapshot answers POST /worklet/retention/adopt-snapshot.
func (a *App) serveAdoptSnapshot(w http.ResponseWriter, r *http.Request) {
	stream, confirm := r.URL.Query().Get("stream"), r.URL.Query().Get("confirm")
	if stream == "" || confirm == "" {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeConfirmRequired, map[string]string{
			"detail": "echo the stream's own created_at from GET /worklet/retention/adopt-snapshot. This puts the rows of " +
				"every log back to where this node's snapshot has them, and the confirmation is what says you looked at it",
		})
		return
	}
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	by := iam.ActorFor(caller)
	own, err := a.stateLogs.AdoptOwnSnapshot(r.Context(), engine.OwnSnapshotRequest{Stream: stream, Confirm: confirm, By: by})
	if err != nil {
		reanchorRefused(w, r, "the adoption of this node's snapshot", stream, by, err, "")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stream": stream, "own_snapshot": own})
}

// reanchorRefused answers a gesture over stream's log, a reanchor or what comes before one, that ended in err. also is
// what stands all the same, a sentence that opens with its full stop, or empty.
func reanchorRefused(w http.ResponseWriter, r *http.Request, gesture, stream string, by iam.Actor, err error, also string) {
	log.WarnContext(r.Context(), "api_reanchor_refused", "gesture", gesture, "stream", stream, "by", by.Name,
		"operator", by.OperatorID, "error", err)
	said, told := statelog.Tell(err)
	if also != "" {
		said = strings.TrimSuffix(said, ".") + also
	}
	switch {
	case errors.Is(err, engine.ErrUnknownStream):
		unknownStream(w, stream, err)
	case told:
		httpjson.FailWith(w, http.StatusConflict, httpjson.CodeReanchorRefused,
			map[string]string{"detail": said})
	default:
		httpjson.FailWith(w, http.StatusInternalServerError, httpjson.CodeReanchorFailed,
			map[string]string{"detail": fmt.Sprintf("%s for %s stopped "+
				"on an error, and this node's log says which. Read where it "+
				"stands with `crewlet retention reanchor -stream %s` before "+
				"running it again", gesture, stream, stream) + also})
	}
}

// givenUpNodes is whose rows a forced reanchor went past.
func givenUpNodes(peers []statelog.GivenUp) []string {
	out := make([]string, len(peers))
	for i, peer := range peers {
		out[i] = peer.Node
	}
	return out
}
