package engine

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/setup"
)

// syncingNow is what an access answer reads for kind's Syncing.
func syncingNow(a *SeatAccessAPI, kind integration.Kind) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.running[kind].n > 0
}

// connectedCompany connects SSH, with one agent on it.
func connectedCompany(t *testing.T) *Company {
	t.Helper()
	key := sshHostKey(t)
	return specCompany(t, fmt.Sprintf(sshToolsDoc, "true", key, key, "true", "api-1"))
}

// EVERY ACCESS SYNC ENDS IN ITS FOLLOW-UP, AND READS AS SYNCING UNTIL IT DOES.
//
// The follow-up is the check route's pass over the whole integration. Whether
// a person's action (answered once the seat's sync is done) or a save's sync
// (run after the apply), the tab reads as syncing while it runs, so it draws
// what the follow-up records. With no secret store here the sync fails with
// its own record, which still counts as a sync that ran.
//
// Mutation: drop the follow-up from either path, or release the mark before it
// runs, and a case here fails.
func TestAnAccessSyncEndsInItsFollowUpWhileItStillReadsAsSyncing(t *testing.T) {
	t.Parallel()
	company := connectedCompany(t)
	for name, afterSave := range map[string]bool{"an action": false, "a save": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := &Engine{}
			e.epoch.current.Store(company)
			fleet := func(context.Context) (*config.Company, string, error) {
				return company.Config, "rev-1", nil
			}
			api := e.SeatAccessAPI(fleet)
			kind := integration.KindSSH
			started := make(chan bool, 1)
			release, done := make(chan struct{}), make(chan struct{})
			err := api.Sync(t.Context(), setupapi.AccessSync{
				Kind: kind, Revision: "rev-1", Handles: []string{"sre"}, AfterSave: afterSave,
				Then: func(context.Context) {
					started <- syncingNow(api, kind)
					<-release
					close(done)
				},
			})
			if err != nil {
				t.Fatalf("Sync = %v", err)
			}
			select {
			case syncing := <-started:
				if !syncing {
					t.Fatal("the follow-up ran while the integration read as idle")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the sync never ran its follow-up")
			}
			if !syncingNow(api, kind) {
				t.Error("the integration stopped reading as syncing before its follow-up finished")
			}
			close(release)
			<-done
			deadline := time.Now().Add(5 * time.Second)
			for syncingNow(api, kind) {
				if time.Now().After(deadline) {
					t.Fatal("the integration still reads as syncing after its follow-up finished")
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

// A SAVE'S SYNC TAKES ITS TURN AS SOON AS THE ONE BEFORE IT ENDS.
//
// The reconcile loop takes the integration as the save's revision applies, and
// until the save's own sync has run the tab reads as syncing: every switch is
// locked and an agent the loop found refused still says Syncing.
//
// Mutation: wait [setup.RecordDeadline] between attempts, or give up at the
// second one.
func TestASavesSyncRunsAsSoonAsTheIntegrationIsFree(t *testing.T) {
	t.Parallel()
	company := connectedCompany(t)
	synctest.Test(t, func(t *testing.T) {
		runner := setup.NewRunner(nil, nil, nil)
		e := &Engine{setupRunner: func() *setup.Runner { return runner }}
		e.epoch.current.Store(company)
		kind := integration.KindSSH
		_, release, held, err := runner.Hold(t.Context(), kind)
		if err != nil || !held {
			t.Fatalf("the loop's hold = %v, %v", held, err)
		}
		api := e.SeatAccessAPI(func(context.Context) (*config.Company, string, error) {
			return company.Config, "rev-1", nil
		})
		ran := make(chan time.Time, 1)
		if err := api.Sync(t.Context(), setupapi.AccessSync{
			Kind: kind, Revision: "rev-1", Handles: []string{"sre"}, AfterSave: true,
			Then: func(context.Context) { ran <- time.Now() },
		}); err != nil {
			t.Fatalf("Sync = %v", err)
		}
		time.Sleep(5*time.Second + heldRetry/2)
		select {
		case <-ran:
			t.Fatal("the save's sync ran beside the one that held the integration")
		default:
		}
		freed := time.Now()
		release()
		if waited := (<-ran).Sub(freed); waited > heldRetry {
			t.Errorf("the save's sync ran %s after the integration was free, want within %s",
				waited, heldRetry)
		}
		synctest.Wait()
		if syncingNow(api, kind) {
			t.Error("the integration still reads as syncing after the save's sync")
		}
	})
}

// WHAT A COMPANY SAVED FOR A CONNECTION IS TRIED AS SOON AS THIS NODE RUNS IT, and never with
// the answers before it. That is the check alone: the agents there wait for the loop's pass.
//
// Mutations: run it before the answers are there; sync the agents first; leave it to the loop.
func TestACompanysSaveIsTriedOnceThisNodeRunsIt(t *testing.T) {
	t.Parallel()
	of := func(url string) *Company {
		cfg, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed + atDesk(url, "true")))
		if err != nil {
			t.Fatal(err)
		}
		return &Company{Config: cfg}
	}
	before, saved := of("https://one.example.com"), of("https://two.example.com")
	synctest.Test(t, func(t *testing.T) {
		e := &Engine{setupRunner: func() *setup.Runner {
			t.Error("an agent's account is synced, want the check alone")
			return setup.NewRunner(nil, nil, nil)
		}}
		e.epoch.current.Store(before)
		api := e.SeatAccessAPI(func(context.Context) (*config.Company, string, error) {
			return saved.Config, "rev-2", nil
		})
		tried := make(chan time.Time, 1)
		if err := api.Sync(t.Context(), setupapi.AccessSync{
			Kind: "desk", Revision: "rev-2", Company: true, AfterSave: true,
			Then: func(context.Context) { tried <- time.Now() },
		}); err != nil {
			t.Fatalf("Sync = %v", err)
		}
		time.Sleep(appliedWait / 2)
		select {
		case <-tried:
			t.Fatal("the connection was tried with the answers from before the save")
		default:
		}
		if !syncingNow(api, "desk") {
			t.Error("the connection reads as idle while its check is owed")
		}
		e.epoch.current.Store(saved)
		ran := time.Now()
		if waited := (<-tried).Sub(ran); waited > time.Second {
			t.Errorf("the connection was tried %s after this node ran what was saved, want at once", waited)
		}
		synctest.Wait()
		if syncingNow(api, "desk") {
			t.Error("the connection still reads as syncing after its check")
		}
	})
}
