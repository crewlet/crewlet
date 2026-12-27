package engine

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/setup"
)

// connectedEngine is a node whose company has the made-up support desk
// installed and the integrations given, and whose DESK_KEY is sealed.
func connectedEngine(t *testing.T, integrations string) *Engine {
	t.Helper()
	e, _ := sealingEngine(t, "https://jira.example.com")
	e.UseConfigWriter(&reloadingWriter{})
	sink, err := e.SetupSink(testParty)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(sink.Record(t.Context(), "DESK_KEY", "sk-1"), sink.Flush(t.Context())); err != nil {
		t.Fatal(err)
	}
	runs(t, e, integrations, moduletest.Desk)
	return e
}

// runs puts the node on another revision of the company's document, with the
// desk's package holding definition.
func runs(t *testing.T, e *Engine, integrations, definition string) {
	t.Helper()
	e.epoch.current.Store(revised(t, e, integrations, definition))
}

// revised is the revision [runs] puts the node on.
func revised(t *testing.T, e *Engine, integrations, definition string) *Company {
	t.Helper()
	cfg, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed + integrations))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: definition}); err != nil {
		t.Fatal(err)
	}
	company, err := NewCompanyWith(cfg, e.resolver())
	if err != nil {
		t.Fatal(err)
	}
	return company
}

