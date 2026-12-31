package engine

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifactserve/ticket"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/gitlet/host"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// A KEY THAT SOMEBODY ASKS FOR IS IN USE BY THE ANSWER where each node only has to read it, though none of them takes part in the renewal by
// itself and one was drained: nobody has to ask again. Two who ask at once, or one after the other, get the same one, and that it came into use
// is on record once.
//
// Mutations: answer after the first try; have the drained one say at its next beat which it has; make another one for whoever asks a moment
// later; put it on record for each that asked.
func TestAKeyThatSomebodyAsksForIsInUseByTheAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f, file := newRenewingFleet(), fileWith("k1")
		var nodes []*Engine
		for _, name := range []string{"node-a", "node-b", "node-c"} {
			e, _ := f.runs(t, name, file, placement.RoleSeats)
			nodes = append(nodes, e)
		}
		nodes = append(nodes, f.rests(t, "node-d", file))
		time.Sleep(2*fleetkeys.Anew + time.Second) // Between two beats of what a drained node says.
		first := nodes[0].FleetKeyring().Stands().InUse.ID
		var asking sync.WaitGroup
		for _, e := range nodes[:2] {
			asking.Go(func() {
				began := time.Now()
				waits, err := e.FleetKeyring().Renew(t.Context())
				if took := time.Since(began); err != nil || waits != nil || took > 2*time.Second {
					t.Errorf("%s answers after %s that the new key waits for %v (%v), want it in use within two seconds", e.id, took, waits, err)
				}
			})
		}
		asking.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		stands := nodes[0].FleetKeyring().Stands()
		if stands.InUse.ID == first || stands.Next != nil {
			t.Fatalf("the keys stand as %+v, want another one than %s in use and none to come", stands, first)
		}
		if waits, err := nodes[2].FleetKeyring().Renew(t.Context()); err != nil || waits != nil {
			t.Errorf("a moment later node-c answers that the new key waits for %v (%v)", waits, err)
		}
		synctest.Wait()
		for _, e := range nodes {
			if is := e.FleetKeyring().Stands(); !reflect.DeepEqual(is, stands) || e.cipher.ActiveKeyID() != stands.InUse.ID {
				t.Errorf("by %s the keys stand as %+v, and it seals under %s, want %+v", e.id, is, e.cipher.ActiveKeyID(), stands)
			}
		}
		if said := onRecord(t, nodes...); !slices.Equal(said, []types.FleetKeyActed{cameByItself(stands.InUse.ID)}) {
			t.Errorf("on record is %+v, want that %s came into use", said, stands.InUse.ID)
		}
	})
}

// BY THE ANSWER TO WHOEVER SIGNS EVERYBODY OUT NO NODE TAKES WHAT AN OLDER KEY SIGNED FOR A PERSON, one that was drained neither, and each still
// has that key for what else is under it. That another came into use is on record once, and the same operation sent again brings none, at
// whichever node.
//
// Mutations: answer after the first try; have the drained one say at its next beat which it goes by; put nothing on record.
func TestNoNodeTakesAnOlderKeyOnceEverybodyIsSignedOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f, file := newRenewingFleet(), fileWith("k1")
		var nodes []*Engine
		for _, name := range []string{"node-a", "node-b"} {
			e, _ := f.runs(t, name, file, placement.RoleSeats)
			nodes = append(nodes, e)
		}
		nodes = append(nodes, f.rests(t, "node-c", file))
		time.Sleep(2*fleetkeys.Anew + time.Second) // Between two beats of what a drained node says.
		of := func(ring runtoken.Material, _ uint64) (ids []string) {
			for _, key := range ring.Keys {
				ids = append(ids, key.ID)
			}
			slices.Sort(ids)
			return ids
		}
		first, another := nodes[0].FleetKeyring().Stands().InUse.ID, ""
		for _, asked := range nodes[:2] {
			began := time.Now()
			waits, err := asked.FleetKeyring().SignOut(t.Context(), "an-operation")
			if took := time.Since(began); err != nil || waits != nil || took >= fleetKeysAsked {
				t.Fatalf("%s answers after %s that everybody's end waits for %v (%v), want it over by then", asked.id, took, waits, err)
			}
			is := asked.FleetKeyring().Stands().InUse.ID
			if another == "" {
				another = is
			}
			if is == first || is != another {
				t.Fatalf("asked at %s the key in use is %s, want another one than %s, and the same for the same operation", asked.id, is, first)
			}
			both := slices.Sorted(slices.Values([]string{first, another}))
			for _, e := range nodes {
				if counts := of(e.backends.Keys.SignIns().Ring()); !slices.Equal(counts, []string{another}) {
					t.Errorf("by the answer %s lets people in by %v, want by %s alone", e.id, counts, another)
				}
				if has := of(e.backends.Keys.Tokens().Ring()); !slices.Equal(has, both) {
					t.Errorf("by the answer %s has %v for whatever else is signed, want %v", e.id, has, both)
				}
			}
		}
		synctest.Wait()
		if said := onRecord(t, nodes...); !slices.Equal(said, []types.FleetKeyActed{cameByItself(another)}) {
			t.Errorf("on record is %+v, want that %s came into use", said, another)
		}
	})
}

