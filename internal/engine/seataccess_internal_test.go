package engine

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/setup"
)

// A PASS FLUSHES TWICE (after its company-level work and after its seats'
// sync), and the second flush's seals reach this node too: it asks for a
// re-activation again, which the republisher's window makes the trailing run.
// So does a value an off cleared: a seat turned off must not go on starting its
// tool with the credential its off revoked.
func TestEveryFlushAfterASealOrAClearRebuilds(t *testing.T) {
	t.Parallel()
	e, _ := sealingEngine(t, "https://desk.example.com")
	w := &reloadingWriter{}
	e.UseConfigWriter(w)
	armed := func() bool {
		e.republish.mu.Lock()
		defer e.republish.mu.Unlock()
		return e.republish.pending != nil
	}

	sink := &refreshingSink{TokenSink: &failingFlushSink{}, engine: e}
	ctx := t.Context()
	if err := sink.Record(ctx, "DESK_AGENT_TOKEN", "value"); err != nil {
		t.Fatalf("record: %v", err)
	}
	_ = sink.Flush(ctx)
	w.awaitReloads(t, 1)
	if err := sink.Record(ctx, "DESK_TOKEN_SRE", "value"); err != nil {
		t.Fatalf("record: %v", err)
	}
	_ = sink.Flush(ctx)
	if !armed() {
		t.Fatal("a second flush after a seal asked for no re-activation")
	}
	if err := sink.Forget(ctx, "DESK_TOKEN_SRE"); err != nil {
		t.Fatalf("forget: %v", err)
	}
	if !sink.changed {
		t.Fatal("a cleared value left the snapshot marked current")
	}
	_ = sink.Flush(ctx)
	if sink.changed {
		t.Fatal("a flush left the snapshot marked stale")
	}
}

// A SURFACE WITH NO PER-SEAT ACCESS keeps its own pass's answer: the seat half
// is not configured there, which is not a fault.
func TestWithSeatAccessKeepsTheCompanyAnswerWhereNoVendorIsRegistered(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	want := []integration.Finding{{Kind: integration.FindingIngressPending, Detail: "hooks pending"}}
	got, err := e.withSeatAccess(t.Context(), "desk", setup.PassInput{},
		func(context.Context, setup.PassInput) ([]integration.Finding, error) { return want, nil })
	if err != nil || len(got) != 1 || got[0].Detail != "hooks pending" {
		t.Fatalf("withSeatAccess = %+v, %v; want the company findings as they are", got, err)
	}
	boom := errors.New("vendor unreachable")
	if _, err := e.withSeatAccess(t.Context(), "desk", setup.PassInput{},
		func(context.Context, setup.PassInput) ([]integration.Finding, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Fatalf("a company-level fault = %v, want it raised", err)
	}
}

// EVERY INTEGRATION THAT MANAGES PER-SEAT ACCESS HAS ITS VENDOR REGISTERED in
// this build, through the packages the engine imports: one left out would
// manage nobody's account while its Agents tab offered every seat.
func TestEveryAccessKindHasARegisteredVendor(t *testing.T) {
	t.Parallel()
	for _, kind := range seataccess.Kinds() {
		vendor, ok := seataccess.Lookup(kind)
		if !ok {
			t.Errorf("%s manages per-seat access and no vendor is registered for it", kind)
			continue
		}
		if got := vendor.Catalog().Kind; got != kind {
			t.Errorf("the %s vendor's catalog names %s", kind, got)
		}
		for _, field := range vendor.Catalog().Credentials {
			if !slices.Contains(config.SeatFields(string(kind)), field) {
				t.Errorf("%s seals %s, which config.SeatFields does not list, so "+
					"the document rules would not know it for a seat's own", kind, field)
			}
		}
	}
}

// ONE WRITER PER SEAT CREDENTIAL: a pass's company half that writes an agent's
// own sealed name is refused, and the pass fails rather than racing the access
// sync for the same key. A company credential passes through, and a dry run's
// nil sink stays nil.
//
// Mutation: hand the company half the pass's own sink, and the seat's key is
// written by two writers again.
func TestAPassHasOneWriterOfASeatsCredential(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, atDesk(deskServer(t), "true"))
	sink := newSealingTestSink()

	mintsTheSeats := func(ctx context.Context, in setup.PassInput) ([]integration.Finding, error) {
		return nil, in.Sink.Record(ctx, adasToken, "minted-by-the-company-half")
	}
	_, err := e.withSeatAccess(t.Context(), "desk", setup.PassInput{Sink: sink}, mintsTheSeats)
	if !errors.Is(err, errSeatCredentialOwned) || !strings.Contains(err.Error(), "ada") {
		t.Fatalf("withSeatAccess = %v, want the seat's own credential refused, naming the agent", err)
	}
	if v, ok, _ := sink.Value(t.Context(), adasToken); ok || v != "" {
		t.Fatal("the company half sealed the agent's credential")
	}

	guarded := e.seatCredentialGuard("desk", sink)
	if err := guarded.Record(t.Context(), "MODULE_DESK__SIGNING_SECRET", "s3cret"); err != nil {
		t.Fatalf("a company credential was refused: %v", err)
	}
	if v, _, _ := sink.Value(t.Context(), "MODULE_DESK__SIGNING_SECRET"); v != "s3cret" {
		t.Error("a company credential did not reach the sink")
	}
	if err := guarded.Forget(t.Context(), adasToken); !errors.Is(err, errSeatCredentialOwned) {
		t.Errorf("Forget of a seat's credential = %v, want it refused", err)
	}
	if got := e.seatCredentialGuard("desk", nil); got != nil {
		t.Errorf("a dry run's nil sink became %T, which reads as permission to write", got)
	}
}

