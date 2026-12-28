package engine

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/authz/orgchart"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/tools"
)

// growthToolsCompany has Meta Ads on, one seat at read and one off.
const growthToolsCompany = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
integrations:
  meta_ads:
    enabled: true
    app_id: "987654321012345"
    app_secret: ${META_ADS_APP_SECRET}
    business_id: "1234567890"
    ad_accounts: ["act_1112223333"]
    read_token: ${META_ADS_READ_TOKEN}
roles:
  - name: Growth
    handle: growth
    llm: zulu
    integrations:
      meta_ads: {enabled: true, level: read, ad_accounts: ["act_1112223333"]}
  - name: Dev
    handle: dev
    llm: zulu
`

// AN ENGINE OFFERS A GROWTH PRODUCT'S TOOLS TO THE SEATS ITS LANE GRANTS: the
// growth tools are registered only with every dependency they act through,
// the access log included, so the engine's own wiring is what is tested, and
// a seat at read is shown the read tool and not the operate one. The setup pass
// runs for the product too.
//
// Mutation: drop the access log from GrowthToolDeps, and no growth tool is
// registered.
func TestAnEngineOffersAGrowthProductsToolsToTheSeatsItsLaneGrants(t *testing.T) {
	t.Parallel()
	c, err := NewCompany(parseCompany(t, growthToolsCompany))
	if err != nil {
		t.Fatalf("NewCompany: %v", err)
	}
	e := &Engine{}
	e.epoch.current.Store(c)
	reg := tools.NewRegistry()
	if _, err := builtin.Register(reg, builtin.Deps{
		Authorize: builtin.Decide(orgchart.Of(c.Org), fleettime.New(nil, nil)), Requesters: turnRequesters{engine: e},
		Growth: GrowthToolDeps(e),
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, ok := reg.Lookup("meta_ads_read"); !ok {
		t.Fatal("the engine's growth deps registered no meta_ads_read")
	}
	growth, dev := shownTools(t, c, "growth", reg), shownTools(t, c, "dev", reg)
	if !slices.Contains(growth, "meta_ads_read") || slices.Contains(growth, "meta_ads_operate") {
		t.Errorf("the seat at read was shown %v", growth)
	}
	if slices.Contains(dev, "meta_ads_read") {
		t.Errorf("the seat that is off was shown %v", dev)
	}
	if !slices.ContainsFunc(e.setupPasses(), func(p setup.Pass) bool { return p.Kind() == integration.KindMetaAds }) {
		t.Error("no setup pass runs for Meta Ads")
	}
}
