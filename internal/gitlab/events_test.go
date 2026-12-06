package gitlab_test

import (
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/gitlab"
	"github.com/crewlet/crewlet/internal/integration"
)

// A HOOK GITLAB STOPPED CALLING IS WOKEN BY THE PASS, with the one call that
// switches it back on, and named, so the span it sent nothing in is reported:
// no API reads those events back.
func TestAPassWakesAHookGitLabStoppedCallingAndNamesIt(t *testing.T) {
	t.Parallel()
	f := newAdminInstance()
	sink := newRecordingSink()
	if _, err := reconcileAgainst(t, f, sink); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	f.mu.Lock()
	if len(f.hooks) != 1 {
		f.mu.Unlock()
		t.Fatalf("hooks = %+v, want the one this pass registered", f.hooks)
	}
	f.hooks[0].attrs["alert_status"] = "disabled"
	f.mu.Unlock()

	res, err := reconcileAgainst(t, f, sink)
	if err != nil {
		t.Fatalf("the pass over a switched-off hook: %v", err)
	}
	f.mu.Lock()
	tested, status := f.tested, f.hooks[0].attrs["alert_status"]
	f.mu.Unlock()
	if len(tested) != 1 || status != gitlab.HookExecutable {
		t.Fatalf("tested %v and the hook reads %v, want one test delivery switching it on", tested, status)
	}
	if len(res.Woken) != 1 || res.Woken[0].Err != nil || res.Woken[0].Until != nil ||
		len(res.Checked) != 1 || res.Checked[0] != res.Woken[0].Hook {
		t.Fatalf("woken %+v of checked %+v, want the one hook, switched off for good and back on",
			res.Woken, res.Checked)
	}
	missed := gitlab.WokenFinding(res.Woken[0].Hook, pinnedWake)
	if missed.Kind != integration.FindingDeliveriesMissed || !strings.Contains(missed.Detail, "2026-03-14T00:00:00Z") {
		t.Fatalf("the span's finding is %+v, want deliveries_missed naming when it was switched on", missed)
	}

	again, err := reconcileAgainst(t, f, sink)
	if err != nil {
		t.Fatalf("the pass after: %v", err)
	}
	if len(again.Woken) != 0 || len(f.tested) != 1 {
		t.Fatalf("a hook GitLab calls was woken again: %+v", again.Woken)
	}
}

// pinnedWake is when the case's hook was switched back on.
var pinnedWake = time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
