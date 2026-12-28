package webhooks_test

import (
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/pagepolicy"
)

// A LANDING PAGE RUNS ONLY ITS OWN INLINE BLOCKS.
//
// It is unauthenticated, renders values an arriving browser supplies,
// and shares an origin with the dashboard, whose operator token sits in
// localStorage. It is served under a policy that allows its own style and
// script by hash and nothing else, and nobody may frame it.
//
// What is checked is a REAL response against its REAL header: every inline
// block a browser receives on every arrival has its hash in the policy, and the
// policy holds no hash that no arrival renders. That is what fails when a block
// changes without its hash, when a block starts depending on the request, or
// when a policy is computed from something other than what is served.
func TestALandingPageAllowsExactlyItsOwnInlineBlocks(t *testing.T) {
	t.Parallel()
	// A RECEIVER PER ARRIVAL and ONE STORE under all of them: a landing page writes nothing to the store and reads
	// nothing from it, and a store per arrival was an open each of a real
	// database for pages that never touch one.
	db := edgeStore(t)
	for _, page := range []struct {
		name     string
		arrivals map[string]*httptest.ResponseRecorder
	}{
		{"slack-oauth", map[string]*httptest.ResponseRecorder{
			"the CLI flow":      getLanding(t, newEdgeOn(t, db), "code=abc&state=ceo"),
			"the manual flow":   getLanding(t, newEdgeOn(t, db), "code=abc"),
			"Slack's refusal":   getLanding(t, newEdgeOn(t, db), "error=access_denied"),
			"a direct visit":    getLanding(t, newEdgeOn(t, db), ""),
			"hostile markup":    getLanding(t, newEdgeOn(t, db), "code=<style>*{}</style>"),
			"hostile in state":  getLanding(t, newEdgeOn(t, db), "code=ok&state=<script>x()</script>"),
			"hostile in error":  getLanding(t, newEdgeOn(t, db), "error=</code><script>x()</script>"),
			"an empty code key": getLanding(t, newEdgeOn(t, db), "code="),
		}},
	} {
		t.Run(page.name, func(t *testing.T) {
			t.Parallel()
			var policy string
			rendered := map[string][]string{"style-src": nil, "script-src": nil}
			for name, res := range page.arrivals {
				header := res.Header()
				for key, want := range map[string]string{
					"X-Frame-Options":        "DENY",
					"X-Content-Type-Options": "nosniff",
					"Referrer-Policy":        "no-referrer",
					// Each says what one request found, and an address
					// that carries a one-time link or code.
					"Cache-Control": "no-store",
				} {
					if got := header.Get(key); got != want {
						t.Errorf("%s: %s = %q, want %q", name, key, got, want)
					}
				}
				got := header.Get("Content-Security-Policy")
				if policy == "" {
					policy = got
				} else if got != policy {
					t.Errorf("%s: the policy differs between arrivals:\n%s\n%s", name, got, policy)
				}
				// NOTHING FROM ITS OWN ORIGIN. A landing is a public
				// route, served on the public listener when a deployment
				// sets one, and nothing else is served there: a rooted
				// link to /static/ is a broken image on exactly the
				// socket the page is published on. And no reference the
				// template refused to trust, which it writes as ZgotmplZ.
				for _, ref := range []string{`src="/`, `href="/`, "ZgotmplZ"} {
					if strings.Contains(res.Body.String(), ref) {
						t.Errorf("%s: the page carries %s, which the public listener "+
							"cannot serve", name, ref)
					}
				}
				styles, scripts := pagepolicy.InlineBlocks(res.Body.Bytes())
				for _, block := range styles {
					rendered["style-src"] = append(rendered["style-src"], pagepolicy.Hash(block))
				}
				for _, block := range scripts {
					rendered["script-src"] = append(rendered["script-src"], pagepolicy.Hash(block))
				}
			}

			directives := parsePolicy(policy)
			for key, want := range map[string]string{
				"default-src":     "'none'",
				"img-src":         "data:",
				"base-uri":        "'none'",
				"form-action":     "'none'",
				"frame-ancestors": "'none'",
			} {
				if got := strings.Join(directives[key], " "); got != want {
					t.Errorf("%s = %q, want %q (policy: %s)", key, got, want, policy)
				}
			}
			for _, key := range []string{"style-src", "script-src"} {
				want := slices.Sorted(maps.Keys(set(rendered[key])))
				if len(want) == 0 {
					want = []string{"'none'"}
				}
				got := slices.Sorted(slices.Values(directives[key]))
				if !slices.Equal(got, want) {
					t.Errorf("%s allows %v, but the page renders %v", key, got, want)
				}
			}
		})
	}
}

// parsePolicy splits a Content-Security-Policy into its directives.
func parsePolicy(policy string) map[string][]string {
	out := map[string][]string{}
	for _, part := range strings.Split(policy, ";") {
		fields := strings.Fields(part)
		if len(fields) > 0 {
			out[fields[0]] = fields[1:]
		}
	}
	return out
}

func set(values []string) map[string]bool {
	out := map[string]bool{}
	for _, v := range values {
		out[v] = true
	}
	return out
}
