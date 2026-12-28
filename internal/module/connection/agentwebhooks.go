package connection

import (
	"context"
	"maps"
	"math/rand/v2"
	"slices"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// webhooksWithin bounds what a pass spends on the agents' own webhooks, however many they
// are. One is a look at the vendor and seldom a change, a second or two, so a hundred agents
// asked [agentsAtOnce] take less than half of it.
const webhooksWithin = 2 * time.Minute

// Finish has the module's program see to the webhook of each agent whose own address it
// registers, now that it can sign in as them ([seataccess.Finisher]).
//
// ONE AGENT'S KEEPS NO OTHER FROM ITS TURN. They are asked side by side, and in another
// order at every pass: of more than a pass has time for, those that hang would otherwise
// leave the same ones over each time.
func (s *session) Finish(ctx context.Context, works map[string]seataccess.Record) error {
	if s.base == "" || !s.Module.Webhook.Registers(module.AddressAgent) {
		return nil
	}
	if half, err := s.unfinished(ctx, s.read, s.sender); err != nil || half {
		return err
	}
	agents := slices.DeleteFunc(slices.Sorted(maps.Keys(works)), func(handle string) bool {
		return !s.On(handle) || !s.signsIn(handle, s.read)
	})
	if len(agents) == 0 {
		return nil
	}
	round, end := context.WithTimeout(ctx, ask.ShareOf(ctx, webhooksWithin))
	defer end()
	found := make([][]integration.Finding, len(agents))
	err := s.keeping(ctx, Pass{Asker: s.asker, Seal: s.seal}, func(keep ask.Keeper) error {
		var group errgroup.Group
		group.SetLimit(agentsAtOnce)
		for _, i := range rand.Perm(len(agents)) {
			group.Go(func() error {
				found[i] = s.unhookedOf(round, agents[i], keep)
				return nil
			})
		}
		return group.Wait()
	})
	if ctx.Err() != nil {
		return ctx.Err() // The whole pass is over, which says nothing of a webhook.
	}
	s.unhooked = slices.Concat(found...)
	return err
}

// unhookedOf is what stands in the way of an agent's own webhook. Whatever kept the answer
// away is that agent's too, where the same at the company's fails the pass.
func (s *session) unhookedOf(round context.Context, agent string, keep ask.Keeper) []integration.Finding {
	var found []integration.Finding
	err := round.Err()
	if err == nil {
		found, err = s.hooked(round, s.asker, agent, s.base, keep)
	}
	switch {
	case err == nil:
		return found
	case round.Err() != nil:
		return []integration.Finding{s.unsettled(agent, "this pass had no time left for it")}
	}
	return []integration.Finding{s.unsettled(agent, err.Error())}
}
