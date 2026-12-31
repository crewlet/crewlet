package call

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// fleet is a company's nodes, each with a caller of its own ([fleet.node]), and the depot at
// the other end, where a person made the refresh token pasted-1.
type fleet struct {
	*moduletest.Shelves
	keeper moduletest.Keeper
	stored *stored
	def    *module.Definition
	client *http.Client

	// took is what each request that the depot took was signed with.
	took []string
}

func newFleet(t *testing.T) *fleet {
	t.Helper()
	d, err := module.Parse([]byte(moduletest.Depot))
	if err != nil {
		t.Fatal(err)
	}
	f := &fleet{Shelves: &moduletest.Shelves{}, def: d, stored: &stored{values: map[string]any{
		"company.url": "https://depot.internal", "company.client_secret": "secret-of-the-client", "company.refresh_token": "pasted-1",
	}}}
	f.client = httpxtest.InProcess(t, f.Shelves)
	f.Make("pasted-1")
	f.Took = func(r *http.Request) {
		f.took = append(f.took, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	}
	return f
}

// node is a caller of the company's that keeps what it fetches where every other one does, or
// one that only looks.
func (f *fleet) node(t *testing.T, looks bool) *Caller {
	t.Helper()
	o := Options{Definition: f.def, Connection: "depot", Stored: f.stored.get, Keeper: &f.keeper, HTTP: f.client}
	if looks {
		o.Keeper = nil
	}
	c, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// list is one of its agents using a tool.
func (f *fleet) list(ctx context.Context, by *Caller) error {
	_, err := by.Send(ctx, &f.def.Tools[0].Request, For{Agent: "ada"})
	return err
}

// asks holds the refresh tokens that the depot was asked with so far to these.
func (f *fleet) asks(t *testing.T, want ...string) {
	t.Helper()
	if got := f.Asked(); !slices.Equal(got, want) {
		t.Errorf("the depot was asked with %q, want %q", got, want)
	}
}

// row is what the fleet keeps now.
func (f *fleet) row(t *testing.T) kept {
	t.Helper()
	text, _, err := f.keeper.Held(t.Context(), "access")
	var k kept
	if err != nil || text != "" && json.Unmarshal([]byte(text), &k) != nil {
		t.Errorf("what is kept reads %q: %v", text, err)
	}
	return k
}

// rekey seals what the fleet keeps anew, as it is.
func (f *fleet) rekey(t *testing.T) {
	t.Helper()
	text, version, err := f.keeper.Held(t.Context(), "access")
	if err == nil {
		_, err = f.keeper.Put(t.Context(), "access", text, version)
	}
	if err != nil {
		t.Errorf("the rekey: %v", err)
	}
}

// WHAT WORKS ONCE IS USED ONCE IN A FLEET, however many of its nodes want what it brings, and
// the next one is asked with what the last answer brought.
func TestOneNodeFetchesForAll(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		f.Rotate = func(http.ResponseWriter, string) bool {
			time.Sleep(time.Second) // for both to want it
			return false
		}
		nodes := []*Caller{f.node(t, false), f.node(t, false)}
		f.Took = nil
		both := func() {
			var all sync.WaitGroup
			for _, by := range nodes {
				all.Go(func() {
					if err := f.list(t.Context(), by); err != nil {
						t.Error(err)
					}
				})
			}
			all.Wait()
		}
		both()
		f.asks(t, "pasted-1")
		time.Sleep(moduletest.TokenLasts - time.Hour)
		both()
		f.asks(t, "pasted-1")
		time.Sleep(time.Hour - time.Minute) // its last minute, which is no request's
		both()
		f.asks(t, "pasted-1", "refresh-001")
		if n := f.Misses(); n != 0 {
			t.Errorf("%d requests went out with a token that ended", n)
		}
	})
}

// NOTHING GOES OUT WITH WHAT IS NOT KEPT, and it is kept whole: a node that ends right after its
// first request leaves the others what to go on with.
func TestWhatIsFetchedIsKeptBeforeItIsUsed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		f.Took = func(r *http.Request) {
			k := f.row(t)
			if "Bearer "+k.Text != r.Header.Get("Authorization") || k.Next != "refresh-001" ||
				!k.Ends.Equal(time.Now().Add(moduletest.TokenLasts)) {
				t.Errorf("a request goes out with %q while the fleet keeps %+v", r.Header.Get("Authorization"), k)
			}
		}
		if err := f.list(t.Context(), f.node(t, false)); err != nil {
			t.Fatal(err)
		}
	})
}

