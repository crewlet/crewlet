package setupapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/setup"
)

// deskVendor is the made-up desk's vendor: what it answers a check, and the two
// keys each request came with.
type deskVendor struct {
	URL string

	mu    sync.Mutex
	asked []string
}

// newDeskVendor answers every request status and body.
func newDeskVendor(t *testing.T, status int, body string) *deskVendor {
	t.Helper()
	v := &deskVendor{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.mu.Lock()
		v.asked = append(v.asked, r.Header.Get("X-Api-Key")+" "+r.Header.Get("X-Audit-Key"))
		v.mu.Unlock()
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	v.URL = srv.URL
	return v
}

// keys is the key and the audit key of every request, in order.
func (v *deskVendor) keys() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.asked)
}

// deskAt is a company connected to the desk at vendor, on the plan with an audit
// key, both its keys stored.
func deskAt(t *testing.T, vendor *deskVendor) *surface {
	t.Helper()
	s := installed(t, "")
	s.connect(t, "desk", `{"values": {"connection.module": "desk", "url": "`+vendor.URL+`",
		"plan": "pro", "key": "stored-key", "audit_key": "stored-audit"}}`)
	return s
}

// snapshot is every value the vault holds.
func (v *vault) snapshot() map[string]string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return maps.Clone(v.values)
}

func (v *vault) put(t *testing.T, name, value string) {
	t.Helper()
	if err := v.Set(t.Context(), name, value, testAuthor, secrets.SourceAPI, pinned); err != nil {
		t.Fatal(err)
	}
}

func verifyBody(field, value string, extra string) string {
	body := `{"field": "` + field + `", "value": "` + value + `"`
	if extra != "" {
		body += ", " + extra
	}
	return body + "}"
}

// WHAT THE VENDOR SAID IS THE ANSWER, whole, as a 200: a refusal and an
// outage at the vendor are what the check found, not a failure of the route.
func TestAVerifyAnswersWhatTheVendorSaid(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		status int
		body   string
		want   setup.Verdict
	}{
		{http.StatusOK, `{"key": {"ends_at": "2020-01-02T00:00:00Z"}}`, setup.Works("Works. Acme Desk accepts it.",
			setup.Fact{Label: "Expires", Value: "2020-01-02"},
			setup.Warning{Title: "Its expiry date has passed.", Action: "Create its replacement now."})},
		{http.StatusUnauthorized, `{"error": "No such key"}`,
			setup.Refused("Acme Desk refused it.", setup.SaidBy("Acme Desk", "No such key"))},
		{http.StatusServiceUnavailable, "",
			setup.Unreachable("Acme Desk could not answer, so it could not say whether this works.")},
	} {
		t.Run(string(c.want.Outcome), func(t *testing.T) {
			t.Parallel()
			vendor := newDeskVendor(t, c.status, c.body)
			res := installed(t, "").do(t, http.MethodPost, "/setup/integrations/desk/verify",
				verifyBody("key", "sk-1", `"values": {"url": "`+vendor.URL+`"}`), nil)
			if res.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", res.Code, res.Body)
			}
			var got setup.Verdict
			if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("answered %+v, want %+v", got, c.want)
			}
			for field := range decode(t, res) {
				if !slices.Contains([]string{"outcome", "summary", "facts", "warnings"}, field) {
					t.Errorf("the answer carries %s beside outcome, summary, facts and warnings", field)
				}
			}
		})
	}
}

