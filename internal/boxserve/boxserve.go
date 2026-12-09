// Package boxserve serves the remote box protocol (internal/boxproto,
// ADR-0188) over a sandbox backend: the routes of one box (its state, pause
// and resume, its lease, commands, jobs and files) and the refusals they
// answer. Two servers are built on it, each adding the routes that make and
// list boxes: the reference service (internal/sandbox/remotetest), which holds
// many, and the helper inside a kubernetes box ([One], ADR-0192), which holds
// the one box its pod was made for.
//
// # The protocol's home is the box's own
//
// Every path a route names is absolute under [boxproto.Home]. A backend that
// keeps its box's home elsewhere has each path mapped onto it; the helper's
// backend keeps the home at exactly [boxproto.Home], so a command naming it
// reaches the same files a route does.
//
// # What a refusal says
//
// A route's own refusal names its code and a sentence about the request. A
// backend's failure is answered as its sentinel's code, else as
// [boxproto.CodeUnavailable]; the engine's client repeats only the route, the
// status and the code (ADR-0188), so nothing a box writes reaches the engine's
// words.
//
// # What a box used
//
// The helper alone answers its box's route with what the box has used, read
// from the cgroup files its container sees, v2's or else v1's ([CgroupUsage],
// ADR-0194): its highest working set (all it held, where the cgroup does not
// account for its page cache) and its busiest minute of CPU. The
// engine sizes the seat's next box from it, so a value the box's own code
// changes moves only that seat's request, within the cell's bounds.
package boxserve

import (
	"context"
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

// Box is one box a server answers for: the backend's box, the protocol's
// record of it, and its lease.
type Box struct {
	sandbox.Sandbox
	backend sandbox.Provider
	env     map[string]string
	now     func() time.Time

	mu      sync.Mutex
	meta    boxproto.Box
	touched time.Time
	lease   time.Duration
	paused  time.Duration
}

// NewBox is made, a box backend made for req, answered under id. now is the
// server's clock for its lease; nil is time.Now.
func NewBox(backend sandbox.Provider, made sandbox.Sandbox, id string, req boxproto.CreateBox,
	now func() time.Time) *Box {
	if now == nil {
		now = time.Now
	}
	return &Box{
		Sandbox: made, backend: backend, env: req.Env, now: now, touched: now(),
		lease: seconds(req.LeaseSeconds), paused: seconds(req.PausedLeaseSeconds),
		meta: boxproto.Box{
			ID: id, State: boxproto.StateRunning, Home: boxproto.Home,
			Owner: req.Owner, Turn: req.Turn, Check: req.Check,
		},
	}
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// Validate is the refusal req earns before any box is made, or nil.
func Validate(req boxproto.CreateBox) error {
	switch {
	case req.Owner == "" || (req.Turn == "") == (req.Check == ""):
		return problem{Code: boxproto.CodeInvalid, Message: "a box names its owner and one of a turn and a check"}
	case req.LeaseSeconds <= 0 || req.PausedLeaseSeconds <= 0:
		return problem{Code: boxproto.CodeInvalid, Message: "a box's leases are positive"}
	}
	return nil
}

// Meta is the protocol's record of the box.
func (b *Box) Meta() boxproto.Box {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.meta
}

// Lapsed reports whether the box went untouched past its lease by the
// server's clock: the paused lease while it is paused.
func (b *Box) Lapsed() bool {
	now := b.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	lease := b.lease
	if b.meta.State == boxproto.StatePaused {
		lease = b.paused
	}
	return now.Sub(b.touched) > lease
}

// Lookup is the box a request names, or false once it answered the refusal.
type Lookup func(w http.ResponseWriter, r *http.Request) (*Box, bool)

// BoxRoutes are the routes of one box, each reaching it through lookup: the
// protocol's routes but create, list and remove, which each server answers
// for the boxes it holds.
func BoxRoutes(lookup Lookup) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		boxproto.RouteBox:       get(lookup),
		boxproto.RouteResume:    resume(lookup),
		boxproto.RoutePause:     pause(lookup),
		boxproto.RouteTouch:     running(lookup, func(http.ResponseWriter, *http.Request, *Box) error { return nil }),
		boxproto.RouteExec:      running(lookup, exec),
		boxproto.RouteStartJob:  running(lookup, startJob),
		boxproto.RouteJob:       running(lookup, job),
		boxproto.RouteEndJob:    running(lookup, endJob),
		boxproto.RouteKillJob:   running(lookup, killJob),
		boxproto.RouteWriteFile: running(lookup, writeFile),
		boxproto.RouteReadFile:  running(lookup, readFile),
	}
}

