package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/email/mailready"
)

// `crewlet email on` and `off`: the switch in the company's settings, and nothing else of them. It
// is a change like any other, by `PATCH /config`: with the right of an administrator, a recent
// proof of who asks, a revision of its own, and over the settings that it read or not at all.

// emailSwitchPath is where the switch stands in the settings.
const emailSwitchPath = "email.enabled"

// emailSwitch turns the agents' email on or off.
//
// WHAT KEEPS THE DOOR SHUT IS SHOWN FIRST AND STOPS NOTHING, on the way to on: the servers test
// themselves only once the switch is on, and open their door by themselves when the last thing is
// mended. Only what the settings refuse leaves it off.
func emailSwitch(environ config.Source, args []string, on bool, stdout, stderr io.Writer) error {
	word := map[bool]string{true: "on", false: "off"}[on]
	client, err := nodeClientFor(environ, args, "email "+word, stderr, nil)
	if err != nil {
		return err
	}
	ctx := context.Background()
	reading := *client.patiently(apiTimeout) // as long as an import of the settings has
	reading.maxAnswer = maxConfigResponseBytes
	var settings struct {
		Email struct {
			Enabled bool `json:"enabled"`
		} `json:"email"`
	}
	read, err := reading.exchange(ctx, http.MethodGet, "/config", nil, nil, &settings)
	var refused *nodeRefusal
	switch {
	case errors.As(err, &refused) && refused.Code == string(httpjson.CodeNoActiveRevision):
		return errors.New("this node has no company yet, and so no settings to change: load one first, with " +
			"`crewlet config import company.yaml`")
	case err != nil:
		return err
	}
	if on { // also where it is on already: whoever turns it on again wonders why no email comes
		var standing emailStanding
		if standing, _, err = readEmail(ctx, client); err != nil {
			return err
		}
		if standing.taking() == 0 {
			standing.renderMissing(stdout)
		}
	}
	if settings.Email.Enabled == on {
		fmt.Fprintf(stdout, "Email is %s already in the company's settings. `crewlet email status` says how it stands.\n", word)
		return nil
	}
	header := http.Header{"X-Summary": {"turn agents' email " + word}, "If-Match": {read.Get("ETag")}}
	patch, err := json.Marshal(map[string]any{"email": map[string]any{"enabled": on}})
	if err != nil {
		return err
	}
	if err = reading.send(ctx, http.MethodPatch, "/config", header, patch, nil); err != nil {
		return emailNotSwitched(err)
	}
	if on {
		fmt.Fprintln(stdout, "Email is on in the company's settings. Each mail server tests itself now, which takes a minute or "+
			"two, and opens its door once its tests say yes. Only `dns`, `reverse_name` and `out_25` have no say in that, and hold back "+
			"what your agents send. Watch it with `crewlet email status`.")
	} else {
		fmt.Fprintln(stdout, "Email is off in the company's settings. Each server stops taking and sending it as soon as it has "+
			"them. If email has to end everywhere at once, run `crewlet email stop`. What your agents wrote is kept, and leaves "+
			"once email is on again.")
	}
	fmt.Fprintf(stdout, "If you keep the settings in a file, write `enabled: %t` below `email` there too: the next "+
		"`crewlet config import` takes what the file says.\n", on)
	return nil
}

// renderMissing prints what is missing, where anything is.
func (s emailStanding) renderMissing(w io.Writer) {
	shut, held, unsure := s.missing()
	for _, part := range []struct {
		head string
		said []string
	}{
		{"No server takes email before this is mended:", shut},
		{"Nothing that your agents write leaves before these entries are right:", held},
		{"Nobody can say yet whether these entries are right, and the servers look again by themselves:", unsure},
	} {
		if len(part.said) > 0 {
			fmt.Fprintf(w, "%s\n  %s\n\n", part.head, strings.Join(part.said, "\n  "))
		}
	}
}

// missing is what is known to stand in the way whether the switch is on or off, each with what to do
// about it: what keeps every door shut, the entries that keep none shut and hold back what agents send,
// and those that nobody can judge yet. Everything else that a server tests is known only once the
// switch is on, and stands in the status.
//
// OF THE DNS A DOOR ASKS FOR THE NAME ALONE that email comes in at. With another name for the way out
// the A entries of both have one answer, and it may be about that one, which keeps no door shut.
func (s emailStanding) missing() (shut, held, unsure []string) {
	for _, off := range s.Off {
		if off.Why != "switch" {
			shut = append(shut, printed(off.Said+" "+off.Do))
		}
	}
	if none := s.noServer(); none != "" {
		shut = append(shut, none)
	}
	leads := map[string]bool{}
	for _, e := range s.Entries {
		if e.Test == mailready.TestA {
			leads[e.Name] = true
		}
	}
	for i, e := range s.Entries {
		switch {
		// The entries of one test have one answer, and a certificate authority's is advice.
		case e.Test == mailready.TestCAA || i > 0 && s.Entries[i-1].Test == e.Test:
		case e.Answer == "no" && e.Test == mailready.TestA && len(leads) == 1:
			shut = append(shut, printed(e.Said))
		case e.Answer == "no":
			held = append(held, printed(e.Said))
		case e.Answer != "yes":
			unsure = append(unsure, printed(e.Said))
		}
	}
	return shut, held, unsure
}

// emailNotSwitched says why a change of the switch was refused, each rule of the settings that
// stands in the way on a line of its own.
func emailNotSwitched(err error) error {
	var refused *nodeRefusal
	switch {
	case !errors.As(err, &refused):
		return emailUnknown(err, "the switch may be turned or not")
	case refused.Code == string(httpjson.CodeRevisionAdvanced):
		return errors.New("somebody changed the company's settings in the middle of this, so nothing was written: run it again")
	case len(refused.Problems) == 0:
		return err
	}
	lines := make([]string, len(refused.Problems))
	for i, p := range refused.Problems {
		lines[i] = printed(p.Message)
	}
	return fmt.Errorf("the company's settings refuse it, so nothing was changed. Mend this in them, and run it again:\n  %s",
		strings.Join(lines, "\n  "))
}
