package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/personpush"
	"github.com/crewlet/crewlet/internal/pushdevice"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/webpush"
	"github.com/crewlet/crewlet/internal/webpush/webpushtest"
	"github.com/crewlet/crewlet/internal/worklet"
)

// mentioned is a tracker in which somebody was just mentioned.
type mentioned struct {
	stubWorkReader
	handle string
	at     time.Time
}

func (m mentioned) Inbox(_ context.Context, q worklet.InboxQuery, _ time.Time) (worklet.InboxAnswer, error) {
	answer := worklet.InboxAnswer{Handle: q.Handle, Complete: true}
	if q.Handle == m.handle && q.Unread {
		answer.Notices = []worklet.InboxNotice{{RecordID: "notice-1", At: m.at, Reason: worklet.ReasonMention,
			Kind: worklet.ChangeComment, SubjectKey: "ENG-2", Actor: "swe", Excerpt: "@jane look",
			TaskNow: &worklet.NoticeTask{Title: "Fix the login page"}}}
	}
	return answer, nil
}

// heard is a push service that says so as each message reaches it.
type heard struct {
	*webpushtest.Service
	message chan struct{}
}

func (h heard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.Service.ServeHTTP(w, r)
	h.message <- struct{}{}
}

// away is people none of whom is using a dashboard.
type away struct{}

func (away) LastUse(uuid.UUID) (time.Time, error) { return time.Time{}, nil }

// lease is one nobody else wants. It keeps its last claim's context, which is the
// duty's own, so a test sees when the duty has ended.
type lease struct {
	mu   sync.Mutex
	last context.Context
}

func (l *lease) claim(ctx context.Context) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.last = ctx
	return true, nil
}

// WHAT WAITS ON A PERSON REACHES THE BROWSER THEY TURNED ON, from this app's
// start until its stop: the duty reads as that person through the sources the
// app serves its questions from, and only their browser can open what is sent.
//
// Mutation: leave the duty out of the app's start or its stop; read as nobody,
// or through other sources; tell another person's devices.
func TestWhatWaitsOnAPersonReachesTheirBrowser(t *testing.T) {
	t.Parallel()
	b := config.DefaultBootstrap()
	authorize(&b, config.APIToken{ID: "fixture", Token: fixtureToken})
	b.API.ExternalURL = "https://crewlet.example.com"
	cookies := newCookieArm(t, &b)
	jane := cookies.personIssued(t, []iam.Grant{iam.GrantWorklet}, clock, clock)

	service := heard{Service: &webpushtest.Service{Status: http.StatusCreated}, message: make(chan struct{}, 8)}
	browser := webpushtest.NewBrowser(t, "https://push.example.net/jane")
	cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: "k1",
		Keys: map[string][]byte{"k1": bytes.Repeat([]byte("k"), 32)}})
	if err != nil {
		t.Fatal(err)
	}
	fleet := coordmemory.NewFleet()
	devices, err := pushdevice.New(pushdevice.Options{Records: fleet, Identity: cookies.rows, Cipher: cipher,
		KeyCounts: func(string) (counts, known bool) { return true, true },
		External:  b.API.ExternalBase(), Client: httpxtest.InProcess(t, service),
		Secret: func(context.Context) (string, error) { return strings.Repeat("c2VjcmV0", 6), nil }})
	if err != nil {
		t.Fatal(err)
	}
	key, err := devices.ServerKey(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	kept, err := devices.TurnOn(t.Context(), pushdevice.Caller{Person: uuid.MustParse(jane.person), Proved: true,
		Session: coord.PushSession{Lineage: uuid.NewString(), Epoch: 1, Generation: 1, Start: 1, KeyTag: "tag-of-k"}},
		pushdevice.Stated{ServerKey: key, Agent: "Mozilla/5.0", Groups: personpush.Groups(),
			Subscription: webpush.Subscription{Endpoint: browser.Endpoint, P256dh: browser.P256dh, Auth: browser.Auth}})
	if err != nil || !kept.Reached {
		t.Fatalf("turn on: %+v, %v", kept, err)
	}
	<-service.message // the one that says notifications are on

	held := &lease{}
	app := newApp(t, api.Options{Bootstrap: &b, Sessions: cookies.arm,
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil),
			Work: mentioned{handle: "jane.doe", at: time.Now()}},
		Push: &api.Push{Devices: devices, People: away{}, Records: fleet, Claim: held.claim,
			External: b.API.ExternalBase()}})
	app.Start(t.Context())
	// A BOUND ON THE WAIT, never its verdict: the duty's first look is made as it starts.
	wait, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	select {
	case <-service.message:
	case <-wait.Done():
		t.Fatal("nothing reached the browser")
	}
	took := service.Took()
	var said struct {
		Notification struct {
			Title    string `json:"title"`
			Body     string `json:"body"`
			Navigate string `json:"navigate"`
		} `json:"notification"`
	}
	if err := json.Unmarshal(browser.Open(t, took[len(took)-1].Body), &said); err != nil {
		t.Fatal(err)
	}
	if n := said.Notification; n.Title != "swe mentioned you on ENG-2" || n.Body != "@jane look" ||
		n.Navigate != "https://crewlet.example.com/dashboard#/inbox/notice/notice-1" {
		t.Errorf("the browser is told %+v", n)
	}

	app.Stop(t.Context())
	held.mu.Lock()
	defer held.mu.Unlock()
	if held.last.Err() == nil {
		t.Error("the duty outlives the app")
	}
}
