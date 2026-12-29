package jsapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"math/rand/v2"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// firstAt is a leader's info of a stream whose first sequence is first.
func firstAt(t *testing.T, first uint64) []byte {
	t.Helper()
	info, err := json.Marshal(server.JSApiStreamInfoResponse{StreamInfo: &server.StreamInfo{
		Config: server.StreamConfig{Storage: server.FileStorage}, State: server.StreamState{FirstSeq: first}}})
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// startingAt is a leader reader of a stream whose first sequence is first.
func startingAt(t *testing.T, first uint64) *Leader {
	t.Helper()
	info := firstAt(t, first)
	return &Leader{stream: "LOG", info: "info", timeout: 5 * time.Second, paged: new(atomic.Int64), proof: new(Proof),
		conn: requests(func(context.Context, string) (*nats.Msg, error) { return &nats.Msg{Data: info}, nil })}
}

// THE NEWEST MESSAGE BEFORE A SEQUENCE IS FOUND WHATEVER THE HOLES, in one question
// where there is none and about twice the hole's logarithm where there is, and a
// question that fails is the answer wherever in the search it comes.
//
// Mutations, each red: end at the first hole; take the first message a stride back finds
// for the newest; go on past a question that failed.
func TestTheNewestBeforeASequenceIsFoundWhateverTheHoles(t *testing.T) {
	t.Parallel()
	down := errors.New("the leader did not answer")
	// search is NewestBefore over held, sorted, its failing'th question failing, from 1.
	search := func(t *testing.T, held []uint64, seq uint64, failing int) (Place, int, error) {
		first := seq + 1
		if len(held) > 0 {
			first = held[0]
		}
		asked := 0
		got, err := startingAt(t, first).NewestBefore(t.Context(), seq, func(from uint64) (Place, error) {
			if asked++; asked == failing {
				return Place{}, down
			}
			if at, _ := slices.BinarySearch(held, from); at < len(held) {
				return Place{Seq: held[at], At: time.Unix(int64(held[at]), 0)}, nil
			}
			return Place{}, nil
		})
		return got, asked, err
	}
	rng := rand.New(rand.NewPCG(3270, 1))
	layouts := [][]uint64{nil, {1}, {1, 1 << 40}, {7, 8, 9}, {1, 2, 3, 500, 501, 100_000}}
	for range 40 {
		var held []uint64
		for seq := uint64(1); len(held) < 12; seq += 1 + rng.Uint64N(1<<rng.UintN(12)) {
			held = append(held, seq)
		}
		layouts = append(layouts, held)
	}
	for _, held := range layouts {
		seqs := []uint64{0, 1, 2, 1000}
		for _, seq := range held {
			seqs = append(seqs, seq, seq+1, seq+3)
		}
		for _, seq := range seqs {
			var want uint64
			for _, h := range held {
				if h < seq {
					want = h
				}
			}
			got, asked, err := search(t, held, seq, 0)
			if err != nil || got.Seq != want || want > 0 && got.At.Unix() != int64(want) {
				t.Fatalf("the newest before %d of %v = %+v, %v; want %d", seq, held, got, err, want)
			}
			hole := seq - want
			if most := 2*bits.Len64(hole) + 1; want > 0 && asked > most {
				t.Errorf("the newest before %d of %v took %d questions over a hole of %d, want at most %d",
					seq, held, asked, hole, most)
			}
			for failing := 1; failing <= asked; failing++ {
				if got, _, err := search(t, held, seq, failing); !errors.Is(err, down) || got.Seq > 0 {
					t.Fatalf("the newest before %d of %v, question %d failing = %+v, %v; want its error",
						seq, held, failing, got, err)
				}
			}
		}
	}
}

// A SEARCH THE READ'S BOUND ENDS IS AN ERROR, NEVER THE ANSWER IT WAS CHECKING: the
// message found stays unproven. EXACT, IN A BUBBLE: a hole of 2^40 takes 43 answers of
// 200 ms, and the bound is five seconds.
//
// Mutation: hand on what the read found where its check ran out of time.
func TestASinceWhoseCheckRunsOutOfTimeIsAnError(t *testing.T) {
	t.Parallel()
	const bound, slow, after = 5 * time.Second, 200 * time.Millisecond, uint64(1 << 40)
	synctest.Test(t, func(t *testing.T) {
		at := time.Now()
		found, err := json.Marshal(server.JSApiMsgGetResponse{Message: &server.StoredMsg{
			Subject: "log.a", Sequence: after, Time: at}})
		if err != nil {
			t.Fatal(err)
		}
		info := firstAt(t, 1)
		asked := 0
		leader := &Leader{stream: "LOG", msgGet: "get", info: "info", timeout: bound, paged: new(atomic.Int64), proof: new(Proof),
			conn: requests(func(ctx context.Context, subject string) (*nats.Msg, error) {
				answered := time.NewTimer(slow)
				defer answered.Stop()
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-answered.C:
				}
				asked++
				if subject == "info" {
					return &nats.Msg{Data: info}, nil
				}
				return &nats.Msg{Data: found}, nil
			})}
		msg, err := leader.Since(t.Context(), at)
		if took := time.Since(at); took != bound || !errors.Is(err, context.DeadlineExceeded) || msg.Sequence != 0 {
			t.Errorf("the read ended after %v and %d answers with %d, %v; want its deadline at %v",
				took, asked, msg.Sequence, err, bound)
		}
	})
}