// NOTHING IS WRITTEN. Not the value, not a pointer, not a revision and not a
// reconcile finding: a check is a read the vendor answers.
func TestAVerifyWritesNothing(t *testing.T) {
	t.Parallel()
	vendor := newDeskVendor(t, http.StatusOK, `{}`)
	s := deskAt(t, vendor)

	before, err := s.configs.List(t.Context(), 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	active := s.active(t)
	sealed := s.vault.snapshot()
	row, _ := s.status.get("desk")

	for _, body := range []string{
		verifyBody("key", "a-new-key", ""),
		verifyBody("key", "a-new-key", `"values": {"audit_key": "a-typed-secret"}`),
	} {
		res := s.do(t, http.MethodPost, "/setup/integrations/desk/verify", body, nil)
		if res.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", res.Code, res.Body)
		}
		// AND THE CHECKED VALUE NEVER COMES BACK.
		if strings.Contains(res.Body.String(), "a-new-key") || strings.Contains(res.Body.String(), "a-typed-secret") {
			t.Errorf("the answer carries the checked value: %s", res.Body)
		}
	}

	after, err := s.configs.List(t.Context(), 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Errorf("a check stored a revision: %d before, %d after", len(before), len(after))
	}
	if still := s.active(t); still.ID != active.ID {
		t.Errorf("a check moved the fleet's revision from %s to %s", active.ID, still.ID)
	}
	if got := s.vault.snapshot(); !maps.Equal(got, sealed) {
		t.Errorf("a check changed the sealed store: %v, was %v", got, sealed)
	}
	if got, _ := s.status.get("desk"); !reflect.DeepEqual(got, row) {
		t.Errorf("a check changed the reconcile row to %+v, from %+v", got, row)
	}
}

// EVERY FIELD THE PERSON DID NOT TYPE IS READ THE WAY THE WRITE WOULD READ IT:
// what the document holds, resolved through the store. A key changed on a
// working integration is checked at the address and with the other key already
// in force, and a typed value wins over the stored one.
func TestAVerifyReadsTheStoredValueOfAnUntypedField(t *testing.T) {
	t.Parallel()
	first, second := newDeskVendor(t, http.StatusOK, `{}`), newDeskVendor(t, http.StatusOK, `{}`)
	s := deskAt(t, first)
	for _, also := range []string{"", `"values": {"url": "` + second.URL + `", "audit_key": "typed-audit"}`} {
		res := s.do(t, http.MethodPost, "/setup/integrations/desk/verify", verifyBody("key", "typed-key", also), nil)
		if res.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", res.Code, res.Body)
		}
	}
	if got := first.keys(); !slices.Equal(got, []string{"typed-key stored-audit"}) {
		t.Errorf("with nothing else typed, the stored address was asked with %q", got)
	}
	if got := second.keys(); !slices.Equal(got, []string{"typed-key typed-audit"}) {
		t.Errorf("the typed address was asked with %q", got)
	}
}

// NOTHING STORED GOES TO ANOTHER ADDRESS UNASKED: a Test and a save that change it are refused at
// the first key that didn't come with it, one that no answer asks for now too, and a save with
// the keys goes through. The form knows from the list which keys these are.
//
// Mutation: judge it in one of the two handlers alone, or leave `sent_to` out of the list.
func TestAnotherAddressTakesTheKeysAgain(t *testing.T) {
	t.Parallel()
	first, second := newDeskVendor(t, http.StatusOK, `{}`), newDeskVendor(t, http.StatusOK, `{}`)
	s := deskAt(t, first)
	moved := `"url": "` + second.URL + `"`
	active := s.active(t).ID
	for name, tc := range map[string]struct{ path, body, field string }{
		"a test, without the other key": {"verify", verifyBody("key", "typed-key", `"values": {`+moved+`}`), "audit_key"},
		"a save, with neither":          {"inputs", `{"values": {` + moved + `}}`, "key"},
		"a save, with what the form shows of one": {"inputs",
			`{"values": {` + moved + `, "key": "${MODULE_DESK__KEY}", "audit_key": "typed"}}`, "key"},
		"a save that asks for one no more": {"inputs",
			`{"values": {` + moved + `, "key": "typed", "plan": "team"}}`, "audit_key"},
	} {
		res := s.do(t, http.MethodPost, "/setup/integrations/desk/"+tc.path, tc.body, nil)
		body := decode(t, res)
		said, _ := body["detail"].(string)
		if res.Code != http.StatusBadRequest || body["field"] != tc.field ||
			!strings.HasSuffix(said, " again: the stored one was given for "+first.URL+".") {
			t.Errorf("%s: it answered %d: %s", name, res.Code, res.Body)
		}
	}
	if got := second.keys(); len(got) != 0 {
		t.Errorf("the new address was asked with %q before the keys were given for it", got)
	}
	if now := s.active(t).ID; now != active {
		t.Errorf("a refused save moved the revision from %s to %s", active, now)
	}
	res := s.do(t, http.MethodPost, "/setup/integrations/desk/inputs",
		`{"values": {`+moved+`, "key": "new-key", "audit_key": "new-audit"}}`, nil)
	if res.Code != http.StatusCreated {
		t.Errorf("a save with both keys answered %d: %s", res.Code, res.Body)
	}
	for _, r := range s.state(t, "desk")["requirements"].([]any) {
		row := r.(map[string]any)
		_, sent := row["sent_to"]
		if field := row["field"]; sent != (field == "key" || field == "audit_key") {
			t.Errorf("%s says that it is sent to an address: %t", field, sent)
		}
	}
}

