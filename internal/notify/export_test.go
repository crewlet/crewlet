package notify

import (
	"context"
	"maps"
)

// FollowReasons is the vocabulary a follow is held in, for the case that
// holds each word to what a follow record keeps.
var FollowReasons = followReasons

// Keep is the rule for which reason a follow holds, for the case that puts each
// pair to it.
var Keep = keep

// StatusRequestTimeout is the budget every indicator request runs under, for
// the cases that measure a teardown against it on a fake clock. A test
// spelling the number itself would be a second copy free to disagree.
const StatusRequestTimeout = statusRequestTimeout

// Replayed is closed once the first pass of the replay s's Start began has
// returned, nil before Start: what a case reads the replay's outcome behind,
// since Start returns without waiting for it.
func (s *Service) Replayed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.replaying == nil {
		return nil
	}
	return s.replaying.first
}

// ReplayNow runs one pass of the replay of the inbound group's unhandled
// deliveries on the caller's goroutine, with a memory of no earlier pass, as
// the goroutine Start begins runs its first: what a case holds a pass itself
// to, a panic it fails to contain included, which on that goroutine would end
// the test binary with no case to name.
func (s *Service) ReplayNow(ctx context.Context) { s.replayPass(ctx, newReplayMemory()) }

// ReplayPoll and ReplayRetry are how often a running replay asks whether its
// subject moved and the most it waits for a pass nothing asked for, for the
// cases that move a bubble's clock past them.
const (
	ReplayPoll  = replayPoll
	ReplayRetry = replayRetry
)

// Identities is every mapping in a namespace, external id to handle, and
// ExternalID the id kept for a seat there: the two directions of the identity
// map, for the cases that hold them to being exact inverses.
func (r *Registry) Identities(namespace string) map[string]string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return maps.Clone(r.external[namespace])
}

func (r *Registry) ExternalID(namespace, handle string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.reverse[namespace][handle]
}

// BoundText is what a wake carries of its text and the prompt around it, for the cases
// that put one of an exact weight to it.
var BoundText = boundText
