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

// `crewlet fleet restart`, `drain` and `start`: one node told to finish its work and come
// back, to finish it and take no more, or to start its engine, which can't run, now. Any
// node takes the order for any other, so -api names whichever this machine reaches
// (internal/engine/fleetnodes.go).
//
// THE NODE ID IS TYPED ONCE and sent as its own confirmation: what `?confirm=` guards
// against is a slip on a list of nodes, and there is none here.

// fleetNodesUsage is the three commands' usage.
const fleetNodesUsage = "usage: crewlet fleet restart <node-id> [<config.yaml>] [-mode MODE] [-now] [-force] [-wait] [-api URL]\n" +
	"       crewlet fleet drain <node-id> [<config.yaml>] [-now] [-force] [-wait] [-api URL]\n" +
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
	Failed   *struct {
		Error   string    `json:"error"`
		Tries   int       `json:"tries"`
		NextTry time.Time `json:"next_try"`
	} `json:"failed"`
}

// cantRun reports whether what is known of the node's engine is that it failed.
func (a awayNodeView) cantRun() bool { return a.Failed != nil && a.State != coord.AwayStarting }

// why is what keeps a node from being back, as far as anybody knows, and whether it is still
// started again.
func (a awayNodeView) why() string {
	next := "What runs the node starts it again."
	switch {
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

// fleetOrder is `crewlet fleet` and op.
func fleetOrder(environ config.Source, op engine.NodeOp, args []string, stdout, stderr io.Writer) error {
	node, rest := splitSubject(args)
	var mode string
	var now, force, wait bool
	client, err := nodeClientFor(environ, rest, "fleet "+string(op), stderr, func(fs *flag.FlagSet) {
		until := "wait until it is drained"
		if op != engine.NodeDrain {
			until = "wait until it is back"
			unnamed := "what its own command line says"
			if op == engine.NodeStart {
				unnamed = "what it was last asked for"
			}
			fs.StringVar(&mode, "mode", "", "what the node's next start runs as, for that start "+
				"alone: "+words.Or(statelog.MaintenanceModes)+" (default: "+unnamed+")")
		}
		if op != engine.NodeStart { // Which nothing holds up.
			fs.BoolVar(&now, "now", false, "don't wait for the work it runs: each turn is ended where it is "+
				"and run again by the seat's next holder")
			fs.BoolVar(&force, "force", false, "go although another node is away, the fleet's broker needs "+
				"this one, or it wouldn't start again")
		}
		fs.BoolVar(&wait, "wait", false, until)
	})
	if err != nil {
		return err
	}
	if node == "" {
		fmt.Fprintln(stderr, fleetNodesUsage)
		return errors.New("name the node: `crewlet fleet broker list` and the dashboard's Settings › Nodes list them")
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
// NO ANSWER ISN'T THE END OF IT, since the node asked may be the one that restarts. It is
// once nothing has answered for as long as a restart may take, and at once where the node is
// said to be one whose engine can't run, by what answers for it or by the rest of the fleet:
// it is tried again, but whoever waits has to know.
func followOrder(ctx context.Context, client *nodeClient, op engine.NodeOp, said awayNodeView,
	every time.Duration, stdout io.Writer) error {

	node, heard, silent := said.Node, time.Now(), false
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		var fleet fleetView
		if err := client.get(ctx, "/fleet", &fleet); err != nil {
			refused, _ := errors.AsType[*nodeRefusal](err)
			switch {
			case refused != nil && refused.Code == string(httpjson.CodeEngineFailed):
				return errors.New(withRefusalDetail(client.base+" says that its engine can't run", refused.words))
			case !comesBack(err) || time.Since(heard) > engine.NodeReturnWait():
				return err
			}
			if !silent {
				silent = true
				fmt.Fprintf(stdout, "%s doesn't answer now. It is asked again until it does.\n", client.base)
			}
			continue
		}
		heard, silent = time.Now(), false
		at := slices.IndexFunc(fleet.Away, func(a awayNodeView) bool { return a.Node == node })
		runs := slices.Contains(fleet.Nodes, fleetNodeView{ID: node})
		switch {
		case at >= 0 && (fleet.Away[at].Overdue || fleet.Away[at].cantRun()):
			return fmt.Errorf("%s %s: %s", node, fleet.Away[at].doing(), fleet.Away[at].why())
		case at >= 0:
			says := fleet.Away[at]
			if says.doing() != said.doing() {
				fmt.Fprintf(stdout, "%s %s.\n", node, says.doing())
			}
			if said = says; op == engine.NodeDrain && says.Reason == coord.AwayDrain && says.State == coord.AwayDrained {
				return nil
			}
		case !runs:
			return fmt.Errorf("%s isn't running: what runs it stopped it", node)
		case op == engine.NodeDrain:
			return fmt.Errorf("%s takes work again: it was restarted", node)
		default:
			fmt.Fprintf(stdout, "%s is back.\n", node)
			return nil
		}
	}
}

// comesBack reports whether err is what a node says, or doesn't, while it restarts:
// nothing answers, or one that is still starting refuses for now.
func comesBack(err error) bool {
	var lost noAnswer
	var refused *nodeRefusal
	return errors.As(err, &lost) || errors.As(err, &refused) && refused.Status == http.StatusServiceUnavailable
}
