package appstoreconnect_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/appstoreconnect"
	"github.com/crewlet/crewlet/internal/growth"
)

// subscriptions answers a read of app 111's subscriptions, "" for any other:
// SUB1, whose price points are one page in the USA and one in France, SUB2, SUB3,
// whose price points P-1, P-2 and on are a page each and never end, and
// SUB1's promotional offer PO1. No subscription has a retention message, bundle
// ID B1 is app 111's, and version V2 is app 222's.
func (s *store) subscriptions(r *http.Request) string {
	if r.Method != "GET" {
		return ""
	}
	if id, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/v1/subscriptions/"), "/pricePoints"); ok {
		q := r.URL.Query()
		in, cursor := q.Get("filter[territory]"), q.Get("cursor")
		s.prices = append(s.prices, strings.TrimSpace(id+" "+in+" "+cursor))
		page := func(next string, of ...string) string {
			var data []string
			for _, p := range of {
				data = append(data, fmt.Sprintf(`{"type": "subscriptionPricePoints", "id": "P-%s"}`, p))
			}
			return fmt.Sprintf(`{"data": [%s], "links": {"next": %q}}`, strings.Join(data, ","), next)
		}
		switch {
		case in == "" && q.Get("limit") != "8000":
			return ""
		case id == "SUB3":
			n, _ := strconv.Atoi(cmp.Or(cursor, "1"))
			return page(fmt.Sprintf("https://api.example.com%s?cursor=%d", r.URL.Path, n+1), strconv.Itoa(n))
		case id != "SUB1":
			return page("", id)
		case in != "":
			return page("", strings.Split(in, ",")...)
		case cursor == "2":
			return page("", "FRA")
		}
		return page("https://api.example.com"+r.URL.Path+"?cursor=2", "USA")
	}
	return map[string]string{
		"/v1/apps/111":                    `{"data": {"type": "apps", "id": "111", "attributes": {"bundleId": "com.example.notes"}}}`,
		"/v1/apps/111/retentionMessages":  `{"data": []}`,
		"/v1/apps/111/subscriptionGroups": `{"data": [{"type": "subscriptionGroups", "id": "SG1"}]}`,
		"/v1/subscriptionGroups/SG1/subscriptions": `{"data": [{"type": "subscriptions", "id": "SUB1"},
			{"type": "subscriptions", "id": "SUB2"}]}`,
		"/v1/subscriptions/SUB1": `{"data": {"type": "subscriptions", "id": "SUB1", "relationships": {"group": {"data":
			{"type": "subscriptionGroups", "id": "SG1"}}}}}`,
		"/v1/subscriptions/SUB3": `{"data": {"type": "subscriptions", "id": "SUB3", "relationships": {"group": {"data":
			{"type": "subscriptionGroups", "id": "SG1"}}}}}`,
		"/v1/subscriptionPromotionalOffers/PO1": `{"data": {"type": "subscriptionPromotionalOffers", "id": "PO1",
			"relationships": {"subscription": {"data": {"type": "subscriptions", "id": "SUB1"}}}}}`,
		"/v1/bundleIds/B1": `{"data": {"type": "bundleIds", "id": "B1", "relationships": {"app": {"data":
			{"type": "apps", "id": "111"}}}}}`,
		"/v1/subscriptionPricePoints/P-USA/equalizations": `{"data": [{"type": "subscriptionPricePoints", "id": "P-FRA"}]}`,
		"/v1/appStoreVersions/V2": `{"data": {"type": "appStoreVersions", "id": "V2", "relationships": {"app": {"data":
			{"type": "apps", "id": "222"}}}}}`,
	}[r.URL.Path]
}

type object = map[string]any

func named(typ, id string) object { return object{"type": typ, "id": id} }

func related(to any) object { return object{"data": to} }

// prepare asks for operation with body, its path's ID where it has one.
func prepare(t *testing.T, s *store, team bool, tool, operation, id string, body object) error {
	t.Helper()
	level := "operate"
	if tool == appstoreconnect.ToolAdmin {
		level = "administer"
	}
	p, _ := product(t, s, level, team)
	return prepareWith(t, p, tool, operation, id, body)
}

