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

// EVERY ID A CALL MAY GIVE IS HELD OR KNOWN: an attribute ending in Id or Ids,
// however deep it stands and in an included item too, and a filter, are listed
// unless placement holds them or they are known to name no resource. A
// relationship is held by its type, whatever it is called.
//
// Mutation: read a body's own attributes alone, leave out an included item, a
// list's items or the filters, or list a relationship, and this fails.
func TestEveryIDACallMayGiveIsHeldOrKnown(t *testing.T) {
	s, err := readSpec(strings.NewReader(`{"components": {"schemas": {"Item": {"properties": {"attributes": {"properties":
		{"itemId": {}, "place": {"properties": {"placeId": {}, "spotId": {}}}}}}}}}, "paths": {
		"/v1/things": {"post": {"operationId": "things_create", "tags": ["T"], "requestBody": {"content": {"application/json":
			{"schema": {"properties": {
				"data": {"properties": {
					"attributes": {"properties": {"name": {}, "heldId": {}, "lineIds": {"type": "array", "items": {}},
						"changes": {"type": "array", "items": {"properties": {"pointId": {}}}}}},
					"relationships": {"properties": {"ownerId": {"properties": {"data": {}}}}}}},
				"included": {"type": "array", "items": {"oneOf": [{"$ref": "#/components/schemas/Item"}]}}}}}}}},
		"get": {"operationId": "things_list", "tags": ["T"], "parameters": [{"name": "filter[otherId]"},
			{"name": "filter[heldId]"}, {"name": "filter[name]"}, {"name": "limit"}]}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.unheld(func(name string) bool { return name == "heldId" })
	if err != nil {
		t.Fatal(err)
	}
	want := "attribute itemId (things_create), attribute lineIds (things_create), attribute pointId (things_create), " +
		"attribute spotId (things_create), filter otherId (things_list)"
	if strings.Join(got, ", ") != want {
		t.Errorf("the IDs neither held nor known are %q, want %q", got, want)
	}
}

// WHAT A DELETE REMOVES COMES FROM THE DOCUMENT: a delete with a body is one
// that lists resources of a type, and a document with a write or a read shaped
// as no call is made is refused, naming the operation.
//
// Mutation: leave out a delete that takes a body, name one that takes none, or
// pass one of the shapes below, and this fails.
func TestWhatADeleteRemovesComesFromTheDocument(t *testing.T) {
	op := func(method, id, data string) string {
		body := ""
		if data != "" {
			body = `, "requestBody": {"content": {"application/json": {"schema": {"properties": {"data": ` + data + `}}}}}`
		}
		return fmt.Sprintf(`%q: {"operationId": %q, "tags": ["T"]%s}`, method, id, body)
	}
	const one, list = `{"properties": {"type": {"enum": ["things"]}}}`,
		`{"type": "array", "items": {"properties": {"type": {"enum": ["parts"]}}}}`
	read := func(ops ...string) (map[string]string, error) {
		s, err := readSpec(strings.NewReader(`{"paths": {"/v1/things": {` + strings.Join(ops, ",") + `}}}`))
		if err != nil {
			t.Fatal(err)
		}
		return s.removals()
	}
	got, err := read(op("get", "things_get", ""), op("post", "things_create", one), op("delete", "things_parts_delete", list))
	if err != nil || len(got) != 1 || got["things_parts_delete"] != "parts" {
		t.Errorf("the deletes that list what they remove are %v (%v), want things_parts_delete of parts", got, err)
	}
	if got, err := read(op("delete", "things_delete", "")); err != nil || len(got) != 0 {
		t.Errorf("a delete without a body is read as %v (%v), want none", got, err)
	}
	for name, o := range map[string]string{
		"a read with a body":               op("get", "things_odd", one),
		"a create without one":             op("post", "things_odd", ""),
		"an update without one":            op("patch", "things_odd", ""),
		"a delete of one resource":         op("delete", "things_odd", one),
		"a delete of resources of no type": op("delete", "things_odd", `{"type": "array", "items": {}}`),
	} {
		if got, err := read(o); err == nil || !strings.Contains(err.Error(), "things_odd") {
			t.Errorf("%s is read as %v (%v), want an error naming it", name, got, err)
		}
	}
}
