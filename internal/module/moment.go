package module

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// Vendors write a moment in a dozen ways, and each is told from the others by
// its form, so no definition has to say which one its vendor chose.

// billion is where a number stops being a length of time and starts being a
// moment: in seconds since 1970 it is a day of 2001, and as a length thirty
// years, which no wait and no credential's life comes to.
const billion = 1e9

// layouts are the written forms: RFC 3339, the same without its zone, which is
// then UTC, the date a header is written with, and a date alone, which begins
// at midnight.
var layouts = []string{
	time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05 -0700",
	"2006-01-02 15:04:05 UTC", time.DateTime, "Mon, 02 Jan 2006 15:04:05 GMT", time.DateOnly,
}

// Moment is the moment s says, and false for a text that says none: a written
// date and time, or a number since 1970 in seconds or any thousandth of them.
func Moment(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if n, isNumber := number(s); isNumber {
		if n < billion {
			return time.Time{}, false
		}
		for n >= billion*100 {
			n /= 1000
		}
		whole, part := math.Modf(n)
		return time.Unix(int64(whole), int64(part*1e9)).UTC(), true
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// Ends is the moment something ends, as s says it: a [Moment], or how many
// seconds from now.
func Ends(s string, now time.Time) (time.Time, bool) {
	if n, isNumber := number(strings.TrimSpace(s)); isNumber && n > 0 && n < billion {
		return now.Add(time.Duration(n * float64(time.Second))), true
	}
	return Moment(s)
}

func number(s string) (float64, bool) {
	n, err := strconv.ParseFloat(s, 64)
	return n, err == nil && !math.IsInf(n, 0) && !math.IsNaN(n)
}
