package gitlet_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
	"github.com/crewlet/crewlet/internal/store"
)

// THE CODE DOMAIN IS CERTIFIED BY THE FRAMEWORK'S OWN SUITE: every promise the
// framework makes about a strict log (stamping, deferral, the gates, the
// eviction census, the trimmed record) is held by the cases that hold it for
// every domain, never by a copy of them.
func TestTheCodeDomainPassesTheStateLogSuite(t *testing.T) {
	t.Parallel()
	statelogtest.Run(t, func(t *testing.T) statelogtest.Candidate {
		return statelogtest.Candidate{
			Domain:  gitlet.Domain{},
			Applier: gitlet.NewApplier(nil),
			Record:  gitlet.MutationRecord{},
			Payload: recordPayload,
			// Migrate is nil: the tables ship in the replicated estate's
			// own migration, so the suite proves the schema that ships.
			Encode:        encodeSuiteRecord,
			Carrying:      carryingSuiteRecord,
			Kinds:         suiteKinds(),
			Rows:          gitlet.NewRows,
			Write:         suiteWrite,
			EncodeTrimmed: gitlet.EncodeTrimmed,
			// WHAT A RECORD DOES WHERE ONE BEFORE IT WAS LOST.
			Lost:    lostRows(),
			History: lostHistory,
			// AND ITS READ INDEX'S BARRIER, which the engine registers for
			// this log: certified to write no row.
			EncodeBarrier: gitlet.EncodeBarrier,
			EncodeGate:    encodeSuiteGate,
		}
	})
}

// suiteAt is every authored instant the suite's records carry.
var suiteAt = time.Unix(1_700_000_000, 0).UTC()

// unreadField is a field a later build reads and this one does not.
const unreadField = "suite.Unread"

