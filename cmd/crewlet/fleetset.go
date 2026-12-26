package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/settingsfile"
	"github.com/crewlet/crewlet/internal/words"
)

// `crewlet fleet set`: a change of one node's settings file, which the node judges, makes and restarts with. Any node takes
// it for any other, so it is a client of PATCH /fleet/settings/{node} (internal/api/settingschange.go).

const fleetSetUsage = "usage: crewlet fleet set <node-id> <setting>=<value> … [<config.yaml>] [-check] [-now] [-force] [-wait] " +
	"[-api URL]"

// settingsChangedView is its answer: a shape of this command's own, for [brokerView]'s reason.
type settingsChangedView struct {
	Changed bool `json:"changed"`
	Moves   []struct {
		Path   string          `json:"path"`
		Before json.RawMessage `json:"before"`
		After  json.RawMessage `json:"after"`
	} `json:"moves"`
	Warnings []config.CheckedWarning `json:"warnings"`
	Away     *awayNodeView           `json:"away"`
}

func fleetSet(environ config.Source, args []string, stdout, stderr io.Writer) error {
	node, rest := splitSubject(args)
	if givesSetting(node) {
		node, rest = "", args
	}
	var settings, others []string
	for i, arg := range rest {
		if strings.HasPrefix(arg, "-") {
			others = append(others, rest[i:]...)
			break
		}
		if givesSetting(arg) {
			settings = append(settings, arg)
		} else {
			others = append(others, arg)
		}
	}
	var check, now, force, wait bool
	var typed *flag.FlagSet
	client, err := nodeClientFor(environ, others, "fleet set", stderr, func(fs *flag.FlagSet) {
		typed = fs
		fs.BoolVar(&check, "check", false, "say what the change would do, and make nothing of it")
		fs.BoolVar(&now, "now", false, "don't wait for the work the node runs: "+orderFlags[engine.NodeRestart].now)
		fs.BoolVar(&force, "force", false, "go although another node is away, or the fleet's broker or the company needs "+
			"this one. Never with settings that it wouldn't start with")
		fs.BoolVar(&wait, "wait", false, "wait until the node is back, and say whether it kept the change")
	})
	switch {
	case typed != nil && slices.ContainsFunc(typed.Args(), givesSetting):
		return errors.New("give every setting before the flags")
	case err != nil:
		return err
	case node == "" || len(settings) == 0:
		fmt.Fprintln(stderr, fleetSetUsage)
		if node == "" {
			return errUnnamedNode
		}
		return errors.New("give at least one setting, as `node.max_concurrent=4`: `crewlet fleet settings " + node +
			" -all` lists them")
	}
	patch, err := patchOf(settings)
	if err != nil {
		return err
	}
	says, err := changeSettings(client, node, patch, map[string]bool{authz.DryRunQuery: check, "now": now, "force": force})
	if err != nil {
		if refused, _ := errors.AsType[*nodeRefusal](err); refused != nil && refused.Change != nil {
			fmt.Fprintln(stdout, byHand(node, refused.Change))
		}
		var lost noAnswer
		if !check && errors.As(err, &lost) {
			fmt.Fprintf(stderr, "No answer came, so whether %s changes its settings is unknown: `crewlet fleet settings %s` "+
				"says.\n", node, node)
		}
		return err
	}
	if !says.Changed {
		fmt.Fprintf(stdout, "%s has that already, so nothing changes.\n", node)
		return nil
	}
	if err = renderSettingsChange(stdout, says); err != nil {
		return err
	}
	if check || says.Away == nil {
		fmt.Fprintf(stdout, "%s would change that and restart.\n", node)
		return nil
	}
	fmt.Fprintf(stdout, "%s %s. It keeps the change once it is at work with it, and otherwise goes back to what it had.\n",
		node, says.Away.doing())
	if !wait {
		return nil
	}
	return followChange(context.Background(), client, *says.Away, followEvery, stdout)
}

// givesSetting reports whether arg is one, `<setting>=<value>`, and no flag.
func givesSetting(arg string) bool { return !strings.HasPrefix(arg, "-") && strings.Contains(arg, "=") }

