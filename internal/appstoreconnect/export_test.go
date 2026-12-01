package appstoreconnect

import "time"

// SetApplyBound cuts p's acts under their lease at d, so a test meets the
// bound without waiting out growth.ApplyBound.
func SetApplyBound(p *Product, d time.Duration) { p.applyBound = d }

// ReadShape is read id's request shape from Apple's document: whether it pages
// with limit, its answer's media type ("" for JSON) and its required parameters.
func ReadShape(id string) (limit bool, accept string, required []string) {
	s := readShapes()[id]
	return s.limit, s.accept, s.required
}
