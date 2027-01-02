package engine

import (
	"context"
	"errors"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
)

// The email log, wired: its register entry, the company's two keys for email and the book of
// all emails over this node's rows. Every data node runs the log, with email on or off: the
// register runs every domain or none ([register]). emailfiles.go has the book on any node.

// emailRegistrations is the email domain's register entry, its Tier A ceiling
// `stream.email_log_max_bytes`.
//
// A strict, identity-claiming domain, registered last. No record on it wakes a seat, so it
// has no wake feed: what is due says so in its own row, and a mail server reads it.
func emailRegistrations() []registration {
	return []registration{{
		Domain: emaildomain.Domain{},
		NewApplier: func(s *stateLog) (statelog.Applier, error) {
			return emaildomain.NewApplier(s.emailMoves), nil
		},
		NewSeams: func(s *stateLog, spec statelog.StreamSpec, appendTo *jetstream.DomainLog,
			runner *statelog.Runner) (writeSeams, error) {

			rows, err := emaildomain.NewRows(s.estate().Reader(), spec)
			if err != nil {
				return writeSeams{}, err
			}
			fence := emaildomain.NewFence(s.estate().Reader(), s.nodeID)
			fence.Floor = s.floorOf(emaildomain.Domain{})
			fence.Ends = s.logEndsOf(emaildomain.Domain{}.Name(), appendTo, runner)
			fence.Committed = runner.Committed
			return writeSeams{Rows: rows, Fence: fence,
				Gates: emaildomain.NewGates(s.estate().Reader()), Evicted: fence.Evicted}, nil
		},
		Barrier:    emaildomain.EncodeBarrier,
		Trimmed:    emaildomain.EncodeTrimmed,
		Reads:      &statelog.ReadModel{PerSeatDay: emaildomain.LinearizableReadsPerSeatDay},
		Generation: emaildomain.GenerationRecord{},
		NewGate: func(_ *stateLog, _ *runningLog, publisher *statelog.Publisher) (gateWrite, error) {
			// No key: an eviction names a machine.
			w, err := emaildomain.NewGateWriter(publisher)
			if err != nil {
				return nil, err
			}
			return func(ctx context.Context, by iam.Principal, opID, node string,
				readmit bool, past []statelog.Position) (statelog.Result, error) {

				actor := iam.ActorFor(by)
				if readmit {
					return w.ReadmitNode(ctx, actor, opID, node, past...)
				}
				return w.EvictNode(ctx, actor, opID, node, past...)
			}, nil
		},
		OpsRetention: statelog.OpsRetention,
		// Not derived from the disk: the log grows with the emails the company's agents
		// get and send ([config.DefaultEmailLogMaxBytes]). Scaled down to its floor where
		// the broker is short, since a company that never turns email on runs it too.
		Ceiling: func(stream config.Stream, _ int64) domainCeiling {
			bytes, derived := stream.EmailMaxBytes()
			return domainCeiling{Bytes: bytes,
				Field: "stream.email_log_max_bytes", Explicit: !derived,
				Floor: config.EmailLogMaxBytesFloor, ScalesTo: config.EmailLogMaxBytesFloor}
		},
	}}
}

// runningEmailLog is this node's email log, or why it has none: a node without `data`.
func (e *Engine) runningEmailLog() (*runningLog, error) {
	s, err := e.stateLogOf()
	if err != nil {
		return nil, err
	}
	running := s.Domain(emaildomain.Domain{}.Name())
	if running == nil {
		return nil, errors.New("engine: the email log is not running on this node")
	}
	return running, nil
}

// EmailLogReader is this node's read authority over the email log, or nil on an engine with
// no core runtime.
func (e *Engine) EmailLogReader() *statelog.Reader {
	running, err := e.runningEmailLog()
	if err != nil {
		return nil
	}
	return running.reader
}

// emailRows is the book of all emails over this node's own rows, for its own calls and for those
// of other nodes ([Engine.estateBackend]), THE SAME ONE AT EVERY CALL: it decides its emails one
// after another, and two would race each other at the broker.
func (e *Engine) emailRows() (*emaildomain.Log, error) {
	running, err := e.runningEmailLog()
	if err != nil {
		return nil, err
	}
	b := &e.emailBooks
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.rows != nil {
		return b.rows, nil
	}
	b.rows, err = emaildomain.NewLog(emaildomain.Options{
		Publisher: running.publisher, Reader: running.reader, Keys: e.emailKeys, MakeKeys: e.makeEmailKeys,
		Clock: running.log.Clock, Room: e.roomForEmail,
		Limits: func(ctx context.Context) (book.Limits, error) { return e.emailLimits(ctx, running) },
	})
	return b.rows, err
}