// A WHOLE `${NAME}` IS RESOLVED through this node's chain before it is
// checked, and one naming nothing is the request's fault, named: checked as
// its literal text, the vendor would refuse it and the person would rotate a
// key that may be fine.
func TestAVerifyResolvesAReferenceAndRefusesOneNamingNothing(t *testing.T) {
	t.Parallel()
	vendor := newDeskVendor(t, http.StatusOK, `{}`)
	s := deskAt(t, vendor)
	s.vault.put(t, "SPARE_DESK_KEY", "the-spare-key")

	res := s.do(t, http.MethodPost, "/setup/integrations/desk/verify",
		verifyBody("key", "${SPARE_DESK_KEY}", `"values": {"audit_key": "  ${SPARE_DESK_KEY} "}`), nil)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", res.Code, res.Body)
	}
	if got := vendor.keys(); !slices.Equal(got, []string{"the-spare-key the-spare-key"}) {
		t.Errorf("the references were not resolved: %q", got)
	}

	missing := s.do(t, http.MethodPost, "/setup/integrations/desk/verify",
		verifyBody("key", "${NO_SUCH_SECRET}", ""), nil)
	if missing.Code != http.StatusBadRequest {
		t.Fatalf("status = %d: %s", missing.Code, missing.Body)
	}
	body := decode(t, missing)
	if body["error"] != string(httpjson.CodeInvalidInput) ||
		body["detail"] != "There is no secret NO_SUCH_SECRET." {
		t.Errorf("answered %v", body)
	}
}

// A FIELD NOTHING CAN CHECK AHEAD answers its own sentence, and no vendor is
// asked: SSH's authority is proved by each server that trusts it.
func TestAnUncheckableFieldAnswersItsNoteAndAsksNoVendor(t *testing.T) {
	t.Parallel()
	typed, err := setup.ShapeSSHCertificateAuthority.Mint()
	if err != nil {
		t.Fatal(err)
	}
	vendor := newDeskVendor(t, http.StatusOK, `{}`)
	res := deskAt(t, vendor).do(t, http.MethodPost, "/setup/integrations/ssh/verify",
		verifyBody("certificate_authority", strings.ReplaceAll(typed, "\n", `\n`), ""), nil)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", res.Code, res.Body)
	}
	got := decode(t, res)
	if got["outcome"] != string(setup.VerifyUnchecked) ||
		got["summary"] != "Each server proves it with Test connection." {
		t.Errorf("answered %v", got)
	}
	if asked := vendor.keys(); len(asked) != 0 {
		t.Errorf("a vendor was asked about a field it cannot check: %q", asked)
	}
}

