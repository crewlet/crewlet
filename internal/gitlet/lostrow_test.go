package gitlet_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
)

// repoOps is every op a repository's own subject takes, its purge last.
func repoOps() (out []gitlet.OpKind) {
	for _, op := range gitlet.OpKinds {
		if _, err := recordPayload(string(gitlet.KindRepo), string(op)); err == nil && op != gitlet.OpPurge {
			out = append(out, op)
		}
	}
	return append(out, gitlet.OpPurge)
}

// lostRows is what each record of this log does where something before it was lost. The repository is
// shown by [lostHistory]; what else a record names was read off its apply.
func lostRows() (out []statelogtest.Lost) {
	const create, push = "name/create", "repo/push"
	add := func(record string, answer statelogtest.LostAnswer, why string, without ...string) {
		out = append(out, statelogtest.Lost{Record: record, Without: without, Answer: answer, Why: why, Read: true})
	}
	for _, op := range repoOps() {
		if op != gitlet.OpPurge {
			out = append(out, statelogtest.Lost{Record: "repo/" + string(op), Without: []string{create}, Answer: statelogtest.LeftOut})
		}
	}
	out = append(out, statelogtest.Lost{Record: "repo/purge", Without: []string{create}, Answer: statelogtest.Applies,
		Why: "the marker is written all the same, and it keeps the repository out"})

	stands := func(record gitlet.OpKind, without ...string) {
		out = append(out, statelogtest.Lost{Record: "repo/" + string(record), Without: without, Answer: statelogtest.Applies,
			Why: "it changes its own part, and the rest of the repository, and what counts it, is as the rows have it"})
	}
	const deleted, restored, swept = "repo/delete", "repo/restore", "repo/retire_sweep"
	stands(gitlet.OpDelete, create)
	stands(gitlet.OpRestore, create, deleted)
	stands(gitlet.OpRetireSweep, deleted, restored)
	stands(gitlet.OpPurge, restored)
	for _, op := range []gitlet.OpKind{gitlet.OpExpungeRequest, gitlet.OpExpungeCommit, gitlet.OpExpungeScan,
		gitlet.OpViewedKey, gitlet.OpCandidate, gitlet.OpEject, gitlet.OpQueueSweep} {
		stands(op, restored, swept, "repo/expunge_request", "repo/expunge_begin", "repo/expunge_commit", "repo/expunge_scan",
			"repo/viewed_key", "repo/candidate", "repo/eject")
	}

	nothing := "it changes the row that is there, and writes nothing where there is none"
	out = append(out, statelogtest.Lost{Record: create, Without: []string{create}, Answer: statelogtest.Applies,
		Why: "it counts itself among the repositories that are there"})
	add(create, statelogtest.Applies, "a name that a lost record freed is still held, so the repository isn't made, and "+
		"what builds on it is left out", "name/release_name", "name/rename", "repo/purge")
	add("name/rename", statelogtest.Applies, nothing, create)
	add("name/release_name", statelogtest.Applies, nothing, create)

	add(push, statelogtest.WritesHalf, "the ref moves to a tip whose objects may have gone with the lost pack", push)
	add("repo/mirror_sync", statelogtest.WritesHalf, "the ref moves to a tip whose objects may have gone with the lost pack", push)
	add("repo/compact", statelogtest.WritesHalf, "a layer names the packs it covers, and the lost one has no row", push)
	add("repo/purge", statelogtest.WritesHalf, "it releases the name it says, and the one before the lost rename stays held",
		"name/rename")
	add("repo/settings", statelogtest.Applies, "an older activation's settings stand until the next one", "company/activate")

	conversation := []string{"repo/change_open"}
	for _, op := range []gitlet.OpKind{gitlet.OpReviewers, gitlet.OpComment, gitlet.OpThreadResolve, gitlet.OpCommentEdit,
		gitlet.OpCommentDelete, gitlet.OpReview, gitlet.OpFindingResolve, gitlet.OpRevise, gitlet.OpMergeability,
		gitlet.OpMergeabilityKept, gitlet.OpAsks} {
		add("change/"+string(op), statelogtest.Applies, "nothing is written about a change that isn't there", conversation...)
	}
	add("change/comment", statelogtest.WritesHalf, "a reply without what it answers", "change/comment", "change/review")
	add("change/review", statelogtest.WritesHalf, "a review of a revision that isn't there", push)
	add("change/revise", statelogtest.WritesHalf, "facts of a revision that isn't there", push)
	add("change/mergeability", statelogtest.WritesHalf, "whether a revision that isn't there can be merged", push)

	for _, op := range gitlet.CheckOps() {
		if op == gitlet.OpChecksSweep {
			add("checks/"+string(op), statelogtest.Applies, "it deletes what is there", create)
			continue
		}
		add("checks/"+string(op), statelogtest.WritesHalf, "a check of a repository that isn't there", create)
	}
	for _, op := range []gitlet.OpKind{gitlet.OpCheckStarted, gitlet.OpCheckFinished} {
		add("checks/"+string(op), statelogtest.WritesHalf, "a check without its definition", "checks/check_queued")
	}
	add("person/marks", statelogtest.Applies, "the mark is laid over the older ones", "person/marks")
	add("person/viewed", statelogtest.WritesHalf, "files marked under a key that isn't there match nothing", "repo/viewed_key")
	return slices.Concat(out, statelogtest.LostFramework(), statelogtest.NothingLost("company/activate"))
}

