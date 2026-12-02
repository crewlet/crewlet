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
	"strconv"
	"strings"
	"sync"
	"time"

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
	// URL is the box service's base URL: https, or http to a loopback host.
	URL string
	// Token is the bearer credential the service knows this engine by.
	Token string
	// Owner is this node's name, which every box it makes is listed under.
	Owner string
	// HostGrace is how long a running box may go untouched before its
	// service removes it ([DefaultHostGrace] where zero): the cutoff the
	// orphan reaper applies to a local box.
	HostGrace time.Duration
	// Client sends every request; nil takes the shared transport
	// ([httpx.Client]). Each request is bounded by its own context.
	Client *http.Client
}

// BoxService is the backend of the [Remote] cell: a box service it drives over the protocol.
type BoxService struct {
	base   *url.URL
	token  string
	owner  string
	grace  time.Duration
	client *http.Client
}

var _ Provider = (*BoxService)(nil)

// remoteAnswerBytes bounds a JSON answer read into memory: an exec's two
// streams at a local box's capture limit each, escaped, with room to spare.
const remoteAnswerBytes = 8 * captureLimit

// NewBoxService validates the options.
func NewBoxService(opts BoxServiceOptions) (*BoxService, error) {
	base, err := RemoteServiceURL(opts.URL)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.Token) == "" {
		return nil, errors.New("sandbox: a remote box service needs the token it knows this engine by")
	}
	if strings.TrimSpace(opts.Owner) == "" {
		return nil, errors.New("sandbox: a remote box is made under the name of the node that drives it, and none was given")
	}
	if opts.HostGrace <= 0 {
		opts.HostGrace = DefaultHostGrace
	}
	if opts.Client == nil {
		opts.Client = httpx.Client(0)
	}
	return &BoxService{base: base, token: opts.Token, owner: opts.Owner, grace: opts.HostGrace, client: opts.Client}, nil
}

// RemoteServiceURL is raw as a box service's base URL, or why it cannot be one:
// absolute, https, or http to a loopback host alone, since every request
// carries the engine's token and every box is made with its run's credentials.
func RemoteServiceURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	switch {
	case err != nil:
		return nil, fmt.Errorf("sandbox: the box service URL %q does not parse: %w", raw, err)
	case u.Host == "" || (u.Scheme != "https" && u.Scheme != "http"):
		return nil, fmt.Errorf("sandbox: the box service URL %q is not an absolute http or https URL", raw)
	case u.Scheme == "http" && !LoopbackHost(u.Hostname()):
		return nil, fmt.Errorf("sandbox: the box service URL %q is plain http to another machine, which would "+
			"send the engine's token and every run's credentials in the clear: use https", raw)
	case u.RawQuery != "" || u.Fragment != "" || u.User != nil:
		return nil, fmt.Errorf("sandbox: the box service URL %q carries a query, a fragment or a user, which "+
			"the protocol's routes would not keep", raw)
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	return u, nil
}

// Service asks the box service which protocol versions it speaks, and refuses
// one that does not speak this build's: the readiness probe of the cell.
func (r *BoxService) Service(ctx context.Context) error {
	var answer boxproto.Service
	if err := r.call(ctx, http.MethodGet, boxproto.Path(boxproto.RouteService), nil, nil, &answer); err != nil {
		return err
	}
	if !answer.Speaks() {
		return Because(WhyConfiguration, fmt.Errorf("sandbox: the box service speaks %s of the remote box "+
			"protocol, and this engine speaks %s", strings.Join(answer.Versions, ", "), boxproto.Version))
	}
	return nil
}

