package setupapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// withSuite is the fixture's company with the made-up module with products installed, and
// connected once.
func withSuite(t *testing.T) *surface {
	t.Helper()
	s := newSurface(t)
	s.seedDocument(t, strings.Replace(companyDoc, `"name": "Acme",`, `"name": "Acme",
	"modules": {"suite": {"source": "ghcr.io/acme/crewlet-suite", "version": "1.0.0", "digest": "`+suiteDigest+`"}},
	"integrations": {"suite": {"settings": {"account": "acme"}}},`, 1))
	return s
}

// A PRODUCT IS CONNECTED LIKE ANY INTEGRATION, at a connection to its module: its form is
// there before anybody made it, says both, and a save writes both.
func TestAProductIsConnectedWhereItsModuleIs(t *testing.T) {
	t.Parallel()
	s := withSuite(t)

	before := s.state(t, "suite_ads?base=suite")
	of, _ := json.Marshal(before["module"])
	if before["configured"] != false || !strings.Contains(string(of), `"name":"suite"`) || !strings.Contains(string(of), `"title":"Acme Ads"`) ||
		!strings.Contains(string(of), `"product":"suite_ads"`) || !strings.Contains(string(of), `"base":"suite"`) {
		t.Errorf("before it is made it is configured=%v, of %s", before["configured"], of)
	}
	s.connect(t, "suite_ads?base=suite", `{"values": {"connection.base": "suite", "connection.product": "suite_ads"}}`)
	if held, _ := json.Marshal(s.block(t, "suite_ads")); string(held) != `{"base":"suite","product":"suite_ads"}` {
		t.Errorf("the document holds %s", held)
	}
	after := s.state(t, "suite_ads")
	if of, _ := after["module"].(map[string]any); after["configured"] != true || of["base"] != "suite" || of["product"] != "suite_ads" {
		t.Errorf("once connected it is configured=%v, of %v", after["configured"], of)
	}
	if of, _ := s.state(t, "suite")["module"].(map[string]any); of["product"] != nil || of["base"] != nil {
		t.Errorf("its module's own connection says %v", of)
	}

	for path, want := range map[string]struct{ at, says string }{
		"suite_mail?base=suit":                {"integrations.suite_mail.base", "no connection is called suit"},
		"suite_mail?base=suite_ads":           {"integrations.suite_mail.base", "a connection to a product itself"},
		"suite_sms?base=suite":                {"integrations.suite_sms.product", "Acme Suite has no product"},
		"ads_eu?base=suite&product=suite_ads": {"integrations.ads_eu", "the same product of suite"},
		"suite_mail?product=suite_mail":       {"integrations.suite_mail.base", "the connection that the product suite_mail rests on"},
	} {
		res := s.do(t, http.MethodGet, "/setup/integrations/"+path, "", nil)
		problems, _ := decode(t, res)["problems"].([]any)
		if res.Code != http.StatusBadRequest || len(problems) != 1 || problems[0].(map[string]any)["path"] != want.at ||
			!strings.Contains(res.Body.String(), want.says) {
			t.Errorf("%s answered %d: %s", path, res.Code, res.Body)
		}
	}
}

// THE VENDOR'S OWN SERVER HAS TO GO FIRST, and whoever connects the product is told which
// one that is.
func TestAProductIsNotConnectedBesideTheServerItReplaces(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, strings.Replace(companyDoc, `"name": "Acme",`, `"name": "Acme",
	"modules": {"suite": {"source": "ghcr.io/acme/crewlet-suite", "version": "1.0.0", "digest": "`+suiteDigest+`"}},
	"mcp_servers": [{"name": "campaigns", "command": "uvx", "args": ["acme-ads-mcp==0.3"]}],
	"integrations": {"suite": {"settings": {"account": "acme"}}},`, 1))
	res := s.do(t, http.MethodPost, "/setup/integrations/suite_ads/inputs?base=suite",
		`{"values": {"connection.base": "suite", "connection.product": "suite_ads"}}`, nil)
	body := decode(t, res)
	problems, _ := body["problems"].([]any)
	if res.Code != http.StatusBadRequest || len(problems) != 1 || problems[0].(map[string]any)["path"] != "mcp_servers[0]" ||
		!strings.Contains(fmt.Sprint(body["detail"]), "the server campaigns is Acme's own Ads MCP server") || s.block(t, "suite_ads") != nil {
		t.Errorf("it answered %d: %s", res.Code, res.Body)
	}
}

