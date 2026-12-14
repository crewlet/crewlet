package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// When a login installed from the command line happened.
//
// A login's install record orders it against a bundle another node installed
// ([harness.LoginInstall.Newer]), so it is stamped on the fleet's time: by the
// running node beside this command (GET /fleet/time), whose clock its beat
// measures against the data nodes'. This host's own clock is used only where no
// fleet runs at all, a stopped single node or no node, as on the quickstart's
// first login: there nothing else installs a login to order this one against.
// Once a node was reached, its refusal fails the command, never the host's own
// clock, which is the clock a misordered login came from.

// fleetTimeTries is how many times a stamp asks a node that answered its clock
// is not measured yet: once more, a beat later (its Retry-After), which covers a
// node that has just started and measures at its second beat. A node still
// unmeasured then has missed beats in a row, which its log says why, and a
// command waiting longer would only hide that.
const fleetTimeTries = 2

// routedStamp is [loginStamp] decided when the harness first stamps a login,
// so a command that installs none (an import of a bundle carrying its own
// record) decides no route and reaches no node.
type routedStamp struct {
	store  *companyStore
	stderr io.Writer
}

// Happened stamps through the route [loginStamp] picks.
func (r routedStamp) Happened(ctx context.Context) (fleettime.Happened, error) {
	stamp, err := loginStamp(r.store, r.stderr)
	if err != nil {
		return fleettime.Happened{}, err
	}
	return stamp.Happened(ctx)
}

// loginStamp is the clock a `crewlet llm` command installing a login stamps it
// on, chosen as the run's store route is ([routeSecretStore]): through -api
// when named; through this node's API while its engine runs; this host's own
// clock where there is no Tier A, or the node is the whole fleet and stopped.
// A node that is not (a seats node, a cluster member, a node on an external
// broker) is refused with its engine stopped, naming -api.
func loginStamp(s *companyStore, stderr io.Writer) (harness.Stamper, error) {
	if s == nil || (s.apiURL == "" && s.boot == nil) {
		return fleettime.New(nil, nil), nil
	}
	if s.apiURL != "" {
		return nodeStamp(s.environ, nil, s.apiURL, stderr)
	}
	boot := s.boot
	if boot.Store.Scratch {
		return nil, fmt.Errorf("%s: this node holds no data, so its clock is measured "+
			"against the fleet's only while it runs, and whether it runs cannot be read "+
			"off its scratch store. Pass -api naming a running node, with %s set, to stamp "+
			"the login on the fleet's time", s.command, apiTokenEnv)
	}
	if locked := probeNodeStore(boot); locked != nil {
		run := storeRun{command: s.command}
		return throughTheRunningNode(s.bootstrapPath, run, locked, func() (harness.Stamper, error) {
			c, err := newFleetTimeClient(s.environ, boot, "", stderr)
			if err != nil {
				return nil, err
			}
			c.locked, c.bootstrapPath, c.command = locked, s.bootstrapPath, s.command
			return c, nil
		})
	}
	if boot.BrokerKind() != placement.BrokerMember || boot.Stream.Cluster.Name != "" {
		return nil, fmt.Errorf("%s: %s's engine is stopped, and it is one node of a fleet, "+
			"so this host's clock is not the fleet's: another node orders this login against "+
			"its own by the fleet's time. Pass -api naming a running node, with %s set, or "+
			"start this node's engine and re-run", s.command, s.bootstrapPath, apiTokenEnv)
	}
	return fleettime.New(nil, nil), nil
}

// probeNodeStore asks boot's node database's lock ([store.Probe]): nil where
// nothing holds it, [store.ErrLocked] naming the holder where the engine (or
// another command) does. A database whose directory does not exist was never
// opened, which a node's first login (before its first start) meets.
func probeNodeStore(boot *config.Bootstrap) error {
	if _, err := os.Stat(filepath.Dir(boot.Store.Path)); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return store.Probe(boot.Store.Path)
}