// Create makes a box for spec's run or check.
//
// A LOGIN OF THE ENGINE HOST IS REFUSED: it is a file on this host that a local
// box is seeded from and writes back to, and handing it to another machine is
// a decision configuration makes, not a backend.
func (r *BoxService) Create(ctx context.Context, spec Spec) (Sandbox, error) {
	if spec.Placement != Remote {
		return nil, fmt.Errorf("sandbox: the remote backend makes boxes in the %q cell, not %q", Remote, spec.Placement)
	}
	if len(spec.CredentialFiles) > 0 {
		return nil, Because(WhyConfiguration, errors.New("sandbox: a remote box takes no login file of the "+
			"engine host: sign its harness in with a credential its entry names"))
	}
	pauseTTL := time.Duration(spec.PauseTTLSec * float64(time.Second))
	req := boxproto.CreateBox{
		Owner: r.owner, Turn: spec.TurnID, Check: spec.Check, Harness: spec.Harness, Env: spec.Env,
		LeaseSeconds:       r.grace.Seconds(),
		PausedLeaseSeconds: (pauseTTL + r.grace).Seconds(),
	}
	var box boxproto.Box
	if err := r.call(ctx, http.MethodPost, boxproto.Path(boxproto.RouteCreate), nil, req, &box); err != nil {
		return nil, err
	}
	return r.box(box)
}

// Connect reaches a box by id, resuming it where it is paused.
func (r *BoxService) Connect(ctx context.Context, sandboxID string) (Sandbox, error) {
	var box boxproto.Box
	if err := r.call(ctx, http.MethodPost, boxproto.Path(boxproto.RouteResume, sandboxID), nil, nil, &box); err != nil {
		return nil, err
	}
	return r.box(box)
}

// Attach reaches a box by id without resuming it: a paused one is
// [ErrBoxPaused], since the protocol promises no read of a paused box.
func (r *BoxService) Attach(ctx context.Context, sandboxID string) (Sandbox, error) {
	var box boxproto.Box
	if err := r.call(ctx, http.MethodGet, boxproto.Path(boxproto.RouteBox, sandboxID), nil, nil, &box); err != nil {
		return nil, err
	}
	if box.State == boxproto.StatePaused {
		return nil, boxPaused{fmt.Errorf("sandbox: remote box %s is paused", sandboxID)}
	}
	return r.box(box)
}

// Kill removes a box by id without resuming it; one already gone is no error.
func (r *BoxService) Kill(ctx context.Context, sandboxID string) error {
	err := r.call(ctx, http.MethodDelete, boxproto.Path(boxproto.RouteRemove, sandboxID), nil, nil, nil)
	if errors.Is(err, ErrBoxGone) {
		return nil
	}
	return err
}

// RunBoxes lists the boxes this node made for a run, for its host's sweep
// ([Manager.HostBoxes]), as [Local.RunBoxes] lists a box root's.
func (r *BoxService) RunBoxes() ([]HostBox, error) {
	boxes, err := r.list()
	var out []HostBox
	for _, b := range boxes {
		if b.Turn != "" {
			out = append(out, HostBox{SandboxID: b.ID, TurnID: b.Turn, Placement: Remote})
		}
	}
	return out, err
}

// CheckBoxes lists the boxes this node made for a check attempt.
func (r *BoxService) CheckBoxes() ([]CheckBox, error) {
	boxes, err := r.list()
	var out []CheckBox
	for _, b := range boxes {
		if b.Check != "" {
			out = append(out, CheckBox{SandboxID: b.ID, Check: b.Check, Placement: Remote})
		}
	}
	return out, err
}

// remoteListBudget bounds one listing: a sweep that cannot list moves on and
// lists again on its next tick.
const remoteListBudget = 30 * time.Second

func (r *BoxService) list() ([]boxproto.Box, error) {
	ctx, cancel := context.WithTimeout(context.Background(), remoteListBudget)
	defer cancel()
	var answer boxproto.BoxList
	query := url.Values{boxproto.ParamOwner: {r.owner}}
	if err := r.call(ctx, http.MethodGet, boxproto.Path(boxproto.RouteList), query, nil, &answer); err != nil {
		return nil, err
	}
	return answer.Boxes, nil
}

// box is the engine's handle on a box the service answered with.
func (r *BoxService) box(b boxproto.Box) (*remoteBox, error) {
	if b.ID == "" {
		return nil, Because(WhyProviderUnavailable, errors.New("sandbox: the box service answered a box with no id"))
	}
	if b.Home != boxproto.Home {
		return nil, Because(WhyConfiguration, fmt.Errorf("sandbox: remote box %s has its home at %q, and the "+
			"protocol puts every box's home at %s", b.ID, b.Home, boxproto.Home))
	}
	return &remoteBox{remote: r, id: b.ID}, nil
}

