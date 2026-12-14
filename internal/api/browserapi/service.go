package browserapi

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/api/stream"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
)

var log = logging.Get("api.browser")

// framesRoute is the stream's route.
const framesRoute = "GET /executors/{turn_id}/browser/frames"

// Watches judges and starts a person's stream of a seat's browser on this
// node: the node's followers ([Followers]). Admit judges a watch, reading
// nothing and starting nothing; Watch starts the one Admit admitted, asking
// the seat's holder from then on, and its one error is the followers having
// closed (screen.ErrFollowersClosed). The stream records a watch's start
// between the two.
type Watches interface {
	Admit(spec screen.WatchSpec) (screen.Admission, error)
	Watch(ctx context.Context, admitted screen.Admission) (Watched, error)
}

// Watched is one person's stream, as [screen.Stream] hands it over, told
// again whether a take of its person's is admitted (SetTakeAdmitted).
type Watched interface {
	Ready() <-chan struct{}
	Take() (screen.Record, bool, error)
	SetTakeAdmitted(admitted bool)
	Close()
}

// Followers is a node's followers as the stream starts its watches.
func Followers(f *screen.Followers) Watches { return followers{f} }

type followers struct{ f *screen.Followers }

func (f followers) Admit(spec screen.WatchSpec) (screen.Admission, error) { return f.f.Admit(spec) }

func (f followers) Watch(ctx context.Context, admitted screen.Admission) (Watched, error) {
	st, err := f.f.Watch(ctx, admitted)
	if err != nil {
		return nil, err
	}
	return st, nil
}

// Holds holds a request to its credential as a socket is held
// ([stream.Service.Hold]).
type Holds interface {
	Hold(ctx context.Context, guard *auth.Guard, r *http.Request, opts stream.HoldOptions) *stream.Held
}

// Options are what the stream and the control are served with. Every field is
// required but Now, and the control's five, which come together or not at
// all.
type Options struct {
	// Watches judges and starts a person's stream on this node.
	Watches Watches
	// Decide decides whether the caller may watch the browser of turnID's
	// run and answers the run's record it read to decide, found false where
	// none names the run (queries.Sources.MayWatchBrowser).
	Decide func(ctx context.Context, turnID string) (sandbox.PendingRun, bool, error)
	// Recheck decides the verb again on the record of the seat handle names,
	// for the principal in ctx (queries.Sources.WatchDecision).
	Recheck func(ctx context.Context, handle string) authz.Decision
	// Holds holds the stream to its credential, and Credentials is the
	// request guard its credential is decided again with.
	Holds       Holds
	Credentials *auth.Guard
	// Chart is the company's lead relations every decision of the surface
	// asks, on Clock, the engine's FleetTime(): its routes are mounted on
	// authz.ContextGuard over both, deciding each request on one reading of
	// Clock ([authz.DecidedAt]), and the control verb is decided again on
	// them apart from any route's request: a gesture's on its route's
	// reading, and every admission may_control is told from on Clock itself
	// ([Service.Offering]).
	Chart authz.Chart
	Clock fleettime.Clock
	// CrossSite refuses a request that carries the session cookie and names
	// no reader.
	CrossSite *auth.CSRF
	// Audit is where each watch's two records go, and each gesture's of a
	// person's control.
	Audit operator.AuditPublisher
	// Controls takes and ends a person's control of a seat's browser and
	// opens the seat a run's record names, Runs reads that record, Views the
	// holder's view a take reads, Inputs asks the seat's holder to carry out
	// a hand-back or a batch of input, and Company is the running org a seat
	// is named in. Nil Controls mounts no control route and offers no take: a
	// node whose store offers no control class takes none; the other four are
	// then unread.
	Controls Controls
	Runs     Runs
	Views    Views
	Inputs   Inputs
	Company  func() *org.Organization
	// Now is the clock the pace and a watch's duration are measured on; the
	// wall clock in UTC where nil.
	Now func() time.Time
}

// Service is the stream's surface: its route, and the drain that ends every
// stream it serves.
type Service struct {
	o      Options
	seats  *seatCache
	ending chan struct{}
	end    sync.Once
}

// errOptions is a surface built without what it is served with.
var errOptions = errors.New("browserapi: Watches, Decide, Recheck, Holds, Credentials, Chart, Clock, " +
	"CrossSite and Audit are all required, and Runs, Views, Inputs and Company with Controls")

// New builds the stream's surface.
func New(o Options) (*Service, error) {
	if o.Watches == nil || o.Decide == nil || o.Recheck == nil || o.Holds == nil || o.Credentials == nil ||
		o.Chart == nil || o.Clock.IsZero() || o.CrossSite == nil || o.Audit == nil ||
		o.Controls != nil && (o.Runs == nil || o.Views == nil || o.Inputs == nil || o.Company == nil) {
		return nil, errOptions
	}
	if o.Now == nil {
		o.Now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{o: o, seats: newSeatCache(), ending: make(chan struct{})}, nil
}

// Routes mounts the stream on the watch verb and, given Controls, the control
// on its own, the caller admitted on their own record: the router refuses an
// agent seat and the assistant, and the control's a token, before the
// handler, which decides the verb again on the run's seat. A hand-back is
// declared destroying: it ends the tenure for good; a person's input
// rewriting: it acts on the browser the path's run holds, which goes on.
func (s *Service) Routes(mux authz.Mux) error {
	router := authz.NewRouter(mux, authz.ContextGuard(s.o.Chart, s.o.Clock), s.o.Clock)
	err := router.Handle(framesRoute, authz.Policy{Action: authz.ActionBrowserWatch, Object: authz.CallersOwnRecord},
		http.HandlerFunc(s.serveFrames))
	if err != nil || s.o.Controls == nil {
		return err
	}
	if err := router.Handle(controlRoute, controlPolicy, http.HandlerFunc(s.serveControl)); err != nil {
		return err
	}
	if err := router.Handle(releaseRoute, controlPolicy, http.HandlerFunc(s.serveRelease)); err != nil {
		return err
	}
	if err := router.Handle(handBackRoute, controlPolicy.Destroying(), http.HandlerFunc(s.serveHandBack)); err != nil {
		return err
	}
	return router.Handle(inputRoute, controlPolicy.Rewriting(), http.HandlerFunc(s.serveInput))
}

// End ends every stream this surface serves, and every one begun after it,
// draining: what api.port's listener runs as its shutdown begins. Safe to call
// more than once.
func (s *Service) End() { s.end.Do(func() { close(s.ending) }) }
