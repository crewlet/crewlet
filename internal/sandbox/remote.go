package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/http/httpguts"

	"github.com/crewlet/crewlet/internal/boxproto"
	"github.com/crewlet/crewlet/internal/httpx"
)

// The remote backend: boxes a box service makes and runs, driven over the
// remote box protocol (internal/boxproto, ADR-0188). The engine's side of a
// box is the same as for its own: a remote box is driven only by the node that
// launched it (ADR-0065), which names itself the box's owner, and reaches its
// run through the fleet's published addresses alone, since nothing of the
// engine host is on its network.

// BoxServiceOptions configure the remote backend.
type BoxServiceOptions struct {
	// URL is the box service's base URL ([boxproto.ServiceURL]).
	URL string
	// Token is the bearer credential the service knows this engine by.
	Token string
	// Owner names the node that makes and drives a box, unique across every
	// engine the token's account serves: a node lists and sweeps the boxes
	// made under it, so two nodes sharing a name would reclaim each other's.
	// The engine derives it from an id unique to its fleet and the node's id;
	// a bare node id, which every fleet's first node shares, is refused.
	Owner string
	// HostGrace is how long a running box may go untouched before its
	// service removes it ([DefaultHostGrace] where zero): the cutoff the
	// orphan reaper applies to a local box.
	HostGrace time.Duration
	// Client sends every request, as given, but that its redirects are never
	// followed; nil takes the shared transport's settings with plain http sent
	// direct ([directPlainHTTP]).
	Client *http.Client
}

// BoxService is the backend of the [Remote] cell: a box service it drives over
// the protocol.
type BoxService struct {
	base   *url.URL
	token  string
	owner  string
	grace  time.Duration
	client *http.Client

	// callBudget and headerBudget are [remoteCallBudget] and
	// [remoteHeaderBudget], fields so a test can shorten them.
	callBudget, headerBudget time.Duration
}

var _ Provider = (*BoxService)(nil)

// defaultNodeID is the node id a node takes when it names none
// (config.DefaultNodeID, which this package cannot import).
const defaultNodeID = "node-0"

// remoteIDBytes is the longest box or job id the engine takes from a service:
// each is written onto a run's row, which every node reads.
const remoteIDBytes = 256

// remoteAnswerBytes bounds a JSON answer read into memory: an exec's two
// streams, each clipped by the service at [boxproto.OutputBytes], at JSON's
// worst escaping (six bytes for one), with room for the rest of the answer.
const remoteAnswerBytes = 2*6*boxproto.OutputBytes + 64<<10

// remoteCallBudget bounds a route that is bookkeeping on the service (make,
// get, list, pause, resume, touch, start or signal a job): each answers in well
// under a second on a healthy service, so a minute is a service that has hung,
// and the run waits as for one that did not answer.
const remoteCallBudget = time.Minute

// remoteHeaderBudget bounds how long a file transfer goes without progress: a
// write whose service takes no bytes for this long, or whose answer does not
// begin this long after its last byte, and a read whose answer does not begin.
// A transfer that keeps moving streams for as long as the caller's context.
const remoteHeaderBudget = 30 * time.Second

// remoteLeaseMargin is how far a box's lease runs past the host grace, so a
// node that returns inside the grace finds its boxes still there (ADR-0065): the
// poll before it left and the one after it returns, each [DefaultPollInterval],
// and two more for a store or service slow to answer.
const remoteLeaseMargin = 4 * DefaultPollInterval

// remoteExecMargin is how far past a command's own timeout an exec waits for
// its answer: the service's start of the command and the answer's trip back.
const remoteExecMargin = 30 * time.Second

// NewBoxService validates the options.
func NewBoxService(opts BoxServiceOptions) (*BoxService, error) {
	base, err := boxproto.ServiceURL(opts.URL)
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	switch {
	case opts.Token == "":
		return nil, errors.New("sandbox: a remote box service needs the token it knows this engine by")
	case strings.TrimSpace(opts.Token) != opts.Token || !httpguts.ValidHeaderFieldValue(opts.Token) ||
		strings.ContainsAny(opts.Token, "\t"):
		return nil, errors.New("sandbox: the box service's token holds white space at an end or a control " +
			"character, which a bearer token never holds: check the secret it is read from")
	case strings.TrimSpace(opts.Owner) == "":
		return nil, errors.New("sandbox: a remote box is made under the name of the node that drives it, and none was given")
	case opts.Owner == defaultNodeID:
		return nil, fmt.Errorf("sandbox: a remote box's owner %q is the id every fleet's first node takes, so "+
			"two fleets on one service would sweep each other's boxes: name it after the fleet as well", opts.Owner)
	}
	if opts.HostGrace <= 0 {
		opts.HostGrace = DefaultHostGrace
	}
	client := httpx.Customized(0, directPlainHTTP)
	if opts.Client != nil {
		copied := *opts.Client
		client = &copied
	}
	// A REDIRECT IS A REFUSAL: following one would send the token and a run's
	// credentials to an address nobody configured.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &BoxService{base: base, token: opts.Token, owner: opts.Owner, grace: opts.HostGrace, client: client,
		callBudget: remoteCallBudget, headerBudget: remoteHeaderBudget}, nil
}

