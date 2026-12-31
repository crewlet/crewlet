package setupapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth/authtest"
	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/setup"
)

// installed is the fixture's company with the made-up support desk installed,
// and with whatever else rest says at its top.
func installed(t *testing.T, rest string) *surface {
	t.Helper()
	s := newSurface(t)
	s.seedDocument(t, strings.Replace(deskDoc, `"name": "Acme",`, `"name": "Acme", `+rest, 1))
	return s
}

// block is what the company's document holds for a connection.
func (s *surface) block(t *testing.T, name string) map[string]any {
	t.Helper()
	res := s.do(t, http.MethodGet, "/config", "", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("GET /config = %d: %s", res.Code, res.Body)
	}
	integrations, _ := decode(t, res)["integrations"].(map[string]any)
	held, _ := integrations[name].(map[string]any)
	return held
}

// state is the setup state of one integration.
func (s *surface) state(t *testing.T, kind string) map[string]any {
	t.Helper()
	res := s.do(t, http.MethodGet, "/setup/integrations/"+kind, "", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", kind, res.Code, res.Body)
	}
	return decode(t, res)
}

// AN INSTALLED MODULE IS SET UP LIKE EVERY INTEGRATION THE ENGINE HAS: it is
// listed with its form before anybody connected it, a save puts the answers in
// the document and the key in the secret store, and says which module it is of.
func TestAnInstalledModuleIsConnectedLikeAnyIntegration(t *testing.T) {
	t.Parallel()
	s := installed(t, "")

	res := s.do(t, http.MethodGet, "/setup/integrations", "", nil)
	var listed []string
	tools, _ := decode(t, res)["tools"].([]any)
	for _, tool := range tools {
		listed = append(listed, fmt.Sprint(tool.(map[string]any)["key"]))
	}
	if len(listed) != len(integration.Kinds)+1 || listed[len(listed)-1] != "desk" {
		t.Errorf("the list ends in %q", listed)
	}

	before := s.state(t, "desk")
	of, _ := before["module"].(map[string]any)
	if before["configured"] != false || of["name"] != "desk" || of["version"] != "1.0.0" ||
		of["title"] != "Acme Desk" || of["category"] != "support" {
		t.Errorf("before anybody connected it, it is %v of %v", before["configured"], of)
	}
	if before["inbound_path"] != "/webhooks/desk" {
		t.Errorf("its events arrive at %v", before["inbound_path"])
	}

	s.connect(t, "desk", `{"values": {"connection.module": "desk", "url": "https://desk.example.com", "key": "sk-1", "tags": "a\nb"}}`)
	held, _ := json.Marshal(s.block(t, "desk"))
	const want = `{"module":"desk","settings":{"key":"${MODULE_DESK__KEY}","tags":["a","b"],"url":"https://desk.example.com"}}`
	if string(held) != want {
		t.Errorf("the document holds\n%s\nwant\n%s", held, want)
	}
	if got, _ := s.vault.get("MODULE_DESK__KEY"); got != "sk-1" {
		t.Errorf("the key is sealed as %q", got)
	}
	after := s.state(t, "desk")
	if after["configured"] != true || after["satisfied"] != true {
		t.Errorf("once connected, it is configured=%v satisfied=%v", after["configured"], after["satisfied"])
	}
	// The address a person pastes at the vendor is theirs to move, so the row
	// keeps the one it was set up with, and says whose the row is.
	if row := s.status.states["desk"]; row.Endpoint != fixtureWebhookBase || row.Module != "desk" {
		t.Errorf("the row says %+v", row)
	}
}

// A MODULE IS CONNECTED BEFORE EVERY VALUE IS THERE: a vendor may show its key
// only once it has the address, which is this connection's.
func TestAModuleIsConnectedWithNothingAnswered(t *testing.T) {
	t.Parallel()
	s := installed(t, "")
	s.connect(t, "desk", `{"values": {"connection.module": "desk"}}`)
	if held := s.block(t, "desk"); held["module"] != "desk" {
		t.Errorf("the document holds %v", held)
	}
	if state := s.state(t, "desk"); state["configured"] != true || state["satisfied"] != false {
		t.Errorf("it is configured=%v satisfied=%v", state["configured"], state["satisfied"])
	}
}

