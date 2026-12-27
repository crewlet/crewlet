package setupapi

import (
	"context"
	"net/http"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/words"
)

// Places is an integration's home and shortcuts at its vendor, built for this
// company (`GET /setup/integrations/{kind}/places`).
type Places struct {
	Kind string `json:"kind"`
	// Values are the company's values each page is built from, which a
	// caller builds a page of its own from through [outside.Vendor.Resolve].
	Values outside.Values `json:"values"`
	// Places are at most [maxPlaces] of the values of each page there is one for
	// each of: Values has them all.
	Places []Place `json:"places"`
}

// maxPlaces is how many of one page's values are listed, each as a page of its own.
// A company may have hundreds of zones, and the page is the same for each.
const maxPlaces = 25

// Place is one of them: the shortcut's id ("" for the home), its root, its
// words, and the value it takes where the company holds several. NEVER ITS
// ADDRESS: Ask Crewlet's model may read this route, and an address is built
// only into a card ([outside]).
type Place struct {
	Place string   `json:"place,omitempty"`
	Root  string   `json:"root"`
	Label []string `json:"label"`
	Which string   `json:"which,omitempty"`
}

// places answers the company's outside pages of one integration, every
// value read from its config by [outside.Vendor.Values], or from a connection's own
// settings and entries on the atlas, and resolved as a form's link is, never a
// credential.
func (s *Service) places(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	fc, ok := s.companyFor(w, r, "no company configuration is active")
	if !ok {
		return
	}
	vendors := outside.Of(fc.company)
	vendor, ok := vendors.Vendor(kind)
	if !ok {
		httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeUnknownKind, map[string]string{
			"detail": "no vendor pages are named for " + kind,
			"hint":   "one of " + words.Or(vendors.Kinds()),
		})
		return
	}
	deref := func(v string) string { return setup.Deref(v, s.resolve) }
	values := vendor.Values(fc.company, deref)
	if !integration.Kind(kind).Valid() {
		held, err := s.pageValues(r.Context(), fc.company, kind)
		if err != nil {
			httpjson.UnavailableWith(w, httpjson.CodeUnavailable, authz.RetryUndecidedSeconds, httpjson.Detail{
				"reason": "what " + kind + " has could not be read just now: " + err.Error()})
			return
		}
		values = outside.Merged(values, held)
	}
	for param, have := range values {
		if len(have) == 0 {
			delete(values, param)
		}
	}
	out := Places{Kind: kind, Values: values, Places: []Place{}}
	listed := map[string]int{}
	for _, l := range vendor.Built(values) {
		if listed[l.Place]++; listed[l.Place] > maxPlaces {
			continue
		}
		out.Places = append(out.Places, Place{Place: l.Place, Root: l.Root, Label: l.Label, Which: l.Which})
	}
	httpjson.Write(w, http.StatusOK, out)
}

// pageValues is what the company holds for the pages of the connection called name.
func (s *Service) pageValues(ctx context.Context, company *config.Company, name string) (outside.Values, error) {
	c, err := connection.Of(company, name)
	if err != nil {
		return nil, err
	}
	var on connection.OnAtlas
	if s.onAtlas != nil && c.Made && c.PagesOnAtlas() {
		if on, err = s.onAtlas(ctx, c); err != nil {
			return nil, err
		}
	}
	return c.PageValues(s.resolve, on), nil
}