// emailLimits are the limits one decision about an email is held to, read anew for each:
// the budgets as the settings have them now, and the log's own clock, which every server
// decides by whatever its own says. The room is asked for apart ([emaildomain.Options.Room]).
func (e *Engine) emailLimits(ctx context.Context, running *runningLog) (book.Limits, error) {
	company := e.Company()
	if company == nil {
		return book.Limits{}, errors.New("engine: there is no company whose limits an email could be held to")
	}
	s, err := e.stateLogOf()
	if err != nil {
		return book.Limits{}, err
	}
	if s.fleet != nil { // or no heartbeat looks
		if err = s.lostEmail.firstLook(ctx); err != nil {
			return book.Limits{}, err
		}
	}
	now, err := running.log.Clock(ctx)
	if err != nil {
		return book.Limits{}, err
	}
	caps := func(c config.EmailCeilings) (received, sent coord.Caps) { return c.Received, c.Sent }
	limits := book.Limits{Now: now, Domain: string(company.Config.Email.Domain),
		Agent: func(handle string) (coord.Caps, coord.Caps) {
			return caps(company.Config.SeatEmailCeilings(handle))
		},
		Agents: func() []string { return advisor.AgentHandles(company.Config) },
	}
	limits.Received, limits.Sent = caps(company.Config.EmailCeilings())
	for i, p := range period.Periods {
		limits.Windows[i] = period.At(p, now, company.Config.Location())
	}
	return limits, nil
}

// emailKeys are the company's two keys for email as they are: [emaildomain.ErrNoKeys] where it
// lacks one. EVERY QUESTION ASKS FOR THESE and makes none, since whoever asks has a few seconds.
func (e *Engine) emailKeys(ctx context.Context) (*emaildomain.Keys, error) {
	return e.holdEmailKeys(
		func() (string, error) { return e.presentEmailKey(ctx, emaildomain.ContentKeyName) },
		func() (string, error) { return e.presentEmailKey(ctx, emaildomain.LookupKeyName) })
}

// presentEmailKey is one of them, as the secret store has it.
func (e *Engine) presentEmailKey(ctx context.Context, name string) (string, error) {
	store, err := e.keyStore(name)
	if err != nil {
		return "", err
	}
	key, err := presentKey(ctx, store, name)
	if err == nil && key == "" {
		err = emaildomain.ErrNoKeys
	}
	return key, err
}

// makeEmailKeys is [Engine.emailKeys] for what makes those that are missing: a decision about an
// email, and the worker that has them there before ([Engine.keepEmailKeys]).
func (e *Engine) makeEmailKeys(ctx context.Context) (*emaildomain.Keys, error) {
	return e.holdEmailKeys(
		func() (string, error) {
			return e.companyKey(ctx, emaildomain.ContentKeyName, randomKey, e.mayMintEmailKey)
		},
		func() (string, error) {
			return e.companyKey(ctx, emaildomain.LookupKeyName, randomKey, e.mayMintEmailKey)
		})
}

// holdEmailKeys are the keys that this node holds, or else what content and lookup read, which it
// holds from then on: they never change while a company runs. A failure is not kept.
func (e *Engine) holdEmailKeys(content, lookup func() (string, error)) (*emaildomain.Keys, error) {
	if keys := e.emailKeysHeld.Load(); keys != nil {
		return keys, nil
	}
	sealsWith, err := content()
	if err != nil {
		return nil, err
	}
	findsBy, err := lookup()
	if err != nil {
		return nil, err
	}
	keys, err := emaildomain.NewKeys(sealsWith, findsBy)
	if err != nil {
		return nil, err
	}
	e.emailKeysHeld.Store(keys)
	return keys, nil
}

// mayMintEmailKey refuses to make a key over one somebody deleted: where the book holds
// anything, both keys were there once, and a new one opens and finds nothing of it.
func (e *Engine) mayMintEmailKey(ctx context.Context) error {
	running, err := e.runningEmailLog()
	if err != nil {
		return err
	}
	held, err := emaildomain.Holds(ctx, running.reader)
	if err != nil {
		return err
	}
	if held {
		return emaildomain.ErrKeyDeleted
	}
	return nil
}
