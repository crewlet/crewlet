package engine

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/statelog"
)

// holdStorageTo is whatever runs the engine holding the company's files to so many bytes, or to
// none, and this node reading it anew.
func holdStorageTo(t *testing.T, e *Engine, most *int64) {
	t.Helper()
	limits, _, err := e.backends.Fleet.OperatorLimits(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	limits.MaxStorageBytes, limits.SetAt = most, time.Now().UTC()
	if _, written, err := e.backends.Fleet.SetOperatorLimits(t.Context(), limits); err != nil || !written {
		t.Fatalf("set the storage limit: %v, %v", written, err)
	}
	e.emailSpace.mu.Lock()
	defer e.emailSpace.mu.Unlock()
	e.emailSpace.next = time.Time{}
}

// THE FILES OF EMAILS HAVE A FIFTH OF THE STORE: of what its bucket reserves, or of the
// company's storage limit where that is less, since a company that is held to less than its
// bucket would find its store full of strangers' emails. Where nobody says how large it is they
// have ten gigabytes. A store that does not answer has not become smaller, and one that never
// answered is no reason to turn an email away for good.
//
// Mutation: take the larger of the two, forget the room at an error, or answer 0 for one that
// was never read.
func TestTheFilesOfEmailsHaveAFifthOfTheStore(t *testing.T) {
	t.Parallel()
	bytes := func(n int64) *int64 { return &n }
	for name, c := range map[string]struct {
		reserves int64 // of the fleet's own bucket, none on a provider's
		limit    *int64
		want     int64
	}{
		"the fleet's bucket":                      {50 << 30, nil, 10 << 30},
		"a company held to less than it":          {50 << 30, bytes(5 << 30), 1 << 30},
		"a company held to more than it":          {50 << 30, bytes(500 << 30), 10 << 30},
		"a provider's bucket":                     {0, nil, 10 << 30},
		"a provider's bucket and a limit":         {0, bytes(500 << 30), 100 << 30},
		"a company that may store nothing at all": {50 << 30, bytes(0), 1},
	} {
		t.Run(name, func(t *testing.T) {
			var backend objstore.Backend = memobj.New()
			if c.reserves > 0 {
				backend = &reservedBackend{Backend: memobj.New(), usage: objstore.Usage{MaxBytes: c.reserves}}
			}
			store, err := objstore.NewStore(backend)
			if err != nil {
				t.Fatal(err)
			}
			e := &Engine{backends: &Backends{Fleet: coordmem.NewFleet()}, objects: &objectStore{store: store}}
			holdStorageTo(t, e, c.limit)
			if got, err := e.roomForEmail(t.Context()); err != nil || got != c.want {
				t.Errorf("they may take %d bytes, %v; want %d", got, err, c.want)
			}
		})
	}

	backend := &reservedBackend{err: errors.New("the broker is away")}
	store, err := objstore.NewStore(backend)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{backends: &Backends{Fleet: coordmem.NewFleet()}, objects: &objectStore{store: store}}
	if got, err := e.roomForEmail(t.Context()); err == nil {
		t.Errorf("of a store that never answered they may take %d bytes", got)
	}
	e.emailSpace.bytes, e.emailSpace.next = 1<<30, time.Time{}
	if got, err := e.roomForEmail(t.Context()); err != nil || got != 1<<30 {
		t.Errorf("of a store that answers no more they may take %d bytes, %v; want what they could", got, err)
	}
}

// electingBucket is a bucket whose stream has no leader until elected is
// closed, read as the nats backend reads one: an election is waited out.
type electingBucket struct {
	reservedBackend
	elected chan struct{}
}

func (b *electingBucket) Usage(ctx context.Context) (objstore.Usage, error) {
	return jsprovision.ThroughElection(ctx, "OBJ_crewlet_files", func(ctx context.Context) (objstore.Usage, error) {
		select {
		case <-b.elected:
			return b.reservedBackend.Usage(ctx)
		default:
			return objstore.Usage{}, jsprovision.Unheard(jetstream.ErrNoStreamResponse)
		}
	})
}

// A STORE WITHOUT A LEADER HOLDS UP NO EMAIL. Every step of every email asks how much room there
// is, and a bucket answers nothing before it has a leader again: each step would then wait for as
// long as its caller can, and fail, also the one that says that an answer has arrived, which would
// be sent once more. One of them waits for two seconds, once a minute, and all go by the room that
// was read last. Where none ever was, each waits as long as it can.
//
// Mutation: ask without a time of its own in Engine.roomForEmail, ask again at every call after one
// that failed, or have the others wait for the one that asks.
func TestAStoreWithoutALeaderHoldsUpNoEmail(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		bucket := &electingBucket{elected: make(chan struct{})}
		bucket.usage.MaxBytes = 50 * gib
		store, err := objstore.NewStore(bucket)
		if err != nil {
			t.Fatal(err)
		}
		e := &Engine{backends: &Backends{Fleet: coordmem.NewFleet()}, objects: &objectStore{store: store}}
		// wait is how long each of so many waits that ask together, and want to hear of a room.
		wait := func(when string, askers int, room int64, want ...time.Duration) {
			t.Helper()
			began, took := time.Now(), make(chan time.Duration, askers)
			for range askers {
				go func() {
					asking, stop := context.WithTimeout(t.Context(), 5*time.Second)
					defer stop()
					if got, err := e.roomForEmail(asking); got != room || (err == nil) != (room > 0) {
						t.Errorf("%s they may take %d bytes, %v; want %d", when, got, err, room)
					}
					took <- time.Since(began)
				}()
			}
			var waits []time.Duration
			for range askers {
				waits = append(waits, <-took)
			}
			if slices.Sort(waits); !slices.Equal(slices.Compact(waits), want) {
				t.Errorf("%s they wait for %s, want %s", when, waits, want)
			}
		}
		wait("before a first answer", 3, 0, 5*time.Second)
		close(bucket.elected)
		wait("with a leader", 3, 10*gib, 0)
		bucket.elected = make(chan struct{})
		wait("in the minute after a reading", 3, 10*gib, 0)
		time.Sleep(emailSpaceKept)
		wait("without a leader", 12, 10*gib, 0, emailSpaceWait)
		wait("right after it had none", 12, 10*gib, 0)
		time.Sleep(emailSpaceKept)
		wait("a minute later", 1, 10*gib, emailSpaceWait)
		bucket.usage.MaxBytes = 100 * gib
		close(bucket.elected)
		time.Sleep(emailSpaceKept)
		wait("with a leader again", 1, 20*gib, 0)
	})
}

