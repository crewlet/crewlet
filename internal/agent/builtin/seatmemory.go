package builtin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
)

// DeleteSeatMemoryTool is the wire name of a person's delete of a file, or of
// one entry of it, that a seat's harness keeps between launches.
const DeleteSeatMemoryTool = "delete_seat_memory"

// SeatMemoryRemover carries out a person's delete of a seat's harness memory:
// internal/engine, which keeps the executor log's write its own and records
// the person beside it (ADR-0073's amendment). Declared here, by the consumer.
type SeatMemoryRemover interface {
	// RemoveSeatMemory deletes what t names as by. What the seat's harness
	// does not hold is a [*SeatMemoryNotHeld]; a fleet a node of which reads
	// no record of a seat's harness files yet, a [*SeatMemoryNotYet].
	RemoveSeatMemory(ctx context.Context, by iam.Actor, t SeatMemoryTarget) (SeatMemoryRemoved, error)
}

// SeatMemoryTarget is what one delete names, and the request that asked it.
type SeatMemoryTarget struct {
	Handle, Harness, Path string
	// Entry is the entry's key in the file's format; "" deletes the file.
	Entry string
	// Unmerged is the digest of a text of the file no run has merged yet, which
	// alone is deleted; "" for the file or Entry.
	Unmerged string
	// Ask is the request's operation key as its transport sent it, scoped by
	// who sent it, and AskedAt the instant it was minted: the same request
	// sent again is the same delete. "" where the call named none.
	Ask     string
	AskedAt time.Time
}

// SeatMemoryRemoved is a delete as its writer answers it.
type SeatMemoryRemoved struct {
	// Outcome is the log's; Position where the delete landed, where applied.
	Outcome  statelog.Outcome
	Position statelog.Position
	// Recorded says the seat's harness holds none of what was deleted now.
	Recorded bool
	// RecordsKept are the files still holding a deleted skill's record, which
	// the delete could not read or key; the skill went all the same.
	RecordsKept []string
	// With is each file and directory deleted with the file named, since they
	// mean nothing without it.
	With []string
}

// SeatMemoryPart is which part of a delete's target its seat does not hold.
type SeatMemoryPart string

// The parts a [*SeatMemoryNotHeld] names.
const (
	SeatMemoryHarness SeatMemoryPart = "harness"
	SeatMemoryFile    SeatMemoryPart = "file"
	SeatMemoryEntry   SeatMemoryPart = "entry"

	SeatMemoryUnmerged SeatMemoryPart = "unmerged text"
)

// Valid reports whether p is one of the four parts.
func (p SeatMemoryPart) Valid() bool {
	return p == SeatMemoryHarness || p == SeatMemoryFile || p == SeatMemoryEntry || p == SeatMemoryUnmerged
}

// SeatMemoryNotHeld is a delete of what the seat's harness does not hold: a
// definitive "not held", never a retry. It is [executordomain.ErrNotFound].
type SeatMemoryNotHeld struct{ Part SeatMemoryPart }

func (e *SeatMemoryNotHeld) Error() string {
	return "builtin: the seat's harness memory holds no such " + string(e.Part)
}

func (e *SeatMemoryNotHeld) Unwrap() error { return executordomain.ErrNotFound }

// SeatMemoryNotYet is a fleet a node of which does not read a record of a
// seat's harness files yet: recorded now, that node would hold its log back.
// Why names the node.
type SeatMemoryNotYet struct{ Why string }

func (e *SeatMemoryNotYet) Error() string { return "builtin: " + e.Why }

// SeatMemoryDeleteDeps are delete_seat_memory's dependencies.
type SeatMemoryDeleteDeps struct {
	// Remover is this node's engine. Nil omits the tool.
	Remover SeatMemoryRemover

	// Org is the company, resolved per call: a delete names a seat of it.
	// Required with Remover.
	Org func() *org.Organization

	// Actor is who deletes, off the caller's own credential ([PrincipalActor]),
	// carrying the request's operation where its transport names one.
	// Required with Remover.
	Actor func(ctx context.Context, turn *turnctx.Turn) (Actor, error)
}

func (d SeatMemoryDeleteDeps) serves() bool {
	return d.Remover != nil && d.Org != nil && d.Actor != nil
}

// deleteSeatMemory deletes a file a seat's harness keeps, with every index
// entry naming it, or one entry of a file, which goes too once emptied. Decided
// by the seat's lead or an admin ([authz.ActionSeatMemoryDelete]) on the seat's
// CURRENT handle, as a pause is. A running job's harness keeps what it loaded
// until its next launch.
type deleteSeatMemory struct {
	deps      SeatMemoryDeleteDeps
	authorize Authorizer
}