// WHOEVER ASKED MAY LEAVE, AND THE ANSWER IS KEPT: it is one that nobody can ask for again.
func TestAFetchOutlivesWhoeverAsked(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		asking, leave := context.WithCancel(t.Context())
		f.Rotate = func(http.ResponseWriter, string) bool {
			leave()
			time.Sleep(time.Second)
			return false
		}
		if err := f.list(asking, f.node(t, false)); !errors.Is(err, context.Canceled) {
			t.Errorf("whoever left is told %v", err)
		}
		if err := f.list(t.Context(), f.node(t, false)); err != nil {
			t.Error(err)
		}
		f.asks(t, "pasted-1")
	})
}

// A DEPOT THAT NEVER ANSWERS IS LEFT within what a node's turn is held for, and another turn
// begins after it.
func TestAFetchEndsByItself(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		var asked atomic.Bool
		f.Rotate = func(http.ResponseWriter, string) bool {
			if asked.Swap(true) {
				return false
			}
			time.Sleep(time.Hour)
			return true
		}
		began, by := time.Now(), f.node(t, false)
		err := f.list(t.Context(), by)
		if no, ok := errors.AsType[*Error](err); !ok || no.Outcome != module.Down {
			t.Errorf("a depot that does not answer reads as %v", err)
		}
		if took := time.Since(began); took > Renewing {
			t.Errorf("it took %s, and a turn is held for %s", took, Renewing)
		}
		time.Sleep(refusedMost)
		if err := f.list(t.Context(), by); err != nil {
			t.Error(err)
		}
		f.asks(t, "pasted-1", "pasted-1")
	})
}

// WHAT CANNOT BE KEPT GOES OUT WITH NOTHING AND IS NOT LOST: it is kept with the next request,
// which asks the depot nothing.
func TestWhatCannotBeKeptIsKeptLater(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		away := time.Now().Add(time.Minute)
		f.keeper.Fails = func(step string) error {
			if step == "put" && time.Now().Before(away) {
				return errors.New("no leader")
			}
			return nil
		}
		by := f.node(t, false)
		if err := f.list(t.Context(), by); err == nil || !strings.Contains(err.Error(), "keeping what came: no leader") {
			t.Errorf("a token that could not be kept: %v", err)
		}
		if len(f.took) != 0 {
			t.Errorf("a request went out with %q, which is kept nowhere", f.took)
		}
		time.Sleep(time.Until(away))
		if err := f.list(t.Context(), by); err != nil {
			t.Error(err)
		}
		f.asks(t, "pasted-1")
		if k := f.row(t); k.Next != "refresh-001" {
			t.Errorf("the fleet keeps %+v", k)
		}

		// A moment without a leader is waited out.
		time.Sleep(moduletest.TokenLasts)
		away = time.Now().Add(renewKeeps / 2)
		if err := f.list(t.Context(), by); err != nil {
			t.Error(err)
		}
		f.asks(t, "pasted-1", "refresh-001")
	})
}

// A STORE THAT KEPT IT AND COULD NOT SAY SO KEPT IT.
func TestAStoresLostAnswerLosesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		f.keeper.Loses = func(string) error { return errors.New("the answer was lost") }
		if err := f.list(t.Context(), f.node(t, false)); err != nil {
			t.Error(err)
		}
		f.asks(t, "pasted-1")
	})
}

// WHAT A REKEY SEALS ANEW IS STILL WHAT WAS USED UP, so what came of it takes its place, at once
// or with the next request. Taken for another node's, what came would be nowhere, and the depot
// asked with a refresh token that has worked already.
//
// Mutations: take what stands there for another's; tell what is left over by its version.
func TestARekeyMeanwhileLosesNothing(t *testing.T) {
	t.Parallel()
	for name, away := range map[string]time.Duration{"at once": 0, "with the next request": time.Minute} {
		synctest.Test(t, func(t *testing.T) {
			f := newFleet(t)
			by := f.node(t, false)
			if err := f.list(t.Context(), by); err != nil {
				t.Fatal(err)
			}
			time.Sleep(moduletest.TokenLasts)
			back := time.Now().Add(away)
			f.keeper.Fails = func(step string) error {
				if step == "put" && time.Now().Before(back) {
					return errors.New("no leader")
				}
				return nil
			}
			if away == 0 {
				f.Rotate = func(http.ResponseWriter, string) bool { f.rekey(t); return false }
			}
			if err := f.list(t.Context(), by); (err != nil) != (away > 0) {
				t.Errorf("%s: %v", name, err)
			}
			if away > 0 {
				time.Sleep(time.Until(back))
				f.rekey(t)
				if err := f.list(t.Context(), by); err != nil {
					t.Errorf("%s: %v", name, err)
				}
			}
			f.asks(t, "pasted-1", "refresh-001")
			if k := f.row(t); k.Next != "refresh-002" {
				t.Errorf("%s: the fleet keeps %+v", name, k)
			}
			time.Sleep(moduletest.TokenLasts)
			if err := f.list(t.Context(), by); err != nil {
				t.Errorf("%s, and the next one: %v", name, err)
			}
			f.asks(t, "pasted-1", "refresh-001", "refresh-002")
		})
	}
}