// call sends one request and decodes its JSON answer into out, if any. body is
// JSON-encoded unless it is an [io.Reader], sent as it is.
func (r *BoxService) call(ctx context.Context, method, path string, query url.Values, body, out any) error {
	resp, err := r.send(ctx, method, path, query, body)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, remoteAnswerBytes))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, remoteAnswerBytes)).Decode(out); err != nil {
		return Because(WhyProviderUnavailable, fmt.Errorf("sandbox: the box service's answer to %s %s "+
			"does not decode: %w", method, path, err))
	}
	return nil
}

// send sends one request, answering a refusal as the error its code names
// ([remoteRefusal]); the caller closes a success's body.
func (r *BoxService) send(ctx context.Context, method, path string, query url.Values, body any) (*http.Response, error) {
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
	u := *r.base
	u.Path += path
	u.RawPath = ""
	if r.base.RawPath != "" || strings.Contains(path, "%") {
		u.RawPath = r.base.EscapedPath() + path
	}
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
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, unanswered(ctx, fmt.Errorf("sandbox: the box service did not answer %s %s: %w", method, path, err))
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	var problem boxproto.Problem
	blob, _ := io.ReadAll(io.LimitReader(resp.Body, remoteAnswerBytes))
	_ = json.Unmarshal(blob, &problem)
	if problem.Error.Message == "" {
		problem.Error.Message = httpx.Refusal(resp.Header.Get("Content-Type"), blob)
	}
	return nil, remoteRefusal(resp.StatusCode, problem.Error, method+" "+path)
}

// remoteRefusal is a service's refusal as the error its code names, else, for
// a code this build does not know, as its status classes it: 429 and 5xx clear
// with a wait, any other refusal with a change to the configuration.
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

func (b *remoteBox) Exec(ctx context.Context, cmd string, opts ExecOptions) (ExecResult, error) {
	var res boxproto.ExecResult
	err := b.remote.call(ctx, http.MethodPost, boxproto.Path(boxproto.RouteExec, b.id), nil, command(cmd, opts), &res)
	if err != nil {
		return ExecResult{}, err
	}
	return ExecResult{ExitCode: res.ExitCode, Stdout: res.Stdout, Stderr: res.Stderr}, nil
}

func command(cmd string, opts ExecOptions) boxproto.Command {
	return boxproto.Command{Command: cmd, Env: opts.Env, Cwd: opts.Cwd, TimeoutSeconds: opts.TimeoutSec}
}

func (b *remoteBox) StartBackground(ctx context.Context, cmd string, opts ExecOptions) (string, error) {
	var job boxproto.Job
	err := b.remote.call(ctx, http.MethodPost, boxproto.Path(boxproto.RouteStartJob, b.id), nil, command(cmd, opts), &job)
	if err != nil {
		return "", err
	}
	if job.ID == "" {
		return "", Because(WhyProviderUnavailable, fmt.Errorf("sandbox: remote box %s started a job with no id", b.id))
	}
	return job.ID, nil
}

// Job is the job's state as its box says it. A job the box does not know is
// LOST: nothing that saw it run saw it end.
func (b *remoteBox) Job(ctx context.Context, commandID string) (JobState, error) {
	var job boxproto.Job
	err := b.remote.call(ctx, http.MethodGet, boxproto.Path(boxproto.RouteJob, b.id, commandID), nil, nil, &job)
	var refused *remoteError
	switch {
	case errors.As(err, &refused) && refused.problem().Code == boxproto.CodeJobGone:
		return JobLost, nil
	case err != nil:
		return "", err
	}
	state := JobState(job.State)
	if !state.Valid() {
		return "", Because(WhyProviderUnavailable, fmt.Errorf("sandbox: remote box %s answered job %s in "+
			"state %q, which this build does not know", b.id, commandID, job.State))
	}
	return state, nil
}

func (b *remoteBox) EndJob(ctx context.Context, commandID string, script int) error {
	if script < 2 {
		return fmt.Errorf("%w: pid %d", ErrNotJobProcess, script)
	}
	return b.remote.call(ctx, http.MethodPost, boxproto.Path(boxproto.RouteEndJob, b.id, commandID), nil,
		boxproto.EndJob{PID: script}, nil)
}