// carryingSuiteRecord is a record carrying field, and beside it only the field
// it cannot do without, through the production encoder, which names them. Each
// case is the smallest real write that carries it, on the subject and scope its
// writer uses; a new op's field is a record of that op.
func carryingSuiteRecord(field statelog.VersionedField) ([]byte, error) {
	const repo = "0190f3c4-0000-7000-8000-00000000c0de"
	founder := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "founder"}
	seat := gitlet.Principal{Kind: gitlet.PrincipalAgent, Seat: "dev"}
	routing := func(carrier *types.WorkingFor) gitlet.ChangeRouting {
		return gitlet.ChangeRouting{ChangeID: "0190f3c4-0000-7000-8000-0000000000c1", ChangeRef: "web!1",
			RepoName: "web", Title: "Retry the upload", Actor: "dev", Owner: "cto",
			OwnerKind: gitlet.PartyAgent, Authors: []string{"cto"}, Merged: true, WorkingFor: carrier}
	}
	entry := gitlet.PushEntry{PushID: "push-carrying", Principal: seat, Via: gitlet.ViaEngine, Node: "suite-node",
		Commands:   []gitlet.Command{{Ref: mainRef, Old: oidOf("A"), New: oidOf("B"), Result: gitlet.ResultOK}},
		ReceivedAt: suiteAt, Day: suiteAt.Format(time.DateOnly)}
	const change = "0190f3c4-0000-7000-8000-0000000000c1"
	revise := gitlet.Revise{RepoID: repo, ChangeID: change, N: 1, HeadOID: oidOf("B"), TargetRef: mainRef,
		TargetOID: oidOf("A"), TargetPosition: statelog.Position{Stream: topics.CodeLogStream, Generation: 1, Seq: 2},
		BaseOID: oidOf("A"), BaseTree: oidOf("the tree of A"), HeadTree: oidOf("the tree of B"),
		Touched: []string{"upload/retry.go"}, Node: "suite-node", OwnersDigest: gitlet.OwnersDigest(nil),
		HumanPathsDigest: oidOf("human paths")}
	platform := gitlet.Owner{Kind: gitlet.OwnerUnit, Ref: "Platform"}
	lead := gitlet.Reviewer{Handle: "plat-lead", Kind: gitlet.PartyAgent}
	var (
		op      gitlet.OpKind
		payload any
	)
	subject, scope := gitlet.RepoSubject(repo), gitlet.Scope{gitlet.RepoPath(repo)}
	actor, actorKind, operatorID := "suite-node", gitlet.ActorSystem, ""
	if name, pinned := strings.CutSuffix(field.Name, ".WorkingFor.Grants"); pinned {
		// THE SAME WRITE, its carrier pinned to the grants its turn held.
		none := []iam.Grant{} // an empty pin, which must still be carried
		founder.Grants = &none
		field.Name = name + ".WorkingFor"
	}
	if name, words := strings.CutSuffix(field.Name, ".WorkingFor.WordsOf"); words {
		// THE SAME WRITE, its work come with an outsider's words.
		founder.WordsOf = "email:7d9f2c1e-0b34-4a55-9c11-6f3b2ad01e77"
		field.Name = name + ".WorkingFor"
	}
	switch field.Name {
	case "ChangeRouting.WorkingFor":
		r := routing(founder)
		op, payload = gitlet.OpDequeue, gitlet.Dequeue{RepoID: repo,
			EntryID: "0190f3c4-0000-7000-8000-0000000000e1", Principal: seat, Routing: &r}
	case "PushEntry.Routing.WorkingFor":
		entry.Routing = []gitlet.ChangeRouting{routing(founder)}
		op, payload = gitlet.OpPush, gitlet.PushBatch{RepoID: repo, Pushes: []gitlet.PushEntry{entry}}
	case "Mutation.WorkingFor":
		op, payload = gitlet.OpEnqueue, gitlet.Enqueue{RepoID: repo,
			EntryID: "0190f3c4-0000-7000-8000-0000000000e1", ChangeID: "0190f3c4-0000-7000-8000-0000000000c1",
			TargetRef: mainRef, HeadOID: oidOf("B"), Method: gitlet.MergeMethodMerge, Principal: seat,
			WorkingFor: founder}
	case "PushEntry.WorkingFor":
		entry.WorkingFor = founder
		op, payload = gitlet.OpPush, gitlet.PushBatch{RepoID: repo, Pushes: []gitlet.PushEntry{entry}}
	case "Revise.MeasuredAt":
		revise.MeasuredAt = suiteAt
		op, payload = gitlet.OpRevise, revise
	case "MatchedOwner.Paths":
		revise.RequestedOwners = []gitlet.MatchedOwner{{Owner: platform, Paths: []string{"upload/**"}}}
		op, payload = gitlet.OpRevise, revise
	case "OwnerAsk.Paths":
		revise.Asked = []gitlet.OwnerAsk{{Reviewer: lead, Paths: []string{"upload/**"}}}
		op, payload = gitlet.OpRevise, revise
	case "OwnerAsk.PathsOmitted":
		// A COUNT ALONE, without the globs this build always names beside it, so the record
		// names this field alone.
		revise.Asked = []gitlet.OwnerAsk{{Reviewer: lead, PathsOmitted: 1}}
		op, payload = gitlet.OpRevise, revise
	case "RecordEnvelope.Op viewed":
		key := gitlet.ViewedKey(strings.Repeat("ab", gitlet.ViewedKeyBytes))
		op, payload = gitlet.OpViewed, gitlet.ViewedMarks{Handle: "founder",
			ChangeID: "0190f3c4-0000-7000-8000-0000000000c1", Viewed: []gitlet.ViewedMark{{
				PathDigest: key.PathDigest("a.go"), FileDigest: key.FileDigest("a.go", oidOf("B"), "100644")}}}
		subject, scope = gitlet.PersonSubject("founder"), gitlet.Scope{gitlet.ViewedPath("founder")}
		actor, actorKind, operatorID = "founder", gitlet.ActorOperator, "pat:ada"
	case "RecordEnvelope.Op viewed_key":
		op, payload = gitlet.OpViewedKey, gitlet.ViewedKeyRecord{RepoID: repo,
			Key: gitlet.ViewedKey(strings.Repeat("ab", gitlet.ViewedKeyBytes))}
	case "RecordEnvelope.Op comment_edit", "RecordEnvelope.Op comment_delete":
		const comment = "0190f3c4-0000-7000-8000-0000000000c2"
		op, payload = gitlet.OpCommentEdit, gitlet.CommentEdit{RepoID: repo, ChangeID: change, CommentID: comment,
			By: seat, Body: "Why a minute?"}
		if field.Name == "RecordEnvelope.Op comment_delete" {
			op, payload = gitlet.OpCommentDelete, gitlet.CommentDelete{RepoID: repo, ChangeID: change,
				CommentID: comment, By: seat}
		}
		subject, scope = gitlet.ChangeSubject(change), gitlet.Scope{gitlet.RepoPath(repo), gitlet.ChangePath(change)}
	case "PushEntry.Offered":
		entry.Commands[0].Result, entry.Commands[0].Reason = gitlet.ResultNG, gitlet.RefusalProtectedDirect
		entry.Via, entry.Offered = gitlet.ViaGit, 1
		op, payload = gitlet.OpPush, gitlet.PushBatch{RepoID: repo, Pushes: []gitlet.PushEntry{entry}}
	case "CheckFinished.Tests", "CheckFinished.LogLines", "CheckFinished.TailCut":
		exit := 1
		ended := gitlet.CheckFinished{CheckKey: gitlet.CheckKey{RepoID: repo, OID: oidOf("B"), Target: mainRef,
			Name: "unit", Attempt: 1}, State: gitlet.CheckStateFailed, Reason: gitlet.CheckReasonExit,
			ExitCode: &exit, FinishedAt: suiteAt}
		switch field.Name {
		case "CheckFinished.Tests":
			exit = 0
			ended.State, ended.Tests = gitlet.CheckStatePassed, &gitlet.CheckTests{Total: 214}
		case "CheckFinished.LogLines":
			ended.Tail, ended.LogLines = "FAIL\n", 1201
		default:
			ended.Tail, ended.TailCut = "...ed\n", true
		}
		op, payload = gitlet.OpCheckFinished, ended
		subject, scope = gitlet.ChecksSubject(repo), gitlet.Scope{gitlet.ChecksPath(repo)}
	case "CheckStarted.Required":
		op, payload = gitlet.OpCheckStarted, gitlet.CheckStarted{CheckKey: gitlet.CheckKey{RepoID: repo,
			OID: oidOf("B"), Target: mainRef, Name: "lint", Attempt: 1}, Placement: gitlet.PlacementExternal,
			StartedAt: fleettime.StoredStarted(suiteAt), Required: true}
		subject, scope = gitlet.ChecksSubject(repo), gitlet.Scope{gitlet.ChecksPath(repo)}
	case "CheckFinished.Required":
		op, payload = gitlet.OpCheckFinished, gitlet.CheckFinished{CheckKey: gitlet.CheckKey{RepoID: repo,
			OID: oidOf("B"), Target: mainRef, Name: "lint", Attempt: 1}, State: gitlet.CheckStatePassed,
			Reason: gitlet.CheckReasonReported, Reporter: &ada, Required: true,
			FinishedAt: suiteAt}
		subject, scope = gitlet.ChecksSubject(repo), gitlet.Scope{gitlet.ChecksPath(repo)}
	case "Ejection.Reason checks_undefined":
		op, payload = gitlet.OpEject, gitlet.Eject{RepoID: repo, Entries: []gitlet.Ejection{{
			EntryID: "0190f3c4-0000-7000-8000-0000000000e1", Reason: gitlet.EjectChecksUndefined,
			Checks: []string{"e2e"}}}}
	case "Ejection.TestedIn":
		op, payload = gitlet.OpEject, gitlet.Eject{RepoID: repo, Entries: []gitlet.Ejection{{
			EntryID: "0190f3c4-0000-7000-8000-0000000000e1", Reason: gitlet.EjectCheckFailed, Checks: []string{"e2e"},
			TestedIn: &gitlet.EjectionTrain{CandidateID: "0190f3c4-0000-7000-8000-0000000000d1",
				BaseOID: oidOf("A"), CommitOID: oidOf("M")}}}}
	case "Mutation.TitleFromOutside", "ChangeRouting.TitleFromOutside":
		// A TITLE THAT AN AGENT WROTE AT WORK WITH AN OUTSIDER'S WORDS, and a
		// later record about the change that carries it.
		title := "Send the drawings"
		edit := gitlet.ChangeEdit{RepoID: repo, ChangeID: change, By: gitlet.Principal{Kind: gitlet.PrincipalAgent, Seat: "dev"},
			Title: &title, TitleFromOutside: true}
		if field.Name == "ChangeRouting.TitleFromOutside" {
			edit.TitleFromOutside = false
			edit.Routing = &gitlet.ChangeRouting{ChangeID: change, RepoName: "web", Title: title, TitleFromOutside: true}
		}
		op, payload = gitlet.OpChangeEdit, edit
	case "ChangeOption.TitleFromOutside", "PushEntry.Routing.TitleFromOutside":
		// THE SAME OF A CHANGE THAT A PUSH OPENS.
		entry.Commands = []gitlet.Command{{Ref: "refs/heads/feature", Old: gitlet.ZeroOID, New: oidOf("B"),
			Result: gitlet.ResultOK}}
		if field.Name == "ChangeOption.TitleFromOutside" {
			entry.Change = &gitlet.ChangeOption{Target: mainRef, Title: "Send the drawings", TitleFromOutside: true}
		} else {
			entry.Routing = []gitlet.ChangeRouting{{ChangeID: change, RepoName: "web", Title: "Send the drawings",
				TitleFromOutside: true}}
		}
		op, payload = gitlet.OpPush, gitlet.PushBatch{RepoID: repo, Pushes: []gitlet.PushEntry{entry}}
	case "ChangeOption.Reverts":
		// A REVERT'S PUSH: its new branch opens the change that reverts change 1.
		entry.Commands = []gitlet.Command{{Ref: "refs/heads/revert-1", Old: gitlet.ZeroOID, New: oidOf("B"),
			Result: gitlet.ResultOK}}
		entry.Change = &gitlet.ChangeOption{Target: mainRef, Title: "Revert web!1", Reverts: 1}
		op, payload = gitlet.OpPush, gitlet.PushBatch{RepoID: repo, Pushes: []gitlet.PushEntry{entry}}
	default:
		return nil, fmt.Errorf("no suite record carries %s: add one here with its row", field.Name)
	}
	// A revise is on its change's subject, scoped to the repository and the change, as the writer's is.
	if op == gitlet.OpRevise {
		subject, scope = gitlet.ChangeSubject(change), gitlet.Scope{gitlet.RepoPath(repo), gitlet.ChangePath(change)}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return gitlet.Encode(gitlet.MutationRecord{
		RecordEnvelope: gitlet.RecordEnvelope{
			OpID: "suite-carrying", Subject: subject, Op: op, CreatedAt: suiteAt,
			Gen: 1, Writer: "suite-node", Scope: scope,
		},
		Mutation: body, Actor: actor, ActorKind: actorKind, OperatorID: operatorID,
	})
}

