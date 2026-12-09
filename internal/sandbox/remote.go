package sandbox

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/http/httpguts"

	"github.com/crewlet/crewlet/internal/boxproto"
	"github.com/crewlet/crewlet/internal/hostbox"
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
	// echo finds the token in a text or an id in any spelling of
	// [tokenForms], in any case.
	echo *regexp.Regexp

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
		echo: tokenEcho(opts.Token), callBudget: remoteCallBudget, headerBudget: remoteHeaderBudget}, nil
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
		return Because(WhyConfiguration, fmt.Errorf("sandbox: the box service does not speak %s of the remote "+
			"box protocol, which this engine speaks (%s)", boxproto.Version, versionsSaid(answer.Versions)))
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
	if refused := refuseHostLogin(spec, "a remote box"); refused != nil {
		return nil, refused
	}
	var answer boxproto.Box
	if err = r.call(ctx, r.callBudget, http.MethodPost, boxproto.RouteCreate, nil, nil,
		leasedCreate(r.owner, r.grace, spec), &answer); err != nil {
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

// leasedCreate is spec's box as the protocol makes it under owner: a running
// box's lease runs [remoteLeaseMargin] past the host grace, a paused one's its
// pause TTL further, so a box its node stopped touching ends on its side.
func leasedCreate(owner string, grace time.Duration, spec Spec) boxproto.CreateBox {
	pauseTTL := time.Duration(spec.PauseTTLSec * float64(time.Second))
	lease := grace + remoteLeaseMargin
	return boxproto.CreateBox{
		Owner: owner, Turn: spec.TurnID, Check: spec.Check, Harness: spec.Harness, Env: spec.Env,
		LeaseSeconds:       lease.Seconds(),
		PausedLeaseSeconds: (pauseTTL + lease).Seconds(),
	}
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
func (r *BoxService) Attach(ctx context.Context, sandboxID string) (Sandbox, error) {
	box, _, err := r.attach(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	return box, nil
}

// attach is [BoxService.Attach] with what the service says the box has used,
// nil where it says nothing.
func (r *BoxService) attach(ctx context.Context, sandboxID string) (_ *remoteBox, _ *boxproto.Usage, err error) {
	defer r.boundTo(&err)
	answer, err := r.read(ctx, sandboxID)
	if err != nil {
		return nil, nil, err
	}
	if answer.State == boxproto.StatePaused {
		return nil, nil, boxPaused{errors.New("sandbox: the remote box is paused")}
	}
	box, err := r.box(answer, boxproto.StateRunning)
	if err != nil {
		return nil, nil, err
	}
	return box, answer.Usage, nil
}

// read is the service's answer for a box, without waking or touching it.
func (r *BoxService) read(ctx context.Context, sandboxID string) (boxproto.Box, error) {
	var answer boxproto.Box
	err := r.call(ctx, r.callBudget, http.MethodGet, boxproto.RouteBox, []string{sandboxID}, nil, nil, &answer)
	return answer, err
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
			"bytes that the protocol does not admit: 1 to %d bytes of printable ASCII holding no spelling of "+
			"the engine's token", len(b.ID), remoteIDBytes))
	case b.State != want:
		return nil, Because(WhyConfiguration, fmt.Errorf("sandbox: the box service answered a box in %s, "+
			"where the protocol answers %s", boxStateSaid(b.State), want))
	case b.Home != boxproto.Home:
		return nil, Because(WhyConfiguration, fmt.Errorf("sandbox: the box service answered a box with its "+
			"home elsewhere than %s, where the protocol puts every box's home", boxproto.Home))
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
			return unanswered(caller, fmt.Errorf("sandbox: the box service's answer to %s was cut off: %w",
				route, failureSaid(caller, ctx, err)))
		}
		return Because(WhyConfiguration, fmt.Errorf("sandbox: the box service's answer to %s %w", route,
			errNotProtocol))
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
		return nil, Because(WhyConfiguration, fmt.Errorf("sandbox: a request to %s could not be made", route))
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, unanswered(caller, fmt.Errorf("sandbox: the box service did not answer %s: %w", route,
			failureSaid(caller, ctx, err)))
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	// A REDIRECT IS CLASSED BEFORE ANY CODE IS READ: its body is not the
	// protocol's, and where it points is never repeated.
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, remoteRefusal(resp.StatusCode, boxproto.ProblemBody{}, route)
	}
	return nil, remoteRefusal(resp.StatusCode, readProblem(resp), route)
}

