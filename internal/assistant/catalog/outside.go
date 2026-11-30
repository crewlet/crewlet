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
// the integration, the root and the shortcut are this build's closed set,
// which is only ever matched against the values the places route answers,
// and the path is held to [outside.CheckPath].
func outsideTools() []Tool {
	return []Tool{{
		Name: OpenOutsideTool, Kind: KindOutside, Tier: TierRead, Phrase: "open a vendor's page",
		Description: "Offer the person a page at an integration's vendor as a card they open in a new " +
			"tab. Every page at a vendor that you mention is a link: call this rather than describing " +
			"menus, tabs or clicks. Name the integration and either one of its shortcuts (place), or " +
			"one of its roots and the page's path under it, as the vendor's own address spells it " +
			"(letters, digits and . _ ~ -, at most " + fmt.Sprint(outside.MaxSegments) + " segments; " +
			"never a host, query or value). The engine fills the root from the company's settings; " +
			"never write an address yourself. Where the company holds several of what a root takes " +
			"(repositories, developer accounts, apps, zones, projects), name which one. Roots, with " +
			"shortcuts' paths as examples, not as the limit: " + rootsSaid() + ".",
		schema: object([]string{"integration"}, map[string]*schema{
			"integration": oneOf("The integration whose vendor the page is at.", outside.Kinds()...),
			"place":       oneOf("A shortcut: one of the integration's declared pages.", outside.PlaceIDs()...),
			"root": oneOf("Where the page's path starts; home is the vendor's console and takes no path.",
				outside.RootIDs()...),
			"path": text("The page's path under root, segments joined by /, as the vendor's own address "+
				"spells it (settings/variables/actions/new).", outside.MaxPathBytes),
			"which": text("Which of the company's repositories, developer accounts, apps, zones or projects, "+
				"where the root takes one.", nameBytes),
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

// rootsSaid is each integration's roots and their shortcuts' paths, as the
// tool's description lists them.
func rootsSaid() string {
	parts := make([]string, 0, len(outside.Vendors()))
	for _, v := range outside.Vendors() {
		var roots []string
		for _, r := range v.Roots {
			said := r.ID
			var tails []string
			for _, p := range v.Places {
				if p.Root == r.ID && p.Tail != "" && !strings.Contains(p.Tail, "?") {
					tails = append(tails, p.ID+"="+p.Tail)
				}
			}
			if !r.Tail {
				said += " (no path)"
			}
			if len(tails) > 0 {
				said += " [" + strings.Join(tails, ", ") + "]"
			}
			roots = append(roots, said)
		}
		parts = append(parts, v.Kind+": "+strings.Join(roots, ", "))
	}
	return strings.Join(parts, "; ")
}

// OutsideCall is the vendor, target and pick an open_outside call names, held
// to the closed set and the tail grammar before anything is read.
func OutsideCall(a Args) (outside.Vendor, outside.Target, string, error) {
	kind := a.String("integration")
	t := outside.Target{Place: a.String("place"), Root: a.String("root"),
		Path: strings.Trim(strings.TrimSpace(a.String("path")), "/")}
	v, ok := outside.VendorOf(kind)
	if !ok {
		return outside.Vendor{}, outside.Target{}, "", fmt.Errorf("%w: %q names no vendor's pages; "+
			"the integrations are %s", ErrInvalidArguments, kind, words.Or(outside.Kinds()))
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
	if !outside.AllowedFor(v.Kind, link.URL, values) {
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