// patchOf is settings as the change that gives them: a JSON merge patch (RFC 7396) of a node's file. WHAT READS AS JSON IS
// SENT AS THAT, so a null takes the setting out of the file, and anything else is sent as the text it is.
func patchOf(settings []string) (map[string]any, error) {
	patch := map[string]any{}
	for _, setting := range settings {
		path, text, _ := strings.Cut(setting, "=")
		var value any = text
		if json.Valid([]byte(text)) {
			value = json.RawMessage(text)
		}
		at, names := patch, strings.Split(path, ".")
		for i, name := range names {
			held, given := at[name]
			under, block := held.(map[string]any)
			switch last := i == len(names)-1; {
			case name == "":
				return nil, fmt.Errorf("%q names no setting: give its path in the node's file, as `node.max_concurrent`", path)
			case given && (last || !block):
				return nil, fmt.Errorf("%s is given twice", strings.Join(names[:i+1], "."))
			case last:
				at[name] = value
			case !given:
				under = map[string]any{}
				at[name] = under
			}
			at = under
		}
	}
	return patch, nil
}

// changeSettings asks node, through whichever one client reaches, to change its settings as patch says.
func changeSettings(client *nodeClient, node string, patch map[string]any, asks map[string]bool) (settingsChangedView, error) {
	var says settingsChangedView
	body, err := json.Marshal(map[string]any{"settings": patch})
	if err != nil {
		return says, fmt.Errorf("encode the change: %w", err)
	}
	query := url.Values{"confirm": {node}} // For the reason that an order's is typed once.
	for name, set := range asks {
		if set {
			query.Set(name, "true")
		}
	}
	err = client.patiently(engine.NodeOrderWait()+nodeRequestTimeout).send(context.Background(), http.MethodPatch,
		"/fleet/settings/"+url.PathEscape(node)+"?"+query.Encode(), nil, body, &says)
	return says, err
}

// renderSettingsChange prints what comes to hold something else, and the warnings that brings.
func renderSettingsChange(w io.Writer, says settingsChangedView) error {
	value := func(held json.RawMessage) string {
		if held == nil {
			return "its default"
		}
		return settingText(held)
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SETTING\tWAS\tIS")
	for _, move := range says.Moves {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", move.Path, value(move.Before), value(move.After))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(w)
	for _, warning := range says.Warnings {
		if warning.Introduced {
			fmt.Fprintln(w, warningLine(warning.Warning))
		}
	}
	return nil
}

// byHand is a change that its node didn't make, for a person to make in the file.
func byHand(node string, change *config.HandChange) string {
	var said []string
	if change.Give != "" {
		said = append(said, "Have the settings file of "+node+" hold this:\n\n"+change.Give)
	}
	if len(change.Remove) > 0 {
		said = append(said, "Take out of the settings file of "+node+": "+words.And(settingPaths(change.Remove))+".\n")
	}
	return strings.Join(said, "\n")
}

// followChange is [followOrder] for a change of the node's settings, which the node may be back without: it says what came
// of the change, and fails where the node didn't keep it.
func followChange(ctx context.Context, client *nodeClient, said awayNodeView, every time.Duration, stdout io.Writer) error {
	node := said.Node
	if err := followOrder(ctx, client, engine.NodeRestart, said, every, stdout); err != nil {
		return fmt.Errorf("%w\n  Where the change keeps it from getting to work, it goes back to what it had by itself: "+
			"`crewlet fleet settings %s` says what came of it", err, node)
	}
	tick, back := time.NewTicker(every), time.Now()
	defer tick.Stop()
	for {
		var now nodeSettingsView
		err := client.patiently(engine.NodeOrderWait()+nodeRequestTimeout).get(ctx,
			"/fleet/settings/"+url.PathEscape(node)+"?defaults=false", &now)
		switch {
		case err != nil && !comesBack(err):
			return err
		case err == nil && now.Change == nil:
			return fmt.Errorf("%s says nothing of the change any more", node)
		case err == nil && now.Change.State == settingsfile.ChangeKept:
			fmt.Fprintln(stdout, now.Change.became())
			return nil
		case err == nil && now.Change.settled():
			return errors.New(now.Change.became())
		case time.Since(back) > engine.NodeReturnWait():
			return fmt.Errorf("%s is back, and doesn't say what came of the change", node)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}
