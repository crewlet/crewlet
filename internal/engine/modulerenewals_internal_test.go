package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/setup"
)

// depotRow is where the token of the connection that [depotNodes] have is kept.
const depotRow = "module/module_desk/access"

// depotNodes are two nodes of a company that is connected to a parts depot, at which a person
// made the refresh token pasted-1, and the depot.
func depotNodes(t *testing.T) (a, b *Engine, shelves *moduletest.Shelves) {
	t.Helper()
	shelves = &moduletest.Shelves{}
	shelves.Make("pasted-1")
	a, _ = sealingEngine(t, "https://desk.example.com")
	a.UseConfigWriter(&reloadingWriter{})
	a.backends.Coord, a.testNode = coordmem.New(), "node-a"
	b = &Engine{backends: a.backends, cipher: a.cipher, testNode: "node-b"}
	a.connections.http = httpxtest.InProcess(t, shelves)
	b.connections.http = a.connections.http
	paste(t, a, "DEPOT_SECRET", "cs-1")
	paste(t, a, "DEPOT_REFRESH", "pasted-1")
	b.refreshSecrets(t.Context())
	for _, e := range []*Engine{a, b} {
		runs(t, e, atDepot("${DEPOT_REFRESH}"), moduletest.Depot)
	}
	return a, b, shelves
}

// atDepot is the company's connection to the depot with that refresh token.
func atDepot(refresh string) string {
	return `integrations: {desk: {settings: {url: "https://depot.example.com", client_secret: "${DEPOT_SECRET}", refresh_token: "` +
		refresh + `"}}}` + "\n"
}

// paste seals value on e's node, as a person's save does.
func paste(t *testing.T, e *Engine, name, value string) {
	t.Helper()
	sink, err := e.SetupSink(testParty)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(sink.Record(t.Context(), name, value), sink.Flush(t.Context())); err != nil {
		t.Fatal(err)
	}
}

// listShelves is a request of e's that is signed with the depot's token.
func listShelves(ctx context.Context, e *Engine) error {
	c, err := e.connection("desk")
	if err != nil {
		return err
	}
	by, err := e.moduleSender(c)
	if err != nil {
		return err
	}
	tool, _ := c.Module.Tool("shelves")
	_, err = by.caller.Send(ctx, &tool.Request, call.For{Agent: "ada"})
	return err
}

func asksDepot(t *testing.T, shelves *moduletest.Shelves, want ...string) {
	t.Helper()
	if got := shelves.Asked(); !slices.Equal(got, want) {
		t.Errorf("the depot was asked with %q, want %q", got, want)
	}
}

// THE PASS AFTER A SAVE AND EVERY NODE'S REQUESTS SHARE ONE TOKEN, which a value that works once
// brought, and the next value with it is where no operator surface reads.
func TestAFleetSharesWhatAModuleRenews(t *testing.T) {
	t.Parallel()
	a, b, shelves := depotNodes(t)
	pass, _ := a.connectionPass("desk")
	sink, err := a.SetupSink(testParty)
	if err != nil {
		t.Fatal(err)
	}
	if findings, err := pass.Run(t.Context(), setup.PassInput{Sink: sink, By: testParty}); err != nil || len(findings) > 0 {
		t.Errorf("the pass says %+v, %v", findings, err)
	}
	var all sync.WaitGroup
	for _, e := range []*Engine{a, b, a, b} {
		all.Go(func() {
			if err := listShelves(t.Context(), e); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	asksDepot(t, shelves, "pasted-1")

	estate, err := b.fleetReady()
	if err != nil {
		t.Fatal(err)
	}
	if held, _, err := estate.Held(t.Context(), depotRow); err != nil || !strings.Contains(held.Value, "refresh-001") {
		t.Errorf("the fleet keeps %q, %v", held.Value, err)
	}
	seal, err := a.sealer(testParty)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := seal.store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(listed, func(r secrets.Record) bool { return !strings.HasPrefix(r.Name, "DEPOT_") }) {
		t.Errorf("an operator is shown %+v", listed)
	}
}

// A NODE THAT HAS NOT HEARD OF WHAT WAS PASTED ANEW asks with nothing older: it reads the store
// again once it is its turn.
func TestANodeReadsWhatWasPastedBeforeItAsks(t *testing.T) {
	t.Parallel()
	a, b, shelves := depotNodes(t)
	shelves.Make("pasted-2")
	paste(t, a, "DEPOT_REFRESH", "pasted-2")
	if got, _ := b.LookupSecret("DEPOT_REFRESH"); got != "pasted-1" {
		t.Fatalf("the other node knows of %q already", got)
	}
	for _, e := range []*Engine{b, a} {
		if err := listShelves(t.Context(), e); err != nil {
			t.Error(err)
		}
	}
	asksDepot(t, shelves, "pasted-2")
}

// A CHANGE THAT NOBODY SAVED USES NOTHING UP, whoever wants to know what it would offer.
func TestAChangeNobodySavedUsesNothingUp(t *testing.T) {
	t.Parallel()
	a, _, shelves := depotNodes(t)
	paste(t, a, "ANOTHER_REFRESH", "pasted-1")
	draft := revised(t, a, atDepot("${ANOTHER_REFRESH}"), moduletest.Depot).Config
	reads, err := a.readsOf("desk", draft)
	if err != nil {
		t.Fatal(err)
	}
	of, err := connection.Of(draft, "desk")
	if err != nil {
		t.Fatal(err)
	}
	tool, _ := of.Module.Tool("shelves")
	_, err = reads.Sender.Send(t.Context(), &tool.Request, call.For{Agent: "ada"})
	if _, unsent := errors.AsType[*call.Unsent](err); !unsent {
		t.Errorf("it ends with %v", err)
	}
	asksDepot(t, shelves)
}

// ONE NODE AT A TIME ASKS FOR A CONNECTION'S TOKEN. Another waits, and fails to be asked again
// where that takes too long.
func TestOneNodeRenewsAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, b, _ := depotNodes(t)
		space := module.Ref{Installed: "desk"}.Space("desk")
		one, other := moduleRenewals{engine: a, space: space}, moduleRenewals{engine: b, space: space}
		done, err := one.Turn(t.Context(), "access")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := other.Turn(t.Context(), "access"); err == nil || err.Error() != "another node is fetching it; the next request asks again" {
			t.Errorf("while one is at it the other is told %v", err)
		}
		if free, err := other.Turn(t.Context(), "another"); err != nil {
			t.Errorf("another value waits for it: %v", err)
		} else {
			free()
		}
		time.AfterFunc(time.Second, done)
		if done, err = other.Turn(t.Context(), "access"); err != nil {
			t.Errorf("once it is done the other is told %v", err)
		} else {
			done()
		}
	})
}

