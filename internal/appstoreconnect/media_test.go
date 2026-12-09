package appstoreconnect_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/appstoreconnect"
	"github.com/crewlet/crewlet/internal/growth"
)

// readAs is the seat growth's generic read of op.
func readAs(p *appstoreconnect.Product, op string, path, query map[string]any) (appstoreconnect.Answer, error) {
	args := map[string]any{"operation": op}
	if path != nil {
		args["path"] = path
	}
	if query != nil {
		args["query"] = query
	}
	got, err := p.Run(context.Background(), growth.Call{ID: "m1", Handle: "growth", Tool: appstoreconnect.ToolRead,
		Args: args})
	if err != nil {
		return appstoreconnect.Answer{}, err
	}
	return got.(appstoreconnect.Answer), nil
}

// salesQuery asks for one day's sales report of typ under the key's vendor number.
func salesQuery(typ string) map[string]any {
	return map[string]any{"filter[frequency]": "DAILY", "filter[reportType]": typ, "filter[reportSubType]": "SUMMARY",
		"filter[vendorNumber]": "85012345", "filter[reportDate]": "2026-11-20"}
}

// A read asks for its answer's media type, which Apple otherwise refuses 406,
// and reads it as that type; a JSON:API read is cut as before. Mutation: leave
// Accept to JSON, or read CSV as JSON, and these reads fail.
func TestAReadAsksForItsAnswersMediaType(t *testing.T) {
	t.Parallel()
	p, _ := product(t, &store{}, "read", false)
	metrics, err := readAs(p, "apps_perfPowerMetrics_getToManyRelated", map[string]any{"id": "111"}, nil)
	if err != nil {
		t.Fatalf("the app's power metrics answered %v", err)
	}
	var doc struct {
		ProductData []struct {
			Platform string `json:"platform"`
		} `json:"productData"`
	}
	if err := json.Unmarshal([]byte(metrics.Document), &doc); err != nil || len(doc.ProductData) != 1 ||
		doc.ProductData[0].Platform != "IOS" {
		t.Errorf("the power metrics document is %q (%v), want Apple's metrics JSON", metrics.Document, err)
	}
	codes, err := readAs(p, "inAppPurchaseOfferCodeOneTimeUseCodes_values_getToOneRelated", map[string]any{"id": "C1"}, nil)
	if err != nil {
		t.Fatalf("the one-time codes answered %v", err)
	}
	if codes.Document != "code,expirationDate\nGIFT-AAAA,2026-12-31\n" {
		t.Errorf("the one-time codes document is %q, want Apple's CSV", codes.Document)
	}
	apps, err := readAs(p, "apps_getCollection", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"data":[{"attributes":{"bundleId":"com.example.notes","name":"Notes","sku":"NOTES1"},"id":"111","type":"apps"}]}`; apps.Document != want {
		t.Errorf("the app list is %s, want %s", apps.Document, want)
	}
}

// A team's report is unzipped and cut to the seat's apps' rows by its own app
// column, and still needs team_resources. Mutation: hand it on whole, or read an
// in-app purchase's app by its own ID, and another app's rows show.
func TestAReportIsCutToTheSeatsApps(t *testing.T) {
	t.Parallel()
	p, _, _ := productLeases(t, &store{}, "read", true, "Sales")
	for typ, want := range map[string]string{
		"SALES": "Provider\tApple Identifier\tTitle\tCountry Code\tProduct Type Identifier\tUnits\tDeveloper Proceeds\tCurrency of Proceeds\tParent Identifier\n" +
			"APPLE\t111\tNotes\tUS\t1F\t3\t0.70\tUSD\t\nAPPLE\t111\tNotes\tJP\t1F\t2\t100\tJPY\t\n" +
			"APPLE\t111\tNotes\tUS\t1F\t-1\t0.70\tUSD\t\nAPPLE\t9001\tNotes Pro\tUS\tIA1\t2\t3.50\tUSD\tNOTES1\n",
		"SUBSCRIPTION": "App Name\tApp Apple ID\tSubscription Name\tActive Standard Price Subscriptions\nNotes\t111\tNotes Pro\t40\n",
	} {
		got, err := readAs(p, "salesReports_getCollection", nil, salesQuery(typ))
		if err != nil {
			t.Errorf("the %s report answered %v", typ, err)
			continue
		}
		if got.Document != want {
			t.Errorf("the %s report is %q, want %q", typ, got.Document, want)
		}
	}
	appOnly, _, _ := productLeases(t, &store{}, "read", false, "Sales")
	if _, err := readAs(appOnly, "salesReports_getCollection", nil, salesQuery("SALES")); refusal(err) != growth.RefusedForbidden ||
		!strings.Contains(err.Error(), "team_resources") {
		t.Errorf("a report for a seat without team_resources answered %v, want it refused before Apple", err)
	}
}

// A report with no app column, or one unzipping past the bound, is refused,
// never handed on whole. Mutation: pass either through, and another app's rows
// or a gzip bomb reach the agent.
func TestAReportThatCannotBeCutIsRefused(t *testing.T) {
	t.Parallel()
	p, _, _ := productLeases(t, &store{}, "read", true, "Sales")
	got, err := readAs(p, "salesReports_getCollection", nil, salesQuery("PRE_ORDER"))
	if refusal(err) != growth.RefusedForbidden || !strings.Contains(err.Error(), "Nothing is shown") ||
		strings.Contains(err.Error(), "222") || got.Document != "" {
		t.Errorf("a report without an app column answered %q, %v; want it refused, showing nothing", got.Document, err)
	}
	got, err = readAs(p, "salesReports_getCollection", nil, salesQuery("SUBSCRIBER"))
	if refusal(err) != growth.RefusedInvalid || !strings.Contains(err.Error(), "MiB") || got.Document != "" {
		t.Errorf("a report past the unzip bound answered %d bytes, %v; want it refused", len(got.Document), err)
	}
}
