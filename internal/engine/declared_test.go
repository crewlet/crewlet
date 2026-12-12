package engine_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
)

// IN A TEST, GITLET IS SIZED BY ITS CASE: a code-hosting test node refuses to
// build Gitlet with gitlet.cache_max_bytes, gitlet.max_transfers or
// gitlet.max_processes unset, or its memory undeclared, naming each one it
// lacks, brokertest.GitletCacheIn, GitletMemoryIn and the way out, and builds
// it with all declared. Under engine.SizedByTheMachine it passes the check
// (only the machine's room may still refuse it) and its broker may derive its
// limit too; a company hosting no code builds no host and is not asked.
//
// Mutations: build Gitlet without the check (the undeclared rows boot); ask
// for any one figure less (its row boots); ignore the opt-out (the derivation
// rows are refused); leave jetstream's opt-out off the context
// SizedByTheMachine makes (the broker's row is refused at the broker).
func TestATestsGitletIsSizedByItsCase(t *testing.T) {
	t.Parallel()
	gittest.RequireNode(t)
	undeclared := func(b *config.Bootstrap) {
		b.Gitlet.CacheMaxBytes, b.Gitlet.MaxTransfers, b.Gitlet.MaxProcesses = 0, 0, 0
	}
	derivedBroker := func(b *config.Bootstrap) { undeclared(b); b.Stream.StoreMaxBytes = 0 }
	const memory = "Gitlet's memory"
	every := []string{"gitlet.cache_max_bytes", "gitlet.max_transfers", "gitlet.max_processes", memory}
	for _, tc := range []struct {
		name     string
		unset    func(*config.Bootstrap)
		memory   bool
		machine  bool
		doc      string
		refusing []string
	}{
		{"none declared", undeclared, false, false, gitCompany, every},
		{"the budget unset", func(b *config.Bootstrap) { b.Gitlet.CacheMaxBytes = 0 }, true, false, gitCompany,
			[]string{"gitlet.cache_max_bytes"}},
		{"the lane unset", func(b *config.Bootstrap) { b.Gitlet.MaxTransfers = 0 }, true, false, gitCompany,
			[]string{"gitlet.max_transfers"}},
		{"the processes unset", func(b *config.Bootstrap) { b.Gitlet.MaxProcesses = 0 }, true, false, gitCompany,
			[]string{"gitlet.max_processes"}},
		{"the memory undeclared", nil, false, false, gitCompany, []string{memory}},
		{"all declared", nil, true, false, gitCompany, nil},
		{"a case about the derivation", undeclared, false, true, gitCompany, nil},
		{"a case about the derivation, its broker's limit too", derivedBroker, false, true, gitCompany, nil},
		{"a company that hosts no code", undeclared, false, false, noCodeCompany, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := gitletNodeBootstrap(t, nil)
			if tc.unset != nil {
				tc.unset(b)
			}
			ctx := t.Context()
			if tc.memory {
				ctx = brokertest.GitletMemoryIn(ctx)
			}
			if tc.machine {
				ctx = engine.SizedByTheMachine(ctx, "this case is about the figures a Gitlet node derives")
			}
			e, err := engine.New(ctx, engine.Options{
				Bootstrap: b, Company: parsedCompany(t, tc.doc),
				ActivatedAt: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC),
				GitHook:     gitlettest.HookCommand(t),
			})
			if err == nil {
				t.Cleanup(func() { e.Stop(context.WithoutCancel(t.Context())) })
			}
			switch {
			case tc.refusing == nil && (errors.Is(err, engine.ErrUndeclaredCodeCache) ||
				errors.Is(err, jetstream.ErrUndeclaredSize)):
				t.Fatalf("refused as undeclared: %v", err)
			case tc.refusing == nil && tc.machine:
				// THE ROOM MAY STILL REFUSE IT: the derived budget is the
				// machine's, which is this case's subject and not its
				// assertion.
			case tc.refusing == nil && err != nil:
				t.Fatalf("a node with Gitlet's figures declared, or hosting no code, refused: %v", err)
			case tc.refusing != nil && !errors.Is(err, engine.ErrUndeclaredCodeCache):
				t.Fatalf("Gitlet with %s unset answered %v, want engine.ErrUndeclaredCodeCache",
					strings.Join(tc.refusing, " and "), err)
			case tc.refusing != nil:
				for _, want := range append(slices.Clone(tc.refusing), "brokertest.GitletCacheIn",
					"brokertest.GitletMemoryIn", "engine.SizedByTheMachine") {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("the refusal does not name %s: %v", want, err)
					}
				}
				for _, field := range every {
					if !slices.Contains(tc.refusing, field) && strings.Contains(err.Error(), field) {
						t.Errorf("the refusal names %s, which the case declared: %v", field, err)
					}
				}
			}
		})
	}
}

