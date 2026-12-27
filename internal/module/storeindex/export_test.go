package storeindex

import "time"

// SetNow gives r a test's own clock.
func (r *Reader) SetNow(now func() time.Time) { r.now = now }