// THE REQUEST'S OWN FAULTS, each refused by name before any vendor is asked.
func TestAVerifyRefusesWhatItCannotCheck(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		path   string
		body   string
		status int
		code   httpjson.Code
	}{
		{"an unknown kind", "/setup/integrations/zendesk/verify",
			verifyBody("token", "x", ""), http.StatusNotFound, httpjson.CodeUnknownKind},
		{"a field the kind does not take", "/setup/integrations/desk/verify",
			verifyBody("password", "x", ""), http.StatusBadRequest, httpjson.CodeInvalidInput},
		{"a field nothing checks on its own", "/setup/integrations/desk/verify",
			verifyBody("url", "https://desk.example.com", ""), http.StatusBadRequest, httpjson.CodeInvalidInput},
		{"a field with no check and no note", "/setup/integrations/desk/verify",
			verifyBody("owner", "ops@example.com", ""), http.StatusBadRequest, httpjson.CodeInvalidInput},
		{"an empty value", "/setup/integrations/desk/verify",
			verifyBody("key", "  ", ""), http.StatusBadRequest, httpjson.CodeInvalidInput},
		{"no field", "/setup/integrations/desk/verify",
			`{"value": "x"}`, http.StatusBadRequest, httpjson.CodeInvalidInput},
		{"a form value the kind does not take", "/setup/integrations/desk/verify",
			verifyBody("key", "x", `"values": {"region": "eu"}`),
			http.StatusBadRequest, httpjson.CodeInvalidInput},
		{"a per-seat field asked of the company", "/setup/integrations/desk/verify",
			verifyBody("token", "pat-1", ""), http.StatusBadRequest, httpjson.CodeInvalidInput},
		{"a seat that takes no setup", "/setup/integrations/desk/verify",
			verifyBody("token", "pat-1", `"seat": "nobody"`), http.StatusNotFound,
			httpjson.CodeInvalidInput},
		{"an unknown key", "/setup/integrations/desk/verify",
			`{"field": "key", "value": "x", "store": true}`,
			http.StatusBadRequest, httpjson.CodeInvalidBody},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			vendor := newDeskVendor(t, http.StatusOK, `{}`)
			s := staffed(t, "false")
			s.connect(t, "desk", `{"values": {"url": "`+vendor.URL+`", "key": "sk-1"}}`)
			res := s.do(t, http.MethodPost, c.path, c.body, nil)
			if res.Code != c.status {
				t.Fatalf("status = %d, want %d: %s", res.Code, c.status, res.Body)
			}
			if got := decode(t, res)["error"]; got != string(c.code) {
				t.Errorf("error = %v, want %s", got, c.code)
			}
			if asked := vendor.keys(); len(asked) != 0 {
				t.Errorf("a vendor was asked about a refused request: %q", asked)
			}
		})
	}
}

// NO COMPANY, NO CHECK: the form a check is made from is the active
// document's, and there is none.
func TestAVerifyWithNoActiveRevisionIsRefused(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	res := s.do(t, http.MethodPost, "/setup/integrations/desk/verify",
		verifyBody("key", "x", ""), nil)
	if res.Code != http.StatusConflict ||
		decode(t, res)["error"] != string(httpjson.CodeNoActiveRevision) {
		t.Fatalf("answered %d %s, want 409 no_active_revision", res.Code, res.Body)
	}
}