// suiteSettings are a declared repository's settings, as a reconcile hands
// them over.
func suiteSettings() gitlet.RepoSettings {
	return gitlet.RepoSettings{
		ManagedBy: gitlet.ManagedConfig, Kind: gitlet.RepoProject,
		Owner:      gitlet.Owner{Kind: gitlet.OwnerUnit, Ref: "ENG"},
		Visibility: gitlet.VisibilityCompany, Search: gitlet.SearchIndexed, DefaultBranch: "main",
		Protections: []gitlet.Protection{
			{PushRule: gitlet.PushRule{Pattern: "refs/heads/main", DirectPush: gitlet.DirectPersons}},
		},
	}
}

// suiteWrite publishes through the domain's lifecycle store, which reaches the
// builder every write path shares ([gitlet.Store] and the committer alike),
// where the framework's stamp is kept or lost: the activation's fence, then a
// seat's scratch repository's create, rename, settings change, a turn's hold
// with every field at its bound (Seen at the create, as a turn's is at its
// read), and, the clock past gitlet.RedirectWindow, the old name's release
// (Store.ReleaseName). That apply frees nothing, the broker stamping it seconds
// after the rename, but its stamp is the builder's. A ref hold is left out:
// only a push makes the branch row it holds, and suitePush carries the
// committer's records. Each step decides from the rows the ones before made,
// so every request must be answered applied.
func suiteWrite(ctx context.Context, pub *statelog.Publisher, db store.ReplicatedReader) error {
	now := suiteAt
	s, err := gitlet.NewStore(gitlet.StoreOptions{Publisher: pub, DB: db, NodeID: "suite-node",
		Now:       func() time.Time { return now },
		SeatRules: func() (gitlet.SeatRules, bool) { return gitlet.SeatRules{Roster: testChart()}, true },
		Policy:    func() gitlet.LifecyclePolicy { return gitlet.ScratchOf(config.Code{}) },
	})
	if err != nil {
		return err
	}
	if _, err = s.Activate(ctx, suiteAt); err != nil {
		return err
	}
	dev := gitlet.Principal{Kind: gitlet.PrincipalAgent, Seat: "dev"}
	ask := func(what string, req gitlet.LifecycleRequest) (gitlet.LifecycleResult, error) {
		req.OpID, req.Actor = statelog.NewOpID(time.Now(), "code_suite"), dev
		res, err := s.Lifecycle(ctx, req)
		switch {
		case err != nil:
			return res, fmt.Errorf("the suite's %s: %w", what, err)
		case res.Refusal != "":
			return res, fmt.Errorf("the suite's %s was refused %s: %s", what, res.Refusal, res.Detail)
		case res.Outcome != statelog.OutcomeApplied:
			return res, fmt.Errorf("the suite's %s was answered %q, not applied", what, res.Outcome)
		}
		return res, nil
	}
	made, err := ask("scratch create", gitlet.LifecycleRequest{Kind: gitlet.LifecycleCreate, Name: "dev.suite",
		Create: &gitlet.RepoSettings{ManagedBy: gitlet.ManagedTools, Kind: gitlet.RepoScratch,
			Owner: gitlet.Owner{Kind: gitlet.OwnerSeat, Ref: "dev"}, Visibility: gitlet.VisibilityCompany,
			Search: gitlet.SearchGrep, DefaultBranch: "main"}})
	if err != nil {
		return err
	}
	id := made.Repo.ID
	if _, err = ask("rename", gitlet.LifecycleRequest{Kind: gitlet.LifecycleRename, RepoID: id,
		Name: "dev.suite-renamed"}); err != nil {
		return err
	}
	description := "the suite's scratch repository"
	if _, err = ask("settings change", gitlet.LifecycleRequest{Kind: gitlet.LifecycleSettings, RepoID: id,
		Change: &gitlet.RepoChange{Description: &description}}); err != nil {
		return err
	}
	if _, err = ask("hold", gitlet.LifecycleRequest{Kind: gitlet.LifecycleHold, RepoID: id,
		TurnID: strings.Repeat("t", gitlet.MaxProvenanceBytes), Seen: made.Position}); err != nil {
		return err
	}
	now = suiteAt.Add(gitlet.RedirectWindow + time.Hour)
	switch released, err := s.ReleaseName(ctx, "dev.suite", id); {
	case err != nil:
		return fmt.Errorf("the suite's release of the old name: %w", err)
	case !released:
		return errors.New("the suite's release of the old name published no record, its clock past " +
			"gitlet.RedirectWindow")
	}
	return nil
}

