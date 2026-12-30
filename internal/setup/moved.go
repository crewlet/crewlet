package setup

import (
	"net/url"
	"strings"
)

// Moved is the first credential of against that this submission would send to another address
// than the one it was given for ([Requirement.SentTo]), refused at its own field, or nil. typed
// is what was submitted; was and now are what a field of the list holds before and after it,
// each `${VAR}` resolved.
//
// ENTERING THE CREDENTIAL AGAIN IS THE ANSWER, as a value or as another reference than the
// stored one, which a form shows in its box and sends back untouched: who changes an
// address can't read what is stored, so nothing here may take it there unasked. One that is not
// asked for just now is held to it as well, since a later answer asks for it again.
func Moved(against []Requirement, typed map[string]string, was, now func(field string) string) *ValueError {
	for _, r := range against {
		if r.Kind != KindSecret || !r.Present {
			continue
		}
		if again := strings.TrimSpace(typed[r.Field]); again != "" && again != strings.TrimSpace(r.Stored) {
			continue
		}
		for _, field := range r.SentTo {
			old, address := was(field), now(field)
			before, given := givenFor(against, field, old)
			if !given || old == address || before != "" && before == Origin(address) {
				continue
			}
			place := "another address"
			if before != "" {
				place = before
			}
			return &ValueError{Field: r.Field, ConfigPath: r.ConfigPath,
				Problem: "Enter the " + r.Noun() + " again: the stored one was given for " + place + "."}
		}
	}
	return nil
}

// givenFor is the origin of address, which field had when what is stored was given, "" for one
// that can't be read. given is false where it had none at all: nothing went anywhere yet.
func givenFor(against []Requirement, field, address string) (origin string, given bool) {
	if origin = Origin(address); origin != "" {
		return origin, true
	}
	for _, r := range against {
		if r.Field == field {
			return "", r.Present
		}
	}
	return "", false
}

// Origin is where an address leads: its scheme and host in small letters, with the port where
// it isn't the scheme's own. It is "" for what is no address.
func Origin(address string) string {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || u.Host == "" {
		return ""
	}
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	switch scheme {
	case "https":
		host = strings.TrimSuffix(host, ":443")
	case "http":
		host = strings.TrimSuffix(host, ":80")
	}
	return scheme + "://" + host
}