// WHAT THE ENGINE DECIDES, as distinct from what the vendor does: a check the
// inputs cannot make is the request's fault with the check's own sentence, and
// a check this node could not start is the engine's, whose words stay in the log.
func TestAChecksOwnRefusalsAreAnsweredByWhoseFaultTheyAre(t *testing.T) {
	t.Parallel()
	missing := installed(t, "").do(t, http.MethodPost, "/setup/integrations/desk/verify", verifyBody("key", "x", ""), nil)
	if missing.Code != http.StatusBadRequest || decode(t, missing)["detail"] != "Fill in Address first." {
		t.Errorf("a check with no address = %d %s, want 400 naming it", missing.Code, missing.Body)
	}
	// Its module's program makes the check, and the fixture runs none.
	fault := staffedBy(t, programmedDigest, "false").do(t, http.MethodPost, "/setup/integrations/desk/verify",
		verifyBody("key", "x", ""), nil)
	if fault.Code != http.StatusInternalServerError || strings.Contains(fault.Body.String(), "fixture") {
		t.Errorf("an engine's fault = %d %s, want 500 and none of its words", fault.Code, fault.Body)
	}
}

// EVERY CREDENTIAL A FORM SHOWS IS EITHER CHECKABLE OR SAYS WHEN IT IS
// PROVED. A secret that is neither is a field whose Test button answers a
// blank sentence, and the form cannot tell the person when to expect an
// answer. Walked over what the surface SERVES, for every integration of the
// engine's own and a module's, so a field added to a list is held to the same line.
func TestEveryCredentialIsCheckableOrSaysWhenItIsProved(t *testing.T) {
	t.Parallel()
	seen := 0
	s := staffed(t, "true")
	for _, kind := range append([]integration.Kind{"desk"}, integration.Kinds...) {
		res := s.do(t, http.MethodGet, "/setup/integrations/"+string(kind), "", nil)
		if res.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", kind, res.Code, res.Body)
		}
		state := decode(t, res)
		lists := [][]any{}
		if rows, ok := state["requirements"].([]any); ok {
			lists = append(lists, rows)
		}
		seats, _ := state["seats"].([]any)
		for _, row := range seats {
			seat, _ := row.(map[string]any)
			if rows, ok := seat["requirements"].([]any); ok {
				lists = append(lists, rows)
			}
		}
		for _, rows := range lists {
			for _, row := range rows {
				r, _ := row.(map[string]any)
				if r["kind"] != string(setup.KindSecret) || r["hidden"] == true {
					continue
				}
				seen++
				checkable := r["checkable"] == true
				note, _ := r["check_note"].(string)
				switch {
				case checkable && note != "":
					t.Errorf("%s.%s is checkable and carries a note saying it is not",
						kind, r["field"])
				case !checkable && strings.TrimSpace(note) == "":
					t.Errorf("%s.%s is neither checkable nor says when it is proved",
						kind, r["field"])
				}
			}
		}
	}
	if seen == 0 {
		t.Fatal("no credential was walked, so this certified nothing")
	}
}

// A TYPED VALUE ITS FIELD REFUSES IS ANSWERED AT THAT FIELD, BEFORE ANY VENDOR
// IS ASKED, as saving answers it: whitespace or an invisible character in a
// credential, a character outside a vendor's alphabet where its field declares
// a shape (SSH's certificate authority), and a value typed beside the checked one. The
// sentence never quotes the credential. Mutation: drop the check from the
// verify route, and each refused value reaches the probe.
func TestAVerifyRefusesAMalformedValueBeforeAnyVendorIsAsked(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		kind        integration.Kind
		body        string
		field, says string
		// secret is the credential's text, which no answer may carry.
		secret string
	}{
		{"a wrapped paste", "desk",
			verifyBody("key", "desk_wrapped paste", ""), "key", "1 space", "wrapped"},
		{"a value its shape refuses", integration.KindSSH,
			verifyBody("certificate_authority", "no-key-at-all", ""), "certificate_authority", "not an SSH certificate authority", "no-key-at-all"},
		{"another field typed with a space", "desk",
			verifyBody("key", "desk_fine_key", `"values": {"audit_key": "typed secret"}`),
			"audit_key", "1 space", "desk_fine"},
	} {
		vendor := newDeskVendor(t, http.StatusOK, `{}`)
		s := deskAt(t, vendor)
		res := s.do(t, http.MethodPost, "/setup/integrations/"+string(tc.kind)+"/verify", tc.body, nil)
		body := decode(t, res)
		path, _ := body["path"].(string)
		detail, _ := body["detail"].(string)
		if res.Code != http.StatusBadRequest || body["error"] != string(httpjson.CodeInvalidInput) ||
			body["field"] != tc.field || !strings.HasSuffix(path, "."+tc.field) || !strings.Contains(detail, tc.says) {
			t.Errorf("%s: %d %v, want 400 invalid_input at %s saying %q", tc.name, res.Code, body, tc.field, tc.says)
		}
		if strings.Contains(res.Body.String(), tc.secret) {
			t.Errorf("%s: the refusal quotes the credential: %s", tc.name, res.Body)
		}
		if asked := vendor.keys(); len(asked) != 0 {
			t.Errorf("%s: the vendor was asked %d times", tc.name, len(asked))
		}
	}
}

