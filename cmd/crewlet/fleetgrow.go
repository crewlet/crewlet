package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/words"
)

// `crewlet fleet grow` and `growth`: two more servers that are to keep the company's data beside the one that does, and how far that has
// come. Clients of /fleet/growth (internal/engine/fleetgrow.go).
//
// WITHOUT -confirm IT IS ONLY LOOKED AT, as a removal is: what it takes and what is in the way is said, and nothing is done.

const fleetGrowUsage = "usage: crewlet fleet grow <node-id> <node-id> [<config.yaml>] [-port PORT] [-address NODE=ADDRESS]… [-json]\n" +
	"                          [-confirm <node-id>] [-now] [-wait] [-api URL]\n" +
	"       crewlet fleet growth [<config.yaml>] [-stop] [-json] [-api URL]"

// growView is its answer: a shape of this command's own, for [brokerView]'s reason.
type growView struct {
	Ready    bool         `json:"ready"`
	Whys     []string     `json:"whys"`
	Warnings []string     `json:"warnings"`
	Servers  []growServer `json:"servers"`
	Port     int          `json:"port"`
}

type growServer struct {
	Node    string `json:"node"`
	Address string `json:"address"`
}

// growNow is the last growth as `GET /fleet` answers it, for the same reason.
type growNow struct {
	ID      string                `json:"id"`
	Keeper  string                `json:"keeper"`
	Servers []growServer          `json:"servers"`
	By      string                `json:"by"`
	At      time.Time             `json:"at"`
	Step    coord.FleetGrowthStep `json:"step"`
	Waits   string                `json:"waits"`
	Why     string                `json:"why"`
}

// others are the two that keep the data beside the one that did.
func (g growNow) others() (two []words.Said) {
	for _, s := range g.Servers {
		if s.Node != g.Keeper {
			two = append(two, words.Said(s.Node))
		}
	}
	return two
}

// doing is how far it is, as a sentence.
func (g growNow) doing() string {
	said := ""
	switch g.Step {
	case coord.FleetGrowthPrepares:
		said = words.And(g.others()) + " get ready to keep the company's data beside " + g.Keeper + ", and the company works on meanwhile"
	case coord.FleetGrowthMoves:
		said = g.Keeper + " goes down for the company's data to move, and the company stands still until it has"
	case coord.FleetGrowthDone:
		return words.And(append([]words.Said{words.Said(g.Keeper)}, g.others()...)) + " keep the company's data."
	case coord.FleetGrowthFailed:
		return g.Keeper + " goes on keeping the company's data alone: " + g.Why + "."
	default: // By a newer node, which knows of another step.
		said = "The company's data moves onto " + words.And(g.others()) + " too (" + string(g.Step) + ")"
	}
	if g.Waits != "" {
		said += " (waiting: " + g.Waits + ")"
	}
	return said + "."
}

// fleetGrow is `crewlet fleet grow`. IT FAILS WHERE ANYTHING SPEAKS AGAINST IT, for a script that asks before it goes on.
func fleetGrow(environ config.Source, args []string, stdout, stderr io.Writer) error {
	first, rest := splitSubject(args)
	second, rest := splitSubject(rest)
	var port int
	var asJSON, now, wait bool
	var confirm string
	var addresses []string
	client, err := nodeClientFor(environ, rest, "fleet grow", stderr, func(fs *flag.FlagSet) {
		fs.IntVar(&port, "port", engine.DefaultRoutePort, "the TCP port at which the three are to reach each other")
		fs.Func("address", "`NODE=ADDRESS`: where the others reach a node, for one behind a router or under a name; repeat it for more", func(one string) error {
			if node, address, _ := strings.Cut(one, "="); node == "" || address == "" || strings.Contains(one, ",") {
				return errors.New("write it as <node-id>=<address>")
			}
			addresses = append(addresses, one)
			return nil
		})
		fs.BoolVar(&asJSON, "json", false, "print the node's answer as JSON, for a script")
		fs.StringVar(&confirm, "confirm", "", "name the node that keeps the company's data now to have it move; without it, only what that takes is said")
		fs.BoolVar(&now, "now", false, "don't have the three finish their agents' work first: what an agent is at is ended where it is")
		fs.BoolVar(&wait, "wait", false, "wait until the three keep the data, or nothing came of it")
	})
	switch {
	case err != nil:
		return err
	case first == "" || second == "":
		fmt.Fprintln(stderr, fleetGrowUsage)
		return errors.New("name the two nodes that are to keep the company's data beside the one that does")
	}
	query := url.Values{"with": {first + "," + second}, "port": {strconv.Itoa(port)}}
	if len(addresses) > 0 {
		query.Set("addresses", strings.Join(addresses, ","))
	}
	if confirm != "" {
		query.Set("confirm", confirm)
		if now {
			query.Set("now", "true")
		}
		return growStart(client, query, asJSON, wait, stdout, stderr)
	}
	var raw json.RawMessage
	if err := client.patiently(engine.FleetGrowthLookWait()+nodeRequestTimeout).get(context.Background(), "/fleet/growth?"+query.Encode(), &raw); err != nil {
		return err
	}
	var view growView
	if err := json.Unmarshal(raw, &view); err != nil {
		return fmt.Errorf("what it takes is not in the shape this build reads: %w", err)
	}
	if asJSON {
		if err := printAnswer(stdout, raw); err != nil {
			return err
		}
	} else if err := view.render(stdout); err != nil {
		return err
	}
	if !view.Ready {
		return errors.New(words.Count(len(view.Whys), "thing is", "things are") + " in the way")
	}
	return nil
}

