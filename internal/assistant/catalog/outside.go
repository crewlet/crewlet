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
// builds from a root the company holds and a path, or a shortcut.
const OpenOutsideTool = "open_outside"

// PlacesRoute is where the company's values of one integration's pages are
// read, as the person, so a value only a setup reader may see is never shown
// to anybody else.
const PlacesRoute = "GET /setup/integrations/{kind}/places"

// outsideTools is the outside link tool. It names no host, value or query:
// the integration, the root and the shortcut are of a closed set, this build's
// and the company's modules', which is only ever matched against the values the
// places route answers, and the path is held to [outside.CheckPath].
//
// ITS SCHEMA LISTS THIS BUILD'S ALONE: it is in every round of a turn, and which
// modules there are is the company's own. A refusal names those ([OutsideCall]).
func outsideTools() []Tool {
	builtIn := outside.BuiltIn()
	return []Tool{{
		Name: OpenOutsideTool, Kind: KindOutside, Tier: TierRead, Phrase: "open a vendor's page",
		Description: "Offer the person a page at an integration's vendor, as a card they open in " +
			"a new tab, rather than describing how to reach it. Name one of its shortcuts " +
			"(place), or a root and the page's path under it, never an address. A wrong one is " +
			"refused with the vendor's own list.",
		schema: object([]string{"integration"}, map[string]*schema{
			"integration": knownOf("One of these, or the name of a connection to an installed module.",
				builtIn.Kinds()...),
			"place": knownOf("A shortcut: one of these, or a module's own page, which "+PlacesRoute+" lists.",
				builtIn.PlaceIDs()...),
			"root": knownOf("Where the path starts, or a module's own page; home takes none.",
				builtIn.RootIDs()...),
			"path": text("The page's path under root: settings/variables/actions/new.", outside.MaxPathBytes),
			"which": text("Which repository, account, app, zone or project, where the company "+
				"has several.", nameBytes),
		}),
		Routes: []string{PlacesRoute},
		Build: func(a map[string]any) (exec.Request, error) {
			kind, err := SetupKind(Args(a).String("integration"))
			if err != nil {
				return exec.Request{}, err
			}
			return placesRead(kind)
		},
	}}
}

// OutsideCall is the vendor of among, target and pick an open_outside call names,
// held to the closed set and the tail grammar before anything is read.
func OutsideCall(among outside.Set, a Args) (outside.Vendor, outside.Target, string, error) {
	kind := integrationKey(a.String("integration"))
	t := outside.Target{Place: a.String("place"), Root: a.String("root"),
		Path: strings.Trim(strings.TrimSpace(a.String("path")), "/")}
	v, ok := among.Vendor(kind)
	if !ok {
		return outside.Vendor{}, outside.Target{}, "", fmt.Errorf("%w: %q names no vendor's pages; "+
			"the integrations are %s", ErrInvalidArguments, kind, words.Or(among.Kinds()))
	}
	switch {
	case t.Place != "" && (t.Root != "" || t.Path != ""):
		return outside.Vendor{}, outside.Target{}, "", fmt.Errorf("%w: name a place, or a root and a path, "+
			"not both", ErrInvalidArguments)
	case t.Place != "":
		p, ok := v.Place(t.Place)
		if !ok {
			return outside.Vendor{}, outside.Target{}, "", fmt.Errorf("%w: %s has no shortcut %q; its "+
				"shortcuts are %s, and its roots %s take a path", ErrInvalidArguments, kind, t.Place,
				words.Or(v.PlaceIDs()), words.Or(v.RootIDs()))
		}
		t.Root = p.Root
	default:
		if t.Root == "" {
			t.Root = v.Home().ID
		}
		r, ok := v.Root(t.Root)
		if !ok {
			return outside.Vendor{}, outside.Target{}, "", fmt.Errorf("%w: %s has no root %q; its roots "+
				"are %s", ErrInvalidArguments, kind, t.Root, words.Or(v.RootIDs()))
		}
		if t.Path != "" && !r.Tail {
			return outside.Vendor{}, outside.Target{}, "", fmt.Errorf("%w: %s's %s takes no path; name one "+
				"of the roots %s", ErrInvalidArguments, kind, t.Root, words.Or(tailRoots(v)))
		}
		if err := outside.CheckPath(t.Path); err != nil {
			return outside.Vendor{}, outside.Target{}, "", fmt.Errorf("%w: %w", ErrInvalidArguments, err)
		}
	}
	return v, t, strings.TrimSpace(a.String("which")), nil
}

