package github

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
	"time"

	"github.com/crewlet/crewlet/internal/httpx"
)

// The REST client.
//
// # One credential per question, and they are different questions
//
// The ENGINE's credential answers "who is taking part in this thread", a fact
// about the thread, so a seat's own token would return the same list at a
// credential per seat.
//
// A SEAT's own credential answers only "which account is this seat", once per
// distinct credential at boot, cached against the credential rather than the
// seat.

// APIVersion is the REST API version every request names.
//
// GitHub serves the newest date-versioned API to a client that names none, so
// an unpinned client would change under an unchanged deployment. Bumping it is
// a deliberate change with its own commit: GitHub's breaking changes land
// between versions, so the value is the one this build's field expectations
// were written against.
const APIVersion = "2022-11-28"

// Accept is the media type that selects the JSON representation.
const Accept = "application/vnd.github+json"

// ClientTimeout bounds one request.
//
// SHORT, and the reason is where the call sits: a participants lookup runs
// INSIDE the inbound consumer, before a delivery is acked, so a slow API
// stalls the fleet's whole notification path rather than one turn. Ten
// seconds is generous for a single-page read and short enough that a
// degraded API costs one round of deliveries rather than a redelivery storm.
const ClientTimeout = 10 * time.Second

// PageSize is the per-page count on every list this client reads.
//
// GitHub's own maximum. ONE PAGE, never a cursor walk: a thread with more
// than a hundred commenters is one where notifying all of them is the wrong
// behaviour anyway, and draining every page would turn a bounded call on the
// inbound hot path into an unbounded crawl.
const PageSize = 100

// Client is one authenticated GitHub session.
type Client struct {
	base  string
	web   string
	token string
	http  *http.Client
}

// ClientOptions configure a [Client].
type ClientOptions struct {
	// APIBase is the REST base — https://api.github.com, or an Enterprise
	// Server's /api/v3. Empty means github.com.
	APIBase string

	// WebBase is the base a shareable link is built on. Empty means
	// github.com.
	WebBase string

	// Token is a personal access token, a fine-grained token, or an app
	// installation token. All three authenticate as a bearer.
	Token string

	HTTP *http.Client
}

// The github.com addresses, which are two different hosts rather than one
// host with two paths.
const (
	defaultAPIBase = "https://api.github.com"
	defaultWebBase = "https://github.com"
)

// NewClient builds a client.
func NewClient(opts ClientOptions) (*Client, error) {
	if strings.TrimSpace(opts.Token) == "" {
		return nil, fmt.Errorf("github: no access token")
	}
	base := strings.TrimRight(strings.TrimSpace(opts.APIBase), "/")
	if base == "" {
		base = defaultAPIBase
	}
	web := strings.TrimRight(strings.TrimSpace(opts.WebBase), "/")
	if web == "" {
		web = defaultWebBase
	}
	client := opts.HTTP
	if client == nil {
		client = httpx.Client(ClientTimeout)
	}
	return &Client{
		base: base, web: web,
		token: strings.TrimSpace(opts.Token), http: client,
	}, nil
}

// APIBase is the REST base this client calls.
func (c *Client) APIBase() string { return c.base }

// WebBase is the base a shareable link is built on.
func (c *Client) WebBase() string { return c.web }

// APIError is a refusal from the API.
//
// TYPED, so a caller deciding what a refusal MEANS — 404 is "not there or
// not visible to this credential", 403 is "this credential may not", 401 is
// "this credential is dead" — does not substring-match a message whose
// wording GitHub changes freely.
type APIError struct {
	Method string
	Path   string
	Status int
	Detail string

	// Message is the answer's own `message`, "" for an answer that is not
	// GitHub's JSON: a proxy's page, or one cut off.
	Message string

	// RateLimited is GitHub refusing for its rate limit rather than for the
	// request: a 429, or a 403 carrying a sign GitHub documents for one:
	// `x-ratelimit-remaining: 0` (its primary limit), a `retry-after` (a
	// secondary one), or, for a secondary one that carries neither, a message
	// that says so, the only sign it then has. A wait clears it, where a 403
	// that refuses the credential waits on a person, so a caller deciding
	// which a refusal is reads this beside the status.
	RateLimited bool
	// RetryAfter is the wait a rate-limited refusal named, or the minute
	// GitHub asks for where a secondary limit names none; zero for none.
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	msg := fmt.Sprintf("github: %s %s: %d", e.Method, e.Path, e.Status)
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	return msg
}

