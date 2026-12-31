package engine_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/personpush"
	"github.com/crewlet/crewlet/internal/pushdevice"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/webpush"
	"github.com/crewlet/crewlet/internal/webpush/webpushtest"
)

// THE BROWSER A PERSON IS TOLD ON ENDS WHEN THEY SIGN OUT EVERYWHERE, on a real
// node: its register, its identity rows and the push key the company mints on
// first use, stored where every peer reads the same one.
//
// STATED, NOT PRESSED: a press sends the browser's push service a message, and
// nothing here dials one.
//
// Mutation: build the devices over anything but the node's identity rows, or
// under a key of the node's own, and this is red.
func TestABrowserIsToldOfUntilItsPersonSignsOutEverywhere(t *testing.T) {
	t.Parallel()
	boot := bootstrap(t, func(b *config.Bootstrap) {
		brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
		b.API.ExternalURL = "https://crewlet.example.com"
	})
	e := newEngine(t, engine.Options{Bootstrap: boot, Company: parsedCompany(t, peopleDoc)})
	devices, store := e.PushDevices(), fleetsecrets.New(e.Backends().Fleet, peersCipher(t, boot, e.Backends().Fleet)).Estate()

	if _, err := store.Get(t.Context(), pushdevice.SecretName); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("a fresh company already holds %s (%v)", pushdevice.SecretName, err)
	}
	key, err := devices.ServerKey(t.Context())
	if err != nil {
		t.Fatalf("the company's push key: %v", err)
	}
	stored, err := store.Get(t.Context(), pushdevice.SecretName)
	if err != nil {
		t.Fatalf("asking for the push key stored none: %v", err)
	}
	if peer, err := webpush.NewKey(stored); err != nil || peer.Public() != key {
		t.Errorf("this node answers a key a peer does not read (%v)", err)
	}

	person, err := enrolAddress(t, e, "ada.lovelace", "ada@example.com", "ada-lovelace")
	if err != nil {
		t.Fatalf("enrol: %v", err)
	}
	lineage := uuid.Must(uuid.NewV7())
	now, err := e.IAM().Resolve(t.Context(), lineage.String(), person)
	if err != nil || !now.Person.Found {
		t.Fatalf("the person enrolled reads as %+v (%v)", now, err)
	}
	// A SESSION THAT HAS RUN OUT, whose row is gone from a node that covers it.
	caller := pushdevice.Caller{Person: uuid.MustParse(person), Proved: true, Session: coord.PushSession{
		Lineage: lineage.String(), Epoch: now.Person.Epoch, Generation: now.Generation, Start: now.Applied,
		KeyTag: runtoken.KeyTag(session.SigningDomain, peersCipher(t, boot, e.Backends().Fleet).ActiveKeyID())}}
	b := webpushtest.NewBrowser(t, "https://push.example.net/ada")
	kept, err := devices.Keep(t.Context(), caller, pushdevice.Stated{ServerKey: key,
		Groups:       []personpush.Group{personpush.GroupNeedsYou},
		Subscription: webpush.Subscription{Endpoint: b.Endpoint, P256dh: b.P256dh, Auth: b.Auth}})
	if err != nil || !kept.Added {
		t.Fatalf("her browser is kept as %+v (%v)", kept, err)
	}
	swept := func() int {
		// THE NODE'S OWN SWEEP, every job of it, which is where a device goes.
		if _, err := e.Maintenance().Tick(t.Context()); err != nil {
			t.Fatalf("the node's sweep: %v", err)
		}
		all, err := e.Backends().Fleet.ListPushDevices(t.Context())
		if err != nil {
			t.Fatalf("read the register: %v", err)
		}
		return len(all)
	}
	if held, err := devices.List(t.Context(), caller.Person); err != nil || len(held) != 1 || swept() != 1 {
		t.Errorf("signed out nowhere, she is told on %+v (%v), want her browser", held, err)
	}

	if _, err = e.IAMWriter().Revoke(t.Context(), person, statelog.NewOpID(time.Now(), ""),
		"signed out everywhere"); err != nil {
		t.Fatalf("sign out everywhere: %v", err)
	}
	if held, err := devices.List(t.Context(), caller.Person); err != nil || len(held) != 0 {
		t.Errorf("signed out everywhere, she is still told on %+v (%v)", held, err)
	}
	if left := swept(); left != 0 {
		t.Errorf("the register still holds %d devices once swept", left)
	}
}
