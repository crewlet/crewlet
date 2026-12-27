package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/nodelog"
	"github.com/crewlet/crewlet/internal/words"
)

// `crewlet fleet log`: what one node logged, by the copy each keeps itself (internal/nodelog), for whoever has no
// account on its machine. A client of GET /fleet/log/{node}, which any node answers for any other.

const fleetLogUsage = "usage: crewlet fleet log <node-id> [<config.yaml>] [-level info|warn|error] [-since TIME] [-until TIME]\n" +
	"                          [-words WORDS] [-limit N] [-json] [-api URL]"

// nodeLogView is its answer: a shape of this command's own, for [brokerView]'s reason.
type nodeLogView struct {
	Node      string    `json:"node"`
	Since     time.Time `json:"since"`
	Until     time.Time `json:"until"`
	KeptSince time.Time `json:"kept_since"`
	Total     int       `json:"total"`
	Names     []struct {
		Name      string    `json:"name"`
		Component string    `json:"component"`
		Level     string    `json:"level"`
		Lines     int       `json:"lines"`
		Last      time.Time `json:"last"`
	} `json:"names"`
	NamesTotal int `json:"names_total"`
	Lines      []struct {
		At        time.Time `json:"at"`
		Level     string    `json:"level"`
		Component string    `json:"component"`
		Name      string    `json:"name"`
		Error     string    `json:"error"`
		Detail    string    `json:"detail"`
		Said      string    `json:"said"`
	} `json:"lines"`
	Next time.Time `json:"next"`
}

func fleetLog(environ config.Source, args []string, stdout, stderr io.Writer) error {
	node, rest := splitSubject(args)
	var level, since, until, holds string
	var limit int
	var asJSON bool
	client, err := nodeClientFor(environ, rest, "fleet log", stderr, func(fs *flag.FlagSet) {
		moment := func(at *string) func(string) error {
			return func(raw string) (err error) {
				*at, err = momentIn(raw)
				return err
			}
		}
		fs.StringVar(&level, "level", string(nodelog.Levels[0]), "the least level: "+words.Or(nodelog.Levels))
		fs.Func("since", "where to begin: how long ago (90m) or a time (2026-04-16T09:00:00Z); an hour before the end by default", moment(&since))
		fs.Func("until", "where to end, in the same way; now by default", moment(&until))
		fs.StringVar(&holds, "words", "", "only lines that hold all of these words")
		fs.IntVar(&limit, "limit", nodelog.DefaultLines, "how many lines at most, the newest of them")
		fs.BoolVar(&asJSON, "json", false, "print the node's answer as JSON, for a script")
	})
	if err != nil {
		return err
	}
	if node == "" {
		fmt.Fprintln(stderr, fleetLogUsage)
		return errUnnamedNode
	}
	ask := url.Values{"level": {level}, "limit": {strconv.Itoa(limit)}}
	for name, value := range map[string]string{"since": since, "until": until, "q": holds} {
		if value != "" {
			ask.Set(name, value)
		}
	}
	var raw json.RawMessage
	err = client.patiently(engine.NodeOrderWait()+nodeRequestTimeout).get(context.Background(),
		"/fleet/log/"+url.PathEscape(node)+"?"+ask.Encode(), &raw)
	switch {
	case err != nil:
		return err
	case asJSON:
		return printAnswer(stdout, raw)
	}
	var view nodeLogView
	if err := json.Unmarshal(raw, &view); err != nil {
		return fmt.Errorf("the node's log is not in the shape this build reads: %w", err)
	}
	return renderNodeLog(stdout, view)
}

// momentIn is the instant that raw names, as the API takes it: a time, or how long ago.
func momentIn(raw string) (string, error) {
	if ago, err := time.ParseDuration(raw); err == nil {
		return time.Now().Add(-ago).UTC().Format(time.RFC3339Nano), nil
	}
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return "", fmt.Errorf("%q is neither how long ago (90m) nor a time (2026-04-16T09:00:00Z)", raw)
	}
	return at.UTC().Format(time.RFC3339Nano), nil
}

// renderNodeLog prints the lines as a log has them, the newest last. Where there are more, it says what they are and
// how to get to those before.
func renderNodeLog(w io.Writer, v nodeLogView) error {
	const clock = time.DateTime + ".000"
	for _, l := range slices.Backward(v.Lines) {
		fmt.Fprintln(w, strings.TrimSpace(fmt.Sprintf("%s %-5s %s %s %s", l.At.Local().Format(clock), strings.ToUpper(l.Level),
			l.Component, l.Name, logging.Said{Error: l.Error, Detail: l.Detail, Rest: l.Said})))
	}
	window := "from " + v.Since.Local().Format(time.DateTime) + " to " + v.Until.Local().Format(time.DateTime)
	switch {
	case v.KeptSince.IsZero():
		_, err := fmt.Fprintf(w, "%s has logged nothing yet.\n", v.Node)
		return err
	case v.Total == 0:
		fmt.Fprintf(w, "%s logged no such line %s.\n", v.Node, window)
	}
	if v.KeptSince.After(v.Since) {
		fmt.Fprintf(w, "\nWhat %s logged before %s isn't kept any more.\n", v.Node, v.KeptSince.Local().Format(time.DateTime))
	}
	if v.Next.IsZero() {
		return nil
	}
	fmt.Fprintf(w, "\nThese are the newest %d of %d lines %s:\n\n", len(v.Lines), v.Total, window)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "LINES\tLEVEL\tNAME\tLAST")
	for _, n := range v.Names {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\n", n.Lines, strings.ToUpper(n.Level), strings.TrimSpace(n.Component+" "+n.Name),
			n.Last.Local().Format(time.DateTime))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if more := v.NamesTotal - len(v.Names); more > 0 {
		fmt.Fprintf(w, "and %s\n", words.Count(more, "more name", "more names"))
	}
	_, err := fmt.Fprintf(w, "\nThose before these: -since %s -until %s\n", v.Since.UTC().Format(time.RFC3339Nano),
		v.Next.UTC().Format(time.RFC3339Nano))
	return err
}