// NotFound reports a 404, which on GitHub means "absent OR invisible to this
// credential" and never distinguishes the two.
//
// That conflation is GitHub's own and it is deliberate on their side: a
// private repository answers 404 rather than 403 so that a probe cannot
// enumerate what exists. A caller acting on it has to say both.
func (e *APIError) NotFound() bool { return e.Status == http.StatusNotFound }

// Forbidden reports a credential that authenticated and may not do this: a
// 403 that is not GitHub's rate limit ([APIError.RateLimited]).
func (e *APIError) Forbidden() bool { return e.Status == http.StatusForbidden && !e.RateLimited }

// PlanLacks reports a 403 that refuses a feature the account's plan does not
// include for this repository, as GitHub answers branch protection and
// rulesets on a private repository of a free plan ("Upgrade to GitHub Pro or
// make this repository public to enable this feature."). Read off the message:
// GitHub sends no header or code that tells it from a credential's refusal.
func (e *APIError) PlanLacks() bool {
	if !e.Forbidden() {
		return false
	}
	detail := strings.ToLower(e.Detail)
	return strings.Contains(detail, "upgrade to github") || strings.Contains(detail, "make this repository public")
}

// apiRefusal is the [APIError] a status of 400 or more reads as.
func apiRefusal(method, path string, res *http.Response) *APIError {
	out := &APIError{
		Method: method, Path: path, Status: res.StatusCode, Detail: httpx.ReadRefusal(res),
	}
	var said struct {
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(out.Detail), &said) == nil {
		out.Message = said.Message
	}
	secondary := res.StatusCode == http.StatusForbidden &&
		strings.Contains(strings.ToLower(out.Message), "secondary rate limit")
	if out.RateLimited = rateLimited(res) || secondary; out.RateLimited {
		out.RetryAfter = retryAfter(res.Header, time.Now())
	}
	if secondary && out.RetryAfter == 0 {
		out.RetryAfter = secondaryWait
	}
	return out
}

// secondaryWait is the least GitHub asks a caller to wait at a secondary limit
// that names no wait
// (https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api).
const secondaryWait = time.Minute

// ErrUnread is an answer that is not one GitHub gives: cut off on its way, or a
// page of something between. It says nothing of what was asked.
var ErrUnread = errors.New("the answer could not be read")

// retryAfter is the wait GitHub named: its `retry-after`, or the rest of the
// primary window `x-ratelimit-reset` (a Unix time) closes; zero for neither.
func retryAfter(h http.Header, now time.Time) time.Duration {
	if wait, ok := httpx.RetryAfter(h, now); ok {
		return wait
	}
	if h.Get("X-RateLimit-Remaining") != "0" {
		return 0
	}
	reset, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
	if err != nil {
		return 0
	}
	return max(time.Unix(reset, 0).Sub(now), 0)
}

// rateLimited reports whether res's status and headers are GitHub refusing for
// its rate limit ([APIError.RateLimited]).
func rateLimited(res *http.Response) bool {
	switch res.StatusCode {
	case http.StatusTooManyRequests:
		return true
	case http.StatusForbidden:
		return res.Header.Get("X-RateLimit-Remaining") == "0" || res.Header.Get("Retry-After") != ""
	}
	return false
}

func (c *Client) do(ctx context.Context, method, path string, params url.Values, in, out any) error {
	_, err := c.exchange(ctx, method, path, params, in, out)
	return err
}

// exchange is [Client.do], also answering the response's headers, which a
// cursor-paged listing reads its next page from.
func (c *Client) exchange(ctx context.Context, method, path string, params url.Values, in, out any) (http.Header, error) {
	target := c.base + path
	if len(params) > 0 {
		target += "?" + params.Encode()
	}
	var body io.Reader
	if in != nil {
		encoded, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf("github: encode %s: %w", path, err)
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("github: %s: %w", path, err)
	}
	// A BEARER, which covers all three token kinds. The older `token`
	// scheme works for a classic PAT and not for an installation token —
	// the same credential accepted or refused purely on which word carried
	// it, which is a failure with no message that names the cause.
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", Accept)
	req.Header.Set("X-GitHub-Api-Version", APIVersion)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github: %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, apiRefusal(method, path, resp)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return resp.Header, nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, httpx.MaxResponseBody)).Decode(out); err != nil {
		return nil, fmt.Errorf("github: decode %s: %w: %w", path, ErrUnread, err)
	}
	return resp.Header, nil
}