// nodeStamp is [newFleetTimeClient] as a [harness.Stamper], nil where it fails.
func nodeStamp(environ config.Source, boot *config.Bootstrap, override string,
	stderr io.Writer) (harness.Stamper, error) {

	c, err := newFleetTimeClient(environ, boot, override, stderr)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// fleetTimeClient stamps through a running node's GET /fleet/time.
type fleetTimeClient struct {
	node   *nodeClient
	stderr io.Writer

	// locked is the node database's refusal where the stamp goes through
	// the node because the engine holds that database, which a failed stamp
	// names beside its own failure (as [companyStore.readFailure] does), with
	// the Tier A file and the command; nil where -api named the node.
	locked                 error
	bootstrapPath, command string
}

// newFleetTimeClient is a stamp through the node at override, or boot's own
// API, with the token CREWLET_API_TOKEN holds: the route is admin's, so a
// missing token is refused here rather than as a 401 from the node.
func newFleetTimeClient(environ config.Source, boot *config.Bootstrap, override string,
	stderr io.Writer) (*fleetTimeClient, error) {

	base, err := nodeBaseURL(boot, override, "the node's fleet time")
	if err != nil {
		return nil, err
	}
	token, err := nodeAPIToken(environ, "fleet time")
	if err != nil {
		return nil, err
	}
	// THE NODE'S OWN WAIT, and the request's ordinary bound past it.
	node := (&nodeClient{base: base, token: token}).patiently(api.FleetTimeWait + nodeRequestTimeout)
	return &fleetTimeClient{node: node, stderr: stderr}, nil
}

// Happened asks the node for an instant on the fleet's time, asking again
// once where the node answers that its clock is not measured yet.
func (c *fleetTimeClient) Happened(ctx context.Context) (fleettime.Happened, error) {
	h, err := c.ask(ctx)
	if err != nil && c.locked != nil {
		// BOTH FACTS: the holder may be another crewlet command rather than
		// the engine, and then the node's "connection refused" alone hides why.
		return fleettime.Happened{}, fmt.Errorf("%w\n\n%s's database is held by the "+
			"process named above. While that is its engine, %s stamps the login on "+
			"the fleet's time through its API, and it cannot: %w%s", c.locked,
			c.bootstrapPath, c.command, err, heldByACommand)
	}
	return h, err
}

// ask is [fleetTimeClient.Happened] before a failure names the lock.
func (c *fleetTimeClient) ask(ctx context.Context) (fleettime.Happened, error) {
	for try := 1; ; try++ {
		var answer api.FleetTimeAnswer
		err := c.node.get(ctx, "/fleet/time", &answer)
		var refusal *nodeRefusal
		switch {
		case err == nil && !answer.Happened.IsZero():
			return answer.Happened, nil
		case err == nil:
			return fleettime.Happened{}, fmt.Errorf("the node at %s answered no instant on the "+
				"fleet's time, so the login cannot be stamped", c.node.base)
		case !errors.As(err, &refusal) || refusal.Status != http.StatusServiceUnavailable ||
			refusal.RetryAfter <= 0:
			return fleettime.Happened{}, fmt.Errorf("stamping the login on the fleet's time "+
				"through the node at %s: %w", c.node.base, err)
		case try == fleetTimeTries:
			return fleettime.Happened{}, fmt.Errorf("stamping the login on the fleet's time "+
				"through the node at %s: %w\n\nIts clock is still not measured against the "+
				"fleet's, and its log says why (clock_unmeasured). Ask another node with -api, "+
				"or re-run once it is measured", c.node.base, err)
		default:
			fmt.Fprintf(c.stderr, "crewlet: %v\n  asking again in %s\n", err,
				statelog.SpokenWait(refusal.RetryAfter))
			if !sleepFor(ctx, refusal.RetryAfter) {
				return fleettime.Happened{}, ctx.Err()
			}
		}
	}
}
