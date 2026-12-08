package setupapi

import (
	"net/http"

	"github.com/crewlet/crewlet/internal/api/httpjson"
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
	Places []Place        `json:"places"`
}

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
// value read from its config by [outside.Vendor.Values] and resolved as a
// form's link is, never a credential.
func (s *Service) places(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	vendor, ok := outside.VendorOf(kind)
	if !ok {
		httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeUnknownKind, map[string]string{
			"detail": "this build names no vendor pages for " + kind,
			"hint":   "one of " + words.Or(outside.Kinds()),
		})
		return
	}
	fc, ok := s.companyFor(w, r, "no company configuration is active")
	if !ok {
		return
	}
	deref := func(v string) string { return setup.Deref(v, s.resolve) }
	values := vendor.Values(fc.company, deref)
	for param, have := range values {
		if len(have) == 0 {
			delete(values, param)
		}
	}
	out := Places{Kind: kind, Values: values, Places: []Place{}}
	for _, l := range vendor.Built(values) {
		out.Places = append(out.Places, Place{Place: l.Place, Root: l.Root, Label: l.Label, Which: l.Which})
	}
	httpjson.Write(w, http.StatusOK, out)
}
