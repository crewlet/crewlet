package mcphttp

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
)

// event is one of a server-sent stream.
type event struct {
	id    string
	retry time.Duration
	data  []byte
}

// streamed reports whether a is a stream of events.
func streamed(a *http.Response) bool {
	kind, _, _ := mime.ParseMediaType(a.Header.Get("Content-Type"))
	return a.StatusCode/100 == 2 && kind == "text/event-stream"
}

// events hands each event of body to hear, until it ends. AN EVENT COUNTS ONCE
// ITS BLANK LINE HAS COME: the id of one the stream was cut in would have the
// stream taken up after a message nobody got.
func events(body io.Reader, hear func(event)) error {
	in := bufio.NewReader(body)
	var e event
	named := ""
	for {
		line, err := in.ReadString('\n')
		if errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		line = strings.TrimRight(line, "\r\n")
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "data":
			e.data = append(append(e.data, value...), '\n')
		case "id":
			e.id = value
		case "event":
			named = value
		case "retry":
			if ms, bad := strconv.ParseUint(value, 10, 31); bad == nil {
				e.retry = time.Duration(ms) * time.Millisecond
			}
		}
		if line == "" {
			if named != "" && named != "message" {
				e.data = nil
			}
			if e.id != "" || e.retry != 0 || len(e.data) > 0 {
				hear(e)
			}
			e, named = event{}, ""
		}
	}
}

// follow hands each message of the stream body to hear until finished, taking
// the stream up again after its last event where it ends before that. A server
// that numbers no events has nothing to take up. in is the session the stream belongs to, WHICHEVER THE RELAY IS IN BY THEN:
// one begun meanwhile knows nothing of it.
func (r *Relay) follow(ctx context.Context, in *session, body io.Reader, hear func([]byte), finished func() bool) error {
	after, wait := "", time.Duration(0)
	for tries := 1; ; tries++ {
		ended := events(body, func(e event) {
			if e.id != "" && e.id != after {
				after, tries = e.id, 0
			}
			wait = cmp.Or(e.retry, wait)
			if len(e.data) > 0 {
				hear(e.data)
			}
		})
		switch {
		case finished():
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		case after == "" && ended != nil:
			return fmt.Errorf("the connection broke in the middle of its reply: %w", ended)
		case after == "":
			return errors.New("it ended its reply without one")
		}
		a, err := r.again(ctx, in, after, wait, &tries)
		if err != nil {
			return err
		}
		body = a.Body
		defer func() { _ = a.Body.Close() }()
	}
}

// again takes a stream up after the event after, waiting wait or, where the
// server states none, longer each time; tries counts on over the attempts.
func (r *Relay) again(ctx context.Context, in *session, after string, wait time.Duration, tries *int) (*http.Response, error) {
	for ; ; *tries++ {
		if *tries > resumes {
			return nil, errors.New("the connection broke in the middle of its reply and could not be taken up again")
		}
		if !pause(ctx, cmp.Or(wait, backoff.Doubling(max(*tries, 1), firstPause, longestPause))) {
			return nil, ctx.Err()
		}
		a, err := r.get(ctx, in, after)
		if err != nil {
			continue
		}
		if streamed(a) {
			return a, nil
		}
		_ = a.Body.Close()
		if a.StatusCode/100 != 5 && a.StatusCode != http.StatusTooManyRequests {
			return nil, errors.New("the connection broke in the middle of its reply, and the server takes up none")
		}
	}
}
