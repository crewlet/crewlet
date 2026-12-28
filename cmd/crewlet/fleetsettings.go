package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/settingsfile"
	"github.com/crewlet/crewlet/internal/words"
)

// `crewlet fleet settings`: what one node runs with, and what gives each value, as the node itself says it. Any
// node answers for any other, so it is a client of GET /fleet/settings/{node} (internal/engine/nodesettings.go). Where it
// names no node it says what the whole fleet has one value of (fleetwide.go).

const fleetSettingsUsage = "usage: crewlet fleet settings <node-id> [<config.yaml>] [-all] [-json] [-api URL]\n" +
	"       crewlet fleet settings [-config <config.yaml>] [-json] [-api URL]"

// nodeSettingsView is its answer: a shape of this command's own, for [brokerView]'s reason.
type nodeSettingsView struct {
	Node      string `json:"node"`
	File      string `json:"file"`
	Effective []struct {
		Path  string          `json:"path"`
		Value json.RawMessage `json:"value"`
		From  string          `json:"from"`
		By    string          `json:"by"`
	} `json:"effective"`
	// Change is the last one that Crewlet made in the file, nil for none.
	Change *nodeSettingsChange `json:"change"`
	// Refusal is nil where nothing keeps Crewlet from changing the file.
	Refusal *struct {
		Detail string `json:"detail"`
		Hint   string `json:"hint"`
	} `json:"refusal"`
}

type nodeSettingsChange struct {
	By       string                   `json:"by"`
	At       time.Time                `json:"at"`
	Settings []string                 `json:"settings"`
	State    settingsfile.ChangeState `json:"state"`
	Why      string                   `json:"why"`
	KeepBy   time.Time                `json:"keep_by"`
}

func fleetSettings(environ config.Source, args []string, stdout, stderr io.Writer) error {
	node, rest := splitSubject(args)
	var all, asJSON bool
	client, err := nodeClientFor(environ, rest, "fleet settings", stderr, func(fs *flag.FlagSet) {
		fs.BoolVar(&all, "all", false, "list what nobody gave too, which is at its default")
		fs.BoolVar(&asJSON, "json", false, "print the node's answer as JSON, for a script")
	})
	if err != nil {
		return err
	}
	switch {
	case node == "" && all:
		fmt.Fprintln(stderr, fleetSettingsUsage)
		return errUnnamedNode
	case node == "":
		return fleetWideSettings(client, asJSON, stdout)
	}
	path := "/fleet/settings/" + url.PathEscape(node)
	if !all {
		path += "?defaults=false"
	}
	var raw json.RawMessage
	err = client.patiently(engine.NodeOrderWait()+nodeRequestTimeout).get(context.Background(), path, &raw)
	switch {
	case err != nil:
		return err
	case asJSON:
		return printAnswer(stdout, raw)
	}
	var view nodeSettingsView
	if err := json.Unmarshal(raw, &view); err != nil {
		return fmt.Errorf("the node's settings are not in the shape this build reads: %w", err)
	}
	return renderNodeSettings(stdout, view, all)
}

// renderNodeSettings prints what gives the node its settings, and what would keep Crewlet from changing the file.
func renderNodeSettings(w io.Writer, v nodeSettingsView, all bool) error {
	fmt.Fprintf(w, "%s reads %s as it starts.\n\n", v.Node, v.File)
	if len(v.Effective) == 0 {
		fmt.Fprintf(w, "It can't start with what the file holds now: `crewlet validate` says why, there.\n")
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "SETTING\tVALUE\tFROM")
		for _, s := range v.Effective {
			from := map[string]string{string(config.FromFile): "the file", string(config.FromFlag): s.By,
				string(config.FromEnvironment): s.By, string(config.FromFleet): "the whole fleet"}[s.From]
			if from == "" {
				from = s.From
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\n", s.Path, sizeSaid(s.Path, settingText(s.Value)), from)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
		if !all {
			fmt.Fprintln(w, "\nEvery other setting is at its default, which -all lists.")
		}
	}
	if c := v.Change; c != nil {
		fmt.Fprintf(w, "\n%s changed %s there through Crewlet at %s. %s\n", c.By, words.And(settingPaths(c.Settings)),
			c.At.Local().Format(time.DateTime), c.became(v.Node))
	}
	if v.Refusal != nil {
		fmt.Fprintf(w, "\nCrewlet can't change that file for you. %s %s\n", v.Refusal.Detail, v.Refusal.Hint)
	}
	return nil
}

// settled reports whether nothing more comes of the change.
func (c *nodeSettingsChange) settled() bool {
	return c.State != settingsfile.ChangeUntried && c.State != settingsfile.ChangeTrying
}

// waits reports whether the node is at work with the change and waits for somebody to have it keep that.
func (c *nodeSettingsChange) waits() bool {
	return c.State == settingsfile.ChangeTrying && !c.KeepBy.IsZero()
}

// became is what became of the change of node's settings, or is to.
func (c *nodeSettingsChange) became(node string) string {
	switch c.State {
	case settingsfile.ChangeUntried:
		return "The node's next start tries that."
	case settingsfile.ChangeTrying:
		if c.waits() {
			return fmt.Sprintf("The node is at work with that, and goes back to what it had at %s unless somebody has it keep "+
				"that: crewlet fleet set %s -keep", c.KeepBy.Local().Format(time.TimeOnly), node)
		}
		return fmt.Sprintf("The node is starting with that, and goes back to what it had where it isn't at work "+
			"within %.0f minutes.", engine.NodeReturnWait().Minutes())
	case settingsfile.ChangeKept:
		return "The node got to work with that, and keeps it."
	case settingsfile.ChangePutBack:
		return "The node didn't keep that, so the file is as it was before. It says why: " + c.Why
	case settingsfile.ChangeOverwritten:
		return "Somebody edited the file before that was tried out, so it is as they left it."
	}
	return "This build doesn't know what became of that: " + string(c.State)
}

// settingPaths is settings as a sentence names them, each as the file spells it.
func settingPaths(settings []string) []words.Said {
	out := make([]words.Said, len(settings))
	for i, path := range settings {
		out[i] = words.Said(path)
	}
	return out
}

// settingText is a setting's value on a line: words as they are, and anything else as JSON.
func settingText(value json.RawMessage) string {
	var text string
	if err := json.Unmarshal(value, &text); err == nil && text != "" {
		return text
	}
	return string(value)
}

// sizeGiven is a number of bytes in the words that [sizeSaid] says one in, the space left out where the shell would split them.
var sizeGiven = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?) ?([KMGT])iB$`)

// sizeSaid is text, what the setting at path has, as a person reads it: 16 GiB for a number of bytes, and any other as it is.
func sizeSaid(path, text string) string {
	if n, err := strconv.ParseInt(text, 10, 64); err == nil && n > 0 && config.CountsBytes(path) {
		return objstore.SizeAbout(n)
	}
	return text
}

// sizeOf is what text, given to the setting at path, comes to in bytes, and false where it is no size in words.
func sizeOf(path, text string) (int64, bool) {
	said := sizeGiven.FindStringSubmatch(text)
	if said == nil || !config.CountsBytes(path) {
		return 0, false
	}
	n, err := strconv.ParseFloat(said[1], 64)
	for range strings.Index("KMGT", said[2]) + 1 {
		n *= 1024
	}
	return int64(math.Round(n)), err == nil && n < math.MaxInt64
}

// errUnnamedNode is a command that takes a node's id and was given none.
var errUnnamedNode = errors.New("name the node: `crewlet fleet broker list` and the dashboard's Settings › Nodes list them")
