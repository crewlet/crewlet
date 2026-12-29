package setuptest_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/setup/setuptest"
)

// honest is a vendor whose probe keeps every clause: one GET to /me, and only
// its 401 told as a refusal.
func honest() setuptest.Vendor {
	return vendor(func(srv *httptest.Server) setup.Probe {
		return func(ctx context.Context, check setup.Check) (setup.Verdict, error) {
			if check.Field != "token" && check.Field != "plan" {
				return setup.Verdict{}, setup.NotCheckable("Acme", check.Field)
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/me", nil)
			if err != nil {
				return setup.Verdict{}, err
			}
			res, err := srv.Client().Do(req)
			if err != nil {
				return setup.Unanswered("Acme", err), nil
			}
			defer res.Body.Close()
			_, _ = io.Copy(io.Discard, res.Body)
			switch {
			case res.StatusCode == http.StatusUnauthorized:
				return setup.Refused("Acme refused it."), nil
			case res.StatusCode >= 300:
				return setup.Unreachable("Acme could not say whether this works."), nil
			}
			return setup.Works("Works. Acme accepted it."), nil
		}
	})
}

func vendor(probe func(*httptest.Server) setup.Probe) setuptest.Vendor {
	return setuptest.Vendor{
		App: "Acme",
		Requirements: []setup.Requirement{
			{Field: "url", Kind: setup.KindURL},
			{Field: "token", Kind: setup.KindSecret, Checkable: true},
			{Field: "signing_secret", Kind: setup.KindSecret, CheckNote: "Acme proves it."},
		},
		Probe:  probe,
		Values: func(srv *httptest.Server) map[string]string { return map[string]string{"url": srv.URL} },
		Accept: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) },
		Refuse: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) },
		Outage: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) },
	}
}

// THE CONTROL: an honest vendor passes every clause.
func TestAnHonestProbePassesTheSuite(t *testing.T) {
	t.Parallel()
	setuptest.Run(t, honest())
	setuptest.Run(t, choosing("free"))
}

// choosing is a vendor that takes a token under the plan pro alone, whose plan has the
// form's Test under these.
func choosing(alone ...string) setuptest.Vendor {
	v := honest()
	v.Requirements[1].AskedWhen = &setup.Gate{Field: "plan", In: []string{"pro"}}
	v.Requirements[1].CheckWith = []string{"url", "plan"}
	v.Requirements = append(v.Requirements, setup.Requirement{Field: "plan", Kind: setup.KindChoice, Checkable: true,
		CheckWhen: &setup.Gate{Field: "plan", In: alone}, CheckWith: []string{"url"}})
	return v
}

