package gitlab

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// EventHorizon is how long GitLab keeps a hook's events and lets one be
// resent: seven days (WebHookLog::MAX_RECENT_DAYS).
const EventHorizon = 7 * 24 * time.Hour

// HookExecutable is the alert status of a hook GitLab calls; GitLab reports
// `temporarily_disabled` and `disabled` for one it has stopped calling.
const HookExecutable = "executable"

// HookRef names one hook: on a group by its id, or on a project by its path.
type HookRef struct {
	Group   int
	Project string
	ID      int
}

// path is the hook's API path.
func (r HookRef) path() string {
	if r.Project != "" {
		return "/projects/" + url.PathEscape(r.Project) + "/hooks/" + strconv.Itoa(r.ID)
	}
	return "/groups/" + strconv.Itoa(r.Group) + "/hooks/" + strconv.Itoa(r.ID)
}

// String names the hook in logs and claims.
func (r HookRef) String() string {
	if r.Project != "" {
		return "project " + r.Project + " hook " + strconv.Itoa(r.ID)
	}
	return "group " + strconv.Itoa(r.Group) + " hook " + strconv.Itoa(r.ID)
}

// HookEvent is one delivery GitLab logged for a hook.
type HookEvent struct {
	// ID names the log entry; a resend asks for it.
	ID int64 `json:"id"`
	// ResponseStatus is the engine's answer, or "internal error" for none.
	ResponseStatus string            `json:"response_status"`
	RequestHeaders map[string]string `json:"request_headers"`
	CreatedAt      time.Time         `json:"created_at"`
}

// DeliveryID is the event's delivery id, the same on a resend: the signed
// `webhook-id` the edge keys a delivery on.
func (e HookEvent) DeliveryID() string {
	for name, value := range e.RequestHeaders {
		if strings.EqualFold(name, "webhook-id") {
			if value = strings.TrimSpace(value); value != "" {
				return value
			}
		}
	}
	return ""
}

// eventPageSize is GitLab's per_page maximum for a hook's events.
const eventPageSize = 20

// eventWalkCeiling bounds a listing at fifty pages, a thousand failed
// events newest first; a hook failing more than that is left to a person.
const eventWalkCeiling = 50

// FailedHookEvents lists the events GitLab logged for the hook as server
// failures (a 5xx, or no answer at all) since since, newest first.
func (c *Client) FailedHookEvents(ctx context.Context, hook HookRef, since time.Time) ([]HookEvent, error) {
	params := url.Values{
		"status":   {"server_failure"},
		"per_page": {strconv.Itoa(eventPageSize)},
	}
	var out []HookEvent
	for page := 1; page <= eventWalkCeiling; page++ {
		params.Set("page", strconv.Itoa(page))
		var batch []HookEvent
		if err := c.get(ctx, hook.path()+"/events", params, &batch); err != nil {
			return nil, err
		}
		older := false
		for _, e := range batch {
			if e.CreatedAt.Before(since) {
				older = true
				continue
			}
			out = append(out, e)
		}
		if older || len(batch) < eventPageSize {
			break
		}
	}
	return out, nil
}

// ResendHookEvent asks GitLab to send a logged event again. GitLab sends it
// before it answers, keeping the event's `webhook-id`.
func (c *Client) ResendHookEvent(ctx context.Context, hook HookRef, eventID int64) error {
	return c.send(ctx, http.MethodPost,
		hook.path()+"/events/"+strconv.FormatInt(eventID, 10)+"/resend", nil, nil)
}

// TestHook sends the hook a test push event, which switches a hook GitLab
// stopped calling back on once the engine answers it 2xx.
func (c *Client) TestHook(ctx context.Context, hook HookRef) error {
	return c.send(ctx, http.MethodPost, hook.path()+"/test/push_events", nil, nil)
}

// ReadHook reads one hook back.
func (c *Client) ReadHook(ctx context.Context, hook HookRef) (Hook, error) {
	var out Hook
	err := c.get(ctx, hook.path(), nil, &out)
	return out, err
}

// OwnHooks is every hook this deployment registered under name that
// delivers to base, on the group and on each project: [Reconcile] registers
// on one or the other by tier. A hook of the name still at an old address is
// left, since GitLab resends only through a hook whose URL is unchanged. A
// container that serves no hooks API (a group on a tier without group hooks)
// holds none.
func (c *Client) OwnHooks(ctx context.Context, group int, projects []string, name, base string) ([]HookRef, error) {
	target := webhookTarget(base)
	if target == "" {
		return nil, nil
	}
	here := func(hooks []Hook) []int {
		var ids []int
		for _, h := range mine(hooks, name) {
			if h.URL == target {
				ids = append(ids, h.ID)
			}
		}
		return ids
	}
	var out []HookRef
	hooks, err := c.GroupHooks(ctx, group)
	if err != nil && !gatedByTier(err) {
		return nil, err
	}
	for _, id := range here(hooks) {
		out = append(out, HookRef{Group: group, ID: id})
	}
	for _, project := range projects {
		hooks, err := c.ProjectHooks(ctx, project)
		if err != nil {
			if status(err) == http.StatusNotFound {
				continue
			}
			return nil, err
		}
		for _, id := range here(hooks) {
			out = append(out, HookRef{Project: project, ID: id})
		}
	}
	return out, nil
}

// WokenHook is one of this deployment's hooks GitLab had stopped calling.
type WokenHook struct {
	Hook HookRef
	// Until is when GitLab would have called it again; nil when it had
	// switched the hook off for good.
	Until *time.Time
	// Err is why a test delivery did not switch it back on; nil when it did.
	Err error
}

// wakes switches back on, and collects, the hooks a pass finds off, beside
// every hook it read.
type wakes struct {
	c    *Client
	out  []WokenHook
	seen []HookRef
}

// check wakes hook where GitLab stopped calling it.
func (w *wakes) check(ctx context.Context, ref HookRef, hook Hook) {
	if w == nil {
		return
	}
	w.seen = append(w.seen, ref)
	if hook.Off() {
		w.out = append(w.out, WokenHook{Hook: ref, Until: hook.DisabledUntil, Err: w.c.TestHook(ctx, ref)})
	}
}

// Wake reads the hook back and, where GitLab stopped calling it, sends the
// test delivery that switches it back on, reporting whether it was off.
func (c *Client) Wake(ctx context.Context, ref HookRef) (bool, error) {
	hook, err := c.ReadHook(ctx, ref)
	if err != nil {
		return false, err
	}
	if !hook.Off() {
		return false, nil
	}
	return true, c.TestHook(ctx, ref)
}
