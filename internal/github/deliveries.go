package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/httpx"
)

// DeliveryHorizon is how long GitHub keeps a hook delivery it can still
// redeliver: three days on GitHub.com and current GitHub Enterprise Server.
const DeliveryHorizon = 3 * 24 * time.Hour

// Delivery is one attempt GitHub logged at delivering to a hook.
type Delivery struct {
	// ID names this attempt; a redelivery asks for it.
	ID int64 `json:"id"`
	// GUID is the delivery's id, the same on every attempt, and the
	// `X-GitHub-Delivery` the edge remembers.
	GUID        string    `json:"guid"`
	DeliveredAt time.Time `json:"delivered_at"`
	Redelivery  bool      `json:"redelivery"`
	// StatusCode is what the engine answered, zero for no answer at all.
	StatusCode int    `json:"status_code"`
	Event      string `json:"event"`
}

// deliveryPageSize is GitHub's per_page maximum for a delivery listing.
const deliveryPageSize = 100

// deliveryWalkCeiling bounds a listing at thirty pages, three thousand
// attempts newest first, so a busy hook's oldest attempts go unread rather
// than a start spending the rate limit on them.
const deliveryWalkCeiling = 30

// HookRef names one hook: on an organization or a repository, by its id.
type HookRef struct {
	Target
	ID int64
}

// path is the hook's API path.
func (r HookRef) path() string {
	id := strconv.FormatInt(r.ID, 10)
	if r.IsOrg() {
		return "/orgs/" + url.PathEscape(r.Org) + "/hooks/" + id
	}
	return "/repos/" + url.PathEscape(r.Owner) + "/" + url.PathEscape(r.Repo) + "/hooks/" + id
}

// String names the hook in logs and claims.
func (r HookRef) String() string {
	id := strconv.FormatInt(r.ID, 10)
	if r.IsOrg() {
		return "organization " + r.Org + " hook " + id
	}
	return "repository " + r.Owner + "/" + r.Repo + " hook " + id
}

// OwnHooks is every hook delivering to this engine at base, on the
// organization and on each declared repository, matched on the delivery URL
// as [Reconcile] registers it. A container the token cannot list is joined
// into the error, and the others are still read.
func (c *Client) OwnHooks(ctx context.Context, pv *config.GitHubProvisioning, base string) ([]HookRef, error) {
	target := webhookTarget(base)
	if pv == nil || target == "" {
		return nil, nil
	}
	var out []HookRef
	var failures []error
	collect := func(t Target, hooks []Webhook, err error) {
		if err != nil {
			failures = append(failures, err)
			return
		}
		for _, hook := range hooks {
			if hook.URL == target {
				out = append(out, HookRef{Target: t, ID: hook.ID})
			}
		}
	}
	if org := strings.TrimSpace(pv.Org); org != "" {
		hooks, err := c.OrgWebhooks(ctx, org)
		collect(Target{Org: org}, hooks, err)
	}
	for _, t := range TargetsOf(pv) {
		hooks, err := c.RepoWebhooks(ctx, t.Owner, t.Repo)
		collect(t, hooks, err)
	}
	return out, errors.Join(failures...)
}

// HookDeliveries lists the hook's attempts made since since.
func (c *Client) HookDeliveries(ctx context.Context, hook HookRef, since time.Time) ([]Delivery, error) {
	path := hook.path() + "/deliveries"
	return walkDeliveries(ctx, since, func(ctx context.Context, params url.Values, page *[]Delivery) (http.Header, error) {
		return c.exchange(ctx, http.MethodGet, path, params, nil, page)
	})
}

// RedeliverHook asks GitHub to send the hook's attempt again.
func (c *Client) RedeliverHook(ctx context.Context, hook HookRef, deliveryID int64) error {
	return c.do(ctx, http.MethodPost, attemptsPath(hook.path(), deliveryID), nil, nil, nil)
}

// HookURL is where the app's own hook delivers, empty for an app with none.
func (c *AppClient) HookURL(ctx context.Context) (string, error) {
	var cfg struct {
		URL string `json:"url"`
	}
	err := c.call(ctx, http.MethodGet, "/app/hook/config", nil, &cfg)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.NotFound() {
		return "", nil
	}
	return strings.TrimSpace(cfg.URL), err
}

// HookDeliveries lists the app's own hook's attempts made since since.
func (c *AppClient) HookDeliveries(ctx context.Context, since time.Time) ([]Delivery, error) {
	return walkDeliveries(ctx, since, func(ctx context.Context, params url.Values, page *[]Delivery) (http.Header, error) {
		assertion, err := AppJWT(c.appID, c.pem, c.now())
		if err != nil {
			return nil, err
		}
		return c.exchange(ctx, assertion, http.MethodGet, "/app/hook/deliveries?"+params.Encode(), nil, page)
	})
}

// RedeliverHook asks GitHub to send the app hook's attempt again.
func (c *AppClient) RedeliverHook(ctx context.Context, deliveryID int64) error {
	return c.call(ctx, http.MethodPost, attemptsPath("/app/hook", deliveryID), nil, nil)
}

// SeatHookTarget is the route a seat's own app delivers to under base.
func SeatHookTarget(base, handle string) string {
	if target := webhookTarget(base); target != "" && handle != "" {
		return target + "/" + handle
	}
	return ""
}

func attemptsPath(hook string, deliveryID int64) string {
	return hook + "/deliveries/" + strconv.FormatInt(deliveryID, 10) + "/attempts"
}

// walkDeliveries reads a listing newest first through its Link cursor, down
// to since or [deliveryWalkCeiling] pages, keeping the attempts since since.
func walkDeliveries(ctx context.Context, since time.Time,
	fetch func(context.Context, url.Values, *[]Delivery) (http.Header, error),
) ([]Delivery, error) {
	params := url.Values{"per_page": {strconv.Itoa(deliveryPageSize)}}
	var out []Delivery
	for range deliveryWalkCeiling {
		var page []Delivery
		header, err := fetch(ctx, params, &page)
		if err != nil {
			return nil, err
		}
		older := false
		for _, d := range page {
			if d.DeliveredAt.Before(since) {
				older = true
				continue
			}
			out = append(out, d)
		}
		next := httpx.NextLink(header)
		if older || len(page) == 0 || next == nil {
			return out, nil
		}
		cursor := next.Query().Get("cursor")
		if cursor == "" {
			return nil, fmt.Errorf("github: a delivery listing's next page names no cursor: %s", next.Redacted())
		}
		params.Set("cursor", cursor)
	}
	return out, nil
}