// AND EVERY WAY OF LYING IS CAUGHT by the clause it breaks. A suite that
// agreed only with itself would certify nothing.
func TestTheSuiteCatchesEveryLie(t *testing.T) {
	t.Parallel()
	lie := func(answer func(check setup.Check) (setup.Verdict, error)) setuptest.Vendor {
		h := honest()
		inner := h.Probe
		h.Probe = func(srv *httptest.Server) setup.Probe {
			honestProbe := inner(srv)
			return func(ctx context.Context, check setup.Check) (setup.Verdict, error) {
				if v, err := answer(check); err != nil || v.Outcome != "" {
					return v, err
				}
				return honestProbe(ctx, check)
			}
		}
		return h
	}
	for _, c := range []struct {
		name   string
		clause string
		vendor setuptest.Vendor
	}{
		{"a checkable field it cannot check", "every checkable field works against an accepting vendor",
			lie(func(setup.Check) (setup.Verdict, error) {
				return setup.Unchecked("Acme proves it later."), nil
			})},
		{"an outage called a refusal", "an outage is unreachable, never a refusal",
			lie(func(setup.Check) (setup.Verdict, error) {
				return setup.Refused("Acme refused it."), nil
			})},
		{"a dead vendor called a refusal", "a vendor nothing can reach is unreachable",
			lie(func(setup.Check) (setup.Verdict, error) {
				return setup.Refused("Acme refused it."), nil
			})},
		{"a refusal called working", "a refusing vendor is a refusal",
			lie(func(setup.Check) (setup.Verdict, error) {
				return setup.Works("Works."), nil
			})},
		{"a note answered by the probe", "a field it cannot check is refused as one",
			lie(func(check setup.Check) (setup.Verdict, error) {
				if check.Field == "signing_secret" {
					return setup.Unchecked("Acme proves it."), nil
				}
				return setup.Verdict{}, nil
			})},
		{"a summary repeating the credential", "every checkable field works against an accepting vendor",
			lie(func(check setup.Check) (setup.Verdict, error) {
				return setup.Works("Works with " + check.Value(check.Field) + "."), nil
			})},
		{"a summary that is not a sentence", "every checkable field works against an accepting vendor",
			lie(func(setup.Check) (setup.Verdict, error) {
				return setup.Works("works"), nil
			})},
		{"a summary that says everything at once", "every checkable field works against an accepting vendor",
			lie(func(setup.Check) (setup.Verdict, error) {
				return setup.Works("Works. The key reaches 3 projects. It expires on 2026-12-04."), nil
			})},
		{"a summary past a glance", "every checkable field works against an accepting vendor",
			lie(func(setup.Check) (setup.Verdict, error) {
				return setup.Works("Works, and the key reaches every project in the Organization " +
					"along with the applications, policies and keys of every agent it runs."), nil
			})},
		{"a fact carrying an em dash", "a refusing vendor is a refusal",
			lie(func(setup.Check) (setup.Verdict, error) {
				return setup.Refused("Acme refused it.", setup.Fact{Label: "Acme said", Value: "Acme \u2014 no"}), nil
			})},
		{"a fact repeating the credential", "a refusing vendor is a refusal",
			lie(func(check setup.Check) (setup.Verdict, error) {
				return setup.Refused("Acme refused it.", setup.Fact{Label: "Acme said", Value: check.Value(check.Field) + " is bad"}), nil
			})},
		{"a fact whose label is a sentence", "every checkable field works against an accepting vendor",
			lie(func(setup.Check) (setup.Verdict, error) {
				return setup.Works("Works.", setup.Fact{Label: "The key belongs to the application", Value: "acme"}), nil
			})},
		{"a fact whose label carries a colon", "every checkable field works against an accepting vendor",
			lie(func(setup.Check) (setup.Verdict, error) {
				return setup.Works("Works.", setup.Fact{Label: "Account:", Value: "acme"}), nil
			})},
		{"a fact whose value is a sentence", "every checkable field works against an accepting vendor",
			lie(func(setup.Check) (setup.Verdict, error) {
				return setup.Works("Works.", setup.Fact{Label: "Expires", Value: "On 2026-12-04."}), nil
			})},
		{"a warning with no action", "every checkable field works against an accepting vendor",
			lie(func(setup.Check) (setup.Verdict, error) {
				return setup.Works("Works.", setup.Warning{Title: "The key is broad."}), nil
			})},
		{"a working credential's warning that names no risk", "every checkable field works against an accepting vendor",
			lie(func(setup.Check) (setup.Verdict, error) {
				return setup.Works("Works.", setup.Warning{Action: "Rotate it."}), nil
			})},
		{"a warning whose title is not a sentence", "every checkable field works against an accepting vendor",
			lie(func(setup.Check) (setup.Verdict, error) {
				return setup.Works("Works.", setup.Warning{Title: "broad", Action: "Rotate it."}), nil
			})},
		{"an action repeating the credential", "a refusing vendor is a refusal",
			lie(func(check setup.Check) (setup.Verdict, error) {
				return setup.Refused("Acme refused it.", setup.Warning{Action: "Replace " + check.Value(check.Field) + "."}), nil
			})},
		{"a link repeating the credential", "a refusing vendor is a refusal",
			lie(func(check setup.Check) (setup.Verdict, error) {
				return setup.Refused("Acme refused it.", setup.Warning{Action: "Replace it.",
					ActionURL: "https://acme.example.com/keys?key=" + check.Value(check.Field)}), nil
			})},
		{"a check made with a field that is not on the list",
			"a check made with other fields names them on a checkable field",
			func() setuptest.Vendor {
				v := honest()
				v.Requirements[1].CheckWith = []string{"region"}
				return v
			}()},
		{"a check made with a field that has its own test",
			"a check made with other fields names them on a checkable field",
			func() setuptest.Vendor {
				v := honest()
				v.Requirements = append(v.Requirements,
					setup.Requirement{Field: "pair", Kind: setup.KindSecret, Checkable: true,
						CheckWith: []string{"url", "token"}})
				return v
			}()},
		{"a check made with a field that has its own test under the same answer",
			"a check made with other fields names them on a checkable field", choosing("free", "pro")},
		{"a group on a field that is not checkable",
			"a check made with other fields names them on a checkable field",
			func() setuptest.Vendor {
				v := honest()
				v.Requirements[2].CheckWith = []string{"url"}
				return v
			}()},
		{"no checkable field at all", "every checkable field works against an accepting vendor",
			func() setuptest.Vendor {
				v := honest()
				v.Requirements = v.Requirements[:1]
				return v
			}()},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if !fails(t, c.clause, c.vendor) {
				t.Errorf("the clause %q passed a vendor that lies", c.clause)
			}
		})
	}
}

// fails drives one named clause against a recorder and reports whether it
// went red. A recorder rather than a subtest, because a failing subtest fails
// its parent whatever t.Run returns.
func fails(t *testing.T, clause string, v setuptest.Vendor) bool {
	t.Helper()
	for _, c := range setuptest.Cases() {
		if c.Name != clause {
			continue
		}
		rec := &recorder{}
		func() {
			defer func() { _ = recover() }()
			c.Fn(rec, v)
		}()
		return rec.failed
	}
	t.Fatalf("no clause named %q", clause)
	return false
}

type recorder struct{ failed bool }

func (*recorder) Helper() {}

func (r *recorder) Errorf(string, ...any) { r.failed = true }

func (r *recorder) Fatalf(format string, args ...any) {
	r.failed = true
	panic(fmt.Sprintf(format, args...))
}