// NO WORD OF A SERVICE'S LEAVES THE CLIENT (ADR-0188). An error says the route,
// the HTTP status and what this build names in closed words: a refusal's code,
// a file's kind, a box's or a job's state, how many versions a service lists,
// and why a request went unanswered. A service's message, body, headers,
// redirect target, version names and ids are never repeated, so nothing it
// writes can carry the token, or anything else, into a log, the node's status
// record or a person's screen.

// The closed reasons a request to the service ended without an answer.
var (
	errNotInTime   = errors.New("it did not answer in time")
	errNotReached  = errors.New("it could not be reached")
	errTLSRefused  = errors.New("its TLS certificate or handshake was refused")
	errNotHTTP     = errors.New("it answered outside HTTP")
	errBrokeOff    = errors.New("the connection broke off")
	errStreamBroke = errors.New("its answer broke off")
	errNotProtocol = errors.New("does not decode as the protocol's")
)

// failureSaid is why a request ended without an answer, in closed words: the
// caller's cancel as context.Canceled, a deadline or timeout as not in time,
// a dial anywhere in err (a proxy's among them) as not reached, TLS as refused,
// a connection closed or reset with no answer, or failing to read, write or
// reach its proxy, as broken off, and
// anything else as an answer outside HTTP. err's own text, which may quote
// what the service sent, is never kept.
func failureSaid(caller, ctx context.Context, err error) error {
	var (
		netErr  net.Error
		opErr   *net.OpError
		dnsErr  *net.DNSError
		certErr *tls.CertificateVerificationError
		alert   tls.AlertError
		record  tls.RecordHeaderError
		unknown x509.UnknownAuthorityError
		host    x509.HostnameError
		invalid x509.CertificateInvalidError
	)
	switch {
	case errors.Is(caller.Err(), context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil ||
		(errors.As(err, &netErr) && netErr.Timeout()):
		return fmt.Errorf("%w: %w", errNotInTime, context.DeadlineExceeded)
	case errors.As(err, &certErr) || errors.As(err, &alert) || errors.As(err, &record) ||
		errors.As(err, &unknown) || errors.As(err, &host) || errors.As(err, &invalid):
		return errTLSRefused
	case errors.As(err, &dnsErr) || dialFailed(err):
		return errNotReached
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) ||
		(errors.As(err, &opErr) && slices.Contains([]string{"read", "write", "proxyconnect"}, opErr.Op)):
		return errBrokeOff
	}
	return errNotHTTP
}

// dialFailed reports whether a dial failed anywhere in err, beneath any other
// network error: a proxy's dial is wrapped in the proxy's own.
func dialFailed(err error) bool {
	var op *net.OpError
	for errors.As(err, &op) {
		if op.Op == "dial" {
			return true
		}
		err = op.Err
	}
	return false
}

// remoteRefusalBytes is how much of a refusal is read to find its code: past
// any envelope a service writes, so a long message never hides the code.
const remoteRefusalBytes = 64 << 10

// readProblem is a refusal's envelope in closed words: its code where this
// build knows it ([unknownCode] for any other), the size of a file too large,
// and a path's kind ([boxproto.FileKindSaid]). Its message, and a body that is
// no envelope, are read and dropped.
func readProblem(resp *http.Response) boxproto.ProblemBody {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, remoteRefusalBytes))
	var problem boxproto.Problem
	if json.Unmarshal(raw, &problem) != nil || problem.Error.Code == "" {
		return boxproto.ProblemBody{}
	}
	said := boxproto.ProblemBody{Code: problem.Error.Code, Size: max(problem.Error.Size, 0),
		OnTheWay: problem.Error.OnTheWay}
	if !said.Code.Valid() {
		said.Code = unknownCode
	}
	if said.Code == boxproto.CodeNotRegularFile {
		said.Kind = boxproto.FileKindSaid(problem.Error.Kind)
	}
	return said
}

