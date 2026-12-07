package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/artifacts"
)

// linkApp is a closed node at a company address served under a path, so a
// link's page has to be built on `api.external_url` rather than the request.
func linkApp(t *testing.T) *api.App {
	t.Helper()
	b := closedPosture()
	b.API.ExternalURL = "https://acme.example.com/crewlet/"
	return newApp(t, api.Options{Bootstrap: &b, Assets: tree()})
}

// AN ARTIFACT'S LINK OPENS ITS STANDALONE PAGE on the company's own address, by
// the label the engine hands out or the id, with no credential asked: the page
// signs a browser in and frames the artifact on the artifacts origin (ADR-0200).
//
// Mutation: build the page on the request's host, or on the gallery's
// `#/artifacts/{id}` without `/standalone`, and the location check fails.
func TestAnArtifactsLinkOpensItsStandalonePage(t *testing.T) {
	t.Parallel()
	a := linkApp(t)
	id := artifacts.IDFor("op-link-route")
	want := "https://acme.example.com/crewlet/dashboard#/artifacts/" + id.String() + "/standalone"
	for _, ref := range []string{string(id.Label()), strings.ToUpper(string(id.Label())), id.String()} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			rec := httptest.NewRecorder()
			a.ServeHTTP(rec, httptest.NewRequest(method, artifacts.LinkPrefix+ref, nil))
			if rec.Code != http.StatusFound || rec.Header().Get("Location") != want {
				t.Errorf("%s %s answered %d at %q, want %d at %q", method, ref, rec.Code,
					rec.Header().Get("Location"), http.StatusFound, want)
			}
		}
	}
}

// THE LINK ANSWERS EVERY CALLER ALIKE: signed out, holding the operator's token,
// or presenting a bearer nobody issued. It reads nobody and nothing, so its
// answer cannot say whether an artifact exists or whether the caller may open
// it; the page's own reads decide that, refusing both alike
// (artifactsapi.TestACallerWithNoRelationIsToldTheArtifactIsNotFound).
//
// Mutation: mount the route guarded, and the signed-out and wrong-bearer rows
// answer 401.
func TestAnArtifactsLinkAnswersEveryCallerAlike(t *testing.T) {
	t.Parallel()
	a := linkApp(t)
	path := artifacts.IDFor("op-link-any-caller").Link("")
	var first *httptest.ResponseRecorder
	for who, bearer := range map[string]string{"signed out": "", "the operator": "secret",
		"a bearer nobody issued": "not-a-token-this-node-knows"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Errorf("%s: answered %d, want %d", who, rec.Code, http.StatusFound)
			continue
		}
		if first == nil {
			first = rec
		} else if rec.Header().Get("Location") != first.Header().Get("Location") ||
			rec.Body.String() != first.Body.String() {
			t.Errorf("%s: answered %q %q, unlike another caller's %q %q", who,
				rec.Header().Get("Location"), rec.Body, first.Header().Get("Location"), first.Body)
		}
	}
}

// A LINK THAT NAMES NO ARTIFACT IS REFUSED IN THE ENGINE'S ENVELOPE, saying
// so, rather than opening a page that cannot load: a reference neither
// spelling reads, the zero id, and the uuid in a spelling ParseID refuses. A
// path past the label is no route at all.
func TestALinkThatNamesNoArtifactIsNotFound(t *testing.T) {
	t.Parallel()
	a := linkApp(t)
	id := artifacts.IDFor("op-link-refused")
	for _, ref := range []string{"nothing", strings.Repeat("0", artifacts.LabelLen),
		"00000000-0000-0000-0000-000000000000", strings.ToUpper(id.String()),
		string(id.Label())[:artifacts.LabelLen-1]} {
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, artifacts.LinkPrefix+ref, nil))
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusNotFound ||
			body["error"] != "not_found" || !strings.Contains(body["detail"], "names no artifact") {
			t.Errorf("%q answered %d %s, want 404 not_found saying the link names no artifact",
				ref, rec.Code, rec.Body)
		}
		if loc := rec.Header().Get("Location"); loc != "" {
			t.Errorf("%q was sent to %q", ref, loc)
		}
	}
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, id.Link("")+"/standalone", nil))
	if rec.Code != http.StatusNotFound || rec.Header().Get("Location") != "" {
		t.Errorf("a path past the label answered %d at %q, want no route", rec.Code,
			rec.Header().Get("Location"))
	}
}
