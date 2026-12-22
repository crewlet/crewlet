package gitlet

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
)

// A CODE ROW KEEPS A FAULTY PIN AS A STRANGER'S (ADR-0109): the engine reads
// whom a push, a change, a merge or an enqueue was made for back off its row, so a pin
// no turn holds (types.WorkingFor.PinFault) is kept as nobody the company
// knows, and a good one as it came. Each write is applied and its row read.
// Mutation: keep any of these records' carriers as it came, and the faulty pin
// reaches its row.
func TestACodeRowKeepsAFaultyPinAsAStrangers(t *testing.T) {
	t.Parallel()
	const repo, main, source, back = "repo-a", "refs/heads/main", "refs/heads/change", "refs/heads/back"
	faulty := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada", Grants: &[]iam.Grant{iam.GrantAdmin}}
	pinned := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada", Grants: &[]iam.Grant{iam.GrantGitlet}}
	dev := Principal{Kind: PrincipalAgent, Seat: "dev",
		Run: RunProvenance{TurnID: "0192f00d-0000-7000-8000-000000000001"}}
	id := func(n int) string { return fmt.Sprintf("0192f6c1-0000-7000-8000-%012d", n) }
	for name, c := range map[string]struct{ carrier, want *types.WorkingFor }{
		"a faulty pin": {faulty, &types.WorkingFor{Kind: types.WorkingForStranger}},
		"a good pin":   {pinned, pinned},
	} {
		moved := pushEntry(id(2), move(source, oid("B"), oid("C")))
		moved.Principal, moved.Via, moved.Day, moved.WorkingFor = dev, ViaEngine, "2031-04-02", c.carrier
		e := openApplyEstate(t)
		e.apply(create(t, repo, "a"),
			pushOf(t, repo, pushEntry(id(1), move(main, ZeroOID, oid("A")), move(source, ZeroOID, oid("B")),
				move(back, ZeroOID, oid("D")))),
			rec(t, RepoSubject(repo), OpChangeOpen, Scope{RepoPath(repo)}, ChangeOpen{RepoID: repo, ChangeID: id(3),
				SourceRef: source, TargetRef: main, Head: oid("B"), Title: "Retry the upload", Owner: dev,
				WorkingFor: c.carrier}),
			pushOf(t, repo, moved),
			rec(t, RepoSubject(repo), OpEnqueue, Scope{RepoPath(repo)}, Enqueue{RepoID: repo, EntryID: id(4),
				ChangeID: id(3), TargetRef: main, HeadOID: oid("C"), Method: MergeMethodMerge, Principal: dev,
				WorkingFor: c.carrier}),
			// A CHANGE OF ITS OWN reopened where its source moved, then merged.
			rec(t, RepoSubject(repo), OpChangeOpen, Scope{RepoPath(repo)}, ChangeOpen{RepoID: repo, ChangeID: id(5),
				SourceRef: back, TargetRef: main, Head: oid("D"), Title: "Cap the upload", Owner: dev}),
			rec(t, RepoSubject(repo), OpChangeClose, Scope{RepoPath(repo)}, ChangeClose{RepoID: repo,
				ChangeID: id(5), By: dev}),
			rec(t, RepoSubject(repo), OpChangeReopen, Scope{RepoPath(repo)}, ChangeReopen{RepoID: repo,
				ChangeID: id(5), By: dev, Head: oid("E"), WorkingFor: c.carrier}),
			rec(t, RepoSubject(repo), OpMerge, Scope{RepoPath(repo)}, Merge{RepoID: repo, MergeID: id(6),
				ChangeID: id(5), Method: MergeMethodMerge, TargetRef: main, BaseOID: oid("A"), HeadOID: oid("E"),
				CommitOID: oid("F"), Pack: packOf(id(6)), Node: "git-a", ReceivedAt: applyClock, Principal: dev,
				WorkingFor: c.carrier}))
		body, err := json.Marshal(c.want)
		if err != nil {
			t.Fatal(err)
		}
		want := sql.NullString{String: string(body), Valid: true}
		for _, row := range []struct {
			what, query string
			args        []any
		}{
			{"the open's revision", `SELECT working_for FROM code_revisions WHERE change_id = ? AND n = ?`,
				[]any{id(3), 1}},
			{"the push's row", `SELECT working_for FROM code_pushes WHERE push_id = ?`, []any{id(2)}},
			{"the enqueue's entry", `SELECT working_for FROM code_queue WHERE repo_id = ? AND entry_id = ?`,
				[]any{repo, id(4)}},
			{"the reopen's revision", `SELECT working_for FROM code_revisions WHERE change_id = ? AND n = ?`,
				[]any{id(5), 2}},
			{"the merge's push row", `SELECT working_for FROM code_pushes WHERE push_id = ?`, []any{id(6)}},
		} {
			if got := e.carrierIn(row.query, row.args...); got != want {
				t.Errorf("%s: %s keeps %+v, want %+v", name, row.what, got, want)
			}
		}
	}
}
