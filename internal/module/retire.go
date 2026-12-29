package module

import (
	"slices"
	"time"
)

// maxRetires is how many retirements a file says.
const maxRetires = 4

// Retirement is something of the vendor's that this version of a module calls and that the
// vendor takes away on a day, such as a version of its API. A newer version of the module
// calls something else, so whoever runs the company is told to update it.
type Retirement struct {
	// What names it in the vendor's words, such as "Google Ads API v26".
	What string

	// Day is when it goes, at the day's beginning in UTC.
	Day time.Time
}

// Retiring is what goes first of all that the module calls, and false where its file names
// nothing. One update of the module is the answer to every one of them.
func (d *Definition) Retiring() (Retirement, bool) {
	if len(d.Retires) == 0 {
		return Retirement{}, false
	}
	return slices.MinFunc(d.Retires, func(a, b Retirement) int { return a.Day.Compare(b.Day) }), true
}

func (a at) retirement() Retirement {
	var r Retirement
	a.object(keys{
		"what": func(v at) { r.What = v.phrase(maxLabel) },
		"day": func(v at) {
			day, ok := v.scalar()
			if !ok {
				return
			}
			var err error
			if r.Day, err = time.Parse(time.DateOnly, day); err != nil {
				v.fail("must be a day, written 2027-11-01")
			}
		},
	}, "what", "day")
	return r
}
