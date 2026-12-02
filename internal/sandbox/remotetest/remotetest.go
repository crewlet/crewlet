// Package remotetest is a reference box service: the remote box protocol
// (internal/boxproto) served over any sandbox backend, so the engine's remote
// backend is certified by the same suites as its own boxes, and a service's
// author reads one complete implementation of every route.
//
// It is a reference, not a product: it keeps its boxes in memory, maps the
// protocol's fixed home onto the backing box's own, and removes a box whose
// lease lapsed only when asked ([Service.Expire]), since a test decides by a
// signal and never by time passing.
package remotetest

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/boxproto"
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
	boxes map[string]*box
	full  bool
}

// box is one box the service made.
type box struct {
	sandbox.Sandbox
	meta    boxproto.Box
	account string
	env     map[string]string
	touched time.Time
	lease   time.Duration
	paused  time.Duration
}

// accountKey carries the authenticated account on a request's context.
type accountKey struct{}

func accountOf(r *http.Request) string { s, _ := r.Context().Value(accountKey{}).(string); return s }

// Handler is the service's routes.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	routes := map[string]http.HandlerFunc{
		boxproto.RouteService:   s.service,
		boxproto.RouteCreate:    s.create,
		boxproto.RouteList:      s.list,
		boxproto.RouteBox:       s.get,
		boxproto.RouteRemove:    s.remove,
		boxproto.RouteResume:    s.resume,
		boxproto.RoutePause:     s.pause,
		boxproto.RouteTouch:     s.running(func(http.ResponseWriter, *http.Request, *box) error { return nil }),
		boxproto.RouteExec:      s.running(exec),
		boxproto.RouteStartJob:  s.running(startJob),
		boxproto.RouteJob:       s.running(job),
		boxproto.RouteEndJob:    s.running(endJob),
		boxproto.RouteKillJob:   s.running(killJob),
		boxproto.RouteWriteFile: s.running(writeFile),
		boxproto.RouteReadFile:  s.running(readFile),
	}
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
	now := s.now()
	s.mu.Lock()
	var lapsed []string
	for id, b := range s.boxes {
		lease := b.lease
		if b.meta.State == boxproto.StatePaused {
			lease = b.paused
		}
		//fixedwait:stated the service's own clock (Service.Now), which a test sets
		if now.Sub(b.touched) > lease {
			lapsed = append(lapsed, id)
		}
	}
	s.mu.Unlock()
	var removed []string
	for _, id := range lapsed {
		if s.Backend.Kill(context.WithoutCancel(ctx), id) == nil {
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

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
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
			refuse(w, boxproto.ProblemBody{Code: boxproto.CodeUnauthorized, Message: "no token this service knows"})
			return
		case s.Suspended[account]:
			refuse(w, boxproto.ProblemBody{Code: boxproto.CodeForbidden, Message: "this account is suspended"})
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), accountKey{}, account)))
	}
}

func (s *Service) service(w http.ResponseWriter, _ *http.Request) {
	versions := s.Versions
	if versions == nil {
		versions = []string{boxproto.Version}
	}
	answer(w, http.StatusOK, boxproto.Service{Versions: versions})
}