// prepareWith is prepare over p, which remembers what an earlier call placed.
func prepareWith(t *testing.T, p *appstoreconnect.Product, tool, operation, id string, body object) error {
	t.Helper()
	args := object{"operation": operation, "body": body, "reason": "the next release"}
	if id != "" {
		args["path"] = object{"id": id}
	}
	_, err := p.Prepare(t.Context(), growth.Call{ID: "c1", Handle: "growth", Tool: tool, Args: args})
	return err
}

// page is the body of a custom product page of app 111, as Apple's
// documentation writes one: its version and its text are made in the same
// call, each under an ID of its own. in, where set, changes it.
func page(in func(data, version object, body object)) object {
	data := object{"type": "appCustomProductPages", "attributes": object{"name": "Winter"},
		"relationships": object{"app": related(named("apps", "111")),
			"appCustomProductPageVersions": related([]any{named("appCustomProductPageVersions", "${new-version-id}")})}}
	version := object{"type": "appCustomProductPageVersions", "id": "${new-version-id}",
		"relationships": object{"appCustomProductPage": object{},
			"appCustomProductPageLocalizations": related([]any{named("appCustomProductPageLocalizations", "${new-text-0}")})}}
	body := object{"data": data, "included": []any{version,
		object{"type": "appCustomProductPageLocalizations", "id": "${new-text-0}", "attributes": object{"locale": "en-US"}}}}
	if in != nil {
		in(data["relationships"].(object), version["relationships"].(object), body)
	}
	return body
}

// EVERY RESOURCE A BODY NAMES IS HELD TO THE AGENT'S APPS, wherever it stands
// in the body, and the refusal says where that is; a resource the call makes
// itself is in no app yet, and passes without a read.
//
// Mutation: read the resources of the body's data alone, place a resource the
// call makes, or pass one with no type, with an ID that is no text or with a
// type in another case, and this fails.
func TestEveryResourceABodyNamesIsHeldToTheAgentsApps(t *testing.T) {
	t.Parallel()
	other := named("appStoreVersions", "V2")
	const create = "appCustomProductPages_createInstance"
	for at, in := range map[string]func(data, version, body object){
		"data.relationships.appStoreVersionTemplate.data": func(data, _, _ object) {
			data["appStoreVersionTemplate"] = related(other)
		},
		"data.relationships.templates.data[1]": func(data, _, _ object) {
			data["templates"] = related([]any{named("appStoreVersions", "V1"), other})
		},
		"included[2]": func(_, _, body object) {
			body["included"] = append(body["included"].([]any), other)
		},
		"included[0].relationships.appStoreVersion.data": func(_, version, _ object) {
			version["appStoreVersion"] = related(other)
		},
		"included[0].relationships.appStoreVersions.data[1]": func(_, version, _ object) {
			version["appStoreVersions"] = related([]any{named("appStoreVersions", "V1"), other})
		},
	} {
		s := &store{state: "PREPARE_FOR_SUBMISSION"}
		err := prepare(t, s, true, appstoreconnect.ToolOperate, create, "", page(in))
		if refusal(err) != growth.RefusedForbidden || !strings.Contains(err.Error(), "`body."+at+"`") {
			t.Errorf("another app's version at %s = %v, want it refused there", at, err)
		}
	}
	s := &store{state: "PREPARE_FOR_SUBMISSION"}
	if err := prepare(t, s, false, appstoreconnect.ToolOperate, create, "", page(nil)); err != nil {
		t.Errorf("a page made with its version and its text = %v, want it taken", err)
	}
	if slices.ContainsFunc(s.kids, func(k string) bool { return strings.Contains(k, "${") }) {
		t.Errorf("the requests %v ask for a resource the call makes", s.kids)
	}
	for name, ref := range map[string]object{
		"an ID begun as a local one":   named("appStoreVersions", "${new"),
		"an ID holding a local one":    named("appStoreVersions", "x${new}"),
		"an ID that is a number":       {"type": "appStoreVersions", "id": 222.0},
		"an empty ID":                  named("appStoreVersions", ""),
		"an empty type":                named("", "V2"),
		"no type":                      {"id": "V2"},
		"a type in another case":       named("AppStoreVersions", "V2"),
		"an app's type in another one": named("Apps", "222"),
	} {
		s := &store{}
		err := prepare(t, s, true, appstoreconnect.ToolOperate, create, "", page(func(_, version, _ object) {
			version["appStoreVersion"] = related(ref)
		}))
		if refusal(err) != growth.RefusedInvalid || len(s.kids) != 0 ||
			!strings.Contains(err.Error(), "`body.included[0].relationships.appStoreVersion.data`") {
			t.Errorf("%s = %v after the requests %v, want it refused as invalid where it stands before any", name, err, s.kids)
		}
	}
}

