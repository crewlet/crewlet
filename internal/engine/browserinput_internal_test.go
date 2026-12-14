package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/browser"
)

// heldAt is the hold the job's hub s states once its control has read the take
// at epoch, made while the hub was open, waiting on the polls it holds until
// it does within viewedWithin.
func heldAt(t *testing.T, s mcpbridge.Browser, epoch int64) browser.Hold {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), viewedWithin)
	defer cancel()
	for {
		answer, err := s.Answer(browser.PollQuery{})
		q := browser.PollQuery{}
		switch {
		case err == nil && answer.Hold != nil && answer.Hold.Epoch == epoch:
			return *answer.Hold
		case err == nil:
			q = browser.PollQuery{Hub: answer.Hub, Level: answer.Level}
		case !errors.Is(err, browser.ErrHoldUnread):
			t.Fatalf("the job's hub answers %v", err)
		}
		_, moved, err := s.Poll(ctx, q)
		if err != nil {
			t.Fatalf("poll the job's hub: %v", err)
		}
		if moved == nil {
			continue
		}
		select {
		case <-moved:
		case <-ctx.Done():
			t.Fatalf("the job's hub stated no hold at epoch %d within %s of the take", epoch, viewedWithin)
		}
	}
}

// pollScreen is the box's poll of the browser routes of endpoint at q, as its
// relay asks it, failing t on anything but a 200.
func pollScreen(t *testing.T, client *http.Client, endpoint string, q browser.PollQuery) browser.PollAnswer {
	t.Helper()
	query := url.Values{"hub": {q.Hub}, "level": {strconv.Itoa(q.Level)}}
	if q.NamesAfter {
		query.Set("after", strconv.FormatInt(q.After, 10))
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		mcpbridge.BrowserURL(endpoint)+"/poll?"+query.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("poll the job's browser: %v", err)
	}
	defer res.Body.Close()
	var answer browser.PollAnswer
	if res.StatusCode != http.StatusOK || json.NewDecoder(res.Body).Decode(&answer) != nil {
		t.Fatalf("the box's poll was answered %d", res.StatusCode)
	}
	return answer
}

// checkinScreen posts the box's check-in for launch to the browser routes of
// endpoint, the job's own, as its relay does once the helper answers:
// connected, its supervisor answering, playing a hold, so the job's hub tells
// who controls the browser, which a take reads, failing t on anything but a
// 204.
func checkinScreen(t *testing.T, client *http.Client, endpoint, launch string) {
	t.Helper()
	body, err := json.Marshal(browser.Checkin{V: browser.WireVersion, Job: launch, Connected: true, SinceMS: 1,
		Supervisor: browser.SupervisorAnswering, Plays: []browser.Play{browser.PlayHold}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Post(mcpbridge.BrowserURL(endpoint)+"/checkin", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("post the box's check-in: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("the box's check-in was answered %d", res.StatusCode)
	}
}
