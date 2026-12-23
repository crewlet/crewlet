package webpush

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/textcut"
)

const (
	// attemptTimeout bounds one attempt: a push service answers as soon as it
	// has taken a message, long before the device has it.
	attemptTimeout = 15 * time.Second

	// MaxTTL is the longest a push service is asked to keep a message for a
	// device it cannot reach: the four weeks Google's takes at most.
	MaxTTL = 28 * 24 * time.Hour

	// maxReasonBytes bounds what a refusal says in a log line.
	maxReasonBytes = 256

	// secretPieceBytes is how long a piece of an address must be before a
	// refusal that quotes it is cut there: every maker's token is far longer,
	// and no word of an answer is.
	secretPieceBytes = 16
)

// Outcome is what became of one attempt.
type Outcome string

const (
	// Retry is an attempt that may be made again: no answer, a limit, an outage.
	Retry Outcome = "retry"
	// Delivered is a message the push service took. Whether the device has it
	// yet is not known, and no service says.
	Delivered Outcome = "delivered"
	// Gone is a subscription the push service does not have: it will never take
	// another message, unless it was made seconds ago.
	Gone Outcome = "gone"
	// Refused is a message the push service will not take as it is, now or
	// later; the subscription may still take another.
	Refused Outcome = "refused"
)

// Outcomes are every outcome an attempt can have.
var Outcomes = []Outcome{Retry, Delivered, Gone, Refused}

// Valid reports whether an outcome is one an attempt can have.
func (o Outcome) Valid() bool { return slices.Contains(Outcomes, o) }

// Answer is one attempt's result.
type Answer struct {
	Outcome Outcome
	// Status is the push service's HTTP status, 0 where it did not answer.
	Status int
	// After is the wait it asked for (Retry-After), 0 for none.
	After time.Duration
	// Reason is what it said of a message it did not take, or why there was no
	// answer: never the address, and never the message.
	Reason string
}

// Message is one thing to tell one device.
type Message struct {
	// Payload is what the browser is handed: a [Notification], encoded.
	Payload []byte
	// TTL is how long the push service keeps it for a device it cannot reach.
	// Zero is a message worth having only now.
	TTL time.Duration
	// About names what it is about, "" for nothing in particular: a message the
	// service still holds for the device is replaced by a later one about the
	// same thing. The service is told a digest of it ([Key.topic]).
	About string
}

// Options builds a [Sender].
type Options struct {
	// Key is the company's key. Required.
	Key *Key
	// Contact is where a push service reaches whoever sends (RFC 8292, section
	// 2.1): an https: or mailto: address, which Apple's refuses a message
	// without. Required.
	Contact string
	// Client sends the requests. Nil is one held to public addresses.
	Client *http.Client
	// Now is the clock tokens are signed on. Nil is time.Now.
	Now func() time.Time
}

// Sender sends messages under the company's key.
type Sender struct {
	key     *Key
	contact string
	client  *http.Client
	now     func() time.Time
}

// NewSender builds a sender.
func NewSender(o Options) (*Sender, error) {
	if o.Key == nil {
		return nil, errors.New("webpush: a sender needs the company's key")
	}
	contact, err := url.Parse(o.Contact)
	if err != nil || (contact.Scheme != "mailto" && (contact.Scheme != "https" || contact.Hostname() == "")) {
		return nil, errors.New("webpush: a sender's contact must be an https: or mailto: address")
	}
	if o.Client == nil {
		o.Client = httpx.Guarded(attemptTimeout)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	// NO REDIRECT, whichever client it is: the token is signed for the service
	// the address names, and for no other.
	client := *o.Client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Sender{key: o.Key, contact: o.Contact, client: &client, now: o.Now}, nil
}

// Send makes one attempt to hand m to a device's push service.
func (s *Sender) Send(ctx context.Context, sub Subscription, m Message) Answer {
	to, err := sub.receiver()
	if err != nil {
		return Answer{Outcome: Refused, Reason: err.Error()}
	}
	req, err := s.request(ctx, to, sub.Endpoint, m)
	if err != nil {
		return Answer{Outcome: Refused, Reason: err.Error()}
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return Answer{Outcome: Retry, Reason: "the push service did not answer: " + unwrapped(err)}
	}
	defer func() { _ = resp.Body.Close() }()
	return answerOf(resp, to.url, s.now())
}

// request is m, sealed and signed, for the address in to.
func (s *Sender) request(ctx context.Context, to receiver, endpoint string, m Message) (*http.Request, error) {
	switch {
	case len(m.Payload) == 0 || len(m.Payload) > MaxPayloadBytes:
		return nil, fmt.Errorf("webpush: a message is 1 to %d bytes; this one is %d", MaxPayloadBytes, len(m.Payload))
	case m.TTL < 0 || m.TTL > MaxTTL:
		return nil, fmt.Errorf("webpush: a message is kept 0 to %s; this one asks for %s", MaxTTL, m.TTL)
	}
	body, err := seal(to, m.Payload, MaxPayloadBytes)
	if err != nil {
		return nil, err
	}
	authorization, err := s.key.authorization(originOf(to.url), s.contact, s.now())
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, to.url.String(), bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("webpush: the request could not be built")
	}
	req.Header.Set("Authorization", authorization)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", strconv.Itoa(int(m.TTL/time.Second)))
	// HIGH FOR EVERY MESSAGE: each is one a person is waited on for, and a phone
	// asleep holds anything lower back until it next wakes.
	req.Header.Set("Urgency", "high")
	if m.About != "" {
		req.Header.Set("Topic", s.key.topic(endpoint, m.About))
	}
	req.Header.Set("User-Agent", "crewlet-engine")
	return req, nil
}

// answerOf reads a push service's answer: any 2xx took the message; 404 and 410
// say the subscription is over (RFC 8030, section 7.3); 408, 425, 429 and every
// 5xx pass, and so does a redirect, which is not followed; anything else is a
// refusal of this message.
func answerOf(resp *http.Response, at *url.URL, now time.Time) Answer {
	a := Answer{Status: resp.StatusCode}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		// READ TO ITS END, so the connection is used again.
		_, _ = io.CopyN(io.Discard, resp.Body, httpx.RefusalBytes)
		a.Outcome = Delivered
		return a
	}
	a.Reason = said(resp, at)
	switch code := resp.StatusCode; {
	case code == http.StatusNotFound || code == http.StatusGone:
		a.Outcome = Gone
	case code < 400 || code >= 500 || code == http.StatusRequestTimeout || code == http.StatusTooEarly ||
		code == http.StatusTooManyRequests:
		a.Outcome = Retry
		if after, ok := httpx.RetryAfter(resp.Header, now); ok {
			a.After = after
		}
	default:
		a.Outcome = Refused
	}
	return a
}

// said is a push service's words on a message it did not take, on one bounded
// line and without the address, which some quote back.
func said(resp *http.Response, at *url.URL) string {
	text := httpx.ReadRefusal(resp)
	for _, piece := range strings.FieldsFunc(at.RequestURI(), func(r rune) bool { return strings.ContainsRune("/?&=", r) }) {
		if len(piece) >= secretPieceBytes {
			text = strings.ReplaceAll(text, piece, "…")
		}
	}
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
	return textcut.Within(text, maxReasonBytes)
}

// unwrapped is a transport failure without the address net/http wraps it in.
func unwrapped(err error) string {
	var wrapped *url.Error
	if errors.As(err, &wrapped) {
		return wrapped.Err.Error()
	}
	return err.Error()
}
