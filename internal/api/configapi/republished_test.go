package configapi_test

import (
	"net/http"
	"testing"

	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/iam"
)

// A BASE STANDS WHILE THE COMPANY SAYS WHAT IT SAID.
//
// The engine republishes the document each time a pass seals a credential,
// moments after the save that led to it. An editor opened in between names the
// revision before, and was refused for a change nobody made.
//
// Mutation: compare the revision's id alone, in either check, and a write over
// a republished document is refused; call a revision's document the same
// without comparing, and one over a changed document lands.
func TestAWriteStandsOnADocumentPublishedAgain(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seed(t, companyDoc)
	read := s.activeID(t)
	again := func() {
		t.Helper()
		if res := s.do(t, http.MethodPost, "/config/reload", "", summaryHeader); res.Code != http.StatusCreated {
			t.Fatalf("reload = %d: %s", res.Code, res.Body)
		}
	}
	patch := func(mission, tag string) int {
		t.Helper()
		return s.do(t, http.MethodPatch, "/config", `{"mission": "`+mission+`"}`,
			map[string]string{"X-Summary": "edit", "If-Match": tag}).Code
	}
	again()
	again()
	if s.activeID(t) == read {
		t.Fatal("a reload published no revision, so this holds nothing")
	}
	if now, stands, err := s.service().StillStands(t.Context(), read); err != nil || !stands || now != s.activeID(t) {
		t.Errorf("StillStands(the revision read) = %s, %v, %v; want the fleet's, true", now, stands, err)
	}
	if code := patch("one", `"`+read+`"`); code != http.StatusCreated {
		t.Errorf("a patch built before two reloads = %d, want 201", code)
	}

	// THE CONTROL: the patch changed the document, so the same base is stale
	// now, and stays so when that document is published again.
	again()
	if code := patch("two", `"`+read+`"`); code != http.StatusPreconditionFailed {
		t.Errorf("a patch built before another's change = %d, want 412", code)
	}
	by := iam.Actor{Name: "founder", Kind: iam.ActorHuman}
	_, err := s.service().Apply(t.Context(), configapi.ApplyRequest{
		Patch: []byte(`{"mission": "three"}`), Summary: "edit", By: by, Expect: read})
	if err == nil {
		t.Error("a write whose base another changed landed")
	}
	if _, stands, err := s.service().StillStands(t.Context(), "never-was"); err != nil || stands {
		t.Errorf("StillStands(a revision there never was) = %v, %v; want false", stands, err)
	}

	// THE BASE A CALLER INSIDE THE ENGINE NAMES is judged alike.
	built := s.activeID(t)
	again()
	if _, err := s.service().Apply(t.Context(), configapi.ApplyRequest{
		Patch: []byte(`{"mission": "four"}`), Summary: "edit", By: by, Expect: built}); err != nil {
		t.Errorf("a write built before a reload: %v", err)
	}
}
