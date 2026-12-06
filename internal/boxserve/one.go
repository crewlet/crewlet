package boxserve

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/boxproto"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// One serves the one box a kubernetes box's pod was made for (ADR-0192): made
// when the helper starts, answered under the pod's name, and ended when the
// engine removes it or stops touching it. Once it ended every route answers
// it gone, and [One.Done] is closed so the helper exits and its pod stops.
type One struct {
	box   *Box
	token string
	usage func() *boxproto.Usage

	end  sync.Once
	done chan struct{}
}

// OneOptions are a helper's own seams, each zero for its default.
type OneOptions struct {
	// Now is the lease's clock; nil is time.Now.
	Now func() time.Time
	// Usage is what the box has used ([CgroupUsage.Usage]), answered on its
	// own route; nil answers none.
	Usage func() *boxproto.Usage
}

// NewOne makes the box req asks for on backend, answered under id; token is
// the bearer credential the engine is known by.
func NewOne(ctx context.Context, backend sandbox.Provider, id string, req boxproto.CreateBox, token string,
	opts OneOptions) (*One, error) {
	switch {
	case id == "":
		return nil, errors.New("boxserve: the box needs its pod's name")
	case token == "":
		return nil, errors.New("boxserve: the box needs the token the engine is known by")
	}
	if err := Validate(req); err != nil {
		return nil, err
	}
	made, err := backend.Create(ctx, sandbox.Spec{
		Placement: sandbox.Direct, Harness: req.Harness, TurnID: req.Turn, Check: req.Check, Env: req.Env,
	})
	if err != nil {
		return nil, err
	}
	return &One{box: NewBox(backend, made, id, req, opts.Now), token: token, usage: opts.Usage,
		done: make(chan struct{})}, nil
}

// Done is closed once the box ended.
func (o *One) Done() <-chan struct{} { return o.done }

// Handler is the helper's routes, each behind the engine's token.
func (o *One) Handler() http.Handler {
	routes := BoxRoutes(o.lookup)
	routes[boxproto.RouteBox] = o.get
	routes[boxproto.RouteService] = ServiceRoute(nil)
	routes[boxproto.RouteCreate] = func(w http.ResponseWriter, _ *http.Request) {
		Refuse(w, boxproto.ProblemBody{Code: boxproto.CodeAtCapacity,
			Message: "this service holds the one box its pod was made for"})
	}
	routes[boxproto.RouteList] = o.list
	routes[boxproto.RouteRemove] = o.remove
	mux := http.NewServeMux()
	for _, route := range boxproto.Routes {
		mux.HandleFunc(route, o.authorized(routes[route]))
	}
	return mux
}

// Expire ends the box once its lease lapsed, and reports whether it did.
func (o *One) Expire(ctx context.Context) bool {
	if o.ended() || !o.box.Lapsed() {
		return false
	}
	return o.End(ctx) == nil
}

// End removes the box and closes [One.Done]. A box the backend could not
// remove is kept, for the next call to try again.
func (o *One) End(ctx context.Context) error {
	if o.ended() {
		return nil
	}
	if err := o.box.Remove(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	o.end.Do(func() { close(o.done) })
	return nil
}

func (o *One) ended() bool {
	select {
	case <-o.done:
		return true
	default:
		return false
	}
}

func (o *One) authorized(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(o.token)) != 1 {
			Refuse(w, boxproto.ProblemBody{Code: boxproto.CodeUnauthorized, Message: "no token this service knows"})
			return
		}
		next(w, r)
	}
}

// lookup is the box where the request names it and it has not ended.
func (o *One) lookup(w http.ResponseWriter, r *http.Request) (*Box, bool) {
	if o.ended() || r.PathValue("box") != o.box.Meta().ID {
		Refuse(w, boxproto.ProblemBody{Code: boxproto.CodeBoxGone, Message: "no such box"})
		return nil, false
	}
	return o.box, true
}

// get answers the box with what it has used, where the helper reads that.
func (o *One) get(w http.ResponseWriter, r *http.Request) {
	b, ok := o.lookup(w, r)
	if !ok {
		return
	}
	meta := b.Meta()
	if o.usage != nil {
		meta.Usage = o.usage()
	}
	Answer(w, http.StatusOK, meta)
}

func (o *One) list(w http.ResponseWriter, r *http.Request) {
	out := boxproto.BoxList{Boxes: []boxproto.Box{}}
	owner := r.URL.Query().Get(boxproto.ParamOwner)
	if meta := o.box.Meta(); !o.ended() && (owner == "" || meta.Owner == owner) {
		out.Boxes = append(out.Boxes, meta)
	}
	Answer(w, http.StatusOK, out)
}

func (o *One) remove(w http.ResponseWriter, r *http.Request) {
	if _, ok := o.lookup(w, r); !ok {
		return
	}
	if err := o.End(r.Context()); err != nil {
		Fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