// directPlainHTTP makes t send a plain http request direct, never through a
// proxy the environment names: the URL rule admits plain http to this machine
// alone, and a proxy would carry the token and every run's credentials in the
// clear. https keeps t's proxy, as every other operator-configured client does.
func directPlainHTTP(t *http.Transport) {
	proxy := t.Proxy
	t.Proxy = func(r *http.Request) (*url.URL, error) {
		if r.URL.Scheme == "http" || proxy == nil {
			return nil, nil
		}
		return proxy(r)
	}
}

// Service asks the box service which protocol versions it speaks, and refuses
// one that does not speak this build's: the readiness probe of the cell.
func (r *BoxService) Service(ctx context.Context) (err error) {
	defer r.boundTo(&err)
	var answer boxproto.Service
	if err = r.call(ctx, r.callBudget, http.MethodGet, boxproto.RouteService, nil, nil, nil, &answer); err != nil {
		return err
	}
	if !answer.Speaks() {
		return Because(WhyConfiguration, fmt.Errorf("sandbox: the box service speaks %s of the remote box "+
			"protocol, and this engine speaks %s", versionsSaid(answer.Versions), boxproto.Version))
	}
	return nil
}

// Create makes a box for spec's run or check.
//
// A LOGIN OF THE ENGINE HOST IS REFUSED: it is a file on this host that a local
// box is seeded from and writes back to, and handing it to another machine is
// a decision configuration makes, not a backend. A box the service answered
// in a shape the engine cannot drive is removed again, as far as it can be.
func (r *BoxService) Create(ctx context.Context, spec Spec) (_ Sandbox, err error) {
	defer r.boundTo(&err)
	if spec.Placement != Remote {
		return nil, fmt.Errorf("sandbox: the remote backend makes boxes in the %q cell, not %q", Remote, spec.Placement)
	}
	if len(spec.CredentialFiles) > 0 {
		return nil, Because(WhyConfiguration, errors.New("sandbox: a remote box takes no login file of the "+
			"engine host: sign its harness in with a credential its entry names"))
	}
	pauseTTL := time.Duration(spec.PauseTTLSec * float64(time.Second))
	lease := r.grace + remoteLeaseMargin
	req := boxproto.CreateBox{
		Owner: r.owner, Turn: spec.TurnID, Check: spec.Check, Harness: spec.Harness, Env: spec.Env,
		LeaseSeconds:       lease.Seconds(),
		PausedLeaseSeconds: (pauseTTL + lease).Seconds(),
	}
	var answer boxproto.Box
	if err = r.call(ctx, r.callBudget, http.MethodPost, boxproto.RouteCreate, nil, nil, req, &answer); err != nil {
		return nil, err
	}
	box, err := r.box(answer, boxproto.StateRunning)
	if err != nil {
		if answer.ID != "" {
			_ = r.Kill(context.WithoutCancel(ctx), answer.ID)
		}
		return nil, err
	}
	return box, nil
}

// Connect reaches a box by id, resuming it where it is paused.
func (r *BoxService) Connect(ctx context.Context, sandboxID string) (_ Sandbox, err error) {
	defer r.boundTo(&err)
	var answer boxproto.Box
	if err = r.call(ctx, r.callBudget, http.MethodPost, boxproto.RouteResume, []string{sandboxID}, nil, nil,
		&answer); err != nil {
		return nil, err
	}
	box, err := r.box(answer, boxproto.StateRunning)
	if err != nil {
		return nil, err
	}
	return box, nil
}

// Attach reaches a box by id without resuming it: a paused one is
// [ErrBoxPaused], since the protocol promises no read of a paused box.
func (r *BoxService) Attach(ctx context.Context, sandboxID string) (_ Sandbox, err error) {
	defer r.boundTo(&err)
	var answer boxproto.Box
	if err = r.call(ctx, r.callBudget, http.MethodGet, boxproto.RouteBox, []string{sandboxID}, nil, nil,
		&answer); err != nil {
		return nil, err
	}
	if answer.State == boxproto.StatePaused {
		return nil, boxPaused{fmt.Errorf("sandbox: remote box %s is paused", sandboxID)}
	}
	box, err := r.box(answer, boxproto.StateRunning)
	if err != nil {
		return nil, err
	}
	return box, nil
}