func (c *Client) get(ctx context.Context, path string, params url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, params, nil, out)
}

// Me is the account this credential authenticates as, lowercased.
//
// The boot identity check: a token that resolves proves the credential works
// AND names the account, which is what stops the engine registering a seat
// under a login somebody assumed.
func (c *Client) Me(ctx context.Context) (string, error) {
	var out struct {
		Login string `json:"login"`
	}
	if err := c.get(ctx, "/user", nil, &out); err != nil {
		return "", err
	}
	if out.Login == "" {
		// An INSTALLATION token authenticates as an app rather than a
		// user and /user answers 403 for it — but a token that answered
		// 200 with no login is a shape nothing documents, and
		// registering a seat under "" would make it the routing target
		// for every event whose login field was missing.
		return "", fmt.Errorf(
			"github: /user answered with no login, so there is no account to " +
				"register this seat under — an installation token authenticates " +
				"as an app rather than as a person and cannot hold a seat's " +
				"identity")
	}
	return strings.ToLower(out.Login), nil
}

// ParticipantsOf is everyone who has COMMENTED on an issue or pull request,
// plus everyone who has REVIEWED a pull request.
//
// GitHub has no participants endpoint; authors, assignees and mentions are in
// the webhook payload, so this reads the two only the API has.
//
// TWO CALLS FOR A PULL REQUEST, because its REVIEWS are a different collection
// from its comments: a reviewer who approved silently is exactly who should
// hear the author pushed again. They are read CONCURRENTLY, as the second does
// not depend on the first and this is the inbound consumer's hot path.
func (c *Client) ParticipantsOf(ctx context.Context, owner, repo, kind string, number int) ([]string, error) {
	base := "/repos/" + owner + "/" + repo
	item := base + "/issues/" + strconv.Itoa(number)

	type result struct {
		people []string
		err    error
	}
	comments := make(chan result, 1)
	go func() {
		people, err := c.authorsOf(ctx, item+"/comments")
		comments <- result{people, err}
	}()

	var reviewers []string
	var reviewErr error
	if kind == "pull_request" {
		reviewers, reviewErr = c.authorsOf(ctx,
			base+"/pulls/"+strconv.Itoa(number)+"/reviews")
	}
	commented := <-comments

	if commented.err != nil {
		return nil, commented.err
	}
	if reviewErr != nil {
		return nil, reviewErr
	}
	return append(commented.people, reviewers...), nil
}

// authorsOf reads one page of a comment or review collection and returns its
// authors, lowercased.
func (c *Client) authorsOf(ctx context.Context, path string) ([]string, error) {
	var rows []struct {
		User user `json:"user"`
	}
	params := url.Values{"per_page": {strconv.Itoa(PageSize)}}
	if err := c.get(ctx, path, params, &rows); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		// LOWERCASED at the boundary, like every other login in the
		// integration: GitHub preserves the case an account was created
		// with, and an author compared raw against a lowercased mention
		// is one person the engine sees as two.
		if name := strings.ToLower(strings.TrimSpace(row.User.Login)); name != "" {
			out = append(out, name)
		}
	}
	return out, nil
}

// Lookup adapts a client to the parser's [Participants] seam.
//
// A nil Client REPORTS an error rather than dereferencing: a company with no
// engine token still routes from what its payloads name, and the parser
// already treats a failed lookup as "fall back to the author and assignees".
// A panic here would turn that documented degradation into a dead inbound
// consumer.
type Lookup struct{ Client *Client }

// Of implements [Participants].
func (l Lookup) Of(ctx context.Context, owner, repo, kind string, number int) ([]string, error) {
	if l.Client == nil {
		return nil, fmt.Errorf("github: no client")
	}
	return l.Client.ParticipantsOf(ctx, owner, repo, kind, number)
}
