package main

import (
	"fmt"
	"strings"
	"testing"
)

// A TYPE IS FOUND THROUGH THE PARENT IT IS MADE UNDER, never through a list of
// those related to something else: a subscription's create requires its group,
// so the way down to its price points passes the group, though a retention
// message's subscriptions come first by name, and never through a list Apple
// has deprecated while another answers the type. Each list keeps Apple's own
// page.
//
// Mutation: take the first list that answers the type, or drop a list's
// maximum or its deprecation, and this fails.
func TestATypeIsFoundThroughTheParentItIsMadeUnder(t *testing.T) {
	data := func(typ, more string) string {
		return fmt.Sprintf(`{"properties": {"data": {"type": "object", "properties": {"type": {"enum": [%q]}%s}}}}`, typ, more)
	}
	list := func(path, child string, limit int, deprecated bool) string {
		return fmt.Sprintf(`%q: {"get": {"operationId": "%s_list", "tags": ["T"], "deprecated": %t,
			"parameters": [{"name": "limit", "schema": {"type": "integer", "maximum": %d}}],
			"responses": {"200": {"content": {"application/json": {"schema": {"properties": {"data": {"type": "array",
			"items": {"properties": {"type": {"enum": [%q]}}}}}}}}}}}}`, path, child, deprecated, limit, child)
	}
	s, err := readSpec(strings.NewReader(`{"paths": {` + strings.Join([]string{
		list("/v1/apps/{id}/groups", "subscriptionGroups", 200, true),
		list("/v1/apps/{id}/retentionMessages", "retentionMessages", 200, false),
		list("/v1/apps/{id}/subscriptionGroups", "subscriptionGroups", 200, false),
		list("/v1/retentionMessages/{id}/subscriptions", "subscriptions", 200, false),
		list("/v1/subscriptionGroups/{id}/subscriptions", "subscriptions", 200, false),
		list("/v1/subscriptions/{id}/pricePoints", "subscriptionPricePoints", 8000, false),
		`"/v1/subscriptions": {"post": {"operationId": "subscriptions_create", "tags": ["T"], "requestBody": {"content":
			{"application/json": {"schema": ` + data("subscriptions", `, "relationships": {"required": ["group"],
			"properties": {"group": `+data("subscriptionGroups", "")+`}}`) + `}}}}}`,
	}, ",") + `}}`))
	if err != nil {
		t.Fatal(err)
	}
	owned := map[string]bool{"retentionMessages": true, "subscriptionGroups": true, "subscriptions": true,
		"subscriptionPricePoints": true}
	down, err := s.downward(owned, nil)
	if err != nil {
		t.Fatal(err)
	}
	var way []string
	for _, h := range down["subscriptionPricePoints"] {
		way = append(way, fmt.Sprintf("%s %d", h.Path, h.Limit))
	}
	want := "/v1/apps/{id}/subscriptionGroups 200, /v1/subscriptionGroups/{id}/subscriptions 200, " +
		"/v1/subscriptions/{id}/pricePoints 8000"
	if got := strings.Join(way, ", "); got != want {
		t.Errorf("a price point is found through %s, want %s", got, want)
	}
}