// ONE CALL NAMES AT MOST 400 RESOURCES THAT A READ PLACES: a price schedule of
// 400 price points is taken with a read of each, its territories aside, and one
// of 401 is refused before a request is made. Resources no app owns need no
// read, and are not counted.
//
// Mutation: move the bound either way, or count every resource the call names,
// and this fails.
func TestACallNamesABoundedNumberOfResources(t *testing.T) {
	t.Parallel()
	for points, want := range map[int]growth.RefusalKind{400: "", 401: growth.RefusedInvalid} {
		s := &store{answers: map[string]string{}}
		err := prepare(t, s, false, appstoreconnect.ToolPublish, "appPriceSchedules_createInstance", "", s.schedule(points))
		reads := 0
		for _, k := range s.kids {
			if strings.Contains(k, "/appPricePoints/") {
				reads++
			}
		}
		if refusal(err) != want || (err != nil) != (want != "") || want == "" && reads != points || want != "" && len(s.kids) != 0 {
			t.Errorf("a schedule of %d price points = %v after %d requests, %d of them for a price point, want refusal %q",
				points, err, len(s.kids), reads, want)
		}
	}
	var testers []any
	for i := range 401 {
		testers = append(testers, named("betaTesters", fmt.Sprintf("T%d", i)))
	}
	s := &store{}
	err := prepare(t, s, true, appstoreconnect.ToolPublish, "betaGroups_betaTesters_createToManyRelationship", "G1",
		object{"data": testers})
	if err != nil || s.asked("betaTesters") {
		t.Errorf("a group given 401 testers = %v after the requests %v, want it taken with no read of a tester", err, s.kids)
	}
}

// schedule is the body of a price schedule of app 111's with a price at each of
// that many price points, A0, A1 and on, which s then answers as the app's.
func (s *store) schedule(points int) object {
	var prices, included []any
	for i := range points {
		id, price := fmt.Sprintf("A%d", i), fmt.Sprintf("${price-%d}", i)
		s.answers["/v3/appPricePoints/"+id] = `{"data": {"type": "appPricePoints", "id": "` + id +
			`", "relationships": {"app": {"data": {"type": "apps", "id": "111"}}}}}`
		prices = append(prices, named("appPrices", price))
		included = append(included, object{"type": "appPrices", "id": price,
			"relationships": object{"appPricePoint": related(named("appPricePoints", id))}})
	}
	return object{"data": object{"type": "appPriceSchedules", "relationships": object{
		"app": related(named("apps", "111")), "baseTerritory": related(named("territories", "USA")),
		"manualPrices": related(prices)}}, "included": included}
}

// offerPrices is the body of a change to the promotional offer PO1, a price point
// named P-<territory> in each territory.
func offerPrices(territories ...string) object {
	var prices, included []any
	for _, in := range territories {
		prices = append(prices, named("subscriptionPromotionalOfferPrices", "${"+in+"}"))
		included = append(included, object{"type": "subscriptionPromotionalOfferPrices", "id": "${" + in + "}",
			"relationships": object{"subscriptionPricePoint": related(named("subscriptionPricePoints", "P-"+in)),
				"territory": related(named("territories", in))}})
	}
	return object{"data": object{"type": "subscriptionPromotionalOffers", "id": "PO1",
		"relationships": object{"prices": related(prices)}}, "included": included}
}

// preview is the body that previews SUB1's price at point in a territory.
func preview(point any, territory string) object {
	return object{"data": object{"type": "subscriptionPriceChangePreviews",
		"attributes":    object{"proposedChanges": []any{object{"basePricePointId": point, "territoryId": territory}}},
		"relationships": object{"subscription": related(named("subscriptions", "SUB1"))}}}
}