// A SECOND ACCOUNT AT AN APP IS SET UP UNDER A NAME OF ITS OWN: its form, its test
// and its save name the module, and what the first connection holds stays as it
// was.
func TestAModuleIsConnectedASecondTime(t *testing.T) {
	t.Parallel()
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"team": {"name": "Acme EU"}}`)
	}))
	defer vendor.Close()
	s := installed(t, `"integrations": {"desk": {"settings": {"url": "https://first.example.com"}}},`)

	before := s.state(t, "desk_eu?module=desk")
	of, _ := before["module"].(map[string]any)
	said, _ := json.Marshal(before["requirements"])
	if before["key"] != "desk_eu" || before["configured"] != false || of["name"] != "desk" ||
		!strings.Contains(string(said), `"integrations.desk_eu.settings.key"`) || strings.Contains(string(said), "first.example.com") {
		t.Errorf("before it is made it is configured=%v of %v, and asks\n%s", before["configured"], of, said)
	}

	res := s.do(t, http.MethodPost, "/setup/integrations/desk_eu/verify?module=desk",
		`{"field": "key", "value": "sk-eu", "values": {"url": "`+vendor.URL+`"}}`, nil)
	if body := decode(t, res); res.Code != http.StatusOK || body["outcome"] != string(setup.VerifyWorks) {
		t.Errorf("its test answered %d: %s", res.Code, res.Body)
	}

	res = s.do(t, http.MethodPost, "/setup/integrations/desk_eu/inputs?module=desk",
		`{"values": {"connection.module": "desk", "url": "https://eu.example.com", "key": "sk-eu"}}`, nil)
	if res.Code != http.StatusCreated {
		t.Fatalf("its save answered %d: %s", res.Code, res.Body)
	}
	for name, want := range map[string]string{
		"desk":    `{"settings":{"url":"https://first.example.com"}}`,
		"desk_eu": `{"module":"desk","settings":{"key":"${CONNECTION_DESK_EU__DESK__KEY}","url":"https://eu.example.com"}}`,
	} {
		if held, _ := json.Marshal(s.block(t, name)); string(held) != want {
			t.Errorf("the document holds for %s\n%s\nwant\n%s", name, held, want)
		}
	}
	if got, _ := s.vault.get("CONNECTION_DESK_EU__DESK__KEY"); got != "sk-eu" {
		t.Errorf("its key is sealed as %q", got)
	}
	if after := s.state(t, "desk_eu"); after["configured"] != true {
		t.Errorf("once connected it is configured=%v", after["configured"])
	}
}

// A NAME NO CONNECTION CAN HAVE IS REFUSED BEFORE ITS FORM IS SHOWN, at the place
// the document would hold it, and by every route that takes one.
func TestASecondConnectionsNameIsJudgedFirst(t *testing.T) {
	t.Parallel()
	s := installed(t, `"integrations": {"desk": {}},`)
	for name, says := range map[string]string{
		"desk": "taken already", "ssh": "taken already", "desk-eu": "small letters",
	} {
		for _, res := range []*httptest.ResponseRecorder{
			s.do(t, http.MethodGet, "/setup/integrations/"+name+"?module=desk", "", nil),
			s.do(t, http.MethodPost, "/setup/integrations/"+name+"/verify?module=desk", `{"field": "key", "value": "k"}`, nil),
			s.do(t, http.MethodPost, "/setup/integrations/"+name+"/settings?module=desk", `{"values": {"country": "de"}}`, nil),
			s.do(t, http.MethodPost, "/setup/integrations/"+name+"/inputs?module=desk", `{"values": {"connection.module": "desk"}}`, nil),
		} {
			problems, _ := decode(t, res)["problems"].([]any)
			if res.Code != http.StatusBadRequest || len(problems) != 1 ||
				problems[0].(map[string]any)["path"] != "integrations."+name || !strings.Contains(res.Body.String(), says) {
				t.Errorf("%s answered %d: %s", name, res.Code, res.Body)
			}
		}
	}
}

// A WRONG ANSWER IS REFUSED AT ITS FIELD, in the module's words, and neither
// the document nor the secret store has any of it.
func TestAWrongAnswerToAModuleIsRefusedAtItsField(t *testing.T) {
	t.Parallel()
	s := installed(t, "")
	res := s.do(t, http.MethodPost, "/setup/integrations/desk/inputs",
		`{"values": {"connection.module": "desk", "country": "Germany", "key": "sk-1"}}`, nil)
	body := decode(t, res)
	if res.Code != http.StatusBadRequest || body["path"] != "integrations.desk.settings.country" ||
		!strings.Contains(fmt.Sprint(body["detail"]), "two small letters") {
		t.Errorf("it answered %d: %s", res.Code, res.Body)
	}
	if _, sealed := s.vault.get("MODULE_DESK__KEY"); sealed || s.block(t, "desk") != nil {
		t.Error("a refused save left something behind")
	}
}

// WHAT THE ENGINE KEEPS IS SHOWN WITH THE STEPS that need it, a secret by its
// name: it is read through the one route that shows a secret, and never here.
func TestAModulesKeptSecretIsNamedAndNotShown(t *testing.T) {
	t.Parallel()
	s := installed(t, `"integrations": {"desk": {}},`)
	s.vault.values = map[string]string{"MODULE_DESK__SIGNING_SECRET": "signs-everything", "MODULE_DESK__TEAM": "Acme"}
	of, _ := s.state(t, "desk")["module"].(map[string]any)
	said, _ := json.Marshal(of)
	for _, want := range []string{
		`{"label":"Signing secret","made":true,"present":true,"secret_name":"MODULE_DESK__SIGNING_SECRET"}`,
		`{"label":"Team","made":false,"present":true,"secret_name":"MODULE_DESK__TEAM","value":"Acme"}`,
		`"announce":[{"done":false,"id":"webhook-1"`,
	} {
		if !strings.Contains(string(said), want) {
			t.Errorf("the module's part has no %s:\n%s", want, said)
		}
	}
	if strings.Contains(string(said), "signs-everything") {
		t.Errorf("the answer holds the secret:\n%s", said)
	}
}

// A MODULE'S TEST ASKS ITS VENDOR with what is typed, and stores nothing.
func TestAModulesTestAsksItsVendor(t *testing.T) {
	t.Parallel()
	var got string
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path + " " + r.Header.Get("X-Api-Key")
		fmt.Fprint(w, `{"team": {"name": "Acme"}}`)
	}))
	defer vendor.Close()
	s := installed(t, "")
	res := s.do(t, http.MethodPost, "/setup/integrations/desk/verify",
		`{"field": "key", "value": "sk-typed", "values": {"url": "`+vendor.URL+`"}}`, nil)
	if body := decode(t, res); res.Code != http.StatusOK || body["outcome"] != string(setup.VerifyWorks) {
		t.Errorf("it answered %d: %s", res.Code, res.Body)
	}
	if got != "/api/team sk-typed" {
		t.Errorf("the vendor was asked %q", got)
	}
	if len(s.vault.values) != 0 || s.block(t, "desk") != nil {
		t.Error("a test stored what it was given")
	}
}

// programmedBy has asked answer for the program of every module.
func (s *surface) programmedBy(t *testing.T, asked asktest.Program) {
	t.Helper()
	s.setup = newService(t, setupapi.Options{
		Config: s.config, Secrets: s.vault, Access: s.access, Resolve: s.vault.get, Status: s.status,
		Now: func() time.Time { return pinned }, WebhookBase: s.webhookBase, WebhookBaseKey: s.webhookBaseKey,
		Means: connection.Means{Asker: func(c *connection.Connection, sender *call.Caller, stored connection.Stored) (*ask.Asker, error) {
			return ask.New(ask.Options{Definition: c.Module, Connection: c.Name, Program: host.Program{Module: c.Module.Name},
				Runner: asked, Sender: sender, Stored: stored})
		}},
	})
	s.mux = http.NewServeMux()
	mount(t, s.mux, s.setup, s.config)
}

// A QUESTION THAT MAY BE LEFT OUT HOLDS NO TEST BACK, and a box somebody emptied is tested as
// empty, whatever is stored. A stored secret is typed again for a test, since that is of the box.
//
// Mutations: refuse every empty value; read what is stored for a box that was emptied.
func TestATestOfAFormThatMayBeLeftEmpty(t *testing.T) {
	t.Parallel()
	const answers = `"settings": {"team": "acme", "projects": ["web", "app"]}`
	for name, c := range map[string]struct {
		digest, settings, body string
		status                 int
		told                   map[string]any
	}{
		"left empty": {unaskingDigest, `"settings": {}`, `{"field": "projects", "value": ""}`, http.StatusOK, map[string]any{}},
		"emptied":    {unaskingDigest, answers, `{"field": "projects", "value": " "}`, http.StatusOK, map[string]any{"team": "acme"}},
		"typed":      {unaskingDigest, answers, `{"field": "projects", "value": "ops"}`, http.StatusOK, map[string]any{"team": "acme", "projects": []any{"ops"}}},
		"another one emptied": {unaskingDigest, answers, `{"field": "projects", "value": "ops", "values": {"team": ""}}`, http.StatusOK,
			map[string]any{"projects": []any{"ops"}}},
		"a key nobody has":   {openKeyDigest, `"settings": {}`, `{"field": "key", "value": ""}`, http.StatusOK, map[string]any{}},
		"a key that is held": {openKeyDigest, `"settings": {"key": "${MODULE_ROBOTS__KEY}"}`, `{"field": "key", "value": ""}`, http.StatusBadRequest, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSurface(t)
			s.seedDocument(t, strings.NewReplacer(robotsDigest, c.digest, `"settings": {"key": "${MODULE_ROBOTS__KEY}"}`, c.settings).Replace(robotsCompany))
			s.vault.values = map[string]string{"MODULE_ROBOTS__KEY": "sk-1"}
			var about struct {
				Company map[string]any `json:"company"`
			}
			s.programmedBy(t, asktest.Program{"company": func(_ context.Context, q asktest.Question) (any, error) {
				return map[string]any{}, q.Into(&about)
			}})
			res := s.do(t, http.MethodPost, "/setup/integrations/robots/verify", c.body, nil)
			if res.Code != c.status || len(about.Company) != len(c.told) || len(c.told) > 0 && !reflect.DeepEqual(about.Company, c.told) {
				t.Errorf("it is answered %d: %s, and the program was told %v; want %d, %v", res.Code, res.Body, about.Company, c.status, c.told)
			}
		})
	}
}

// A FORM IS TOLD THAT THE MODULE IS NOT READY, and when to ask again, while this node still
// compiles the program that would answer: for a test, for what a save judges first and for a
// text to run. NOTHING IS SAVED, and nothing typed is called wrong.
func TestAFormIsToldThatTheModuleIsNotReady(t *testing.T) {
	t.Parallel()
	pasted := strings.Replace(robotsCompany, robotsDigest, pastedDigest, 1)
	for name, c := range map[string]struct{ document, asks, route, body string }{
		"a test": {pasted, "accounts", "robots/verify", `{"seat": "sre-lead", "field": "token", "value": "typed"}`},
		"a save": {pasted, "accounts", "robots/inputs", `{"seat": "sre-lead", "values": {"token": "typed"}}`},
		"a text": {strings.Replace(companyDoc, `"name": "Acme",`, `"name": "Acme",
	"modules": {"cloud": {"source": "ghcr.io/acme/crewlet-cloud", "version": "1.0.0", "digest": "`+cloudDigest+`"}},`, 1),
			"draw", "cloud/draw", `{"field": "authority", "values": {"slug": "acme", "region": "us-1"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSurface(t)
			s.seedDocument(t, c.document)
			s.vault.values = map[string]string{"MODULE_ROBOTS__KEY": "sk-1"}
			if c.asks == "draw" {
				if res := s.do(t, http.MethodPost, "/setup/integrations/cloud/inputs", `{"generate": ["authority"]}`, nil); res.Code != http.StatusCreated {
					t.Fatalf("making the key answered %d: %s", res.Code, res.Body)
				}
			}
			began := len(s.access.syncs)
			for why, question := range map[string]string{"it is still getting ready": asktest.Preparing, "this server is busy": c.asks} {
				s.programmedBy(t, asktest.Program{question: func(context.Context, asktest.Question) (any, error) {
					return nil, &host.RunError{Reason: host.NotReady, Why: why, Err: context.DeadlineExceeded}
				}})
				res := s.do(t, http.MethodPost, "/setup/integrations/"+c.route, c.body, nil)
				body := decode(t, res)
				if res.Code != http.StatusServiceUnavailable || res.Header().Get("Retry-After") != "1" ||
					body["error"] != string(httpjson.CodeModuleNotReady) || body["reason"] != why {
					t.Errorf("where %s it answered %d (Retry-After %q): %s", why, res.Code, res.Header().Get("Retry-After"), res.Body)
				}
			}
			if _, there := s.vault.get("MODULE_ROBOTS__TOKEN__SRE_LEAD"); there || len(s.access.syncs) != began {
				t.Errorf("the token is saved: %v, and it started %+v", there, s.access.syncs[began:])
			}
		})
	}
}

// A MODULE'S OWN PROGRAM ANSWERS THE TEST where the module says so, from what is typed.
func TestAModulesTestAsksItsProgram(t *testing.T) {
	t.Parallel()
	var got string
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path + " " + r.Header.Get("X-Api-Key")
	}))
	defer vendor.Close()
	s := staffedBy(t, programmedDigest, "true")
	asked := asktest.Program{"company": func(ctx context.Context, q asktest.Question) (any, error) {
		var about struct {
			Test    bool           `json:"test"`
			Company map[string]any `json:"company"`
		}
		if err := q.Into(&about); err != nil {
			return nil, err
		}
		url, _ := about.Company["url"].(string)
		if reply, err := q.Get(ctx, url+"/api/anything", "company"); err != nil || reply.Status != http.StatusOK || !about.Test {
			return nil, fmt.Errorf("status %d, %w, a test: %v", reply.Status, err, about.Test)
		}
		return map[string]any{"facts": []map[string]string{{"label": "Tickets", "value": "12"}}}, nil
	}}
	s.programmedBy(t, asked)
	res := s.do(t, http.MethodPost, "/setup/integrations/desk/verify",
		`{"field": "key", "value": "sk-typed", "values": {"url": "`+vendor.URL+`"}}`, nil)
	body := decode(t, res)
	if facts := fmt.Sprint(body["facts"]); res.Code != http.StatusOK || body["outcome"] != string(setup.VerifyWorks) ||
		!strings.Contains(facts, "Tickets") || !strings.Contains(facts, "12") {
		t.Errorf("it answered %d: %s", res.Code, res.Body)
	}
	if got != "/api/anything sk-typed" {
		t.Errorf("the vendor was asked %q", got)
	}
}

// A MODULE THIS NODE HAS NOT READ IS NOT AN UNKNOWN NAME: the request works
// again shortly, and nobody is told to look for a misspelling.
func TestAModuleThisNodeHasNotReadIsTriedAgain(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	other := strings.ReplaceAll(moduletest.Digest, "1", "2")
	s.seedDocument(t, strings.Replace(companyDoc, `"name": "Acme",`, `"name": "Acme",
	"modules": {"unread": {"source": "ghcr.io/acme/unread", "version": "1.0.0", "digest": "`+other+`"}},`, 1))
	for _, path := range []string{"", "/requirements/key/check", "_eu?module=unread"} {
		res := s.do(t, http.MethodGet, "/setup/integrations/unread"+path, "", nil)
		if res.Code != http.StatusServiceUnavailable || res.Header().Get("Retry-After") == "" {
			t.Errorf("GET unread%s = %d (Retry-After %q): %s", path, res.Code, res.Header().Get("Retry-After"), res.Body)
		}
	}
	if res := s.do(t, http.MethodGet, "/setup/integrations", "", nil); res.Code != http.StatusOK {
		t.Errorf("the list answered %d: %s", res.Code, res.Body)
	}
	res := s.do(t, http.MethodGet, "/setup/integrations/unred", "", nil)
	if hint := fmt.Sprint(decode(t, res)["hint"]); res.Code != http.StatusNotFound || !strings.Contains(hint, "unread") {
		t.Errorf("a name nobody has answered %d: %s", res.Code, res.Body)
	}
}