// render says what speaks against it, or what it takes where nothing does.
func (v growView) render(w io.Writer) error {
	for _, why := range v.Whys {
		fmt.Fprintln(w, "-", why)
	}
	if !v.Ready {
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NODE\tREACHED AT")
	for _, s := range v.Servers {
		fmt.Fprintf(tw, "%s\t%s\n", s.Node, net.JoinHostPort(cmp.Or(s.Address, "?"), strconv.Itoa(v.Port)))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(w, "\nNothing is in the way.")
	for _, warning := range v.Warnings {
		fmt.Fprintln(w, "Warning:", warning)
	}
	fmt.Fprintf(w, "Nothing was done yet: to begin, run this again with -confirm %s.\n", v.Servers[0].Node)
	return nil
}

// growStart has the node begin what query names.
func growStart(client *nodeClient, query url.Values, asJSON, wait bool, stdout, stderr io.Writer) error {
	var raw json.RawMessage
	if err := client.patiently(engine.FleetGrowthLookWait()+nodeRequestTimeout).post(context.Background(), "/fleet/growth?"+query.Encode(), &raw); err != nil {
		return growUnanswered(err, stderr)
	}
	var says struct {
		Growth   growNow  `json:"growth"`
		Again    bool     `json:"again"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(raw, &says); err != nil {
		return fmt.Errorf("the node's answer is not in the shape this build reads: %w", err)
	}
	if asJSON {
		if err := printAnswer(stdout, raw); err != nil {
			return err
		}
	} else {
		fmt.Fprintln(stdout, says.Growth.doing())
		if says.Again {
			fmt.Fprintln(stdout, "That was under way already.")
		}
		for _, warning := range says.Warnings {
			fmt.Fprintln(stdout, "Warning:", warning)
		}
	}
	if !wait {
		return nil
	}
	return followFleetGrowth(context.Background(), client, says.Growth, followEvery, stdout)
}

// growUnanswered is err, said to leave open whether the node does it where no answer came.
func growUnanswered(err error, stderr io.Writer) error {
	var lost noAnswer
	if errors.As(err, &lost) {
		fmt.Fprintln(stderr, "No answer came, so whether that was kept is unknown. `crewlet fleet growth` says, and asking again is safe.")
	}
	return err
}

// followFleetGrowth says how far said is, a line each time that is something else, until it is over, and fails where nothing came of it. THE NODE
// IS DOWN FOR PART OF IT, and says so itself: only one that gives no answer at all, for as long as a node may take to come back, is given up.
func followFleetGrowth(ctx context.Context, client *nodeClient, said growNow, every time.Duration, stdout io.Writer) error {
	heard, last := time.Now(), said.doing()
	tick := time.NewTicker(every)
	defer tick.Stop()
	for !said.Step.Over() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		var fleet struct {
			Growth *growNow `json:"growth"`
		}
		err := client.get(ctx, "/fleet", &fleet)
		refused, answers := errors.AsType[*nodeRefusal](err)
		switch {
		case err != nil && !comesBack(err):
			return err
		case err != nil && !answers && time.Since(heard) > engine.NodeReturnWait():
			return fmt.Errorf("%s has given no answer for %s: %w\n  Look at that server's log", client.base,
				words.Count(int(engine.NodeReturnWait().Minutes()), "minute", "minutes"), err)
		case err != nil && !answers:
			continue
		case err != nil:
			heard = time.Now()
			if line := cmp.Or(refused.words.Detail, "it gives no answer yet"); line != last {
				last = line
				fmt.Fprintf(stdout, "%s: %s.\n", said.Keeper, strings.TrimSuffix(line, "."))
			}
			continue
		case fleet.Growth == nil || fleet.Growth.ID != said.ID:
			return errors.New("somebody began another growth meanwhile: `crewlet fleet growth` says how far that is")
		}
		heard, said = time.Now(), *fleet.Growth
		if line := said.doing(); line != last {
			last = line
			fmt.Fprintln(stdout, line)
		}
	}
	if said.Step == coord.FleetGrowthFailed {
		return errors.New("the company's data didn't move: " + said.Why)
	}
	return nil
}

// fleetGrowth is `crewlet fleet growth`.
func fleetGrowth(environ config.Source, args []string, stdout, stderr io.Writer) error {
	var asJSON, stop bool
	client, err := nodeClientFor(environ, args, "fleet growth", stderr, func(fs *flag.FlagSet) {
		fs.BoolVar(&stop, "stop", false, "call it off: what one server kept it goes on keeping alone. That can be done until it goes down")
		fs.BoolVar(&asJSON, "json", false, "print it as JSON, for a script")
	})
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if stop {
		if err = client.do(context.Background(), http.MethodDelete, "/fleet/growth", &raw); err != nil {
			return growUnanswered(err, stderr)
		}
	} else {
		var fleet struct {
			Growth json.RawMessage `json:"growth"`
		}
		if err = client.get(context.Background(), "/fleet", &fleet); err != nil {
			return err
		}
		raw = fleet.Growth
	}
	if asJSON {
		return printAnswer(stdout, raw)
	}
	var last *growNow
	if err = json.Unmarshal(raw, &last); err != nil {
		return fmt.Errorf("the node's answer is not in the shape this build reads: %w", err)
	}
	if last == nil {
		_, err = fmt.Fprintln(stdout, "Nobody has asked for the company's data to be kept on more servers.")
		return err
	}
	_, err = fmt.Fprintf(stdout, "%s %s asked for that on %s.\n", last.doing(), last.By, last.At.Local().Format("2006-01-02 at 15:04"))
	return err
}