// A PROCESS HAS ONE BOOK, which is what stores an email once that several connections bring together:
// with a book each, all of them would store it.
//
// Mutation: make a new one at every call of Engine.EmailBook.
func TestAProcessHasOneBook(t *testing.T) {
	t.Parallel()
	store, err := objstore.NewStore(memobj.New())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{router: &estate.Router{}, objects: &objectStore{store: store}}
	if first, again := emailBook(t, e), emailBook(t, e); first != again {
		t.Error("whoever asks twice is given two books")
	}
}

// sized is the n-th email to swe, as the book counts it a thousand bytes long.
func sized(t *testing.T, n int) email.Arrival {
	t.Helper()
	a := emailToSWE(t, n)
	a.Copy = strings.Repeat("a", 500)
	a.Original, a.Size = strings.NewReader(a.Copy), int64(len(a.Copy))
	return a
}

// A FULL SPACE SAYS "LATER" AND DELETES NOTHING. An email that was taken is kept, whoever wants
// the room: the other server brings the new one again, and an alarm has told whoever runs the
// company before it comes to that. More room counts for the next try.
//
// Mutation: make room in Book.Take, or leave the sample out of the collector's turn.
func TestAFullSpaceSaysLaterAndDeletesNothing(t *testing.T) {
	t.Parallel()
	config.RunEmailInTests()
	turns := collectorTurns{over: make(chan struct{}), next: make(chan struct{})}
	company := parseCompany(t, emailSettingsDoc(50))
	company.Email.Enabled = true
	e := newSandboxNodeWith(t, company, func(o *Options) { o.collectorWait = turns.wait })
	<-turns.over
	near := func() (says string) {
		t.Helper()
		turns.next <- struct{}{}
		<-turns.over
		var r statelog.Reading
		e.objectsReading(time.Now(), &r)
		for _, a := range statelog.Evaluate(r) {
			if a.Kind == statelog.KindEmailSpaceNearLimit {
				says = a.Detail
			}
		}
		return says
	}
	b := emailBook(t, e)
	most := int64(5 * 2_400)
	holdStorageTo(t, e, &most)
	take := func(n int, state email.State, limit string) {
		t.Helper()
		if s, err := takeEmail(t, b, sized(t, n)); err != nil || s.State != state || s.Room.Limit != limit {
			t.Errorf("email %d stands %q for %q, %v; want %q for %q", n, s.State, s.Room.Limit, err, state, limit)
		}
	}
	take(1, email.StateAccepted, "")
	if says := near(); says != "" {
		t.Errorf("more than half of their room is free, and an alarm says %q", says)
	}
	take(2, email.StateAccepted, "")
	if says := near(); !strings.Contains(says, "an email of swe") {
		t.Errorf("with five sixths of their room used up an alarm says %q, want whose the largest is", says)
	}
	take(3, email.StateChecked, book.LimitSpace)
	taken, _, err := b.List(t.Context(), email.Filter{States: []email.State{email.StateAccepted}})
	if err != nil || len(taken) != 2 {
		t.Fatalf("%d emails are left of the two that were taken, %v", len(taken), err)
	}
	for _, m := range taken {
		if body, err := b.Body(t.Context(), m.ID); err != nil || len(body.Text) != 500 {
			t.Errorf("email %s says %d letters, %v", m.ID, len(body.Text), err)
		}
	}
	holdStorageTo(t, e, nil)
	take(3, email.StateAccepted, "")
}