// A PRODUCT NOBODY CONNECTED IS LISTED WITH WHAT IT RESTS ON, and asked for by its name alone.
// Its guide says by name what has to be set up first, and whether it is. Where its name can't
// say enough, the answer says what to do.
func TestAProductNobodyConnectedIsAskedForByItsName(t *testing.T) {
	t.Parallel()
	s := withSuite(t)
	listed, _ := decode(t, s.do(t, http.MethodGet, "/setup/integrations", "", nil))["tools"].([]any)
	var names []string
	for _, tool := range listed {
		row := tool.(map[string]any)
		if of, _ := row["module"].(map[string]any); of != nil && of["base"] == "suite" && row["configured"] == false {
			names = append(names, fmt.Sprint(row["key"]))
		}
	}
	if !slices.Equal(names, []string{"suite_ads", "suite_mail"}) {
		t.Errorf("the list has %q to connect at suite", names)
	}
	step := func() map[string]any { return s.state(t, "suite_ads")["prepare"].([]any)[0].(map[string]any) }
	if got := step(); got["needs"] != "suite" || got["needs_name"] != "Acme Suite" || got["connected"] != false {
		t.Errorf("before suite has its key it says %v", got)
	}
	s.connect(t, "suite", `{"values": {"key": "sk-1"}}`)
	if got := step(); got["connected"] != true || got["done"] != true {
		t.Errorf("once suite is set up it says %v", got)
	}

	for name, tc := range map[string]struct{ integrations, asked, says string }{
		"no connection to its module": {`{}`, "suite_ads", "Acme Ads works with a connection to Acme Suite, and there is none yet: set up suite first."},
		"two": {`{"suite": {}, "suite_eu": {"module": "suite"}}`, "suite_ads",
			`Acme Ads can be connected at each of "suite" and "suite_eu": connect it on the Products tab of the one it is for.`},
		"under another name": {`{"suite": {}, "ads": {"base": "suite", "product": "suite_ads"}}`, "suite_ads", "Acme Ads is connected already, under another name."},
		"no product of it":   {`{"suite": {}}`, "suite_sms", "There is no integration called suite_sms to set up."},
	} {
		s := newSurface(t)
		s.seedDocument(t, strings.Replace(companyDoc, `"name": "Acme",`, `"name": "Acme",
	"modules": {"suite": {"source": "ghcr.io/acme/crewlet-suite", "version": "1.0.0", "digest": "`+suiteDigest+`"}},
	"integrations": `+tc.integrations+`,`, 1))
		res := s.do(t, http.MethodGet, "/setup/integrations/"+tc.asked, "", nil)
		if said := decode(t, res); res.Code != http.StatusNotFound || said["detail"] != tc.says {
			t.Errorf("%s: it answers %d: %v", name, res.Code, said["detail"])
		}
	}
}

// WHAT PRODUCTS REST ON IS NOT DISCONNECTED UNDER THEM, forced or not, and nothing of it is
// taken away to find that out.
func TestWhatProductsRestOnStays(t *testing.T) {
	t.Parallel()
	s := withSuite(t)
	s.connect(t, "suite_ads?base=suite", `{"values": {"connection.base": "suite", "connection.product": "suite_ads"}}`)
	for _, body := range []string{"", `{"force": true}`} {
		res := s.do(t, http.MethodDelete, "/setup/integrations/suite", body, nil)
		said := decode(t, res)
		if res.Code != http.StatusConflict || !strings.Contains(fmt.Sprint(said["detail"]), "Acme Suite can't be disconnected") ||
			!strings.Contains(fmt.Sprint(said["detail"]), "Acme Ads") || !strings.Contains(fmt.Sprint(said["hint"]), "Acme Ads") ||
			strings.Contains(fmt.Sprint(said["hint"]), "suite_ads") {
			t.Errorf("a disconnect with %q answered %d: %s", body, res.Code, res.Body)
		}
		if row := s.status.states["suite"]; row.TearingDown() || s.block(t, "suite") == nil {
			t.Errorf("after one with %q the row says %+v, and the document holds %v", body, row, s.block(t, "suite"))
		}
	}
	for _, name := range []string{"suite_ads", "suite"} {
		if res := s.do(t, http.MethodDelete, "/setup/integrations/"+name, `{"force": true}`, nil); res.Code != http.StatusOK {
			t.Errorf("%s goes with %d: %s", name, res.Code, res.Body)
		}
	}
}