// credentialEcho is a credential a text may echo back: a bearer token, or an
// Authorization header's value.
var credentialEcho = regexp.MustCompile(`(?i)(bearer\s+|authorization\s*[:=]\s*(?:bearer\s+)?)[^\s"',;]+`)

// unknownCode stands for a refusal code this build does not know.
const unknownCode boxproto.Code = "an unknown code"

// THE ONE BOUND ON WHAT LEAVES THE CLIENT. Every error an exported call of the
// backend or of its boxes returns, and every read error of a stream they hand
// out, passes through [BoxService.bound]; ProbeRemote's detail is such an
// error's text. Errors are built from the engine's words alone (see "No word
// of a service's"), so the bound is defence in depth: a future site that let a
// service's word through would still not carry the token out.

// remoteErrorBytes caps an error's text as it leaves the client: a probe's
// detail, a log line and the Models page each show one line.
const remoteErrorBytes = 1 << 10

// saidError is an error whose text has passed [BoxService.bound]. It unwraps to
// the error it bounds, so its class, sentinels and types are unchanged; every
// link of that chain is built from the engine's words.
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

// said is text as the client lets it out, in this order, so no cut can split
// what the scrub looks for: every run of white space or control characters
// one space, the engine's token taken out of the whole text in every spelling
// of [tokenForms] in any case, any credential it echoes redacted, and only
// then cut to most bytes.
func (r *BoxService) said(text string, most int) string {
	text = strings.Join(strings.FieldsFunc(text, func(c rune) bool {
		return unicode.IsSpace(c) || unicode.IsControl(c)
	}), " ")
	text = r.echo.ReplaceAllString(text, "[token]")
	text = credentialEcho.ReplaceAllString(text, "${1}[redacted]")
	if len(text) > most {
		cut := most
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + "..."
	}
	return text
}

// tokenForms are the spellings of token a text may carry it in: as it is,
// quoted by Go's %q (as a transport quotes a line it refused), escaped as JSON,
// escaped into a URL's path or query, and in base64, padded or not, standard
// or for URLs; longest first, so a longer spelling is found before a shorter
// one inside it.
func tokenForms(token string) []string {
	quoted := strconv.Quote(token)
	escaped, _ := json.Marshal(token)
	raw := []byte(token)
	forms := []string{token, quoted[1 : len(quoted)-1], string(escaped[1 : len(escaped)-1]),
		url.PathEscape(token), url.QueryEscape(token),
		base64.StdEncoding.EncodeToString(raw), base64.RawStdEncoding.EncodeToString(raw),
		base64.URLEncoding.EncodeToString(raw), base64.RawURLEncoding.EncodeToString(raw)}
	slices.Sort(forms)
	forms = slices.Compact(forms)
	slices.SortStableFunc(forms, func(a, b string) int { return len(b) - len(a) })
	return forms
}

// tokenEcho matches token in any of [tokenForms], in any case: a URL escape
// may be written in lower case, and a service may fold any of it.
func tokenEcho(token string) *regexp.Regexp {
	forms := tokenForms(token)
	for i, form := range forms {
		forms[i] = regexp.QuoteMeta(form)
	}
	return regexp.MustCompile("(?i)" + strings.Join(forms, "|"))
}

