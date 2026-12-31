package iamdomain_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// EVERY READ THAT SAYS HOW CURRENT IT IS TAKES ITS ROWS FROM THE FILE THAT WAS SAID OF: a file
// opened between the two is asked again, whole, and where that goes on nothing is answered.
//
// Mutation: open the transaction with [iamdomain.Reader]'s plain one in any of them, and its
// answer names the place of the file before.
func TestAReadThatNamesItsPlaceIsOfOneFile(t *testing.T) {
	t.Parallel()
	node, estate := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() {
		if err := node.Close(); err != nil {
			t.Error(err)
		}
	})
	const nobody = "018f3a9c-0000-7000-8000-0000000000aa"
	var asked, swaps int
	reader, err := iamdomain.NewReader(iamdomain.ReaderOptions{DB: estate.Reader(),
		ReachedOn: func() (statelog.Position, time.Time) {
			asked++
			at := statelog.Position{Stream: iamdomain.Domain{}.Stream().Name, Seq: uint64(10 - asked)}
			if asked <= swaps {
				if err := node.CloseReplicated(); err != nil {
					t.Error(err)
				}
				if _, err := node.OpenReplicated(context.WithoutCancel(t.Context()), 1); err != nil {
					t.Error(err)
				}
			}
			return at, time.Unix(1000, 0).UTC()
		},
		Lag: func() time.Duration { return time.Duration(asked) * time.Second }})
	if err != nil {
		t.Fatal(err)
	}
	seq := func(applied uint64) uint64 { return statelog.Unpack("", int64(applied)).Seq }
	type said struct {
		at  uint64
		lag time.Duration
	}
	for name, read := range map[string]func(ctx context.Context) (said, error){
		"Resolve": func(ctx context.Context) (said, error) {
			got, err := reader.Resolve(ctx, nobody, nobody)
			return said{seq(got.Applied), got.Lag}, err
		},
		"PersonByLoginVouched": func(ctx context.Context) (said, error) {
			_, got, err := reader.PersonByLoginVouched(ctx, "nobody")
			return said{lag: got.Lag}, err
		},
		"MachineToken": func(ctx context.Context) (said, error) {
			got, err := reader.MachineToken(ctx, nobody)
			return said{seq(got.Applied), got.Lag}, err
		},
		"SignIn": func(ctx context.Context) (said, error) {
			got, err := reader.SignIn(ctx, "nobody", "")
			return said{got.At.Seq, got.Lag}, err
		},
		"SignInByIssuer": func(ctx context.Context) (said, error) {
			got, err := reader.SignInByIssuer(ctx, "nobody", 0)
			return said{got.Through.At.Seq, got.Vouch.Lag}, err
		},
		"SessionStanding": func(ctx context.Context) (said, error) {
			_, err := reader.SessionStanding(ctx, nobody, 0)
			return said{}, err
		},
		"Requester": func(ctx context.Context) (said, error) {
			_, _, err := reader.Requester(ctx, "nobody")
			return said{}, err
		},
		"People": func(ctx context.Context) (said, error) {
			got, err := reader.People(ctx, iamdomain.PeopleQuery{})
			return said{at: got.At.Seq}, err
		},
		"Holdings": func(ctx context.Context) (said, error) {
			got, err := reader.Holdings(ctx, "")
			return said{at: got.At.Seq}, err
		},
		"Invitations": func(ctx context.Context) (said, error) {
			got, err := reader.Invitations(ctx, iamdomain.InvitationsQuery{All: true})
			return said{at: got.At.Seq}, err
		},
		"History": func(ctx context.Context) (said, error) {
			got, err := reader.History(ctx, iamdomain.HistoryQuery{})
			return said{at: got.At.Seq}, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			asked, swaps = 0, 1
			got, err := read(t.Context())
			if errors.Is(err, statelog.ErrFileReplaced) || asked != 2 {
				t.Errorf("over one swap = %v after %d looks at the place, want the second one's answer", err, asked)
			}
			if got.at != 0 && got.at != 8 || got.lag != 0 && got.lag != 2*time.Second {
				t.Errorf("it names %+v, want what stood with the rows it read", got)
			}
			asked, swaps = 0, 2
			if _, err := read(t.Context()); !errors.Is(err, statelog.ErrFileReplaced) {
				t.Errorf("over two swaps = %v, want nothing answered", err)
			}
		})
	}
}

// ROWS THAT NOBODY CAN PLACE IN THE LOG ANSWER NOTHING, to a read that says how current it is and
// to one that doesn't, and are read again once it is known. But for a login: that no row binds it
// is said, and vouched for by nobody.
//
// Mutation: answer from them; or refuse the login too, or vouch for it.
func TestRowsOfNoKnownPlaceAnswerNothing(t *testing.T) {
	t.Parallel()
	node, estate := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() {
		if err := node.Close(); err != nil {
			t.Error(err)
		}
	})
	const nobody = "018f3a9c-0000-7000-8000-0000000000aa"
	var unread error
	reader, err := iamdomain.NewReader(iamdomain.ReaderOptions{DB: estate.Reader(), Unread: func() error { return unread }})
	if err != nil {
		t.Fatal(err)
	}
	damaged := errors.New("the row can't be read")
	for name, read := range map[string]func() error{
		"Resolve":     func() error { _, err := reader.Resolve(t.Context(), nobody, nobody); return err },
		"Removed":     func() error { _, err := reader.Removed(t.Context(), []string{nobody}); return err },
		"PeopleCount": func() error { _, err := reader.PeopleCount(t.Context(), 0); return err },
	} {
		unread = damaged
		if err := read(); !errors.Is(err, statelog.ErrStoreUnreadable) || !errors.Is(err, damaged) {
			t.Errorf("%s over rows of no known place = %v, want it refused, and why", name, err)
		}
		if unread = nil; read() != nil {
			t.Errorf("%s once their place is known = %v", name, read())
		}
	}
	unread = damaged
	if seen, vouch, err := reader.PersonByLoginVouched(t.Context(), "token:ops"); err != nil || seen.ID != "" || vouch.Lag <= statelog.StallGrace {
		t.Errorf("a login no row binds = %+v, vouched for %+v (%v), want no row, past the grace", seen, vouch, err)
	}
}
