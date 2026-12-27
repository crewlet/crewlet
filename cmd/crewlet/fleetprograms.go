package main

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// `crewlet fleet programs`: what runs on one node's machine and how much of it each program takes, watched for a moment
// (internal/machine), for whoever has no account on it. A client of GET /fleet/programs/{node}, which any node answers for
// any other.

const fleetProgramsUsage = "usage: crewlet fleet programs <node-id> [<config.yaml>] [-json] [-api URL]"

// nodeProgramsView is its answer: a shape of this command's own, for [brokerView]'s reason. A figure that the node
// couldn't measure is nil.
type nodeProgramsView struct {
	Node    string    `json:"node"`
	At      time.Time `json:"at"`
	Seconds float64   `json:"seconds"`
	CPU     *struct {
		Cores float64  `json:"cores"`
		Used  *float64 `json:"used"`
	} `json:"cpu"`
	Memory *struct {
		Total int64 `json:"total_bytes"`
		Used  int64 `json:"used_bytes"`
	} `json:"memory"`
	Pressure struct {
		CPU    *float64 `json:"cpu"`
		Memory *float64 `json:"memory"`
		IO     *float64 `json:"io"`
	} `json:"pressure"`
	Programs []struct {
		Name    string    `json:"name"`
		Of      string    `json:"of"`
		Box     string    `json:"box"`
		Agent   string    `json:"agent"`
		TurnID  string    `json:"turn_id"`
		Check   string    `json:"check"`
		User    string    `json:"user"`
		Count   int       `json:"count"`
		Since   time.Time `json:"since"`
		Swapped *int64    `json:"swapped_bytes"`
		Stuck   *int      `json:"waiting_for_disk"`
		Read    *int64    `json:"read_bytes_per_second"`
		Written *int64    `json:"written_bytes_per_second"`
		shareView
	} `json:"programs"`
	Rest *struct {
		Programs int `json:"programs"`
		Count    int `json:"count"`
		shareView
	} `json:"rest"`
	Unseen []string `json:"unseen"`
}

// shareView is how much of a machine something takes.
type shareView struct {
	Cores  *float64 `json:"cores"`
	Memory *int64   `json:"memory_bytes"`
}

func fleetPrograms(environ config.Source, args []string, stdout, stderr io.Writer) error {
	node, rest := splitSubject(args)
	var asJSON bool
	client, err := nodeClientFor(environ, rest, "fleet programs", stderr, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "print the node's answer as JSON, for a script")
	})
	if err != nil {
		return err
	}
	if node == "" {
		fmt.Fprintln(stderr, fleetProgramsUsage)
		return errUnnamedNode
	}
	var raw json.RawMessage
	err = client.patiently(engine.NodeOrderWait()+nodeRequestTimeout).get(context.Background(),
		"/fleet/programs/"+url.PathEscape(node), &raw)
	switch {
	case err != nil:
		return err
	case asJSON:
		return printAnswer(stdout, raw)
	}
	var view nodeProgramsView
	if err := json.Unmarshal(raw, &view); err != nil {
		return fmt.Errorf("the node's programs are not in the shape this build reads: %w", err)
	}
	return renderNodePrograms(stdout, view)
}

// renderNodePrograms prints the machine, then its programs as a table, those that take most of it first.
func renderNodePrograms(w io.Writer, v nodeProgramsView) error {
	fmt.Fprintf(w, "%s over %s until %s%s\n", v.Node, statelog.Spoken(time.Duration(v.Seconds*float64(time.Second))),
		v.At.Local().Format(time.DateTime), v.machine())
	if waited := v.waited(); waited != "" {
		fmt.Fprintf(w, "Of that time, some work stood waiting for %s.\n", waited)
	}
	fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CORES\tMEMORY\tSWAPPED\tREAD/S\tWRITTEN/S\tDISK WAITS\tCOUNT\tPROGRAM\tWHOSE\tSINCE")
	for _, p := range v.Programs {
		whose := cmp.Or(map[string]string{"engine": "crewlet", "kernel": "the kernel"}[p.Of], "user "+p.User)
		if p.Of == "box" {
			switch whose = "box " + p.Box; {
			case p.Agent != "":
				whose = p.Agent + ", turn " + p.TurnID
			case p.Check != "":
				whose = "check " + p.Check
			}
		}
		stuck := "-"
		if p.Stuck != nil {
			stuck = strconv.Itoa(*p.Stuck)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\n", coresOf(p.Cores), bytesOf(p.Memory), bytesOf(p.Swapped),
			bytesOf(p.Read), bytesOf(p.Written), stuck, p.Count, p.Name, whose, p.Since.Local().Format(time.DateTime))
	}
	if r := v.Rest; r != nil {
		fmt.Fprintf(tw, "%s\t%s\t\t\t\t\t%d\t%s\t\t\n", coresOf(r.Cores), bytesOf(r.Memory), r.Count,
			words.Count(r.Programs, "more program", "more programs"))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for i, unseen := range v.Unseen {
		if i == 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w, cmp.Or(map[string]string{
			"other_users":            "Other users' programs aren't shown: this machine hides them from the user that Crewlet runs as.",
			"outside_this_container": v.Node + " runs in a container, and what runs outside that isn't shown.",
			"boxes":                  "What runs in its agents' containers isn't shown, or is listed as another user's.",
		}[unseen], "Not shown: "+unseen+"."))
	}
	return nil
}

// machine is how much of the whole machine was in use, where that was measured.
func (v nodeProgramsView) machine() string {
	var out strings.Builder
	if v.CPU != nil && v.CPU.Used != nil {
		fmt.Fprintf(&out, ", %.2f of %g processors busy", *v.CPU.Used, v.CPU.Cores)
	}
	if v.Memory != nil {
		fmt.Fprintf(&out, ", %s of %s of memory in use", humanBytes(v.Memory.Used), humanBytes(v.Memory.Total))
	}
	return out.String()
}

// waited is what work stood waiting for, and how much of the time, where that was measured and was any.
func (v nodeProgramsView) waited() string {
	var out []words.Said
	for _, w := range []struct {
		what  string
		share *float64
	}{{"a processor", v.Pressure.CPU}, {"memory", v.Pressure.Memory}, {"a disk", v.Pressure.IO}} {
		if w.share != nil && *w.share >= 0.005 {
			out = append(out, words.Said(fmt.Sprintf("%s %.0f%%", w.what, 100**w.share)))
		}
	}
	if len(out) == 0 {
		return ""
	}
	return words.And(out)
}

// coresOf and bytesOf are a figure of the table, "-" for one that wasn't measured.
func coresOf(cores *float64) string {
	if cores == nil {
		return "-"
	}
	return fmt.Sprintf("%.2f", *cores)
}

func bytesOf(n *int64) string {
	if n == nil {
		return "-"
	}
	return humanBytes(*n)
}
