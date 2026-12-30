package engine

import (
	"context"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// moduleAccounts is the lifetime of the watch that tells this node who each
// agent is at the apps the company connected ([notifications.accounts]).
//
// A sync signs in as the agent, on one node, and writes who that is in the seat
// access ledger; an event of the app may reach any node. So every node watches
// the ledger. Reading it at each event would ask the store for every agent's
// record, and a revision for each account would have every node apply the company.
type moduleAccounts struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// startModuleAccounts opens the watch and keeps it open until
// stopModuleAccounts. Until its first answer an app's events go back to the
// fleet ([notify.DeferUnreadAccounts]).
func (e *Engine) startModuleAccounts(ctx context.Context) {
	if e.backends == nil || e.backends.Fleet == nil {
		return
	}
	loopCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	e.accounts.cancel, e.accounts.done = cancel, make(chan struct{})
	go func() {
		defer close(e.accounts.done)
		e.watchModuleAccounts(loopCtx)
	}()
}

// stopModuleAccounts ends the watch and waits for it.
func (e *Engine) stopModuleAccounts() {
	if e.accounts.cancel == nil {
		return
	}
	e.accounts.cancel()
	<-e.accounts.done
}

// watchModuleAccounts keeps [notifications.accounts] as the ledger has it.
//
// EACH WATCH BEGINS WITH A WHOLE ANSWER, which takes the place of what this node
// knew: an account withdrawn while nobody listened shows by its absence alone.
func (e *Engine) watchModuleAccounts(ctx context.Context) {
	var whole notify.Accounts // the answer as it comes in, nil once it is in place
	watchRecords(ctx, "module_accounts",
		func(ctx context.Context) (<-chan coord.SeatAccessUpdate, error) {
			whole = notify.Accounts{}
			return e.backends.Fleet.WatchSeatAccess(ctx)
		},
		func(u coord.SeatAccessUpdate) bool {
			if u.Current {
				e.notify.rebuilding.Lock()
				defer e.notify.rebuilding.Unlock()
				e.notify.accounts, whole = whole, nil
				e.tellAccountsLocked("")
			}
			return u.Current
		},
		func(ctx context.Context, u coord.SeatAccessUpdate) {
			if _, builtIn := seataccess.Lookup(integration.Kind(u.Kind)); builtIn {
				return // it registers its agents itself, from what is sealed for them
			}
			account, held, err := signedInAs(u)
			if err != nil {
				log.WarnContext(ctx, "module_account_unread", "source", u.Kind, "handle", u.Handle, "error", err,
					"detail", "this node goes on with what it knew of this agent there, if anything")
				account, held = e.notify.accounts[u.Kind][u.Handle] // nothing but this watch writes them
			}
			if whole != nil {
				putAccount(whole, u, account, held)
				return
			}
			e.accountChanged(ctx, u, account, held)
		})
}

// accountChanged takes one agent's account into what this node knows. A sync
// writes every record at every pass, so most say nothing new.
func (e *Engine) accountChanged(ctx context.Context, u coord.SeatAccessUpdate, account notify.Account, held bool) {
	e.notify.rebuilding.Lock()
	defer e.notify.rebuilding.Unlock()
	before, was := e.notify.accounts[u.Kind][u.Handle]
	if was == held && before.Name == account.Name && before.On == account.On && before.Lost == account.Lost &&
		slices.Equal(before.IDs, account.IDs) {
		return
	}
	putAccount(e.notify.accounts, u, account, held)
	e.tellAccountsLocked(integration.Kind(u.Kind))
	log.InfoContext(ctx, "module_account_changed", "source", u.Kind, "handle", u.Handle, "known", held)
}

// tellAccountsLocked tells the live registry who the agents are, and only then has what
// the connection changed offers read again, which a module may do as them; "" is every
// connection. The caller holds [notifications.rebuilding], so no rebuild beside it
// brings back others.
func (e *Engine) tellAccountsLocked(changed integration.Kind) {
	if reg := e.Registry(); reg != nil {
		reg.SetAccounts(e.notify.accounts)
	}
	e.offers.accountsChanged(changed)
}

// signedInAs is who a record says its agent is, false where nobody has said.
func signedInAs(u coord.SeatAccessUpdate) (notify.Account, bool, error) {
	if u.Value == nil {
		return notify.Account{}, false, nil
	}
	rec, err := seataccess.DecodeRecord(integration.Kind(u.Kind), u.Handle, u.Value)
	if err != nil {
		return notify.Account{}, false, err
	}
	ids, name, held := connection.Account(rec)
	on, lost := connection.On(rec, u.Kind)
	return notify.Account{IDs: ids, Name: name, On: on, Lost: lost}, held, nil
}

func putAccount(all notify.Accounts, u coord.SeatAccessUpdate, account notify.Account, held bool) {
	if !held {
		delete(all[u.Kind], u.Handle)
		return
	}
	if all[u.Kind] == nil {
		all[u.Kind] = map[string]notify.Account{}
	}
	all[u.Kind][u.Handle] = account
}