// suiteKinds is every kind, derived from the enum rather than typed again.
func suiteKinds() []string {
	out := make([]string, 0, len(gitlet.ObjectKinds))
	for _, k := range gitlet.ObjectKinds {
		out = append(out, string(k))
	}
	return out
}

// oidOf is a deterministic object id for a fixture.
func oidOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:40]
}

// keyOf is a DETERMINISTIC object key for a fixture: a version 7 key whose
// random half is the fixture's own digest, so two runs name one object alike.
//
// It panics on a key the store would refuse, which is a fixture's bug rather
// than a case: the shape is fixed and only the digest varies.
func keyOf(s string) objstore.Key {
	sum := sha256.Sum256([]byte(s))
	k, err := objstore.ParseKey("0190f3c4-5b6a-7c8d-9e0f-" + hex.EncodeToString(sum[:])[:12])
	if err != nil {
		panic("a fixture key for " + s + ": " + err.Error())
	}
	return k
}

// suitePack is a pack of one object that lays out a bundle (D16): the pack's
// header and trailer, its index and its reverse index — the record a push's
// proposal would admit.
func suitePack(id string) *gitlet.PackRef {
	return &gitlet.PackRef{
		PackID: "push-" + id, Object: keyOf(id), Hash: objstore.HashOf([]byte(id)),
		Size:         32 + gitlet.IndexBytesFor(1) + gitlet.ReverseBytesFor(1),
		IndexBytes:   gitlet.IndexBytesFor(1),
		ReverseBytes: gitlet.ReverseBytesFor(1),
		GitChecksum:  oidOf("pack" + id), Objects: 1,
	}
}