// Kill removes a box by id without resuming it; one already gone is no error.
func (r *BoxService) Kill(ctx context.Context, sandboxID string) (err error) {
	defer r.boundTo(&err)
	err = r.call(ctx, r.callBudget, http.MethodDelete, boxproto.RouteRemove, []string{sandboxID}, nil, nil, nil)
	if errors.Is(err, ErrBoxGone) {
		return nil
	}
	return err
}

// RunBoxes lists the boxes this node made for a run, for its host's sweep
// ([Manager.HostBoxes]), as [Local.RunBoxes] lists a box root's. A box the
// service lists under another owner is not this node's, whatever it answered.
func (r *BoxService) RunBoxes(ctx context.Context) (_ []HostBox, err error) {
	defer r.boundTo(&err)
	boxes, err := r.list(ctx)
	if err != nil {
		return nil, err
	}
	var out []HostBox
	for _, b := range boxes {
		if b.Turn != "" {
			out = append(out, HostBox{SandboxID: b.ID, TurnID: b.Turn, Placement: Remote})
		}
	}
	return out, nil
}

// CheckBoxes lists the boxes this node made for a check attempt, as
// [Local.CheckBoxes] lists a box root's, under this node's owner alone.
func (r *BoxService) CheckBoxes(ctx context.Context) (_ []CheckBox, err error) {
	defer r.boundTo(&err)
	boxes, err := r.list(ctx)
	if err != nil {
		return nil, err
	}
	var out []CheckBox
	for _, b := range boxes {
		if b.Check != "" {
			out = append(out, CheckBox{SandboxID: b.ID, Check: b.Check, Placement: Remote})
		}
	}
	return out, nil
}

// list is every box the service lists under this node's owner, a box listed
// under another owner, or with an id, turn or check no run's row may hold
// ([BoxService.idSaid]), dropped whatever the service answered.
func (r *BoxService) list(ctx context.Context) ([]boxproto.Box, error) {
	var answer boxproto.BoxList
	query := url.Values{boxproto.ParamOwner: {r.owner}}
	if err := r.call(ctx, r.callBudget, http.MethodGet, boxproto.RouteList, nil, query, nil, &answer); err != nil {
		return nil, err
	}
	out := answer.Boxes[:0]
	for _, b := range answer.Boxes {
		if b.Owner == r.owner && r.idSaid(b.ID) && (b.Turn == "" || r.idSaid(b.Turn)) &&
			(b.Check == "" || r.idSaid(b.Check)) {
			out = append(out, b)
		}
	}
	return out, nil
}

// box is the engine's handle on a box the service answered with, refused
// where the answer is not one the engine can drive: an id no run's row may
// hold, a state that is not the one asked for, or a home elsewhere. None of
// the service's values is repeated but a state this build knows.
func (r *BoxService) box(b boxproto.Box, want boxproto.BoxState) (*remoteBox, error) {
	switch {
	case !r.idSaid(b.ID):
		return nil, Because(WhyConfiguration, fmt.Errorf("sandbox: the box service answered a box id of %d "+
			"bytes that the protocol does not admit: 1 to %d bytes of printable ASCII", len(b.ID), remoteIDBytes))
	case b.State != want:
		return nil, Because(WhyConfiguration, fmt.Errorf("sandbox: the box service answered box %s in %s, "+
			"where the protocol answers %s", b.ID, boxStateSaid(b.State), want))
	case b.Home != boxproto.Home:
		return nil, Because(WhyConfiguration, fmt.Errorf("sandbox: remote box %s has its home elsewhere than "+
			"%s, where the protocol puts every box's home", b.ID, boxproto.Home))
	}
	return &remoteBox{remote: r, id: b.ID}, nil
}

// call sends one request bounded by budget and decodes its JSON answer into
// out, if any. An answer that does not decode is a service that does not speak
// the protocol, which no wait changes.
func (r *BoxService) call(ctx context.Context, budget time.Duration, method, route string, segments []string,
	query url.Values, body, out any) error {
	caller := ctx
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	resp, err := r.send(ctx, caller, method, route, segments, query, body)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, remoteAnswerBytes))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, remoteAnswerBytes)).Decode(out); err != nil {
		if ctx.Err() != nil {
			return unanswered(caller, fmt.Errorf("sandbox: the box service's answer to %s %s was cut off: %w",
				method, route, err))
		}
		return Because(WhyConfiguration, fmt.Errorf("sandbox: the box service's answer to %s %s does not "+
			"decode as the protocol's: %w", method, route, err))
	}
	return nil
}

