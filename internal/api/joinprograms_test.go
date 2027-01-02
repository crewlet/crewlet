package api_test

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/nodejoin"
	"github.com/crewlet/crewlet/internal/nodeprogram"
)

// programAt is where a machine with [joinCode] gets the program whose sum is sum.
func programAt(sum string) string { return nodejoin.AskPath + joinCode.ID() + "/programs/" + sum }

// fetches is what a machine without a credential is answered at path.
func fetches(ctx context.Context, a *api.App, path, accepts string) *http.Response {
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, path, http.NoBody)
	if accepts != "" {
		r.Header.Set("Accept-Encoding", accepts)
	}
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, r)
	return rec.Result()
}

// A NEW SERVER GETS THE SCRIPT AND THE PROGRAMS BEFORE IT HAS ANY CREDENTIAL, and a program only with a code of the company's. What is refused says
// so in a status that `curl -f` ends with, so that no answer of a refusal is ever taken for a program.
//
// Mutations, each red: ask for a token; give the program without a code; compress it for who didn't ask; answer a refusal with 200.
func TestANewServerGetsCrewletFromTheCompany(t *testing.T) {
	t.Parallel()
	seam, b := &fakeNodeJoins{program: strings.Repeat("a program ", 100_000)}, closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, NodeJoins: seam})

	script := fetches(t.Context(), a, nodeprogram.ScriptPath, "")
	if said, err := io.ReadAll(script.Body); err != nil || script.StatusCode != http.StatusOK || string(said) != "#!/bin/sh\n" ||
		script.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("the script is %d %q %v, %v", script.StatusCode, said, script.Header, err)
	}

	plain := fetches(t.Context(), a, programAt("abc"), "")
	if got, err := io.ReadAll(plain.Body); err != nil || plain.StatusCode != http.StatusOK || string(got) != seam.program ||
		plain.ContentLength != int64(len(seam.program)) || plain.Header.Get("Content-Encoding") != "" {
		t.Errorf("a program is %d with %d bytes of %d, %v, %v", plain.StatusCode, len(got), len(seam.program), plain.Header, err)
	}
	small := fetches(t.Context(), a, programAt("abc"), "deflate, gzip")
	from, err := gzip.NewReader(small.Body)
	if err != nil || small.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("for who takes gzip it is %v, %v", small.Header, err)
	}
	if got, err := io.ReadAll(from); err != nil || string(got) != seam.program {
		t.Errorf("compressed it holds %d bytes of %d, %v", len(got), len(seam.program), err)
	}

	for name, tc := range map[string]struct {
		path   string
		refuse error
		status int
		says   string
	}{
		"another release's program": {programAt("abd"), nil, http.StatusNotFound, "join_no_program"},
		"nobody's code":             {nodejoin.AskPath + "00000000/programs/abc", nil, http.StatusNotFound, "join_unknown"},
		"no script here":            {nodeprogram.ScriptPath, nodeprogram.ErrNone, http.StatusNotFound, "join_no_program"},
		"a store that broke":        {programAt("abc"), errors.New("broke"), http.StatusInternalServerError, "join_failed"},
	} {
		seam.refuse = tc.refuse
		got := fetches(t.Context(), a, tc.path, "gzip")
		if said, err := io.ReadAll(got.Body); err != nil || got.StatusCode != tc.status || !strings.Contains(string(said), tc.says) {
			t.Errorf("%s: %d %s, %v; want %d and %s", name, got.StatusCode, said, err, tc.status, tc.says)
		}
	}
}

// ANYBODY CAN ASK FOR A PROGRAM, AND NO MORE THAN A FEW KEEP THE NODE BUSY: the next is told when to come again, before anything is read for it. A
// place is free again once one has its program, or goes away.
//
// Mutations, each red: send to everybody at once; keep the place of one that went.
func TestAFewProgramsAreSentAtOnce(t *testing.T) {
	t.Parallel()
	sending, b := make(chan struct{}), closedPosture()
	seam := &fakeNodeJoins{program: "a program", sending: sending}
	a := newApp(t, api.Options{Bootstrap: &b, NodeJoins: seam})
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	const places = 4
	gone := make(chan struct{}, places)
	for range places {
		go func() {
			_ = fetches(ctx, a, programAt("abc"), "").Body.Close()
			gone <- struct{}{}
		}()
		<-sending
	}
	came, went := context.WithCancel(t.Context())
	went() // so that one which got a place all the same doesn't wait in it
	late := fetches(came, a, programAt("abc"), "")
	if said, err := io.ReadAll(late.Body); err != nil || late.StatusCode != http.StatusServiceUnavailable || late.Header.Get("Retry-After") != "5" ||
		!strings.Contains(string(said), "join_programs_busy") {
		t.Errorf("one more than there are places hears %d %s %v, %v", late.StatusCode, said, late.Header, err)
	}
	leave()
	for range places {
		<-gone
	}
	seam.sending = nil
	if got := fetches(t.Context(), a, programAt("abc"), ""); got.StatusCode != http.StatusOK {
		t.Errorf("once they are gone the next hears %d", got.StatusCode)
	}
}