// A FORCED DISCONNECT NAMES WHAT IT LEAVES: the company's own key, and what the
// engine made, which only a teardown deletes. An ordinary one leaves the second
// to the loop, and the row says it is a connection's.
func TestDisconnectingAModuleNamesWhatStays(t *testing.T) {
	t.Parallel()
	connected := func(t *testing.T) *surface {
		s := installed(t, "")
		s.connect(t, "desk", `{"values": {"connection.module": "desk", "url": "https://desk.example.com", "key": "sk-1"}}`)
		s.vault.values["MODULE_DESK__SIGNING_SECRET"] = "signs"
		s.vault.values["MODULE_DESK__TEAM"] = "Acme"
		return s
	}
	orphans := func(res *httptest.ResponseRecorder) []string {
		var out []string
		for _, name := range decode(t, res)["orphaned_secrets"].([]any) {
			out = append(out, name.(string))
		}
		return out
	}

	s := connected(t)
	res := s.do(t, http.MethodDelete, "/setup/integrations/desk", "", nil)
	if got := orphans(res); res.Code != http.StatusAccepted || !slices.Equal(got, []string{"MODULE_DESK__KEY"}) {
		t.Errorf("a disconnect answered %d and names %q", res.Code, got)
	}
	if row := s.status.states["desk"]; !row.TearingDown() || row.Module != "desk" {
		t.Errorf("the row says %+v", row)
	}
	if s.block(t, "desk") == nil {
		t.Error("the block left before the teardown ran")
	}

	s = connected(t)
	res = s.do(t, http.MethodDelete, "/setup/integrations/desk", `{"force": true}`, nil)
	if got := orphans(res); res.Code != http.StatusOK || !slices.Equal(got, []string{"MODULE_DESK__KEY", "MODULE_DESK__SIGNING_SECRET"}) {
		t.Errorf("a forced disconnect answered %d and names %q", res.Code, got)
	}
	// What a check found is no credential, so it goes rather than staying for nobody.
	if _, there := s.vault.get("MODULE_DESK__TEAM"); there {
		t.Error("the value a check found stays after a forced disconnect")
	}
	if _, there := s.vault.get("MODULE_DESK__SIGNING_SECRET"); !there {
		t.Error("a secret is deleted, which somebody has to revoke at the app first")
	}
	if s.block(t, "desk") != nil {
		t.Error("the block is still there")
	}
}

// connectionPass is a connection's pass, which says what module it is to.
type connectionPass struct{ *recordingPass }

func (connectionPass) Module() string { return "desk" }

// CHECK NOW LOOKS AT A CONNECTION AS THE LOOP DOES, and leaves the row the loop
// would: one that says it is a connection's, or the loop would take it for a
// newer build's surface and never let go of it.
func TestCheckNowLeavesAConnectionsRow(t *testing.T) {
	t.Parallel()
	s := installed(t, `"integrations": {"desk": {}},`)
	pass := connectionPass{&recordingPass{kind: "desk"}}
	s.mux = http.NewServeMux()
	s.setup = newService(t, setupapi.Options{
		Config: s.config, Secrets: s.vault, Access: s.access, Resolve: s.vault.get, Status: s.status,
		Passes: setup.NewRunner(nil, nil, func() time.Time { return pinned }).
			WithConnections(func(kind integration.Kind) (setup.Pass, bool) { return pass, kind == "desk" }),
		Now:         func() time.Time { return pinned },
		WebhookBase: s.webhookBase, WebhookBaseKey: s.webhookBaseKey,
	})
	mount(t, s.mux, s.setup, s.config)
	res := s.do(t, http.MethodPost, "/setup/integrations/desk/check", "", nil)
	s.setup.ChecksEnded()
	if res.Code/100 != 2 || len(pass.calls) != 1 || pass.calls[0].Sink != nil {
		t.Fatalf("it answered %d after %+v: %s", res.Code, pass.calls, res.Body)
	}
	if row := s.status.states["desk"]; row.Module != "desk" || row.Report.Phase != integration.PhaseReady {
		t.Errorf("the row says %+v", row)
	}
}

// staffed is the fixture's company with the desk connected, a person beside its
// agents, and the SRE lead on there or off, as lead says.
func staffed(t *testing.T, lead string) *surface {
	t.Helper()
	return staffedBy(t, moduletest.Digest, lead)
}

// staffedBy is staffed with the package of this digest as the desk's.
func staffedBy(t *testing.T, digest, lead string) *surface {
	t.Helper()
	s := newSurface(t)
	s.seedDocument(t, strings.NewReplacer(`"name": "Acme",`, `"name": "Acme",
	"integrations": {"desk": {"settings": {"url": "https://desk.example.com", "key": "${MODULE_DESK__KEY}"}}},
	"modules": {"desk": {"source": "ghcr.io/acme/crewlet-desk", "version": "1.0.0", "digest": "`+digest+`"}},`,
		`"handle": "sre-lead",`, `"handle": "sre-lead", "integrations": {"desk": {"enabled": `+lead+`}},`,
		`"roles": [`, `"roles": [{"name": "Jane Doe", "handle": "jane", "kind": "human"},`).Replace(companyDoc))
	s.vault.values = map[string]string{"MODULE_DESK__KEY": "sk-1"}
	return s
}

// posted is the desk with an address of its own for each agent's events, steps
// to make its account, and a secret the engine makes for it.
var posted = strings.NewReplacer(
	"agent:\n", "agent:\n  steps:\n    - Create an account for {agent.name}.\n  keeps:\n    hook: {secret: true, make: token}\n",
	"    signing_secret: {secret: true, make: token}\n", "",
	"{company.signing_secret}", "{agent.hook}",
	"webhook:\n", "webhook:\n  address: agent\n",
	"add the address with the signing secret.", "add the address of {agent.name}.",
).Replace(moduletest.Desk)

// companysOnly is the desk with one account, the company's.
var companysOnly = strings.NewReplacer(`agent:
  settings:
    token: {kind: secret, label: Personal token}
  check:
    get: "{company.url}/api/me"
    account: {id: id}
`, "", `  agent: {headers: {Authorization: "Bearer {agent.token}"}}
`, "").Replace(moduletest.Desk)

// programmed is the desk with a program of its own, which looks at the company.
var programmed = strings.NewReplacer(
	"hosts:", "program: {protocol: 1}\nhosts:",
	`  check:
    get: "{company.url}/api/team"
    expires: key.ends_at
    keeps: {team: team.name}
`, "  check: {by: program}\n",
	"    team: {label: Team}\n", "",
).Replace(moduletest.Desk)

// registered is the desk whose program gives the vendor the address of its events.
var registered = strings.Replace(programmed, "  steps:\n    - Under **Webhooks**, add the address with the signing secret.\n",
	"  register: {by: program}\n", 1)

// paged is the desk whose file names pages of its app.
var paged = programmed + `
atlas:
  parts:
    queues: {by: program, label: Queues, needs: Read queues, holds: [{kind: service}]}
pages:
  home: {label: Overview, url: "https://app.desk.example.com/"}
  plan: {label: Plan, url: "https://app.desk.example.com/{company.plan.page}"}
  queue:
    label: "{args.queue}"
    url: "https://app.desk.example.com/q/{args.queue}"
    args: {queue: {from: {atlas: service}}}
  team: {label: Country, url: "https://app.desk.example.com/{company.country}"}
`

// levelled is the desk whose agents have one of two levels, each still signing in with
// what a person fills in.
var levelled = strings.NewReplacer("agent:\n  settings:", `agent:
  steps: ["For {agent.level}, make a token."]
  access:
    levels:
      - {value: read, label: Read}
      - {value: answer, label: Answer}
  settings:`, "    account: {id: id}\n", "    account: {id: id}\n    level: role\n").Replace(moduletest.Desk)

// ending is the desk that ends an agent's token when it is asked to.
var ending = strings.Replace(moduletest.Desk, "\nauth:\n",
	"\n  revoke: {post: \"{company.url}/api/tokens/end\", as: ending}\nauth:\n  ending: {form: {token: \"{agent.token}\"}}\n", 1)

// narrowed is the robots' service where a person pastes each robot's token, which it ends when
// it is asked to, and where one that is on has to be given a project.
var narrowed = strings.NewReplacer("empty: every project}", "required: true}", "\nauth:\n",
	"\n  revoke: {post: \"https://api.robots.example.com/tokens/end\", as: ending}\nauth:\n  ending: {form: {token: \"{agent.token}\"}}\n",
).Replace(moduletest.Pasted())

// unasking is the robots' service whose form may be left empty, and openKey the same with a
// key as its one question.
var (
	unasking = strings.NewReplacer("    key: {kind: secret, label: Admin key}\n",
		"    team: {kind: text, label: Team, optional: true}\n    projects: {kind: list, label: Projects, optional: true}\n",
		"{company.key}", "{company.team}").Replace(moduletest.Robots)
	openKey = strings.Replace(moduletest.Robots, "label: Admin key}", "label: Admin key, optional: true}", 1)
)

// silent is the made-up chat where nothing shows that an agent works.
var silent = func() string {
	before, rest, _ := strings.Cut(moduletest.Lounge, "    status:\n")
	_, after, _ := strings.Cut(rest, "    thread: {by: program}\n")
	return before + "    thread: {by: program}\n" + after
}()