// send sends one request to route with its wildcards filled by segments,
// answering a refusal as the error its code names ([remoteRefusal]); the caller
// closes a success's body. body is JSON-encoded unless it is an [io.Reader]. A
// request that did not end is classed by caller, the context the request's own
// bounds were derived from: one they cut off is a service that did not answer.
func (r *BoxService) send(ctx, caller context.Context, method, route string, segments []string, query url.Values,
	body any) (*http.Response, error) {
	var reader io.Reader
	contentType := ""
	switch b := body.(type) {
	case nil:
	case io.Reader:
		reader, contentType = b, "application/octet-stream"
	default:
		blob, err := json.Marshal(b)
		if err != nil {
			return nil, err
		}
		reader, contentType = bytes.NewReader(blob), "application/json"
	}
	// EACH ID ESCAPED ONCE: Path holds the segments as they are, RawPath as
	// they travel, so an id holding a slash or a space stays one segment.
	u := *r.base
	u.Path = r.base.Path + boxproto.Path(route, segments...)
	u.RawPath = r.base.EscapedPath() + boxproto.EscapedPath(route, segments...)
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	what := route
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, unanswered(caller, fmt.Errorf("sandbox: the box service did not answer %s: %w", what, err))
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	// A REDIRECT IS CLASSED BEFORE ANY CODE IS READ: its body is not the
	// protocol's, and where it points is told cut and without a password.
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, remoteRefusal(resp.StatusCode, boxproto.ProblemBody{
			Message: "a redirect to " + redirectSaid(resp.Header.Get("Location")) +
				", which the engine never follows",
		}, what)
	}
	return nil, remoteRefusal(resp.StatusCode, r.scrubbed(readProblem(resp)), what)
}

// remoteRefusalBytes is how much of a refusal is read to find its code: past
// any envelope a service writes, so a long message never hides the code. Only
// the message is cut to what a person reads ([httpx.RefusalBytes]).
const remoteRefusalBytes = 64 << 10

// readProblem is a refusal's envelope, its message cut, or, for a body that is
// not one, the body as a person reads it; a body that failed mid-read says so.
func readProblem(resp *http.Response) boxproto.ProblemBody {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, remoteRefusalBytes))
	var problem boxproto.Problem
	if json.Unmarshal(raw, &problem) == nil && problem.Error.Code != "" {
		problem.Error.Message = httpx.Refusal("text/plain", []byte(problem.Error.Message))
		return problem.Error
	}
	text := httpx.Refusal(resp.Header.Get("Content-Type"), raw)
	if err != nil {
		text = strings.TrimSpace(text + " (the body could not be read whole: " + err.Error() + ")")
	}
	return boxproto.ProblemBody{Message: text}
}

// remoteSaidBytes caps a service's own sentence in a refusal: it is stored as
// a probe's detail on the node status record and shown on the Models page, so
// a line is what a person reads, never a body a service chose to return.
const remoteSaidBytes = 512

// credentialEcho is a credential a service's sentence may echo back: a bearer
// token, or an Authorization header's value.
var credentialEcho = regexp.MustCompile(`(?i)(bearer\s+|authorization\s*[:=]\s*(?:bearer\s+)?)[^\s"',;]+`)

// scrubbed is p with the engine's token, and any credential its sentence
// echoes, taken out, the sentence cut to [remoteSaidBytes]: a refusal reaches
// logs, the status record and a person's screen.
//
// ITS CODE IS SHOWN ONLY WHERE THIS BUILD KNOWS IT: any other is a word the
// service chose, so it is replaced by [unknownCode]; the class falls to the
// status, as it would for any code this build does not know.
func (r *BoxService) scrubbed(p boxproto.ProblemBody) boxproto.ProblemBody {
	p.Message = r.said(p.Message, remoteSaidBytes)
	p.Kind = r.said(p.Kind, remoteKindBytes)
	if p.Code != "" && !p.Code.Valid() {
		p.Code = unknownCode
	}
	return p
}

// unknownCode stands for a refusal code this build does not know.
const unknownCode boxproto.Code = "an unknown code"

// remoteKindBytes caps what a service says a path is ("a named pipe").
const remoteKindBytes = 64

// THE ONE BOUND ON WHAT LEAVES THE CLIENT. Every error an exported call of the
// backend or of its boxes returns, and every read error of a stream they hand
// out, passes through [BoxService.bound]; ProbeRemote's detail is such an
// error's text. Whatever a service controls (a status or header line a
// transport quotes, a body, a redirect, an answer's fields) may hold the
// token, so no call trusts its own sites to have kept it out.

// remoteErrorBytes caps an error's text as it leaves the client: a probe's
// detail, a log line and the Models page each show one line.
const remoteErrorBytes = 1 << 10