// tailRoots are v's roots a path may follow.
func tailRoots(v outside.Vendor) []string {
	var out []string
	for _, r := range v.Roots {
		if r.Tail {
			out = append(out, r.ID)
		}
	}
	return out
}

// TakesValues reports whether t's root takes a value the company may set, so
// the places route is read for it even where the vendor has a default (a site).
func TakesValues(v outside.Vendor, t outside.Target) bool {
	r, _ := v.Root(t.Root)
	return len(outside.ParamsOf(r)) > 0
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

// AtlasParam is the parameter of t's root read from an atlas entry rather
// than the config, "" for none.
func AtlasParam(v outside.Vendor, t outside.Target) string {
	r, _ := v.Root(t.Root)
	for _, param := range outside.ParamsOf(r) {
		if v.Params[param].Atlas != "" {
			return param
		}
	}
	return ""
}

// ErrPick is a pick the model can correct: not one of the company's values,
// or none where the company holds several.
var ErrPick = errors.New("catalog: name one of the company's values")

// BuildOutside is the page t names built from values, or the vendor's home,
// with why in fallback, where the company holds nothing its root takes. A
// pick that is not one of the company's values, or a path the vendor refuses,
// is the model's to correct.
func BuildOutside(v outside.Vendor, t outside.Target, values outside.Values, which string) (
	link outside.Link, fallback string, err error) {

	t.Which = which
	link, err = v.Resolve(t, values)
	r, _ := v.Root(t.Root)
	held := r.Which == "" || len(values[r.Which]) > 0
	switch {
	case err == nil:
	case errors.Is(err, outside.ErrPath) || errors.Is(err, outside.ErrUnknown):
		return outside.Link{}, "", err
	case held && (errors.Is(err, outside.ErrNotOne) || errors.Is(err, outside.ErrAmbiguous)):
		return outside.Link{}, "", fmt.Errorf("%w: %w", ErrPick, err)
	default:
		home, homeErr := v.Resolve(outside.Target{Root: v.Home().ID}, outside.Merged(v.Values(nil, nil), values))
		if homeErr != nil {
			return outside.Link{}, "", homeErr
		}
		link, fallback = home, "the company's settings hold nothing that page takes"
	}
	if !v.Allows(link.URL, values) {
		return outside.Link{}, "", fmt.Errorf("%w: %s is not at %s's hosts", outside.ErrRefused,
			link.Host, v.Kind)
	}
	return link, fallback, nil
}

// FellBack reports whether link stands in for the page t named.
func FellBack(t outside.Target, link outside.Link) bool {
	return link.Root != t.Root || (t.Place != "" && link.Place != t.Place)
}

// OutsideCard is the card for link.
func OutsideCard(link outside.Link) wire.Card {
	return wire.Card{Type: wire.CardOpenOutside, OpenOutside: &wire.OpenOutsideCard{
		Integration: link.Kind, Place: link.Place, Root: link.Root, Path: link.Path, Declared: link.Declared,
		Label: slices.Clone(link.Label), URL: link.URL, Host: link.Host}}
}

// OutsideSaid is link as the model reads it: its words, its host and the path
// it named, never the address the company's values filled.
func OutsideSaid(link outside.Link) string {
	return strings.Join(link.Label, " › ") + " (" + link.Host + ")"
}