// What a document pins their packages by.
var (
	postedDigest       = strings.ReplaceAll(moduletest.Digest, "1", "3")
	companysOnlyDigest = strings.ReplaceAll(moduletest.Digest, "1", "4")
	programmedDigest   = strings.ReplaceAll(moduletest.Digest, "1", "5")
	registeredDigest   = strings.ReplaceAll(moduletest.Digest, "1", "6")
	pagedDigest        = strings.ReplaceAll(moduletest.Digest, "1", "9")
	robotsDigest       = strings.ReplaceAll(moduletest.Digest, "1", "7")
	cloudDigest        = strings.ReplaceAll(moduletest.Digest, "1", "d")
	visitsDigest       = strings.ReplaceAll(moduletest.Digest, "1", "b")
	levelledDigest     = strings.ReplaceAll(moduletest.Digest, "1", "8")
	endingDigest       = strings.ReplaceAll(moduletest.Digest, "1", "a")
	narrowedDigest     = strings.ReplaceAll(moduletest.Digest, "11", "19")
	appsDigest         = strings.ReplaceAll(moduletest.Digest, "1", "c")
	suiteDigest        = strings.ReplaceAll(moduletest.Digest, "1", "e")
	loungeDigest       = strings.ReplaceAll(moduletest.Digest, "1", "f")
	silentDigest       = strings.ReplaceAll(moduletest.Digest, "1", "0")
	backlogDigest      = strings.ReplaceAll(moduletest.Digest, "11", "12")
	shelfDigest        = strings.ReplaceAll(moduletest.Digest, "11", "13")
	sharedDigest       = strings.ReplaceAll(moduletest.Digest, "11", "14")
	clubDigest         = strings.ReplaceAll(moduletest.Digest, "11", "15")
	pastedDigest       = strings.ReplaceAll(moduletest.Digest, "11", "16")
	unaskingDigest     = strings.ReplaceAll(moduletest.Digest, "11", "17")
	openKeyDigest      = strings.ReplaceAll(moduletest.Digest, "11", "18")
	hookedDigest       = strings.ReplaceAll(moduletest.Digest, "11", "20")
)

// A CHAT FROM A MODULE ASKS WHEN AN AGENT SHOWS THAT IT WORKS, beside what the module asks
// itself. The answer is the company's, for whichever chat it is on, and shown from there. An
// app that shows nothing is not asked about.
//
// Mutations: ask it for every chat; keep the answer among the connection's settings.
func TestAModulesChatAsksForTheWorkingIndicator(t *testing.T) {
	t.Parallel()
	for digest, shows := range map[string]bool{loungeDigest: true, silentDigest: false} {
		s := newSurface(t)
		s.seedDocument(t, strings.Replace(companyDoc, `"name": "Acme",`, `"name": "Acme",
	"modules": {"lounge": {"source": "ghcr.io/acme/crewlet-lounge", "version": "1.0.0", "digest": "`+digest+`"}},`, 1))
		said, _ := json.Marshal(s.state(t, "lounge")["requirements"])
		if asked := strings.Contains(string(said), `"chat.typing_status"`); asked != shows {
			t.Errorf("a chat that shows it: %v, and its form asks when: %v\n%s", shows, asked, said)
		}
		if !shows {
			continue
		}
		s.connect(t, "lounge", `{"values": {"connection.module": "lounge", "chat.typing_status": "addressed"}}`)
		if got := s.activeCompany(t).Chat.TypingStatus; got != config.StatusAddressed {
			t.Errorf("chat.typing_status = %q, want addressed", got)
		}
		if held, _ := json.Marshal(s.block(t, "lounge")); string(held) != `{"module":"lounge"}` {
			t.Errorf("the connection holds %s", held)
		}
		rows, _ := s.state(t, "lounge")["requirements"].([]any)
		if !slices.ContainsFunc(rows, func(row any) bool {
			asked, _ := row.(map[string]any)
			return asked["field"] == "chat.typing_status" && asked["value"] == "addressed" && asked["present"] == true
		}) {
			t.Errorf("the form does not show the chat's own answer: %v", rows)
		}
	}
}

// A WEBHOOK THE MODULE REGISTERS IS NOBODY'S TO SET UP: its page has no address to
// paste, no step about one and not the secret that goes with it. Its row is the passes'
// to write, since they move the address, where one a person typed is recorded as saved.
func TestAWebhookAModuleRegistersAsksNothingOfAnybody(t *testing.T) {
	t.Parallel()
	for digest, byHand := range map[string]bool{programmedDigest: true, registeredDigest: false} {
		s := staffedBy(t, digest, "true")
		s.vault.values["MODULE_DESK__SIGNING_SECRET"] = "signs-everything"
		state := s.state(t, "desk")
		said, _ := json.Marshal(state)
		for what, there := range map[string]bool{
			"the address":     state["inbound_path"] == "/webhooks/desk",
			"its public form": state["public_url"] == fixtureWebhookBase+"/webhooks/desk",
			"the steps":       strings.Contains(string(said), `"announce"`),
			"the secret":      strings.Contains(string(said), "MODULE_DESK__SIGNING_SECRET"),
		} {
			if there != byHand {
				t.Errorf("registered by hand: %v, and %s is on the page: %v\n%s", byHand, what, there, said)
			}
		}
		s.connect(t, "desk", `{"values": {"connection.module": "desk", "url": "https://desk.example.com", "key": "sk-2"}}`)
		if row := s.status.states["desk"]; (row.Endpoint == fixtureWebhookBase) != byHand {
			t.Errorf("registered by hand: %v, and the row says %+v", byHand, row)
		}
	}
}

// SO IS ONE THAT COMES WITH AN AGENT'S ACCOUNT: the agent's form has no address to paste,
// and nothing of the secret that goes with it.
func TestAWebhookThatComesWithTheAccountIsOnNoForm(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, strings.NewReplacer(`"name": "Acme",`, `"name": "Acme",
	"integrations": {"robots": {"settings": {"key": "${MODULE_ROBOTS__KEY}"}}},
	"modules": {"robots": {"source": "ghcr.io/acme/crewlet-robots", "version": "1.0.0", "digest": "`+appsDigest+`"}},`,
		`"handle": "sre-lead",`, `"handle": "sre-lead", "integrations": {"robots": {"enabled": true}},`).Replace(companyDoc))
	s.vault.values = map[string]string{"MODULE_ROBOTS__KEY": "sk-1", "MODULE_ROBOTS__TOKEN__SRE_LEAD": "tok-1", "MODULE_ROBOTS__HOOK__SRE_LEAD": "s-1"}
	said, _ := json.Marshal(seat(t, s.state(t, "robots"), "sre-lead"))
	for what, there := range map[string]bool{"/webhooks/robots": false, "MODULE_ROBOTS__HOOK": false, "MODULE_ROBOTS__TOKEN__SRE_LEAD": true} {
		if strings.Contains(string(said), what) != there {
			t.Errorf("the agent's form has %s=%v, want %v: %s", what, !there, there, said)
		}
	}
}

// ONLY AN AGENT HAS A FORM OF ITS OWN, a person never, and nobody has one at a
// module that asks nothing of an agent.
func TestWhoHasAFormOfItsOwnAtAModule(t *testing.T) {
	t.Parallel()
	for digest, want := range map[string]string{moduletest.Digest: "[sre-lead cto]", companysOnlyDigest: "[]"} {
		handles := []any{}
		seats, _ := staffedBy(t, digest, "true").state(t, "desk")["seats"].([]any)
		for _, one := range seats {
			held, _ := one.(map[string]any)
			handles = append(handles, held["handle"])
		}
		if got := fmt.Sprint(handles); got != want {
			t.Errorf("with the package %s, %s have a form of their own, want %s", digest[:12], got, want)
		}
	}
}

// THE FORM OF AN AGENT THAT IS OFF NAMES WHAT SAVING IT TURNS IT ON FOR as the vendor called it
// last, which the module's file has not. A ledger that can't be read costs it the name alone.
//
// Mutation: leave the connection without the names, and it says the id.
func TestTheFormOfAnAgentThatIsOffNamesWhatItReaches(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, strings.NewReplacer(robotsDigest, pastedDigest, `{"enabled": true`, `{"scope": ["p1"], "enabled": false`).Replace(robotsCompany))
	s.access.lastNamed = seataccess.Options{ScopeNames: map[string]string{"p1": "Storefront"}}
	says := func() string {
		form, _ := seat(t, s.state(t, "robots"), "sre-lead")["module"].(map[string]any)
		on, _ := form["turns_on"].(map[string]any)
		said, _ := on["says"].(string)
		return said
	}
	if got := says(); !strings.HasSuffix(got, " for Storefront.") {
		t.Errorf("its form says %q", got)
	}
	s.access.lastNamed, s.access.answerErr = seataccess.Options{}, errors.New("the ledger did not answer")
	if got := says(); !strings.HasSuffix(got, " for p1.") {
		t.Errorf("with the ledger unread its form says %q", got)
	}
}

// seat is one agent's part of a state.
func seat(t *testing.T, state map[string]any, handle string) map[string]any {
	t.Helper()
	seats, _ := state["seats"].([]any)
	for _, one := range seats {
		if held, _ := one.(map[string]any); held["handle"] == handle {
			return held
		}
	}
	t.Fatalf("the state has no %s: %v", handle, seats)
	return nil
}