// saidError is an error whose text has passed [BoxService.bound]. It unwraps to
// the error it bounds, so its class, sentinels and types are unchanged.
type saidError struct {
	text string
	err  error
}

func (e *saidError) Error() string { return e.text }
func (e *saidError) Unwrap() error { return e.err }

// bound is err with its text said ([BoxService.said]) and cut to
// [remoteErrorBytes]; nil stays nil. Saying a said text again changes nothing,
// so a call that returns another's bounded error may bound it again.
func (r *BoxService) bound(err error) error {
	if err == nil {
		return nil
	}
	return &saidError{text: r.said(err.Error(), remoteErrorBytes), err: err}
}

// boundTo bounds the error *err names, for an exported call's deferred return.
func (r *BoxService) boundTo(err *error) { *err = r.bound(*err) }

// said is text as the client lets it out: the engine's token taken out in
// every spelling a quoting, an escaping or a URL gives it, any credential it
// echoes redacted, every run of white space or control characters one space,
// and cut to most bytes.
func (r *BoxService) said(text string, most int) string {
	for _, form := range r.tokenForms() {
		text = strings.ReplaceAll(text, form, "[token]")
	}
	text = credentialEcho.ReplaceAllString(text, "${1}[redacted]")
	text = strings.Join(strings.FieldsFunc(text, func(c rune) bool {
		return unicode.IsSpace(c) || unicode.IsControl(c)
	}), " ")
	if len(text) > most {
		cut := most
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + "..."
	}
	return text
}

// tokenForms are the spellings of the token a text may carry it in: as it is,
// quoted by Go's %q (as a transport quotes a line it refused), escaped as JSON,
// and escaped into a URL's path or query.
func (r *BoxService) tokenForms() []string {
	quoted := strconv.Quote(r.token)
	escaped, _ := json.Marshal(r.token)
	forms := []string{r.token, quoted[1 : len(quoted)-1], string(escaped[1 : len(escaped)-1]),
		url.PathEscape(r.token), url.QueryEscape(r.token)}
	slices.SortFunc(forms, func(a, b string) int { return len(b) - len(a) })
	return slices.Compact(forms)
}

// idSaid reports whether id, a box's, job's, turn's or check's as a service
// answered it, may be taken onto a run's row and into a sentence: 1 to
// [remoteIDBytes] bytes of printable ASCII, and free of the token.
func (r *BoxService) idSaid(id string) bool {
	if id == "" || len(id) > remoteIDBytes || strings.Contains(id, r.token) {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x21 || id[i] > 0x7e {
			return false
		}
	}
	return true
}

// boxStateSaid and jobStateSaid name a state a service answered only where
// this build knows it.
func boxStateSaid(s boxproto.BoxState) string {
	if s.Valid() {
		return string(s)
	}
	return "an unknown state"
}

func jobStateSaid(s boxproto.JobState) string {
	if s.Valid() {
		return string(s)
	}
	return "an unknown state"
}

// boundReader is a stream the client hands out, its read errors bounded.
type boundReader struct {
	io.ReadCloser
	remote *BoxService
}

func (b boundReader) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = b.remote.bound(err)
	}
	return n, err
}

// versionName is a version as the protocol spells one; anything else a service
// lists is counted, never repeated, since its words may be anything.
var versionName = regexp.MustCompile(`^v[0-9]{1,3}$`)

// versionsSaid is the versions a service listed, as a person reads them: each
// spelled as the protocol spells one, at most eight, and a count of the rest.
func versionsSaid(versions []string) string {
	var named []string
	others := 0
	for _, v := range versions {
		if versionName.MatchString(v) && len(named) < 8 {
			named = append(named, v)
			continue
		}
		others++
	}
	switch {
	case len(named) == 0 && others == 0:
		return "no version"
	case others == 0:
		return strings.Join(named, ", ")
	case len(named) == 0:
		return fmt.Sprintf("%d versions this build cannot name", others)
	}
	return fmt.Sprintf("%s and %d more this build cannot name", strings.Join(named, ", "), others)
}

// redirectSaid is a redirect's target as an error may name it: its scheme and
// host alone, never its user, path, query or fragment, which a service fills
// as it likes. The text is said again as it leaves ([BoxService.bound]).
func redirectSaid(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "an address"
	}
	return u.Scheme + "://" + u.Host
}

// remoteRefusal is a service's refusal as the error its code names, else, for
// a code this build does not know, as its status classes it: 429 and 5xx clear
// with a wait, any other refusal (a redirect among them) with a change to the
// configuration.
func remoteRefusal(status int, p boxproto.ProblemBody, what string) error {
	return &remoteError{body: p, err: classRefusal(status, p,
		fmt.Errorf("sandbox: the box service refused %s (%d %s): %s", what, status, p.Code, p.Message))}
}