// AN ATTRIBUTE THAT NAMES A RESOURCE IS HELD AS A RELATIONSHIP IS: a price
// point's ID, and an app's bundle ID, which is also what an app is given and
// what a relationship to one is called. One that is not text is refused.
//
// Mutation: drop an entry of attributeRefs, hold the bundle ID an app is given,
// read a relationship as an attribute, or pass over an ID that is not text, and
// this fails.
func TestAnAttributeNamingAResourceIsHeld(t *testing.T) {
	t.Parallel()
	tiers := func(point any) object {
		return object{"data": object{"type": "subscriptionPriceTierEqualizations",
			"attributes":    object{"additionalPriceTiers": []any{object{"subscriptionPricePointId": point}}},
			"relationships": object{"subscription": related(named("subscriptions", "SUB1"))}}}
	}
	changes := func(point any) object { return preview(point, "USA") }
	test := func(bundle any) object {
		return object{"data": object{"type": "gameCenterMatchmakingRuleSetTests", "relationships": object{
			"matchmakingRuleSet":  related(named("gameCenterMatchmakingRuleSets", "RS1")),
			"matchmakingRequests": related([]any{named("gameCenterMatchmakingTestRequests", "${r1}")})}},
			"included": []any{object{"type": "gameCenterMatchmakingTestRequests", "id": "${r1}",
				"attributes": object{"requestName": "one", "bundleId": bundle}}}}
	}
	queue := func(bundle any) object {
		return object{"data": object{"type": "gameCenterMatchmakingQueues",
			"attributes":    object{"referenceName": "duels", "classicMatchmakingBundleIds": []any{"com.example.notes", bundle}},
			"relationships": object{"ruleSet": related(named("gameCenterMatchmakingRuleSets", "RS1"))}}}
	}
	for _, c := range []struct {
		operation, own, other, at string
		body                      func(any) object
	}{
		{"subscriptionPriceTierEqualizations_createInstance", "P-USA", "P-SUB2",
			"data.attributes.additionalPriceTiers[0].subscriptionPricePointId", tiers},
		{"subscriptionPriceChangePreviews_createInstance", "P-USA", "P-SUB2",
			"data.attributes.proposedChanges[0].basePricePointId", changes},
		{"gameCenterMatchmakingRuleSetTests_createInstance", "com.example.notes", "com.example.other",
			"included[0].attributes.bundleId", test},
		{"gameCenterMatchmakingQueues_createInstance", "com.example.notes", "com.example.other",
			"data.attributes.classicMatchmakingBundleIds", queue},
	} {
		if err := prepare(t, &store{}, true, appstoreconnect.ToolOperate, c.operation, "", c.body(c.own)); err != nil {
			t.Errorf("%s naming the agent's own %s = %v, want it taken", c.operation, c.own, err)
		}
		err := prepare(t, &store{}, true, appstoreconnect.ToolOperate, c.operation, "", c.body(c.other))
		if refusal(err) != growth.RefusedForbidden || !strings.Contains(err.Error(), "`body."+c.at+"`") {
			t.Errorf("%s naming %s = %v, want it refused at %s", c.operation, c.other, err, c.at)
		}
		for _, unread := range []any{800.0, true, "", object{"value": c.other}, []any{[]any{c.other}}, []any{c.own, nil}} {
			s := &store{}
			err := prepare(t, s, true, appstoreconnect.ToolOperate, c.operation, "", c.body(unread))
			if refusal(err) != growth.RefusedInvalid || !strings.Contains(err.Error(), "`body."+c.at+"`") || len(s.kids) != 0 {
				t.Errorf("%s with %v for an ID = %v after the requests %v, want it refused at %s before any",
					c.operation, unread, err, s.kids, c.at)
			}
		}
		// NULL NAMES NOTHING, but not as one of a list.
		err = prepare(t, &store{}, true, appstoreconnect.ToolOperate, c.operation, "", c.body(nil))
		if listed := strings.HasSuffix(c.at, "Ids"); (refusal(err) == growth.RefusedInvalid) != listed || (err != nil) != listed {
			t.Errorf("%s with null for an ID = %v, want it refused: %t", c.operation, err, listed)
		}
	}
	if err := prepare(t, &store{}, false, appstoreconnect.ToolAdmin, "apps_updateInstance", "111", object{"data": object{
		"type": "apps", "id": "111", "attributes": object{"bundleId": "com.example.new"}}}); err != nil {
		t.Errorf("giving the agent's own app a new bundle ID = %v, want it taken", err)
	}
	if err := prepare(t, &store{}, true, appstoreconnect.ToolAdmin, "bundleIdCapabilities_createInstance", "", object{
		"data": object{"type": "bundleIdCapabilities", "attributes": object{"capabilityType": "ICLOUD"},
			"relationships": object{"bundleId": related(named("bundleIds", "B1"))}}}); err != nil {
		t.Errorf("a capability of the bundle ID its relationship names = %v, want it taken", err)
	}
}

