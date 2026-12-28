package connection_test

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/setup"
)

const (
	atDepot  = `url: "${DESK}", client_secret: "${SECRET}", refresh_token: "${REFRESH}"`
	itsToken = "integrations.desk.settings.refresh_token"
)

var forDepot = variables{"SECRET": "cs-1", "REFRESH": "refresh-A"}

// otherwise is the depot's module with pairs of its text replaced.
func otherwise(t *testing.T, pairs ...string) string {
	t.Helper()
	for i := 0; i < len(pairs); i += 2 {
		if !strings.Contains(moduletest.Depot, pairs[i]) {
			t.Fatalf("the depot's module has no %q", pairs[i])
		}
	}
	return strings.NewReplacer(pairs...).Replace(moduletest.Depot)
}

// NO FORM USES UP WHAT NOBODY SAVED: a Test would have the next value and nowhere to keep it,
// and the one just typed would work no more. The form says when it is tried.
func TestNoFormUsesUpWhatNobodySaved(t *testing.T) {
	t.Parallel()
	const once, saved = "It works once, so a test would use it up. Crewlet tries it when you save.", "Crewlet tries it when you save."
	alone := `Authorization: "Bearer {company.access}", X-Badge: "{agent.badge}"`
	for name, tc := range map[string]struct {
		definition string
		agent      string
		notes      map[string]string
		test       string // the setting with the Test, if any
	}{
		"the company's":                   {moduletest.Depot, "", map[string]string{"client_secret": saved, "refresh_token": once}, ""},
		"an agent's, signed with it too":  {moduletest.Depot, "ada", map[string]string{"badge": saved}, ""},
		"an agent's, signed with its own": {otherwise(t, alone, `X-Badge: "{agent.badge}"`), "ada", map[string]string{"badge": ""}, "badge"},
		"the company's, signed without it": {
			otherwise(t, `get: "{company.url}/api/depot"`, "get: \"{company.url}/api/depot\"\n    as: client"), "",
			map[string]string{"client_secret": "", "refresh_token": once}, "client_secret",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := connected(t, tc.definition, "integrations: {desk: {}}\nroles: [{name: Ada}]\n")
			for _, r := range c.Requirements(tc.agent, variables{}.read) {
				if note, asked := tc.notes[r.Field]; asked && r.CheckNote != note {
					t.Errorf("beside %s it says %q, want %q", r.Field, r.CheckNote, note)
				}
				if r.Checkable != (r.Field == tc.test) {
					t.Errorf("%s has a Test: %t", r.Field, r.Checkable)
				}
				_, err := c.Probe(tc.agent, variables{}.read, connection.Means{})(t.Context(), setup.Check{Field: r.Field, Value: func(string) string { return "" }})
				if errors.Is(err, setup.ErrNotCheckable) == r.Checkable {
					t.Errorf("a test of %s ends with %v", r.Field, err)
				}
			}
		})
	}
}

// WHAT A PERSON PASTED FOR AN AGENT IS KEPT UNASKED where asking would use up the company's:
// the agent's own sync asks, with the token the fleet keeps.
func TestAnAgentsValueIsNotVettedAtTheCompanysCost(t *testing.T) {
	t.Parallel()
	l := lookAt(t, moduletest.Depot, atDepot, forDepot, func(http.ResponseWriter, *http.Request) {})
	typed := func(string) string { return "badge-1" }
	field, verdict, err := l.Vet(t.Context(), "ada", map[string]string{"badge": "badge-1"}, typed, l.kept.read, connection.Means{})
	if err != nil || field != "" || verdict.Outcome != "" || l.asked != 0 {
		t.Errorf("it is about %q after %d requests: %+v, %v", field, l.asked, verdict, err)
	}
}

// THE PASS AFTER THE SAVE TRIES WHAT NO TEST DID, once, whatever the module's check is made
// with, and the fleet keeps what it brought.
func TestThePassAfterTheSaveTriesWhatWorksOnce(t *testing.T) {
	t.Parallel()
	for name, definition := range map[string]string{
		"a check signed with it":    moduletest.Depot,
		"a check signed without it": otherwise(t, `get: "{company.url}/api/depot"`, "get: \"{company.url}/oauth/ping\"\n    as: client"),
		"no check at all":           otherwise(t, "  check:\n    get: \"{company.url}/api/depot\"\n", ""),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var shelves moduletest.Shelves
			shelves.Make("refresh-A")
			l := lookAt(t, definition, atDepot, forDepot, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/oauth/ping") {
					fmt.Fprint(w, `{}`)
					return
				}
				shelves.ServeHTTP(w, r)
			})
			for range 2 {
				if got := l.found(t); got != nil {
					t.Errorf("a connection that works says %q", got)
				}
			}
			if got := shelves.Asked(); !slices.Equal(got, []string{"refresh-A"}) {
				t.Errorf("two passes asked with %q", got)
			}
			if text, _, _ := l.fleet.Held(t.Context(), "access"); !strings.Contains(text, "refresh-001") {
				t.Errorf("the fleet keeps %q", text)
			}
			if got := l.Sealed(""); len(got) != 0 {
				t.Errorf("among the company's own values it keeps %q", got)
			}
		})
	}
}

// ONE THE VENDOR DOES NOT TAKE IS SAID AT THE SETTING IT WAS PASTED IN, in the vendor's
// words. A vendor that is away said nothing about it, and nobody is told to paste another.
func TestTheRowNamesTheSettingThatWorksNoMore(t *testing.T) {
	t.Parallel()
	var shelves moduletest.Shelves
	l := lookAt(t, moduletest.Depot, atDepot, forDepot, shelves.ServeHTTP)
	findings, err := l.Converge(t.Context(), l.pass)
	if err != nil || len(findings) != 1 {
		t.Fatalf("a refresh token nobody made is said as %+v, %v", findings, err)
	}
	f := findings[0]
	if f.Kind != integration.FindingCredentialRejected || f.Subject != itsToken ||
		f.Detail != "Acme Depot does not take what Crewlet signs in with. It said: the refresh token was used already" {
		t.Errorf("a refresh token nobody made is said as %+v", f)
	}

	shelves.Rotate = func(w http.ResponseWriter, _ string) bool {
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	}
	away := lookAt(t, moduletest.Depot, atDepot, forDepot, shelves.ServeHTTP)
	if findings, err := away.Converge(t.Context(), away.pass); err == nil || len(findings) > 0 {
		t.Errorf("a depot that is away is said as %+v, %v", findings, err)
	}

	// THE TOKEN'S OWN REFUSAL is the connection's as ever: nothing pasted is at fault.
	shelves.Rotate = nil
	shelves.Make("refresh-A")
	forbidden := lookAt(t, moduletest.Depot, atDepot, forDepot, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/api/depot") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		shelves.ServeHTTP(w, r)
	})
	if got, want := forbidden.found(t), []string{"credential_rejected integrations.desk"}; !slices.Equal(got, want) {
		t.Errorf("a depot that lets the company do nothing says %q, want %q", got, want)
	}
}

// A FORM WITHOUT THE REFRESH TOKEN SAYS SO ONCE, and asks nobody.
func TestNothingIsFetchedWithNothing(t *testing.T) {
	t.Parallel()
	l := lookAt(t, moduletest.Depot, `url: "${DESK}", client_secret: "${SECRET}"`, forDepot, func(http.ResponseWriter, *http.Request) {})
	if got, want := l.found(t), []string{"credential_missing integrations.desk"}; !slices.Equal(got, want) || l.asked != 0 {
		t.Errorf("after %d requests it says %q, want %q", l.asked, got, want)
	}
}