// AN AGENT IS SET UP ON A FORM OF ITS OWN: what it signs in with is kept for it
// and written in no document, the save turns it on, and it signs in at once, so
// the person sees who it is while they still look at it.
func TestAnAgentIsSetUpAtAModule(t *testing.T) {
	t.Parallel()
	const sealed = "MODULE_DESK__TOKEN__SRE_LEAD"
	s := staffed(t, "false")
	s.answersAt(t, func(string) string { return `{"id": "U1"}` })
	before := s.state(t, "desk")
	lead := seat(t, before, "sre-lead")
	if lead["enrolled"] == true || lead["satisfied"] != false || lead["module"] == nil || lead["detail"] != nil {
		t.Errorf("an agent that is off is %v", lead)
	}
	if fmt.Sprint(before["agents_waiting"]) != "[]" || before["satisfied"] != true {
		t.Errorf("with every agent off, %v wait, and the company's form is complete: %v", before["agents_waiting"], before["satisfied"])
	}

	res := s.do(t, http.MethodPost, "/setup/integrations/desk/inputs", `{"seat": "sre-lead", "values": {"token": "pat-1"}}`, nil)
	if res.Code != http.StatusCreated {
		t.Fatalf("the save answered %d: %s", res.Code, res.Body)
	}
	if strings.Contains(res.Body.String(), "pat-1") {
		t.Errorf("the answer holds the token:\n%s", res.Body)
	}
	after, _ := decode(t, res)["state"].(map[string]any)
	if lead := seat(t, after, "sre-lead"); lead["enrolled"] != true || lead["satisfied"] != true {
		t.Errorf("the answer to the save says of the agent %v", lead)
	}
	if got, _ := s.vault.get(sealed); got != "pat-1" {
		t.Errorf("the token is sealed as %q", got)
	}
	for role := range s.activeCompany(t).EachRole() {
		held, _ := json.Marshal(role.Integrations.Connections["desk"])
		if want := `{"enabled":true}`; role.Handle == "sre-lead" && string(held) != want {
			t.Errorf("the document holds %s for it, want %s", held, want)
		}
	}
	sync := s.access.lastSync(t)
	if sync.Kind != "desk" || !slices.Equal(sync.Handles, []string{"sre-lead"}) || !sync.AfterSave || sync.Revision != s.active(t).ID {
		t.Errorf("the save starts the sync %+v", sync)
	}

	// THE COMPANY'S OWN SAVE is nobody's sign-in, and what it saved is tried all the same.
	s.connect(t, "desk", `{"values": {"country": "de"}}`)
	sync = s.access.lastSync(t)
	if len(s.access.agentsSyncs()) != 1 || sync.Kind != "desk" || !sync.Company || len(sync.Handles) != 0 || !sync.AfterSave ||
		sync.Revision != s.active(t).ID || sync.Then == nil {
		t.Errorf("the company's save starts the sync %+v, want the check alone, once it applies", sync)
	}
}

// answersAt has the desk's vendor answer who signs in with a token by what, and with a 401
// where that is empty.
func (s *surface) answersAt(t *testing.T, who func(token string) string) {
	t.Helper()
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if said := who(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")); said != "" {
			fmt.Fprint(w, said)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error": "No such token."}`)
	}))
	t.Cleanup(vendor.Close)
	s.connect(t, "desk", `{"values": {"url": "`+vendor.URL+`", "key": "sk-1"}}`)
}

// WHAT AN AGENT'S VENDOR REFUSES IS NEVER SAVED, since all that is saved goes into the
// agent's box: a token it does not know, one of an account that may do something else than the
// agent is turned on with, one that is another agent's, and one it did not answer about.
func TestARefusedTokenIsNotSaved(t *testing.T) {
	t.Parallel()
	const sealed = "MODULE_DESK__TOKEN__SRE_LEAD"
	known := func(token string) string {
		return map[string]string{"pat-read": `{"id": "U1", "role": "read"}`, "pat-answer": `{"id": "U2", "role": "answer"}`,
			"pat-owner": `{"id": "U3", "role": "owner"}`}[token]
	}
	for name, c := range map[string]struct {
		token string
		code  int
		says  string
	}{
		"unknown": {"pat-gone", http.StatusBadRequest, "Acme Desk refused it. Acme Desk said: No such token."},
		"more than it is turned on with": {"pat-answer", http.StatusBadRequest,
			"Its account has the level Answer, and this turns SRE Lead on at Read. Give its account the level Read at Acme Desk, or choose Answer on the Agents tab first."},
		"no level": {"pat-owner", http.StatusBadRequest,
			"Its account has no level that Crewlet knows, and this turns SRE Lead on at Read. Give its account the level Read at Acme Desk."},
		"another agent's": {"pat-cto", http.StatusBadRequest,
			"This is what CTO signs in to Acme Desk with. Paste what an account of its own signs in with."},
		"the company's": {"sk-1", http.StatusBadRequest,
			"This is what the company's own setup signs in to Acme Desk with. Paste what an account of its own signs in with."},
		"with a space": {"pat- read", http.StatusBadRequest,
			"This personal token contains 1 space (character 5). A personal token is one unbroken line, so copy it again or remove it."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := staffedBy(t, levelledDigest, "false")
			s.answersAt(t, known)
			s.vault.values["MODULE_DESK__TOKEN__CTO"] = "pat-cto"
			res := s.do(t, http.MethodPost, "/setup/integrations/desk/inputs", `{"seat": "sre-lead", "values": {"token": "`+c.token+`"}}`, nil)
			body := decode(t, res)
			if res.Code != c.code || body["field"] != "token" || body["detail"] != c.says {
				t.Errorf("the save answered %d: %s", res.Code, res.Body)
			}
			if got, there := s.vault.get(sealed); there {
				t.Errorf("the token is sealed as %q", got)
			}
			if syncs := s.access.agentsSyncs(); len(syncs) != 0 || leadAt(t, s, "desk").Enabled {
				t.Errorf("a refused save turned the agent on, or started %+v", syncs)
			}
		})
	}

	s := staffedBy(t, levelledDigest, "false")
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	s.connect(t, "desk", `{"values": {"url": "`+gone.URL+`", "key": "sk-1"}}`)
	res := s.do(t, http.MethodPost, "/setup/integrations/desk/inputs", `{"seat": "sre-lead", "values": {"token": "pat-read"}}`, nil)
	if _, there := s.vault.get(sealed); res.Code != http.StatusBadGateway || there {
		t.Errorf("with nobody to ask, the save answered %d: %s", res.Code, res.Body)
	}

	s.answersAt(t, known)
	if res := s.do(t, http.MethodPost, "/setup/integrations/desk/inputs", `{"seat": "sre-lead", "values": {"token": "pat-read"}}`, nil); res.Code != http.StatusCreated {
		t.Errorf("a token with the level that it is turned on with answered %d: %s", res.Code, res.Body)
	}
}

// WHOEVER IS SIGNED OUT WHILE THE VENDOR IS ASKED LEAVES NO TOKEN BEHIND, though the vendor
// knows it, and turns nobody on. The CONTROL is one who stays signed in.
//
// Mutation: ask nothing once the vendor has answered.
func TestAnAgentsTokenIsKeptOnlyForWhoeverIsStillSignedIn(t *testing.T) {
	t.Parallel()
	for _, leaves := range []bool{true, false} {
		s, person := staffedBy(t, levelledDigest, "false"), authtest.SignIn(t)
		s.answersAt(t, func(token string) string {
			if token == "pat-read" && leaves {
				person.SignOut()
			}
			return `{"id": "U1", "role": "read"}`
		})
		res := httptest.NewRecorder()
		person.Through(s.mux).ServeHTTP(res, request(http.MethodPost, "/setup/integrations/desk/inputs",
			`{"seat": "sre-lead", "values": {"token": "pat-read"}}`, nil))
		_, kept := s.vault.get("MODULE_DESK__TOKEN__SRE_LEAD")
		if kept == leaves || (res.Code == http.StatusUnauthorized) != leaves || leadAt(t, s, "desk").Enabled == leaves {
			t.Errorf("signed out meanwhile = %v: answered %d %s and kept = %v", leaves, res.Code, res.Body, kept)
		}
	}
}

// THE FORM OF AN AGENT THAT IS OFF READS AS WHAT SAVING IT MAKES. The document has nothing of
// this one at the desk, so nobody chose a level for it, and a save turns it on at the desk's
// first. The form's steps, its Test and the save all go by that one: a token of an account at
// another is refused in words that say so, and one at that level turns the agent on.
//
// Mutation: read an agent without a block as one that is to have no level.
func TestAnAgentThatIsOffIsTurnedOnFromItsOwnForm(t *testing.T) {
	t.Parallel()
	const refused = "Its account has the level Answer, and this turns CTO on at Read."
	const remedy = "Give its account the level Read at Acme Desk, or choose Answer on the Agents tab first."
	s := staffedBy(t, levelledDigest, "true")
	s.answersAt(t, func(token string) string {
		return map[string]string{"pat-read": `{"id": "U1", "role": "read"}`, "pat-answer": `{"id": "U2", "role": "answer"}`}[token]
	})
	block := func() string {
		for role := range s.activeCompany(t).EachRole() {
			if held, there := role.Integrations.Connections["desk"]; there && role.Handle == "cto" {
				said, _ := json.Marshal(held)
				return string(said)
			}
		}
		return "none"
	}
	if got := block(); got != "none" {
		t.Fatalf("the document has %s for it already", got)
	}
	form := func(state map[string]any, handle string) map[string]any {
		held, _ := seat(t, state, handle)["module"].(map[string]any)
		return held
	}
	before := s.state(t, "desk")
	if got, _ := json.Marshal(form(before, "cto")["turns_on"]); string(got) != `{"choose":"another level","says":"Saving turns CTO on at Read."}` {
		t.Errorf("its form says of what saving it does %s", got)
	}
	if steps := fmt.Sprint(form(before, "cto")["steps"]); !strings.Contains(steps, "For Read, make a token.") {
		t.Errorf("its steps are %s", steps)
	}
	if got, there := form(before, "sre-lead")["turns_on"]; there {
		t.Errorf("the form of an agent that is on says that saving it turns the agent on: %v", got)
	}

	tried := func(token string) map[string]any {
		return decode(t, s.do(t, http.MethodPost, "/setup/integrations/desk/verify",
			`{"seat": "cto", "field": "token", "value": "`+token+`"}`, nil))
	}
	no := tried("pat-answer")
	if warned := fmt.Sprint(no["warnings"]); no["outcome"] != "refused" || no["summary"] != refused || !strings.Contains(warned, remedy) {
		t.Errorf("a token of another level tests as %v", no)
	}
	if yes := tried("pat-read"); yes["outcome"] != "works" {
		t.Errorf("a token of the level that saving gives tests as %v", yes)
	}

	save := func(token string) *httptest.ResponseRecorder {
		return s.do(t, http.MethodPost, "/setup/integrations/desk/inputs",
			`{"seat": "cto", "values": {"connection.enabled": "true", "token": "`+token+`"}}`, nil)
	}
	res := save("pat-answer")
	if body := decode(t, res); res.Code != http.StatusBadRequest || body["field"] != "token" || body["detail"] != refused+" "+remedy {
		t.Errorf("saving a token of another level answered %d: %s", res.Code, res.Body)
	}
	if _, there := s.vault.get("MODULE_DESK__TOKEN__CTO"); there || block() != "none" {
		t.Errorf("a refused save left the document with %s, and the token is sealed: %v", block(), there)
	}

	res = save("pat-read")
	if res.Code != http.StatusCreated {
		t.Fatalf("saving a token of the level that it gives answered %d: %s", res.Code, res.Body)
	}
	// THE DOCUMENT NEED NOT NAME IT: an unsaid level is the first.
	if got := block(); got != `{"enabled":true}` {
		t.Errorf("the document holds %s for it", got)
	}
	after, _ := decode(t, res)["state"].(map[string]any)
	if held := seat(t, after, "cto"); held["enrolled"] != true || form(after, "cto")["turns_on"] != nil {
		t.Errorf("once saved its form says %v", held)
	}
}