// ServiceRoute answers the protocol versions a server speaks; nil answers
// [boxproto.Version].
func ServiceRoute(versions []string) http.HandlerFunc {
	if versions == nil {
		versions = []string{boxproto.Version}
	}
	return func(w http.ResponseWriter, _ *http.Request) {
		Answer(w, http.StatusOK, boxproto.Service{Versions: versions})
	}
}

func get(lookup Lookup) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if b, ok := lookup(w, r); ok {
			Answer(w, http.StatusOK, b.Meta())
		}
	}
}

// resume wakes a paused box through its backend's Connect, which resumes.
func resume(lookup Lookup) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, ok := lookup(w, r)
		if !ok {
			return
		}
		if b.Meta().State == boxproto.StatePaused {
			// Connect resumes the backing box; the handle the server holds
			// drives it as before, so it is never replaced under a request.
			if _, err := b.backend.Connect(r.Context(), b.ID()); err != nil {
				Fail(w, err)
				return
			}
		}
		b.mu.Lock()
		b.meta.State, b.touched = boxproto.StateRunning, b.now()
		meta := b.meta
		b.mu.Unlock()
		Answer(w, http.StatusOK, meta)
	}
}

// pause freezes a running box; a paused one is already where it was asked to
// be, so pausing it again answers the same. Either touches its lease.
func pause(lookup Lookup) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, ok := lookup(w, r)
		if !ok {
			return
		}
		if b.Meta().State != boxproto.StatePaused {
			if err := b.Pause(r.Context()); err != nil {
				Fail(w, err)
				return
			}
		}
		b.mu.Lock()
		b.meta.State, b.touched = boxproto.StatePaused, b.now()
		b.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}
}

