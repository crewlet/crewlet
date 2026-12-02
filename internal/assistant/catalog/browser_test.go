package catalog_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/proposal"
)

// browserTool is the browser tool named name.
func browserTool(t *testing.T, name string) catalog.Tool {
	t.Helper()
	i := slices.IndexFunc(catalog.BrowserTools(), func(tool catalog.Tool) bool { return tool.Name == name })
	if i < 0 {
		t.Fatalf("no browser tool %s", name)
	}
	return catalog.BrowserTools()[i]
}

// A BROWSER STEP NEVER TAKES AN ADDRESS OR A CREDENTIAL, AND NEVER THE SCOPE
// (ADR-0186, ADR-0061). The browser tools are not in the catalogue every turn
// is offered; browser_act offers no navigation; a step is held to the
// arguments its kind takes; text shaped like a credential is refused; and no
// tool declares a scope or a site. Mutation: offer navigate, or let a key be
// typed, and this fails.
func TestABrowserStepNeverTakesAnAddressACredentialOrTheScope(t *testing.T) {
	t.Parallel()
	for _, tool := range catalog.Tools() {
		if _, browsing := catalog.BrowserCallOf(tool.Name); browsing || tool.Kind == catalog.KindBrowser {
			t.Errorf("%s is in the catalogue every turn is offered", tool.Name)
		}
	}
	for _, tool := range catalog.BrowserTools() {
		raw, _ := json.Marshal(tool.Parameters)
		for _, word := range []string{"scope", "site", "url", "navigate"} {
			if strings.Contains(string(raw), `"`+word) {
				t.Errorf("%s declares %q: %s", tool.Name, word, raw)
			}
		}
	}
	act := browserTool(t, catalog.BrowserActTool)
	snapshot := uuid.NewString()
	req, err := act.Request(map[string]any{"snapshot_id": snapshot, "action": "type", "ref": 4,
		"text": "Crewlet", "submit": true})
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != proposal.BrowserMethod || req.Path != proposal.BrowserActionPath+"browser.act" ||
		string(req.Body) != `{"action":{"kind":"type","ref":4,"submit":true,"text":"Crewlet"},"snapshotId":"`+snapshot+`"}` {
		t.Errorf("a typing step built %s %s %s", req.Method, req.Path, req.Body)
	}
	for name, args := range map[string]map[string]any{
		"navigation":          {"snapshot_id": snapshot, "action": "navigate"},
		"a click with no ref": {"snapshot_id": snapshot, "action": "click"},
		"a key on a click":    {"snapshot_id": snapshot, "action": "click", "ref": 2, "key": "Enter"},
		"a made-up snapshot":  {"snapshot_id": "latest", "action": "back"},
		"a key typed":         {"snapshot_id": snapshot, "action": "type", "ref": 2, "text": "sk-ant-api03-" + strings.Repeat("x", 40)},
	} {
		if _, err := act.Request(args); !errors.Is(err, catalog.ErrInvalidArguments) {
			t.Errorf("%s was built: %v", name, err)
		}
	}
}

// BROWSER_OPEN OPENS ONLY A PUBLIC SITE (ADR-0187): https on a site's own host,
// with no credentials, and never a loopback, private-network or link-local
// machine, by address or by a local name, nor an address past the bound.
// Mutation: accept http, a user name, a private address or a local name, and
// a case fails.
func TestBrowserOpenOpensOnlyAPublicSite(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"https://google.com", "https://www.google.com/search?q=crewlet",
		"https://appstoreconnect.apple.com/access/integrations/api", "https://8.8.8.8/"} {
		if _, err := catalog.OpenURL(ok); err != nil {
			t.Errorf("OpenURL(%q) refused a public site: %v", ok, err)
		}
	}
	for _, refused := range []string{"http://google.com", "https://user:pw@google.com",
		"https://localhost/", "https://127.0.0.1/", "https://10.0.0.8/", "https://192.168.1.1/",
		"https://169.254.169.254/latest", "https://[::1]/", "https://[fe80::1]/", "https://intranet/",
		"https://printer.local/", "https://db.internal/", "https://router.home.arpa/",
		"javascript:alert(1)", "https://" + strings.Repeat("a", catalog.OpenURLMaxBytes) + ".com"} {
		if _, err := catalog.OpenURL(refused); err == nil {
			t.Errorf("OpenURL(%q) accepted an address browser_open never opens", refused)
		}
	}
}
