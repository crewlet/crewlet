package gitlet_test

import (
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/statelog"
)

// linearizable is a reader of n's rows that serves a linearizable read: its
// barrier is appended through a read index on n's log, and n's applier
// reaches it inside the read's wait.
func (n *node) linearizable() *gitlet.Reader {
	n.t.Helper()
	index, err := statelog.NewReadIndex(gitlet.Domain{}, gitlet.Domain{}.Stream(), n.log, n.log.Members,
		testSigner(n.t), n.reserve, gitlet.EncodeBarrier, func() uint32 { return 0 }, nil)
	if err != nil {
		n.t.Fatalf("build the read index: %v", err)
	}
	authority, err := statelog.NewReader(statelog.ReaderDeps{
		Domain: gitlet.Domain{}, Spec: gitlet.Domain{}.Stream(), Mode: statelog.ModeNormal,
		DB: n.db, Index: index, Waiter: n.waiter,
		Health: func() (statelog.Health, error) {
			at := n.waiter.Reached()
			behind, first, floor := uint64(0), uint64(1), uint64(0)
			return statelog.Health{Position: at, AppliedThrough: at.Seq, Drained: true,
				Floor: statelog.Floor{State: statelog.FloorOK, ReadAt: time.Now()},
				Lag:   &behind, FirstSeq: &first, TrimFloor: &floor}, nil
		},
		Drain: func() float64 { return 2000 },
	})
	if err != nil {
		n.t.Fatalf("build the read authority: %v", err)
	}
	reader, err := gitlet.NewReader(gitlet.ReaderOptions{Log: authority})
	if err != nil {
		n.t.Fatalf("build the reader: %v", err)
	}
	return reader
}

// A REPOSITORY'S STATUS IS READ BY ITS ID UNTIL ITS PURGE ENDS, AND NOT AFTER:
// a deleted one answers deleted (a restore brings back the same id), and once
// purged it is left out, as an id the log never held is. A read past the bound
// is refused, never cut short.
//
// Mutation: read only live repositories, or keep a purged one's row, and this
// goes red.
func TestARepositorysStatusIsReadByIdUntilItsPurgeEnds(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	gone := n.ensure("app", described("one"), t1).RepoID
	kept := n.ensure("web", described("two"), t1).RepoID
	never := uuid.Must(uuid.NewV7()).String()
	reader := n.linearizable()
	read := func() map[string]gitlet.RepoStatus {
		t.Helper()
		got, err := reader.RepoStatusesOf(t.Context(), gitlet.RepoStatusQuery{IDs: []string{gone, kept, never}})
		if err != nil {
			t.Fatalf("RepoStatusesOf: %v", err)
		}
		return got
	}

	n.deleteAt(gone, harnessAt.Add(-2*keep))
	want := map[string]gitlet.RepoStatus{gone: gitlet.RepoStatusDeleted, kept: gitlet.RepoStatusActive}
	if got := read(); !maps.Equal(got, want) {
		t.Errorf("before the purge the statuses read %v, want %v", got, want)
	}
	n.purgeNow(gone)
	want = map[string]gitlet.RepoStatus{kept: gitlet.RepoStatusActive}
	if got := read(); !maps.Equal(got, want) {
		t.Errorf("after the purge the statuses read %v, want %v", got, want)
	}

	if got, err := reader.RepoStatusesOf(t.Context(), gitlet.RepoStatusQuery{}); err != nil || len(got) != 0 {
		t.Errorf("no repository named reads %v, %v; want nothing", got, err)
	}
	past := make([]string, gitlet.MaxRepoStatusIDs+1)
	for i := range past {
		past[i] = kept
	}
	if _, err := reader.RepoStatusesOf(t.Context(), gitlet.RepoStatusQuery{IDs: past}); !errors.Is(err,
		gitlet.ErrInvalid) {
		t.Errorf("a read past %d ids answered %v, want it refused", gitlet.MaxRepoStatusIDs, err)
	}
}

// A REPOSITORY ANOTHER NODE CREATED IS NEVER READ AS GONE: the read waits for
// this node to apply everything the log held when it was asked, so a caller
// deciding from an id the answer leaves out decides from Gitlet's last word,
// never from a copy behind.
//
// Mutation: read at the stale level, and this goes red.
func TestARepositoryAnotherNodeCreatedIsNeverReadAsGone(t *testing.T) {
	t.Parallel()
	behind, writer := newTwoNodes(t)
	id := writer.ensure("web", described("one"), t1).RepoID
	got, err := behind.linearizable().RepoStatusesOf(t.Context(), gitlet.RepoStatusQuery{IDs: []string{id}})
	if err != nil {
		t.Fatalf("RepoStatusesOf: %v", err)
	}
	if want := map[string]gitlet.RepoStatus{id: gitlet.RepoStatusActive}; !maps.Equal(got, want) {
		t.Errorf("a node that had not applied the create read %v, want %v", got, want)
	}
}
