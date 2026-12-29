package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// `crewlet fleet remove`, `readmit` and `removals`: a node that is to be gone for good, or is, and one had back. Any node that runs takes
// either for any other, so -api names whichever this machine reaches (internal/engine/noderemoval.go).
//
// WITHOUT -confirm A REMOVAL IS ONLY LOOKED AT: what it comes to is said, and nothing is done.

// fleetRemovalsUsage is the three commands' usage.
const fleetRemovalsUsage = "usage: crewlet fleet remove <node-id> [<config.yaml>] [-confirm <node-id>] [-now] [-without-roles] [-without-copies]\n" +
	"                            [-wait] [-api URL]\n" +
	"       crewlet fleet readmit <node-id> [<config.yaml>] [-wait] [-api URL]\n" +
	"       crewlet fleet removals [<config.yaml>] [-json] [-api URL]"

// lossUsage is what each loss that a removal may be asked to go past means, for the flag that says so ([lossFlag]).
var lossUsage = map[coord.RemovalLoss]string{
	coord.LosesRoles: "remove it although it alone has a role that the company needs, and does without then",
	coord.LosesCopies: "remove one that is down although it alone may have a copy of something, or it had read records " +
		"that a state log doesn't hold, which are lost for good then",
}

// lossFlag is the flag for loss: the request's own name for it, spelled as a flag is.
func lossFlag(loss coord.RemovalLoss) string { return strings.ReplaceAll(string(loss), "_", "-") }

// nodeRemovalView is a node's removal as `GET /fleet` and both requests answer it: a shape of this command's own, for [brokerView]'s reason.
type nodeRemovalView struct {
	Node   string            `json:"node"`
	Step   coord.RemovalStep `json:"step"`
	By     string            `json:"by"`
	At     time.Time         `json:"at"`
	Copies int               `json:"copies"`
	Since  time.Time         `json:"since"`
	Waits  string            `json:"waits"`
	Unless coord.RemovalLoss `json:"unless"`
	Behind string            `json:"behind"`
}

// doing is how far it is, after the node's name.
func (r nodeRemovalView) doing() string {
	said := "is being removed (" + string(r.Step) + ")" // By a newer node, which knows of another step.
	switch r.Step {
	case coord.RemovalMoves:
		if said = "is being removed"; r.Copies > 0 {
			said += ": " + words.Count(r.Copies, "copy goes", "copies go") + " to other nodes first"
		}
	case coord.RemovalStops:
		said = "is being removed: it finishes its work and goes down"
	case coord.RemovalLeaves:
		said = "is being removed: the others are told to count it no more"
	case coord.RemovalOut:
		return "is removed"
	case coord.RemovalReturns:
		said = "may start again, and counts again once it has caught up with the others"
	}
	switch {
	case r.Waits != "":
		said += " (waiting: " + r.Waits + ")"
	case r.Behind != "":
		said += " (the removal of " + r.Behind + " comes first)"
	}
	return said
}

// goesPast is, behind a sentence that says what it waits for, how to see what it would lose without that, "" where nothing gets it past.
func (r nodeRemovalView) goesPast() string {
	if r.Unless == "" {
		return ""
	}
	return " To see what going without that would lose, run `crewlet fleet remove " + r.Node + " -" + lossFlag(r.Unless) + "`."
}