// ONLY A LINK APPLE ANSWERS AS NULL PUTS A RESOURCE IN NO APP, and so in the
// team's: one it leaves out, or answers as anything but one resource, says
// nothing of the app, and the call is refused with no write.
//
// Mutation: take a link left out, or one that can't be read, as null, and this
// fails.
func TestOnlyANullLinkPutsAResourceInNoApp(t *testing.T) {
	t.Parallel()
	capability := object{"data": object{"type": "bundleIdCapabilities", "attributes": object{"capabilityType": "ICLOUD"},
		"relationships": object{"bundleId": related(named("bundleIds", "B9"))}}}
	ask := func(relationships string, team bool) (*store, error) {
		s := &store{answers: map[string]string{
			"/v1/bundleIds/B9": `{"data": {"type": "bundleIds", "id": "B9"` + relationships + `}}`}}
		return s, prepare(t, s, team, appstoreconnect.ToolAdmin, "bundleIdCapabilities_createInstance", "", capability)
	}
	const null = `, "relationships": {"app": {"data": null}}`
	if _, err := ask(null, true); err != nil {
		t.Errorf("a bundle ID in no app, for an agent with the team's resources = %v, want it taken", err)
	}
	if _, err := ask(null, false); refusal(err) != growth.RefusedForbidden {
		t.Errorf("a bundle ID in no app, for an agent without them = %v, want it refused as forbidden", err)
	}
	for name, relationships := range map[string]string{
		"no relationships":  "",
		"no link to an app": `, "relationships": {"profiles": {"data": null}}`,
		"a link of no data": `, "relationships": {"app": {"links": {"related": "https://api.example.com/v1/bundleIds/B9/app"}}}`,
		"an empty resource": `, "relationships": {"app": {"data": {}}}`,
		"no ID":             `, "relationships": {"app": {"data": {"type": "apps"}}}`,
		"no type":           `, "relationships": {"app": {"data": {"id": "111"}}}`,
		"an empty list":     `, "relationships": {"app": {"data": []}}`,
		"a list":            `, "relationships": {"app": {"data": [{"type": "apps", "id": "111"}]}}`,
		"a text":            `, "relationships": {"app": {"data": "111"}}`,
	} {
		s, err := ask(relationships, true)
		if refusal(err) != growth.RefusedUnavailable || !strings.Contains(err.Error(), "bundleIds B9") ||
			!strings.HasSuffix(err.Error(), "No call was made.") || len(s.writes) != 0 {
			t.Errorf("a bundle ID answered with %s = %v, want it refused, naming it and saying no call was made", name, err)
		}
	}
}

// priceOf is the body that prices a subscription at point, in the territory or
// "" for none named.
func priceOf(subscription, point, territory string) object {
	rels := object{"subscription": related(named("subscriptions", subscription)),
		"subscriptionPricePoint": related(named("subscriptionPricePoints", point))}
	if territory != "" {
		rels["territory"] = related(named("territories", territory))
	}
	return object{"data": object{"type": "subscriptionPrices", "relationships": rels}}
}