// THE COMPANY'S TRACKER IS NOT DISCONNECTED UNDER IT, forced or not: its work would have
// nowhere to go. One that is connected beside the tracker goes like any other.
func TestTheCompanysTrackerStays(t *testing.T) {
	t.Parallel()
	for backend, stays := range map[string]bool{"backlog": true, "worklet": false} {
		s := newSurface(t)
		s.seedDocument(t, strings.Replace(companyDoc, `"name": "Acme",`, `"name": "Acme", "tracker": {"backend": "`+backend+`"},
	"modules": {"backlog": {"source": "ghcr.io/acme/crewlet-backlog", "version": "1.0.0", "digest": "`+backlogDigest+`"}},
	"integrations": {"backlog": {"settings": {"url": "https://desk.example.com"}}},`, 1))
		res := s.do(t, http.MethodDelete, "/setup/integrations/backlog", `{"force": true}`, nil)
		if !stays {
			if res.Code != http.StatusOK {
				t.Errorf("beside %s it goes with %d: %s", backend, res.Code, res.Body)
			}
			continue
		}
		said := decode(t, res)
		if res.Code != http.StatusConflict || !strings.Contains(fmt.Sprint(said["detail"]), "is the company's work tracker") ||
			!strings.Contains(fmt.Sprint(said["hint"]), "tracker.backend") {
			t.Errorf("a disconnect answered %d: %s", res.Code, res.Body)
		}
		if row := s.status.states["backlog"]; row.TearingDown() || s.block(t, "backlog") == nil {
			t.Errorf("after it the row says %+v, and the document holds %v", row, s.block(t, "backlog"))
		}
	}
}

// THE COMPANY'S WIKI STAYS ON THE SAME TERMS: what it knows is written there.
func TestTheCompanysWikiStays(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, strings.Replace(companyDoc, `"name": "Acme",`, `"name": "Acme", "knowledge": {"backend": "shelf"},
	"modules": {"shelf": {"source": "ghcr.io/acme/crewlet-shelf", "version": "1.0.0", "digest": "`+shelfDigest+`"}},
	"integrations": {"shelf": {"settings": {"site": "acme", "key": "${SHELF_KEY}"}}},`, 1))
	res := s.do(t, http.MethodDelete, "/setup/integrations/shelf", `{"force": true}`, nil)
	said := decode(t, res)
	if res.Code != http.StatusConflict || !strings.Contains(fmt.Sprint(said["detail"]), "is the company's knowledge base") ||
		!strings.Contains(fmt.Sprint(said["hint"]), "knowledge.backend") {
		t.Errorf("a disconnect answered %d: %s", res.Code, res.Body)
	}
	if s.block(t, "shelf") == nil {
		t.Error("the document has lost its connection")
	}
}

// AND SO DOES THE CHAT IT TALKS ON. What an app could also be for the company is told with its
// setup, until the company made it that.
func TestTheCompanysChatStays(t *testing.T) {
	t.Parallel()
	for backend, stays := range map[string]bool{"lounge": true, "chatlet": false} {
		s := newSurface(t)
		s.seedDocument(t, strings.Replace(companyDoc, `"name": "Acme",`, `"name": "Acme", "chat": {"backend": "`+backend+`"},
	"modules": {"lounge": {"source": "ghcr.io/acme/crewlet-lounge", "version": "1.0.0", "digest": "`+loungeDigest+`"}},
	"integrations": {"lounge": {}},`, 1))
		of, _ := s.state(t, "lounge")["module"].(map[string]any)
		if _, told := of["can_be"]; told == stays {
			t.Errorf("on %s its setup says it can be %v", backend, of["can_be"])
		}
		res := s.do(t, http.MethodDelete, "/setup/integrations/lounge", `{"force": true}`, nil)
		if !stays {
			if res.Code != http.StatusOK {
				t.Errorf("beside %s it goes with %d: %s", backend, res.Code, res.Body)
			}
			continue
		}
		said := decode(t, res)
		if res.Code != http.StatusConflict || !strings.Contains(fmt.Sprint(said["detail"]), "is the company's chat") ||
			!strings.Contains(fmt.Sprint(said["hint"]), "chat.backend") {
			t.Errorf("a disconnect answered %d: %s", res.Code, res.Body)
		}
	}
}
