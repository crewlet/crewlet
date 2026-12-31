package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/gitlet/host"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// storesAnew gives b a database of its own, and a broker's store, each that is asked for with nothing in it yet.
func storesAnew(t *testing.T, b *config.Bootstrap, database, broker bool) {
	t.Helper()
	if database {
		b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
		SeedStore(t, b)
	}
	if broker {
		brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	}
}

// opened is b's backends, until the case ends or closes them.
func opened(t *testing.T, b *config.Bootstrap) *Backends {
	t.Helper()
	back, err := OpenBackends(t.Context(), b, nil)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.WithoutCancel(t.Context())) })
	return back
}

// comesIntoUse has a new key called id come into use on the fleet whose store is records, under that number and sealed under b's file's,
// and gives the key.
func comesIntoUse(t *testing.T, records coord.FleetKeyRecords, b *config.Bootstrap, id string, number int) string {
	t.Helper()
	return cameIntoUse(t, records, b, id, number, fleettime.New(nil, nil).Started())
}

// cameIntoUse is comesIntoUse for a key that has been in use since then.
func cameIntoUse(t *testing.T, records coord.FleetKeyRecords, b *config.Bootstrap, id string, number int, since fleettime.Started) string {
	t.Helper()
	file, err := keysIn(b)
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := secrets.NewCipher(file)
	if err != nil {
		t.Fatal(err)
	}
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	material := secrets.EncodeKey(key)
	sealed, err := cipher.Encrypt(material, fmt.Sprintf("fleet key %s %d", id, number))
	if err != nil {
		t.Fatal(err)
	}
	held, err := records.FleetKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	named := ""
	for _, is := range held {
		if is.Use == 1 {
			named = is.Store
		}
	}
	is := coord.FleetKey{ID: id, Rank: number, MadeAt: since, By: "node-z", Use: number, UsedSince: since, Store: named, Sealed: []string{sealed}}
	if _, ok, err := records.CreateFleetKey(t.Context(), is); err != nil || !ok {
		t.Fatalf("CreateFleetKey(%s) = (%v, %v)", is.Name(), ok, err)
	}
	return material
}

// A NODE GOES BY ITS FLEET'S KEYS, whichever of the two places that keep them is left: the fleet's store, or its own database, which puts
// them back there. Where both are new, and there is nothing else either, so is the fleet.
//
// Mutation: open them without the node's own copy, or go by its file's.
func TestANodeGoesByItsFleetsKeysWhicheverPlaceIsLeft(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	before := ""
	for _, start := range []struct {
		name                   string
		database, broker, same bool
	}{
		{"the first start", true, true, false},
		{"the next", false, false, true},
		{"one with another database", true, false, true},
		{"one with another broker's store", false, true, true},
		{"one with another of each", true, true, false},
	} {
		storesAnew(t, &b, start.database, start.broker)
		back := opened(t, &b)
		ring, _ := back.Keys.Sealing().Ring()
		held, err := back.Fleet.FleetKeys(t.Context())
		back.Close(t.Context())
		if err != nil || len(held) != 1 || held[0].ID != ring.ActiveID || held[0].Use != 1 {
			t.Fatalf("%s goes by %q, and the fleet has %+v (%v), want that one alone, in use", start.name, ring.ActiveID, held, err)
		}
		if ring.ActiveID == b.Secrets.ActiveKeyID || (ring.ActiveID == before) != start.same {
			t.Errorf("%s goes by %q and the one before it by %q, want the same: %v", start.name, ring.ActiveID, before, start.same)
		}
		before = ring.ActiveID
	}
}

