// Package remotetest is a reference box service: the remote box protocol
// (internal/boxproto) served over any sandbox backend, so the engine's remote
// backend is certified by the same suites as its own boxes, and a service's
// author reads one complete implementation of every route. The routes of one
// box are internal/boxserve's, shared with the helper inside a kubernetes box.
//
// It is a reference, not a product: it keeps its boxes in memory, maps the
// protocol's fixed home onto the backing box's own, and removes a box whose
// lease lapsed only when asked ([Service.Expire]), since a test decides by a
// signal and never by time passing.
package remotetest

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/boxproto"
	"github.com/crewlet/crewlet/internal/boxserve"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// Service serves the protocol over Backend.
type Service struct {
	// Backend makes and drives the boxes the service answers for.
	Backend sandbox.Provider
	// Placement is the cell Backend makes its boxes in.
	Placement sandbox.Placement
	// Accounts names the account each bearer token authenticates. A box
	// belongs to the account whose token made it: every other account is
	// told it is gone, and lists only its own.
	Accounts map[string]string
	// Suspended are accounts whose tokens are known and refused (403).
	Suspended map[string]bool
	// Versions are the protocol versions [boxproto.RouteService] answers;
	// nil answers [boxproto.Version].
	Versions []string
	// Now is the service's clock for leases; nil is time.Now.
	Now func() time.Time

	mu    sync.Mutex
	boxes map[string]*held
	full  bool
}

// held is one box the service made, and the account that made it.
type held struct {
	*boxserve.Box
	account string
}

// accountKey carries the authenticated account on a request's context.
type accountKey struct{}

func accountOf(r *http.Request) string { s, _ := r.Context().Value(accountKey{}).(string); return s }

// Handler is the service's routes.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	routes := boxserve.BoxRoutes(s.lookup)
	routes[boxproto.RouteService] = boxserve.ServiceRoute(s.Versions)
	routes[boxproto.RouteCreate] = s.create
	routes[boxproto.RouteList] = s.list
	routes[boxproto.RouteRemove] = s.remove
	for _, route := range boxproto.Routes {
		mux.HandleFunc(route, s.authorized(routes[route]))
	}
	return mux
}

// SetFull makes every create answer [boxproto.CodeAtCapacity] while full.
func (s *Service) SetFull(full bool) {
	s.mu.Lock()
	s.full = full
	s.mu.Unlock()
}

// Expire removes every box whose lease lapsed by the service's clock, and
// answers the ids it removed. A box whose backend did not remove it is kept,
// for the next pass to try again.
func (s *Service) Expire(ctx context.Context) []string {
	s.mu.Lock()
	var lapsed []*held
	for _, b := range s.boxes {
		if b.Lapsed() {
			lapsed = append(lapsed, b)
		}
	}
	s.mu.Unlock()
	var removed []string
	for _, b := range lapsed {
		if b.Remove(context.WithoutCancel(ctx)) == nil {
			id := b.Meta().ID
			s.forget(id)
			removed = append(removed, id)
		}
	}
	return removed
}

// Remove removes a box from behind the engine's back, as a service's own
// operator may: the engine finds it gone at its next request.
func (s *Service) Remove(ctx context.Context, id string) error {
	if err := s.Backend.Kill(ctx, id); err != nil {
		return err
	}
	s.forget(id)
	return nil
}

func (s *Service) forget(id string) {
	s.mu.Lock()
	delete(s.boxes, id)
	s.mu.Unlock()
}

func (s *Service) authorized(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		account := ""
		for token, named := range s.Accounts {
			if got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(token)) == 1 {
				account = named
			}
		}
		switch {
		case account == "":
			boxserve.Refuse(w, boxproto.ProblemBody{Code: boxproto.CodeUnauthorized, Message: "no token this service knows"})
			return
		case s.Suspended[account]:
			boxserve.Refuse(w, boxproto.ProblemBody{Code: boxproto.CodeForbidden, Message: "this account is suspended"})
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), accountKey{}, account)))
	}
}

func (s *Service) create(w http.ResponseWriter, r *http.Request) {
	var req boxproto.CreateBox
	if !boxserve.Decode(w, r, &req) {
		return
	}
	if err := boxserve.Validate(req); err != nil {
		boxserve.Fail(w, err)
		return
	}
	s.mu.Lock()
	full := s.full
	s.mu.Unlock()
	if full {
		boxserve.Refuse(w, boxproto.ProblemBody{Code: boxproto.CodeAtCapacity, Message: "the service makes no more boxes now"})
		return
	}
	made, err := s.Backend.Create(r.Context(), sandbox.Spec{
		Placement: s.Placement, Harness: req.Harness, TurnID: req.Turn, Check: req.Check, Env: req.Env,
	})
	if err != nil {
		boxserve.Fail(w, err)
		return
	}
	b := &held{Box: boxserve.NewBox(s.Backend, made, made.ID(), req, s.Now), account: accountOf(r)}
	s.mu.Lock()
	if s.boxes == nil {
		s.boxes = map[string]*held{}
	}
	s.boxes[made.ID()] = b
	s.mu.Unlock()
	boxserve.Answer(w, http.StatusCreated, b.Meta())
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	owner := r.URL.Query().Get(boxproto.ParamOwner)
	s.mu.Lock()
	out := boxproto.BoxList{Boxes: []boxproto.Box{}}
	for _, b := range s.boxes {
		if meta := b.Meta(); b.account == accountOf(r) && (owner == "" || meta.Owner == owner) {
			out.Boxes = append(out.Boxes, meta)
		}
	}
	s.mu.Unlock()
	boxserve.Answer(w, http.StatusOK, out)
}

// Backing is the backend's box the service answers for as id, so a test can
// edit its files where they are, as a writer inside the box does.
func (s *Service) Backing(id string) (sandbox.Sandbox, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.boxes[id]
	if !ok {
		return nil, false
	}
	return b.Sandbox, true
}

// lookup is the request's box, gone to every account but the one that made it.
func (s *Service) lookup(w http.ResponseWriter, r *http.Request) (*boxserve.Box, bool) {
	s.mu.Lock()
	b, ok := s.boxes[r.PathValue("box")]
	s.mu.Unlock()
	if !ok || b.account != accountOf(r) {
		boxserve.Refuse(w, boxproto.ProblemBody{Code: boxproto.CodeBoxGone, Message: "no such box"})
		return nil, false
	}
	return b.Box, true
}

func (s *Service) remove(w http.ResponseWriter, r *http.Request) {
	b, ok := s.lookup(w, r)
	if !ok {
		return
	}
	if err := s.Remove(r.Context(), b.Meta().ID); err != nil {
		boxserve.Fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