func (s *Service) create(w http.ResponseWriter, r *http.Request) {
	var req boxproto.CreateBox
	if !decode(w, r, &req) {
		return
	}
	switch {
	case req.Owner == "" || (req.Turn == "") == (req.Check == ""):
		refuse(w, boxproto.ProblemBody{Code: boxproto.CodeInvalid, Message: "a box names its owner and one of a turn and a check"})
		return
	case req.LeaseSeconds <= 0 || req.PausedLeaseSeconds <= 0:
		refuse(w, boxproto.ProblemBody{Code: boxproto.CodeInvalid, Message: "a box's leases are positive"})
		return
	}
	s.mu.Lock()
	full := s.full
	s.mu.Unlock()
	if full {
		refuse(w, boxproto.ProblemBody{Code: boxproto.CodeAtCapacity, Message: "the service makes no more boxes now"})
		return
	}
	made, err := s.Backend.Create(r.Context(), sandbox.Spec{
		Placement: s.Placement, Harness: req.Harness, TurnID: req.Turn, Check: req.Check, Env: req.Env,
	})
	if err != nil {
		fail(w, err)
		return
	}
	b := &box{
		Sandbox: made, touched: s.now(), account: accountOf(r), env: req.Env,
		lease:  seconds(req.LeaseSeconds),
		paused: seconds(req.PausedLeaseSeconds),
		meta: boxproto.Box{
			ID: made.ID(), State: boxproto.StateRunning, Home: boxproto.Home,
			Owner: req.Owner, Turn: req.Turn, Check: req.Check,
		},
	}
	s.mu.Lock()
	if s.boxes == nil {
		s.boxes = map[string]*box{}
	}
	s.boxes[b.meta.ID] = b
	s.mu.Unlock()
	answer(w, http.StatusCreated, b.meta)
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	owner := r.URL.Query().Get(boxproto.ParamOwner)
	s.mu.Lock()
	out := boxproto.BoxList{Boxes: []boxproto.Box{}}
	for _, b := range s.boxes {
		if b.account == accountOf(r) && (owner == "" || b.meta.Owner == owner) {
			out.Boxes = append(out.Boxes, b.meta)
		}
	}
	s.mu.Unlock()
	answer(w, http.StatusOK, out)
}

// lookup is the request's box, gone to every account but the one that made it.
func (s *Service) lookup(w http.ResponseWriter, r *http.Request) (*box, bool) {
	s.mu.Lock()
	b, ok := s.boxes[r.PathValue("box")]
	s.mu.Unlock()
	ok = ok && b.account == accountOf(r)
	if !ok {
		refuse(w, boxproto.ProblemBody{Code: boxproto.CodeBoxGone, Message: "no such box"})
	}
	return b, ok
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) {
	if b, ok := s.lookup(w, r); ok {
		s.mu.Lock()
		meta := b.meta
		s.mu.Unlock()
		answer(w, http.StatusOK, meta)
	}
}

