package configapi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
)

// Statuses is where the fleet records what became of each connection
// ([coord.Integrations]): whether somebody asked to disconnect it among the
// rest.
type Statuses interface {
	DeleteIntegrationStatus(ctx context.Context, kind string) error
}

// StatusKeptError refuses a write that makes a connection whose name still has
// the status of one that ended, which could not be taken away. Nothing was
// stored.
type StatusKeptError struct {
	Connection string
	Err        error
}

func (e *StatusKeptError) Error() string {
	return fmt.Sprintf("configapi: connect %s: take the status of an earlier connection of that name away: %v",
		e.Connection, e.Err)
}

func (e *StatusKeptError) Unwrap() error { return e.Err }

// RefuseStatusKept answers a write refused as [StatusKeptError], with extra
// beside it, and reports whether err is one.
func RefuseStatusKept(w http.ResponseWriter, err error, extra httpjson.Detail) bool {
	var kept *StatusKeptError
	if !errors.As(err, &kept) {
		return false
	}
	body := httpjson.Detail{"detail": "Crewlet couldn't clear what it had recorded of an earlier connection named " +
		kept.Connection + ", so it was not connected. Try again in a moment."}
	maps.Copy(body, extra)
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, authz.RetryUndecidedSeconds, body)
	return true
}

// StartConnections takes away what is recorded under the name of each
// connection next makes, BEFORE the fleet runs it in prior's place, which is
// nil for a company before the first: whatever is there is of one that ended
// ([config.Company.Continues]), and a disconnect asked of that one would take
// the new one away. Every way to connect comes here: the form's and the
// document's ([Service.commit]), and a change made with every node stopped, as
// a node boots with it. Where it can't be taken away next is not activated: a
// store that is slow to answer is just where the old status would be acted on.
func StartConnections(ctx context.Context, statuses Statuses, prior, next *config.Company) error {
	for _, name := range next.ConnectionNames() {
		if next.Continues(prior, name) {
			continue
		}
		if err := statuses.DeleteIntegrationStatus(ctx, name); err != nil {
			return &StatusKeptError{Connection: name, Err: err}
		}
	}
	return nil
}

// endConnections takes away the status of each connection p ended, so that
// nothing goes on reporting it. A pass that is running there does not write it
// back ([integration.ErrMoved]). Best effort: the connection is gone, and the
// reconcile loop forgets the status of one that is.
func (s *Service) endConnections(ctx context.Context, p *prepared) {
	left := p.company.ConnectionNames()
	for _, name := range p.prior.ConnectionNames() {
		if slices.Contains(left, name) {
			continue
		}
		if err := s.statuses.DeleteIntegrationStatus(ctx, name); err != nil {
			log.WarnContext(ctx, "config_connection_status_kept", "integration", name, "error", err,
				"detail", "the connection is gone; the reconcile loop takes its status away")
		}
	}
}