var _ tools.SeatCallable = (*deleteSeatMemory)(nil)

func (t *deleteSeatMemory) Name() string { return DeleteSeatMemoryTool }

func (t *deleteSeatMemory) Description() string {
	return "Delete a file an agent seat's harness keeps between launches (its memory notes, " +
		"skills or instructions), or one entry of it. Deleting a file also takes every index " +
		"line naming it and every text of it no run has merged yet; deleting a file's last entry " +
		"deletes the file. The seat's next launch " +
		"starts without it; a job running now keeps what its harness loaded until it ends."
}

func (t *deleteSeatMemory) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"handle": map[string]any{
				"type":        "string",
				"description": "The handle of the agent seat whose harness keeps the file.",
			},
			"harness": map[string]any{
				"type":        "string",
				"description": "The harness that keeps it, as the seat's memory lists it (`claude-code`).",
			},
			"path": map[string]any{
				"type": "string",
				"description": "The file's path in its harness's home, as the seat's memory lists it, or a " +
					"skill's directory (`skills/<name>`) to delete the skill with every file in it.",
			},
			"entry": map[string]any{
				"type": "string",
				"description": "One entry's key, as the seat's memory lists the file's entries, to " +
					"delete that entry alone. Omit it to delete the whole file.",
			},
			"unmerged": map[string]any{
				"type": "string",
				"description": "The digest of a text of the file that is not merged yet, as the seat's memory " +
					"lists it, to delete that text alone and keep the file. Never with `entry`.",
			},
		},
		"required": []any{"handle", "harness", "path"},
	}
}

func (t *deleteSeatMemory) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *deleteSeatMemory) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	if !t.deps.serves() {
		return refusedBy(tools.RefusalUnavailable, waitless(),
			DeleteSeatMemoryTool+" is unavailable: this surface was built without the executor log's writer."), nil
	}
	actor, err := t.deps.Actor(ctx, turn)
	if err != nil {
		return unnamedDeleter(err), nil
	}
	handle := strings.TrimPrefix(strings.TrimSpace(argString(args, "handle")), "@")
	harness := strings.TrimSpace(argString(args, "harness"))
	path := argString(args, "path")
	entry, unmerged := argString(args, "entry"), strings.TrimSpace(argString(args, "unmerged"))
	switch {
	case handle == "":
		return failedArg("handle", DeleteSeatMemoryTool+" needs a `handle` — the agent seat's handle."), nil
	case !executorkeep.ValidHarness(harness):
		return failedArg("harness", fmt.Sprintf("%s needs a `harness` as the seat's memory lists it "+
			"(`claude-code`); %q is not a harness's name.", DeleteSeatMemoryTool, clip(harness))), nil
	case !executorkeep.ValidHarnessPath(path):
		return failedArg("path", fmt.Sprintf("%s needs a `path` as the seat's memory lists it "+
			"(`memory/notes.md`); %q is not a harness file's path.", DeleteSeatMemoryTool, clip(path))), nil
	case entry != "" && unmerged != "":
		return failedArg("unmerged", DeleteSeatMemoryTool+" deletes one entry or one text that is not merged "+
			"yet, never both: send `entry` or `unmerged`."), nil
	}
	// DECIDED ON THE SEAT'S RESOLVED HANDLE, a handle naming none as typed,
	// which nobody leads, so the refusal never says whether the seat exists.
	var seat *org.Role
	if company := t.deps.Org(); company != nil {
		seat = company.AgentSeatByHandle(handle)
	}
	owner := handle
	if seat != nil {
		owner = seat.Handle()
	}
	if refusal := askAuthority(ctx, t.authorize, authz.ActionSeatMemoryDelete,
		authz.Object{Kind: authz.KindPerson, Owner: owner}); refusal != nil {
		return *refusal, nil
	}
	if seat == nil {
		return refused(tools.RefusalNotFound, fmt.Sprintf("No agent seat has the handle %q, so it has "+
			"no harness memory to delete.", clip(handle))), nil
	}
	target := SeatMemoryTarget{Handle: seat.Handle(), Harness: harness, Path: path, Entry: entry, Unmerged: unmerged}
	if actor.WorkKey != "" {
		target.Ask, target.AskedAt = actor.WorkKey, actor.WorkSince
	}
	by := iam.Actor{Name: actor.Handle, Kind: iam.ActorKind(actor.Kind), OperatorID: actor.OperatorID}
	done, err := t.deps.Remover.RemoveSeatMemory(ctx, by, target)
	if result, refusal := seatMemoryRefusal(ctx, target, err); refusal {
		return result, nil
	}
	answer := map[string]any{
		"handle": seat.Handle(), "harness": harness, "path": path, "outcome": string(done.Outcome),
		"position": done.Position.String(), "recorded": done.Recorded,
		"applies": "The seat's next launch starts without it; a job running now keeps what its " +
			"harness loaded until it ends.",
	}
	if entry != "" {
		answer["entry"] = entry
	}
	if unmerged != "" {
		answer["unmerged"] = unmerged
		answer["applies"] = "The file itself stands as it is."
	}
	if len(done.With) > 0 {
		answer["with"] = done.With
		answer["with_why"] = "These are deleted too, a directory with every file in it: they were made from the " +
			"deleted database, and would tell the next run what it held."
	}
	if len(done.RecordsKept) > 0 {
		answer["records_kept"] = done.RecordsKept
		answer["records_kept_why"] = "The skill is deleted; these files still hold its record: the delete " +
			"could not read or key the record, or could not read a skill file to tell its name is not " +
			"shared. Its harness tolerates a record whose skill is gone."
	}
	return jsonResult(answer)
}

