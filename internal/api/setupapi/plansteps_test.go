package setupapi_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/httpjson"
)

// requirementOf is field's requirement in kind's setup as the surface answers it.
func requirementOf(t *testing.T, s *surface, kind, field string) map[string]any {
	t.Helper()
	res := s.do(t, http.MethodGet, "/setup/integrations/"+kind, "", nil)
	reqs, _ := decode(t, res)["requirements"].([]any)
	for _, r := range reqs {
		if m, _ := r.(map[string]any); m["field"] == field {
			return m
		}
	}
	t.Fatalf("%s has no requirement %s: %s", kind, field, res.Body)
	return nil
}

// newSurfaceSeeded is a surface over the plain company, nothing connected.
func newSurfaceSeeded(t *testing.T) *surface {
	t.Helper()
	s := newSurface(t)
	s.seed(t)
	return s
}

// THE SETTINGS ROUTE WRITES A SETTING AND NEVER A CREDENTIAL: a key sent to it
// is refused before anything is sealed, naming the settings it does write, and
// a setting lands as the inputs route would land it. Mutation: let Settable
// admit a secret, and the key is sealed.
func TestTheSettingsRouteWritesASettingAndNeverACredential(t *testing.T) {
	t.Parallel()
	s := newSurfaceSeeded(t)
	res := s.do(t, http.MethodPost, "/setup/integrations/desk/settings",
		`{"values": {"key": "0123456789abcdef0123456789abcdef"}}`, nil)
	if res.Code != http.StatusBadRequest || decode(t, res)["error"] != string(httpjson.CodeInvalidInput) ||
		!strings.Contains(res.Body.String(), "country") {
		t.Fatalf("a key sent as a setting = %d %s, want 400 naming the settings", res.Code, res.Body)
	}
	if requirementOf(t, s, "desk", "key")["present"] == true {
		t.Fatal("a key sent to the settings route was stored")
	}
	s.connect(t, "desk", deskConnect)
	res = s.do(t, http.MethodPost, "/setup/integrations/desk/settings",
		`{"values": {"url": "https://desk.example.com/moved"}}`, nil)
	if res.Code != http.StatusCreated || requirementOf(t, s, "desk", "url")["value"] != "https://desk.example.com/moved" {
		t.Fatalf("a setting = %d %s, want it written", res.Code, res.Body)
	}
	// NOR DOES IT MOVE THE KEY ELSEWHERE, which takes the key again and so a person's own form.
	res = s.do(t, http.MethodPost, "/setup/integrations/desk/settings",
		`{"values": {"url": "https://other.example.com"}}`, nil)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "Enter the API key again") {
		t.Fatalf("another server's address = %d %s, want the key asked for again", res.Code, res.Body)
	}
}

// ONE REQUIREMENT IS CHECKED IN WORDS: the answer is an outcome and a
// sentence, never a value, and a field the integration lacks is not found.
// Mutation: answer a value, or an unknown field as missing, and this fails.
func TestARequirementIsCheckedInWords(t *testing.T) {
	t.Parallel()
	s := newSurfaceSeeded(t)
	path := "/setup/integrations/desk/requirements/key/check"
	res := s.do(t, http.MethodGet, path, "", nil)
	body := decode(t, res)
	if res.Code != http.StatusOK || body["outcome"] != "missing" || body["said"] != "Nothing is saved for API key yet." {
		t.Fatalf("check = %d %s, want missing in words", res.Code, res.Body)
	}
	if res := s.do(t, http.MethodGet, "/setup/integrations/desk/requirements/nope/check", "", nil); res.Code != http.StatusNotFound {
		t.Errorf("an unknown field = %d, want 404", res.Code)
	}
}

// A SETTING PREPARED AT ONE REVISION IS NOT SAVED OVER A LATER ONE: the setup
// read answers its revision as an entity tag, and a settings write sent under
// an older one is refused as stale, writing nothing. Mutation: drop the
// if_match from the write, and the later value is overwritten.
func TestASettingPreparedAtOneRevisionIsNotSavedOverALaterOne(t *testing.T) {
	t.Parallel()
	s := newSurfaceSeeded(t)
	s.connect(t, "desk", deskConnect)
	read := s.do(t, http.MethodGet, "/setup/integrations/desk", "", nil)
	tag := strings.Trim(read.Header().Get("ETag"), `"`)
	if tag == "" {
		t.Fatal("the setup read answers no entity tag")
	}
	if res := s.do(t, http.MethodPost, "/setup/integrations/desk/settings",
		`{"values": {"url": "https://desk.example.com/moved"}}`, nil); res.Code != http.StatusCreated {
		t.Fatalf("the person's own change = %d %s", res.Code, res.Body)
	}
	res := s.do(t, http.MethodPost, "/setup/integrations/desk/settings",
		`{"values": {"url": "https://desk.example.com/later"}, "if_match": "`+tag+`"}`, nil)
	if res.Code != http.StatusConflict || decode(t, res)["error"] != string(httpjson.CodeRevisionAdvanced) {
		t.Fatalf("a change prepared before it = %d %s, want 409 revision_advanced", res.Code, res.Body)
	}
	if r := requirementOf(t, s, "desk", "url"); r["value"] != "https://desk.example.com/moved" {
		t.Errorf("the address reads %v, want the person's own change kept", r["value"])
	}
}