// NOTHING OF AN EMAIL LIES IN THE CLEAR ON A SERVER'S DISK: neither who wrote what, nor what an
// agent answered and had read before, in the rows, the log or the store. Whoever gets hold of a
// disk, or of a copy of one, reads the letters of everybody else otherwise.
//
// Mutation: write a file as it is in SealedFiles.Keep, or take a word out of the row's seal.
func TestNothingOfAnEmailLiesInTheClear(t *testing.T) {
	t.Parallel()
	var disk string
	e := newSandboxNodeWith(t, parseCompany(t, emailSettingsDoc(5)), func(o *Options) { disk = filepath.Dir(o.Bootstrap.Store.Path) })
	b := emailBook(t, e)
	from, err := mailtext.ParseAddress("jane.quokka@wombat.example")
	if err != nil {
		t.Fatal(err)
	}
	a := emailToSWE(t, 1)
	a.Writer = email.Party{Who: email.WhoOutsider, Address: from, Name: "Jane Platypus", Proof: "the bandicoot's signature"}
	a.Subject, a.MessageID, a.Copy = "My numbat", "echidna@wombat.example", "The cassowary is late."
	raw := "Received: from koala\r\n\r\nThe cassowary is late."
	a.Original, a.Size = strings.NewReader(raw), int64(len(raw))
	in, err := takeEmail(t, b, a)
	if err != nil || in.State != email.StateAccepted {
		t.Fatalf("take it: %+v, %v", in, err)
	}
	out, err := b.Write(t.Context(), email.Draft{ID: uuid.New(), Answers: in.ID, Given: []uuid.UUID{in.ID}, Agent: "swe",
		Body: email.Body{Text: "Dear Jane, the kookaburra laughs.", Order: "say that the wallaby is well",
			Bytes: []byte("To: <jane.quokka@wombat.example>"), Sources: []email.Source{{Tool: "read_page", Text: "of the bilby"}}}})
	if err != nil || out.State != email.StateChecking {
		t.Fatalf("write the answer: %+v, %v", out, err)
	}
	if _, err := e.Objects().Put(t.Context(), strings.NewReader("a file in the clear"), 19, objstore.PutMeta{}); err != nil {
		t.Fatal(err)
	}
	// STOPPED FIRST: a running node writes on behind the walk, which then misses what it wrote.
	e.Stop(context.Background())
	// is what is there to be found, so that a disk nobody can read proves nothing.
	is := map[string]bool{"a file in the clear": false, in.ID.String(): false, out.ID.String(): false}
	clear := []string{"quokka", "wombat", "Platypus", "bandicoot", "numbat", "echidna", "cassowary", "koala", "kookaburra", "wallaby", "bilby"}
	files := 0
	if err := filepath.WalkDir(disk, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		held, err := os.ReadFile(path)
		if name, temporary := strings.CutSuffix(path, ".tmp"); temporary && errors.Is(err, fs.ErrNotExist) {
			// Renamed since the walk listed it, as a broker may once it has stopped ([copyStoppedBroker]).
			held, err = os.ReadFile(name)
		}
		if err != nil {
			return err
		}
		files++
		for word := range is {
			is[word] = is[word] || bytes.Contains(held, []byte(word))
		}
		for _, word := range clear {
			if bytes.Contains(held, []byte(word)) {
				t.Errorf("%s holds %q", strings.TrimPrefix(path, disk), word)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("look into the disk: %v", err)
	}
	for word, found := range is {
		if !found {
			t.Errorf("the premise: none of %d files holds %q", files, word)
		}
	}
}
