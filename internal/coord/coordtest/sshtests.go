package coordtest

import (
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
)

// ---- SSH tests ----------------------------------------------------------- //

// The two authorities a rotation tests a server with, as fingerprints. The
// second carries a slash, which a key segment escapes.
const (
	sshCurrent = "SHA256:currentAuthorityFingerprint0000000000000000"
	sshNext    = "SHA256:next/AuthorityFingerprint+0000000000000000"
)

func (h *fleetHarness) sshTest(host, authority string, at time.Time, ok bool) coord.SSHTest {
	h.t.Helper()
	s, err := h.f.PutSSHTest(h.ctx, coord.SSHTest{
		Host: host, Authority: authority, At: at, By: "jane-doe", ByKind: iam.ActorHuman, OK: ok,
		Steps: []coord.SSHTestStep{{ID: "reach", OK: true, Detail: "Reached api-1.example.com:22."},
			{ID: "host_key", OK: ok, Detail: "The server presented a pinned host key."}},
	})
	if err != nil {
		h.t.Fatalf("PutSSHTest(%s, %s): %v", host, authority, err)
	}
	return s
}

var sshTestCases = []fleetCase{{
	// ONE RECORD PER SERVER AND AUTHORITY, THE LAST TEST WRITTEN STANDS: a
	// test is recorded as it ends, so the last write is the last test to
	// finish, whatever clock pressed it. A rotation's promote reads it, so an
	// earlier stamp written second is the answer, never the stale one before
	// it; and versions order writes across the bucket, every entry alike.
	name: "the latest SSH test stands per server and authority, whole",
	fn: func(h *fleetHarness) {
		first := h.sshTest("api-1", sshNext, h.now().Add(time.Minute), true)
		if first.Version == 0 || first.Host != "api-1" || first.Authority != sshNext || len(first.Steps) != 2 ||
			!first.At.Equal(h.now().Add(time.Minute)) {
			h.t.Fatalf("stored %+v", first)
		}
		second := h.sshTest("api-1", sshNext, h.now(), false)
		if second.OK || !second.WrittenAfter(first) || !second.At.Equal(h.now()) {
			h.t.Fatalf("an earlier stamp written second returned %+v, want it stored over %+v", second, first)
		}
		current := h.sshTest("api-1", sshCurrent, h.now().Add(-time.Hour), true)
		if !current.OK || current.Authority != sshCurrent || !current.WrittenAfter(second) {
			h.t.Fatalf("a test with the current authority = %+v, want a record of its own, written after %+v",
				current, second)
		}
		read, found, err := h.f.SSHTest(h.ctx, "api-1", sshNext)
		if err != nil || !found || read.Version != second.Version || read.OK {
			h.t.Fatalf("SSHTest(api-1, next) = %+v (found %v, %v), want the failed test, written last", read, found, err)
		}
		all, err := h.f.ListSSHTests(h.ctx)
		if err != nil || len(all) != 2 || all[1].Version != second.Version || all[1].OK ||
			!all[0].WrittenAfter(all[1]) {
			h.t.Fatalf("ListSSHTests = %+v, %v; want the current authority's, written after next's failure", all, err)
		}
		if _, found, err := h.f.SSHTest(h.ctx, "db-2", sshNext); found || err != nil {
			h.t.Fatalf("a server never tested reads (found %v, %v)", found, err)
		}
		if gone, err := h.f.DeleteSSHTest(h.ctx, "api-1", sshNext, first.Version); err != nil || gone {
			h.t.Fatalf("a remove at a replaced record's version = (%v, %v), want a lost race", gone, err)
		}
		if gone, err := h.f.DeleteSSHTest(h.ctx, "api-1", sshNext, current.Version); err != nil || gone {
			h.t.Fatalf("a remove at another record's version = (%v, %v), want a lost race", gone, err)
		}
		if gone, err := h.f.DeleteSSHTest(h.ctx, "api-1", sshNext, second.Version); err != nil || !gone {
			h.t.Fatalf("a remove at the current version = (%v, %v)", gone, err)
		}
		if _, found, _ := h.f.SSHTest(h.ctx, "api-1", sshNext); found {
			h.t.Fatal("a removed test still reads")
		}
	},
}, {
	// BOUNDED BY ITS WRITER, and a refused write leaves nothing behind.
	name: "an SSH test names its server, authority, instant and author, and stays within its bounds",
	fn: func(h *fleetHarness) {
		step := []coord.SSHTestStep{{ID: "reach", OK: true, Detail: "Reached."}}
		long := []coord.SSHTestStep{{ID: "reach", Detail: strings.Repeat("x", coord.MaxSSHTestDetailBytes+1)}}
		many := make([]coord.SSHTestStep, 9)
		for i := range many {
			many[i] = coord.SSHTestStep{ID: "reach"}
		}
		ok := coord.SSHTest{Host: "api-1", Authority: sshCurrent, At: h.now(), By: "jane-doe", ByKind: iam.ActorHuman, Steps: step}
		for name, mutate := range map[string]func(*coord.SSHTest){
			"no host":           func(s *coord.SSHTest) { s.Host = "" },
			"a dotted host":     func(s *coord.SSHTest) { s.Host = "api.1" },
			"no authority":      func(s *coord.SSHTest) { s.Authority = "" },
			"an authority name": func(s *coord.SSHTest) { s.Authority = "crewlet-ssh-ca-1" },
			"no instant":        func(s *coord.SSHTest) { s.At = time.Time{} },
			"no author":         func(s *coord.SSHTest) { s.By = "" },
			"no author kind":    func(s *coord.SSHTest) { s.ByKind = "" },
			"no step":           func(s *coord.SSHTest) { s.Steps = nil },
			"too many steps":    func(s *coord.SSHTest) { s.Steps = many },
			"a long sentence":   func(s *coord.SSHTest) { s.Steps = long },
		} {
			bad := ok
			mutate(&bad)
			if _, err := h.f.PutSSHTest(h.ctx, bad); err == nil {
				h.t.Errorf("PutSSHTest with %s was accepted", name)
			}
		}
		if all, _ := h.f.ListSSHTests(h.ctx); len(all) != 0 {
			h.t.Errorf("a refused test left %+v behind", all)
		}
	},
}, {
	name: "SSH tests list by server, then authority",
	fn: func(h *fleetHarness) {
		h.sshTest("db-2", sshCurrent, h.now(), true)
		h.sshTest("api-1", sshNext, h.now(), true)
		h.sshTest("api-1", sshCurrent, h.now(), true)
		all, err := h.f.ListSSHTests(h.ctx)
		if err != nil || len(all) != 3 || all[0].Host != "api-1" || all[0].Authority != sshCurrent ||
			all[1].Authority != sshNext || all[2].Host != "db-2" || all[0].Version == 0 {
			h.t.Fatalf("ListSSHTests = %+v, %v; want api-1's two, then db-2's", all, err)
		}
	},
}}