// idSaid reports whether id, a box's, job's, turn's or check's as a service
// answered it, may leave the client, as the opaque handle a run's row, a log
// line and the next request carry: 1 to [remoteIDBytes] bytes of printable
// ASCII, holding the token in none of [tokenForms], in any case.
func (r *BoxService) idSaid(id string) bool {
	if id == "" || len(id) > remoteIDBytes || r.echo.MatchString(id) {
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

// boundReader is a stream the client hands out: a read that fails says why in
// closed words ([errStreamBroke], or the caller's cancel or deadline), never
// the transport's own text, which may quote what the service sent.
type boundReader struct {
	io.ReadCloser
	remote *BoxService
}

func (b boundReader) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == nil || errors.Is(err, io.EOF) {
		return n, err
	}
	if errors.Is(err, context.Canceled) {
		return n, b.remote.bound(fmt.Errorf("sandbox: reading a remote box's file: %w", context.Canceled))
	}
	why := errStreamBroke
	if errors.Is(err, context.DeadlineExceeded) {
		why = fmt.Errorf("%w: %w", errNotInTime, context.DeadlineExceeded)
	}
	return n, b.remote.bound(Because(WhyProviderUnavailable, fmt.Errorf("sandbox: reading a remote box's "+
		"file: %w", why)))
}

// versionsSaid is how many versions a service listed, never their names: a
// service writes them, so they are counted.
func versionsSaid(versions []string) string {
	if len(versions) == 1 {
		return "it lists 1 other version"
	}
	return fmt.Sprintf("it lists %d other versions", len(versions))
}

// remoteRefusal is a service's refusal as the error its code names, else, for
// a code this build does not know, as its status classes it: 429 and 5xx clear
// with a wait, any other refusal (a redirect among them) with a change to the
// configuration. Its words are the route, the status and the code alone.
func remoteRefusal(status int, p boxproto.ProblemBody, route string) error {
	code := "and no code"
	if p.Code != "" {
		code = string(p.Code)
	}
	return &remoteError{body: p, err: classRefusal(status, p,
		fmt.Errorf("sandbox: the box service refused %s (%d, %s)", route, status, code))}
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
		return "", Because(WhyConfiguration, fmt.Errorf("sandbox: a remote box started a job with an id of %d "+
			"bytes that the protocol does not admit: 1 to %d bytes of printable ASCII holding no spelling of "+
			"the engine's token", len(job.ID), remoteIDBytes))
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
		return "", Because(WhyConfiguration, fmt.Errorf("sandbox: a remote box answered a job in %s",
			jobStateSaid(job.State)))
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
		url.Values{boxproto.ParamPath: {inBox(path)}})
	if failed := held.failed.Load(); failed != nil {
		if err == nil {
			_ = resp.Body.Close()
		}
		return &contentUnread{err: *failed}
	}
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
// waiting on the source is never counted against the service. failed keeps the
// source's own error, so a write whose content failed is never blamed on the
// service ([remoteBox.WriteStream]).
type heldReader struct {
	mu       sync.Mutex
	r        io.Reader
	released bool
	progress func(reading bool)
	failed   atomic.Pointer[error]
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
	if err != nil && !errors.Is(err, io.EOF) {
		h.failed.CompareAndSwap(nil, &err)
	}
	return n, err
}

// errContentUnread is a write whose own content failed to read: the engine's
// failure, which no wait on the service clears.
var errContentUnread = errors.New("sandbox: the content to write could not be read")

// contentUnread is [errContentUnread], wrapping the source's own error so a
// caller still finds it (its cancel among them); its text is the engine's
// closed words alone.
type contentUnread struct{ err error }

func (e *contentUnread) Error() string   { return errContentUnread.Error() }
func (e *contentUnread) Unwrap() []error { return []error{errContentUnread, e.err} }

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
		return nil, err
	}
	return content, nil
}

// OpenWhole refuses a file past the read cap however it learns its size: the
// service's refusal, or a size it answered past the cap anyway.
func (b *remoteBox) OpenWhole(ctx context.Context, path string) (_ io.ReadCloser, _ int64, err error) {
	defer b.remote.boundTo(&err)
	limit := readLimit(b.readCap)
	r, size, err := b.open(ctx, path, url.Values{boxproto.ParamMax: {strconv.Itoa(limit)}}, wholeSpan)
	if err == nil && size > int64(limit) {
		_ = r.Close()
		return nil, 0, &FileTooLargeError{Path: path, Limit: limit, Size: size}
	}
	return readBody(r, size, err)
}

