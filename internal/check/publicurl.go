package check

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
	"time"

	"github.com/crewlet/crewlet/internal/httpx"
)

// The bounds of a public_url read: a check needs a status and one literal,
// less than a research page read's 5 redirects, 2 MiB and 15 s.
const (
	MaxRedirects    = 3
	FetchTimeout    = 10 * time.Second
	MaxURLBodyBytes = 1 << 20
	CheckUserAgent  = "Crewlet-Check/1.0"
	listingHost     = "play.google.com"
	listingPath     = "/store/apps/details"
)

// Page is what a public_url read keeps: the status and whether the literal
// was found. The body never leaves the fetch.
type Page struct {
	Status int
	Found  bool
}

// Fetcher reads one public_url address, every redirect held to allowed.
type Fetcher interface {
	Fetch(ctx context.Context, u *url.URL, literal string, allowed func(*url.URL) bool) (Page, error)
}

// GuardedFetch reads through [httpx.Guarded] (ADR-0072): its dialer refuses
// every non-public address at connect time, so a name that rebinds cannot
// reach a private one.
func GuardedFetch() Fetcher { return clientFetch{client: httpx.Guarded(FetchTimeout)} }

// ClientFetch reads through client, for a test that stands up its own server.
func ClientFetch(client *http.Client) Fetcher { return clientFetch{client: client} }

type clientFetch struct{ client *http.Client }

// ErrRedirect is a redirect a public_url read refuses to follow.
var ErrRedirect = errors.New("check: the address redirects off the company's hosts")

func (f clientFetch) Fetch(ctx context.Context, u *url.URL, literal string, allowed func(*url.URL) bool) (Page, error) {
	client := *f.client
	client.Jar = nil
	client.Timeout = FetchTimeout
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > MaxRedirects {
			return fmt.Errorf("%w: more than %d redirects", ErrRedirect, MaxRedirects)
		}
		if !allowed(req.URL) {
			return fmt.Errorf("%w: to %s", ErrRedirect, req.URL.Redacted())
		}
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Page{}, fmt.Errorf("check: %w", err)
	}
	req.Header.Set("User-Agent", CheckUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return Page{}, fmt.Errorf("check: read %s: %w", u.Redacted(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	page := Page{Status: resp.StatusCode}
	if literal != "" {
		body, err := io.ReadAll(io.LimitReader(resp.Body, MaxURLBodyBytes))
		if err != nil {
			return Page{}, fmt.Errorf("check: read %s: %w", u.Redacted(), err)
		}
		page.Found = bytes.Contains(body, []byte(literal))
	}
	return page, nil
}

// address is s's public_url as the engine builds it.
func (u URL) address() *url.URL {
	if u.Listing != "" {
		return &url.URL{Scheme: "https", Host: listingHost, Path: listingPath,
			RawQuery: url.Values{"id": {u.Listing}}.Encode()}
	}
	path := "/"
	if u.Path != "" {
		path += u.Path
	}
	return &url.URL{Scheme: "https", Host: u.Host, Path: path}
}

// allowedHop reports whether a hop of a public_url read may be fetched:
// https on 443, no user information, and a host of the company's (or the
// store listing's host, for a listing).
func allowedHop(hosts PublicHosts, listing bool) func(*url.URL) bool {
	return func(u *url.URL) bool {
		if u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
			return false
		}
		return hosts.Holds(u.Hostname()) || (listing && u.Hostname() == listingHost)
	}
}

func publicURL(ctx context.Context, s Spec, env Env) (Result, error) {
	if s.URL == nil {
		return errored("The check names no address."), fmt.Errorf("%w: no url", ErrInvalid)
	}
	u := s.URL.address()
	allowed := allowedHop(env.Hosts, s.URL.Listing != "")
	if !allowed(u) {
		return errored(u.Host + " is not one of the company's hosts."),
			fmt.Errorf("%w: %s", ErrNotBound, u.Host)
	}
	fetch := env.Fetch
	if fetch == nil {
		fetch = GuardedFetch()
	}
	literal := ""
	if s.Cond.Op == OpContains {
		literal = s.Cond.Value
	}
	page, err := fetch.Fetch(ctx, u, literal, allowed)
	if err != nil {
		return errored(u.Host + u.EscapedPath() + " could not be read."), err
	}
	status := strconv.Itoa(page.Status)
	label := u.Host + u.EscapedPath()
	if s.Cond.Op == OpContains {
		r := Result{Observed: status, Digest: digest(status + "/" + strconv.FormatBool(page.Found))}
		if page.Found {
			r.Outcome, r.Said = OutcomePassed, label+" answered "+status+" and contains "+strconv.Quote(literal)+"."
		} else {
			r.Outcome, r.Said = OutcomeFailed, label+" answered "+status+" and does not contain "+
				strconv.Quote(literal)+"."
		}
		return r, nil
	}
	return decide(s.Cond, reading{present: true, value: json.Number(status), label: label + " status"}), nil
}