// running serves a route of a running box, touching its lease; a paused box
// takes none, since no server here reads a paused box.
func running(lookup Lookup, serve func(http.ResponseWriter, *http.Request, *Box) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, ok := lookup(w, r)
		if !ok {
			return
		}
		b.mu.Lock()
		paused := b.meta.State == boxproto.StatePaused
		if !paused {
			b.touched = b.now()
		}
		b.mu.Unlock()
		if paused {
			Refuse(w, boxproto.ProblemBody{Code: boxproto.CodeBoxPaused, Message: "the box is paused"})
			return
		}
		t := &tracked{ResponseWriter: w}
		if err := serve(t, r, b); err != nil {
			if !t.wrote {
				Fail(w, err)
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

// WriteHeader and Write keep a box's bytes from ever being read as a page: a
// type no route set is opaque, and no client may sniff another.
func (t *tracked) WriteHeader(status int) {
	t.wrote = true
	h := t.ResponseWriter.Header()
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", "application/octet-stream")
	}
	h.Set("X-Content-Type-Options", "nosniff")
	t.ResponseWriter.WriteHeader(status)
}

func (t *tracked) Write(p []byte) (int, error) {
	t.wrote = true
	h := t.ResponseWriter.Header()
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", "application/octet-stream")
	}
	h.Set("X-Content-Type-Options", "nosniff")
	return t.ResponseWriter.Write(p)
}

// local is p, an absolute path in the protocol's home, as a path in b's own.
func local(b *Box, p string) (string, bool) {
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
func options(b *Box, c boxproto.Command) (sandbox.ExecOptions, bool) {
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

func exec(w http.ResponseWriter, r *http.Request, b *Box) error {
	var c boxproto.Command
	if !Decode(w, r, &c) {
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
	Answer(w, http.StatusOK, boxproto.ExecResult{ExitCode: res.ExitCode, Stdout: res.Stdout, Stderr: res.Stderr})
	return nil
}

func startJob(w http.ResponseWriter, r *http.Request, b *Box) error {
	var c boxproto.Command
	if !Decode(w, r, &c) {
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
	Answer(w, http.StatusCreated, boxproto.Job{ID: id, State: boxproto.JobRunning})
	return nil
}

func job(w http.ResponseWriter, r *http.Request, b *Box) error {
	id := r.PathValue("job")
	state, err := b.Job(r.Context(), id)
	if err != nil {
		return err
	}
	Answer(w, http.StatusOK, boxproto.Job{ID: id, State: boxproto.JobState(state)})
	return nil
}

func endJob(w http.ResponseWriter, r *http.Request, b *Box) error {
	var req boxproto.EndJob
	if !Decode(w, r, &req) {
		return nil
	}
	return b.EndJob(r.Context(), r.PathValue("job"), req.PID)
}

func killJob(_ http.ResponseWriter, r *http.Request, b *Box) error {
	return b.KillJob(r.Context(), r.PathValue("job"))
}

func writeFile(_ http.ResponseWriter, r *http.Request, b *Box) error {
	p, ok := local(b, r.URL.Query().Get(boxproto.ParamPath))
	if !ok {
		return outsideHome(r.URL.Query().Get(boxproto.ParamPath))
	}
	return b.WriteStream(r.Context(), p, r.Body)
}

// readFile serves one read in the mode its query names, the file's size in
// [boxproto.HeaderFileSize] before its first byte.
func readFile(w http.ResponseWriter, r *http.Request, b *Box) error {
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
	id, named := sandbox.IdentityOf(body)
	if !named {
		return errors.New("boxserve: the box's read cannot name the file it opened")
	}
	h := w.Header()
	h.Set(boxproto.HeaderFileSize, strconv.FormatInt(size, 10))
	h.Set(boxproto.HeaderFileIdentity, id.String())
	h.Set("Trailer", boxproto.HeaderFileChange)
	h.Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	change := sandbox.FileChanged
	if _, err := io.Copy(w, body); err == nil {
		if told, err := sandbox.ChangeOf(body); err == nil {
			change = told
		}
	}
	// Sent only once the body is: a read that never ended tells nothing.
	h.Set(boxproto.HeaderFileChange, string(change))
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

// Fail answers err as the code its sentinel names; anything else is the
// backend's own failure, which a wait may clear.
func Fail(w http.ResponseWriter, err error) {
	var (
		p          problem
		notRegular *sandbox.NotRegularFileError
	)
	switch {
	case errors.As(err, &p):
		Refuse(w, boxproto.ProblemBody(p))
	case errors.As(err, &notRegular):
		Refuse(w, boxproto.ProblemBody{Code: boxproto.CodeNotRegularFile, Message: err.Error(),
			Kind: notRegular.Kind, OnTheWay: notRegular.OnTheWay})
	case errors.Is(err, sandbox.ErrBoxGone):
		Refuse(w, boxproto.ProblemBody{Code: boxproto.CodeBoxGone, Message: err.Error()})
	case errors.Is(err, sandbox.ErrBoxPaused):
		Refuse(w, boxproto.ProblemBody{Code: boxproto.CodeBoxPaused, Message: err.Error()})
	case errors.Is(err, sandbox.ErrNotJobProcess):
		Refuse(w, boxproto.ProblemBody{Code: boxproto.CodeNotJobProcess, Message: err.Error()})
	case errors.Is(err, sandbox.ErrNoJobGroup):
		Refuse(w, boxproto.ProblemBody{Code: boxproto.CodeNoJobGroup, Message: err.Error()})
	case errors.Is(err, sandbox.ErrRangeNegative):
		Refuse(w, boxproto.ProblemBody{Code: boxproto.CodeInvalid, Message: err.Error()})
	default:
		Refuse(w, boxproto.ProblemBody{Code: boxproto.CodeUnavailable, Message: err.Error()})
	}
}

// Refuse answers p with the status its code carries.
func Refuse(w http.ResponseWriter, p boxproto.ProblemBody) {
	Answer(w, p.Code.Status(), boxproto.Problem{Error: p})
}

// Answer writes v as the JSON answer with status.
func Answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Decode reads the request's JSON body into v, or refuses it and reports
// false.
func Decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v); err != nil {
		Refuse(w, boxproto.ProblemBody{Code: boxproto.CodeInvalid, Message: "the body does not decode: " + err.Error()})
		return false
	}
	return true
}

// Remove has the backend remove b, without resuming it.
func (b *Box) Remove(ctx context.Context) error {
	return b.backend.Kill(ctx, b.ID())
}
