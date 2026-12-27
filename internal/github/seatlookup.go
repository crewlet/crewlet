package github

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
)

// SeatLookup reads a thread's participants through the agents' own apps.
//
// Fan-out needs one answer no payload carries: who has COMMENTED on this
// issue and who has REVIEWED this pull request. An agent's own app, already
// installed on its repositories with `issues:read` and `pull_requests:read`
// at every tier, answers it scoped to what that agent may see, so no shared
// organization token is needed.
//
// ANY INSTALLED SEAT ANSWERS FOR THE THREAD, and the first one that mints is
// taken: every app on one organization sees the same commenters, and trying
// the next seat on a refusal keeps the answer available mid-rollout, with
// some apps installed and others not.
type SeatLookup struct {
	// Opts is the same roster the reconcile runs on, captured when the
	// parser was built. An app created or installed later writes the
	// company document, which applies a revision and rebuilds the parser,
	// so the roster follows without a restart.
	Opts SeatAppOptions

	// Issuer is where each seat's token comes from: the process's own,
	// shared with every other reader of a seat's token, so the parser a
	// revision rebuilds starts with the tokens the last one held. Nil
	// gives this lookup one of its own.
	Issuer *Issuer

	own sync.Once
}

// ErrNoSeatCanRead reports a company whose agents can answer nothing yet.
var ErrNoSeatCanRead = errors.New(
	"github: no agent's app could read this repository: install an agent's app " +
		"on it, or a thread's other participants and a pull request's preview are " +
		"not read")

// issuer is the [Issuer] this lookup reads tokens through.
func (l *SeatLookup) issuer() *Issuer {
	l.own.Do(func() {
		if l.Issuer == nil {
			l.Issuer = &Issuer{}
		}
	})
	return l.Issuer
}

// token is a token for one seat good for [ToolTokenLife].
//
// CACHED by the issuer, because this is the inbound hot path: a busy
// repository produces a delivery per app per comment, and minting a token
// for each would spend one request per delivery to learn something that is
// valid for an hour. A seat whose mint GitHub refuses costs the same: the
// issuer holds the refusal for its wait ([Issuer.RetryWait]), so the next
// seat is asked without a request to learn the first one's answer again.
func (l *SeatLookup) token(ctx context.Context, seat SeatApp) (string, error) {
	minted, err := l.issuer().Token(ctx, l.Opts, seat, ToolTokenLife)
	if err != nil {
		return "", err
	}
	return minted.Token, nil
}

// Of implements [Participants].
func (l *SeatLookup) Of(
	ctx context.Context, owner, repo, kind string, number int,
) ([]string, error) {
	var people []string
	err := l.read(ctx, func(client *Client) error {
		var err error
		people, err = client.ParticipantsOf(ctx, owner, repo, kind, number)
		return err
	})
	return people, err
}

// read runs one read through the first agent's app that answers it: each
// installed seat's token in turn, the next asked when one cannot mint or its
// app does not cover the repository. THE ONE WALK, for every read the agents'
// apps make on the company's behalf (a thread's participants, a pull
// request's preview), so they cannot come to disagree about whose credential
// answers.
func (l *SeatLookup) read(ctx context.Context, fn func(*Client) error) error {
	var last error
	failed := func(err error) {
		if telling(err) >= telling(last) {
			last = err
		}
	}
	for _, seat := range l.Opts.Seats {
		if !Issuable(seat) {
			continue
		}
		token, err := l.token(ctx, seat)
		if err != nil {
			failed(err)
			continue
		}
		client, err := NewClient(ClientOptions{
			APIBase: l.Opts.APIBase, WebBase: l.Opts.WebBase, Token: token,
		})
		if err != nil {
			failed(err)
			continue
		}
		if err := fn(client); err != nil {
			// A SEAT WHOSE APP DOES NOT COVER THIS REPOSITORY answers
			// 404, which is indistinguishable from one that is not
			// there: a company can scope each agent to its own
			// repositories, so the next seat is the one to ask.
			failed(err)
			continue
		}
		return nil
	}
	if last != nil {
		return fmt.Errorf("%w: %w", ErrNoSeatCanRead, last)
	}
	return ErrNoSeatCanRead
}

// telling ranks what the apps asked answered, of which one is told. A LIMIT
// FIRST: the app at it may be the one that covers the repository, so nothing is
// known until it is over. Then a refusal: that app covers it, and lacks what
// somebody can give it.
func telling(err error) int {
	api, answered := errors.AsType[*APIError](err)
	switch {
	case answered && api.RateLimited:
		return 2
	case answered && api.Forbidden():
		return 1
	}
	return 0
}

// ErrUnknownSeat reports a handle the company's roster has no GitHub App
// seat for.
var ErrUnknownSeat = errors.New("github: no agent with its own GitHub App has this handle")

// ClientFor is a client acting as the ONE seat named handle, through that
// seat's own app: what an agent does on GitHub is done as that agent, never
// as whichever seat could. Unlike [SeatLookup.read] it asks no other seat when this one
// cannot act, because another app acting would be another agent acting.
//
// The token is [ToolTokenLife] good, from the lookup's issuer: build a client
// for each act rather than keep one.
func (l *SeatLookup) ClientFor(ctx context.Context, handle string) (*Client, error) {
	handle = strings.TrimSpace(handle)
	i := slices.IndexFunc(l.Opts.Seats, func(s SeatApp) bool { return s.Handle == handle })
	if i < 0 {
		return nil, fmt.Errorf("%w: %q: give the agent its own app on the GitHub "+
			"integration's Agents tab", ErrUnknownSeat, handle)
	}
	seat := l.Opts.Seats[i]
	switch {
	case seat.Off:
		return nil, fmt.Errorf("%w: %s: turn it back on from the GitHub integration's "+
			"Agents tab", ErrSeatOff, handle)
	case !Issuable(seat):
		return nil, fmt.Errorf("%w: %s: create and install its app from the GitHub "+
			"integration's Agents tab", ErrNotInstalled, handle)
	}
	token, err := l.token(ctx, seat)
	if err != nil {
		return nil, fmt.Errorf("github: issue %s's token: %w", handle, err)
	}
	return NewClient(ClientOptions{APIBase: l.Opts.APIBase, WebBase: l.Opts.WebBase, Token: token})
}
