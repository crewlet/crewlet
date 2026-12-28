package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// `crewlet fleet restart`, `drain`, `stop` and `start`: one node told to finish its work and
// come back, to finish it and take no more, to finish it, go down and stay so, or to start its
// engine, which is down, now. Any node takes the order for any other, so -api names whichever
// this machine reaches (internal/engine/fleetnodes.go).
//
// THE NODE ID IS TYPED ONCE and sent as its own confirmation: what `?confirm=` guards
// against is a slip on a list of nodes, and there is none here.

// fleetNodesUsage is the four commands' usage.
const fleetNodesUsage = "usage: crewlet fleet restart <node-id> [<config.yaml>] [-mode MODE] [-now] [-force] [-wait] [-api URL]\n" +
	"       crewlet fleet drain <node-id> [<config.yaml>] [-now] [-force] [-wait] [-api URL]\n" +
	"       crewlet fleet stop <node-id> [<config.yaml>] [-now] [-force] [-wait] [-api URL]\n" +
	"       crewlet fleet start <node-id> [<config.yaml>] [-mode MODE] [-wait] [-api URL]"

// awayNodeView is a node that takes no work, as `GET /fleet`, `GET /fleet/broker` and an
// order answer it: a shape of this command's own, for [brokerView]'s reason.
type awayNodeView struct {
	Node     string           `json:"node"`
	Peer     string           `json:"peer"`
	Reason   coord.AwayReason `json:"reason"`
	State    coord.AwayState  `json:"state"`
	By       string           `json:"by"`
	InFlight int              `json:"in_flight"`
	Waits    string           `json:"waits"`
	Overdue  bool             `json:"overdue"`
	Warning  string           `json:"warning"`
	Failed   *struct {
		Error   string    `json:"error"`
		Tries   int       `json:"tries"`
		NextTry time.Time `json:"next_try"`
	} `json:"failed"`
}

// cantRun reports whether what is known of the node's engine is that it failed.
func (a awayNodeView) cantRun() bool { return a.Failed != nil && a.State != coord.AwayStarting }

// did reports whether the node has done what op told it, by what it says of itself: one that was
// to come back says no more once it is.
func (a awayNodeView) did(op engine.NodeOp) bool {
	return op == engine.NodeDrain && a.Reason == coord.AwayDrain && a.State == coord.AwayDrained ||
		op == engine.NodeStop && a.State == coord.AwayStopped
}

// staysAway reports whether nothing is known that has the node back soon.
func (a awayNodeView) staysAway() bool {
	return a.Overdue || a.cantRun() || a.State == coord.AwayStopped
}

// why is what keeps a node from being back, as far as anybody knows, and whether it is still
// started again.
func (a awayNodeView) why() string {
	next := "What runs the node starts it again."
	switch {
	case a.State == coord.AwayStopped && a.Overdue:
		return a.By + " stopped it, and nothing there answers any longer: start its service, or its machine"
	case a.State == coord.AwayStopped:
		return a.By + " stopped it, and `crewlet fleet start " + a.Node + "` has it started"
	case !a.cantRun():
		return "look at its machine and at its log"
	case a.Overdue:
		next = "Nothing answers for the node any longer: look at its machine."
	case !a.Failed.NextTry.IsZero():
		next = fmt.Sprintf("It is started again at %s, or at once by `crewlet fleet start %s`.",
			a.Failed.NextTry.Local().Format(time.TimeOnly), a.Node)
	}
	return fmt.Sprintf("%s\n\nIt has failed %s. %s", a.Failed.Error, words.Count(a.Failed.Tries, "time", "times"), next)
}

// doing is what the node is doing, after its name.
func (a awayNodeView) doing() string {
	reason, known := map[coord.AwayReason]string{coord.AwayRestart: "is restarting",
		coord.AwayDrain: "is draining", coord.AwayStop: "is stopping", coord.AwayStart: "is starting"}[a.Reason]
	if !known {
		reason = "is away (" + string(a.Reason) + ")"
	}
	switch {
	case a.State == coord.AwayStopped:
		return "is stopped"
	case a.Overdue:
		return "was to be back by now and isn't"
	case a.cantRun():
		return "can't run its engine"
	case a.State == coord.AwayDraining && a.InFlight > 0:
		return fmt.Sprintf("%s (%d still running)", reason, a.InFlight)
	case a.State == coord.AwayDrained && a.Reason == coord.AwayDrain:
		return "is drained"
	case a.State == coord.AwayWaiting && a.Waits != "":
		return reason + " (waiting: " + a.Waits + ")"
	case a.State == coord.AwayGone:
		return reason + " (down now)"
	case a.State == coord.AwayStarting:
		return "is starting"
	case a.State == coord.AwayJoining:
		return "is about to take work again"
	}
	return reason
}