// WHOEVER IS IN IS DECIDED AGAIN AT EACH NODE as it goes by other keys, by those that count from then on. A page that is open shows its session
// once, as it opens: one that was opened with an old key, at a node that hadn't heard of the new one yet, would stay open otherwise.
//
// Mutation: tell nobody of it.
func TestWhoeverIsInIsDecidedAgainOnceTheKeysChange(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f, file := newRenewingFleet(), fileWith("k1")
		var mu sync.Mutex
		decidedBy := map[string][]string{}
		var nodes []*Engine
		for _, name := range []string{"node-a", "node-b"} {
			e, _ := f.runs(t, name, file, placement.RoleSeats)
			e.SetOnIdentityMoved(func(moved iamdomain.Moved) {
				if !moved.Recheck {
					return
				}
				ring, _ := e.backends.Keys.SignIns().Ring()
				ids := make([]string, 0, len(ring.Keys))
				for _, key := range ring.Keys {
					ids = append(ids, key.ID)
				}
				mu.Lock()
				defer mu.Unlock()
				decidedBy[name] = ids
			})
			nodes = append(nodes, e)
		}
		synctest.Wait()
		if waits, err := nodes[0].FleetKeyring().SignOut(t.Context(), "an-operation"); err != nil || waits != nil {
			t.Fatalf("everybody's end waits for %v (%v), want it over", waits, err)
		}
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		for _, e := range nodes {
			if want := []string{e.FleetKeyring().Stands().InUse.ID}; !slices.Equal(decidedBy[e.id], want) {
				t.Errorf("whoever is in at %s was last decided on by the keys %v, want by %v", e.id, decidedBy[e.id], want)
			}
		}
	})
}

