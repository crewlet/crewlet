//go:build !linux

package walled

// FootprintOf knows nothing here.
func FootprintOf(int) (Footprint, error) { return Footprint{}, nil }

// Hold holds nothing here: no other kernel this runs on counts what a process maps.
func Hold(int, int64, bool) error { return nil }
