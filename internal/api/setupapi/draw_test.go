package setupapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/clientca"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/setup"
)

// googleCloudKey is the federation key's row of the Google Cloud listing.
func (s *surface) googleCloudKey(t *testing.T) (setupapi.ToolState, setup.Requirement) {
	t.Helper()
	res := s.do(t, http.MethodGet, "/setup/integrations/google_cloud", "", nil)
	var state setupapi.ToolState
	if err := json.Unmarshal(res.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	for _, r := range state.Requirements {
		if r.Field == "federation_key" {
			return state, r
		}
	}
	t.Fatal("the Google Cloud listing has no federation key")
	return setupapi.ToolState{}, setup.Requirement{}
}

// drawn is the draw route's answer to body.
type drawn struct {
	Public *setup.PublicView `json:"public"`
	Needs  string            `json:"needs"`
	Detail string            `json:"detail"`
	Field  string            `json:"field"`
}

func (s *surface) draw(t *testing.T, body string) (int, drawn) {
	t.Helper()
	return s.drawAt(t, "google_cloud", body)
}

func (s *surface) drawAt(t *testing.T, kind, body string) (int, drawn) {
	t.Helper()
	kind, query, _ := strings.Cut(kind, "?")
	res := s.do(t, http.MethodPost, "/setup/integrations/"+kind+"/draw?"+query, body, nil)
	var out drawn
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		t.Fatalf("draw answered %d: %s", res.Code, res.Body)
	}
	return res.Code, out
}

// GOOGLE CLOUD'S BLOCK IS THERE BEFORE ANY SAVE, AND FOLLOWS WHAT IS TYPED:
// the form's first write makes the key alone, which starts no connection, and
// the block is redrawn through the route from the typed project, a value that
// is no project ID refused at its field and never drawn.
//
// Mutation: let the route draw from a typed key, or draw an unchecked
// project, and a case fails.
func TestGoogleCloudsBlockIsShownBeforeAnySaveAndFollowsWhatIsTyped(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seed(t)
	if _, key := s.googleCloudKey(t); !key.MintFirst || key.Present || key.Public != nil {
		t.Fatalf("before the form opens, the key is %+v, want one made first and not held", key)
	}
	s.connect(t, "google_cloud", `{"generate": ["federation_key"]}`)
	state, key := s.googleCloudKey(t)
	if state.Configured || !key.Present || key.Public == nil || !key.Public.Live {
		t.Fatalf("after the key alone: configured %v, key %+v; want a live block and nothing started",
			state.Configured, key)
	}
	code, got := s.draw(t, `{"field": "federation_key", "values": {"identity_project": "acme-ids-7", "atlas_read": "true"}}`)
	if code != http.StatusOK || got.Public == nil || !strings.Contains(got.Public.Text, "IDENTITY=acme-ids-7\n") ||
		!strings.Contains(got.Public.Text, "crewlet-atlas") {
		t.Fatalf("drawn %d %+v", code, got)
	}
	for _, tc := range []struct {
		body  string
		code  int
		field string
	}{
		{`{"field": "federation_key", "values": {"identity_project": "acme; rm -rf ~"}}`, http.StatusBadRequest,
			"identity_project"},
		{`{"field": "federation_key", "values": {"federation_key": "a key of mine"}}`, http.StatusBadRequest, ""},
		{`{"field": "provider", "values": {}}`, http.StatusBadRequest, ""},
	} {
		code, got := s.draw(t, tc.body)
		if code != tc.code || got.Public != nil || got.Field != tc.field {
			t.Errorf("%s: %d %+v, want %d refusing %q", tc.body, code, got, tc.code, tc.field)
		}
	}
}

