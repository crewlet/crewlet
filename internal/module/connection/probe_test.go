package connection_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/setup/setuptest"
)

func answers(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}
}

// A MODULE'S TEST SAYS WHAT EVERY INTEGRATION'S DOES, whether the vendor takes
// the key, refuses it, fails or is not there at all.
func TestAModulesTestIsHeldToWhatEveryTestIs(t *testing.T) {
	t.Parallel()
	for name, definition := range map[string]string{
		"a key a choice brings up": moduletest.Desk,
		"two keys":                 strings.Replace(moduletest.Desk, ", only: {plan: pro}}", "}", 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := connected(t, definition, "")
			setuptest.Run(t, setuptest.Vendor{
				App: "Acme Desk", Requirements: c.Requirements("", nil),
				Probe: func(*httptest.Server) setup.Probe { return c.Probe("", variables{}.read, connection.Means{}) },
				Values: func(srv *httptest.Server) map[string]string {
					return map[string]string{"url": srv.URL, "plan": "team", "key": "another"}
				},
				Accept: answers(http.StatusOK, `{"team": {"name": "Acme"}}`),
				Refuse: answers(http.StatusUnauthorized, `{"error": "No such key."}`),
				Outage: answers(http.StatusInternalServerError, "oops"),
			})
		})
	}
}

// try is a Test of the desk's API key with the rest of the form as typed.
func try(t *testing.T, h http.HandlerFunc, typed map[string]string) (setup.Verdict, error) {
	t.Helper()
	srv := httptest.NewServer(h)
	defer srv.Close()
	values := map[string]string{"url": srv.URL, "plan": "team", "key": "sk-typed"}
	for field, value := range typed {
		values[field] = value
	}
	c := connected(t, moduletest.Desk, `integrations:
  desk: {settings: {url: "https://stored.example.com", plan: pro, key: "${STORED}", audit_key: "${STORED}"}}
`)
	verdict, err := c.Probe("", variables{"STORED": "sk-stored"}.read, connection.Means{})(t.Context(), setup.Check{
		Field: "key", Value: func(field string) string { return values[field] },
	})
	if err == nil {
		setuptest.Said(t, "the test", verdict, "sk-typed")
	}
	return verdict, err
}

// THE TEST IS OF WHAT STANDS IN THE FORM and not of what is stored: what is
// typed is tested before it takes the place of what works.
func TestATestIsMadeWithWhatIsTyped(t *testing.T) {
	t.Parallel()
	var got http.Header
	note := func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		fmt.Fprint(w, `{"team": {"name": "Acme"}}`)
	}
	if _, err := try(t, note, nil); err != nil {
		t.Fatal(err)
	}
	if got.Get("X-Api-Key") != "sk-typed" || len(got.Values("X-Audit-Key")) != 0 {
		t.Errorf("the vendor was asked with %v", got)
	}
	if _, err := try(t, note, map[string]string{"plan": "pro", "audit_key": "ak-typed"}); err != nil {
		t.Fatal(err)
	}
	if got.Get("X-Api-Key") != "sk-typed" || got.Get("X-Audit-Key") != "ak-typed" {
		t.Errorf("on the other plan the vendor was asked with %v", got)
	}
}

// A TEST NAMES WHAT IS MISSING, and asks no vendor with a hole in its request.
func TestATestAsksForWhatIsNotTyped(t *testing.T) {
	t.Parallel()
	_, err := try(t, func(http.ResponseWriter, *http.Request) {
		t.Error("the vendor was asked")
	}, map[string]string{"plan": "pro"})
	if !errors.Is(err, setup.ErrUnusableInput) || err.Error() != "Fill in Audit key first." {
		t.Errorf("without the key the other plan needs, it says %v", err)
	}
}

// WHAT CREWLET MAKES IS THERE FROM THE FIRST SAVE ON, so a test that needs it
// waits for that and finds no fault.
func TestATestWaitsForWhatTheEngineMakes(t *testing.T) {
	t.Parallel()
	c := connected(t, desk(t, `X-Api-Key: "{company.key}"`, `X-Api-Key: "{company.key}", X-Signer: "{company.signing_secret}"`), "")
	typed := map[string]string{"url": "https://desk.example.com", "plan": "team", "key": "sk-typed"}
	verdict, err := c.Probe("", variables{}.read, connection.Means{})(t.Context(), setup.Check{
		Field: "key", Value: func(field string) string { return typed[field] },
	})
	if err != nil || verdict.Outcome != setup.VerifyUnchecked {
		t.Errorf("it says %+v, %v", verdict, err)
	}
	setuptest.Said(t, "the test", verdict, "sk-typed")
}