// lostHistory is one repository, a record of every op on it, which says only which it is about, and a second
// one's end.
func lostHistory() ([][]byte, error) {
	const kept, purged = "repo-kept", "repo-purged"
	var records []gitlet.MutationRecord
	about := func(subject gitlet.Subject, op gitlet.OpKind, payload any, scope gitlet.Scope) error {
		body, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		records = append(records, gitlet.MutationRecord{RecordEnvelope: gitlet.RecordEnvelope{
			OpID: fmt.Sprintf("op-lost-%d", len(records)), Subject: subject, Op: op, CreatedAt: suiteAt, Gen: 1,
			Writer: "suite-node", Scope: scope}, Mutation: body, Actor: "suite", ActorKind: gitlet.ActorSystem})
		return nil
	}
	for _, id := range []string{kept, purged} {
		subject, op, payload, scope := suitePayload(gitlet.KindName, id)
		if err := about(subject, op, payload, scope); err != nil {
			return nil, err
		}
	}
	for _, op := range repoOps() {
		id := kept
		if op == gitlet.OpPurge {
			id = purged
		}
		payload := map[string]any{"repo_id": id}
		switch op {
		case gitlet.OpRestore:
			payload["settings"] = suiteSettings()
		case gitlet.OpRetireSweep:
			payload["through"] = statelog.Position{Stream: topics.CodeLogStream, Generation: 1, Seq: 1}
		case gitlet.OpCandidate, gitlet.OpLand, gitlet.OpGreen, gitlet.OpBroken:
			payload["base_oid"], payload["oid"] = gitlet.ZeroOID, gitlet.ZeroOID
			if op == gitlet.OpLand {
				payload["entries"] = []gitlet.LandEntry{{EntryID: "entry-lost", ChangeID: "change-lost"}}
			}
		case gitlet.OpViewedKey:
			payload["key"] = strings.Repeat("0a", gitlet.ViewedKeyBytes)
		}
		if err := about(gitlet.RepoSubject(id), op, payload, gitlet.Scope{gitlet.RepoPath(id)}); err != nil {
			return nil, err
		}
	}
	return statelogtest.EncodedHistory(records, gitlet.Encode, encodeSuiteRecord, gitlet.KindEviction, gitlet.KindGeneration,
		gitlet.KindBarrier, gitlet.KindTrimmed)
}