// AN ANSWER COUNTS ONLY BEHIND AN OLDER MESSAGE, and what changed between the two
// questions is answered as it now is.
//
// Mutations, each red: take the read's word where it found a message, or where it found
// none; ask it once only; hand its second answer on unchecked.
func TestAnInstantsAnswerCountsOnlyBehindAnOlderMessage(t *testing.T) {
	t.Parallel()
	at := time.Unix(1000, 0)
	older, same, newer := Place{Seq: 4, At: at.Add(-1)}, Place{Seq: 5, At: at}, Place{Seq: 9, At: at.Add(time.Second)}
	none := Place{}
	for name, c := range map[string]struct {
		read   []Place
		behind []Place
		want   Place
		unread bool
	}{
		"an older message right before it":      {read: []Place{newer}, behind: []Place{older}, want: newer},
		"nothing before it":                     {read: []Place{newer}, behind: []Place{none}, want: newer},
		"none, and the newest is older":         {read: []Place{none}, behind: []Place{older}, want: none},
		"none, and nothing is held":             {read: []Place{none}, behind: []Place{none}, want: none},
		"passed over, then found":               {read: []Place{newer, same}, behind: []Place{same, older}, want: same},
		"none, one written since":               {read: []Place{none, newer}, behind: []Place{newer, older}, want: newer},
		"passed over twice":                     {read: []Place{newer, newer}, behind: []Place{same, same}, unread: true},
		"none twice, with one there new enough": {read: []Place{none, none}, behind: []Place{same, same}, unread: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reads, checks := 0, 0
			behind := func(newest bool, seq uint64) (Place, error) {
				if checked := c.read[checks]; newest != (checked.Seq == 0) || checked.Seq != seq {
					return Place{}, fmt.Errorf("asked what stands before %d, the newest %v, for %+v", seq, newest, checked)
				}
				checks++
				return c.behind[checks-1], nil
			}
			got, err := (&Leader{stream: "LOG"}).ConfirmSince(at, func() (Place, error) {
				reads++
				return c.read[reads-1], nil
			}, func() (Place, error) { return behind(true, 0) },
				func(seq uint64) (Place, error) { return behind(false, seq) })
			if errors.Is(err, ErrUnread) != c.unread || !c.unread && err != nil || got != c.want {
				t.Errorf("answered %+v, %v; want %+v, unread %v", got, err, c.want, c.unread)
			}
			if reads != len(c.read) || checks != len(c.behind) {
				t.Errorf("it read %d time(s) and checked %d, want %d and %d", reads, checks, len(c.read), len(c.behind))
			}
		})
	}
	if _, err := (&Leader{stream: "LOG"}).ConfirmSince(at, func() (Place, error) { return older, nil }, nil, nil); err == nil {
		t.Error("a message older than the instant was taken for the oldest since it")
	}
}