// remoteError is a service's refusal, carrying its body for the caller that
// reads more than its class ([remoteBox.Job], [fileRefusal]).
type remoteError struct {
	body boxproto.ProblemBody
	err  error
}

func (e *remoteError) Error() string                 { return e.err.Error() }
func (e *remoteError) Unwrap() error                 { return e.err }
func (e *remoteError) problem() boxproto.ProblemBody { return e.body }

// classRefusal is err, a refusal, marked as its code names.
func classRefusal(status int, p boxproto.ProblemBody, err error) error {
	switch p.Code {
	case boxproto.CodeBoxGone:
		return boxGone{err}
	case boxproto.CodeBoxPaused:
		return boxPaused{err}
	case boxproto.CodeNotJobProcess:
		return fmt.Errorf("%w: %w", ErrNotJobProcess, err)
	case boxproto.CodeNoJobGroup:
		return fmt.Errorf("%w: %w", ErrNoJobGroup, err)
	case boxproto.CodeUnauthorized, boxproto.CodeForbidden, boxproto.CodeInvalid, boxproto.CodeOutsideHome:
		return Because(WhyConfiguration, err)
	case boxproto.CodeAtCapacity, boxproto.CodeUnavailable:
		return Because(WhyProviderUnavailable, err)
	}
	if status == http.StatusTooManyRequests || status >= 500 {
		return Because(WhyProviderUnavailable, err)
	}
	return Because(WhyConfiguration, err)
}

// remoteBox is one box of a box service.
type remoteBox struct {
	remote  *BoxService
	id      string
	readCap int
}

var _ Sandbox = (*remoteBox)(nil)

func (b *remoteBox) ID() string   { return b.id }
func (b *remoteBox) Home() string { return boxproto.Home }

// Exec runs cmd to its end, bounded by its timeout (the setup default where
// it names none, which the service is told) and [remoteExecMargin].
func (b *remoteBox) Exec(ctx context.Context, cmd string, opts ExecOptions) (_ ExecResult, err error) {
	defer b.remote.boundTo(&err)
	if opts.TimeoutSec <= 0 {
		opts.TimeoutSec = DefaultSetupTimeout.Seconds()
	}
	budget := time.Duration(opts.TimeoutSec*float64(time.Second)) + remoteExecMargin
	var res boxproto.ExecResult
	err = b.remote.call(ctx, budget, http.MethodPost, boxproto.RouteExec, []string{b.id}, nil, command(cmd, opts), &res)
	if err != nil {
		return ExecResult{}, err
	}
	return ExecResult{ExitCode: res.ExitCode, Stdout: res.Stdout, Stderr: res.Stderr}, nil
}

func command(cmd string, opts ExecOptions) boxproto.Command {
	return boxproto.Command{Command: cmd, Env: opts.Env, Cwd: opts.Cwd, TimeoutSeconds: opts.TimeoutSec}
}

func (b *remoteBox) StartBackground(ctx context.Context, cmd string, opts ExecOptions) (_ string, err error) {
	defer b.remote.boundTo(&err)
	opts.TimeoutSec = 0
	var job boxproto.Job
	err = b.remote.call(ctx, b.remote.callBudget, http.MethodPost, boxproto.RouteStartJob, []string{b.id}, nil,
		command(cmd, opts), &job)
	if err != nil {
		return "", err
	}
	if !b.remote.idSaid(job.ID) {
		return "", Because(WhyConfiguration, fmt.Errorf("sandbox: remote box %s started a job with an id of %d "+
			"bytes that the protocol does not admit: 1 to %d bytes of printable ASCII", b.id, len(job.ID),
			remoteIDBytes))
	}
	return job.ID, nil
}

// Job is the job's state as its box says it. A job the box does not know is
// LOST: nothing that saw it run saw it end.
func (b *remoteBox) Job(ctx context.Context, commandID string) (_ JobState, err error) {
	defer b.remote.boundTo(&err)
	var job boxproto.Job
	err = b.remote.call(ctx, b.remote.callBudget, http.MethodGet, boxproto.RouteJob, []string{b.id, commandID},
		nil, nil, &job)
	var refused *remoteError
	switch {
	case errors.As(err, &refused) && refused.problem().Code == boxproto.CodeJobGone:
		return JobLost, nil
	case err != nil:
		return "", err
	}
	state := JobState(job.State)
	if !state.Valid() {
		return "", Because(WhyConfiguration, fmt.Errorf("sandbox: remote box %s answered job %s in %s",
			b.id, commandID, jobStateSaid(job.State)))
	}
	return state, nil
}

