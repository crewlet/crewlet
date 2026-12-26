package brokerleave

import (
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// memory is a wire between members of one process. Everything on it takes a millisecond of the
// bubble's clock, so that whoever asks in the same moment has begun before any question comes.
type memory struct {
	mu        sync.Mutex
	members   []*Member
	addresses map[string]func([]byte)
	opened    int
}

const takes = time.Millisecond

func (w *memory) opens(got func([]byte)) (string, func(), error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.opened++
	address := strconv.Itoa(w.opened)
	w.addresses[address] = got
	return address, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		delete(w.addresses, address)
	}, nil
}

func (w *memory) asks(address string, question []byte) error {
	for _, m := range w.members {
		time.AfterFunc(takes, func() { //fixedwait:simulated a question's way
			body := m.answers(question)
			if body == nil {
				return
			}
			time.Sleep(takes) //fixedwait:simulated the answer's way
			w.mu.Lock()
			got := w.addresses[address]
			w.mu.Unlock()
			if got != nil {
				got(body)
			}
		})
	}
	return nil
}

// fleet is members of one process that answer over a wire of their own.
type fleet struct {
	members map[string]*Member
	voters  map[string]string
}

// newFleet is one of the voters, each a letter: silent gives no answer, broken writes no list, and
// each other one takes slow over its answer.
func newFleet(voters, silent, broken string, slow time.Duration) fleet {
	f, w := fleet{map[string]*Member{}, map[string]string{}}, &memory{addresses: map[string]func([]byte){}}
	for _, name := range strings.Split(voters, "") {
		f.voters[name] = name
		if name == silent {
			continue
		}
		m := newMember(name, name, func() Own {
			time.Sleep(slow) //fixedwait:simulated a member that is loaded
			if name == broken {
				return Own{Voters: len(voters), List: ListStopped}
			}
			return Own{Voters: len(voters), List: ListLevel}
		})
		m.wire = w
		f.members[name], w.members = m, append(w.members, m)
	}
	return f
}

// asks has the member called name ask, for streams too.
func (f fleet) asks(t *testing.T, name string, broken bool, streams ...Stream) error {
	need := Need{Broken: broken, Voters: maps.Clone(f.voters), Streams: streams}
	delete(need.Voters, name)
	_, err := f.members[name].Ask(t.Context(), need)
	return err
}

// OF SEVERAL THAT ASK IN THE SAME MOMENT THE FIRST IN THE ORDER GOES IN THIS ASKING, THOUGH ANOTHER
// MEMBER IS SILENT: it can do without none of those that come after it here, so each has to end
// its asking while the first one's still runs. One that comes later goes as well where all can be
// spared, though the answers take their time.
//
// Mutations: no yielding, so that nobody goes; the first yields too.
func TestTheFirstGoesThoughAnotherIsSilent(t *testing.T) {
	for _, c := range []struct {
		name, voters, silent, broken string
		// asks are in the order's order, and goes those that go.
		asks, goes string
		// slow is how long a member takes over its answer.
		slow time.Duration
	}{
		{name: "two ordered of five", voters: "abcde", silent: "e", asks: "ab", goes: "a"},
		{name: "a broken one of five with the higher id", voters: "abcde", silent: "e", broken: "b", asks: "ba", goes: "b"},
		{name: "three ordered of six", voters: "abcdef", silent: "f", asks: "abc", goes: "a"},
		{name: "two of five that can both be spared", voters: "abcde", asks: "ab", goes: "ab", slow: AnswerWithin / 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, began := newFleet(c.voters, c.silent, c.broken, c.slow), time.Now()
				var mu sync.Mutex
				got, took := map[string]error{}, map[string]time.Duration{}
				var asks sync.WaitGroup
				for _, name := range strings.Split(c.asks, "") {
					asks.Go(func() {
						err := f.asks(t, name, name == c.broken)
						mu.Lock()
						defer mu.Unlock()
						got[name], took[name] = err, time.Since(began)
					})
				}
				asks.Wait()
				for name, err := range got {
					no, kept := errors.AsType[*NotSpared](err)
					switch goes := strings.Contains(c.goes, name); {
					case goes && (err != nil || took[name] >= AnswerWithin):
						t.Errorf("%s after %v: %v, want it gone within its first asking", name, took[name], err)
					case !goes && (!kept || !slices.Contains(no.Leaving, c.goes) || !slices.Equal(no.Silent, []string{c.silent})):
						t.Errorf("%s after %v: %v, want it kept by %s, which goes, and %s, which is silent", name, took[name], err, c.goes, c.silent)
					}
				}
			})
		})
	}
}

// ONE THAT COMES LATER STILL GOES THOUGH THE FIRST ASKS AGAIN AND AGAIN, kept for a reason of its own:
// here a stream that has too few whole copies without it. Both began in the same moment and pause
// equally long, and the first one's asking lasts to its end each time, since a member is silent.
//
// Mutation: no yielding, so that the two meet each time.
func TestTheLaterOneGoesThoughTheFirstIsKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const pause, tries = 5 * time.Second, 4
		f, gone := newFleet("abcde", "e", "", 0), make(chan struct{})
		var first sync.WaitGroup
		first.Go(func() {
			for {
				if err := f.asks(t, "a", false, Stream{Name: "S", Copies: 3, Whole: []string{"b"}}); err == nil {
					t.Error("the first went, and left its stream one whole copy")
					return
				}
				select {
				case <-gone:
					return
				case <-time.After(pause):
				}
			}
		})
		err := f.asks(t, "b", false)
		for try := 1; err != nil && try < tries; try++ {
			time.Sleep(pause)
			err = f.asks(t, "b", false)
		}
		close(gone)
		first.Wait()
		if err != nil {
			t.Errorf("after %d askings the later one is still kept: %v", tries, err)
		}
	})
}