// A MODULE'S TEXT TO RUN IS THERE BEFORE ANY SAVE, LIKE THE ENGINE'S OWN: the form's first
// write makes the key and nothing in the document, and the program then writes the text
// from what is typed.
//
// THE KEY'S PRIVATE HALF IS NEVER IN IT, whatever the program writes: a person pastes this
// text where others may read it.
func TestAModulesTextToRunFollowsWhatIsTypedAndNeverHoldsTheKey(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, strings.Replace(companyDoc, `"name": "Acme",`, `"name": "Acme",
	"modules": {"cloud": {"source": "ghcr.io/acme/crewlet-cloud", "version": "1.0.0", "digest": "`+cloudDigest+`"}},`, 1))
	var told map[string]any
	said := func(about map[string]any) any {
		return map[string]any{"text": "trust " + fmt.Sprint(about["slug"]) + "\n" + fmt.Sprint(about["authority.certificate"])}
	}
	s.programmedBy(t, asktest.Program{"draw": func(_ context.Context, q asktest.Question) (any, error) {
		var asked struct {
			Setting string
			Company map[string]any
		}
		if err := q.Into(&asked); err != nil {
			return nil, err
		}
		if told = asked.Company; asked.Setting != "anchor" {
			return nil, fmt.Errorf("asked for the text of %q", asked.Setting)
		}
		return said(told), nil
	}})
	rows := func() (key, anchor setup.Requirement) {
		t.Helper()
		var state setupapi.ToolState
		if err := json.Unmarshal(s.do(t, http.MethodGet, "/setup/integrations/cloud", "", nil).Body.Bytes(), &state); err != nil {
			t.Fatal(err)
		}
		for _, r := range state.Requirements {
			switch r.Field {
			case "authority":
				key = r
			case "anchor":
				anchor = r
			}
		}
		return key, anchor
	}
	const typed = `{"field": "authority", "values": {"slug": "acme", "region": "us-1"}}`
	key, anchor := rows()
	if !key.MintFirst || !key.SealedOnly || key.Present || key.Public != nil || key.Label != "Setup script" || anchor.PrintedBy != "authority" || !anchor.Required {
		t.Fatalf("before the form opens, the key is %+v and the answer %+v", key, anchor)
	}
	if code, got := s.drawAt(t, "cloud", typed); code != http.StatusBadRequest || got.Public != nil {
		t.Errorf("without a key it answers %d, %+v", code, got)
	}
	if res := s.do(t, http.MethodPost, "/setup/integrations/cloud/inputs", `{"generate": ["authority"], "summary": "Made the key"}`, nil); res.Code != http.StatusCreated {
		t.Fatalf("making the key answered %d: %s", res.Code, res.Body)
	}
	sealed, _ := s.vault.get("MODULE_CLOUD__AUTHORITY")
	authority, err := clientca.Parse(sealed)
	if err != nil {
		t.Fatal(err)
	}
	if held := s.block(t, "cloud"); held != nil {
		t.Errorf("a form that was opened started a connection: %v", held)
	}
	if key, _ = rows(); !key.Present || key.Public == nil || !key.Public.Live || !slices.Equal(key.Public.DrawnFrom, []string{"slug", "region"}) {
		t.Fatalf("once it is made, the key is %+v", key)
	}
	code, got := s.drawAt(t, "cloud", typed)
	if code != http.StatusOK || got.Public == nil || got.Public.Text != "trust acme\n"+authority.CertificatePEM() || got.Public.Language != "sh" || !got.Public.Live {
		t.Fatalf("it answers %d, %+v", code, got)
	}
	want := map[string]any{"slug": "acme", "region": "us-1", "region.tools": "eu-1", "region.end": "cloud.example.us", "authority": true, "authority.certificate": authority.CertificatePEM()}
	if !reflect.DeepEqual(told, want) {
		t.Errorf("the program is told %v, want what its text is written from alone: %v", told, want)
	}
	for _, body := range []string{
		`{"field": "authority", "values": {"slug": "No good!"}}`, `{"field": "authority", "values": {"anchor": "acme:42:anchor/ab1"}}`,
		`{"field": "slug", "values": {}}`,
	} {
		if code, got := s.drawAt(t, "cloud", body); code != http.StatusBadRequest || got.Public != nil {
			t.Errorf("%s is answered %d, %+v", body, code, got)
		}
	}

	said = func(map[string]any) any {
		return map[string]any{"refused": map[string]any{"said": "The short name is taken", "remedy": "Type another one."}}
	}
	if code, got := s.drawAt(t, "cloud", typed); code != http.StatusOK || got.Public != nil || got.Needs != "The short name is taken. Type another one." {
		t.Errorf("where something is missing it answers %d, %+v", code, got)
	}
	for name, text := range map[string]string{"the key": sealed, "another key": "-----BEGIN PRIVATE KEY-----\nMIIB\n-----END PRIVATE KEY-----\n"} {
		said = func(map[string]any) any { return map[string]any{"text": "trust\n" + text} }
		res := s.do(t, http.MethodPost, "/setup/integrations/cloud/draw", typed, nil)
		if res.Code != http.StatusInternalServerError || strings.Contains(res.Body.String(), "PRIVATE") {
			t.Errorf("a text with %s is answered %d: %s", name, res.Code, res.Body)
		}
	}
}

// A SECOND ACCOUNT'S TEXT IS THERE BEFORE THE CONNECTION IS: the key is made and the text
// written for the name it will have, which the first one's key has no part in.
func TestASecondConnectionsTextIsDrawnBeforeItIsMade(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, strings.Replace(companyDoc, `"name": "Acme",`, `"name": "Acme",
	"modules": {"cloud": {"source": "ghcr.io/acme/crewlet-cloud", "version": "1.0.0", "digest": "`+cloudDigest+`"}},`, 1))
	s.programmedBy(t, asktest.Program{"draw": func(_ context.Context, q asktest.Question) (any, error) {
		var asked struct{ Company map[string]any }
		if err := q.Into(&asked); err != nil {
			return nil, err
		}
		return map[string]any{"text": fmt.Sprint(asked.Company["authority.certificate"])}, nil
	}})
	res := s.do(t, http.MethodPost, "/setup/integrations/cloud_eu/inputs?module=cloud", `{"generate": ["authority"], "summary": "Made the key"}`, nil)
	if res.Code != http.StatusCreated {
		t.Fatalf("making the key answered %d: %s", res.Code, res.Body)
	}
	if held := s.block(t, "cloud_eu"); held != nil {
		t.Errorf("a form that was opened started a connection: %v", held)
	}
	sealed, _ := s.vault.get("CONNECTION_CLOUD_EU__CLOUD__AUTHORITY")
	authority, err := clientca.Parse(sealed)
	if err != nil {
		t.Fatal(err)
	}
	const typed = `{"field": "authority", "values": {"slug": "acme", "region": "us-1"}}`
	if code, got := s.drawAt(t, "cloud_eu?module=cloud", typed); code != http.StatusOK || got.Public == nil || got.Public.Text != authority.CertificatePEM() {
		t.Errorf("it answers %d, %+v", code, got)
	}
	if code, got := s.drawAt(t, "cloud_eu", typed); code != http.StatusNotFound {
		t.Errorf("a name that nothing has answers %d, %+v", code, got)
	}
}
