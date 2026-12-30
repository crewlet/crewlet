package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT THE WHOLE FLEET HAS ONE VALUE OF: `crewlet fleet settings` and `crewlet fleet set` where neither names a node. No
// file changes and no node restarts for one, so there is nothing to hurry, to force or to have kept: the running streams
// are brought to it, and -wait follows that. Both are clients of /fleet/settings (internal/api/fleetsettings.go).

// fleetWidePath is the route, for what it says of these settings alone.
const fleetWidePath = "/fleet/settings?class=" + string(config.SettingFleet)

// fleetWideView is its answer: a shape of this command's own, for [brokerView]'s reason.
type fleetWideView struct {
	Settings []fleetWideSetting `json:"settings"`
	// Fleet is nil where the store that keeps them can't be read, for which FleetError is why.
	Fleet *struct {
		By string    `json:"by"`
		At time.Time `json:"at"`
	} `json:"fleet"`
	FleetError string      `json:"fleet_error"`
	Files      *fleetFiles `json:"files"`
}

type fleetWideSetting struct {
	Path  string `json:"path"`
	Fleet struct {
		Value     json.RawMessage `json:"value"`
		Looked    bool            `json:"looked"`
		Is        json.RawMessage `json:"is"`
		Streams   int             `json:"streams"`
		Done      int             `json:"done"`
		Met       bool            `json:"met"`
		Since     time.Time       `json:"since"`
		Waits     string          `json:"waits"`
		HoldsMore bool            `json:"holds_more"`
	} `json:"fleet"`
}

// given is value, a setting's or what one has, "" for a null or none.
func given(value json.RawMessage) string {
	if text := settingText(value); text != "null" {
		return text
	}
	return ""
}

// set is every one that somebody gave a value, with that.
func (v fleetWideView) set() map[string]string {
	set := map[string]string{}
	for _, s := range v.Settings {
		if value := given(s.Fleet.Value); value != "" {
			set[s.Path] = value
		}
	}
	return set
}

// is what the streams have of it.
func (s fleetWideSetting) is() string {
	at := s.Fleet
	is, to := sizeSaid(s.Path, given(at.Is)), sizeSaid(s.Path, given(at.Value))
	switch {
	case at.Looked && config.OfFiles(s.Path):
		return cmp.Or(is, "not set")
	case at.Looked && at.Streams == 0:
		return "no stream has it"
	case is == "":
		return "not known yet"
	case at.Done == at.Streams:
		return is
	case to == "":
		return fmt.Sprintf("%s in %d of %d streams, more in the others", is, at.Done, at.Streams)
	}
	return fmt.Sprintf("%s, and %s in %d of %d streams", is, to, at.Done, at.Streams)
}

// on is how far the streams are with having want of it, a sentence without its full stop.
func (s fleetWideSetting) on(want string) string {
	says := fmt.Sprintf("%s: %d of %d streams have %s", s.Path, s.Fleet.Done, s.Fleet.Streams, sizeSaid(s.Path, want))
	if s.Fleet.Streams == 1 {
		says = fmt.Sprintf("%s isn't %s yet", s.Path, sizeSaid(s.Path, want))
	}
	if s.Fleet.Waits != "" {
		says += ". It waits: " + s.Fleet.Waits
	}
	return says
}

// fleetWideNow is what the fleet has now, by the node that client reaches.
func fleetWideNow(ctx context.Context, client *nodeClient) (fleetWideView, json.RawMessage, error) {
	var raw json.RawMessage
	var view fleetWideView
	if err := client.get(ctx, fleetWidePath, &raw); err != nil {
		return view, raw, err
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		return view, raw, fmt.Errorf("the fleet's settings are not in the shape this build reads: %w", err)
	}
	return view, raw, nil
}