// NOTHING THAT A NODE SIGNED FOR A PERSON OUTLASTS SIGNING EVERYBODY OUT, whatever it says of itself: no session, one of a number which the company
// hasn't come to neither, no browser that was turned on for notifications in one, no ticket to an artifact, no sign-in under way at a vendor, and no
// request on somebody's behalf. A run keeps its way in from its box, and whoever signs in anew is in.
//
// Mutations: sign any one of them by every key that the node has; sign what boxes hold by those that count for people; take a session from before
// for a forged one; have the browsers go by every key.
func TestNothingSignedForAPersonOutlastsSigningEverybodyOut(t *testing.T) {
	t.Parallel()
	b := newDirectoryOfTwo(t).browserAt(false)
	e, must := b.d.node, b.d.must
	b.startOver(false, false)
	signsIn := func() string {
		t.Helper()
		waitUntil(t, time.Minute, "the browser to be signed in", func() bool {
			b.signIn(false, false)
			return b.cookies[session.HostCookieName] != ""
		})
		return b.cookies[session.HostCookieName]
	}
	letsIn := func(cookie string) bool {
		t.Helper()
		b.cookies[session.HostCookieName] = cookie
		rec := b.send(http.MethodGet, "/iam/people", nil)
		if rec.Code != http.StatusOK && rec.Code != http.StatusUnauthorized {
			t.Errorf("a session is answered %d %s", rec.Code, rec.Body)
		}
		return rec.Code == http.StatusOK
	}
	own := signsIn()

	sessions, err := e.SessionSigner(nil)
	must("build a signer of sessions", err)
	is := sessions.Validate(t.Context(), e.SessionRows(), own).Bearer
	later, err := sessions.Mint(session.Mint{Lineage: is.Lineage, Person: is.Person, Epoch: is.Epoch, Generation: is.Generation + 1000,
		StartPosition: is.StartPosition, SignedInAt: is.SignedInAt, AbsoluteExpiresAt: is.AbsoluteExpiresAt, Undated: is.Undated})
	must("write a session of a later number", err)
	boot := *e.boot
	boot.API.ExternalURL, boot.API.Artifacts.ExternalURL = "https://crewlet.example.com", "https://artifacts.example.com"
	tickets, _, err := ArtifactServing(e, &boot)
	must("build the codec of tickets", err)
	shown, err := tickets.Mint(artifacts.TicketClaims{Artifact: artifacts.IDFor("an-operation"), Version: 1, Principal: "designer",
		Lineage: "session:" + is.Lineage.String(), AccessEpoch: 1, Document: "index.html", Nonce: "q3yC1bRrX0m9t2vKpZ8wLg",
		Expires: e.FleetTime().DeadlineIn(artifacts.TicketLifetime)})
	must("mint a ticket", err)
	vendors, err := e.oauthSigner()
	must("build the signer of vendors' sign-ins", err)
	under, err := vendors.Mint("a-sign-in", time.Hour)
	must("begin a sign-in at a vendor", err)
	surfaces, err := runtoken.New(runtoken.Options{Domain: "crewlet.test.v1", Material: e.SignInKeys(), Clock: e.FleetTime()})
	must("build a signer as a surface does", err)
	behalf, err := surfaces.Mint("an-ask", time.Hour)
	must("sign a request on somebody's behalf", err)
	boxed, err := e.boxTokens.Mint(host.BoxRunRef{TurnID: "a-turn", LaunchID: uuid.NewString()})
	must("mint a box's token", err)
	_, err = e.backends.Fleet.AddPushDevice(t.Context(), coord.PushDevice{ID: strings.Repeat("a", 64), Person: is.Person, Key: strings.Repeat("k", 87),
		Sealed: "an address", Groups: []string{"messages"}, Session: coord.PushSession{Lineage: is.Lineage.String(), Epoch: is.Epoch,
			Generation: is.Generation, Start: is.StartPosition, KeyTag: is.KeyTag}})
	must("turn a browser on", err)
	told := func() bool {
		on, err := e.PushDevices().List(t.Context(), uuid.MustParse(is.Person))
		must("list the browsers", err)
		return len(on) == 1
	}

	counts := map[string]func() bool{
		"a session":                      func() bool { return letsIn(own) },
		"a session of a later number":    func() bool { return letsIn(later) },
		"a ticket to an artifact":        func() bool { _, verdict, _ := tickets.Open(shown); return verdict == ticket.Valid },
		"a sign-in at a vendor":          func() bool { return vendors.Validate(under) != "" },
		"a request on somebody's behalf": func() bool { return surfaces.Validate(behalf) != "" },
		"a browser turned on in one":     told,
	}
	for what, does := range counts {
		if !does() {
			t.Errorf("the premise: %s doesn't count before anybody is signed out", what)
		}
	}
	if waits, err := e.FleetKeyring().SignOut(t.Context(), "an-operation"); err != nil || waits != nil {
		t.Fatalf("everybody's end waits for %v (%v), want it over", waits, err)
	}
	for what, does := range counts {
		if does() {
			t.Errorf("%s from before everybody was signed out still counts", what)
		}
	}
	if is := sessions.Validate(t.Context(), e.SessionRows(), own); is.Row != session.RowEnded {
		t.Errorf("a session from before is taken for one that is %s (%s), want it over and no forgery", is.Row, is.Detail)
	}
	if _, its := e.boxTokens.Verify(boxed); !its {
		t.Error("a run that goes on has lost its way in from its box")
	}
	delete(b.cookies, session.HostCookieName)
	if !letsIn(signsIn()) {
		t.Error("whoever signs in anew isn't let in")
	}
}

// answersAsker is what somebody who asks for another key is answered: for the operation op that signs everybody out, or for a renewal where it is "".
func answersAsker(ctx context.Context, keyring *FleetKeyring, op string) ([]fleetkeys.Waiting, error) {
	if op == "" {
		return keyring.Renew(ctx)
	}
	return keyring.SignOut(ctx, op)
}