// SOMEBODY AT A FORM HEARS SOON THAT THE PROGRAM IS NOT READY, rather than nothing for as long
// as a compile takes, and one that is ready in time still has the rest of the test's time.
func TestATestDoesNotWaitLongForAProgram(t *testing.T) {
	t.Parallel()
	const most = 2 * time.Second
	for name, c := range map[string]struct {
		takes time.Duration
		ready bool
	}{"in time": {most - time.Second, true}, "later": {time.Minute, false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				began, asked := time.Now(), 0
				program := asktest.Program{
					asktest.Preparing: func(ctx context.Context, _ asktest.Question) (any, error) {
						select {
						case <-time.After(c.takes):
							return nil, nil
						case <-ctx.Done():
							return nil, &host.RunError{Reason: host.NotReady, Why: "it is getting ready", Err: ctx.Err()}
						}
					},
					"company": func(ctx context.Context, _ asktest.Question) (any, error) {
						asked++
						if by, _ := ctx.Deadline(); time.Until(by) != setup.VerifyBudget-c.takes {
							t.Errorf("it has %s to answer", time.Until(by))
						}
						return map[string]any{}, nil
					},
				}
				typed := map[string]string{"url": "https://desk.example.com", "plan": "team", "key": "sk-typed"}
				ctx, cancel := context.WithTimeout(t.Context(), setup.VerifyBudget)
				defer cancel()
				verdict, err := connected(t, programmed(t), "").Probe("", variables{}.read, connection.Means{
					Asker: func(c *connection.Connection, sender *call.Caller, stored connection.Stored) (*ask.Asker, error) {
						return askerOf(program, c, sender, stored)
					},
				})(ctx, setup.Check{Field: "key", Value: func(field string) string { return typed[field] }})
				if c.ready {
					if err != nil || verdict.Outcome != setup.VerifyUnchecked || asked != 1 {
						t.Errorf("it says %+v, %v, and was asked %d times", verdict, err, asked)
					}
					return
				}
				run, _ := errors.AsType[*host.RunError](err)
				if run == nil || run.Reason != host.NotReady || asked != 0 || time.Since(began) != most {
					t.Errorf("after %s it says %+v, %v, and was asked %d times", time.Since(began), verdict, err, asked)
				}
			})
		})
	}
}

// AN ADDRESS WHERE NOBODY ANSWERS is told from a vendor that answered with a
// fault: the first is the person's to correct.
func TestATestSaysThatNobodyAnswers(t *testing.T) {
	t.Parallel()
	gone := httptest.NewServer(nil)
	gone.Close()
	verdict, err := try(t, nil, map[string]string{"url": gone.URL})
	if err != nil || verdict.Outcome != setup.VerifyUnreachable || !strings.Contains(setuptest.Spoken(verdict), "the connection was refused") {
		t.Errorf("it says %+v, %v", verdict, err)
	}
}

// WHAT THE VENDOR SAID DECIDES WHAT A PERSON IS TOLD: a key that may too little
// is no wrong key, and a vendor that asks to wait said nothing about it.
func TestATestSaysWhatTheVendorDid(t *testing.T) {
	t.Parallel()
	soon := time.Now().UTC().AddDate(0, 0, 2)
	for name, tc := range map[string]struct {
		h       http.HandlerFunc
		outcome setup.VerifyOutcome
		says    []string
	}{
		"yes": {answers(http.StatusOK, `{"key": {}}`), setup.VerifyWorks, []string{"Works. Acme Desk accepts it."}},
		"yes, until soon": {
			answers(http.StatusOK, `{"key": {"ends_at": "`+soon.Format(time.RFC3339)+`"}}`),
			setup.VerifyWorks, []string{"Works.", "Expires: " + soon.Format(time.DateOnly), "It expires soon."},
		},
		"it may not": {
			answers(http.StatusForbidden, `{"error": "The key is read-only."}`),
			setup.VerifyRefused, []string{"it may not do what Crewlet needs", "Acme Desk said: The key is read-only"},
		},
		"no such thing": {
			answers(http.StatusNotFound, `{}`),
			setup.VerifyRefused, []string{"does not know what this asks for", "Check the other answers"},
		},
		"wait": {
			func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "3600")
				w.WriteHeader(http.StatusTooManyRequests)
			},
			setup.VerifyUnreachable, []string{"asks to wait"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			verdict, err := try(t, tc.h, nil)
			if err != nil {
				t.Fatal(err)
			}
			said := setuptest.Spoken(verdict)
			for _, want := range tc.says {
				if verdict.Outcome != tc.outcome || !strings.Contains(said, want) {
					t.Errorf("it says %s: %s, want %s and %q", verdict.Outcome, said, tc.outcome, want)
				}
			}
		})
	}
}

// A FORM THAT STILL LACKS A PART IS NOT ASKED ABOUT: nothing of it signs in yet, and a vendor
// would refuse what is right so far.
func TestAFormThatLacksAPartIsNotAskedAbout(t *testing.T) {
	t.Parallel()
	asked := 0
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		fmt.Fprint(w, `{"id": "U1"}`)
	}))
	defer vendor.Close()
	of := connected(t, desk(t, "label: Backup token, optional: true}", "label: Backup token}"),
		"integrations: {desk: {settings: {url: \""+vendor.URL+"\", key: k}}}\nroles: [{name: Ada}]\n")
	typed := map[string]string{"token": "pat-1"}
	for _, want := range []string{"", "token"} {
		field, verdict, err := of.Vet(t.Context(), "ada", typed, func(name string) string { return typed[name] }, variables{}.read,
			connection.Means{})
		if err != nil || field != want || (asked == 1) != (want != "") || (verdict.Outcome == setup.VerifyWorks) != (want != "") {
			t.Errorf("with %d of its 2 parts it is about %q after %d requests: %s, %v", len(typed), field, asked, shown(verdict), err)
		}
		typed["backup"] = "pat-2"
	}
}