// AN AGENT THAT CAN'T BE ON YET SAYS SO ON ITS FORM, before anybody types a key there. A save
// sent all the same is refused in words that name no place of the document, and leaves the
// store as it was: neither the key is in it, nor the one before it among those to be ended.
// Once its projects are chosen the form is free, and the same save turns the agent on.
//
// Mutations: say of the form what a module without a required reach has it say; have
// [configWriter.CheckSeat] take every seat; set aside before the writer runs; answer the
// problem's Message; speak of the document beside it.
func TestAnAgentWithNothingToReachIsNotTurnedOn(t *testing.T) {
	t.Parallel()
	const token, past = "MODULE_ROBOTS__TOKEN__CTO", "MODULE_ROBOTS__RETIRED__CTO"
	s := newSurface(t)
	s.seedDocument(t, strings.NewReplacer(robotsDigest, narrowedDigest, `"level": "build"`, `"level": "build", "scope": ["p1"]`).Replace(robotsCompany))
	s.vault.values = map[string]string{"MODULE_ROBOTS__KEY": "sk-1", token: "pat-1"}
	var reaches []string
	s.programmedBy(t, asktest.Program{"accounts": func(context.Context, asktest.Question) (any, error) {
		return ask.AccountsAnswer{Agents: map[string]*ask.Seen{"cto": {There: true, On: true, ID: "R1", Level: "view", Scope: reaches}}}, nil
	}})
	turnsOn := func() string {
		of, _ := seat(t, s.state(t, "robots"), "cto")["module"].(map[string]any)
		said, _ := json.Marshal(of["turns_on"])
		return string(said)
	}
	if got := turnsOn(); got != `{"choose":"CTO's projects","held":true,"says":"With no project chosen, CTO can't be turned on at Acme Robots."}` {
		t.Errorf("its form says of what saving it does %s", got)
	}

	save := func() *httptest.ResponseRecorder {
		return s.do(t, http.MethodPost, "/setup/integrations/robots/inputs",
			`{"seat": "cto", "values": {"connection.enabled": "true", "token": "pat-2"}}`, nil)
	}
	res := save()
	body := decode(t, res)
	if want := "Choose at least one project for CTO at Acme Robots first: an agent turned on with none can reach nothing there."; res.Code != http.StatusBadRequest ||
		body["error"] != "validation_error" || body["detail"] != want || body["hint"] != nil || body["wrote_secrets"] != nil {
		t.Errorf("the save answered %d: %s", res.Code, res.Body)
	}
	if held, _ := s.vault.get(token); held != "pat-1" {
		t.Errorf("after a refused save the agent has %q", held)
	}
	if kept, there := s.vault.get(past); there {
		t.Errorf("a refused save set %q aside", kept)
	}

	cto := func() (role *config.Role) {
		for r := range s.activeCompany(t).EachRole() {
			if r.Handle == "cto" {
				role = r
			}
		}
		return role
	}
	role := cto()
	role.Integrations.Connections["robots"] = config.RoleConnection{Enabled: new(false), Scope: []string{"p1"}}
	entity, err := json.Marshal(role)
	if err == nil {
		_, err = s.config.ApplyEntity(t.Context(), configapi.ApplyEntityRequest{Kind: "roles", ID: "cto", Body: entity,
			Summary: "a project for it", By: iam.Actor{Name: "operator", Kind: iam.ActorOperator}})
	}
	if err != nil {
		t.Fatalf("choose a project for it: %v", err)
	}
	reaches = []string{"p1"}
	if got := turnsOn(); got != `{"choose":"another level and its projects","says":"Saving turns CTO on at View for p1."}` {
		t.Errorf("once a project is chosen its form says %s", got)
	}
	if res := save(); res.Code != http.StatusCreated || !*cto().Integrations.Connections["robots"].Enabled {
		t.Fatalf("once a project is chosen the save answered %d: %s", res.Code, res.Body)
	}
	held, _ := s.vault.get(token)
	if kept, _ := s.vault.get(past); held != "pat-2" || kept != `[{"token":"pat-1"}]` {
		t.Errorf("the agent signs in with %q, and %q waits for its end", held, kept)
	}
}

// WHERE A REFUSED TOKEN IS PUT RIGHT HAS A KEY OF ITS OWN in the answer to the save, and stands
// in no sentence: the program names the page, and the form draws the button to it.
func TestARefusedSaveSaysWhereItIsPutRight(t *testing.T) {
	t.Parallel()
	const keys = "https://robots.example.com/keys"
	for name, c := range map[string]struct {
		says string
		want any
	}{
		"a page":       {keys, keys},
		"no page":      {"", nil},
		"no safe page": {"http://robots.example.com/keys", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSurface(t)
			s.seedDocument(t, strings.Replace(robotsCompany, robotsDigest, pastedDigest, 1))
			s.vault.values = map[string]string{"MODULE_ROBOTS__KEY": "sk-1"}
			s.programmedBy(t, asktest.Program{"accounts": func(context.Context, asktest.Question) (any, error) {
				return map[string]any{"refused": map[string]string{"said": "It is a person's.", "remedy": "Paste a robot's.", "url": c.says}}, nil
			}})
			res := s.do(t, http.MethodPost, "/setup/integrations/robots/inputs", `{"seat": "sre-lead", "values": {"token": "typed"}}`, nil)
			body := decode(t, res)
			if text, _ := body["detail"].(string); res.Code != http.StatusBadRequest || body["field"] != "token" || body["action_url"] != c.want ||
				!strings.HasSuffix(text, " does not work with this. It is a person's. Paste a robot's.") {
				t.Errorf("the save answered %d: %s", res.Code, res.Body)
			}
		})
	}
}

// WHAT A SAVE REPLACES IS KEPT until its vendor has ended it, since nobody could name it to
// the vendor afterwards. A refused save keeps nothing, and neither does the first one.
func TestAReplacedTokenIsKeptUntilItIsEnded(t *testing.T) {
	t.Parallel()
	const token, past = "MODULE_DESK__TOKEN__SRE_LEAD", "MODULE_DESK__RETIRED__SRE_LEAD"
	s := staffedBy(t, endingDigest, "false")
	s.answersAt(t, func(token string) string {
		return map[string]string{"pat-1": `{"id": "U1"}`, "pat-2": `{"id": "U1"}`}[token]
	})
	for _, c := range []struct {
		token string
		code  int
		holds string
		past  string
	}{
		{"pat-1", http.StatusCreated, "pat-1", ""},
		{"pat-gone", http.StatusBadRequest, "pat-1", ""},
		{"pat-1", http.StatusCreated, "pat-1", ""},
		{"pat-2", http.StatusCreated, "pat-2", `[{"token":"pat-1"}]`},
	} {
		res := s.do(t, http.MethodPost, "/setup/integrations/desk/inputs", `{"seat": "sre-lead", "values": {"token": "`+c.token+`"}}`, nil)
		holds, _ := s.vault.get(token)
		kept, _ := s.vault.get(past)
		if res.Code != c.code || holds != c.holds || kept != c.past {
			t.Errorf("after %s (%d) the agent has %q, and %q waits for its end", c.token, res.Code, holds, kept)
		}
		if strings.Contains(res.Body.String(), "pat-") {
			t.Errorf("the answer holds a token: %s", res.Body)
		}
	}

	// Also of an agent that is turned off with another one typed.
	res := s.do(t, http.MethodPost, "/setup/integrations/desk/inputs", `{"seat": "sre-lead", "values": {"connection.enabled": "false", "token": "pat-3"}}`, nil)
	if kept, _ := s.vault.get(past); res.Code != http.StatusCreated || kept != `[{"token":"pat-1"},{"token":"pat-2"}]` {
		t.Errorf("turned off with another (%d), %q waits for its end", res.Code, kept)
	}
}

