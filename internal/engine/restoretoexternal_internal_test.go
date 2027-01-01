package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
)

// A COMPANY THAT RAN ON ONE NODE GOES ON ON AN EXTERNAL BROKER, THERE WITH A SECOND NODE: a backup of the node, restored
// with its Tier A naming that broker, starts on the rows it had, applies what is written from then on, and a node with an
// empty database reads all of it. It is the way that a member refused for a store from a time alone is sent.
//
// Mutation: have the restore leave out the identity log's stream.
func TestALoneNodesCompanyGoesOnOnAnExternalBroker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	alone := mixedNode(t)
	identity := iamdomain.Domain{}.Name()
	had := alone.core.Load().log.Domain(identity).runner.Committed()
	dir, _ := backUp(t, alone)
	target := restoreTarget(t, *alone.boot)
	alone.Stop(context.Background())

	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	target.Stream = config.Stream{Type: config.StreamNATS, URL: srv.URL(), Token: externaltest.Token}
	target.Coordination.Type = config.CoordinationEmbeddedKV
	if _, err := Restore(ctx, target, RestoreOptions{From: dir}); err != nil {
		t.Fatalf("restore onto the external broker: %v", err)
	}
	moved, _ := bootNode(t, target, directoryConfig(t))
	if at := moved.core.Load().log.Domain(identity).runner.Committed(); at.Seq < had.Seq || had.Seq == 0 {
		t.Fatalf("it starts on the identity log at %+v, and stood at %+v", at, had)
	}
	applyIdentityRecord(t, moved)
	wrote := moved.core.Load().log.Domain(identity).runner.Committed()

	joins := *target
	joins.Node.ID, joins.Store.Path, joins.Store.ReplicatedPath = "second-node", filepath.Join(t.TempDir(), "crewlet.db"), ""
	SeedStore(t, &joins)
	second, _ := bootNode(t, &joins, directoryConfig(t))
	waitUntil(t, 2*time.Minute, "the second node to read what the first wrote", func() bool {
		at := second.core.Load().log.Domain(identity).runner.Committed()
		return at.Generation == wrote.Generation && at.Seq >= wrote.Seq
	})
}

// externalTarget is [restoreTarget] with its streams on a broker that somebody else runs, which the backup's other nodes may come back to.
func externalTarget(t *testing.T, boot config.Bootstrap) *config.Bootstrap {
	t.Helper()
	b := restoreTarget(t, boot)
	b.Stream = config.Stream{Type: config.StreamNATS, URL: externaltest.Start(t, queue.MaxPayloadBytes).URL(), Token: externaltest.Token}
	b.Coordination.Type = config.CoordinationEmbeddedKV
	return b
}

// AN EXTERNAL BROKER THAT IS ONE SERVER KEEPS ONE COPY OF A STREAM: a restore that is to keep more is refused, forced or not, with the streams there
// as they were. One that goes onto it takes back what the fleet was told while another broker had the servers.
//
// Mutations: ask for it after the streams are deleted; never ask; leave what the fleet was told; leave the stream that it was asked with, or take it
// for one of the company's.
func TestAnExternalBrokerOfOneServerKeepsOneCopy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	alone := mixedNode(t)
	if _, ok, err := alone.backends.Fleet.SetFleetSettings(ctx, coord.FleetSettings{Settings: json.RawMessage(`{"stream":{"replicas":3}}`),
		By: "ada", ByKind: iam.ActorHuman, At: time.Now().UTC()}); err != nil || !ok {
		t.Fatalf("SetFleetSettings = (%v, %v)", ok, err)
	}
	dir, m := backUp(t, alone)
	target := externalTarget(t, *alone.boot)
	alone.Stop(context.Background())

	// WHAT A KILLED RESTORE LEFT OF ITS QUESTION is nothing that this one would replace.
	left, err := openRestoreBroker(ctx, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = left.JetStream().CreateStream(ctx, natsjs.StreamConfig{Name: jetstream.CopiesTrial})
	left.Close()
	if err != nil {
		t.Fatal(err)
	}
	target.Stream.Replicas = 1
	report, err := Restore(ctx, target, RestoreOptions{From: dir})
	if err != nil || report.UntoldCopies != 3 || report.Copies != 1 {
		t.Fatalf("restore onto one external server: %v, in %d copies and taking back %d, want one and 3", err, report.Copies, report.UntoldCopies)
	}
	target.Stream.Replicas = 3
	for _, opts := range []RestoreOptions{{From: dir, Force: true, DryRun: true}, {From: dir, Force: true}} {
		if _, err := Restore(ctx, target, opts); !errors.Is(err, ErrRestoreTarget) || !strings.Contains(err.Error(), "stream.replicas is 3") {
			t.Errorf("in three copies, a dry run %t: %v, want it refused for stream.replicas", opts.DryRun, err)
		}
	}
	broker, err := openRestoreBroker(ctx, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(broker.Close)
	var there []string
	names := broker.JetStream().StreamNames(ctx)
	for name := range names.Name() {
		there = append(there, name)
	}
	if err := names.Err(); err != nil {
		t.Fatal(err)
	}
	for _, is := range m.Streams {
		if !slices.Contains(there, is.Name) {
			t.Errorf("the restore that was refused deleted %s", is.Name)
		}
	}
	if slices.Contains(there, jetstream.CopiesTrial) {
		t.Errorf("the stream %s is left, which the broker was asked with", jetstream.CopiesTrial)
	}
}