func (b *remoteBox) KillJob(ctx context.Context, commandID string) error {
	return b.remote.call(ctx, http.MethodPost, boxproto.Path(boxproto.RouteKillJob, b.id, commandID), nil, nil, nil)
}

func (b *remoteBox) WriteFile(ctx context.Context, path string, content []byte) error {
	return b.WriteStream(ctx, path, bytes.NewReader(content))
}

// WriteStream sends content as the request's body, which the service stages
// and renames over path only once it is whole. The body is read only until the
// call returns ([heldReader]), as the interface promises the caller.
func (b *remoteBox) WriteStream(ctx context.Context, path string, content io.Reader) error {
	held := &heldReader{r: content}
	defer held.release()
	err := b.remote.call(ctx, http.MethodPut, boxproto.Path(boxproto.RouteWriteFile, b.id),
		url.Values{boxproto.ParamPath: {path}}, held, nil)
	return fileRefusal(err, path, true)
}

// heldReader reads its source only until released, and never closes it: a
// transport may go on reading a request's body after its answer arrives.
type heldReader struct {
	mu       sync.Mutex
	r        io.Reader
	released bool
}

func (h *heldReader) Read(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.released {
		return 0, errors.New("sandbox: the write already returned")
	}
	return h.r.Read(p)
}

func (h *heldReader) release() {
	h.mu.Lock()
	h.released = true
	h.mu.Unlock()
}

func (b *remoteBox) ReadFile(ctx context.Context, path string) ([]byte, error) {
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

func (b *remoteBox) OpenWhole(ctx context.Context, path string) (io.ReadCloser, int64, error) {
	limit := readLimit(b.readCap)
	return b.open(ctx, path, url.Values{boxproto.ParamMax: {strconv.Itoa(limit)}}, int64(limit))
}

func (b *remoteBox) OpenFile(ctx context.Context, path string) (io.ReadCloser, error) {
	r, _, err := b.open(ctx, path, url.Values{}, -1)
	return r, err
}

func (b *remoteBox) ReadTail(ctx context.Context, path string, n int) (FileTail, error) {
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

func (b *remoteBox) OpenTail(ctx context.Context, path string, n int64) (io.ReadCloser, int64, error) {
	n = max(n, 0)
	return b.open(ctx, path, url.Values{boxproto.ParamTail: {strconv.FormatInt(n, 10)}}, n)
}

func (b *remoteBox) OpenRange(ctx context.Context, path string, off, n int64) (io.ReadCloser, int64, error) {
	if err := rangeRefused(path, off, n); err != nil {
		return nil, 0, err
	}
	query := url.Values{
		boxproto.ParamOffset: {strconv.FormatInt(off, 10)}, boxproto.ParamLength: {strconv.FormatInt(n, 10)},
	}
	return b.open(ctx, path, query, n)
}

// open reads path with query's mode, its body held to at most most bytes
// (unbounded where negative) and the file's size from [boxproto.HeaderFileSize].
func (b *remoteBox) open(ctx context.Context, path string, query url.Values, most int64) (io.ReadCloser, int64, error) {
	query.Set(boxproto.ParamPath, path)
	resp, err := b.remote.send(ctx, http.MethodGet, boxproto.Path(boxproto.RouteReadFile, b.id), query, nil)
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
		return nil, 0, Because(WhyProviderUnavailable, fmt.Errorf("sandbox: remote box %s answered %s with no "+
			"usable %s header", b.id, path, boxproto.HeaderFileSize))
	}
	if most >= 0 {
		return readCloser{io.LimitReader(resp.Body, most), resp.Body}, size, nil
	}
	return resp.Body, size, nil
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

func (b *remoteBox) Touch(ctx context.Context) error {
	return b.remote.call(ctx, http.MethodPost, boxproto.Path(boxproto.RouteTouch, b.id), nil, nil, nil)
}

func (b *remoteBox) Pause(ctx context.Context) error {
	return b.remote.call(ctx, http.MethodPost, boxproto.Path(boxproto.RoutePause, b.id), nil, nil, nil)
}

// Close removes the box; one already gone is closed.
func (b *remoteBox) Close(ctx context.Context) error {
	return b.remote.Kill(ctx, b.id)
}