// warns prints what the node's next start can cost, where that isn't what was said before.
func (a awayNodeView) warns(stdout io.Writer, before string) {
	if a.Warning != "" && a.Warning != before {
		fmt.Fprintf(stdout, "Warning: %s.\n", a.Warning)
	}
}

// orderFlags is what is said of the flags of each order, empty for one that the order doesn't
// have: a mode is what a node starts in, and nothing holds a start up.
var orderFlags = map[engine.NodeOp]struct{ noMode, now, force, wait string }{
	engine.NodeRestart: {
		noMode: "what its own command line says",
		now:    "each turn is ended where it is and run again by the seat's next holder",
		force: "another node is away, the fleet's broker needs this one, its copies of some streams may be the last " +
			"whole ones, or it wouldn't start again",
		wait: "it is back",
	},
	engine.NodeDrain: {
		now:   "each turn is ended where it is and run again by the seat's next holder",
		force: "another node is away",
		wait:  "it is drained",
	},
	engine.NodeStop: {
		now: "each turn is ended where it is, and so is what an agent runs in a box there, and run again by " +
			"the seat's next holder",
		force: "another node is away, or the fleet's broker or the company needs this one",
		wait:  "it is stopped",
	},
	engine.NodeStart: {noMode: "what it was last asked for, and after a stop what its own command line says",
		wait: "it is back"},
}

// fleetOrder is `crewlet fleet` and op.
func fleetOrder(environ config.Source, op engine.NodeOp, args []string, stdout, stderr io.Writer) error {
	node, rest := splitSubject(args)
	var mode string
	var now, force, wait bool
	client, err := nodeClientFor(environ, rest, "fleet "+string(op), stderr, func(fs *flag.FlagSet) {
		says := orderFlags[op]
		if says.noMode != "" {
			fs.StringVar(&mode, "mode", "", "what the node's next start runs as, for that start "+
				"alone: "+words.Or(statelog.MaintenanceModes)+" (default: "+says.noMode+")")
		}
		if says.now != "" {
			fs.BoolVar(&now, "now", false, "don't wait for the work it runs: "+says.now)
		}
		if says.force != "" {
			fs.BoolVar(&force, "force", false, "go although "+says.force)
		}
		fs.BoolVar(&wait, "wait", false, "wait until "+says.wait)
	})
	if err != nil {
		return err
	}
	if node == "" {
		fmt.Fprintln(stderr, fleetNodesUsage)
		return errUnnamedNode
	}
	query := url.Values{"confirm": {node}}
	if mode != "" {
		query.Set("mode", mode)
	}
	for name, set := range map[string]bool{"now": now, "force": force} {
		if set {
			query.Set(name, "true")
		}
	}
	var says awayNodeView
	err = client.patiently(engine.NodeOrderWait()+nodeRequestTimeout).post(context.Background(),
		"/fleet/"+string(op)+"/"+url.PathEscape(node)+"?"+query.Encode(), &says)
	if err != nil {
		if refused, _ := errors.AsType[*nodeRefusal](err); refused != nil && mode == "" &&
			refused.Code == string(httpjson.CodeNodeRunning) {
			fmt.Fprintf(stdout, "%s runs already.\n", node) // Which is all that was asked for.
			return nil
		}
		var lost noAnswer
		if errors.As(err, &lost) {
			fmt.Fprintf(stderr, "No answer came, so whether %s does it is unknown. Asking again is safe: "+
				"a node that does it already goes on.\n", node)
		}
		return err
	}
	fmt.Fprintf(stdout, "%s %s.\n", node, says.doing())
	says.warns(stdout, "")
	if !wait {
		return nil
	}
	return followOrder(context.Background(), client, op, says, followEvery, stdout)
}

