package modulecatalog

import "time"

// SetNow gives r a test's own clock.
func (r *Reader) SetNow(now func() time.Time) { r.now = now }

// Newest and Offered are newest and offered.
var (
	Newest  = newest[Release]
	Offered = offered[Release]
)