// suitePush is four pushes of id: a person's of main with its pack, by git; a
// seat's of a branch in its namespace, built by the engine, its run carrying
// every field at its bound; the seat's coding box's, by git, whose run also
// names the executor's launch UUID and its harness at its bound; and the ref
// lifecycle's expiry of the first seat branch, by the system, its row keeping
// the deleted commit (Old). Both seat pushes count on the suite instant's
// company day (code_seat_days), so the suite compares every push-row column
// and that count. Whom a seat's push was made for is left out: it is a versioned
// field, which the suite's base record carries none of, and
// TestACodeRowKeepsWhomItsWriteWasMadeFor replays it.
func suitePush(id string) gitlet.PushBatch {
	bound := strings.Repeat("r", gitlet.MaxProvenanceBytes)
	return gitlet.PushBatch{RepoID: id, Pushes: []gitlet.PushEntry{{
		PushID: "push-" + id,
		Principal: gitlet.Principal{
			Kind: gitlet.PrincipalOperator, OperatorID: "op-suite", Seat: "suite",
		},
		Via:  gitlet.ViaGit,
		Node: "suite-node",
		Commands: []gitlet.Command{{
			Ref: "refs/heads/main", Old: gitlet.ZeroOID, New: oidOf(id), Result: gitlet.ResultOK,
		}},
		Pack:       suitePack(id),
		ReceivedAt: suiteAt,
	}, {
		PushID: "push-seat-" + id,
		Principal: gitlet.Principal{Kind: gitlet.PrincipalAgent, Seat: "suite-seat",
			Run: gitlet.RunProvenance{TurnID: bound, WorkBackend: bound, WorkKey: bound, Model: bound}},
		Via:  gitlet.ViaEngine,
		Node: "suite-node",
		Commands: []gitlet.Command{{
			Ref: "refs/heads/seats/suite-seat/work", Old: gitlet.ZeroOID, New: oidOf("seat" + id),
			Result: gitlet.ResultOK,
		}},
		Pack:       suitePack("seat-" + id),
		ReceivedAt: suiteAt,
		Day:        suiteAt.Format(time.DateOnly),
	}, {
		PushID: "push-box-" + id,
		Principal: gitlet.Principal{Kind: gitlet.PrincipalAgent, Seat: "suite-seat",
			Run: gitlet.RunProvenance{TurnID: bound, WorkBackend: bound, WorkKey: bound, Model: bound,
				RunID: "3f1c2b4a-5d6e-4f70-8a9b-0c1d2e3f4a5b", Harness: bound}},
		Via:  gitlet.ViaGit,
		Node: "suite-node",
		Commands: []gitlet.Command{{
			Ref: "refs/heads/seats/suite-seat/box", Old: gitlet.ZeroOID, New: oidOf("box" + id),
			Result: gitlet.ResultOK,
		}},
		Pack:       suitePack("box-" + id),
		ReceivedAt: suiteAt,
		Day:        suiteAt.Format(time.DateOnly),
	}, {
		PushID:    "push-expiry-" + id,
		Principal: gitlet.Principal{Kind: gitlet.PrincipalSystem},
		Via:       gitlet.ViaExpiry,
		Node:      "suite-node",
		Commands: []gitlet.Command{{
			Ref: "refs/heads/seats/suite-seat/work", Old: oidOf("seat" + id), New: gitlet.ZeroOID,
			Result: gitlet.ResultOK,
		}},
		ReceivedAt: suiteAt,
	}}}
}