func (b *remoteBox) OpenFile(ctx context.Context, path string) (_ io.ReadCloser, err error) {
	defer b.remote.boundTo(&err)
	r, _, err := b.open(ctx, path, url.Values{}, wholeSpan)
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
		return FileTail{}, err
	}
	return FileTail{Data: data, Size: size}, nil
}

func (b *remoteBox) OpenTail(ctx context.Context, path string, n int64) (_ io.ReadCloser, _ int64, err error) {
	defer b.remote.boundTo(&err)
	n = max(n, 0)
	return readBody(b.open(ctx, path, url.Values{boxproto.ParamTail: {strconv.FormatInt(n, 10)}},
		func(size int64) (int64, int64) { from := max(size-n, 0); return from, size - from }))
}

func (b *remoteBox) OpenRange(ctx context.Context, path string, off, n int64) (_ io.ReadCloser, _ int64, err error) {
	defer b.remote.boundTo(&err)
	if err = rangeRefused(path, off, n); err != nil {
		return nil, 0, err
	}
	query := url.Values{
		boxproto.ParamOffset: {strconv.FormatInt(off, 10)}, boxproto.ParamLength: {strconv.FormatInt(n, 10)},
	}
	return readBody(b.open(ctx, path, query, func(size int64) (int64, int64) {
		from := min(off, size)
		return from, min(n, size-from)
	}))
}

// wholeSpan is the span of a read of a file's whole: its every byte at the open.
func wholeSpan(size int64) (int64, int64) { return 0, size }

// readBody is a read's answer as a box's open returns it: no body where it failed.
func readBody(r *remoteRead, size int64, err error) (io.ReadCloser, int64, error) {
	if err != nil {
		return nil, 0, err
	}
	return r, size, nil
}

// inBox is path as the protocol names it, an absolute path in its home: a
// home-relative one, or one under "~/", is the home's as a local box reads it
// (hostbox.InHome, a setup step's files and [GitAccessFile] among them). Any
// other path is sent as written, for the service to refuse.
func inBox(path string) string {
	if rel, ok := hostbox.InHome(boxproto.Home, path); ok && !strings.HasPrefix(path, "/") {
		return boxproto.Home + "/" + filepath.ToSlash(rel)
	}
	return path
}

// open reads path with query's mode, its body held to the span of the file
// span names by the file's size at the open (where the range begins, and how
// many bytes it holds), the file's size from [boxproto.HeaderFileSize]
// and the open it read from [boxproto.HeaderFileIdentity], which an answer
// must carry.
func (b *remoteBox) open(ctx context.Context, path string, query url.Values,
	span func(size int64) (from, n int64)) (*remoteRead, int64, error) {
	query.Set(boxproto.ParamPath, inBox(path))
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
		return nil, 0, Because(WhyConfiguration, fmt.Errorf("sandbox: a remote box answered a read with no "+
			"usable %s header, which the protocol requires", boxproto.HeaderFileSize))
	}
	id, ierr := ParseFileIdentity(resp.Header.Get(boxproto.HeaderFileIdentity))
	if ierr != nil {
		_ = resp.Body.Close()
		return nil, 0, Because(WhyConfiguration, fmt.Errorf("sandbox: a remote box answered a read with no "+
			"usable %s header, which the protocol requires: a box service older than this engine cannot say "+
			"whether what it served was one version of the file; update it", boxproto.HeaderFileIdentity))
	}
	from, n := span(size)
	raw := boundReader{ReadCloser: resp.Body, remote: b.remote}
	return &remoteRead{
		limited: io.LimitReader(raw, n), raw: raw, resp: resp, box: b, path: path, opened: id, from: from, most: n,
	}, size, nil
}

