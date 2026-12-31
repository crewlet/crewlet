package setupapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/setup"
)

// THE SURFACE LEASE IS STILL HELD WHEN THE PASS'S OUTCOME IS WRITTEN.
//
// The lease is what makes these rows safe to write; a pass's outcome (phase,
// findings, attempts) written outside it lets a reconcile tick that read the
// row earlier fold its own copy back over an operator's disconnect, turning
// Disconnecting back into connected.
//
// Observable only from inside the write, since the release is a frame later:
// the store asks for the guard itself, and being GIVEN it proves nobody holds
// it.
func TestTheSurfaceLeaseIsHeldWhenThePassIsRecorded(t *testing.T) {
	t.Parallel()
	s := workingAtDesk(t)
	status, runner := s.withPass(t, &recordingPass{kind: "desk"})

	var writes, unguarded int
	status.mu.Lock()
	status.onSave = func(state integration.State) {
		if state.Kind != "desk" {
			return
		}
		writes++
		_, release, held, err := runner.Hold(context.Background(), "desk")
		if err != nil {
			return
		}
		if held {
			unguarded++
			release()
		}
	}
	status.mu.Unlock()

	out := s.do(t, http.MethodPost, "/setup/integrations/desk/provision", `{}`, nil)
	if out.Code != http.StatusOK {
		t.Fatalf("provision = %d: %s", out.Code, out.Body)
	}
	if writes == 0 {
		t.Fatal("the premise is wrong: the pass recorded nothing")
	}
	if unguarded != 0 {
		t.Errorf("%d of %d status write(s) happened with the surface guard "+
			"free, so a reconcile tick can fold its own row over the top of "+
			"this one", unguarded, writes)
	}
}

// A RUN ID WAS UNNAMEABLE, so the route that serves one was reachable only by
// the caller that had just started it.
//
// `GET /setup/integrations/{kind}/runs/{id}` has always answered one pass with
// its findings, and nothing anywhere could tell a reader an id — so an
// operator opening a Findings tab had no way in. The listing is what makes the
// route addressable.
func TestThePassesOfOneSurfaceAreListable(t *testing.T) {
	t.Parallel()
	s := workingAtDesk(t)
	status, runner := s.withPass(t, &recordingPass{kind: "desk"})

	// BEFORE ANY PASS: an empty list, never null, and it says whose
	// history it is — a node that ran nothing here is an honest answer to
	// a question the reader did not mean to ask.
	before := s.do(t, http.MethodGet, "/setup/integrations/desk/runs", "", nil)
	if before.Code != http.StatusOK {
		t.Fatalf("runs = %d: %s", before.Code, before.Body)
	}
	var empty struct {
		Runs  []map[string]any `json:"runs"`
		Scope string           `json:"scope"`
	}
	if err := json.Unmarshal(before.Body.Bytes(), &empty); err != nil {
		t.Fatalf("decode the empty listing: %v", err)
	}
	if empty.Runs == nil {
		t.Error("runs is null before any pass, so a client rendering its " +
			"length has to guard the field as well")
	}
	if empty.Scope == "" {
		t.Error("the listing does not say whose history it is, and it is " +
			"this node's rather than the fleet's")
	}

	if out := s.do(t, http.MethodPost, "/setup/integrations/desk/provision",
		`{}`, nil); out.Code != http.StatusOK {

		t.Fatalf("provision = %d: %s", out.Code, out.Body)
	}

	after := s.do(t, http.MethodGet, "/setup/integrations/desk/runs", "", nil)
	var listed struct {
		Runs []map[string]any `json:"runs"`
	}
	if err := json.Unmarshal(after.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode the listing: %v", err)
	}
	if len(listed.Runs) != 1 {
		t.Fatalf("the listing has %d runs after one pass: %s",
			len(listed.Runs), after.Body)
	}
	if got := listed.Runs[0]; got["cause"] != "provision" || got["by"] == nil {
		t.Errorf("the listed run says it was started by %v, for %v; want who asked, and that they did",
			got["by"], got["cause"])
	}
	id, _ := listed.Runs[0]["run_id"].(string)
	if id == "" {
		t.Fatal("the listed run carries no id, which is the whole point of it")
	}

	// AND THE ID ADDRESSES THE RUN, which is what the listing exists for.
	one := s.do(t, http.MethodGet, "/setup/integrations/desk/runs/"+id, "", nil)
	if one.Code != http.StatusOK {
		t.Fatalf("runs/%s = %d: %s", id, one.Code, one.Body)
	}

	// A SURFACE THIS BUILD DOES NOT KNOW is a 404 rather than an empty
	// list, because an empty list would say "this node ran no passes for
	// your typo".
	if bad := s.do(t, http.MethodGet, "/setup/integrations/nowhere/runs", "",
		nil); bad.Code != http.StatusNotFound {

		t.Errorf("an unknown surface listed runs with %d", bad.Code)
	}

	// CHECK NOW IS TOLD APART FROM THE PASS THAT WRITES. The clock stands still here, so
	// that pass would be the look a check asks for: its record goes first.
	if err := status.ForgetIntegration(t.Context(), "desk"); err != nil {
		t.Fatal(err)
	}
	if out := s.do(t, http.MethodPost, "/setup/integrations/desk/check", `{}`, nil); out.Code != http.StatusAccepted {
		t.Fatalf("check = %d: %s", out.Code, out.Body)
	}
	s.setup.ChecksEnded()
	if runs := runner.Recent("desk"); len(runs) != 2 || runs[0].Cause != setup.CauseCheck || runs[0].By == "" {
		t.Errorf("the runner remembers %+v, want the check on top, and whose it was", runs)
	}
}