// fleetRemove is `crewlet fleet remove`.
func fleetRemove(environ config.Source, args []string, stdout, stderr io.Writer) error {
	node, rest := splitSubject(args)
	var confirm string
	var now, wait bool
	without := map[coord.RemovalLoss]*bool{}
	client, err := nodeClientFor(environ, rest, "fleet remove", stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&confirm, "confirm", "", "repeat the node id to have it removed; without it, only what that comes to is said")
		fs.BoolVar(&now, "now", false, "don't wait for the work it runs: "+orderFlags[engine.NodeStop].now)
		for _, loss := range coord.RemovalLosses {
			without[loss] = fs.Bool(lossFlag(loss), false, lossUsage[loss])
		}
		fs.BoolVar(&wait, "wait", false, "wait until it is removed")
	})
	switch {
	case err != nil:
		return err
	case node == "":
		fmt.Fprintln(stderr, fleetRemovalsUsage)
		return errUnnamedNode
	case confirm != "" && confirm != node:
		return fmt.Errorf("-confirm names %s, and the node to remove is %s", confirm, node)
	}
	query, more := url.Values{"confirm": {node}}, now // more is whether anything is asked for that one under way may not have yet
	for name, set := range map[string]bool{"now": now, "dry_run": confirm == ""} {
		if set {
			query.Set(name, "true")
		}
	}
	for loss, given := range without {
		if *given {
			more = true
			query.Set(string(loss), "true")
		}
	}
	var says struct {
		Removal  nodeRemovalView `json:"removal"`
		Again    bool            `json:"again"`
		Runs     bool            `json:"runs"`
		Bytes    uint64          `json:"bytes"`
		Warnings []string        `json:"warnings"`
	}
	err = client.patiently(engine.NodeRemovalWait()+nodeRequestTimeout).post(context.Background(),
		"/fleet/remove/"+url.PathEscape(node)+"?"+query.Encode(), &says)
	if refused, _ := errors.AsType[*nodeRefusal](err); refused != nil && refused.Unless != "" {
		return fmt.Errorf("%w\n  To remove it without that, run this again with -%s", err, lossFlag(refused.Unless))
	}
	if err != nil {
		return saysUnanswered(err, stderr)
	}
	switch {
	case says.Again && says.Removal.Step == coord.RemovalOut:
		fmt.Fprintf(stdout, "%s is removed already.\n", node)
	case says.Again:
		fmt.Fprintf(stdout, "%s %s. That was under way already.%s\n", node, says.Removal.doing(), says.Removal.goesPast())
	case confirm != "":
		fmt.Fprintf(stdout, "%s %s.%s\n", node, says.Removal.doing(), says.Removal.goesPast())
	case !says.Runs:
		fmt.Fprintf(stdout, "%s is down already, and stays down until somebody has it back.\n", node)
	default:
		if copies := says.Removal.Copies; copies > 0 {
			fmt.Fprintf(stdout, "Before %s goes, other nodes are given %s of streams that it keeps, %s in all.\n", node,
				words.Count(copies, "copy", "copies"), objstore.SizeAbout(int64(says.Bytes)))
		}
		fmt.Fprintf(stdout, "It %s, goes down, and stays down until somebody has it back.\n",
			map[bool]string{false: "finishes its work", true: "ends the work it runs where it is"}[now])
	}
	for _, warning := range says.Warnings {
		fmt.Fprintln(stdout, "Warning:", warning)
	}
	switch {
	case confirm == "" && says.Again && !more: // Of which there is nothing left to confirm.
		return nil
	case confirm == "":
		return fmt.Errorf("nothing was done yet: run this again with -confirm %s", node)
	case !wait:
		return nil
	}
	return followRemoval(context.Background(), client, says.Removal, false, followEvery, stdout)
}

// saysUnanswered is err, said to leave open whether the node does it where no answer came.
func saysUnanswered(err error, stderr io.Writer) error {
	var lost noAnswer
	if errors.As(err, &lost) {
		fmt.Fprintln(stderr, "No answer came, so whether that was kept is unknown. `crewlet fleet removals` says, and asking again is safe.")
	}
	return err
}

// fleetReadmit is `crewlet fleet readmit`.
func fleetReadmit(environ config.Source, args []string, stdout, stderr io.Writer) error {
	node, rest := splitSubject(args)
	var wait bool
	client, err := nodeClientFor(environ, rest, "fleet readmit", stderr, func(fs *flag.FlagSet) {
		fs.BoolVar(&wait, "wait", false, "wait until it counts again")
	})
	if err != nil {
		return err
	}
	if node == "" {
		fmt.Fprintln(stderr, fleetRemovalsUsage)
		return errUnnamedNode
	}
	var says nodeRemovalView
	err = client.patiently(engine.NodeRemovalWait()+nodeRequestTimeout).post(context.Background(),
		"/fleet/readmit/"+url.PathEscape(node)+"?"+url.Values{"confirm": {node}}.Encode(), &says)
	if err != nil {
		return saysUnanswered(err, stderr)
	}
	fmt.Fprintf(stdout, "%s %s.\n", node, says.doing())
	if !wait {
		return nil
	}
	return followRemoval(context.Background(), client, says, true, followEvery, stdout)
}