// suitePayload is one valid (subject, op, payload, scope) per kind.
//
// The suite publishes the FIRST THREE kinds a candidate declares, twice each,
// in order, so name, repository and eviction lead as a real sequence: the
// create makes the repository the push then lands on, where a push on a
// repository no create made would certify a no-op.
func suitePayload(kind gitlet.ObjectKind, id string) (gitlet.Subject, gitlet.OpKind, any, gitlet.Scope) {
	switch kind {
	case gitlet.KindName:
		return gitlet.NameSubject(id), gitlet.OpCreate,
			gitlet.CreateRepo{RepoID: id, Name: id, Settings: suiteSettings()},
			gitlet.Scope{gitlet.NamePath(gitlet.NameToken(id)), gitlet.RepoPath(id)}
	case gitlet.KindRepo:
		return gitlet.RepoSubject(id), gitlet.OpPush, suitePush(id), gitlet.Scope{gitlet.RepoPath(id)}
	case gitlet.KindEviction:
		return gitlet.EvictionSubject(id), gitlet.OpEviction, gateSuiteEviction(id, false),
			gitlet.Scope{gitlet.DomainPath()}
	case gitlet.KindGeneration:
		return gitlet.GenerationSubject(2), gitlet.OpGeneration, gitlet.Generation{
			Generation: 2, By: "suite", StreamCreatedAt: suiteAt,
		}, gitlet.Scope{gitlet.DomainPath()}
	case gitlet.KindCompany:
		return gitlet.CompanySubject(), gitlet.OpActivate,
			gitlet.Activated{ConfigEpoch: suiteAt.UnixMicro()}, gitlet.Scope{gitlet.ActivationPath()}
	case gitlet.KindBarrier:
		return gitlet.BarrierSubject(), gitlet.OpBarrier, nil, gitlet.Scope{statelog.FrameworkScope}
	case gitlet.KindTrimmed:
		return gitlet.Subject{Kind: gitlet.KindTrimmed, ID: id}, gitlet.OpTrimmed, nil,
			gitlet.Scope{statelog.FrameworkScope}
	case gitlet.KindChecks:
		// A TIP'S CHECK QUEUED on the repository's checks subject, which the
		// deletion gate reads the repository off: a purged repository's
		// late check record writes nothing.
		return gitlet.ChecksSubject(id), gitlet.OpCheckQueued, gitlet.CheckQueued{
			CheckKey: gitlet.CheckKey{RepoID: id, OID: oidOf(id), Target: mainRef, Name: "unit", Attempt: 1},
			Purpose:  gitlet.PurposeTip, Reason: gitlet.QueueDispatch,
			Def:      &gitlet.CheckDef{Name: "unit", Run: "make test", TimeoutSeconds: 600},
			QueuedAt: suiteAt,
		}, gitlet.Scope{gitlet.ChecksPath(id)}
	case gitlet.KindPerson:
		// A PERSON'S MARK, on their own subject: read through a position on
		// the code log, which names no notice and so carries no positions.
		through := statelog.Position{Stream: topics.CodeLogStream, Generation: 1, Seq: 1}
		return gitlet.PersonSubject(id), gitlet.OpMarks, gitlet.PersonMarks{Handle: id,
			Gesture: gitlet.MarkGesture{ReadThrough: &through}}, gitlet.Scope{gitlet.PersonPath(id)}
	}
	return gitlet.Subject{Kind: kind, ID: id}, gitlet.OpCreate, nil, gitlet.Scope{gitlet.DomainPath()}
}

