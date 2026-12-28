package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// A credential that the vendor of a connected module issues an agent, on the
// [seatIssuer] contract (issued.go): one issuer for each value the module keeps for an
// agent with `issued`, which says how it is asked for and, with `answers`, what a no is.
// What else a program is issued stays in the program (ADR-0172).
// The connection's one caller fetches it ([call.Caller.Issue]), so a box is given what
// the agent's tool calls go out with. Its outcomes:
//   - SOMETHING IT IS ASKED FOR WITH IS MISSING ([module.Missing]): a person's step where
//     a person fills it in, and a wait where the sync makes it.
//   - NOT YET ([call.Early], [Engine.notYetAt]): the account is not made, or the vendor
//     says no to an agent who is not set up there yet. A wait nobody owes
//     ([errIssueSettling]).
//   - THE VENDOR'S CLEAR NO after that ([call.TakesAway]): the agent has it no longer.
//   - ALL ELSE is no answer, and asked again. An agent that is off is issued nothing.

// errModuleUnread is an issue that could not read what this node holds of the
// connection or of the agent there.
var errModuleUnread = errors.New("engine: what is known here of the agent at the connection could not be read")

// moduleSeatIssuer issues each agent the value keep of one connection.
type moduleSeatIssuer struct {
	engine *Engine
	of     *connection.Connection
	keep   string
}

// moduleIssuers are the issuers of c's connected modules. One whose module this node
// has not read has none: what it keeps is not known, and nothing can be asked of it.
func (e *Engine) moduleIssuers(c *Company) []seatIssuer {
	if c == nil || c.Config == nil {
		return nil
	}
	var out []seatIssuer
	for _, name := range c.Config.Connections() {
		of, err := connection.Of(c.Config, name)
		if err != nil || of.Module.Agent == nil {
			continue
		}
		for _, k := range of.Module.Agent.Keeps {
			if k.Issued != nil {
				out = append(out, moduleSeatIssuer{engine: e, of: of, keep: k.Name})
			}
		}
	}
	return out
}

func (m moduleSeatIssuer) kind() integration.Kind { return integration.Kind(m.of.Name) }

// variable is what the value would be sealed under if it were kept.
func (m moduleSeatIssuer) variable(c *Company, handle string) string {
	if c == nil || c.Org == nil || c.Org.AgentSeatByHandle(handle) == nil {
		return ""
	}
	return m.of.SecretName(m.keep, handle)
}

// issuing asks through the connection's caller, which reads what the agent and the
// company have stored itself, as each request is sent.
func (m moduleSeatIssuer) issuing(_ *Company, seat *org.Role, _ *config.Resolver) issueFunc {
	handle := seat.Handle()
	if !m.of.HasOwn(handle) {
		return nil
	}
	return func(ctx context.Context, life time.Duration) (issuedToken, error) {
		return m.issue(ctx, handle, life)
	}
}

func (m moduleSeatIssuer) issue(ctx context.Context, handle string, life time.Duration) (issuedToken, error) {
	running, err := m.engine.connection(m.of.Name)
	switch {
	case errors.Is(err, connection.ErrNone), err == nil && !running.Same(m.of):
		// ANOTHER REVISION RUNS HERE by now: whoever reads for that one is issued it.
		return issuedToken{}, fmt.Errorf("engine: %s is being changed: %w", m.of.Name, errIssueSettling)
	case err != nil:
		return issuedToken{}, fmt.Errorf("%w: %w", errModuleUnread, err)
	}
	if running.Module.Makes() {
		// NOTHING IS ASKED FOR AN ACCOUNT THAT IS NOT THERE. An agent that is on, whose
		// account is gone or was turned off, is the sync's to set up again.
		rec, unread := m.engine.moduleRecord(ctx, m.of.Name, handle)
		if unread != nil {
			return issuedToken{}, unread
		}
		if !rec.Held() || rec.Account.State == seataccess.AccountDisabled {
			return issuedToken{}, fmt.Errorf("engine: the agent's account at %s is being set up: %w", m.of.Name, errIssueSettling)
		}
	}
	by, err := m.engine.moduleSender(running)
	if err != nil {
		return issuedToken{}, err
	}
	held, err := by.caller.Issue(ctx, handle, m.keep, func(whole time.Duration) time.Duration {
		return livesFor(whole).ask(life)
	})
	switch {
	case call.Early(err):
		return issuedToken{}, fmt.Errorf("%w: %w", errIssueSettling, err)
	case err != nil:
		return issuedToken{}, err
	}
	return issuedToken{Token: held.Text, ExpiresAt: held.Ends,
		RenewAt: held.Ends.Add(-livesFor(held.Ends.Sub(held.From)).renewBefore)}, nil
}

// livesFor is the lives of a credential that lasts whole, which only its vendor's answer
// says: the hour the shared paths assume, or a shorter one's own, renewed with a third of
// it left. An AWS session of a quarter of an hour is asked for again with five minutes to
// go, as [awsLives] has it.
func livesFor(whole time.Duration) issuedLives {
	return issuedLives{lifetime: whole, renewBefore: min(defaultLives.renewBefore, whole/3)}
}

// moduleRecord is the ledger's record of the agent with handle at a connection, the zero
// one where it has none.
func (e *Engine) moduleRecord(ctx context.Context, name, handle string) (seataccess.Record, error) {
	ledger, err := e.SeatAccessLedger()
	if err != nil {
		return seataccess.Record{}, fmt.Errorf("%w: %w", errModuleUnread, err)
	}
	rec, _, err := ledger.SeatRecord(ctx, integration.Kind(name), handle)
	if err != nil {
		return seataccess.Record{}, fmt.Errorf("%w: %w", errModuleUnread, err)
	}
	return rec, nil
}

// notYetAt is a connection's [call.Options.NotYet]: whether its vendor is still applying
// a change to the agent, or, where the module says who an agent is, never said it of this
// one.
func (e *Engine) notYetAt(name string, of *module.Definition) func(ctx context.Context, agent string) (bool, error) {
	return func(ctx context.Context, agent string) (bool, error) {
		rec, err := e.moduleRecord(ctx, name, agent)
		if err != nil {
			return false, err
		}
		if s := rec.Lanes[seataccess.Lane(name)].Settling; s != nil && !s.Until.Passed(seataccess.SettleClock(e.FleetTime())) {
			return true, nil
		}
		return of.SaysWho() && !connection.Known(rec), nil
	}
}

// refusal is "" for what waits: the agent not set up there yet, and what it is asked for
// with not there. The latter is a person's to fill in, or else the sync's to make.
func (m moduleSeatIssuer) refusal(err error) (string, bool) {
	missing, lacks := errors.AsType[*module.Missing](err)
	switch {
	case errors.Is(err, errIssueSettling):
		return "", true
	case lacks:
		setting, _ := m.of.Module.Find(missing.Place)
		return "", setting == nil
	}
	return err.Error(), errors.Is(err, errModuleUnread) || call.Passes(err)
}

// withdrawn is [call.TakesAway].
func (moduleSeatIssuer) withdrawn(err error) bool { return call.TakesAway(err) }

func (m moduleSeatIssuer) words() issuedWords {
	app := m.of.Module.Title
	return issuedWords{
		source:  "the " + m.keep + " that " + app + " issues this agent",
		verb:    "issue",
		arrival: "the agent is set up at " + app,
		refused: "it is not issued until somebody repairs the connection to " + app + ", or the agent's part of it " +
			"on its Agents tab",
		// NOT "at the next attempt": a failure is held for a while ([call.Caller.Issue]).
		retried: app + " is asked for it again on the restart schedule",
	}
}