// noMeans are for a test whose modules have no program, and that nobody signs in for.
var noMeans = connection.Means{
	Asker:    noAsker,
	SignedIn: func(context.Context, string) (*call.SignIn, error) { return nil, nil },
}

func noAsker(*connection.Connection, *call.Caller, connection.Stored) (*ask.Asker, error) {
	return nil, errors.New("the fixture runs no module's program")
}

// THE AGENTS' OWN KEYS FOLLOW THE COMPANY'S ADDRESS, also where the company has none there. So
// another one is taken from whoever may write a credential, and never as a plain setting, which
// carries none. Another path at the same place is a setting like any, and so is every address
// that no agent has a key for.
//
// Mutations: ask only for a typed credential, at the save or at the Test; let the settings route
// write it; count every agent, with a key or not.
func TestAnotherAddressForTheAgentsKeysIsACredentialWrite(t *testing.T) {
	t.Parallel()
	const elsewhere = `{"values": {"url": "https://other.example.com"}}`
	test := verifyBody("key", "typed", `"values": {"url": "https://other.example.com"}`)
	for name, tc := range map[string]struct {
		path, body     string
		without        bool
		stored, unused int
	}{
		"a setting":                       {"settings", elsewhere, false, http.StatusBadRequest, http.StatusCreated},
		"a setting at the same place":     {"settings", `{"values": {"url": "https://desk.example.com/eu"}}`, true, http.StatusCreated, http.StatusCreated},
		"a save":                          {"inputs", elsewhere, false, http.StatusCreated, http.StatusCreated},
		"a save, without the right to":    {"inputs", elsewhere, true, http.StatusForbidden, http.StatusCreated},
		"a test, without the right to it": {"verify", test, true, http.StatusForbidden, http.StatusOK},
	} {
		for held, want := range map[string]int{"pat-1": tc.stored, "": tc.unused} {
			t.Run(name+", held "+held, func(t *testing.T) {
				t.Parallel()
				s := installed(t, `"integrations": {"desk": {"settings": {"url": "https://desk.example.com"}}},`)
				var names any
				if held != "" {
					s.vault.put(t, leadsToken, held)
					names = []any{"SRE Lead"}
				}
				if got := requirementOf(t, s, "desk", "url")["keys_of"]; !reflect.DeepEqual(got, names) {
					t.Errorf("the address says that the keys of %v go there, want %v", got, names)
				}
				if tc.without {
					s.setup.RefuseSecretWrites()
				}
				res := s.do(t, http.MethodPost, "/setup/integrations/desk/"+tc.path, tc.body, nil)
				if res.Code != want {
					t.Fatalf("it answered %d, want %d: %s", res.Code, want, res.Body)
				}
				if want == http.StatusBadRequest {
					body := decode(t, res)
					if body["field"] != "url" || body["detail"] !=
						"This address is where the agents' keys are sent. Change it on Acme Desk's page." {
						t.Errorf("the refusal is %v", body)
					}
				}
			})
		}
	}
}