// encodeSuiteRecord builds one valid record of each kind stating it needs
// needs — including a field this build does not read, which is exactly what a
// newer peer publishes and what this build has to retain.
func encodeSuiteRecord(kind, id, opID string, needs []string) ([]byte, error) {
	subject, op, payload, scope := suitePayload(gitlet.ObjectKind(kind), id)
	rec := gitlet.MutationRecord{
		RecordEnvelope: gitlet.RecordEnvelope{
			Needs: needs, OpID: opID, Subject: subject, Op: op, CreatedAt: suiteAt,
			Gen: 1, Writer: "suite-node", Scope: scope,
		},
		Actor: "suite", ActorKind: gitlet.ActorSystem,
	}
	if payload != nil {
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		rec.Mutation = body
	}
	return gitlet.Encode(rec)
}

// encodeSuiteGate is the eviction record a peer's store publishes onto this
// log — or, with readmit, the inverse commit that takes the node back.
func encodeSuiteGate(node string, readmit bool) ([]byte, error) {
	opID := "suite-evict-" + node
	if readmit {
		opID = "suite-readmit-" + node
	}
	return gateSuiteRecord(gitlet.EvictionSubject(node), gitlet.OpEviction, "suite-peer", opID,
		gateSuiteEviction(node, readmit), gitlet.Scope{gitlet.DomainPath()})
}