// fleetWideSettings prints them.
func fleetWideSettings(client *nodeClient, asJSON bool, w io.Writer) error {
	view, raw, err := fleetWideNow(context.Background(), client)
	switch {
	case err != nil:
		return err
	case asJSON:
		return printAnswer(w, raw)
	case view.Fleet == nil:
		return errors.New(cmp.Or(view.FleetError, "the node doesn't say what the whole fleet has set"))
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SETTING\tIS TO BE\tIS")
	for _, s := range view.Settings {
		// NOTHING OF A BUCKET THAT NOBODY SPEAKS OF: each of its settings would say what store.objects.backend does.
		if strings.HasPrefix(s.Path, "store.objects.s3.") && given(s.Fleet.Value) == "" && given(s.Fleet.Is) == "" {
			continue
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", s.Path, cmp.Or(sizeSaid(s.Path, given(s.Fleet.Value)), "not set"), s.is())
	}
	if err = tw.Flush(); err != nil {
		return err
	}
	for _, s := range view.Settings {
		if s.Fleet.Waits != "" && !config.OfFiles(s.Path) {
			fmt.Fprintf(w, "\n%s waits: %s.\n", s.Path, s.Fleet.Waits)
		}
	}
	if files := view.Files.said(); files != "" {
		fmt.Fprint(w, "\n", files)
	}
	if view.Fleet.By != "" {
		fmt.Fprintf(w, "\n%s changed these last, at %s.\n", view.Fleet.By, view.Fleet.At.Local().Format(time.DateTime))
	}
	_, err = fmt.Fprintln(w, "\nThe whole fleet has one value of each, and takes another without a restart: "+
		"crewlet fleet set <setting>=<value>\nWhat a node has of its own: crewlet fleet settings <node-id>")
	return err
}

// setFleetWide has the whole fleet have what settings give.
func setFleetWide(client *nodeClient, settings []string, check, wait bool, stdout, stderr io.Writer) error {
	patch, err := patchOf(settings)
	if err != nil {
		return err
	}
	says, err := changeSettings(client, "", patch, map[string]bool{authz.DryRunQuery: check})
	if err != nil {
		var lost noAnswer
		if !check && errors.As(err, &lost) {
			fmt.Fprintln(stderr, "No answer came, so whether the fleet's settings were changed is unknown: `crewlet fleet "+
				"settings` says.")
		}
		return err
	}
	if !says.Changed {
		_, err = fmt.Fprintln(stdout, "The fleet has that set already, so nothing changes.")
	} else {
		err = renderSettingsChange(stdout, says, "not set")
	}
	switch {
	case err != nil:
		return err
	case wait && !check:
		return followFleetWide(context.Background(), client, says, followEvery, stdout)
	case !says.Changed:
		return nil
	case check:
		_, err = fmt.Fprintln(stdout, "The whole fleet would have that, and come to it without a restart.")
	default:
		_, err = fmt.Fprintln(stdout, "The fleet comes to that without a restart: crewlet fleet settings says how far it is.")
	}
	return err
}

// followFleetWide says how far the fleet is with what says moves, a line each time that is something else, until it has all
// of it. Where nothing moved it is with all that was set before, which may be on its way still.
//
// IT GIVES UP WHERE THE FLEET'S OWN ALARM GOES OFF, once nothing has come nearer for [statelog.FleetSettingAlarmAfter], by what
// the fleet says of that: a large copy that takes hours comes nearer all the while, and no stream has it any sooner. The
// fleet doesn't: what it waits for may come tomorrow. AND AT ONCE where all that is left waits for a stream to hold less, which
// needs nobody and may take days.
func followFleetWide(ctx context.Context, client *nodeClient, says settingsChangedView, every time.Duration, stdout io.Writer) error {
	wants := map[string]string{}
	for _, move := range says.Moves {
		wants[move.Path] = given(move.After)
	}
	said, since, nearer := map[string]string{}, map[string]time.Time{}, time.Now()
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		now, _, err := fleetWideNow(ctx, client)
		if err != nil && !comesBack(err) {
			return err
		}
		heard := err == nil && now.Fleet != nil
		if heard && len(wants) == 0 {
			wants = now.set()
		}
		left, lessens := len(wants), 0
		for _, s := range now.Settings {
			want, follows := wants[s.Path]
			switch to := given(s.Fleet.Value); {
			case !heard || !follows:
				continue
			case to != want:
				return fmt.Errorf("somebody has changed %s since: it is to be %s now", s.Path,
					cmp.Or(sizeSaid(s.Path, to), "what each stream has"))
			case s.Fleet.Met:
				left--
				continue
			case s.Fleet.HoldsMore:
				lessens++
			}
			of, line := s.Path, s.on(want)
			if config.OfFiles(s.Path) { // WHICH THE FILES COME TO TOGETHER, so that one line is of them all.
				of, line = "store.objects", now.Files.on()
			}
			if line != said[of] {
				said[of] = line
				fmt.Fprintln(stdout, line+".")
			}
			if !s.Fleet.Since.Equal(since[s.Path]) {
				since[s.Path], nearer = s.Fleet.Since, time.Now()
			}
		}
		if heard && left == 0 {
			_, err := fmt.Fprintln(stdout, "The whole fleet has that.")
			return err
		}
		if heard && left == lessens {
			return errors.New("the fleet hasn't all of that yet, and does the rest by itself once there is less in it: crewlet fleet " +
				"settings says how far it is")
		}
		if time.Since(nearer) > statelog.FleetSettingAlarmAfter {
			return fmt.Errorf("nothing has come nearer for %.0f minutes. The fleet goes on trying: crewlet fleet settings says "+
				"what it waits for", statelog.FleetSettingAlarmAfter.Minutes())
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}