// A PRICE POINT IS LOOKED FOR BELOW ITS OWN PRODUCT: the subscription the call
// names, or the one the offer it changes is of, at Apple's own page and first
// in the territories the call names. A price that product does not have is
// refused without reading another's.
//
// Mutation: search the whole app, ask for every territory first, stop at the
// first page, or read the list again for each price, and this fails.
func TestAPricePointIsLookedForBelowItsProduct(t *testing.T) {
	t.Parallel()
	price := func(point, territory string) object { return priceOf("SUB1", point, territory) }
	const create, update = "subscriptionPrices_createInstance", "subscriptionPromotionalOffers_updateInstance"
	for name, c := range map[string]struct {
		operation, id string
		body          object
		refused       growth.RefusalKind
		reads         []string
	}{
		"a price in the territory named": {create, "", price("P-FRA", "FRA"), "", []string{"SUB1 FRA"}},
		"a price in another territory":   {create, "", price("P-FRA", "USA"), "", []string{"SUB1 USA", "SUB1", "SUB1  2"}},
		"a price past the first page":    {create, "", price("P-FRA", ""), "", []string{"SUB1", "SUB1  2"}},
		"an offer's price":               {update, "PO1", offerPrices("FRA"), "", []string{"SUB1 FRA"}},
		"an offer's prices, read once":   {update, "PO1", offerPrices("FRA", "USA"), "", []string{"SUB1 FRA,USA"}},
		"a price its product doesn't have": {create, "", price("P-SUB2", ""), growth.RefusedForbidden,
			[]string{"SUB1", "SUB1  2"}},
	} {
		s := &store{}
		err := prepare(t, s, false, appstoreconnect.ToolPublish, c.operation, c.id, c.body)
		if refusal(err) != c.refused || (err != nil) != (c.refused != "") || !slices.Equal(s.prices, c.reads) {
			t.Errorf("%s = %v after reading the price points %q, want refusal %q after %q", name, err, s.prices,
				c.refused, c.reads)
		}
	}
}

// A PRICE POINT NAMED WITHOUT ITS PRODUCT IS REFUSED BEFORE A REQUEST IS MADE,
// with the read that shows whose it is; once the agent has made that read, the
// same call is taken with no other.
//
// Mutation: look for it below every product of the agent's apps, or name no
// read to make first, and this fails.
func TestAPricePointNamedWithoutItsProductIsRefused(t *testing.T) {
	t.Parallel()
	s := &store{}
	p, _ := product(t, s, "read", false)
	read := func(operation, id string, query object) error {
		_, err := p.Run(t.Context(), growth.Call{ID: "r1", Handle: "growth", Tool: appstoreconnect.ToolRead,
			Args: object{"operation": operation, "path": object{"id": id}, "query": query}})
		return err
	}
	for operation, first := range map[string]string{
		"subscriptionPricePoints_getInstance":                            "subscriptions_pricePoints_getToManyRelated",
		"subscriptionPricePoints_equalizations_getToManyRelated":         "subscriptions_pricePoints_getToManyRelated",
		"subscriptionPricePoints_adjustedEqualizations_getToManyRelated": "subscriptions_pricePoints_getToManyRelated",
		"inAppPurchasePricePoints_equalizations_getToManyRelated":        "inAppPurchasesV2_pricePoints_getToManyRelated",
	} {
		err := read(operation, "P-USA", nil)
		if refusal(err) != growth.RefusedInvalid || !strings.Contains(err.Error(), first) || len(s.kids) != 0 {
			t.Errorf("%s = %v after the requests %v, want it refused before any, naming %s", operation, err, s.kids, first)
		}
	}
	if err := read("subscriptions_pricePoints_getToManyRelated", "SUB1", object{"filter[territory]": "USA"}); err != nil {
		t.Fatalf("reading the subscription's price points = %v", err)
	}
	before := len(s.kids)
	err := read("subscriptionPricePoints_equalizations_getToManyRelated", "P-USA", nil)
	if err != nil || len(s.kids) != before+1 {
		t.Errorf("the same read once its product's price points are read = %v after %d requests, want it taken with one",
			err, len(s.kids)-before)
	}
}

// A FILTER THAT NAMES A RESOURCE IS HELD AS A PATH IS: to the agent's apps, and
// to a resource's own ID, never the one a body gives what it makes.
//
// Mutation: hold the filters called after their type alone, or take a local ID
// in a filter, and this fails.
func TestAFilterNamingAResourceIsHeld(t *testing.T) {
	t.Parallel()
	const prices, builds = "subscriptions_pricePoints_getToManyRelated", "builds_getCollection"
	for name, c := range map[string]struct {
		operation, id string
		query         object
		want          growth.RefusalKind
	}{
		"its own price point": {prices, "SUB1", object{"filter[territory]": "USA", "filter[upfrontPricePointId]": "P-USA"}, ""},
		"another product's price point": {prices, "SUB1",
			object{"filter[territory]": "USA", "filter[upfrontPricePointId]": "P-SUB2"}, growth.RefusedForbidden},
		"a local ID": {builds, "", object{"filter[app]": "111", "filter[appStoreVersion]": "${new}"}, growth.RefusedInvalid},
	} {
		s := &store{}
		p, _ := product(t, s, "read", false)
		args := object{"operation": c.operation, "query": c.query}
		if c.id != "" {
			args["path"] = object{"id": c.id}
		}
		_, err := p.Run(t.Context(), growth.Call{ID: "r1", Handle: "growth", Tool: appstoreconnect.ToolRead, Args: args})
		if refusal(err) != c.want || (err != nil) != (c.want != "") {
			t.Errorf("a filter naming %s = %v, want refusal %q", name, err, c.want)
		}
	}
}