func (s *Service) remove(w http.ResponseWriter, r *http.Request) {
	b, ok := s.lookup(w, r)
	if !ok {
		return
	}
	if err := s.Remove(r.Context(), b.meta.ID); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// resume wakes a paused box through its backend's Connect, which resumes.
func (s *Service) resume(w http.ResponseWriter, r *http.Request) {
	b, ok := s.lookup(w, r)
	if !ok {
		return
	}
	s.mu.Lock()
	paused := b.meta.State == boxproto.StatePaused
	s.mu.Unlock()
	if paused {
		// Connect resumes the backing box; the handle the service holds
		// drives it as before, so it is never replaced under a request.
		if _, err := s.Backend.Connect(r.Context(), b.meta.ID); err != nil {
			fail(w, err)
			return
		}
		s.mu.Lock()
		b.meta.State = boxproto.StateRunning
		s.mu.Unlock()
	}
	s.mu.Lock()
	b.touched = s.now()
	meta := b.meta
	s.mu.Unlock()
	answer(w, http.StatusOK, meta)
}

// pause freezes a running box; a paused one is already where it was asked to
// be, so pausing it again answers the same. Either touches its lease.
func (s *Service) pause(w http.ResponseWriter, r *http.Request) {
	b, ok := s.lookup(w, r)
	if !ok {
		return
	}
	s.mu.Lock()
	paused := b.meta.State == boxproto.StatePaused
	s.mu.Unlock()
	if !paused {
		if err := b.Pause(r.Context()); err != nil {
			fail(w, err)
			return
		}
	}
	s.mu.Lock()
	b.meta.State, b.touched = boxproto.StatePaused, s.now()
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// running serves a route of a running box, touching its lease; a paused box
// takes none, since this service reads no paused box.
func (s *Service) running(serve func(http.ResponseWriter, *http.Request, *box) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, ok := s.lookup(w, r)
		if !ok {
			return
		}
		s.mu.Lock()
		paused := b.meta.State == boxproto.StatePaused
		if !paused {
			b.touched = s.now()
		}
		s.mu.Unlock()
		if paused {
			refuse(w, boxproto.ProblemBody{Code: boxproto.CodeBoxPaused, Message: "the box is paused"})
			return
		}
		t := &tracked{ResponseWriter: w}
		if err := serve(t, r, b); err != nil {
			if !t.wrote {
				fail(w, err)
			}
			return
		}
		if !t.wrote {
			w.WriteHeader(http.StatusNoContent)
		}
	}
}

// tracked is a response writer that knows whether its route answered.
type tracked struct {
	http.ResponseWriter
	wrote bool
}

func (t *tracked) WriteHeader(status int) {
	t.wrote = true
	t.ResponseWriter.WriteHeader(status)
}

func (t *tracked) Write(p []byte) (int, error) {
	t.wrote = true
	return t.ResponseWriter.Write(p)
}

// local is p, an absolute path in the protocol's home, as a path in b's own:
// the backing box keeps its home where its backend puts it.
func local(b *box, p string) (string, bool) {
	if !strings.HasPrefix(p, "/") {
		return "", false
	}
	clean := path.Clean(p)
	rest, ok := strings.CutPrefix(clean, boxproto.Home)
	if !ok || (rest != "" && !strings.HasPrefix(rest, "/")) {
		return "", false
	}
	return b.Home() + rest, true
}

// options are c's as the backing box takes them: its working directory
// relative to the home, and the box's environment with c's laid over it.
func options(b *box, c boxproto.Command) (sandbox.ExecOptions, bool) {
	cwd := c.Cwd
	if strings.HasPrefix(cwd, "/") {
		mapped, ok := local(b, cwd)
		if !ok {
			return sandbox.ExecOptions{}, false
		}
		cwd = strings.TrimPrefix(strings.TrimPrefix(mapped, b.Home()), "/")
	}
	env := maps.Clone(b.env)
	if env == nil {
		env = map[string]string{}
	}
	maps.Copy(env, c.Env)
	return sandbox.ExecOptions{Env: env, Cwd: cwd, TimeoutSec: c.TimeoutSeconds}, true
}

func exec(w http.ResponseWriter, r *http.Request, b *box) error {
	var c boxproto.Command
	if !decode(w, r, &c) {
		return nil
	}
	opts, ok := options(b, c)
	if !ok {
		return outsideHome(c.Cwd)
	}
	res, err := b.Exec(r.Context(), c.Command, opts)
	if err != nil {
		return err
	}
	answer(w, http.StatusOK, boxproto.ExecResult{ExitCode: res.ExitCode, Stdout: res.Stdout, Stderr: res.Stderr})
	return nil
}

func startJob(w http.ResponseWriter, r *http.Request, b *box) error {
	var c boxproto.Command
	if !decode(w, r, &c) {
		return nil
	}
	opts, ok := options(b, c)
	if !ok {
		return outsideHome(c.Cwd)
	}
	id, err := b.StartBackground(r.Context(), c.Command, opts)
	if err != nil {
		return err
	}
	answer(w, http.StatusCreated, boxproto.Job{ID: id, State: boxproto.JobRunning})
	return nil
}

func job(w http.ResponseWriter, r *http.Request, b *box) error {
	id := r.PathValue("job")
	state, err := b.Job(r.Context(), id)
	if err != nil {
		return err
	}
	answer(w, http.StatusOK, boxproto.Job{ID: id, State: boxproto.JobState(state)})
	return nil
}

func endJob(w http.ResponseWriter, r *http.Request, b *box) error {
	var req boxproto.EndJob
	if !decode(w, r, &req) {
		return nil
	}
	return b.EndJob(r.Context(), r.PathValue("job"), req.PID)
}

func killJob(_ http.ResponseWriter, r *http.Request, b *box) error {
	return b.KillJob(r.Context(), r.PathValue("job"))
}

func writeFile(_ http.ResponseWriter, r *http.Request, b *box) error {
	p, ok := local(b, r.URL.Query().Get(boxproto.ParamPath))
	if !ok {
		return outsideHome(r.URL.Query().Get(boxproto.ParamPath))
	}
	return b.WriteStream(r.Context(), p, r.Body)
}

// readFile serves one read in the mode its query names, the file's size in
// [boxproto.HeaderFileSize] before its first byte.
func readFile(w http.ResponseWriter, r *http.Request, b *box) error {
	q := r.URL.Query()
	p, ok := local(b, q.Get(boxproto.ParamPath))
	if !ok {
		return outsideHome(q.Get(boxproto.ParamPath))
	}
	number := func(name string) (int64, bool) {
		n, err := strconv.ParseInt(q.Get(name), 10, 64)
		return n, err == nil && n >= 0
	}
	var (
		body io.ReadCloser
		size int64
		err  error
	)
	switch {
	case q.Has(boxproto.ParamMax):
		most, ok := number(boxproto.ParamMax)
		if !ok {
			return invalid("max is a byte count")
		}
		body, size, err = b.OpenWhole(r.Context(), p)
		var large *sandbox.FileTooLargeError
		if errors.As(err, &large) {
			return tooLarge(large.Size)
		}
		if err == nil && size > most {
			_ = body.Close()
			return tooLarge(size)
		}
	case q.Has(boxproto.ParamTail):
		n, ok := number(boxproto.ParamTail)
		if !ok {
			return invalid("tail is a byte count")
		}
		body, size, err = b.OpenTail(r.Context(), p, n)
	case q.Has(boxproto.ParamOffset) || q.Has(boxproto.ParamLength):
		off, okOff := number(boxproto.ParamOffset)
		n, okN := number(boxproto.ParamLength)
		if !okOff || !okN {
			return invalid("offset and length are byte counts")
		}
		body, size, err = b.OpenRange(r.Context(), p, off, n)
	default:
		body, size, err = b.OpenRange(r.Context(), p, 0, math.MaxInt64)
	}
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	w.Header().Set(boxproto.HeaderFileSize, strconv.FormatInt(size, 10))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, body)
	return nil
}