// WHERE ANOTHER NODE KEPT ONE MEANWHILE, its turn having come before this one was done, that one
// is used, if it is for what this one asks.
func TestWhatAnotherNodeKeptFirstIsUsed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		same bool
		want error
	}{"for the same setup": {true, nil}, "for another": {false, errOvertaken}} {
		synctest.Test(t, func(t *testing.T) {
			f := newFleet(t)
			by, now := f.node(t, false), time.Now()
			i, place, _ := f.def.Issued("company.access")
			key, err := by.basis(t.Context(), For{}, place, &i.Request)
			if err != nil {
				t.Fatal(err)
			}
			theirs := kept{Text: "access-of-another", From: now, Ends: now.Add(time.Hour), Next: "refresh-of-another", Asked: key.from[:]}
			if !c.same {
				theirs.Asked = []byte("another setup")
			}
			f.Rotate = func(http.ResponseWriter, string) bool {
				text, _ := json.Marshal(theirs)
				if put, err := f.keeper.Put(t.Context(), "access", string(text), 0); !put || err != nil {
					t.Errorf("the other node kept nothing: %v", err)
				}
				return false
			}
			got, _, err := by.renewed(t.Context(), For{}, place, i, key, use{needs: aRequest})
			if !errors.Is(err, c.want) || err == nil && got.Text != theirs.Text {
				t.Errorf("%s: it goes on with %q, %v", name, got.Text, err)
			}
			if k := f.row(t); k.Text != theirs.Text {
				t.Errorf("%s: the fleet keeps %+v", name, k)
			}
		})
	}
}

// WHAT A PERSON PASTES ANEW IS WHAT IS ASKED WITH NEXT, whatever is kept, and any other change of
// the setup goes on from what is kept.
func TestWhatIsPastedAnewBeginsAnew(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		by := f.node(t, false)
		list := func(asked ...string) {
			t.Helper()
			if err := f.list(t.Context(), by); err != nil {
				t.Error(err)
			}
			f.asks(t, asked...)
		}
		list("pasted-1")
		f.Make("pasted-2")
		f.stored.set("company.refresh_token", "pasted-2")
		list("pasted-1", "pasted-2")
		f.stored.set("company.client_secret", "another-secret")
		list("pasted-1", "pasted-2", "refresh-002")

		// One that begins now goes on from what is kept.
		by = f.node(t, false)
		list("pasted-1", "pasted-2", "refresh-002")
	})
}

// A TOKEN THE DEPOT ENDED IS FETCHED ONCE FOR THE FLEET: a node whose request it refused looks
// first whether another one is kept by now.
func TestARefusedTokenIsFetchedOnceForAll(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		a, b := f.node(t, false), f.node(t, false)
		list := func(by *Caller) {
			t.Helper()
			if err := f.list(t.Context(), by); err != nil {
				t.Error(err)
			}
		}
		list(a)
		list(b)
		time.Sleep(time.Hour)
		f.End()
		list(a)
		list(b)
		f.asks(t, "pasted-1", "refresh-001")
		if n := f.Misses(); n != 2 {
			t.Errorf("%d requests were refused, and each node learns it by one", n)
		}

		// ONE THAT IS REFUSED AS SOON AS IT CAME is refused for another reason, and asking on
		// would cost a renewal for each request.
		f.End()
		for range 3 {
			if no := failure(t, f.list(t.Context(), a)); no.Outcome != module.Refused || no.Spent != "" {
				t.Errorf("a depot that takes no token reads as %v", no)
			}
		}
		f.asks(t, "pasted-1", "refresh-001")
		time.Sleep(fresh)
		list(a)
		f.asks(t, "pasted-1", "refresh-001", "refresh-002")
	})
}