// fleetView is GET /fleet's answer as -wait reads it: who runs, and who takes no work.
type fleetView struct {
	Nodes []fleetNodeView `json:"nodes"`
	Away  []awayNodeView  `json:"away"`
}

type fleetNodeView struct {
	ID string `json:"id"`
}

// followEvery is how often -wait asks: a restart takes tens of seconds at best, and one
// asking is a few reads of the coordination store.
const followEvery = 2 * time.Second

// followOrder says what the node says of itself until it has done what it was told, and
// fails where it won't.
//
// NO ANSWER ISN'T THE END OF IT, since the node asked may be the one that goes. It is once nothing
// has answered for as long as a restart may take, and at once where the engine is said to be down
// otherwise, by what answers for the node or by the rest of the fleet: one that can't run is tried
// again, but whoever waits has to know.
func followOrder(ctx context.Context, client *nodeClient, op engine.NodeOp, said awayNodeView,
	every time.Duration, stdout io.Writer) error {

	node, heard, silent := said.Node, time.Now(), false
	tick := time.NewTicker(every)
	defer tick.Stop()
	for !said.did(op) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		var fleet fleetView
		if err := client.get(ctx, "/fleet", &fleet); err != nil {
			if client.movesOn(ctx, node, err) {
				continue
			}
			refused, _ := errors.AsType[*nodeRefusal](err)
			switch {
			case refused != nil && refused.Code == string(httpjson.CodeEngineStopped) &&
				refused.Node == node && op == engine.NodeStop:
				fmt.Fprintf(stdout, "%s is stopped.\n", node)
				return nil
			case refused != nil && refused.Code == string(httpjson.CodeEngineStopped):
				return errors.New(withRefusalDetail(client.base+" says that it is stopped", refused.words))
			case refused != nil && refused.Code == string(httpjson.CodeEngineFailed):
				return errors.New(withRefusalDetail(client.base+" says that its engine can't run", refused.words))
			case !comesBack(err):
				return err
			case time.Since(heard) > engine.NodeReturnWait():
				return fmt.Errorf("no word of %s has come for %s: %w\n  Ask the node itself, at its own address (-api)", node,
					words.Count(int(engine.NodeReturnWait().Minutes()), "minute", "minutes"), err)
			}
			if !silent {
				silent = true
				fmt.Fprintln(stdout, noWord(client.base, node, refused))
			}
			continue
		}
		heard, silent = time.Now(), false
		at := slices.IndexFunc(fleet.Away, func(a awayNodeView) bool { return a.Node == node })
		runs := slices.Contains(fleet.Nodes, fleetNodeView{ID: node})
		switch {
		case at >= 0 && !fleet.Away[at].did(op) && fleet.Away[at].staysAway():
			return fmt.Errorf("%s %s: %s", node, fleet.Away[at].doing(), fleet.Away[at].why())
		case at >= 0:
			says := fleet.Away[at]
			if says.doing() != said.doing() {
				fmt.Fprintf(stdout, "%s %s.\n", node, says.doing())
			}
			says.warns(stdout, said.Warning)
			said = says
		case !runs:
			return fmt.Errorf("%s isn't running: what runs it stopped it", node)
		case op == engine.NodeDrain || op == engine.NodeStop:
			return fmt.Errorf("%s takes work again: it was restarted", node)
		default:
			fmt.Fprintf(stdout, "%s is back.\n", node)
			return nil
		}
	}
	return nil
}

// noWord says that base has no word of node now, with its reason where it answers: a node that
// can't reach the fleet has none of any other, as once one that the broker needs was stopped.
func noWord(base, node string, refused *nodeRefusal) string {
	if refused == nil {
		return base + " doesn't answer now. It is asked again until it does."
	}
	return withRefusalDetail(base+" has no word of "+node+" now. It is asked again until it does.", refused.words)
}

// comesBack reports whether err is what a node says, or doesn't, while it restarts:
// nothing answers, or one that is still starting refuses for now.
func comesBack(err error) bool {
	var lost noAnswer
	var refused *nodeRefusal
	return errors.As(err, &lost) || errors.As(err, &refused) && refused.Status == http.StatusServiceUnavailable
}