// AN AGENT THAT IS ON WAITS UNTIL ITS OWN FORM IS FILLED IN, whatever the
// company's is, and one that is asked to stay off does.
func TestAnAgentWaitsForItsOwnForm(t *testing.T) {
	t.Parallel()
	s := staffed(t, "true")
	state := s.state(t, "desk")
	if fmt.Sprint(state["agents_waiting"]) != "[sre-lead]" || state["satisfied"] != true {
		t.Errorf("%v wait, and the company's form is complete: %v", state["agents_waiting"], state["satisfied"])
	}
	if got := seat(t, state, "sre-lead")["detail"]; got != `Fill in its "Personal token"` {
		t.Errorf("the agent's row says %v", got)
	}
	mustSaveStatus(t, s.status, integration.State{Kind: "desk", Module: "desk",
		Report:   integration.Report{Phase: integration.PhaseDegraded, Actor: integration.ActorOperator},
		Findings: []integration.Finding{{Kind: integration.FindingCredentialRejected, Subject: "cto", Detail: "Its token was refused."}}})
	if got := s.state(t, "desk"); fmt.Sprint(got["agents_waiting"]) != "[sre-lead cto]" {
		t.Errorf("once the loop found something about another, %v wait", got["agents_waiting"])
	}

	s = staffed(t, "true")
	res := s.do(t, http.MethodPost, "/setup/integrations/desk/inputs", `{"seat": "sre-lead", "values": {"connection.enabled": "false"}}`, nil)
	if res.Code != http.StatusCreated {
		t.Fatalf("turning it off answered %d: %s", res.Code, res.Body)
	}
	if got := s.state(t, "desk"); fmt.Sprint(got["agents_waiting"]) != "[]" || seat(t, got, "sre-lead")["enrolled"] == true {
		t.Errorf("turned off, it is %v, and %v wait", seat(t, got, "sre-lead"), got["agents_waiting"])
	}
}

// AN AGENT'S TEST SIGNS IN AS THE AGENT, with the company's own answers as they
// are stored.
func TestAnAgentsTestAsksItsVendor(t *testing.T) {
	t.Parallel()
	asked := make(chan string, 1)
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- r.URL.Path + " " + r.Header.Get("Authorization")
		fmt.Fprint(w, `{"id": "U1"}`)
	}))
	defer vendor.Close()
	s := staffed(t, "true")
	s.connect(t, "desk", `{"values": {"url": "`+vendor.URL+`", "key": "sk-1"}}`)
	res := s.do(t, http.MethodPost, "/setup/integrations/desk/verify", `{"seat": "sre-lead", "field": "token", "value": "pat-typed"}`, nil)
	if body := decode(t, res); res.Code != http.StatusOK || body["outcome"] != string(setup.VerifyWorks) {
		t.Fatalf("it answered %d: %s", res.Code, res.Body)
	}
	if got := <-asked; got != "/api/me Bearer pat-typed" {
		t.Errorf("the vendor was asked %q", got)
	}
	if res := s.do(t, http.MethodPost, "/setup/integrations/desk/verify", `{"field": "token", "value": "pat-typed"}`, nil); res.Code != http.StatusBadRequest {
		t.Errorf("a test of an agent's token on the company's form answered %d: %s", res.Code, res.Body)
	}
}

// WHERE EVERY AGENT'S EVENTS ARRIVE AT AN ADDRESS OF ITS OWN, a person is told
// each one's, with what to do there before and after, and which secret the engine
// made for it.
func TestAnAgentsOwnAddressIsOnItsForm(t *testing.T) {
	t.Parallel()
	s := staffedBy(t, postedDigest, "true")
	s.vault.values["MODULE_DESK__HOOK__SRE_LEAD"] = "made-by-the-engine"
	lead := seat(t, s.state(t, "desk"), "sre-lead")
	const path = "/webhooks/desk/sre-lead"
	if lead["inbound_path"] != path || lead["public_url"] != fixtureWebhookBase+path {
		t.Errorf("its address is %v, at %v", lead["inbound_path"], lead["public_url"])
	}
	own, _ := lead["module"].(map[string]any)
	for part, want := range map[string]string{
		"steps":    "Create an account for SRE Lead.",
		"announce": "add the address of SRE Lead.",
		"kept":     "MODULE_DESK__HOOK__SRE_LEAD",
	} {
		if got := fmt.Sprint(own[part]); !strings.Contains(got, want) || strings.Contains(got, "made-by") {
			t.Errorf("its %s are %s, want %q", part, got, want)
		}
	}

	res := s.do(t, http.MethodDelete, "/setup/integrations/desk", `{"force": true}`, nil)
	if got, _ := json.Marshal(decode(t, res)["orphaned_secrets"]); !strings.Contains(string(got), `"MODULE_DESK__HOOK__SRE_LEAD"`) {
		t.Errorf("a forced disconnect answered %d and names %s", res.Code, got)
	}
}

// AN AGENT IS TURNED ON AT A MODULE ON THE AGENTS TAB, as at every integration, and
// a part of its access that the module does not have is refused by name: nothing
// there could mean it.
func TestAModuleTakesOnlyThePartsItHas(t *testing.T) {
	t.Parallel()
	s := staffed(t, "false")
	const route = "/setup/integrations/desk/access"
	before := s.active(t).ID
	for field, c := range map[string]struct{ set, detail string }{
		"level":       {`"admin"`, "has no levels"},
		"permissions": {`{"tickets": "read"}`, "has no permissions to set by their name"},
		"scope":       {`["ACME"]`, "has no scope to choose"},
		"grants":      {`[{"permission": "Close tickets", "reason": "To tidy up"}]`, "has no permissions to give beside a level"},
	} {
		res := s.do(t, http.MethodPut, route, `{"seats": {"sre-lead": {"desk": {"enabled": true, "`+field+`": `+c.set+`}}}}`, nil)
		body := decode(t, res)
		if res.Code != http.StatusBadRequest || body["error"] != string(httpjson.CodeAccessNotOffered) || body["field"] != field {
			t.Errorf("a save with its %s answered %d: %s", field, res.Code, res.Body)
		}
		if detail := fmt.Sprint(body["detail"]); detail != "Acme Desk "+c.detail+"." {
			t.Errorf("the %s is refused because %q, want that Acme Desk %s", field, detail, c.detail)
		}
	}
	if now := s.active(t).ID; now != before {
		t.Errorf("a refused save moved the fleet to %s", now)
	}

	if res := s.do(t, http.MethodPut, route, `{"seats": {"sre-lead": {"desk": {"enabled": true}}}}`, nil); res.Code != http.StatusOK {
		t.Fatalf("turning it on answered %d: %s", res.Code, res.Body)
	}
	if lead := seat(t, s.state(t, "desk"), "sre-lead"); lead["enrolled"] != true {
		t.Errorf("turned on, it is %v", lead)
	}
	if sync := s.access.lastSync(t); sync.Kind != "desk" || sync.Revision != s.active(t).ID {
		t.Errorf("turning it on starts the sync %+v", sync)
	}
}

// AN AGENT'S LEVEL AT A MODULE IS THE FILE'S TO OFFER, where a person fills in what
// the agent signs in with: one it names is saved, and any other is refused with
// those it has, whether or not the vendor answered.
func TestAnAgentHasALevelOfItsModules(t *testing.T) {
	t.Parallel()
	const route = "/setup/integrations/desk/access"
	for _, live := range []bool{true, false} {
		s := staffedBy(t, levelledDigest, "false")
		s.access.options = []seataccess.Options{{Lane: "desk", Live: live, Levelled: true, SignedIn: true,
			Levels: []seataccess.Level{{ID: "read", Name: "Read"}, {ID: "answer", Name: "Answer"}}}}
		refusedAt(t, s, route, `{"seats": {"sre-lead": {"desk": {"enabled": true, "level": "admin"}}}}`,
			"level", `Level "admin" is not one the vendor lists`)
		refusedAt(t, s, route, `{"seats": {"sre-lead": {"desk": {"enabled": true, "level": "answer", "scope": ["ACME"]}}}}`,
			"scope", "Acme Desk has no scope to choose")

		if res := s.do(t, http.MethodPut, route, `{"seats": {"sre-lead": {"desk": {"enabled": true, "level": "answer"}}}}`, nil); res.Code != http.StatusOK {
			t.Fatalf("a level it has answered %d: %s", res.Code, res.Body)
		}
		if got := leadAt(t, s, "desk"); !got.Enabled || got.Level != "answer" {
			t.Errorf("the document holds %+v, want the agent on at answer", got)
		}
	}
}

// A MODULE WHOSE PROGRAM MAKES THE ACCOUNTS takes a level, a scope and permissions
// beside the level, each judged on what its program lists: none is dropped on the
// way to the document, and one it does not list is refused by name.
func TestAnAgentHasTheLevelScopeAndGrantsAModulesProgramLists(t *testing.T) {
	t.Parallel()
	const route = "/setup/integrations/robots/access"
	s := newSurface(t)
	s.seedDocument(t, strings.NewReplacer(`"name": "Acme",`, `"name": "Acme",
	"integrations": {"robots": {"settings": {"key": "${MODULE_ROBOTS__KEY}"}}},
	"modules": {"robots": {"source": "ghcr.io/acme/crewlet-robots", "version": "1.0.0", "digest": "`+robotsDigest+`"}},`).Replace(companyDoc))
	s.vault.values = map[string]string{"MODULE_ROBOTS__KEY": "sk-1"}
	offer := seataccess.Options{Lane: "robots", Live: true, Levelled: true, Scoped: true, ScopeLive: true,
		Levels: []seataccess.Level{{ID: "view", Name: "View"}, {ID: "build", Name: "Build"},
			{ID: "admin", Name: "Admin", Administers: true}},
		Scope:  []string{"shop", "blog"},
		Grants: []seataccess.GrantEntry{{ID: "logs.read", Name: "Read logs", ScopeKind: "project"}}, GrantScope: []string{"shop", "blog"}}
	s.access.options = []seataccess.Options{offer}

	refusedAt(t, s, route, `{"seats": {"sre-lead": {"robots": {"enabled": true, "level": "owner"}}}}`,
		"level", `Level "owner" is not one the vendor lists`)
	refusedAt(t, s, route, `{"seats": {"sre-lead": {"robots": {"enabled": true, "level": "build", "scope": ["bank"]}}}}`,
		"scope", `"bank" is outside what the company's connection reaches`)
	refusedAt(t, s, route, `{"seats": {"sre-lead": {"robots": {"enabled": true, "level": "build", "permissions": {"logs": "read"}}}}}`,
		"permissions", "Acme Robots has no permissions to set by their name")
	refusedAt(t, s, route, `{"seats": {"sre-lead": {"robots": {"enabled": true, "level": "build",
		"grants": [{"permission": "keys.write", "reason": "To rotate keys"}]}}}}`, "grants", "keys.write")

	// A CATALOGUE THAT WAS NOT READ vouches for no grant, and says so by the module's name.
	offer.Grants = nil
	s.access.options = []seataccess.Options{offer}
	const whole = `{"seats": {"sre-lead": {"robots": {"enabled": true, "level": "build", "scope": ["shop"],
		"grants": [{"permission": "logs.read", "reason": "To read a failed build"}]}}}}`
	refusedAt(t, s, route, whole, "grants", "Acme Robots's catalogue of permissions could not be read just now")

	offer.Grants = []seataccess.GrantEntry{{ID: "logs.read", Name: "Read logs", ScopeKind: "project"}}
	s.access.options = []seataccess.Options{offer}
	if res := s.do(t, http.MethodPut, route, whole, nil); res.Code != http.StatusOK {
		t.Fatalf("what its program lists answered %d: %s", res.Code, res.Body)
	}
	got := leadAt(t, s, "robots")
	if !got.Enabled || got.Level != "build" || !slices.Equal(got.Scope, []string{"shop"}) ||
		len(got.Grants) != 1 || got.Grants[0].Permission != "logs.read" || got.Grants[0].GrantedBy == "" {
		t.Errorf("the document holds %+v, want the level, the scope and the stamped grant", got)
	}
}

