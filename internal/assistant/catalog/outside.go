package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/words"
)

// OpenOutsideTool offers a page at an integration's vendor, which the engine
// builds from a closed set of places and the company's own values.
const OpenOutsideTool = "open_outside"

// PlacesRoute is where the company's values of one integration's places are
// read, as the person, so a value only a setup reader may see is never shown
// to anybody else.
const PlacesRoute = "GET /setup/integrations/{kind}/places"

// outsideTools is the outside link tool. It names no address: the integration
// and the place are this build's closed set, and which is only ever matched
// against the values the places route answers.
func outsideTools() []Tool {
	return []Tool{{
		Name: OpenOutsideTool, Kind: KindOutside, Tier: TierRead, Phrase: "open a vendor's page",
		Description: "Offer the person a page at an integration's vendor as a card they open in a " +
			"new tab: its console, or a place in it. The engine builds the address from the " +
			"company's own settings; never write one yourself. Name the integration and one of its " +
			"places (" + placesSaid() + "). Where the company has several of what the place takes " +
			"(developer accounts, apps, zones, Expo projects), name which one.",
		schema: object([]string{"integration", "place"}, map[string]*schema{
			"integration": oneOf("The integration whose vendor the page is at.", outside.Kinds()...),
			"place":       oneOf("One of the integration's places; home is its console.", outside.PlaceIDs()...),
			"which": text("Which of the company's developer accounts, apps, zones or Expo projects, "+
				"where the place takes one.", nameBytes),
		}),
		Routes: []string{PlacesRoute},
		Build: func(a map[string]any) (exec.Request, error) {
			v, _, _, err := OutsideCall(Args(a))
			if err != nil {
				return exec.Request{}, err
			}
			return get(PlacesRoute, map[string]string{"kind": v.Kind}, nil)
		},
	}}
}

// placesSaid is each integration's places, as the tool's description lists them.
func placesSaid() string {
	parts := make([]string, 0, len(outside.Vendors()))
	for _, v := range outside.Vendors() {
		parts = append(parts, v.Kind+": "+strings.Join(v.IDs(), ", "))
	}
	return strings.Join(parts, "; ")
}

// OutsideCall is the vendor, place and pick an open_outside call names, held
// to the closed set before anything is read.
func OutsideCall(a Args) (outside.Vendor, outside.Place, string, error) {
	kind, id := a.String("integration"), a.String("place")
	v, ok := outside.VendorOf(kind)
	if !ok {
		return outside.Vendor{}, outside.Place{}, "", fmt.Errorf("%w: %q names no vendor's pages; "+
			"the integrations are %s", ErrInvalidArguments, kind, words.Or(outside.Kinds()))
	}
	p, ok := v.Place(id)
	if !ok {
		return outside.Vendor{}, outside.Place{}, "", fmt.Errorf("%w: %s has no place %q; its places "+
			"are %s", ErrInvalidArguments, kind, id, words.Or(v.IDs()))
	}
	return v, p, strings.TrimSpace(a.String("which")), nil
}

// NeedsValues reports whether p takes a value of the company's that only the
// places route answers, rather than the vendor's defaults alone.
func NeedsValues(v outside.Vendor, p outside.Place) bool {
	defaults := v.Values(nil, nil)
	for _, param := range outside.ParamsOf(p) {
		if len(defaults[param]) == 0 {
			return true
		}
	}
	return false
}

// PlacesValues are the company's values the places route answered.
func PlacesValues(body []byte) (outside.Values, error) {
	var answer struct {
		Values outside.Values `json:"values"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, fmt.Errorf("catalog: the places answer: %w", err)
	}
	if answer.Values == nil {
		answer.Values = outside.Values{}
	}
	return answer.Values, nil
}

// AtlasParam is the parameter of p read from an atlas entry rather than the
// config, "" for none.
func AtlasParam(v outside.Vendor, p outside.Place) string {
	for _, param := range outside.ParamsOf(p) {
		if v.Params[param].Atlas != "" {
			return param
		}
	}
	return ""
}

// ErrPick is a pick the model can correct: not one of the company's values,
// or none where the company holds several.
var ErrPick = errors.New("catalog: name one of the company's values")

// BuildOutside is place p of v built from values, or the vendor's home where
// the company holds nothing p takes, with why in fallback. A pick that is not
// the company's is the model's to correct ([ErrPick]), naming the values it
// may pick from.
func BuildOutside(v outside.Vendor, p outside.Place, values outside.Values, which string) (
	link outside.Link, fallback string, err error) {

	link, err = v.Build(p.ID, values, which)
	held := p.Which == "" || len(values[p.Which]) > 0
	switch {
	case err == nil:
	case held && (errors.Is(err, outside.ErrNotOne) || errors.Is(err, outside.ErrAmbiguous)):
		return outside.Link{}, "", fmt.Errorf("%w: %w", ErrPick, err)
	default:
		home, homeErr := v.Build(v.Home().ID, merged(v.Values(nil, nil), values), "")
		if homeErr != nil {
			return outside.Link{}, "", homeErr
		}
		link, fallback = home, "the company's settings hold nothing that place takes"
	}
	if !outside.Allowed(v.Kind, link.URL) {
		return outside.Link{}, "", fmt.Errorf("%w: %s is not at %s's hosts", outside.ErrRefused,
			link.Host, v.Kind)
	}
	return link, fallback, nil
}

// merged is defaults with the company's own values over them.
func merged(defaults, values outside.Values) outside.Values {
	out := outside.Values{}
	for k, v := range defaults {
		out[k] = v
	}
	for k, v := range values {
		if len(v) > 0 {
			out[k] = slices.Clone(v)
		}
	}
	return out
}

// OutsideCard is the card for link.
func OutsideCard(link outside.Link) wire.Card {
	return wire.Card{Type: wire.CardOpenOutside, OpenOutside: &wire.OpenOutsideCard{
		Integration: link.Kind, Place: link.Place, Label: slices.Clone(link.Label), URL: link.URL,
		Host: link.Host}}
}

// OutsideSaid is link as the model reads it: its words and its host, never
// its address.
func OutsideSaid(link outside.Link) string {
	return strings.Join(link.Label, " › ") + " (" + link.Host + ")"
}