// unnamedDeleter is the refusal of a call this tool cannot name its person for
// ([unnamedCaller]'s, for this tool).
func unnamedDeleter(err error) tools.Result {
	var key *statelog.CallerOpIDError
	if errors.As(err, &key) {
		return refusedBy(tools.RefusalInvalid, err, DeleteSeatMemoryTool+" deleted nothing: the "+
			"operation key this request carries is not one this engine minted. Send back the key "+
			"an earlier answer returned, unchanged, or none to delete afresh.")
	}
	return refusedBy(tools.RefusalForbidden, err, DeleteSeatMemoryTool+
		" acts as the person whose credential calls it, and this call carries none.")
}

// seatMemoryRefusal is the answer to a delete the remover did not carry out,
// and false where it did.
func seatMemoryRefusal(ctx context.Context, t SeatMemoryTarget, err error) (tools.Result, bool) {
	if err == nil {
		return tools.Result{}, false
	}
	var gone *SeatMemoryNotHeld
	var notYet *SeatMemoryNotYet
	var part *executordomain.PartOfSkillError
	switch {
	case errors.As(err, &gone):
		return refusedBy(tools.RefusalNotFound, err, notHeldWords(t, gone.Part)), true
	case errors.As(err, &notYet):
		return refusedBy(tools.RefusalUnavailable, waits(), fmt.Sprintf("Nothing of %s's harness memory "+
			"was deleted: %s. Try again once every node is upgraded.", t.Handle, notYet.Why)), true
	case errors.As(err, &part):
		return refusedBy(tools.RefusalInvalid, err, fmt.Sprintf("`%s` is part of the skill `%s`, which is "+
			"kept as one entry: deleting one of its files would leave the skill broken. Delete the skill "+
			"instead: call %s with path `%s`.", clip(part.Path), clip(part.Skill), DeleteSeatMemoryTool,
			clip(part.Skill))), true
	case errors.Is(err, executordomain.ErrInvalid):
		return refusedBy(tools.RefusalInvalid, err, fmt.Sprintf("Nothing of %s's harness memory was "+
			"deleted: %v", t.Handle, err)), true
	}
	return nodeWriteFailure(ctx, DeleteSeatMemoryTool, err, "Deleting "+t.Handle+
		"'s harness memory failed", "Whether it was deleted is unknown; sending the same request again is safe."), true
}

// notHeldWords says what a delete found missing, and what to check.
func notHeldWords(t SeatMemoryTarget, part SeatMemoryPart) string {
	const already = " Nothing was deleted: it may have gone already, by this request or another."
	switch part {
	case SeatMemoryHarness:
		return fmt.Sprintf("%s keeps no files of a harness %q: check the harness's name as the seat's "+
			"memory lists it.", t.Handle, clip(t.Harness)) + already
	case SeatMemoryUnmerged:
		return fmt.Sprintf("%s's %s memory keeps no text %q of %q that is not merged yet: check the digest as "+
			"the seat's memory lists it.", t.Handle, t.Harness, clip(t.Unmerged), clip(t.Path)) + already
	case SeatMemoryEntry:
		return fmt.Sprintf("%s's %s file %q holds no entry %q: check the entry's key as the seat's "+
			"memory lists the file's entries.", t.Handle, t.Harness, clip(t.Path), clip(t.Entry)) + already
	}
	return fmt.Sprintf("%s's %s files hold no %q: check the path as the seat's memory lists it.",
		t.Handle, t.Harness, clip(t.Path)) + already
}