// deskServer is a support desk that lets in whoever has the key, and an agent by
// its own token, which says who it is.
func deskServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if who, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer pat-"); ok && r.URL.Path == "/api/me" {
			fmt.Fprintf(w, `{"id": "U-%s"}`, who)
			return
		}
		if r.Header.Get("X-Api-Key") != "sk-1" {
			w.WriteHeader(http.StatusUnauthorized)
		}
		fmt.Fprint(w, `{"team": {"name": "Acme"}}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// A CONNECTION'S PASS SEALS WHAT IT MAKES AND WHAT IT FINDS, and its teardown
// deletes both, and the agents' own, one of an agent that left included. The
// key is the company's, and another connection's are not this one's.
func TestAConnectionsPassSealsAndItsTeardownForgets(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, `integrations: {desk: {settings: {url: "`+deskServer(t)+`", key: "${DESK_KEY}"}}}`+"\n")
	pass, ok := e.connectionPass("desk")
	if !ok || !e.Converges("desk") {
		t.Fatal("the connection has no pass")
	}
	run := func(in setup.PassInput) {
		t.Helper()
		in.WebhookBase, in.By = "https://crewlet.example.com", testParty
		if findings, err := pass.Run(t.Context(), in); err != nil || len(findings) > 0 {
			t.Fatalf("the pass says %+v, %v", findings, err)
		}
	}
	const signer, team = "MODULE_DESK__SIGNING_SECRET", "MODULE_DESK__TEAM"
	run(setup.PassInput{})
	if _, made := e.LookupSecret(signer); made {
		t.Error("a pass with nowhere to write made a secret")
	}
	sink, _ := e.SetupSink(testParty)
	run(setup.PassInput{Sink: sink})
	secret, _ := e.LookupSecret(signer)
	if got, _ := e.LookupSecret(team); len(secret) < 40 || got != "Acme" {
		t.Errorf("the pass sealed a secret of %d characters and the team %q", len(secret), got)
	}
	run(setup.PassInput{Sink: sink})
	if again, _ := e.LookupSecret(signer); again != secret {
		t.Error("a second pass replaced the secret somebody pasted at the desk")
	}

	// ONE THAT LEFT THE COMPANY, one of when the connection was to another
	// module, and one at another connection, which stays.
	const left, earlier, others = "MODULE_DESK__TOKEN__LEFT", "CONNECTION_DESK__OLD_DESK__TOKEN__ADA",
		"CONNECTION_DESK_EU__DESK__TOKEN__ADA"
	for name, value := range map[string]string{left: "pat-1", earlier: "pat-0", others: "pat-2"} {
		if err := sink.Record(t.Context(), name, value); err != nil {
			t.Fatal(err)
		}
	}
	down, ok := pass.(setup.Teardowner)
	if !ok {
		t.Fatal("a connection's pass cannot be undone")
	}
	if _, err := down.Teardown(t.Context(), setup.TeardownInput{By: testParty}); err != nil {
		t.Fatal(err)
	}
	e.refreshSecrets(t.Context())
	for name, want := range map[string]string{
		signer: "", team: "", left: "", earlier: "", others: "pat-2", "DESK_KEY": "sk-1",
	} {
		if got, _ := e.LookupSecret(name); got != want {
			t.Errorf("after the teardown %s is %q, want %q", name, got, want)
		}
	}
}

// A SECRET IS SEALED ONCE HOWEVER MANY BRING IT: of two nodes that make one at
// the same moment, the second is told that another stands.
func TestASecretIsMadeOnce(t *testing.T) {
	t.Parallel()
	e, _ := sealingEngine(t, "https://jira.example.com")
	var made []bool
	for _, value := range []string{"first", "second"} {
		seal, err := e.sealer(testParty)
		if err != nil {
			t.Fatal(err)
		}
		ok, err := seal.Create(t.Context(), "MODULE_DESK__SIGNING_SECRET", value)
		if err != nil {
			t.Fatal(err)
		}
		made = append(made, ok)
	}
	e.refreshSecrets(t.Context())
	if got, _ := e.LookupSecret("MODULE_DESK__SIGNING_SECRET"); got != "first" || !slices.Equal(made, []bool{true, false}) {
		t.Errorf("it is %q, made %v", got, made)
	}
	if _, err := (&Engine{}).sealer(testParty); err == nil {
		t.Error("an engine without a secret store has somewhere to seal")
	}
}

// THE LOOP LOOKS AT EVERY CONNECTION THE COMPANY HAS, and once more at one it
// has no longer, so its row goes. A row of a surface that is neither is a newer
// build's, which this one leaves alone.
func TestTheLoopsConnectionsAreTheCompanysAndTheOnesThatLeft(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "integrations: {desk: {}, desk_eu: {module: desk}}\n")
	var got []string
	for _, r := range e.connectionPasses([]integration.State{
		{Kind: "desk", Module: "desk"}, {Kind: "desk_us", Module: "desk"}, {Kind: "from_a_newer_build"}, {Kind: integration.KindJira},
	}) {
		got = append(got, string(r.Reconciler.Kind())+" of "+r.Module)
		if r.Disconnector == nil {
			t.Errorf("%s cannot be disconnected", r.Reconciler.Kind())
		}
	}
	if want := []string{"desk of desk", "desk_eu of desk", "desk_us of desk"}; !slices.Equal(got, want) {
		t.Errorf("the loop looks at %q, want %q", got, want)
	}
	left := &modulePass{engine: e, name: "desk_us", module: "desk"}
	if _, err := left.Run(t.Context(), setup.PassInput{}); !errors.Is(err, integration.ErrNotConfigured) {
		t.Errorf("a connection that left is looked at with %v", err)
	}
	if none := (&Engine{}).connectionPasses([]integration.State{{Kind: "desk", Module: "desk"}}); none != nil {
		t.Errorf("a node with no company yet says that it has none: %v", none)
	}
}

// INSTALLED IS NOT CONNECTED: a module nobody connected has no pass. One whose
// package this node has not read is not such a module: the company that has it
// does not run here, so no connection is ever told to be none for it.
func TestAModuleNobodyConnectedHasNoPass(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	if _, ok := e.connectionPass("desk"); ok || e.Converges("desk") {
		t.Error("a module nobody connected has a pass")
	}
	if _, err := e.connection("desk"); !errors.Is(err, connection.ErrNone) {
		t.Errorf("a module nobody connected says %v", err)
	}
	unread, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed + "integrations: {desk: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewCompanyWith(unread, e.resolver()); !errors.Is(err, config.ErrModuleUnavailable) {
		t.Errorf("a company runs with a module nobody read: %v", err)
	}
}

// A CONNECTION'S SENDER OUTLIVES A REVISION, since it holds the tokens and the
// waits its vendor gave. It goes with the package it was made for, and with the
// connection, and reads what is stored now.
func TestAConnectionsSenderOutlivesARevision(t *testing.T) {
	t.Parallel()
	url := deskServer(t)
	connected := func(key string) string {
		return `integrations: {desk: {settings: {url: "` + url + `", key: "` + key + `"}}}` + "\n"
	}
	e := connectedEngine(t, connected("wrong"))
	caller := func() any {
		t.Helper()
		c, err := e.connection("desk")
		if err != nil {
			t.Fatal(err)
		}
		if again, _ := e.connection("desk"); again != c {
			t.Error("one revision has the connection twice")
		}
		sends, err := e.moduleSender(c)
		if err != nil {
			t.Fatal(err)
		}
		return sends
	}
	first := caller()
	pass, _ := e.connectionPass("desk")
	if findings, err := pass.Run(t.Context(), setup.PassInput{WebhookBase: "https://crewlet.example.com"}); err != nil ||
		len(findings) != 1 || findings[0].Kind != integration.FindingCredentialRejected {
		t.Fatalf("a wrong key is said as %+v, %v", findings, err)
	}
	runs(t, e, connected("${DESK_KEY}"), moduletest.Desk)
	if findings, err := pass.Run(t.Context(), setup.PassInput{WebhookBase: "https://crewlet.example.com"}); err != nil || len(findings) != 0 {
		t.Errorf("with the key corrected it says %+v, %v", findings, err)
	}
	if caller() != first {
		t.Error("a revision that kept the package made another sender")
	}

	runs(t, e, connected("${DESK_KEY}"), strings.Replace(moduletest.Desk, "nobody runs", "somebody runs", 1))
	if caller() == first {
		t.Error("another package's requests go out by the last one's definition")
	}
	runs(t, e, "", moduletest.Desk)
	if _, err := e.connection("desk"); err == nil || len(e.connections.senders) != 0 {
		t.Errorf("a connection that left is still there (%v), with %d senders", err, len(e.connections.senders))
	}
}

// A DELIVERY IS CHECKED WITH WHAT ANOTHER NODE JUST SEALED: a vendor brings its
// secret to one node and signs with it at once. One nobody has proven never
// replaces it, and a store that cannot say is not one that holds nothing.
func TestAVendorsSecretIsKeptOnceAndReadOnEveryNode(t *testing.T) {
	t.Parallel()
	const roles = "integrations: {desk: {}}\nroles: [{name: Ada}]\n"
	e := connectedEngine(t, roles)
	other := &Engine{backends: e.backends, cipher: e.cipher}
	other.UseConfigWriter(&reloadingWriter{})
	runs(t, other, roles, moduletest.Desk)

	value := func(agent, place string) string {
		t.Helper()
		v, ok, err := e.ConnectionValue(t.Context(), "desk", agent, place)
		if err != nil || ok != (v != "") {
			t.Errorf("{%s} of %q is %q, %t, %v", place, agent, v, ok, err)
		}
		return v
	}
	for _, c := range []struct {
		agent, name, value string
		kept               bool
		then               string
	}{
		{"", "signing_secret", "first", true, "first"},
		{"", "signing_secret", "second", false, "first"},
		{"ada", "token", "adas", true, "adas"},
		{"eve", "token", "eves", false, ""},
	} {
		place := "company." + c.name
		if c.agent != "" {
			place = "agent." + c.name
		}
		kept, err := other.ConnectionKeep(t.Context(), "desk", c.agent, c.name, c.value)
		if err != nil || kept != c.kept {
			t.Errorf("%q for %q was kept: %t, %v, want %t", c.value, c.agent, kept, err, c.kept)
		}
		if got := value(c.agent, place); got != c.then {
			t.Errorf("then {%s} of %q is %q, want %q", place, c.agent, got, c.then)
		}
	}
	// What a request would have in the place, and no text of what is several.
	for place, want := range map[string]string{"company.plan": "team", "company.quiet": "false", "company.tags": "", "company.owner": "", "agent.name": ""} {
		if got := value("", place); got != want {
			t.Errorf("{%s} is %q, want %q", place, got, want)
		}
	}
	if got := value("ada", "agent.name"); got != "Ada" {
		t.Errorf("the agent's name is %q", got)
	}

	alone := &Engine{}
	runs(t, alone, roles, moduletest.Desk)
	if _, _, err := alone.ConnectionValue(t.Context(), "desk", "", "company.signing_secret"); err == nil {
		t.Error("a node that cannot read the store says that there is no secret")
	}
	if _, err := alone.ConnectionKeep(t.Context(), "desk", "", "signing_secret", "x"); err == nil {
		t.Error("a node with nowhere to seal says that a secret is held")
	}
}

// A CONNECTION'S ADDRESS IS THE ONE THE FORM SHOWS, and there is none of a kind
// its module has not, nor for a node nobody outside can reach.
func TestTheAddressAVendorWasGiven(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "integrations: {desk_eu: {module: desk}}\n")
	if got := e.ConnectionAddress("desk_eu", ""); got != "" {
		t.Errorf("a node with no public address is reached at %q", got)
	}
	e.webhookBase = "https://crewlet.example.com"
	for _, c := range []struct{ connection, agent, want string }{
		{"desk_eu", "", "https://crewlet.example.com/webhooks/desk_eu"}, {"desk_eu", "ada", ""}, {"desk", "", ""},
	} {
		if got := e.ConnectionAddress(c.connection, c.agent); got != c.want {
			t.Errorf("%s of %q is reached at %q, want %q", c.connection, c.agent, got, c.want)
		}
	}
	if d, ok := e.ConnectionModule("desk_eu"); !ok || d.Name != "desk" {
		t.Errorf("its deliveries are read by %+v, %t", d, ok)
	}
	if _, ok := e.ConnectionModule("desk"); ok {
		t.Error("a module nobody connected takes deliveries")
	}
	if v, ok, err := e.ConnectionValue(t.Context(), "desk", "", "company.plan"); v != "" || ok || err != nil {
		t.Errorf("a connection nobody has holds %q, %t, %v", v, ok, err)
	}
	if kept, err := e.ConnectionKeep(t.Context(), "desk", "", "signing_secret", "x"); kept || err != nil {
		t.Errorf("a connection nobody has keeps a secret: %t, %v", kept, err)
	}
}
