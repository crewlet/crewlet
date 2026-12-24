package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/words"
)

// HandBackTool is the tool's wire name, declared at [toolname.HandBack].
const HandBackTool = toolname.HandBack

// MaxHandBack is the most messages one hand-back names: every wake the run's
// record may hold for its turn ([sandbox.MaxTurnWakes] items of
// [sandbox.MaxItemWakes]) but its meets', which are never handed back.
const MaxHandBack = sandbox.MaxTurnWakes * sandbox.MaxItemWakes

// HandBackDesk is where a run's hand-back is recorded: the engine's run
// steers, which mark the wakes on the run's record and their deliveries in the
// completion ledger.
type HandBackDesk interface {
	HandBack(ctx context.Context, turnID, launch string, ids []string) error
}

// NewHandBack is the tool a seat's executor run hands a message it was given
// while it works back to its writer through, or nil without a desk: the
// message's delivery then runs as a turn of its own, and the run owes it
// nothing. It takes ids alone and hands over nobody's words.
func NewHandBack(desk HandBackDesk) *HandBack {
	if desk == nil {
		return nil
	}
	return &HandBack{desk: desk}
}

// HandBack is the `hand_back_message` tool ([NewHandBack]).
type HandBack struct{ desk HandBackDesk }

var _ tools.SeatCallable = (*HandBack)(nil)

// Name is the tool's wire name, [HandBackTool].
func (t *HandBack) Name() string { return HandBackTool }

// Description is what the run is told the tool is for and when to use it.
func (t *HandBack) Description() string {
	return "Hand a message you were given while you work back to its writer, by the id stated under " +
		"its heading. A turn of its own then answers it, which may start only once this run leaves the seat, or " +
		"another of your runs whose work it is part of does, so this run owes it nothing: use it for a message " +
		"that asks for work your requester's ask does not cover. There is no undo. Only a message filed for the " +
		"job running now can be handed back: one given before this run last started or stopped for an answer, or " +
		"a note, which states no id, cannot be, so answer it, or escalate it. Nor can one with no turn of its " +
		"own left to run: answer it yourself. Nor can a meet's message: answer it in the meet, or leave the meet."
}

// Parameters is the hand-back's schema.
func (t *HandBack) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"messages": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"minItems":    1,
				"maxItems":    MaxHandBack,
				"description": "The ids of the messages to hand back, each as stated under its heading.",
			},
		},
		"required": []any{"messages"},
	}
}

// handBackArgs is the arguments as the tool reads them, an unknown key refused.
type handBackArgs struct {
	Messages []string `json:"messages"`
}

// Call is [HandBack.CallForTurn] with no turn, which no run makes.
func (t *HandBack) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

// CallForTurn hands back the messages a run's job names over its bridge.
func (t *HandBack) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	runID, launch := "", turnctx.JobOf(ctx)
	if turn != nil {
		runID = turn.RunID
	}
	if runID == "" || launch == "" {
		return refusedBy(tools.RefusalUnavailable, errors.New("no run to hand back from"), HandBackTool+
			" is unavailable here: it hands back a message a seat's executor run was given, and this call "+
			"was not made by one."), nil
	}
	encoded, err := json.Marshal(args)
	if err != nil {
		return failed(fmt.Sprintf("%s: the arguments are not a JSON object (%v). Nothing was handed back.",
			HandBackTool, err)), nil
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	var in handBackArgs
	if err = decoder.Decode(&in); err != nil {
		return failed(fmt.Sprintf("%s: the arguments do not have the shape its schema describes (%v). It takes "+
			"messages alone. Nothing was handed back.", HandBackTool, err)), nil
	}
	ids := slices.Compact(slices.Sorted(slices.Values(in.Messages)))
	switch {
	case len(ids) == 0 || slices.Contains(ids, ""):
		refusal := decision.Refuse("messages names no message: give each id as stated under its heading")
		return refusedBy(tools.RefusalInvalid, refusal, fmt.Sprintf("%s was refused: %s. Nothing was handed back.",
			HandBackTool, refusal.Error())), nil
	case len(ids) > MaxHandBack:
		refusal := decision.Refuse("messages names %d, and may name %d", len(ids), MaxHandBack)
		return refusedBy(tools.RefusalInvalid, refusal, fmt.Sprintf("%s was refused: %s. Nothing was handed back.",
			HandBackTool, refusal.Error())), nil
	}
	err = t.desk.HandBack(ctx, runID, launch, ids)
	var refused *sandbox.WakeRefused
	switch {
	case errors.As(err, &refused):
		return refusedBy(tools.RefusalNotFound, err, HandBackTool+" was refused: "+handBackRefusal(refused)+
			". None was taken off this run: answer those yourself, and hand back the rest without them."), nil
	case errors.Is(err, sandbox.ErrWakeClosed):
		return handBackNotRunning(), nil
	case err != nil:
		return nodeFailure(ctx, HandBackTool, err, HandBackTool+" could not record the hand-back",
			"Call it again with the same messages."), nil
	}
	return tools.Result{Output: "Handed back: a turn of its own answers each, which may start only once this run " +
		"leaves the seat, or another of your runs whose work it is part of does. Do not answer it here, and " +
		"carry on with your own task."}, nil
}

// handBackNotRunning is the answer to a hand-back by a run that no longer runs.
func handBackNotRunning() tools.Result {
	return refused(tools.RefusalNotRunning, "This run is no longer running, so it hands nothing back: its "+
		"messages are answered as its ending left them. End your turn.")
}

// handBackRefusal says each wake a hand-back refused, by id, grouped by why.
func handBackRefusal(r *sandbox.WakeRefused) string {
	var said []string
	for _, why := range sandbox.HandBackWhys {
		var ids []string
		for _, id := range slices.Sorted(maps.Keys(r.Wakes)) {
			if r.Wakes[id] == why {
				ids = append(ids, id)
			}
		}
		switch {
		case len(ids) == 0:
		case why == sandbox.HandBackInAMeet:
			said = append(said, "said in a meet, which is answered in the meet, or left with "+
				toolname.LeaveMeet+": "+words.And(ids))
		case why == sandbox.HandBackDeliveryGone:
			said = append(said, "no longer waiting on your inbox, so this hand-back would start no turn "+
				"for it: "+words.And(ids))
		default:
			said = append(said, "not filed for the job running now, the only job that hands back a message "+
				"(one from before this run last started or stopped for an answer is not): "+words.And(ids))
		}
	}
	return strings.Join(said, "; ")
}