// remoteRead is a remote box's read of a file: told what became of the file
// ([ChangeOf]) as the service's trailer says of the read and a later read of
// the same path says of the file since, and read again ([ReadAgain]) by a
// ranged read of the path that names the same file. Its later reads live as
// long as its own request, whose context they take: a body's methods carry
// none.
type remoteRead struct {
	limited io.Reader
	raw     io.ReadCloser
	resp    *http.Response
	box     *remoteBox
	path    string
	opened  FileIdentity
	// from and most are the range the open read: where it began in the file
	// and the most bytes the answer may carry. read is how many it has.
	from, most, read int64
	// ended is an answer read to its end; past is one that carried more
	// than most.
	ended, past bool
}

func (r *remoteRead) Read(p []byte) (int, error) {
	n, err := r.limited.Read(p)
	r.read += int64(n)
	return n, err
}

func (r *remoteRead) Close() error { return r.raw.Close() }

// Identity implements [IdentityOf].
func (r *remoteRead) Identity() FileIdentity { return r.opened }

// told is the service's trailer: what became of the file by the end of its
// read, the rest of the answer read for it. An answer past what it may carry,
// or one ending without the trailer, is [FileChanged].
func (r *remoteRead) told() (FileChange, error) {
	if !r.ended {
		extra, err := io.Copy(io.Discard, io.LimitReader(r.raw, r.most-r.read+1))
		if err != nil {
			return "", err
		}
		r.ended, r.past = true, r.read+extra > r.most
	}
	if r.past {
		return FileChanged, nil
	}
	if c := FileChange(r.resp.Trailer.Get(boxproto.HeaderFileChange)); c.Valid() {
		return c, nil
	}
	return FileChanged, nil
}

// Change implements [ChangeOf]: the worse of the service's trailer, which
// covers the read, and a later read of the path, which covers the file since
// where it is still the same file. A file replaced at its path since is the
// trailer's alone: what was read is no longer at the path to change.
func (r *remoteRead) Change() (FileChange, error) {
	told, err := r.told()
	if err != nil || told == FileChanged || r.opened.Absent {
		return told, err
	}
	now, _, err := r.box.open(r.resp.Request.Context(), r.path, url.Values{
		boxproto.ParamOffset: {"0"}, boxproto.ParamLength: {"0"},
	}, func(int64) (int64, int64) { return 0, 0 })
	if err != nil {
		return "", err
	}
	_ = now.Close()
	if !r.opened.SameFile(now.opened) {
		return told, nil
	}
	if since := r.opened.Change(now.opened); since != FileUnchanged {
		return since, nil
	}
	return told, nil
}

// ReadAgain implements [ReadAgain]: a ranged read of the path within the
// range the open read, refused [ErrCannotReadAgain] where the path no longer
// names the file the open opened.
func (r *remoteRead) ReadAgain(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("sandbox: a negative offset")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if r.opened.Absent || off >= r.most {
		return 0, io.EOF
	}
	want := min(int64(len(p)), r.most-off)
	again, _, err := r.box.open(r.resp.Request.Context(), r.path, url.Values{
		boxproto.ParamOffset: {strconv.FormatInt(r.from+off, 10)},
		boxproto.ParamLength: {strconv.FormatInt(want, 10)},
	}, func(size int64) (int64, int64) {
		from := min(r.from+off, size)
		return from, min(want, size-from)
	})
	if err != nil {
		return 0, err
	}
	defer func() { _ = again.Close() }()
	if !r.opened.SameFile(again.opened) {
		return 0, fmt.Errorf("%w: %s is no longer the file the read opened", ErrCannotReadAgain, r.path)
	}
	n, err := io.ReadFull(again, p[:want])
	if errors.Is(err, io.ErrUnexpectedEOF) || err == nil && n < len(p) {
		err = io.EOF
	}
	return n, err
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
		return &NotRegularFileError{Path: path, Kind: p.Kind, Write: write, OnTheWay: p.OnTheWay}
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
