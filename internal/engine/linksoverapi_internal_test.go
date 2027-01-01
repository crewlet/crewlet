package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleetlink"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// A MEMBER THAT SERVES THE API LETS THE COMPANY'S OTHER NODES IN BY IT, with nothing in its file that says so: one
// that is given that address and no other joins. Nobody else opens a way in, neither a member that serves no API nor
// a command that starts a node's broker for itself.
//
// Mutants: the way in asked for wherever a broker's configuration is made; by every member; by none; no certificate.
func TestAMemberThatServesTheAPILetsNodesInByIt(t *testing.T) {
	t.Parallel()
	open := func(b config.Bootstrap) *Backends {
		t.Helper()
		cfg, err := streamConfig(t.Context(), &b)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.LeavesOverAPI {
			t.Errorf("a command that starts %s's broker for itself lets other nodes in", b.Node.ID)
		}
		out, _, err := openStream(t.Context(), &b, cfg, nil)
		if err != nil {
			t.Fatalf("open %s's stream: %v", b.Node.ID, err)
		}
		t.Cleanup(func() { out.Close(context.WithoutCancel(t.Context())) })
		return out
	}
	member := func(id string, port int, roles ...string) config.Bootstrap {
		b := testBootstrap(t)
		b.Node.ID, b.Node.Roles, b.API.Port = id, roles, port
		brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
		return b
	}
	for name, b := range map[string]config.Bootstrap{
		"with no listener":                member("quiet", 0),
		"whose listener has probes alone": member("worker", config.DefaultAPIPort, "data", "workers"),
	} {
		if open(b).FleetLinks() != nil {
			t.Errorf("a member %s takes links over an API that it doesn't serve", name)
		}
	}

	links := open(member("node-0", config.DefaultAPIPort)).FleetLinks()
	if links == nil {
		t.Fatal("a member that serves the API takes no link over it")
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { links.Take(w, r, r.RemoteAddr) }))
	t.Cleanup(api.Close)
	leaf := testBootstrap(t)
	leaf.Node.ID, leaf.Node.Roles, leaf.API.Port = "agents-1", []string{"seats"}, config.DefaultAPIPort
	leaf.Stream.Leaf.URLs = []string{api.URL}
	// JOINED once it is open: that waits until the member's JetStream has answered over both of the leaf's links.
	if open(leaf).FleetLinks() != nil {
		t.Error("a leaf takes links for a broker that isn't its own")
	}
}

// WHO STARTS THE NODE HEARS OF THE WAY IN BEFORE THE NODE HAS WHAT IT HOLDS AGAIN, so that a restart parts the company's
// other nodes from the fleet only while the broker is away.
//
// Mutants: said after the recovery; not said; said of a node that takes no link.
func TestTheWayInIsOpenBeforeANodeHasRecovered(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		port int
		want []string
	}{
		"a member that serves the API": {config.DefaultAPIPort, []string{"takes links", "recovered"}},
		"one that serves none":         {0, []string{"recovered"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := testBootstrap(t)
			b.API.Port, b.API.ExternalURL, b.API.Auth.Admin = tc.port, "https://crewlet.example.com", iam.AdminRefuse
			b.API.Auth.Tokens = []config.APIToken{{ID: "ops", Token: "a-token-value-nobody-reads-here",
				Grants: []iam.Grant{iam.GrantWorklet}}}
			b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
			brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
			SeedStore(t, &b)
			cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
			if err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			var said []string
			e, err := New(ctx, Options{Bootstrap: &b, Company: cfg,
				TakesLinks: func(links *fleetlink.Server) {
					if links == nil {
						t.Error("it says that it takes links, and not with what")
					}
					said = append(said, "takes links")
				},
				Recovered: func() {
					said = append(said, "recovered")
					stop() // the rest of the start is another case's
				}})
			if err == nil {
				e.Stop(context.WithoutCancel(t.Context()))
				t.Fatal("a start that was stopped went on")
			}
			if ctx.Err() == nil {
				t.Fatalf("the start ended before the node had recovered: %v", err)
			}
			if !slices.Equal(said, tc.want) {
				t.Errorf("the start says %q, want %q", said, tc.want)
			}
		})
	}
}
