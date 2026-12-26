package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"text/tabwriter"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
)

// `crewlet fleet settings`: what one node runs with, and what gives each value, as the node itself says it. Any
// node answers for any other, so it is a client of GET /fleet/settings/{node} (internal/engine/nodesettings.go).

const fleetSettingsUsage = "usage: crewlet fleet settings <node-id> [<config.yaml>] [-all] [-json] [-api URL]"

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
	// Refusal is nil where nothing keeps Crewlet from changing the file.
	Refusal *struct {
		Detail string `json:"detail"`
		Hint   string `json:"hint"`
	} `json:"refusal"`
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
	if node == "" {
		fmt.Fprintln(stderr, fleetSettingsUsage)
		return errUnnamedNode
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
				string(config.FromEnvironment): s.By}[s.From]
			if from == "" {
				from = s.From
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\n", s.Path, settingText(s.Value), from)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
		if !all {
			fmt.Fprintln(w, "\nEvery other setting is at its default, which -all lists.")
		}
	}
	if v.Refusal != nil {
		fmt.Fprintf(w, "\nCrewlet can't change that file for you. %s %s\n", v.Refusal.Detail, v.Refusal.Hint)
	}
	return nil
}

// settingText is a setting's value on a line: words as they are, and anything else as JSON.
func settingText(value json.RawMessage) string {
	var text string
	if err := json.Unmarshal(value, &text); err == nil && text != "" {
		return text
	}
	return string(value)
}

// errUnnamedNode is a command that takes a node's id and was given none.
var errUnnamedNode = errors.New("name the node: `crewlet fleet broker list` and the dashboard's Settings › Nodes list them")