// AN ANSWER WITHOUT THE NEXT ONE IS NO YES, since nobody could ask for the token after it. One
// that brings the same again is.
func TestAnAnswerHasToBringTheNext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		f.Rotate = func(w http.ResponseWriter, _ string) bool {
			fmt.Fprint(w, `{"token": "access-alone"}`)
			return true
		}
		err := f.list(t.Context(), f.node(t, false))
		if !errors.Is(err, errNothing) || !strings.HasSuffix(err.Error(), " refresh_token") || TakesAway(err) {
			t.Errorf("an answer without the next: %v", err)
		}
		if k := f.row(t); len(f.took) != 0 || k.Text != "" {
			t.Errorf("%d requests went out with it, and the fleet keeps %+v", len(f.took), k)
		}

		f = newFleet(t)
		f.Again = true
		for range 2 {
			if err := f.list(t.Context(), f.node(t, false)); err != nil {
				t.Error(err)
			}
			time.Sleep(moduletest.TokenLasts)
		}
		f.asks(t, "pasted-1", "pasted-1")
	})
}

// A CLEAR NO SAYS WHAT TO PASTE ANEW, and no answer says nothing of it.
func TestTheDepotsNoNamesTheSetting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		by := f.node(t, false)
		if err := f.list(t.Context(), by); err != nil {
			t.Fatal(err)
		}
		time.Sleep(moduletest.TokenLasts)
		says := http.StatusBadGateway
		f.Rotate = func(w http.ResponseWriter, _ string) bool {
			w.WriteHeader(says)
			return true
		}
		err := f.list(t.Context(), by)
		if no := failure(t, err); no.Spent != "refresh_token" || TakesAway(err) || no.Unsure {
			t.Errorf("a depot that is away reads as %+v", no)
		}
		says = http.StatusUnauthorized
		time.Sleep(refusedMost)
		err = f.list(t.Context(), by)
		if no := failure(t, err); no.Spent != "refresh_token" || !TakesAway(err) {
			t.Errorf("a refresh token that is good no more reads as %+v", no)
		}
		// It lost nothing by either: the depot may take it once more.
		f.Rotate = nil
		time.Sleep(refusedMost)
		if err := f.list(t.Context(), by); err != nil {
			t.Error(err)
		}
		f.asks(t, "pasted-1", "refresh-001", "refresh-001", "refresh-001")
	})
}

// WHOEVER ONLY LOOKS USES NOTHING UP. What it looks at may be saved by nobody, and the value
// would be gone.
func TestACallerThatOnlyLooksUsesNothingUp(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	looks := f.node(t, true)
	for name, err := range map[string]error{"a request": f.list(t.Context(), looks), "trying it": looks.Ready(t.Context(), "access")} {
		if no, ok := errors.AsType[*Unsent](err); !ok || !strings.Contains(no.Why, "{company.access} is fetched with a value that works once") {
			t.Errorf("%s: %v", name, err)
		}
	}
	f.asks(t)
}

// WHAT A PERSON PASTED IS TRIED ONCE IT IS SAVED, by the request that goes on from it.
func TestReadyTriesWhatWasPasted(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	by := f.node(t, false)
	f.stored.set("company.refresh_token", nil)
	if missing, ok := errors.AsType[*module.Missing](by.Ready(t.Context(), "access")); !ok || missing.Place != "company.refresh_token" {
		t.Errorf("without a refresh token it lacks %+v", missing)
	}
	f.asks(t)
	f.stored.set("company.refresh_token", "pasted-1")
	for range 2 {
		if err := by.Ready(t.Context(), "access"); err != nil {
			t.Error(err)
		}
	}
	f.asks(t, "pasted-1")
	if len(f.took) != 0 {
		t.Errorf("trying it sent %q", f.took)
	}
	if err := by.Ready(t.Context(), "refresh_token"); err == nil {
		t.Error("a setting is ready, and it is no credential that is fetched")
	}
}

// WHAT IS SIGNED WITH ONE VALUE ANEW keeps what it was signed with already.
func TestSigningKeepsWhatStandsThere(t *testing.T) {
	t.Parallel()
	to := For{}.Signing(map[string]string{"company.a": "1", "company.b": "1"}).Signing(map[string]string{"company.b": "2"})
	for place, want := range map[string]string{"company.a": "1", "company.b": "2", "company.c": ""} {
		if got, there := to.brought(place); got != want || there != (want != "") {
			t.Errorf("%s is %q, %v, want %q", place, got, there, want)
		}
	}
}