func (b *remoteBox) EndJob(ctx context.Context, commandID string, script int) (err error) {
	defer b.remote.boundTo(&err)
	if script < 2 {
		return fmt.Errorf("%w: pid %d", ErrNotJobProcess, script)
	}
	return b.remote.call(ctx, b.remote.callBudget, http.MethodPost, boxproto.RouteEndJob, []string{b.id, commandID},
		nil, boxproto.EndJob{PID: script}, nil)
}

// KillJob waits as long as the kill itself may take ([JobKillWait]) beyond
// the bookkeeping budget.
func (b *remoteBox) KillJob(ctx context.Context, commandID string) (err error) {
	defer b.remote.boundTo(&err)
	return b.remote.call(ctx, b.remote.callBudget+JobKillWait, http.MethodPost, boxproto.RouteKillJob,
		[]string{b.id, commandID}, nil, nil, nil)
}

func (b *remoteBox) WriteFile(ctx context.Context, path string, content []byte) (err error) {
	defer b.remote.boundTo(&err)
	return b.WriteStream(ctx, path, bytes.NewReader(content))
}

// WriteStream sends content as the request's body, which the service stages
// and renames over path only once it is whole. The body is read only until the
// call returns ([heldReader]), as the interface promises the caller, and the
// transfer is cut off once it goes [remoteHeaderBudget] without progress.
func (b *remoteBox) WriteStream(ctx context.Context, path string, content io.Reader) (err error) {
	defer b.remote.boundTo(&err)
	held := &heldReader{r: content}
	defer held.release()
	resp, err := b.remote.stream(ctx, held, http.MethodPut, boxproto.RouteWriteFile, b.id,
		url.Values{boxproto.ParamPath: {path}})
	if err != nil {
		return fileRefusal(err, path, true)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, remoteAnswerBytes))
	return resp.Body.Close()
}

// stream sends a request whose bytes may take as long as the caller's context
// lasts, cut off once it goes [remoteHeaderBudget] with no byte of its body
// taken and no answer begun: a service that hangs is cut off, a slow transfer
// is not.
func (r *BoxService) stream(ctx context.Context, body *heldReader, method, route, box string,
	query url.Values) (*http.Response, error) {
	caller := ctx
	ctx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(r.headerBudget, cancel)
	var payload any
	if body != nil {
		body.progress = func(reading bool) {
			if reading {
				timer.Stop()
				return
			}
			timer.Reset(r.headerBudget)
		}
		payload = io.Reader(body)
	}
	resp, err := r.send(ctx, caller, method, route, []string{box}, query, payload)
	timer.Stop()
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = readCloser{resp.Body, closeThen{resp.Body, cancel}}
	return resp, nil
}

// closeThen closes c, then calls after: a streamed answer's context lives as
// long as its body is read.
type closeThen struct {
	c     io.Closer
	after func()
}

func (t closeThen) Close() error {
	err := t.c.Close()
	t.after()
	return err
}

// heldReader reads its source only until released, and never closes it: a
// transport may go on reading a request's body after its answer arrives.
// progress is told as each read of the source starts and ends, so time spent
// waiting on the source is never counted against the service.
type heldReader struct {
	mu       sync.Mutex
	r        io.Reader
	released bool
	progress func(reading bool)
}

func (h *heldReader) Read(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.released {
		return 0, errors.New("sandbox: the write already returned")
	}
	if h.progress != nil {
		h.progress(true)
	}
	n, err := h.r.Read(p)
	if h.progress != nil {
		h.progress(false)
	}
	return n, err
}

func (h *heldReader) release() {
	h.mu.Lock()
	h.released = true
	h.mu.Unlock()
}

