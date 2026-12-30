package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/store"
)

// A SEED IS THE NODE'S WRITE, UNDER THE NODE'S OWN ID AND OF THE SYSTEM KIND.
// Nobody ran a command: the node read its -company file at boot, and which
// node did it is the fact somebody reading the history later needs. The
// revision says so, and so does the pointer every peer adopts it from — which
// used to carry nothing, so the peers recorded `peer` and the audit screen
// drew the seed as an operator's. Mutation: drop the origin from the seed's
// activation and the pointer check fails; record the seed under a constant
// name and the row check does.
func TestASeedIsRecordedAsTheSystems(t *testing.T) {
	t.Parallel()
	db := seedStore(t)
	fleet := coordmemory.NewFleet()
	if err := bootSeed(t, db, fleet, seedOf(parse(t, companyYAML)), fixtureCipher); err != nil {
		t.Fatalf("seed: %v", err)
	}
	active := fleetsRevision(t, db, fleet)
	if active.CreatedBy != testNode || active.CreatedByKind != iam.ActorSystem ||
		active.OperatorID != "" {
		t.Errorf("the seed is recorded as (%q, %q, %q), want (%q, system, no credential)",
			active.CreatedBy, active.CreatedByKind, active.OperatorID, testNode)
	}
	target, _, err := fleet.Target(t.Context())
	if err != nil {
		t.Fatalf("target: %v", err)
	}
	want := coord.RevisionOrigin{Author: testNode, AuthorKind: iam.ActorSystem, Source: "file"}
	got := target.Origin
	// The store keeps microseconds; the pointer carries the instant whole,
	// and a peer's copy lands at the store's precision too.
	if !got.CreatedAt.Truncate(time.Microsecond).Equal(active.CreatedAt) {
		t.Errorf("the pointer's origin was made at %v, want the row's %v",
			got.CreatedAt, active.CreatedAt)
	}
	got.CreatedAt = time.Time{}
	if got != want {
		t.Errorf("the pointer carries origin %+v, want %+v", got, want)
	}
}

// AN OFFLINE IMPORT REACHES THE FLEET AS ITS AUTHOR'S. `crewlet config import`
// run while the engine is stopped stores a revision that only this node's next
// boot publishes — and it must go up under whoever ran it, with the credential
// beside them, never under the node that happened to publish it.
func TestAPublishedLocalRevisionKeepsItsAuthor(t *testing.T) {
	t.Parallel()
	db := seedStore(t)
	document, err := json.Marshal(parse(t, companyYAML))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := secrets.Seal(fixtureCipher, document)
	if err != nil {
		t.Fatal(err)
	}
	written := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	if _, err := db.Configs().Offer(t.Context(), store.Offer{}, store.Revision{
		CreatedBy: "ops", CreatedByKind: iam.ActorOperator, OperatorID: "token:ops",
		Source: "file", Summary: "imported offline", Payload: sealed, CreatedAt: written,
	}); err != nil {
		t.Fatalf("store the offline import: %v", err)
	}
	fleet := coordmemory.NewFleet()
	if err := bootSeed(t, db, fleet, tierBSeed{Path: "company.yaml"}, fixtureCipher); err != nil {
		t.Fatalf("boot: %v", err)
	}
	target, found, err := fleet.Target(t.Context())
	if err != nil || !found {
		t.Fatalf("no pointer published: found=%v err=%v", found, err)
	}
	want := coord.RevisionOrigin{Author: "ops", AuthorKind: iam.ActorOperator,
		OperatorID: "token:ops", Source: "file", CreatedAt: written}
	if got := target.Origin; got.Author != want.Author || got.AuthorKind != want.AuthorKind ||
		got.OperatorID != want.OperatorID || got.Source != want.Source ||
		!got.CreatedAt.Equal(want.CreatedAt) {
		t.Errorf("the published pointer carries %+v, want %+v", got, want)
	}
}

// THE ENGINE'S WRITER RECORDS THE ACTOR IT IS HANDED. It is the reconcile
// loop's way onto the config surface, and the engine names itself — of the
// system kind — rather than leaving the surface to fill in a default, which
// read as an operator's on the audit screen.
func TestTheEnginesConfigWriterRecordsTheActorItIsHanded(t *testing.T) {
	t.Parallel()
	db := seedStore(t)
	fleet := coordmemory.NewFleet()
	if err := bootSeed(t, db, fleet, seedOf(parse(t, companyYAML)), fixtureCipher); err != nil {
		t.Fatalf("seed: %v", err)
	}
	surface, err := configapi.New(configapi.Options{Clock: fleettime.New(nil, nil),
		Store: db, Plane: fleet, Cipher: fixtureCipher, Node: "core-1",
		Secrets: fleetsecrets.New(fleet, fixtureCipher), Grants: noGrants{}, Statuses: fleet,
		Holders: func(context.Context, func(string) bool) (
			map[string]configapi.SeatHolder, error) {

			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("configapi.New: %v", err)
	}
	by := iam.Actor{Name: "reconcile loop", Kind: iam.ActorSystem}
	if err := (engineConfigWriter{surface: surface}).Reload(t.Context(),
		"reload after sealing", by); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	active := fleetsRevision(t, db, fleet)
	if active.CreatedBy != by.Name || active.CreatedByKind != by.Kind {
		t.Errorf("the engine's reload is recorded as (%q, %q), want (%q, %q)",
			active.CreatedBy, active.CreatedByKind, by.Name, by.Kind)
	}
}

// ONLY THE COMPANY'S OWN REFUSAL HOLDS A DISCONNECT: one that other writes kept overtaking is the
// engine's to make again, and nobody is asked for anything.
//
// Mutation: call every failure a refusal, and a race asks a person to change a setting.
func TestOnlyTheCompanysRefusalHoldsADisconnect(t *testing.T) {
	t.Parallel()
	silent := errors.New("the store did not answer")
	for _, tc := range []struct{ err, want error }{
		{&configapi.RacedError{Base: "r1", Current: "r2"}, integration.ErrDisconnectUnavailable},
		{&configapi.ValidationError{Err: errors.New("tracker.backend: nothing is connected")}, integration.ErrBlockNotRemoved},
		{integration.ErrMoved, nil},
		{silent, nil},
	} {
		got := disconnectFault(fmt.Errorf("configapi: %w", tc.err))
		for _, class := range []error{integration.ErrDisconnectUnavailable, integration.ErrBlockNotRemoved} {
			if is := errors.Is(got, class); is != errors.Is(tc.want, class) {
				t.Errorf("%v is %q: %t", tc.err, class, is)
			}
		}
		if !errors.Is(got, tc.err) {
			t.Errorf("%v lost its cause: %v", tc.err, got)
		}
	}
	if disconnectFault(nil) != nil {
		t.Error("a disconnect that went through has a fault")
	}
}

// noGrants is an engine nobody has signed in to any MCP server through.
type noGrants struct{}

func (noGrants) HeldMCPGrant(context.Context, string) (bool, error) { return false, nil }

func (noGrants) RevokeMCPServerGrant(context.Context, *config.MCPServer) (string, string, bool, error) {
	return "", "", false, nil
}

func (noGrants) GiveUpIntegrationGrant(context.Context, *config.Company, string) (string, string, bool, error) {
	return "", "", false, nil
}