// A SETTING THE DOCUMENT CAN'T HOLD IS SAID AT ITS CONTROL, as one the vendor does not offer
// is: the refused save, and its check, name the agent, the lane and the field beside the
// document's own problems. Two agents' settings are no one control's, and one the draft left as
// it was is none of its.
//
// Mutation: name the first problem's control whatever the others are about, or one the draft
// does not change, and a row goes red.
func TestADocumentRefusedForOneControlNamesIt(t *testing.T) {
	t.Parallel()
	const route = "/setup/integrations/robots/access"
	long := strings.Repeat("a", 300)
	on := func(handle, scope string) string {
		return `"` + handle + `": {"robots": {"enabled": true, "level": "build", "scope": ["` + scope + `"]}}`
	}
	for name, c := range map[string]struct {
		stored, draft string
		problems      int
		at            map[string]any
	}{
		"one agent's scope": {robotsCompany, on("sre-lead", long), 1,
			map[string]any{"seat": "sre-lead", "lane": "robots", "field": "scope"}},
		"two entries of it": {robotsCompany, on("sre-lead", long+`", "b`+long), 2,
			map[string]any{"seat": "sre-lead", "lane": "robots", "field": "scope"}},
		"two agents' scopes": {robotsCompany, on("sre-lead", long) + ", " + on("cto", long), 2, map[string]any{}},
		"one the draft leaves": {strings.Replace(robotsCompany, `"level": "build"`, `"level": "build", "scope": ["`+long+`"]`, 1),
			on("cto", "shop"), 1, map[string]any{}},
	} {
		s := newSurface(t)
		s.access.options = []seataccess.Options{{Lane: robots, Live: true, Levelled: true, Scoped: true,
			Levels: []seataccess.Level{{ID: "build", Name: "Build"}}}}
		s.seedDocument(t, c.stored)
		for _, query := range []string{"", "?dry_run=true"} {
			res := s.do(t, http.MethodPut, route+query, `{"seats": {`+c.draft+`}}`, nil)
			body := decode(t, res)
			problems, _ := body["problems"].([]any)
			if res.Code != http.StatusBadRequest || body["error"] != string(httpjson.CodeValidationError) || len(problems) != c.problems {
				t.Fatalf("%s%s answered %d: %.400s", name, query, res.Code, res.Body)
			}
			for _, part := range []string{"seat", "lane", "field"} {
				if body[part] != c.at[part] {
					t.Errorf("%s%s names the %s %v, want %v", name, query, part, body[part], c.at[part])
				}
			}
		}
	}
}

// refusedAt is a save of the Agents tab at route that is refused for its field, saying
// says, and moves nothing.
func refusedAt(t *testing.T, s *surface, route, draft, field, says string) {
	t.Helper()
	before := s.active(t).ID
	res := s.do(t, http.MethodPut, route, draft, nil)
	body := decode(t, res)
	if res.Code != http.StatusBadRequest || body["error"] != string(httpjson.CodeAccessNotOffered) || body["field"] != field ||
		!strings.Contains(fmt.Sprint(body["detail"]), says) {
		t.Errorf("%s answered %d %s, want its %s refused: %s", draft, res.Code, res.Body, field, says)
	}
	if now := s.active(t).ID; now != before {
		t.Errorf("a refused save moved the fleet to %s", now)
	}
}

// leadAt is what the fleet's document asks for the SRE lead at a connection.
func leadAt(t *testing.T, s *surface, name string) seataccess.Desired {
	t.Helper()
	for r := range s.activeCompany(t).EachRole() {
		if r.Seat().Handle() == "sre-lead" {
			return desiredOf(r, seataccess.Lane(name))
		}
	}
	t.Fatal("no SRE lead in the document")
	return seataccess.Desired{}
}

// THE AGENTS TAB OF A NAME NOBODY CONNECTED is not there, and that of a module
// this node has not read is there again shortly.
func TestTheAgentsOfAModuleThatIsNotConnected(t *testing.T) {
	t.Parallel()
	s := installed(t, "")
	if res := s.do(t, http.MethodGet, "/setup/integrations/desk/access", "", nil); res.Code != http.StatusNotFound ||
		decode(t, res)["error"] != string(httpjson.CodeNoSeatAccess) {
		t.Errorf("of an installed module it answered %d: %s", res.Code, res.Body)
	}
	s = staffedBy(t, strings.ReplaceAll(moduletest.Digest, "1", "2"), "true")
	if res := s.do(t, http.MethodGet, "/setup/integrations/desk/access", "", nil); res.Code != http.StatusServiceUnavailable ||
		res.Header().Get("Retry-After") == "" {
		t.Errorf("of a module this node has not read it answered %d: %s", res.Code, res.Body)
	}
}

// WHAT IS AN AGENT'S GOES WITH THE CONNECTION, so only a disconnect that runs no
// teardown names it as left.
func TestDisconnectingAModuleNamesItsAgentsSecretsOnlyWhereTheyStay(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{
		"":                `["MODULE_DESK__KEY"]`,
		`{"force": true}`: `["MODULE_DESK__KEY","MODULE_DESK__TOKEN__SRE_LEAD"]`,
	} {
		s := staffed(t, "true")
		s.vault.values["MODULE_DESK__TOKEN__SRE_LEAD"] = "pat-1"
		res := s.do(t, http.MethodDelete, "/setup/integrations/desk", body, nil)
		if got, _ := json.Marshal(decode(t, res)["orphaned_secrets"]); string(got) != want {
			t.Errorf("DELETE %s answered %d and names %s, want %s", body, res.Code, got, want)
		}
	}
}

// A SECRET THAT STAYS IS NAMED ONCE, also a key that a text to run carries, which is a row
// of the form and kept for the connection too. Mutation: join the two lists as they are.
func TestAForcedDisconnectNamesASecretOnce(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, strings.Replace(companyDoc, `"name": "Acme",`, `"name": "Acme",
	"modules": {"cloud": {"source": "ghcr.io/acme/crewlet-cloud", "version": "1.0.0", "digest": "`+cloudDigest+`"}},
	"integrations": {"cloud": {"settings": {"slug": "acme", "region": "eu-1", "anchor": "acme:12:anchor/a1"}}},`, 1))
	s.vault.values = map[string]string{"MODULE_CLOUD__AUTHORITY": "made-1", "MODULE_CLOUD__KEY": "made-2"}
	res := s.do(t, http.MethodDelete, "/setup/integrations/cloud", `{"force": true}`, nil)
	got, _ := json.Marshal(decode(t, res)["orphaned_secrets"])
	if want := `["MODULE_CLOUD__AUTHORITY","MODULE_CLOUD__KEY"]`; string(got) != want {
		t.Errorf("a forced disconnect answered %d and names %s, want %s", res.Code, got, want)
	}
}

// AN AGENT'S ACCOUNT STAYS WHOLE through a forced disconnect, so that it can be turned on
// again: the ID beside its secret is there as before. Every secret that still works is
// named, one that no form shows too.
//
// Mutations: delete the agent's ID with what a check found; name only what a form shows.
func TestAForcedDisconnectLeavesAnAgentsAccountWhole(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, strings.Replace(robotsCompany, robotsDigest, hookedDigest, 1))
	held := map[string]string{"MODULE_ROBOTS__KEY": "sk-1", "MODULE_ROBOTS__TOKEN__SRE_LEAD": "tok-1",
		"MODULE_ROBOTS__HOOK__SRE_LEAD": "made", "MODULE_ROBOTS__NUMBER__SRE_LEAD": "7"}
	s.vault.values = maps.Clone(held)
	if said, _ := json.Marshal(seat(t, s.state(t, "robots"), "sre-lead")); strings.Contains(string(said), "HOOK") {
		t.Fatalf("the form shows the webhook's secret, so this shows nothing: %s", said)
	}
	res := s.do(t, http.MethodDelete, "/setup/integrations/robots", `{"force": true}`, nil)
	got, _ := json.Marshal(decode(t, res)["orphaned_secrets"])
	if want := `["MODULE_ROBOTS__KEY","MODULE_ROBOTS__HOOK__SRE_LEAD","MODULE_ROBOTS__TOKEN__SRE_LEAD"]`; string(got) != want {
		t.Errorf("a forced disconnect answered %d and names %s, want %s", res.Code, got, want)
	}
	for name, value := range held {
		if there, _ := s.vault.get(name); there != value {
			t.Errorf("%s is %q after a forced disconnect, want %q", name, there, value)
		}
	}
}