// problem is a refusal a route decided itself.
type problem boxproto.ProblemBody

func (p problem) Error() string { return p.Message }

func invalid(msg string) error { return problem{Code: boxproto.CodeInvalid, Message: msg} }

func outsideHome(p string) error {
	return problem{Code: boxproto.CodeOutsideHome, Message: p + " is not an absolute path under " + boxproto.Home}
}

func tooLarge(size int64) error {
	return problem{Code: boxproto.CodeFileTooLarge, Message: "the file is past the read's max", Size: size}
}

// fail answers err as the code its sentinel names; anything else is the
// backend's own failure, which a wait may clear.
func fail(w http.ResponseWriter, err error) {
	var (
		p          problem
		notRegular *sandbox.NotRegularFileError
	)
	switch {
	case errors.As(err, &p):
		refuse(w, boxproto.ProblemBody(p))
	case errors.As(err, &notRegular):
		refuse(w, boxproto.ProblemBody{Code: boxproto.CodeNotRegularFile, Message: err.Error(),
			Kind: notRegular.Kind, OnTheWay: notRegular.OnTheWay})
	case errors.Is(err, sandbox.ErrBoxGone):
		refuse(w, boxproto.ProblemBody{Code: boxproto.CodeBoxGone, Message: err.Error()})
	case errors.Is(err, sandbox.ErrBoxPaused):
		refuse(w, boxproto.ProblemBody{Code: boxproto.CodeBoxPaused, Message: err.Error()})
	case errors.Is(err, sandbox.ErrNotJobProcess):
		refuse(w, boxproto.ProblemBody{Code: boxproto.CodeNotJobProcess, Message: err.Error()})
	case errors.Is(err, sandbox.ErrNoJobGroup):
		refuse(w, boxproto.ProblemBody{Code: boxproto.CodeNoJobGroup, Message: err.Error()})
	case errors.Is(err, sandbox.ErrRangeNegative):
		refuse(w, boxproto.ProblemBody{Code: boxproto.CodeInvalid, Message: err.Error()})
	default:
		refuse(w, boxproto.ProblemBody{Code: boxproto.CodeUnavailable, Message: err.Error()})
	}
}

func refuse(w http.ResponseWriter, p boxproto.ProblemBody) {
	answer(w, p.Code.Status(), boxproto.Problem{Error: p})
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v); err != nil {
		refuse(w, boxproto.ProblemBody{Code: boxproto.CodeInvalid, Message: "the body does not decode: " + err.Error()})
		return false
	}
	return true
}
