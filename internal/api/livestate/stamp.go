package livestate

import (
	"strings"
	"time"
)

// stamp is a timestamp that can still be ORDERED when it did not parse: what
// the display sorts and the spend window read. No guard compares two events'
// stamps (the package doc's ORDERING). The input is whatever the wire carried,
// so an unparseable stamp degrades to lexicographic ordering rather than an
// error: worse ordering for one bad row, never a broken sort for the rest.
type stamp struct {
	t     time.Time
	raw   string
	valid bool
}

// newStamp parses an ISO-8601 timestamp, keeping the raw text either way.
//
// The raw text matters beyond the fallback: what goes back out on the wire as
// updated_at must be the encoding it arrived in, while every comparison here
// wants the instant. Holding both is what stops a re-serialization from
// changing a value the dashboard already has.
func newStamp(raw string) stamp {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return stamp{t: t.UTC(), raw: raw, valid: true}
		}
	}
	return stamp{raw: raw}
}

// compare orders two stamps: by instant when both parsed, lexicographically
// when either did not.
func (s stamp) compare(o stamp) int {
	if s.valid && o.valid {
		return s.t.Compare(o.t)
	}
	return strings.Compare(s.raw, o.raw)
}

// chronological orders two stamps for a SORT: every undateable stamp before
// every dated one, undateable ones by their text, dated ones by instant.
//
// A separate order from [stamp.compare], which reads one pair at a time and
// may mix the two rules within one comparison. A sort needs a
// consistent order across every pair it looks at, and "by instant when both
// parse, by text otherwise" is not one: a dated stamp can sort before an
// undateable one by text, and after another dated stamp that sorts after the
// undateable one by instant. Undateable stamps go FIRST because a count cap
// trims from the front, and a record that cannot be aged out on time is the
// one that cap is there to bound.
func (s stamp) chronological(o stamp) int {
	switch {
	case s.valid && o.valid:
		return s.t.Compare(o.t)
	case s.valid:
		return 1
	case o.valid:
		return -1
	}
	return strings.Compare(s.raw, o.raw)
}