// A FLEET THAT KEPT ITS LOGS AND LOST ITS KEYS IS MADE NONE ANEW, neither by a node nor by a command: it would open nothing of what is in them. A
// node that has a copy puts them back, and then every other starts.
//
// Mutation: take each fleet without a key for a new one, or make one before that is asked.
func TestAFleetThatKeptItsLogsAndLostItsKeysIsMadeNone(t *testing.T) {
	t.Parallel()
	ran := testBootstrap(t)
	storesAnew(t, &ran, true, true)
	back := opened(t, &ran)
	first, _ := back.Keys.Sealing().Ring()
	js := jetStreamOf(t, back)
	if _, err := js.CreateStream(t.Context(), natsjs.StreamConfig{Name: registeredStreams()[0], MaxBytes: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	lost := 0
	for name := range js.KeyValueStoreNames(t.Context()).Name() {
		if strings.HasSuffix(name, "_statelog_positions") {
			lost++
			if err := js.DeleteKeyValue(t.Context(), name); err != nil {
				t.Fatal(err)
			}
		}
	}
	back.Close(t.Context())
	joins := ran
	storesAnew(t, &joins, true, false)
	for what, start := range map[string]func() error{
		"a node that has no copy of the keys": func() error { _, err := OpenBackends(t.Context(), &joins, nil); return err },
		"a command":                           func() error { _, err := OpenFleetStore(t.Context(), &joins); return err },
	} {
		if err := start(); lost != 1 || !errors.Is(err, ErrKeysLost) || !strings.Contains(err.Error(), "1 log,") {
			t.Fatalf("%d buckets were lost, and %s is answered %v, want that they are lost and there is 1 log", lost, what, err)
		}
	}
	for _, node := range []struct {
		name string
		b    *config.Bootstrap
	}{{"the node that ran before", &ran}, {"the one that was refused", &joins}} {
		back := opened(t, node.b)
		ring, _ := back.Keys.Sealing().Ring()
		back.Close(t.Context())
		if ring.ActiveID != first.ActiveID || len(ring.Keys) != 1 {
			t.Errorf("%s goes by %q of %d keys, want %q alone, which the fleet had", node.name, ring.ActiveID, len(ring.Keys), first.ActiveID)
		}
	}
}

// unsaidFleet is a fleet of which nobody can say what it activated, or which secrets it has.
type unsaidFleet struct {
	sharedFleet
	target, secrets error
}

func (f unsaidFleet) Target(ctx context.Context) (coord.Activation, bool, error) {
	if f.target != nil {
		return coord.Activation{}, false, f.target
	}
	return f.sharedFleet.Target(ctx)
}

func (f unsaidFleet) SecretValues(ctx context.Context) ([]coord.SecretRecord, error) {
	if f.secrets != nil {
		return nil, f.secrets
	}
	return f.sharedFleet.SecretValues(ctx)
}

// A FLEET IS A NEW ONE ONLY WHERE THERE IS NOTHING UNDER ITS KEYS, each of which is named. What can't be read isn't taken for nothing.
//
// Mutation: leave one of them out, or take one that can't be read for one that isn't there.
func TestAFleetWithSomethingUnderItsKeysIsNoNewOne(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	storesAnew(t, &b, true, true)
	js, at := jetStreamOf(t, opened(t, &b)), jsprovision.Clustered(false).Timing()
	fleet := func(company bool, credentials ...string) *coordmem.Fleet {
		t.Helper()
		f := coordmem.NewFleet()
		if company {
			if _, err := f.Activate(t.Context(), coord.ActivationRequest{RevisionID: "rev-1", Payload: []byte("{}"), At: time.Now(),
				Origin: coord.RevisionOrigin{Author: "ada", AuthorKind: iam.ActorHuman, Source: "api", CreatedAt: time.Now()}}); err != nil {
				t.Fatal(err)
			}
		}
		for _, name := range credentials {
			if err := f.PutSecret(t.Context(), coord.SecretRecord{Name: name, Value: "sealed", KeyID: "k1", UpdatedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
		}
		return f
	}
	is := func(f coord.Fleet, has string) {
		t.Helper()
		err := newFleet(t.Context(), at, f, js)
		if has == "" && err != nil {
			t.Errorf("a fleet with nothing is answered %v", err)
		}
		if has != "" && (!errors.Is(err, ErrKeysLost) || !strings.Contains(err.Error(), "its broker has "+has+", which")) {
			t.Errorf("a fleet with %s is answered %v", has, err)
		}
	}
	is(fleet(false), "")
	is(fleet(true), "a company")
	is(fleet(false, "A_TOKEN"), "1 secret")
	for _, name := range registeredStreams()[:2] {
		if _, err := js.CreateStream(t.Context(), natsjs.StreamConfig{Name: name, MaxBytes: 1 << 20}); err != nil {
			t.Fatal(err)
		}
	}
	is(fleet(false), "2 logs")
	is(fleet(true, "A_TOKEN", "ANOTHER"), "a company, 2 secrets and 2 logs")

	unread := errors.New("the store has no leader")
	for what, f := range map[string]coord.Fleet{
		"what it activated": unsaidFleet{sharedFleet: fleet(false), target: unread},
		"its secrets":       unsaidFleet{sharedFleet: fleet(false), secrets: unread},
	} {
		if err := newFleet(t.Context(), at, f, js); !errors.Is(err, unread) {
			t.Errorf("where %s can't be read it is answered %v, want that", what, err)
		}
	}
	over, end := context.WithCancel(t.Context())
	end()
	if err := newFleet(over, at, fleet(false), js); !errors.Is(err, context.Canceled) {
		t.Errorf("where its logs can't be looked for it is answered %v, want that", err)
	}
}

// askedForKeys is a fleet that nobody answers for on its keys, and that keeps until when it was asked for them.
type askedForKeys struct {
	sharedFleet
	until time.Time
}

func (f *askedForKeys) FleetKeys(ctx context.Context) ([]coord.FleetKey, error) {
	f.until, _ = ctx.Deadline()
	return nil, errors.New("the store has no leader")
}

// A START WAITS FOR THE FLEET'S KEYS NO LONGER THAN FOR ITS BUCKETS, whoever doesn't answer.
//
// Mutation: ask on the start's own context, which nothing ends.
func TestAStartAsksForTheKeysInOneWindow(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	fleet := &askedForKeys{sharedFleet: coordmem.NewFleet()}
	if err := openKeys(t.Context(), &b, "node-1", &Backends{Fleet: fleet, Store: db}, nil); err == nil {
		t.Fatal("it starts with no answer")
	}
	window := jsprovision.Clustered(false).SequenceBudget()
	if fleet.until.IsZero() || fleet.until.After(time.Now().Add(window)) { //fixedwait:stated the end that a start sets to what it asks
		t.Errorf("a start asks for the keys until %s, want within %s", fleet.until, window)
	}
}

// A RECORD UNDER A KEY THAT ITS NODE HASN'T HEARD OF YET IS APPLIED: the log has the node read the fleet's keys before it keeps the record as
// one that this node can't open.
//
// Mutation: hand the logs nothing to look for a key with.
func TestALogLooksForAKeyAmongTheFleets(t *testing.T) {
	t.Parallel()
	e, b := retentionNode(t)
	e.stopFollowingKeys()
	const next = "222222222222"
	domain, material := iamdomain.Domain{}, comesIntoUse(t, e.backends.Fleet, &b, next, 2)
	signer, err := recordseal.NewSigner(domain.Name(), recordseal.OneKey(next, material))
	if err != nil {
		t.Fatal(err)
	}
	rec := enrolRecord(t, uuid.Must(uuid.NewV7()).String(), "a.peer", "")
	payload, err := iamdomain.Encode(rec)
	if err != nil {
		t.Fatal(err)
	}
	running := e.core.Load().log.Domain(domain.Name())
	seq, _, err := running.log.Append(t.Context(), rec.Subject.Wire(), "", nil, signer.Seal(payload))
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 20*time.Second, "the log to pass the record", func() bool { return running.runner.Committed().Seq >= seq })
	if held, lacks := running.runner.Deferred(); lacks {
		t.Errorf("it keeps the record at %s as one that it can't open, and its key is in the fleet's store", held.Position)
	}
}

// A RUNNING ENGINE GOES BY EACH KEY THAT COMES INTO USE, from the next thing on that it encrypts, signs or mints, and still opens what it sealed
// before. It hears of them until it stops.
//
// Mutation: don't follow them, have one of the three go by the keys as they were at the start, or go on after the stop.
func TestARunningEngineSealsUnderTheKeyThatCameIntoUse(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNodeOf(t, nativeCleanupCompany)
	const next = "222222222222"
	seals := func() (sealed, under string) {
		t.Helper()
		sealed, err := e.cipher.Encrypt("a word", "a test")
		if err != nil {
			t.Fatal(err)
		}
		under, _ = secrets.EnvelopeKeyID(sealed)
		return sealed, under
	}
	before, first := seals()
	if first == next || first == e.boot.Secrets.ActiveKeyID {
		t.Fatalf("it seals under %q, want the fleet's own key", first)
	}
	key := comesIntoUse(t, e.backends.Fleet, e.boot, next, 2)
	// Two judges that have that key alone.
	domain, _ := e.nodeWire.Domains()
	orders, err := recordseal.NewVerifier(domain, recordseal.Keyring{ActiveID: next, Keys: []recordseal.Key{{ID: next, Material: key}}})
	if err != nil {
		t.Fatal(err)
	}
	boxes, err := host.NewBoxTokens(runtoken.OneKey(next, key), e.FleetTime())
	if err != nil {
		t.Fatal(err)
	}
	for what, goes := range map[string]func() bool{
		"encrypt": func() bool { _, under := seals(); return under == next },
		"sign an order": func() bool {
			signed, err := e.nodeWire.SealRequest(nodeRequest{ID: "an-order", Deadline: time.Now().Add(time.Minute), Op: NodeStop})
			_, verdict := orders.Open(signed)
			return err == nil && verdict == recordseal.Verified
		},
		"mint a box's token": func() bool {
			token, err := e.boxTokens.Mint(host.BoxRunRef{TurnID: "a-turn", LaunchID: uuid.NewString()})
			_, its := boxes.Verify(token)
			return err == nil && its
		},
	} {
		waitUntil(t, 20*time.Second, "it to "+what+" under the key that came into use", goes)
	}
	if word, err := e.cipher.Decrypt(before, "a test"); err != nil || word != "a word" {
		t.Errorf("what it sealed before opens as (%q, %v)", word, err)
	}
	if says, both := e.harnessReads(), slices.Sorted(slices.Values([]string{first, next})); !slices.Equal(says.Keys, both) {
		t.Errorf("it tells the others that it opens what is under %v, want %v", says.Keys, both)
	}
	e.Stop(context.WithoutCancel(t.Context()))
	select {
	case <-e.keysFollowed.done:
	default:
		t.Error("it has stopped, and goes on following the keys")
	}
}

// A NODE THAT CAN'T OPEN THE FLEET'S KEYS TAKES NO ORDER while its engine is down, since it couldn't tell one from a stranger's. The fleet is
// told that it is down all the same, its log says why it takes none, once, and it takes them as soon as it can.
//
// Mutation: say nothing of it to the fleet; take them; say so at each beat, or never; never look again.
func TestANodeDownThatCannotOpenTheKeysTakesNoOrders(t *testing.T) {
	for name, shut := range map[string]error{"its file doesn't open them": fleetkeys.ErrShut, "there is none yet": errNoKeyYet} {
		logs := captureLogs(t)
		synctest.Test(t, func(t *testing.T) {
			f := newToldFleet()
			asks := f.broker.Client()
			if err := asks.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = asks.Stop(context.WithoutCancel(t.Context())) })
			taken := func() int {
				answers, err := asks.Ask(t.Context(), nodeOrderSubject("node-a"), []byte("no order"), 1)
				if err != nil && !errors.Is(err, queue.ErrNobodyServes) {
					t.Error(err)
				}
				return len(answers)
			}
			w := into(f)
			w.is(func() { w.shut = fmt.Errorf("the fleet's keys: %w", shut) })
			w.failing(t, "stand-in").Start(t.Context())
			for range 2 {
				time.Sleep(awayTTL)
				synctest.Wait()
				if entry, away := standsAs(t, w, "node-a"); !away || entry.State != coord.AwayFailed || taken() != 0 {
					t.Errorf("where %s the record says %+v (standing: %v) and it takes %d orders, want it down, and none", name, entry, away, taken())
				}
			}
			w.is(func() { w.shut = nil })
			time.Sleep(awayTTL)
			synctest.Wait()
			if taken() != 1 {
				t.Errorf("once it has them it takes %d orders, want each", taken())
			}
		})
		says := 0
		for _, line := range logs.records(t) {
			if line["msg"] == "node_down_takes_no_orders" && strings.Contains(fmt.Sprint(line["error"]), shut.Error()) {
				says++
			}
		}
		if says != 1 {
			t.Errorf("where %s its log says so %d times, want once", name, says)
		}
	}
}

// WHAT STANDS IN FOR AN ENGINE GOES BY THE FLEET'S KEYS from when it first needs them, and by each that comes into use from then on. It makes
// none where the fleet has none.
//
// Mutation: read them once, make one, or go on following them once it is closed.
func TestWhatStandsInForAnEngineGoesByTheFleetsKeys(t *testing.T) {
	t.Parallel()
	fleet, b := coordmem.NewFleet(), testBootstrap(t)
	file, err := keysIn(&b)
	if err != nil {
		t.Fatal(err)
	}
	beside := besideTheEngine(fleet, file, "node-a")
	beside.close() // Nothing yet.
	if wire, err := beside.wire(t.Context()); wire != nil || !errors.Is(err, errNoKeyYet) {
		t.Fatalf("where the fleet has no key it signs with %v (%v)", wire, err)
	}
	if held, err := fleet.FleetKeys(t.Context()); err != nil || len(held) != 0 {
		t.Fatalf("it made the fleet a key: %+v (%v)", held, err)
	}
	first, _ := fleetKeysOn(t, fleet, &b).Sealing().Ring() // As a node does.
	wire, err := beside.wire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if again, err := beside.wire(t.Context()); again != wire || err != nil {
		t.Errorf("asked again it is another one (%v)", err)
	}
	const next = "222222222222"
	comesIntoUse(t, fleet, &b, next, 2)
	both := slices.Sorted(slices.Values([]string{first.ActiveID, next}))
	waitUntil(t, 20*time.Second, "it to hear of the key that came into use", func() bool { return slices.Equal(wire.HeldKeys(), both) })
	order, _ := wire.Domains()
	node, err := recordseal.NewVerifier(order, fleetKeysOn(t, fleet, &b).Signing())
	if err != nil {
		t.Fatal(err)
	}
	signed, err := wire.SealRequest(nodeRequest{ID: "an-order", Deadline: time.Now().Add(time.Minute), Op: NodeStop})
	if err != nil {
		t.Fatal(err)
	}
	if _, verdict := node.Open(signed); verdict != recordseal.Verified {
		t.Errorf("a node judges what it signs %s", verdict)
	}
	beside.close()
	select {
	case <-beside.follows.done:
	default:
		t.Error("it is closed, and goes on following the keys")
	}
}

// ONE OF THE KEYS THAT THE BACKUP'S NODE HAD IS ENOUGH, since each of the fleet's own is sealed under every key of a file. What counts is the key,
// and not what it is called.
//
// Mutation: ask for each of them, or go by their names.
func TestAnyKeyOfTheBackupsNodeIsEnough(t *testing.T) {
	t.Parallel()
	b := twoKeyBootstrap(t)
	ref := func(id string, key config.SecretKey) backup.KeyRef {
		t.Helper()
		fingerprint, err := backup.KeyFingerprint(key.Material)
		if err != nil {
			t.Fatal(err)
		}
		return backup.KeyRef{ID: id, Fingerprint: fingerprint}
	}
	older, active := b.Secrets.Keys[0], b.Secrets.Keys[1]
	for name, tc := range map[string]struct {
		had  []backup.KeyRef
		says []string
	}{
		"both":                            {[]backup.KeyRef{ref(older.ID, older), ref(active.ID, active)}, nil},
		"the one that isn't active alone": {[]backup.KeyRef{ref(older.ID, older)}, nil},
		"one of them, beside another":     {[]backup.KeyRef{ref("gone", active), ref(active.ID, active)}, nil},
		"none that is in the file":        {[]backup.KeyRef{ref("gone", active)}, []string{`"gone"`, `"test" and "test-2"`}},
		"another that is called the same": {[]backup.KeyRef{ref(older.ID, active)}, []string{`"test"`, "fingerprints differ"}},
		"none that its manifest names":    {nil, nil},
	} {
		err := keysHeld(&b, backup.Manifest{Keys: tc.had})
		if tc.says == nil && err != nil {
			t.Errorf("%s: %v, want it taken", name, err)
		}
		for _, says := range tc.says {
			if !errors.Is(err, ErrKeyMissing) || !strings.Contains(err.Error(), says) {
				t.Errorf("%s: %v, want it refused saying %s", name, err, says)
			}
		}
	}
}