func (b *remoteBox) ReadFile(ctx context.Context, path string) (_ []byte, err error) {
	defer b.remote.boundTo(&err)
	r, _, err := b.OpenWhole(ctx, path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	content, err := io.ReadAll(r)
	if err != nil {
		return nil, unanswered(ctx, fmt.Errorf("sandbox: reading %s from remote box %s: %w", path, b.id, err))
	}
	return content, nil
}

// OpenWhole refuses a file past the read cap however it learns its size: the
// service's refusal, or a size it answered past the cap anyway.
func (b *remoteBox) OpenWhole(ctx context.Context, path string) (_ io.ReadCloser, _ int64, err error) {
	defer b.remote.boundTo(&err)
	limit := readLimit(b.readCap)
	r, size, err := b.open(ctx, path, url.Values{boxproto.ParamMax: {strconv.Itoa(limit)}}, int64(limit))
	if err == nil && size > int64(limit) {
		_ = r.Close()
		return nil, 0, &FileTooLargeError{Path: path, Limit: limit, Size: size}
	}
	return r, size, err
}

func (b *remoteBox) OpenFile(ctx context.Context, path string) (_ io.ReadCloser, err error) {
	defer b.remote.boundTo(&err)
	r, _, err := b.open(ctx, path, url.Values{}, -1)
	if err != nil {
		return nil, err
	}
	return r, nil
}

func (b *remoteBox) ReadTail(ctx context.Context, path string, n int) (_ FileTail, err error) {
	defer b.remote.boundTo(&err)
	r, size, err := b.OpenTail(ctx, path, int64(max(n, 0)))
	if err != nil {
		return FileTail{}, err
	}
	defer func() { _ = r.Close() }()
	data, err := io.ReadAll(r)
	if err != nil {
		return FileTail{}, unanswered(ctx, fmt.Errorf("sandbox: reading %s from remote box %s: %w", path, b.id, err))
	}
	return FileTail{Data: data, Size: size}, nil
}

func (b *remoteBox) OpenTail(ctx context.Context, path string, n int64) (_ io.ReadCloser, _ int64, err error) {
	defer b.remote.boundTo(&err)
	n = max(n, 0)
	return b.open(ctx, path, url.Values{boxproto.ParamTail: {strconv.FormatInt(n, 10)}}, n)
}

func (b *remoteBox) OpenRange(ctx context.Context, path string, off, n int64) (_ io.ReadCloser, _ int64, err error) {
	defer b.remote.boundTo(&err)
	if err = rangeRefused(path, off, n); err != nil {
		return nil, 0, err
	}
	query := url.Values{
		boxproto.ParamOffset: {strconv.FormatInt(off, 10)}, boxproto.ParamLength: {strconv.FormatInt(n, 10)},
	}
	return b.open(ctx, path, query, n)
}

// open reads path with query's mode, its body held to at most most bytes
// (unbounded where negative) and the file's size from [boxproto.HeaderFileSize],
// which an answer must carry.
func (b *remoteBox) open(ctx context.Context, path string, query url.Values, most int64) (io.ReadCloser, int64, error) {
	query.Set(boxproto.ParamPath, path)
	resp, err := b.remote.stream(ctx, nil, http.MethodGet, boxproto.RouteReadFile, b.id, query)
	if err != nil {
		var refused *remoteError
		if errors.As(err, &refused) && refused.problem().Code == boxproto.CodeFileTooLarge {
			return nil, 0, &FileTooLargeError{Path: path, Limit: readLimit(b.readCap), Size: refused.problem().Size}
		}
		return nil, 0, fileRefusal(err, path, false)
	}
	size, perr := strconv.ParseInt(resp.Header.Get(boxproto.HeaderFileSize), 10, 64)
	if perr != nil || size < 0 {
		_ = resp.Body.Close()
		return nil, 0, Because(WhyConfiguration, fmt.Errorf("sandbox: remote box %s answered %s with no "+
			"usable %s header, which the protocol requires", b.id, path, boxproto.HeaderFileSize))
	}
	body := boundReader{ReadCloser: resp.Body, remote: b.remote}
	if most >= 0 {
		return readCloser{io.LimitReader(body, most), body}, size, nil
	}
	return body, size, nil
}

// readCloser is a limited reader closing what it reads from.
type readCloser struct {
	io.Reader
	io.Closer
}

// fileRefusal is err with a not-regular-file refusal of path as the
// [NotRegularFileError] it names.
func fileRefusal(err error, path string, write bool) error {
	var refused *remoteError
	if errors.As(err, &refused) && refused.problem().Code == boxproto.CodeNotRegularFile {
		p := refused.problem()
		kind := p.Kind
		if kind == "" {
			kind = "something else"
		}
		return &NotRegularFileError{Path: path, Kind: kind, Write: write, OnTheWay: p.OnTheWay}
	}
	return err
}

func (b *remoteBox) Touch(ctx context.Context) (err error) {
	defer b.remote.boundTo(&err)
	return b.remote.call(ctx, b.remote.callBudget, http.MethodPost, boxproto.RouteTouch, []string{b.id}, nil, nil, nil)
}

func (b *remoteBox) Pause(ctx context.Context) (err error) {
	defer b.remote.boundTo(&err)
	return b.remote.call(ctx, b.remote.callBudget, http.MethodPost, boxproto.RoutePause, []string{b.id}, nil, nil, nil)
}

// Close removes the box; one already gone is closed.
func (b *remoteBox) Close(ctx context.Context) (err error) {
	defer b.remote.boundTo(&err)
	return b.remote.Kill(ctx, b.id)
}