// EVERY PASS OF AN INTEGRATION WITH PER-SEAT ACCESS RUNS THROUGH
// [Engine.withSeatAccess], which is what puts the guard between its company
// half and the sink. A pass that called its company half directly would be a
// second writer nobody refuses.
func TestEveryAccessPassRunsThroughTheSeatAccessWrapper(t *testing.T) {
	t.Parallel()
	want := map[integration.Kind]string{}
	for _, pass := range (&Engine{}).setupPasses() {
		if _, ok := seataccess.Lookup(pass.Kind()); ok {
			want[pass.Kind()] = reflect.TypeOf(pass).Elem().Name()
		}
	}
	types := map[string]bool{}
	for _, name := range want {
		types[name] = true
	}
	if len(want) < len(seataccess.Kinds()) {
		t.Fatalf("passes for %v, fewer than the %d access kinds", want, len(seataccess.Kinds()))
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	fset := token.NewFileSet()
	wrapped := map[string]bool{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Name.Name != "Run" || fn.Body == nil {
				continue
			}
			star, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			recv, ok := star.X.(*ast.Ident)
			if !ok {
				continue
			}
			if !types[recv.Name] {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok &&
					(sel.Sel.Name == "withSeatAccess" || sel.Sel.Name == "withSeatAccessReads") {
					wrapped[recv.Name] = true
				}
				return true
			})
		}
	}
	for kind, pass := range want {
		if !wrapped[pass] {
			t.Errorf("%s (%s) has per-seat access and its Run does not go through "+
				"withSeatAccess or withSeatAccessReads, so its company half writes unguarded", pass, kind)
		}
	}
}

// AN INTEGRATION SWITCHED OFF, OR NOT CONNECTED, IS NEVER SYNCED: the sync answers
// that it is not configured without the ledger or the vendor, and the same company
// with it on is synced.
//
// Mutation: drop the check of the switch, and the first sync reaches the ledger.
func TestAnIntegrationSwitchedOffIsNeverSynced(t *testing.T) {
	t.Parallel()
	// NO FLEET STORE: a sync that got past the switch fails reading the ledger, which
	// is how the test tells the two apart without a vendor.
	synced := func(doc string, kind integration.Kind) error {
		e := &Engine{}
		e.epoch.current.Store(specCompany(t, doc))
		_, err := e.syncSeatAccess(t.Context(), kind, seatSync{})
		return err
	}
	if err := synced(strings.Replace(sshPassDoc, "enabled: true", "enabled: false", 1), integration.KindSSH); !errors.Is(err, integration.ErrNotConfigured) {
		t.Errorf("the sync of an integration switched off = %v, want it not configured", err)
	}
	if err := synced(sshPassDoc, "desk"); !errors.Is(err, integration.ErrNotConfigured) {
		t.Errorf("an unconnected integration's sync = %v, want it not configured", err)
	}
	if err := synced(sshPassDoc, integration.KindSSH); err == nil || errors.Is(err, integration.ErrNotConfigured) {
		t.Errorf("the sync of an integration that is on = %v, want it to reach the ledger", err)
	}
}
