package platformmail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/crewlet/crewlet/internal/httpx"
)

// attemptTimeout bounds one attempt: a hook answers once it has taken or
// refused the mail, far inside it, and one slower than this is retried.
const attemptTimeout = 15 * time.Second

// maxAnswerBytes bounds what is read of an answer: a status or an error code
// and its detail.
const maxAnswerBytes = 4 << 10

// Outcome is what an attempt came to.
type Outcome int

const (
	// Retry is an attempt to make again: no answer, a cap or an outage.
	Retry Outcome = iota
	// Delivered is a mail the hook took, now or before (`queued`,
	// `duplicate`).
	Delivered
	// Refused is a mail the hook will never take: sending it again changes
	// nothing.
	Refused
)

// Answer is one attempt's result.
type Answer struct {
	Outcome Outcome
	// Status is the hook's HTTP status, 0 where it did not answer.
	Status int
	// After is the wait the hook asked for (Retry-After), 0 for none.
	After time.Duration
	// Reason is the hook's error code and detail, or why it gave none, for
	// the log: never the mail.
	Reason string
}

// Hook is the configured mail hook: its route and the key requests are
// signed with.
type Hook struct {
	url    string
	keyID  string
	key    []byte
	client *http.Client
	now    func() time.Time

	// heldUntil is when this node may next send the hook anything, after
	// an attempt it could not take: one destination, one hold.
	mu        sync.Mutex
	heldUntil time.Time
}

// hold keeps this node's attempts off the hook until at; of two holds the
// later stands.
func (h *Hook) hold(at time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if at.After(h.heldUntil) {
		h.heldUntil = at
	}
}

// held is when the hook may next be sent anything, zero where nothing holds it.
func (h *Hook) held() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.heldUntil
}

// NewHook is the hook at url, known the key key by keyID. The operator
// configured the address, so it rides the shared transport, private
// addresses included, and follows no redirect: a redirected POST is a hook
// misconfigured, retried until it is fixed.
func NewHook(url, keyID string, key []byte, now func() time.Time) *Hook {
	client := httpx.Client(attemptTimeout)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if now == nil {
		now = time.Now
	}
	return &Hook{url: url, keyID: keyID, key: key, client: client, now: now}
}

// Send makes one attempt at body, signed now.
func (h *Hook) Send(ctx context.Context, body []byte) Answer {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.url, bytes.NewReader(body))
	if err != nil {
		return Answer{Outcome: Retry, Reason: "the request could not be built: " + err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "crewlet-engine")
	req.Header.Set(SignatureHeader, Sign(h.keyID, h.key, body, h.now()))
	resp, err := h.client.Do(req)
	if err != nil {
		return Answer{Outcome: Retry, Reason: "the hook did not answer: " + unwrapped(err)}
	}
	defer func() { _ = resp.Body.Close() }()
	return answerOf(resp, h.now())
}

// answerOf classifies the hook's answer as the wire contract does: a 202
// saying `queued` or a 200 saying `duplicate` is done; 400, 401, 405, 413,
// 415 and 422 are never retried; anything else (429 and 503 after their
// Retry-After, another 5xx, a status the contract does not name, a 200 that
// is not the hook's word) is retried, so a hook that is down, moved or
// misconfigured delays mail and loses none.
func answerOf(resp *http.Response, now time.Time) Answer {
	said, status := readAnswer(resp)
	a := Answer{Status: resp.StatusCode}
	switch resp.StatusCode {
	case http.StatusAccepted, http.StatusOK:
		if (resp.StatusCode == http.StatusAccepted && status == "queued") ||
			(resp.StatusCode == http.StatusOK && status == "duplicate") {
			a.Outcome, a.Reason = Delivered, said
			return a
		}
		// A PROXY'S OR A LOGIN PAGE'S 200 took nothing: only the hook's
		// own word removes a mail from the queue.
		a.Outcome, a.Reason = Retry, "not the hook's answer: "+said
		return a
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusMethodNotAllowed,
		http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		a.Outcome, a.Reason = Refused, said
		return a
	}
	a.Outcome, a.Reason = Retry, said
	if after, ok := httpx.RetryAfter(resp.Header, now); ok {
		a.After = after
	}
	return a
}

// readAnswer is the hook's word on a mail, bounded and printable (its status
// on success, its error code and detail otherwise), and the JSON `status`
// member it answered, "" where the body holds none.
func readAnswer(resp *http.Response) (said, status string) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes))
	if err != nil && len(raw) == 0 {
		return "the answer could not be read", ""
	}
	var body struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Detail string `json:"detail"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return printable(httpx.Refusal(resp.Header.Get("Content-Type"), raw)), ""
	}
	switch {
	case body.Status != "":
		return printable(body.Status), body.Status
	case body.Detail != "":
		return printable(body.Error + ": " + body.Detail), ""
	}
	return printable(body.Error), ""
}

// statusLabel is an answer's status as the attempts metric labels it, a
// closed set: each status the contract names by its code, every other 5xx
// as `5xx`, any other status as `other`, and no answer as `none`.
func statusLabel(code int) string {
	switch code {
	case 0:
		return "none"
	case http.StatusOK, http.StatusAccepted, http.StatusBadRequest, http.StatusUnauthorized,
		http.StatusMethodNotAllowed, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType,
		http.StatusUnprocessableEntity, http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return strconv.Itoa(code)
	}
	if code >= 500 && code <= 599 {
		return "5xx"
	}
	return "other"
}

// printable keeps a hook's words to one bounded line.
func printable(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if len(s) > 256 {
		s = strings.ToValidUTF8(s[:256], "")
	}
	return strings.TrimSpace(s)
}

// unwrapped is a transport failure without the URL net/http wraps it in.
func unwrapped(err error) string {
	if inner := errors.Unwrap(err); inner != nil {
		return inner.Error()
	}
	return fmt.Sprint(err)
}