// THE CODE DOMAIN'S GATE READER KEEPS THE RULE EVERY READER SHARES, certified
// by the one family that certifies the tracker's and the knowledge base's: a
// reader tested against its own idea of the rule drifts (one came to answer
// the eviction before the deletion).
func TestTheCodeGateReaderKeepsTheSharedRule(t *testing.T) {
	t.Parallel()
	statelogtest.RunGates(t, func(t *testing.T) statelogtest.GateCandidate {
		return statelogtest.GateCandidate{
			Candidate: statelogtest.Candidate{
				Domain:  gitlet.Domain{},
				Applier: gitlet.NewApplier(nil),
				Encode:  encodeSuiteRecord,
				Kinds:   suiteKinds(),
			},
			Reader:       func(db store.ReplicatedReader) statelog.Gates { return gitlet.NewGates(db) },
			Kind:         string(gitlet.KindRepo),
			SubjectKinds: suiteKinds(),
			// A UNIT REPOSITORY, so the family's deferrals and replays carry
			// the narrow visibility a row must keep whatever the order...
			Create: func(id, writer, opID string) ([]byte, error) {
				subject, op, payload, scope := suitePayload(gitlet.KindName, id)
				create := payload.(gitlet.CreateRepo)
				create.Settings.Visibility = gitlet.VisibilityUnit
				return gateSuiteRecord(subject, op, writer, opID, create, scope)
			},
			// AN ORDINARY WRITE ON THE REPOSITORY'S OWN SUBJECT — and
			// one that widens it to the company, so a settings record
			// moving the visibility goes through every gate too.
			Write: func(id, writer, opID string) ([]byte, error) {
				settings := suiteSettings()
				settings.Description = opID
				return gateSuiteRecord(gitlet.RepoSubject(id), gitlet.OpSettings, writer, opID,
					gitlet.SettingsRecord{RepoID: id, Settings: settings},
					gitlet.Scope{gitlet.RepoPath(id)})
			},
			// A PURGE OF AN ACTIVE REPOSITORY is the applier's ordinary
			// case: it is applied whatever the status.
			Purge: func(id, writer, opID string) ([]byte, error) {
				return gateSuiteRecord(gitlet.RepoSubject(id), gitlet.OpPurge, writer, opID,
					gitlet.Purge{RepoID: id, Name: id, Reason: "the gate suite"},
					gitlet.Scope{gitlet.NamePath(gitlet.NameToken(id)), gitlet.RepoPath(id)})
			},
			Evict: func(node, writer, opID string) ([]byte, error) {
				return gateSuiteRecord(gitlet.EvictionSubject(node), gitlet.OpEviction, writer, opID,
					gateSuiteEviction(node, false), gitlet.Scope{gitlet.DomainPath()})
			},
			Readmit: func(node, writer, opID string) ([]byte, error) {
				return gateSuiteRecord(gitlet.EvictionSubject(node), gitlet.OpEviction, writer, opID,
					gateSuiteEviction(node, true), gitlet.Scope{gitlet.DomainPath()})
			},
			// A COMMENT ON ONE OF THE REPOSITORY'S CHANGES, on the change's
			// own subject, which names the change and never the repository:
			// both the applier and the reader take the repository off the
			// record's scope, so a reader handed no body cannot keep the
			// rule for it.
			About: func(id, writer, opID string) (statelog.Subject, []byte, error) {
				change := "change-of-" + id
				body, err := gateSuiteRecord(gitlet.ChangeSubject(change), gitlet.OpComment, writer, opID,
					gitlet.Comment{RepoID: id, ChangeID: change, CommentID: opID, ThreadID: opID,
						By: gitlet.Principal{Kind: gitlet.PrincipalAgent, Seat: "suite-seat"}, Body: "About it."},
					gitlet.Scope{gitlet.RepoPath(id), gitlet.ChangePath(change)})
				return statelog.Subject{Kind: string(gitlet.KindChange), ID: change}, body, err
			},
		}
	})
}

// gateSuiteRecord is one record the gate family applies, written by writer.
func gateSuiteRecord(subject gitlet.Subject, op gitlet.OpKind, writer, opID string,
	payload any, scope gitlet.Scope) ([]byte, error) {

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return gitlet.Encode(gitlet.MutationRecord{
		RecordEnvelope: gitlet.RecordEnvelope{
			OpID: opID, Subject: subject, Op: op,
			CreatedAt: suiteAt, Gen: 1, Writer: writer, Scope: scope,
		},
		Mutation: body, Actor: "suite", ActorKind: gitlet.ActorSystem,
	})
}

// gateSuiteEviction is an eviction of node, or its readmission.
func gateSuiteEviction(node string, readmitted bool) gitlet.Eviction {
	return gitlet.Eviction{
		NodeID: node, EvictedBy: "suite",
		EvictedAt: suiteAt, Readmitted: readmitted,
	}
}

// recordPayload is the zero value of what a record of (kind, op) carries, off the
// domain's own decoder.
func recordPayload(kind, op string) (any, error) {
	return gitlet.DecodeMutation(gitlet.MutationRecord{
		RecordEnvelope: gitlet.RecordEnvelope{
			Subject: gitlet.Subject{Kind: gitlet.ObjectKind(kind)}, Op: gitlet.OpKind(op),
		},
		Mutation: []byte(`{}`),
	})
}
