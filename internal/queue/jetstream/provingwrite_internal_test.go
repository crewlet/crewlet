package jetstream

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// refusedPath is q's data path, whose one probe was answered "not available", as every member's is
// while one of them no longer writes its list of streams; and a stream to write to.
func refusedPath(t *testing.T, q *Queue) func() error {
	t.Helper()
	if _, err := q.js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "WRITTEN", Subjects: []string{"written.>"}}); err != nil {
		t.Fatalf("make the stream: %v", err)
	}
	q.pathTiming = dataPathTiming{every: time.Hour, bound: time.Hour, notAvailable: time.Nanosecond, cap: time.Hour,
		probe: func(context.Context) error { return &jetstream.APIError{Code: 503, ErrorCode: 10008} }}
	path := q.ProveDataPath()
	until(t, "the path refused", func() bool { return errors.Is(path(), ErrDataPathUnproven) })
	return path
}

func written(t *testing.T, js jetstream.JetStream) {
	t.Helper()
	if _, err := js.PublishMsg(t.Context(), &nats.Msg{Subject: "written.once"}); err != nil {
		t.Fatalf("write to the stream: %v", err)
	}
}

func clientOn(t *testing.T, q *Queue, nc *nats.Conn) jetstream.JetStream {
	t.Helper()
	js, err := q.cfg.API().Client(nc)
	if err != nil {
		t.Fatalf("a client: %v", err)
	}
	return js
}

// AN ACKNOWLEDGED WRITE PROVES THE LINK IT CROSSED AND NO OTHER, though the probe hears "not
// available": a leaf's lease link may land on a member that is well while its data link is on one cut
// off from its peers, so a lease written says nothing of the data path. On a member both
// connections end in its own server.
//
// Mutations: no write proves anything; a lease write proves a leaf's data path; none proves a
// member's.
func TestAnAcknowledgedWriteProvesTheLinkItCrossed(t *testing.T) {
	t.Parallel()
	f := newPathFleet(t)
	t.Run("a leaf", func(t *testing.T) {
		q := f.q
		path, leases := refusedPath(t, q), clientOn(t, q, leasesOf(t, q))
		written(t, q.LeaseWrites(leases))
		if err := path(); !errors.Is(err, ErrDataPathUnproven) {
			t.Errorf("after a write over the lease link the data path reads %v, want it unproven", err)
		}
		if got := q.LeaseWrites(leases).(proving).links(); !slices.Equal(got, []*dataPath{q.leasePath}) {
			t.Errorf("a lease write proves %d links, want the lease link alone", len(got))
		}
		written(t, q.DataWrites(q.js))
		if err := path(); err != nil {
			t.Errorf("after a write over the data link the data path reads %v", err)
		}
	})
	t.Run("a member", func(t *testing.T) {
		q := clientOf(t, f.member)
		if err := q.js.DeleteStream(t.Context(), "WRITTEN"); err != nil {
			t.Fatal(err)
		}
		path, leases := refusedPath(t, q), clientOn(t, q, leasesOf(t, q))
		written(t, q.LeaseWrites(leases))
		if err := path(); err != nil {
			t.Errorf("after a lease written through the member's own server its data path reads %v", err)
		}
	})
}

// A WRITE PROVES NOTHING OF A LINK THAT CAME UP AFTER IT BEGAN, nor one that wasn't acknowledged.
//
// Mutations: the proof read once the write has ended; a refused write counted.
func TestAWriteProvesOnlyTheLinkItBeganOn(t *testing.T) {
	t.Parallel()
	refused := &jetstream.APIError{Code: 503, ErrorCode: 10008}
	for name, c := range map[string]struct {
		meanwhile func(*dataPath)
		answer    error
		proven    bool
	}{
		"acknowledged":                       {func(*dataPath) {}, nil, true},
		"the link came up anew meanwhile":    {func(d *dataPath) { d.restart(d.proven); d.refused = refused }, nil, false},
		"refused, or without acknowledgment": {func(*dataPath) {}, refused, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := &dataPath{firstHop: func() error { return nil }, refused: refused}
			proved := provedBy([]*dataPath{d})
			c.meanwhile(d)
			proved(c.answer)
			if got := d.refused == nil; got != c.proven {
				t.Errorf("proven %v, want %v", got, c.proven)
			}
		})
	}
}
