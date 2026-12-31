package api

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// A NODE THAT TRIMS ITS LOGS ANSWERS THE RETENTION QUESTION, AND ONE THAT ARMED NO
// TRIM HAS NONE. [RetentionSource] is the one constructor `crewlet run` and the
// end-to-end harness both wire, so what it answers for each kind of node is what
// each surface serves: a node without `data` trims nothing and has no floor it
// published, and a report of zeros there would claim a perfectly trimmed log.
//
// Mutation: answer a source whatever TrimArmed says and the node without a trim
// registers the question; answer nil always and the node in service loses it.
// Each goes red.
func TestARetentionSourceIsAnsweredWhereATrimRuns(t *testing.T) {
	t.Parallel()
	source := RetentionSource(nodeEngine(t))
	if source == nil {
		t.Fatal("a node in service answers no retention question")
	}
	if _, ok := source(t.Context()).(statelog.Report); !ok {
		t.Errorf("a node in service answers its retention question with %T, "+
			"want its trim's report", source(t.Context()))
	}
	if RetentionSource(&engine.Engine{}) != nil {
		t.Error("a node that armed no trim answers a retention question")
	}
}

// nodeEngine boots a real engine: a data node on an embedded stream in a
// directory of its own, running a two-seat company on Worklet and Doclet.
func nodeEngine(t *testing.T) *engine.Engine {
	t.Helper()
	e, _ := bootNode(t)
	return e
}

// bootNode is [nodeEngine] with the Tier A it booted on, for a case that signs
// what the node's fleet signs — a box's token, over its keyring. Its roles are
// undeclared, so every role, gitlet among them; its company hosts no code.
//
// ITS STORE IS SEEDED from the binary's migrated image ([storetest.Seed]), as
// the engine's own SeedStore rule has it: no case here is about migrating.
// And its keyring is drawn through the minter `crewlet secrets keygen` uses,
// because every state-log record is signed under one and a node without one
// refuses to start.
//
// Each shape changes the Tier A before the node boots on it.
func bootNode(t *testing.T, shapes ...func(*config.Bootstrap)) (*engine.Engine, *config.Bootstrap) {
	t.Helper()
	dir := brokertest.TempDir(t)
	boot := config.DefaultBootstrap()
	boot.Store.Path = filepath.Join(dir, "crewlet.db")
	brokertest.StoreIn(&boot.Stream, filepath.Join(dir, "stream"))
	boot.API.Auth.Admin = iam.AdminServe
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatalf("no randomness for the keyring: %v", err)
	}
	boot.Secrets.ActiveKeyID = "test"
	boot.Secrets.Keys = []config.SecretKey{{ID: "test", Material: secrets.EncodeKey(key)}}
	for _, shape := range shapes {
		shape(&boot)
	}
	if !engine.HoldsEstate(&boot) {
		t.Fatal("the premise: the default bootstrap holds no estate, so this " +
			"node would be no data node")
	}
	storetest.Seed(t, store.EstateNode, boot.Store.Path)
	storetest.Seed(t, store.EstateReplicated,
		store.ReplicatedPath(boot.Store.Path, boot.Store.ReplicatedPath))
	company, err := config.ParseCompany([]byte(`
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    primary:
      model: claude-sonnet-5
roles:
  - name: CEO
    handle: ceo
    llm: primary
  - name: CTO
    handle: cto
    llm: primary
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	e, err := engine.New(t.Context(), engine.Options{Bootstrap: &boot, Company: company})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	return e, &boot
}