// THE TERRITORY AN ATTRIBUTE NAMES IS READ FIRST, as one a relationship names
// is: a previewed price is found in its territory's price points.
//
// Mutation: drop territoryId from attributeRefs, and this fails.
func TestAPreviewedPriceIsLookedForInItsTerritory(t *testing.T) {
	t.Parallel()
	s := &store{}
	err := prepare(t, s, false, appstoreconnect.ToolOperate, "subscriptionPriceChangePreviews_createInstance", "",
		preview("P-FRA", "FRA"))
	if err != nil || !slices.Equal(s.prices, []string{"SUB1 FRA"}) {
		t.Errorf("a preview in France = %v after reading the price points %q, want France's alone", err, s.prices)
	}
}

// ONLY THE PRICE POINTS A CALL NAMES ARE REMEMBERED: the same price is placed
// again with no read, and another the search passed over is read for.
//
// Mutation: remember every price point read, and this fails.
func TestOnlyThePricePointsACallNamesAreRemembered(t *testing.T) {
	t.Parallel()
	s := &store{}
	p, _ := product(t, s, "operate", false)
	list := []string{"SUB1", "SUB1  2"}
	for _, c := range []struct {
		point string
		reads []string
	}{{"P-FRA", list}, {"P-FRA", nil}, {"P-USA", list}} {
		s.prices = nil
		err := prepareWith(t, p, appstoreconnect.ToolPublish, "subscriptionPrices_createInstance", "", priceOf("SUB1", c.point, ""))
		if err != nil || !slices.Equal(s.prices, c.reads) {
			t.Errorf("a price at %s = %v after reading the price points %q, want them read as %q", c.point, err, s.prices, c.reads)
		}
	}
}

// A PRODUCT'S PRICE POINTS ARE READ TWENTY PAGES DEEP: one on the twentieth is
// found, and one past it is refused without another read.
//
// Mutation: read fewer pages, or more, and this fails.
func TestAProductsPricePointsAreReadTwentyPagesDeep(t *testing.T) {
	t.Parallel()
	for point, want := range map[string]growth.RefusalKind{"P-20": "", "P-21": growth.RefusedForbidden} {
		s := &store{}
		err := prepare(t, s, false, appstoreconnect.ToolPublish, "subscriptionPrices_createInstance", "", priceOf("SUB3", point, ""))
		if refusal(err) != want || (err != nil) != (want != "") || len(s.prices) != 20 {
			t.Errorf("price point %s = %v after %d pages, want refusal %q after 20", point, err, len(s.prices), want)
		}
	}
}

// A BODY IS AT MOST 128 KIB, with a price in each of Apple's 175 territories in
// it, and one a byte longer is refused before a request is made.
//
// Mutation: lower the bound, or raise it, and this fails.
func TestABodyHoldsAPriceInEveryTerritory(t *testing.T) {
	t.Parallel()
	territories := make([]string, 175)
	for i := range territories {
		territories[i] = fmt.Sprintf("T%03d", i)
	}
	body := func(size int) object {
		b := offerPrices(territories...)
		attributes := object{"name": ""}
		b["data"].(object)["attributes"] = attributes
		data, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		attributes["name"] = strings.Repeat("a", size-len(data))
		return b
	}
	for size, want := range map[int]growth.RefusalKind{128 << 10: "", 128<<10 + 1: growth.RefusedInvalid} {
		s := &store{}
		err := prepare(t, s, false, appstoreconnect.ToolPublish, "subscriptionPromotionalOffers_updateInstance", "PO1", body(size))
		if refusal(err) != want || (err != nil) != (want != "") || want != "" && len(s.kids) != 0 {
			t.Errorf("a body of %d bytes = %v after the requests %v, want refusal %q", size, err, s.kids, want)
		}
	}
}