// followRemoval says how far said is, a line each time that is something else, until the node is removed, or for one that is had back until
// there is nothing of its removal any more.
//
// IT GIVES UP WHERE THE FLEET'S OWN ALARM GOES OFF, once a removal that waits for somebody has come no further for
// [statelog.NodeRemovalGrace] by what the fleet says of that. One that only takes long, for a large copy, waits for nobody, nor does one
// whose turn is yet to come. AND WHERE THE NODE THAT IS ASKED IS DOWN, which may be the one that goes: the others see to the rest, and only
// they can say how far they are.
func followRemoval(ctx context.Context, client *nodeClient, said nodeRemovalView, back bool, every time.Duration, stdout io.Writer) error {
	node, further, heard, silent := said.Node, time.Now(), time.Now(), false
	tick := time.NewTicker(every)
	defer tick.Stop()
	for back || said.Step != coord.RemovalOut {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		var fleet struct {
			Removals []nodeRemovalView `json:"removals"`
		}
		if err := client.get(ctx, "/fleet", &fleet); err != nil {
			refused, _ := errors.AsType[*nodeRefusal](err)
			switch {
			case refused != nil && (refused.Code == string(httpjson.CodeEngineStopped) || refused.Code == string(httpjson.CodeEngineFailed)):
				return fmt.Errorf("%s says that it is down now, so it can't say how far %s is. The others go on with it: ask one of them "+
					"(-api) with `crewlet fleet removals`", client.base, node)
			case !comesBack(err):
				return err
			case time.Since(heard) > engine.NodeReturnWait():
				return fmt.Errorf("no word of %s has come for %s: %w\n  Ask another node (-api) with `crewlet fleet removals`", node,
					words.Count(int(engine.NodeReturnWait().Minutes()), "minute", "minutes"), err)
			}
			if !silent {
				silent = true
				fmt.Fprintln(stdout, noWord(client.base, node, refused))
			}
			continue
		}
		heard, silent = time.Now(), false
		i := slices.IndexFunc(fleet.Removals, func(r nodeRemovalView) bool { return r.Node == node })
		if i < 0 && back {
			_, err := fmt.Fprintf(stdout, "%s counts again.\n", node)
			return err
		}
		if i < 0 || !back && fleet.Removals[i].Step == coord.RemovalReturns {
			return fmt.Errorf("somebody has had %s back", node)
		}
		now := fleet.Removals[i]
		if back && now.Step != coord.RemovalReturns {
			return fmt.Errorf("somebody has removed %s once more", node)
		}
		if now.doing() != said.doing() {
			fmt.Fprintf(stdout, "%s %s.%s\n", node, now.doing(), now.goesPast())
		}
		if now.Waits == "" || !now.Since.Equal(said.Since) {
			further = time.Now()
		}
		if said = now; time.Since(further) > statelog.NodeRemovalGrace {
			return fmt.Errorf("%s has come no further for %.0f minutes. The fleet goes on trying: `crewlet fleet removals` says what it "+
				"waits for", node, statelog.NodeRemovalGrace.Minutes())
		}
	}
	return nil
}

// fleetRemovals is `crewlet fleet removals`.
func fleetRemovals(environ config.Source, args []string, stdout, stderr io.Writer) error {
	var asJSON bool
	client, err := nodeClientFor(environ, args, "fleet removals", stderr, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "print them as JSON, for a script")
	})
	if err != nil {
		return err
	}
	var fleet struct {
		Removals json.RawMessage `json:"removals"`
	}
	if err := client.get(context.Background(), "/fleet", &fleet); err != nil {
		return err
	}
	if asJSON {
		return printAnswer(stdout, fleet.Removals)
	}
	var removals []nodeRemovalView
	if err := json.Unmarshal(fleet.Removals, &removals); err != nil {
		return fmt.Errorf("the node's answer is not the shape this build reads: %w", err)
	}
	if len(removals) == 0 {
		_, err := fmt.Fprintln(stdout, "No node was removed.")
		return err
	}
	for _, r := range removals {
		fmt.Fprintf(stdout, "%s %s. %s asked for that on %s.%s\n", r.Node, r.doing(), r.By, r.At.Local().Format("2006-01-02 at 15:04"),
			r.goesPast())
	}
	return nil
}