// A DISCONNECT LEAVES NONE OF IT, forced or not, one of when the connection was to another
// module included: nobody would ever see it. Another connection's stays.
func TestADisconnectDropsWhatAModuleRenewed(t *testing.T) {
	t.Parallel()
	t.Run("torn down", func(t *testing.T) {
		t.Parallel()
		dropsRenewed(t, func(a *Engine) error {
			pass, _ := a.connectionPass("desk")
			_, err := pass.(setup.Teardowner).Teardown(t.Context(), setup.TeardownInput{By: testParty})
			return err
		})
	})
	t.Run("forced", func(t *testing.T) {
		t.Parallel()
		dropsRenewed(t, func(a *Engine) error {
			_, _, held, err := a.GiveUpIntegrationGrant(t.Context(), a.Company().Config, "desk")
			if held {
				t.Error("a connection nobody signs in to had a sign-in")
			}
			return err
		})
	})
}

// ONE THAT ENDS BETWEEN THE TWO KEEPS WHAT ITS MODULE RENEWED: the connection's sealed values
// have gone, and what was renewed is asked about on its own.
//
// Mutation: drop the renewed without asking, and it goes.
func TestATeardownAsksAgainBeforeWhatAModuleRenewedGoes(t *testing.T) {
	t.Parallel()
	a, _, _ := depotNodes(t)
	if err := listShelves(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	seal, err := a.sealer(testParty)
	if err != nil {
		t.Fatal(err)
	}
	const left = "MODULE_DESK__TOKEN__LEFT"
	if err := seal.Record(t.Context(), left, "pat-1"); err != nil {
		t.Fatal(err)
	}
	held := func(name string) bool {
		t.Helper()
		rows, err := a.Backends().Fleet.SecretValues(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(rows, func(row coord.SecretRecord) bool { return row.Name == name })
	}
	over := false
	still := func(context.Context) error {
		if over {
			return integration.ErrMoved
		}
		over = !held(left)
		return nil
	}
	pass, _ := a.connectionPass("desk")
	_, err = pass.(setup.Teardowner).Teardown(t.Context(), setup.TeardownInput{By: testParty, Still: still})
	if !errors.Is(err, integration.ErrMoved) || held(left) || !held(depotRow) {
		t.Errorf("the teardown says %v; the sealed value is there: %t, the renewed: %t", err, held(left), held(depotRow))
	}
}

func dropsRenewed(t *testing.T, disconnect func(a *Engine) error) {
	t.Helper()
	a, _, _ := depotNodes(t)
	if err := listShelves(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	estate, err := a.fleetReady()
	if err != nil {
		t.Fatal(err)
	}
	const earlier, others = "module/connection_desk__old_depot/access", "module/connection_desk_eu__desk/access"
	for _, name := range []string{earlier, others} {
		if made, err := estate.Create(t.Context(), name, "{}", moduleRenewer, secrets.SourceProvision, time.Now()); err != nil || !made {
			t.Fatalf("%s: %t, %v", name, made, err)
		}
	}
	names := func() []string {
		t.Helper()
		rows, err := a.Backends().Fleet.SecretValues(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var held []string
		for _, row := range rows {
			if strings.HasPrefix(row.Name, module.RenewedOwner+"/") {
				held = append(held, row.Name)
			}
		}
		slices.Sort(held)
		return held
	}
	if got, want := names(), []string{earlier, others, depotRow}; !slices.Equal(got, want) {
		t.Fatalf("the fleet keeps %q, want %q", got, want)
	}
	if err := disconnect(a); err != nil {
		t.Fatal(err)
	}
	if got, want := names(), []string{others}; !slices.Equal(got, want) {
		t.Errorf("after a disconnect the fleet keeps %q, want %q", got, want)
	}
}