// WHO ASKS IS TOLD AT ONCE OF A NODE WHOSE FILE LACKS A KEY, which no waiting mends, and after five seconds of one that says nothing. It is the
// same for whoever signs everybody out.
//
// Mutations: wait those five seconds for a file too; wait without an end.
func TestWhoAsksForAKeyIsToldWhomItWaitsFor(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		does        func(t *testing.T, f *renewingFleet) *Engine // What the fleet is like, and the node that is asked.
		waits       []fleetkeys.Waiting
		least, most time.Duration
	}{
		"its file lacks a key": {waits: []fleetkeys.Waiting{{Node: "node-c", Needs: []string{"k2"}}}, most: 2 * time.Second,
			does: func(t *testing.T, f *renewingFleet) *Engine {
				t.Helper()
				_, stops := f.runs(t, "node-a", fileWith("k2", "k1"))
				f.runs(t, "node-c", fileWith("k1"))
				stops()
				a, _ := f.runs(t, "node-a", fileWith("k2"))
				return a
			}},
		"it says nothing": {waits: []fleetkeys.Waiting{{Node: "node-c"}}, least: fleetKeysAsked, most: fleetKeysAsked + time.Second,
			does: func(t *testing.T, f *renewingFleet) *Engine {
				t.Helper()
				a, _ := f.runs(t, "node-a", fileWith("k1"))
				c, _ := f.runs(t, "node-c", fileWith("k1"))
				c.stopFollowingKeys()
				return a
			}},
	} {
		for asked, op := range map[string]string{"of a renewal": "", "of everybody's end": "an-operation"} {
			t.Run(asked+" where "+name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					keyring := tc.does(t, newRenewingFleet()).FleetKeyring()
					time.Sleep(2 * fleetkeys.Anew)
					first, began := keyring.Stands().InUse.ID, time.Now()
					ctx, over := context.WithTimeout(t.Context(), time.Minute)
					defer over()
					waits, err := answersAsker(ctx, keyring, op)
					if took := time.Since(began); err != nil || !reflect.DeepEqual(waits, tc.waits) || took < tc.least || took > tc.most {
						t.Errorf("after %s the answer is that the new key waits for %+v (%v), want %+v after %s to %s", took, waits, err,
							tc.waits, tc.least, tc.most)
					}
					if is := keyring.Stands(); is.InUse.ID != first || is.Next == nil {
						t.Errorf("the keys stand as %+v, want %s in use and another one to come", is, first)
					}
					if again, err := keyring.WaitsFor(t.Context()); err != nil || !reflect.DeepEqual(again, tc.waits) {
						t.Errorf("asked who that is it says %+v (%v), want %+v", again, err, tc.waits)
					}
				})
			})
		}
	}
}

// A NODE THAT CAN'T OPEN THE KEY IN USE REFUSES TO RENEW IT, and says what its own file needs, however lately that key came. Whoever signs
// everybody out is answered with that node, since the end is made all the same.
func TestANodeThatCantOpenTheKeyInUseRefusesARenewal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newRenewingFleet()
		a, _ := f.runs(t, "node-a", fileWith("k1"))
		comesIntoUse(t, f.records, fileWith("k2"), "0b0b0b0b0b0b", 2)
		for _, wait := range []time.Duration{0, 2 * fleetkeys.Anew} {
			time.Sleep(wait)
			synctest.Wait()
			waits, err := a.FleetKeyring().Renew(t.Context())
			if !errors.Is(err, fleetkeys.ErrShut) || waits != nil ||
				!strings.Contains(err.Error(), `node-a needs the key called "k2" in its secrets.keys`) {
				t.Errorf("%s after the key came into use the answer is %v (%v), want it refused with what node-a needs", wait, waits, err)
			}
			waits, err = a.FleetKeyring().SignOut(t.Context(), "an-operation")
			if needs := []fleetkeys.Waiting{{Node: "node-a", Needs: []string{"k2"}}}; err != nil || !reflect.DeepEqual(waits, needs) {
				t.Errorf("%s after the key came into use everybody's end waits for %+v (%v), want %+v", wait, waits, err, needs)
			}
		}
		if is := a.FleetKeyring().Stands(); is.InUse.ID != "0b0b0b0b0b0b" || is.Next != nil {
			t.Errorf("the keys stand as %+v, want them as they were", is)
		}
	})
}