// IN A TEST, A NODE ON AN EXTERNAL BROKER IS SIZED BY THE BROKER'S ACCOUNT:
// one whose account states no JetStream limit refuses to open its backends,
// naming externaltest.Start and the way out, BEFORE IT RESERVES ANYTHING: the
// unstated row's server caps below the smallest bucket a node derives, so a
// later check would meet the broker's refusal first. It opens on a stated
// limit, and under engine.SizedByTheMachine is not refused as undeclared.
//
// Mutations: open the backends without the check, or check only once the
// bucket is made (the unstated row meets the broker's refusal instead);
// refuse whatever the account states (the stated row is refused); ignore the
// opt-out (the derivation row is refused); name neither remedy (the refusal's
// words go red).
func TestATestsNodeOnAnExternalBrokerIsSizedByItsAccount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		unstated bool
		machine  bool
	}{
		{"an account that states its limit", false, false},
		{"an account that states none", true, false},
		{"a case about the derivation", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			refused := tc.unstated && !tc.machine
			start := externaltest.Start
			if tc.unstated {
				start = externaltest.StartUnstated
			}
			var configure []func(*server.Options)
			if refused {
				// HALF THE SMALLEST BUCKET A NODE DERIVES
				// (config.NatsObjectsMaxBytesFloor), so a node that reached
				// the bucket before the check would be refused by the broker
				// rather than by name, whatever the runner has free.
				configure = append(configure, func(o *server.Options) {
					o.JetStreamMaxStore = config.NatsObjectsMaxBytesFloor / 2
				})
			}
			url := start(t, queue.MaxPayloadBytes, configure...).URL()
			b := bootstrap(t, func(b *config.Bootstrap) {
				b.Stream.Type = config.StreamNATS
				b.Stream.URL = url
				b.Stream.Token = externaltest.Token
				b.Coordination.Type = config.CoordinationEmbeddedKV
			})
			ctx := t.Context()
			if tc.machine {
				ctx = engine.SizedByTheMachine(ctx, "this case is about what a node derives where its "+
					"broker's account states no limit")
			}
			back, err := engine.OpenBackends(ctx, b, parsedCompany(t, companyDoc), nil)
			if err == nil {
				t.Cleanup(func() { back.Close(context.WithoutCancel(t.Context())) })
			}
			if !refused {
				switch {
				case errors.Is(err, engine.ErrUndeclaredBrokerLimit):
					t.Fatalf("refused as undeclared: %v", err)
				case err != nil && !tc.machine:
					t.Fatalf("a node on a broker whose account states its limit did not open: %v", err)
				}
				// UNDER engine.SizedByTheMachine THE BROKER MAY STILL REFUSE
				// THE BUCKET: its reservation is the machine's, which is that
				// case's subject and not its assertion.
				return
			}
			if !errors.Is(err, engine.ErrUndeclaredBrokerLimit) {
				t.Fatalf("a node on a broker whose account states no limit opened with %v, want "+
					"engine.ErrUndeclaredBrokerLimit", err)
			}
			for _, want := range []string{"externaltest.Start", "engine.SizedByTheMachine"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal does not name %s: %v", want, err)
				}
			}
		})
	}
}
