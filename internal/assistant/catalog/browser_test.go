package catalog_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/wire"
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
	if req.Method != wire.BrowserMethod || req.Path != wire.BrowserActionPath+"browser.act" ||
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

// BROWSER_OPEN OPENS ONLY A SITE BY ITS PUBLIC NAME (ADR-0187): https, no
// credentials, within the bound, and a host as a browser maps it that is never
// a number in any form a browser reads as one, one label, a trailing dot, or a
// local or reserved name, written in any width or with any dot. Mutation:
// accept http, a user name, an IP literal, a last label of digits, an unmapped
// host or a local name, and a case fails.
func TestBrowserOpenOpensOnlyAPublicSite(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"https://google.com":                                        "https://google.com",
		"https://www.google.com/search?q=crewlet":                   "https://www.google.com/search?q=crewlet",
		"https://appstoreconnect.apple.com/access/integrations/api": "https://appstoreconnect.apple.com/access/integrations/api",
		"https://Example.COM:8443/a":                                "https://example.com:8443/a",
		"https://ｅｘａｍｐｌｅ.com/":                                      "https://example.com/",
	} {
		u, err := catalog.OpenURL(raw)
		if err != nil {
			t.Errorf("OpenURL(%q) refused a public site: %v", raw, err)
		} else if u.String() != want {
			t.Errorf("OpenURL(%q) = %s, want the host a browser maps it to, %s", raw, u, want)
		}
	}
	for _, host := range []string{"localhost", "127.0.0.1", "8.8.8.8", "10.0.0.8", "192.168.1.1",
		"169.254.169.254", "[::1]", "[fe80::1]", "[::ffff:127.0.0.1]", "intranet", "printer.local",
		"db.internal", "x.internal", "router.home.arpa", "127.1", "0x7f.0.0.1", "0177.0.0.1", "10.1",
		"192.168.1", "１２７.０.０.１", "127.0.0。1", "127.0.0%E3%80%821", "foo.ｌｏｃａｌｈｏｓｔ",
		"printer.ｌｏｃａｌ", "printer.local..", "google.com.", "site.test", "x.invalid", "nas.lan",
		"router.home", "files.corp", "box.private", "a.0x10"} {
		if u, err := catalog.OpenURL("https://" + host + "/"); err == nil {
			t.Errorf("OpenURL accepted https://%s/ (as %s), which a browser reads as no public site", host, u)
		}
	}
	// A HOST UTS-46 CANNOT MAP is no name a browser opens: refused as such,
	// never passed on as the raw label.
	for _, host := range []string{"xn--zz.com", "exa_mple.com"} {
		if _, err := catalog.OpenURL("https://" + host + "/"); err == nil ||
			!strings.Contains(err.Error(), "not a site's name") {
			t.Errorf("OpenURL(https://%s/) = %v, want refused as not a site's name", host, err)
		}
	}
	for _, refused := range []string{"http://google.com", "https://user:pw@google.com",
		"javascript:alert(1)", "https://" + strings.Repeat("a", catalog.OpenURLMaxBytes) + ".com"} {
		if _, err := catalog.OpenURL(refused); err == nil {
			t.Errorf("OpenURL(%q) accepted an address browser_open never opens", refused)
		}
	}
}

// TWO ADDRESSES OF ONE SITE COMPARE AS ONE HOST, whatever port, case, trailing
// dots or width they are written in, so the engine's own host is never opened
// under another spelling. Mutation: compare the raw host, and this fails.
func TestAHostKeyIsTheHostABrowserReads(t *testing.T) {
	t.Parallel()
	for _, hostport := range []string{"crewlet.example.com", "crewlet.example.com:443",
		"crewlet.example.com.", "crewlet.example.com..", "CREWLET.Example.com",
		"ｃｒｅｗｌｅｔ.example.com", "crewlet.example.com.:8443"} {
		if got := catalog.HostKey(hostport); got != "crewlet.example.com" {
			t.Errorf("HostKey(%q) = %q, want crewlet.example.com", hostport, got)
		}
	}
	if got := catalog.HostKey("[::1]:8080"); got != "::1" {
		t.Errorf("HostKey of an IPv6 literal = %q, want ::1", got)
	}
}

// A SITE IS NAMED ONLY BY THE PERSON'S OWN WORDS FOR IT (ADR-0187): a name they
// wrote, alone, in an address or in an email, names every host of its
// registrable domain, however it is written, and nothing else: never a longer
// name that only starts with it, a name it is a prefix of, a site on a shared
// suffix or a top-level domain nobody lists, a path's segment, or a file's
// name, which names its site only with a scheme, a path, a port or an @.
// Mutation: match a substring, compare whole hosts, ignore the public suffix
// list, or drop the path, file or listed-domain rule, and this fails.
func TestASiteIsNamedOnlyByThePersonsOwnWordsForIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		host  string
		said  string
		named bool
	}{
		{"example.com", "open example.com for me", true},
		{"app.example.com", "check https://www.example.com/orders please", true},
		{"example.com", "mail ada@Example.COM about it", true},
		{"xn--bcher-kva.de", "open bücher.de", true},
		{"example.com.other.net", "open example.com", false},
		{"other-example.com", "open example.com", false},
		{"example.com", "open myexample.com", false},
		{"other.github.io", "open mine.github.io", false},
		{"example.org", "open google.com", false},
		{"example.org", "", false},
		{"e.g", "open a shop, e.g. the one I use", false},
		{"readme.md", "please update README.md", false},
		{"report.zip", "attach report.zip to the task", false},
		{"install.sh", "what does install.sh do?", false},
		{"install.sh", "install.sh: it fails", false},
		{"install.sh", "run ./scripts/install.sh for me", false},
		{"install.sh", `run C:\tools\install.sh`, false},
		{"safari.app", "quit /Applications/Safari.app first", false},
		{"safari.app", "open safari.app", true},
		{"install.sh", "open https://install.sh for me", true},
		{"install.sh", "open install.sh/docs", true},
		{"install.sh", "open install.sh:8443", true},
		{"docs.rs", "mail ada@docs.rs", true},
		{"example.ai", "open example.ai", true},
		{"shop.example.co.uk", "open example.co.uk", true},
	} {
		if got := catalog.NamedSite(c.host, []string{"an earlier question", c.said}); got != c.named {
			t.Errorf("NamedSite(%q, %q) = %v, want %v", c.host, c.said, got, c.named)
		}
	}
}

// A SHARED TOOL SET IS NEVER WRITTEN THROUGH: every turn is handed the same
// built set, and a resumed turn appends browser_open and browser_use_tab to
// it, so an append must copy rather than write into the set the next turn
// reads. Mutation: hand out a set with room past its end, and two turns'
// tools overwrite each other.
func TestAnAppendToASharedBrowserToolSetLeavesItAlone(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func() []catalog.Tool{
		"plain": catalog.BrowserTools, "tabbed": catalog.TabBrowserTools,
	} {
		first := append(set(), catalog.OpenTool())
		second := append(set(), catalog.UseTabTool())
		if got := first[len(first)-1].Name; got != catalog.BrowserOpenTool {
			t.Errorf("the %s set's first append ends with %s after a second append, want %s",
				name, got, catalog.BrowserOpenTool)
		}
		if got := second[len(second)-1].Name; got != catalog.BrowserUseTabTool {
			t.Errorf("the %s set's second append ends with %s, want %s", name, got, catalog.BrowserUseTabTool)
		}
	}
}
