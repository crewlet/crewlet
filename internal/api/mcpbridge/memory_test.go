package mcpbridge_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// postMemory makes one request of endpoint's memory route.
func postMemory(t *testing.T, endpoint, method, body string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, mcpbridge.MemoryURL(endpoint), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := httpxtest.Pool(t).Do(req)
	if err != nil {
		t.Fatalf("%s the memory route: %v", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(got)
}

// A BOX'S SAVE REACHES THE SESSION WHOLE, and what stands in its place the box.
func TestABoxSavesItsNotes(t *testing.T) {
	t.Parallel()
	var got mcpbridge.MemorySave
	want := mcpbridge.MemorySaved{Standing: []mcpbridge.MemoryStanding{{Path: "a.md", Wrote: "w", Stored: "s",
		Content: "theirs", Deleted: 7, Unkept: true, NoRoom: true, Lines: true}}, Later: []string{"b.md"}}
	endpoint := openHold(t, func(s *mcpbridge.Session) {
		s.Memory = func(_ context.Context, in mcpbridge.MemorySave) (mcpbridge.MemorySaved, error) {
			got = in
			return want, nil
		}
	})
	sent := mcpbridge.MemorySave{Files: []mcpbridge.MemoryFile{{Path: "a.md", Content: "ours", Executable: true},
		{Path: "b.md", Removed: true}}, Handed: map[string]mcpbridge.MemoryHanded{"a.md": {Digest: "s", Merged: true}},
		Deleted: map[string]int64{"a.md": 7}, Past: []mcpbridge.MemoryText{{Path: "a.md", Digest: "w"}}, There: []string{"a.md"}, Waits: true}
	raw, err := json.Marshal(sent)
	if err != nil {
		t.Fatal(err)
	}
	resp, body := postMemory(t, endpoint, http.MethodPost, string(raw))
	var answer mcpbridge.MemorySaved
	if err := json.Unmarshal([]byte(body), &answer); err != nil || resp.StatusCode != http.StatusOK ||
		!reflect.DeepEqual(answer, want) {
		t.Errorf("answered %d %s (%v), want %+v", resp.StatusCode, body, err, want)
	}
	if !reflect.DeepEqual(got, sent) {
		t.Errorf("the session was sent %+v, want %+v", got, sent)
	}
}

// A SAVE THIS NODE DOES NOT MAKE IS DECLINED, one that failed is asked again, and a
// closed seat's is neither: no box reads any of them as a note kept.
func TestASaveThatIsNotMadeIsNeverReadAsKept(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		edit   func(*mcpbridge.Session)
		method string
		body   string
		want   int
		says   string
	}{
		"none is made here": {want: http.StatusNotFound},
		"read, not posted":  {edit: savedAs(nil), method: http.MethodGet, want: http.StatusMethodNotAllowed},
		"no save":           {edit: savedAs(nil), body: "notes", want: http.StatusBadRequest},
		"declined": {edit: savedAs(fmt.Errorf("%w: another node drives the box", sandbox.ErrMemoryNotSaved)),
			want: http.StatusOK, says: `"declined":true`},
		"too soon": {edit: savedAs(sandbox.ErrMemorySaveTooSoon), want: http.StatusOK, says: `"declined":false,"soon":true`},
		"failed":   {edit: savedAs(errors.New("the log")), want: http.StatusServiceUnavailable},
		"the seat left": {edit: func(s *mcpbridge.Session) {
			savedAs(nil)(s)
			s.Fence = func() error { return coord.ErrUnavailable }
		}, want: http.StatusServiceUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			method, body := tc.method, tc.body
			if method == "" {
				method = http.MethodPost
			}
			if body == "" {
				body = `{"files":[]}`
			}
			resp, got := postMemory(t, openHold(t, tc.edit), method, body)
			if resp.StatusCode != tc.want || !strings.Contains(got, tc.says) {
				t.Errorf("answered %d %s, want %d saying %q", resp.StatusCode, got, tc.want, tc.says)
			}
		})
	}
}

func savedAs(err error) func(*mcpbridge.Session) {
	return func(s *mcpbridge.Session) {
		s.Memory = func(context.Context, mcpbridge.MemorySave) (mcpbridge.MemorySaved, error) {
			return mcpbridge.MemorySaved{}, err
		}
	}
}

// A SAVE THAT REACHES ANOTHER NODE IS MADE BY THE SEAT'S HOLDER, whose box it is.
//
// Mutation: leave [mcpbridge.MemoryPattern] out of the relay's mux.
func TestASaveIsRelayedToTheSeatsHolder(t *testing.T) {
	t.Parallel()
	f := newFleet(t, 2, 10*time.Second)
	saved := 0
	url := f.takeOver(t, f.members[1], &mcpbridge.Session{RunID: "run-1", Launch: "job-1", Handle: "dev",
		Role: "Engineer", Surface: serversSurface(t), Ledger: &ledger{},
		Memory: func(_ context.Context, in mcpbridge.MemorySave) (mcpbridge.MemorySaved, error) {
			saved += len(in.Files)
			return mcpbridge.MemorySaved{Later: []string{"b.md"}}, nil
		}})
	if !strings.HasPrefix(url, f.members[0].server.URL) {
		t.Fatalf("the endpoint %q is not the fleet's address", url)
	}
	resp, body := postMemory(t, url, http.MethodPost, `{"files":[{"path":"a.md","content":"a"}]}`)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "b.md") || saved != 1 {
		t.Errorf("a relayed save answered %d %s after %d files", resp.StatusCode, body, saved)
	}
}
