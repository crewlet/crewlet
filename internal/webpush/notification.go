package webpush

import (
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/crewlet/crewlet/internal/plainjson"
	"github.com/crewlet/crewlet/internal/textcut"
)

const (
	// declarative marks a message as one a browser may show by itself: the
	// number of the standard that carries it.
	declarative = 8030

	// maxTitleBytes and maxBodyBytes bound what a message says. A phone shows
	// about forty characters of a title and four lines of a body.
	maxTitleBytes = 160
	maxBodyBytes  = 512
)

// Notification is one message as a device shows it: the W3C Push API's
// declarative push message. A browser that knows the form (Safari, Firefox)
// shows it itself and runs none of the dashboard's code; any other (Chrome)
// hands it to the dashboard's service worker, which shows the same members.
type Notification struct {
	// Title and Body are what it says, each cut to what a device shows.
	Title string
	Body  string
	// Open is the https address a press on it opens.
	Open string
	// Tag names what it is about: on a device that still shows one with the
	// tag, this one takes its place.
	Tag string
	// Again rings again where it takes another's place.
	Again bool
	// At is when what it says happened; zero is when the device gets it.
	At time.Time
}

// message and shown are the standard's names for a [Notification].
type message struct {
	WebPush      int   `json:"web_push"`
	Notification shown `json:"notification"`
}

type shown struct {
	Title     string `json:"title"`
	Body      string `json:"body,omitempty"`
	Navigate  string `json:"navigate"`
	Tag       string `json:"tag,omitempty"`
	Renotify  bool   `json:"renotify,omitempty"`
	Timestamp int64  `json:"timestamp,omitempty"`
}

// Encode is n as a [Message] carries it, at most [MaxPayloadBytes].
func (n Notification) Encode() ([]byte, error) {
	switch open, err := url.Parse(n.Open); {
	case n.Title == "":
		return nil, errors.New("webpush: a notification needs a title")
	case err != nil || open.Scheme != "https" || open.Hostname() == "":
		return nil, errors.New("webpush: a notification opens an https address")
	case n.Again && n.Tag == "":
		// A BROWSER REFUSES ONE (the Notifications API's own rule), and the
		// message would show nothing.
		return nil, errors.New("webpush: a notification that rings again needs the tag it replaces")
	}
	out := message{WebPush: declarative, Notification: shown{
		Title: textcut.Within(n.Title, maxTitleBytes), Navigate: n.Open, Tag: n.Tag, Renotify: n.Again,
	}}
	if !n.At.IsZero() {
		out.Notification.Timestamp = n.At.UnixMilli()
	}
	// THE BODY TAKES WHAT ROOM IS LEFT: a control character is six bytes of
	// JSON, so a body is halved until the whole message fits.
	for room := maxBodyBytes; ; room /= 2 {
		out.Notification.Body = ""
		if room > 0 {
			out.Notification.Body = textcut.Within(n.Body, room)
		}
		raw, err := plainjson.Marshal(out, "")
		switch {
		case err != nil:
			return nil, fmt.Errorf("webpush: encode a notification: %w", err)
		case len(raw) <= MaxPayloadBytes:
			return raw, nil
		case room == 0:
			return nil, fmt.Errorf("webpush: a notification's title and address are %d bytes, past the %d a message holds",
				len(raw), MaxPayloadBytes)
		}
	}
}
