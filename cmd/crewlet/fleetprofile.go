package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// `crewlet fleet profile`: what one node's engine is busy with and what it waits for, watched for a moment
// (internal/selfprofile), for whoever reads why it is slow. A client of GET /fleet/profile/{node}, which any node answers
// for any other.

const fleetProfileUsage = "usage: crewlet fleet profile <node-id> [<config.yaml>] [-json] [-api URL]"

// nodeProfileView is its answer: a shape of this command's own, for [brokerView]'s reason.
type nodeProfileView struct {
	Node       string    `json:"node"`
	At         time.Time `json:"at"`
	Seconds    float64   `json:"seconds"`
	Cores      float64   `json:"cores"`
	Allowed    int       `json:"cores_allowed"`
	Collecting float64   `json:"collecting_cores"`
	Elsewhere  float64   `json:"elsewhere_cores"`
	Busy       []struct {
		Cores float64 `json:"cores"`
		pathView
	} `json:"busy"`
	ToRun *struct {
		Half float64 `json:"half_ms"`
		P99  float64 `json:"p99_ms"`
	} `json:"waited_to_run"`
	Locks struct {
		Waited float64 `json:"waited_seconds"`
		Held   []struct {
			Waited float64 `json:"waited_seconds"`
			pathView
		} `json:"held"`
	} `json:"locks"`
	Goroutines struct {
		Count   int `json:"count"`
		Waiting []struct {
			Count   int    `json:"count"`
			State   string `json:"state"`
			Minutes int    `json:"longest_minutes"`
			pathView
		} `json:"waiting"`
	} `json:"goroutines"`
	Memory struct {
		Total       int64 `json:"total_bytes"`
		Live        int64 `json:"live_bytes"`
		CollectsAt  int64 `json:"collects_at_bytes"`
		Limit       int64 `json:"limit_bytes"`
		Collections int   `json:"collections"`
		PerSecond   int64 `json:"allocated_bytes_per_second"`
		Holding     []struct {
			Bytes int64 `json:"bytes"`
			pathView
		} `json:"holding"`
	} `json:"memory"`
}

// pathView is a place in the code.
type pathView struct {
	Of        string   `json:"of"`
	Functions []string `json:"path"`
	In        string   `json:"in"`
}

// String is the place as a line: whose it is where it isn't Crewlet's, what led there, and what it was at.
func (p pathView) String() string {
	at := strings.Join(p.Functions, " > ")
	if p.Of != "" {
		at = p.Of + ": " + at
	}
	if p.In != "" {
		at += " > " + p.In
	}
	return at
}

func fleetProfile(environ config.Source, args []string, stdout, stderr io.Writer) error {
	node, rest := splitSubject(args)
	var asJSON bool
	client, err := nodeClientFor(environ, rest, "fleet profile", stderr, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "print the node's answer as JSON, for a script")
	})
	if err != nil {
		return err
	}
	if node == "" {
		fmt.Fprintln(stderr, fleetProfileUsage)
		return errUnnamedNode
	}
	var raw json.RawMessage
	err = client.patiently(engine.NodeOrderWait()+nodeRequestTimeout).get(context.Background(),
		"/fleet/profile/"+url.PathEscape(node), &raw)
	switch {
	case err != nil:
		return err
	case asJSON:
		return printAnswer(stdout, raw)
	}
	var view nodeProfileView
	if err := json.Unmarshal(raw, &view); err != nil {
		return fmt.Errorf("what the node's engine does is not in the shape this build reads: %w", err)
	}
	return renderNodeProfile(stdout, view)
}

// renderNodeProfile prints what the engine did with its processors, its locks, its goroutines and its memory, each as a
// table of the places in the code that matter most.
func renderNodeProfile(w io.Writer, v nodeProfileView) error {
	fmt.Fprintf(w, "%s's engine over %s until %s: %.2f of %d processors busy\n", v.Node,
		statelog.Spoken(time.Duration(v.Seconds*float64(time.Second))), v.At.Local().Format(time.DateTime), v.Cores, v.Allowed)
	if v.ToRun != nil {
		fmt.Fprintf(w, "What was ready to run waited %gms at most for a processor half of the time, and %gms at most 99 times of 100.\n",
			v.ToRun.Half, v.ToRun.P99)
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	table := func(columns string) { fmt.Fprintf(tw, "\n%s\n", columns) }
	row := func(at fmt.Stringer, columns ...string) { fmt.Fprintf(tw, "%s\t%s\n", strings.Join(columns, "\t"), at) }

	table("CORES\tBUSY AT")
	for _, b := range v.Busy {
		row(b.pathView, fmt.Sprintf("%.3f", b.Cores))
	}
	fmt.Fprintf(tw, "%.3f\tother places\n%.3f\tcollecting garbage\n", v.Elsewhere, v.Collecting)

	if len(v.Locks.Held) > 0 {
		table("WAITED\tFOR A LOCK LET GO AT")
		for _, h := range v.Locks.Held {
			row(h.pathView, fmt.Sprintf("%.3fs", h.Waited))
		}
		fmt.Fprintf(tw, "%.3fs\tfor every lock\n", v.Locks.Waited)
	}

	table("GOROUTINES\tWAITING FOR\tLONGEST\tAT")
	for _, g := range v.Goroutines.Waiting {
		longest := "-"
		if g.Minutes > 0 {
			longest = statelog.Spoken(time.Duration(g.Minutes) * time.Minute)
		}
		row(g.pathView, fmt.Sprint(g.Count), g.State, longest)
	}
	fmt.Fprintf(tw, "%d\tin all\t\t\n", v.Goroutines.Count)

	table("MEMORY\tMADE AT")
	for _, h := range v.Memory.Holding {
		row(h.pathView, humanBytes(h.Bytes))
	}
	fmt.Fprintf(tw, "%s\tin all\n", humanBytes(v.Memory.Live))
	if err := tw.Flush(); err != nil {
		return err
	}
	limit := ""
	if v.Memory.Limit > 0 {
		limit = " It may take " + humanBytes(v.Memory.Limit) + "."
	}
	fmt.Fprintf(w, "\nThe engine holds %s of the machine's memory and asked for %s a second. It collects garbage once %s are in use, which it did %s meanwhile.%s\n",
		humanBytes(v.Memory.Total), humanBytes(v.Memory.PerSecond), humanBytes(v.Memory.CollectsAt),
		words.Count(v.Memory.Collections, "time", "times"), limit)
	return nil
}
