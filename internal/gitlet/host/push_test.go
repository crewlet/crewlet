package host_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/gitletfault"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/gitlet/host"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// pendingAt is a proposal's answer that its record is durable at seq and
// applied nowhere yet.
func pendingAt(seq uint64) gitlet.ProposeResult {
	return gitlet.ProposeResult{Outcome: statelog.OutcomePending, OpID: "op-pending",
		Position: statelog.Position{Stream: gitlet.Domain{}.Stream().Name, Seq: seq}}
}

// ADR-0084: git is told ok for a ref ONLY from the push's own applied row — a
// pending answer is waited on and its row read, and never reported as ok.
func TestAnOkIsAnsweredOnlyFromAnAppliedRow(t *testing.T) {
	t.Run("the row is found", func(t *testing.T) {
		e := &recording{propose: func(ctx context.Context, inner host.Estate, p gitlet.Proposal) (gitlet.ProposeResult, error) {
			res, err := inner.Propose(ctx, p)
			if err != nil || res.Outcome != statelog.OutcomeApplied {
				return res, err
			}
			return gitlet.ProposeResult{Outcome: statelog.OutcomePending, Position: res.Position, OpID: res.OpID}, nil
		}}
		c := newCase(t, gitlettest.SoloOptions{Shape: gitlettest.Shape{Timing: fast, WrapEstate: e.wrap}},
			gitlettest.Settings())
		p := gitlettest.NewPerson(t, c.Fleet, "ceo")
		work := p.Init()
		head := p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
		if res := p.PushOnce(c.Ctx, work, c.URL(0), "main"); !res.OK("refs/heads/main") {
			t.Fatalf("a pending push whose row is then found: %s", res)
		}
		if len(e.seen("outcome")) == 0 {
			t.Error("the push was answered ok without its row being read")
		}
		if got := p.LsRemote(c.URL(0), 0)["refs/heads/main"]; got != head {
			t.Errorf("ls-remote shows main at %q, want %s", got, head)
		}
	})
	for _, tc := range []struct {
		name    string
		seen    uint64 // the position the outcome read answers at
		reason  string
		against uint64 // the record's position
	}{
		{name: "no row until the grace", seen: 5, against: 1 << 20, reason: "(pending: durable at "},
		{name: "no row past its record", seen: 1<<20 + 1, against: 1 << 20, reason: "(not_applied: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &recording{
				propose: func(context.Context, host.Estate, gitlet.Proposal) (gitlet.ProposeResult, error) {
					return pendingAt(tc.against), nil
				},
				outcome: func(context.Context, host.Estate, gitlet.OutcomeQuery) (gitlet.PushOutcome, error) {
					return gitlet.PushOutcome{Found: false,
						Position: statelog.Position{Stream: gitlet.Domain{}.Stream().Name, Seq: tc.seen}}, nil
				},
			}
			c := newCase(t, gitlettest.SoloOptions{Shape: gitlettest.Shape{Timing: fast, WrapEstate: e.wrap}},
				gitlettest.Settings())
			p := gitlettest.NewPerson(t, c.Fleet, "ceo")
			work := p.Init()
			p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
			res := p.PushOnce(c.Ctx, work, c.URL(0), "main")
			reason, rejected := res.Rejected("refs/heads/main")
			if !rejected || !strings.Contains(reason, tc.reason) {
				t.Errorf("printed %q, want %s…: %s", reason, tc.reason, res)
			}
			if got := p.LsRemote(c.URL(0), 0)["refs/heads/main"]; got != "" {
				t.Errorf("main moved to %s, and no row was ever applied", got)
			}
		})
	}
}

// A pending push is read again for at most the grace, then reported pending end
// to end: the person's git prints it pending, its outcome having been read. The
// reads' spacing is held exactly in a bubble
// (TestAPendingPushIsReadAgainUntilItsGraceIsSpent).
func TestAPendingPushWaitsAtMostTheStallGrace(t *testing.T) {
	timing := fast
	timing.PendingGrace = 300 * time.Millisecond
	e := &recording{
		propose: func(context.Context, host.Estate, gitlet.Proposal) (gitlet.ProposeResult, error) {
			return pendingAt(1 << 20), nil
		},
		outcome: func(context.Context, host.Estate, gitlet.OutcomeQuery) (gitlet.PushOutcome, error) {
			return gitlet.PushOutcome{}, fmt.Errorf("refused: no data node answered")
		},
	}
	c := newCase(t, gitlettest.SoloOptions{Shape: gitlettest.Shape{Timing: timing, WrapEstate: e.wrap}},
		gitlettest.Settings())
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	res := p.PushOnce(c.Ctx, work, c.URL(0), "main")
	if reason, _ := res.Rejected("refs/heads/main"); !strings.Contains(reason, "(pending: durable at ") {
		t.Errorf("a push whose outcome never resolved printed %q: %s", reason, res)
	}
	if len(e.seen("outcome")) == 0 {
		t.Errorf("the outcome of a push answered pending was never read in its grace of %v", timing.PendingGrace)
	}
}

// A token bound to nobody fetches, and every push it makes is
// refused — at the advertisement, and at a POST that skipped it — and
// recorded.
func TestAnUnboundTokenCannotPush(t *testing.T) {
	c := newCase(t, gitlettest.SoloOptions{}, gitlettest.Settings())
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	head := p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	c.MustPush(p, work, "main")

	ci := gitlettest.NewPerson(t, c.Fleet, "")
	clone := ci.Clone(c.URL(0))
	ci.Commit(clone, map[string]string{"ci.txt": "ci\n"}, "from ci")
	res := ci.PushOnce(c.Ctx, clone, c.URL(0), "main")
	if res.Err == nil || !strings.Contains(res.Stderr, "fatal: remote error: this token is not bound to a person: ") {
		t.Errorf("an unbound token's push: %s", res)
	}
	// A POST THAT SKIPPED THE ADVERTISEMENT: deletions carry no pack, so the
	// command section is the whole body. The token's grant refuses every
	// command (ADR-0088) as not_permitted, in the advertisement's sentence.
	body := pkt(head+" "+gitrefZero+" refs/heads/main\x00report-status\n") +
		pkt(head+" "+gitrefZero+" refs/heads/feature\n") + "0000"
	resp, report := post(t, c, 0, "", "git-receive-pack", "", body)
	for _, ref := range []string{"refs/heads/main", "refs/heads/feature"} {
		if resp.StatusCode != http.StatusOK ||
			!strings.Contains(report, "ng "+ref+" not_permitted: this token is not bound to a person") {
			t.Errorf("an unbound token's hand-built push answered %d %q for %s", resp.StatusCode, report, ref)
		}
	}
	if got := c.Rows().Refs["refs/heads/main"]; got != head {
		t.Errorf("main is at %s after refused pushes, want %s", got, head)
	}
	var unbound int
	for _, a := range c.Fleet.Audited() {
		// RECORDED AS THE BARE CREDENTIAL, ci's token acting under its own
		// login with no seat — never as a seat's holder.
		if a.Outcome == types.AuditRefused && a.Refusal == string(host.RefusalUnbound) &&
			a.OperatorID == iam.TokenLogin("ci") && a.ActorName == iam.TokenLogin("ci") &&
			a.ActorKind == string(iam.ActorOperator) && a.Transport == types.TransportGit {
			unbound++
		}
	}
	if unbound != 2 {
		t.Errorf("%d unbound refusals were recorded, want 2: %+v", unbound, c.Fleet.Audited())
	}
}

// gitrefZero is the id git sends for a ref that does not exist.
const gitrefZero = "0000000000000000000000000000000000000000"

// Every push is one record on the receiving node, as the person
// whose token pushed it; a fetch is none. The push's row names the same
// person, and git as what built it.
//
// Mutation: the relay's landing names no way (Via unset in session.go) — the
// proposal is refused naming via, and the push lands no row.
func TestEveryPushIsAuditedAsItsPerson(t *testing.T) {
	c := newCase(t, gitlettest.SoloOptions{}, gitlettest.Settings())
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	c.MustPush(p, work, "main")
	p.Git().Run(t, work, "commit", "--quiet", "--amend", "-m", "rewritten")
	forced := p.PushOnceArgs(c.Ctx, work, []string{"--force"}, c.URL(0), "main")
	if _, rejected := forced.Rejected("refs/heads/main"); !rejected {
		t.Fatalf("a force-push to protected main: %s", forced)
	}
	before := len(c.Fleet.Audited())
	p.Clone(c.URL(0))
	audited := c.Fleet.Audited()
	if len(audited) != before {
		t.Errorf("a clone was recorded: %+v", audited[before:])
	}
	if len(audited) != 2 {
		t.Fatalf("two pushes were recorded as %d: %+v", len(audited), audited)
	}
	// The refused force-push is an attempt, recorded after the applied push.
	rows := pushRows(t, c)
	if len(rows) != 2 || rows[0].PackID != "" || rows[0].Commands[0].Reason != gitlet.RefusalProtectedForce {
		t.Fatalf("an applied push and an attempt left %d rows: %+v", len(rows), rows)
	}
	rows = rows[1:]
	// AND ITS ROW AS THE SAME PERSON'S, received by git: the credential the
	// actor, the seat beside it, and no run — a person's push names none.
	if r := rows[0]; r.Via != gitlet.ViaGit || r.Actor != iam.TokenLogin("ceo") ||
		r.ActorKind != string(gitlet.PrincipalOperator) || r.ActorSeat != "ceo" || !r.Run.IsZero() {
		t.Errorf("the applied push's row names it %q by %q (%s, seat %q, run %+v), want git's, by ceo's "+
			"token and their seat, with no run", r.Via, r.Actor, r.ActorKind, r.ActorSeat, r.Run)
	}
	applied, refused := audited[0], audited[1]
	// AS CEO: the seat as the author, kind human, and ceo's token — its login,
	// iam.ActorFor's operator id — as the credential.
	want := types.OperatorActed{ActorName: "ceo", ActorKind: string(iam.ActorHuman),
		OperatorID: iam.TokenLogin("ceo"), Transport: types.TransportGit,
		Tool: host.AuditTool, Repo: gitlettest.RepoName, Outcome: types.AuditApplied,
		Position: rows[0].Position.String(), RequestID: applied.RequestID}
	if applied != want {
		t.Errorf("the applied push was recorded as %+v, want %+v", applied, want)
	}
	if id, err := uuid.Parse(applied.RequestID); err != nil || id.Version() != 7 {
		t.Errorf("the record's request id %q is not a UUIDv7 (%v)", applied.RequestID, err)
	}
	if refused.Outcome != types.AuditRefused || refused.Refusal != string(gitlet.RefusalProtectedForce) ||
		refused.ActorName != "ceo" || refused.ActorKind != string(iam.ActorHuman) || !refused.Failed {
		t.Errorf("the refused force-push was recorded as %+v", refused)
	}
}

// EVERY PUSH THE NODE ADMITS IS ONE RECORD, HOWEVER IT ENDS, and one push in
// its repository's heat. Recorded failed, as its pusher: a 503 at its sync (a
// minority node's answer, at the advertisement or the POST), a fault on its way
// to its run, a body this node cannot decode. Recorded refused, as its pusher:
// one declaring more than a push may send, judged after admission. Each step's
// failure is confirmed where it was meant to happen (the code log's line, the
// fault's point, the status), so a step failing elsewhere proves nothing.
//
// Mutation: end any exit's record as none of a push's ends (pushAudit.none), or
// judge the declared length before admission, and its step finds no record and
// the heat a push short.
func TestEveryPushTheNodeAdmitsIsRecordedHoweverItEnds(t *testing.T) {
	var failing atomic.Bool
	e := &recording{state: func(ctx context.Context, inner host.Estate, q gitlet.StateQuery) (gitlet.RepoSnapshot, error) {
		if failing.Load() && q.Fresh.Level == statelog.ReadLinearizable {
			return gitlet.RepoSnapshot{}, errNoQuorum
		}
		return inner.RepoState(ctx, q)
	}}
	var l logs
	c := newCase(t, gitlettest.SoloOptions{Logger: l.logger(), Shape: gitlettest.Shape{WrapEstate: e.wrap}},
		gitlettest.Settings())
	node := c.Fleet.Nodes()[0]
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	c.MustPush(p, work, "main", "main:refs/heads/topic")
	rows := c.Rows()
	id, topic := rows.Repo.ID, rows.Refs["refs/heads/topic"]
	p.Commit(work, map[string]string{"README.md": "two\n"}, "two")

	// gitPush is the person's own push of main, which fails.
	gitPush := func(t *testing.T) {
		t.Helper()
		if res := p.PushOnce(c.Ctx, work, c.URL(0), "main"); res.Err == nil {
			t.Fatalf("the push went through: %s", res)
		}
	}
	// unavailable is a push whose sync's read at the log's head fails, and
	// the code log's line its request logged, which says it failed there.
	unavailable := func(push func(t *testing.T), path string) func(t *testing.T) {
		return func(t *testing.T) {
			t.Helper()
			lines := l.count("code_git_unavailable", path)
			failing.Store(true)
			push(t)
			failing.Store(false)
			if l.count("code_git_unavailable", path) != lines+1 {
				t.Errorf("the push's request logged no code_git_unavailable for %s: %q", path,
					l.lines("code_git_unavailable"))
			}
		}
	}
	errFault := errors.New("a fault this case injected")
	// fault is the person's push stopped at the point at.
	fault := func(at gitletfault.Point) func(t *testing.T) {
		return func(t *testing.T) {
			t.Helper()
			reached := make(chan struct{})
			c.Fleet.Faults().Arm(at, gitletfault.Action{Once: true, Err: errFault, Reached: reached})
			gitPush(t)
			select {
			case <-reached:
			default:
				t.Errorf("the push never reached %s", at)
			}
		}
	}
	// answered asserts the hand-built POST req is answered status, saying says.
	answered := func(status int, says string, req func(t *testing.T) (*http.Response, string)) func(t *testing.T) {
		return func(t *testing.T) {
			t.Helper()
			if resp, body := req(t); resp.StatusCode != status || !strings.Contains(body, says) {
				t.Errorf("the push was answered %d %q, want %d saying %q", resp.StatusCode, body, status, says)
			}
		}
	}
	for _, step := range []struct {
		name    string
		push    func(t *testing.T)
		outcome types.AuditOutcome
		refusal host.AuditRefusal
	}{
		{"its advertisement's sync failing", unavailable(gitPush, "/info/refs"), types.AuditFailed, ""},
		// A DELETION OF TOPIC, sent alone: it carries no pack, so its command
		// section is its whole body, and nothing before the sync refuses it.
		{"its POST's sync failing", unavailable(func(t *testing.T) {
			answered(http.StatusServiceUnavailable, "the code log could not be read here",
				func(t *testing.T) (*http.Response, string) {
					return post(t, c, 0, "ceo", "git-receive-pack", "",
						pkt(topic+" "+gitrefZero+" refs/heads/topic\x00report-status\n")+"0000")
				})(t)
		}, "/git-receive-pack"), types.AuditFailed, ""},
		{"a fault past its commands", fault(gitletfault.HostAfterCommands), types.AuditFailed, ""},
		{"a fault past its sync", fault(gitletfault.HostAfterSync), types.AuditFailed, ""},
		{"a fault past its scratch", fault(gitletfault.HostAfterScratch), types.AuditFailed, ""},
		{"a body it cannot decode", answered(http.StatusUnsupportedMediaType, "content encoding br",
			func(t *testing.T) (*http.Response, string) {
				return postEncoded(t, c, "ceo", "br", "0000")
			}), types.AuditFailed, ""},
		{"a length declared past what one push may send", answered(http.StatusRequestEntityTooLarge,
			"past code.limits.max_push_bytes", func(t *testing.T) (*http.Response, string) {
				return raw(t, c, "ceo", "git-receive-pack", "", 2<<30, "0000")
			}), types.AuditRefused, host.RefusalPushTooLarge},
	} {
		t.Run(step.name, func(t *testing.T) {
			before, pushes := len(c.Fleet.Audited()), node.Host().Status(host.StatusAsk{Repo: id}).Repo.Day.Pushes
			step.push(t)
			audited := c.Fleet.Audited()[before:]
			// FAILED, stamped for a refused push as for a failed one, so the
			// event store's failure filter finds both.
			want := types.OperatorActed{ActorName: "ceo", ActorKind: string(iam.ActorHuman),
				OperatorID: iam.TokenLogin("ceo"), Transport: types.TransportGit, Tool: host.AuditTool,
				Repo: gitlettest.RepoName, Outcome: step.outcome, Refusal: string(step.refusal), Failed: true}
			if len(audited) != 1 {
				t.Fatalf("the push was recorded %d times: %+v; want once, as %+v", len(audited), audited, want)
			}
			got := audited[0]
			if got.RequestID == "" {
				t.Errorf("the push's record names no request id: %+v", got)
			}
			want.RequestID = got.RequestID
			if got != want {
				t.Errorf("the push was recorded as %+v, want %+v", got, want)
			}
			if n := node.Host().Status(host.StatusAsk{Repo: id}).Repo.Day.Pushes; n != pushes+1 {
				t.Errorf("the repository's heat counts %d pushes after the push, want %d", n, pushes+1)
			}
		})
	}
}

// postEncoded is a hand-built POST of the push service to node 0, as who, its
// body sent under the Content-Encoding encoding.
func postEncoded(t *testing.T, c *gitlettest.Case, who, encoding, body string) (*http.Response, string) {
	t.Helper()
	n := c.Fleet.Nodes()[0]
	req, err := http.NewRequestWithContext(c.Ctx, http.MethodPost,
		n.URL()+"/git/"+gitlettest.RepoName+"/git-receive-pack", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
	req.Header.Set("Content-Encoding", encoding)
	req.SetBasicAuth("crewlet", c.Fleet.Token(t, who))
	resp, err := n.Client().Do(req)
	if err != nil {
		t.Fatalf("POST git-receive-pack: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the answer to POST git-receive-pack: %v", err)
	}
	return resp, string(answer)
}

// ADR-0084: receive-pack never runs in a cache — every push, its
// advertisement included, is received in a scratch repository.
func TestReceivePackNeverRunsInACache(t *testing.T) {
	path, calls := gittest.Recording(t)
	c := newCase(t, gitlettest.SoloOptions{GitPath: path}, gitlettest.Settings())
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	c.MustPush(p, work, "main", "main:refs/heads/topic")
	p.Commit(work, map[string]string{"README.md": "two\n"}, "two")
	c.MustPush(p, work, "main")
	p.Git().Run(t, work, "commit", "--quiet", "--amend", "-m", "rewritten")
	if res := p.PushOnceArgs(c.Ctx, work, []string{"--force"}, c.URL(0), "main"); res.OK("refs/heads/main") {
		t.Fatalf("a force-push to protected main: %s", res)
	}
	clone := p.Clone(c.URL(0))
	p.Git().Run(t, clone, "fetch", "--quiet", c.URL(0))

	dir := c.Fleet.Nodes()[0].CacheDir()
	scratch, repos := filepath.Join(dir, "scratch")+"/", filepath.Join(dir, "repos")+"/"
	received := 0
	for _, call := range calls() {
		if len(call.Args) == 0 || call.Args[0] != "receive-pack" {
			continue
		}
		received++
		where := call.GitDir
		if where == "" {
			where = call.Args[len(call.Args)-1]
		}
		if strings.HasPrefix(where, repos) || !strings.HasPrefix(where, scratch) {
			t.Errorf("receive-pack ran in %s %v, outside scratch/", where, call.Args)
		}
	}
	if received < 4 {
		t.Errorf("only %d receive-pack processes ran for three pushes and their advertisements", received)
	}
}

// A push carrying a blob past code.limits.max_blob_bytes stores nothing and
// proposes nothing.
func TestAPushOverTheBlobLimitStoresNothing(t *testing.T) {
	e := &recording{}
	c := newCase(t, gitlettest.SoloOptions{Shape: gitlettest.Shape{Limits: gitlet.Limits{MaxBlobBytes: 1 << 10},
		WrapEstate: e.wrap}}, gitlettest.Settings())
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	p.Commit(work, map[string]string{"big.bin": strings.Repeat("x", 2<<10)}, "big")
	res := p.PushOnce(c.Ctx, work, c.URL(0), "main")
	reason, _ := res.Rejected("refs/heads/main")
	if !strings.Contains(reason, "[remote rejected]") || !strings.Contains(reason, "(blob_too_large: blob ") ||
		!strings.Contains(reason, "(big.bin) is 2.0 KiB, past code.limits.max_blob_bytes") {
		t.Errorf("a push over the blob limit printed %q: %s", reason, res)
	}
	if names := objects(t, c); len(names) > 0 {
		t.Errorf("a push over the blob limit stored %v", names)
	}
	if n := len(e.seen("propose")); n > 0 {
		t.Errorf("a push over the blob limit was proposed %d times", n)
	}
}

// fullBucket is a backend with no room left: a put reads what it is handed and
// is refused as a backend refuses one for room ([objstore.Full]), storing
// nothing, naming a room of the case's own ([caseRemedy]) — so a line that
// names it spliced the store's remedy rather than a spelling of its own.
type fullBucket struct{ objstore.Backend }

// caseRemedy is the room [fullBucket] names.
const caseRemedy = "an operator makes room in this case's own bucket"

func (fullBucket) Put(_ context.Context, name string, r io.Reader, _ objstore.PutMeta) error {
	if _, err := io.Copy(io.Discard, r); err != nil {
		return err
	}
	return &objstore.Full{Remedy: caseRemedy, Err: fmt.Errorf(
		"fullbucket: put %s: OBJ_crewlet_files holds as many bytes as it reserves", name)}
}

// A PUSH THE OBJECT STORE HAS NO ROOM FOR IS REFUSED AS FULL, naming the
// store's room: never `unavailable`, whose sentence says to push again into a
// store that refuses it the same until an operator makes room. Nothing is
// stored or proposed, and it is recorded refused under its own class, apart
// from a store that failed. Over the fleet bucket's twin, and over S3 through
// s3fake with no room (MinIO's drives at their floor) via the production
// backend.
//
// Mutation: answer a full store as `unavailable` (land.go's objstore.Full case
// removed) and this fails on git's line and the record; splice a room of the
// landing's own and it fails on the room; drop s3obj's classification and the
// s3fake arm fails.
func TestAPushTheStoreHasNoRoomForIsRefusedAsFull(t *testing.T) {
	for _, arm := range []struct {
		name    string
		objects func(t *testing.T) objstore.Backend
		// remedy is the room the store names; said, its own words, which git
		// must not print.
		remedy, said string
	}{
		{"the nats twin", func(*testing.T) objstore.Backend { return fullBucket{memobj.New()} },
			caseRemedy, "OBJ_crewlet_files holds as many bytes"},
		{"s3fake", func(t *testing.T) objstore.Backend {
			srv := s3fake.Start(t, "files")
			b := s3Over(t, srv)
			srv.Fill(http.StatusInsufficientStorage, "XMinioStorageFull")
			return b
		}, s3obj.FullRemedy, "XMinioStorageFull"},
	} {
		t.Run(arm.name, func(t *testing.T) {
			l, e := &logs{}, &recording{}
			c := newCase(t, gitlettest.SoloOptions{Objects: arm.objects(t), Logger: l.logger(),
				Shape: gitlettest.Shape{WrapEstate: e.wrap}}, gitlettest.Settings())
			p := gitlettest.NewPerson(t, c.Fleet, "ceo")
			work := p.Init()
			p.Commit(work, map[string]string{"README.md": "one\n"}, "one")

			res := p.PushOnce(c.Ctx, work, c.URL(0), "main")
			reason, rejected := res.Rejected("refs/heads/main")
			switch {
			case !rejected || !strings.Contains(reason, "(store_full: the object store has no room for the "):
				t.Errorf("a push the store has no room for printed %q, want (store_full: …): %s", reason, res)
			case !strings.Contains(reason, arm.remedy):
				t.Errorf("a push the store has no room for printed %q, which does not name the store's room %q",
					reason, arm.remedy)
			case strings.Contains(reason, "push again"):
				t.Errorf("a push the store has no room for printed %q, which sends the person to push again "+
					"into a store that refuses it the same", reason)
			case strings.Contains(reason, arm.said):
				t.Errorf("a push the store has no room for printed %q, the store's own words", reason)
			}
			if names := objects(t, c); len(names) > 0 {
				t.Errorf("a push the store had no room for stored %v", names)
			}
			if n := len(e.seen("propose")); n > 0 {
				t.Errorf("a push the store had no room for was proposed %d times", n)
			}
			if rows := pushRows(t, c); len(rows) > 0 {
				t.Errorf("a push the store had no room for left push rows %v", rows)
			}
			if audited := c.Fleet.Audited(); len(audited) != 1 || audited[0].Outcome != types.AuditRefused ||
				audited[0].Refusal != string(gitlet.RefusalStoreFull) {
				t.Errorf("a push the store had no room for was recorded as %+v, want one refused/store_full",
					audited)
			}
			if n := l.count("code_push_store_full", `"level":"WARN"`, arm.said); n != 1 {
				t.Errorf("code_push_store_full was logged %d times with the store's answer, want once: %q", n,
					l.lines("code_push_store_full"))
			}
		})
	}
}

// objects is every name RepoName's fleet's object store lists.
func objects(t *testing.T, c *gitlettest.Case) []string {
	t.Helper()
	var names []string
	if err := c.Fleet.Objects().List(c.Ctx, func(i objstore.Info) error {
		names = append(names, i.Name)
		return nil
	}); err != nil {
		t.Fatalf("list the object store: %v", err)
	}
	return names
}

// ADR-0027: a push the committer refuses has uploaded its pack, which no row
// names, and the collector — the one deleter — removes it; a push refused at
// the receiver uploaded nothing.
func TestARefusedPushLeavesNoObjectARowNames(t *testing.T) {
	c := newCase(t, gitlettest.SoloOptions{}, gitlettest.Settings())
	a, b := gitlettest.NewPerson(t, c.Fleet, "ceo"), gitlettest.NewPerson(t, c.Fleet, "dev")
	workA := a.Init()
	a.Commit(workA, map[string]string{"README.md": "base\n"}, "base")
	c.MustPush(a, workA, "main")
	workB := b.Clone(c.URL(0))
	a.Commit(workA, map[string]string{"a.txt": "a\n"}, "from a")
	b.Commit(workB, map[string]string{"b.txt": "b\n"}, "from b")
	held, reached := make(chan struct{}), make(chan struct{})
	c.Fleet.Faults().Arm(gitletfault.HostAfterSync, gitletfault.Action{Once: true, Block: held, Reached: reached})
	stale := make(chan gitlettest.Pushed, 1)
	go func() { stale <- a.PushOnce(c.Ctx, workA, c.URL(0), "main") }()
	reachedFirst(t, reached, stale)
	c.MustPush(b, workB, "main")
	close(held)
	if reason, _ := (<-stale).Rejected("refs/heads/main"); !strings.Contains(reason, "(stale: ") {
		t.Fatalf("the held push printed %q, want stale", reason)
	}
	named := map[string]bool{}
	for _, pack := range c.Rows().Packs {
		named[pack.Object.Name()] = true
	}
	var orphans []string
	for _, name := range objects(t, c) {
		if !named[name] {
			orphans = append(orphans, name)
		}
	}
	if len(orphans) != 1 {
		t.Fatalf("the stale push left %d objects no row names (%v), want its one upload", len(orphans), orphans)
	}
	report := c.Fleet.Collect(t)
	for _, name := range objects(t, c) {
		if !named[name] {
			t.Errorf("the collector left %s, which no row names (%+v)", name, report)
		}
	}

	stored := len(objects(t, c))
	if res := b.PushOnce(c.Ctx, workB, c.URL(0), ":refs/heads/main"); res.OK("refs/heads/main") {
		t.Fatalf("a deletion of protected main: %s", res)
	}
	if got := len(objects(t, c)); got != stored {
		t.Errorf("a push refused at the receiver stored %d objects", got-stored)
	}
}

// archivedAfterTheAdvertisement answers every resolve after the first as
// archived: a repository archived between a push's advertisement and its
// POST, which the receiver refuses before receive-pack runs.
func archivedAfterTheAdvertisement(e *recording) {
	e.resolve = func(ctx context.Context, inner host.Estate, q gitlet.ResolveQuery) (gitlet.RepoRef, error) {
		ref, err := inner.Resolve(ctx, q)
		if err == nil && len(e.seen("resolve")) > 1 {
			ref.Status = gitlet.RepoStatusArchived
		}
		return ref, err
	}
}

// D3: a push refused before receive-pack runs is answered only once its body
// has been read to its end — a report written while git is still uploading is
// lost, and git prints `RPC failed` instead of the reason.
func TestAnEarlyRefusalReadsTheWholeBody(t *testing.T) {
	e := &recording{}
	archivedAfterTheAdvertisement(e)
	c := newCase(t, gitlettest.SoloOptions{Shape: gitlettest.Shape{WrapEstate: e.wrap}}, gitlettest.Settings())
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	p.Commit(work, map[string]string{"big.bin": randomText(5 << 20)}, "big")
	res := p.PushOnce(c.Ctx, work, c.URL(0), "main")
	reason, _ := res.Rejected("refs/heads/main")
	if !strings.Contains(reason, "[remote rejected]") || !strings.Contains(reason, "repo_archived") ||
		!strings.Contains(reason, "archived") || strings.Contains(res.Stderr, "RPC failed") {
		t.Errorf("a 5 MiB push into an archived repository printed %q: %s", reason, res)
	}
}

// randomText is n incompressible bytes.
func randomText(n int) string {
	raw := make([]byte, n)
	_, _ = rand.Read(raw)
	return string(raw)
}

// ONLY A LONE FLUSH IS GIT'S PROBE before a push past its post buffer:
// answered 200, empty, running and recording nothing. A section holding ANY
// line is a push, whatever the receiver makes of it: one it cannot parse goes
// to receive-pack, which refuses it in its own words, and the push is recorded.
func TestOnlyALoneFlushIsTheProbe(t *testing.T) {
	path, calls := gittest.Recording(t)
	c := newCase(t, gitlettest.SoloOptions{GitPath: path}, gitlettest.Settings())
	resp, body := post(t, c, 0, "ceo", "git-receive-pack", "", "0000")
	if resp.StatusCode != http.StatusOK || body != "" ||
		resp.Header.Get("Content-Type") != "application/x-git-receive-pack-result" {
		t.Errorf("the probe answered %d %q %q", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	if n := receivePacks(calls); n != 0 {
		t.Errorf("the probe ran receive-pack %d times", n)
	}
	if audited := c.Fleet.Audited(); len(audited) != 0 {
		t.Errorf("the probe was recorded: %+v", audited)
	}

	resp, body = post(t, c, 0, "ceo", "git-receive-pack", "", pkt("not a command\n")+"0000")
	if resp.StatusCode == http.StatusOK && body == "" {
		t.Errorf("a section holding a line no command parses from was answered as the probe")
	}
	if !strings.Contains(body, "protocol error") {
		t.Errorf("a line no command parses from answered %d %q, want receive-pack's own words",
			resp.StatusCode, body)
	}
	if n := receivePacks(calls); n != 1 {
		t.Errorf("a line no command parses from ran receive-pack %d times, want once", n)
	}
	if audited := c.Fleet.Audited(); len(audited) != 1 || audited[0].Transport != types.TransportGit ||
		audited[0].ActorName != "ceo" {
		t.Errorf("a push of a line no command parses from was recorded as %+v, want once, as ceo's", audited)
	}
}

// A REF PAST THE LONGEST A PUSH MAY NAME is a command all the same (git
// accepts one, and a pkt-line carries up to 64 KiB): refused bad_ref and
// recorded, alone and beside a ref that lands, never answered as git's probe.
func TestARefPastTheLongestIsRefusedAsNotARef(t *testing.T) {
	c := newCase(t, gitlettest.SoloOptions{}, gitlettest.Settings())
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	head := p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	long := "refs/heads/" + strings.Repeat("a", 100) + "/" + strings.Repeat("b", 100) + "/" +
		strings.Repeat("c", 100)
	if len(long) <= gitlet.MaxRefNameBytes {
		t.Fatalf("the ref is %d bytes, not past the longest (%d)", len(long), gitlet.MaxRefNameBytes)
	}
	notARef := "(bad_ref: " + gitlet.RefusalBadRef.Sentence() + ")"

	alone := p.PushOnce(c.Ctx, work, c.URL(0), "HEAD:"+long)
	if reason, rejected := alone.Rejected(long); !rejected || !strings.Contains(reason, "[remote rejected]") ||
		!strings.Contains(reason, notARef) {
		t.Errorf("a ref of %d bytes pushed alone printed %q, want it refused %s: %s", len(long), reason,
			notARef, alone)
	}
	audited := c.Fleet.Audited()
	if len(audited) != 1 || audited[0].Outcome != types.AuditRefused ||
		audited[0].Refusal != string(gitlet.RefusalBadRef) || audited[0].Transport != types.TransportGit {
		t.Errorf("a ref of %d bytes pushed alone was recorded as %+v, want one refused/bad_ref", len(long),
			audited)
	}

	beside := p.PushOnce(c.Ctx, work, c.URL(0), "main", "HEAD:"+long)
	if !beside.OK("refs/heads/main") {
		t.Errorf("main, pushed beside a ref of %d bytes: %s", len(long), beside)
	}
	if reason, rejected := beside.Rejected(long); !rejected || !strings.Contains(reason, notARef) {
		t.Errorf("a ref of %d bytes pushed beside main printed %q, want it refused %s", len(long), reason,
			notARef)
	}
	if rows := c.Rows(); rows.Refs["refs/heads/main"] != head || rows.Refs[long] != "" {
		t.Errorf("main is at %q and the long ref at %q, want %s and nothing", rows.Refs["refs/heads/main"],
			rows.Refs[long], head)
	}
}

// A REF PAST THE LONGEST RIDES ITS RECORD BOUNDED, as gitlet.RecordedRef. A
// bad_ref ref may run to 64 KiB and JSON spells `&` in six bytes, so four
// carried whole would take the entry past its record's budget and refuse main
// with them; and a non-UTF-8 ref reads back from JSON as another ref, giving
// git statuses for refs it never sent. Bounded, main lands, git is told each
// refused ref by the name it sent, and the row holds each in its bounded form.
func TestALongRefRidesItsRecordBounded(t *testing.T) {
	l := &logs{}
	c := newCase(t, gitlettest.SoloOptions{Logger: l.logger()}, gitlettest.Settings())
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	head := p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	refspecs := []string{"main"}
	var long []string
	for i := range 4 {
		ref := fmt.Sprintf("refs/heads/%d/%s", i, strings.Repeat("&", 60_000))
		long = append(long, ref)
		refspecs = append(refspecs, "HEAD:"+ref)
	}
	for _, ref := range []string{"refs/heads/\xff", "refs/heads/\xfe"} {
		long = append(long, ref)
		refspecs = append(refspecs, "HEAD:"+ref)
	}
	notARef := "(bad_ref: " + gitlet.RefusalBadRef.Sentence() + ")"

	res := p.PushOnce(c.Ctx, work, c.URL(0), refspecs...)
	if !res.OK("refs/heads/main") {
		t.Errorf("main, pushed beside four refs of 60 KiB of '&', was not taken: %s",
			strings.ReplaceAll(res.String(), strings.Repeat("&", 60_000), "<60 000 &>"))
	}
	for _, ref := range long {
		if reason, rejected := res.Rejected(ref); !rejected || !strings.Contains(reason, notARef) {
			t.Errorf("a ref of %d bytes printed %q, want it refused %s", len(ref), reason, notARef)
		}
	}
	if got := c.Rows().Refs["refs/heads/main"]; got != head {
		t.Errorf("main is at %q, want %s", got, head)
	}
	if lines := l.at("ERROR"); len(lines) > 0 {
		t.Errorf("a push of refs the engine refuses logged at ERROR: %q", lines)
	}
	rows := pushRows(t, c)
	if len(rows) != 1 {
		t.Fatalf("%d push rows, want the one push", len(rows))
	}
	recorded := map[string]gitlet.Command{}
	for _, cmd := range rows[0].Commands {
		recorded[cmd.Ref] = cmd
	}
	for _, ref := range long {
		cmd, ok := recorded[gitlet.RecordedRef(ref)]
		if !ok || cmd.Result != gitlet.ResultNG || cmd.Reason != gitlet.RefusalBadRef {
			t.Errorf("the push row holds %+v for a ref of %d bytes, want it as %q, refused bad_ref", cmd,
				len(ref), gitlet.RecordedRef(ref))
		}
		if len(cmd.Ref) > gitlet.MaxRefNameBytes {
			t.Errorf("the push row holds a ref of %d bytes, past the longest (%d)", len(cmd.Ref),
				gitlet.MaxRefNameBytes)
		}
	}
}

// A PUSH TOO WIDE FOR ITS RECORD IS REFUSED BEFORE ITS WORK: 700 refs of the
// longest, each spelled six times over in JSON (`&`), beside main make ~1.1 MiB
// of entry, past one push's room. The receiver measures the commands as it
// reads them, with all the work could add at its largest, and refuses in the
// client's words before receive-pack: no ERROR, nothing stored. Left to the
// committer, it would be the engine refusing its own proposal after all the
// push's work.
func TestAPushTooWideForItsRecordStoresNothing(t *testing.T) {
	l := &logs{}
	path, calls := gittest.Recording(t)
	c := newCase(t, gitlettest.SoloOptions{GitPath: path, Logger: l.logger()}, gitlettest.Settings())
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	head := p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	var create strings.Builder
	var wide []string
	for i := range 700 {
		ref := fmt.Sprintf("refs/heads/%s%04d", strings.Repeat("&", gitlet.MaxRefNameBytes-len("refs/heads/")-4), i)
		wide = append(wide, ref)
		fmt.Fprintf(&create, "create %s %s\n", ref, head)
	}
	if _, stderr, err := p.Git().Try(t, work, strings.NewReader(create.String()), "update-ref", "--stdin"); err != nil {
		t.Fatalf("create the refs: %v: %s", err, stderr)
	}

	res := p.PushOnce(c.Ctx, work, c.URL(0), "refs/heads/*:refs/heads/*")
	for _, ref := range append([]string{"refs/heads/main"}, wide[0], wide[len(wide)-1]) {
		reason, rejected := res.Rejected(ref)
		if !rejected || !strings.Contains(reason, "(this push's ref updates take up to ") ||
			!strings.Contains(reason, "push them in parts") {
			t.Errorf("%.40s… of a push too wide for its record printed %q, want it refused for its width",
				ref, reason)
		}
	}
	if n := pushReceives(calls); n != 0 {
		t.Errorf("a push too wide for its record ran receive-pack %d times", n)
	}
	if names := objects(t, c); len(names) > 0 {
		t.Errorf("a push too wide for its record stored %v", names)
	}
	if lines := l.at("ERROR"); len(lines) > 0 {
		t.Errorf("a push too wide for its record logged at ERROR: %q", lines)
	}
	if audited := c.Fleet.Audited(); len(audited) != 1 || audited[0].Outcome != types.AuditRefused ||
		audited[0].Refusal != string(host.RefusalCommands) {
		t.Errorf("a push too wide for its record was recorded as %+v, want one refused/commands", audited)
	}
	if got := c.Rows().Refs["refs/heads/main"]; got != "" {
		t.Errorf("main is at %s after its push was refused whole", got)
	}
}

// A HAND-BUILT PUSH IS JUDGED AS RECEIVE-PACK READS IT. A command with ids in
// capitals, or its capabilities on a later line, is one git acts on, so every
// check before receive-pack holds it (one ref named in both cases is a ref
// named twice). A push certificate, never advertised but acted on by
// receive-pack, is refused before anything runs. A command list that cannot
// be read is recorded like every other push.
func TestAHandBuiltPushIsJudgedAsReceivePackReadsIt(t *testing.T) {
	l := &logs{}
	path, calls := gittest.Recording(t)
	settings := gitlettest.Settings()
	settings.Protections = append([]gitlet.Protection{{PushRule: gitlet.PushRule{Pattern: "refs/heads/frozen",
		DirectPush: gitlet.DirectNone}}}, settings.Protections...)
	c := newCase(t, gitlettest.SoloOptions{GitPath: path, Logger: l.logger()}, settings)
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	head := p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	c.MustPush(p, work, "main")
	upper := strings.ToUpper(head)
	create := func(id, ref string) string { return gitrefZero + " " + id + " " + ref }
	pack := emptyPack(t, p.Git(), work)
	var wide strings.Builder
	for i := range 700 {
		caps := "\n"
		if i == 0 {
			caps = "\x00report-status\n"
		}
		wide.WriteString(pkt(create(upper, fmt.Sprintf("refs/heads/%s%04d",
			strings.Repeat("&", gitlet.MaxRefNameBytes-len("refs/heads/")-4), i)) + caps))
	}
	certificate := pkt("push-cert\x00report-status\n") + pkt("certificate version 0.1\n") +
		pkt("pusher ceo <ceo@example.com> 0 +0000\n") + pkt("pushee crewlet\n") + pkt("nonce n\n") + pkt("\n") +
		pkt(create(head, "refs/heads/signed")+"\n") + pkt("push-cert-end\n") + "0000"

	for _, tc := range []struct {
		name    string
		body    string
		status  int
		banded  bool   // the answer is side-band framed
		answer  string // in the answer (its band 1, when banded)
		absent  string // never in the answer
		outcome types.AuditOutcome
		refusal host.AuditRefusal
		lands   string // the ref the push lands, after receive-pack has run
		attempt bool   // refused by a rule, so received and recorded moving nothing
	}{
		{name: "ids in capitals, too wide for the record", body: wide.String() + "0000" + pack,
			status: http.StatusOK, answer: "0000 this push's ref updates take up to ", outcome: types.AuditRefused,
			refusal: host.RefusalCommands},
		{name: "one ref named in both cases", body: pkt(create(head, "refs/heads/twice")+"\x00report-status\n") +
			pkt(create(upper, "refs/heads/twice")+"\n") + "0000" + pack, status: http.StatusOK,
			answer: `"refs/heads/twice" is named twice`, outcome: types.AuditRefused, refusal: host.RefusalCommands},
		{name: "ids in capitals, protected", body: pkt(create(upper, "refs/heads/frozen")+"\x00report-status\n") +
			"0000" + pack, status: http.StatusOK, answer: "ng refs/heads/frozen protected_direct",
			outcome: types.AuditRefused, refusal: host.AuditRefusal(gitlet.RefusalProtectedDirect), attempt: true},
		{name: "the capabilities on a later line", body: pkt(create(head, "refs/notes/a")+"\n") +
			pkt(create(head, "refs/notes/b")+"\x00report-status side-band-64k\n") + "0000" + pack,
			status: http.StatusOK, banded: true, answer: "ng refs/notes/b reserved_ref",
			outcome: types.AuditRefused, refusal: host.AuditRefusal(gitlet.RefusalReservedRef), attempt: true},
		// A CLIENT THAT ASKS FOR NO REPORT GETS NONE, as from receive-pack.
		{name: "a refusal to a client that asked for no report", body: pkt(create(head, "refs/notes/c")+
			"\x00side-band-64k\n") + "0000" + pack, status: http.StatusOK, banded: true, absent: "unpack",
			outcome: types.AuditRefused, refusal: host.AuditRefusal(gitlet.RefusalReservedRef), attempt: true},
		{name: "a push certificate", body: certificate + pack, status: http.StatusBadRequest,
			answer: "this push carries a push certificate (a signed push)", outcome: types.AuditRefused,
			refusal: host.RefusalCommands},
		{name: "a command list that is not pkt-lines", body: "zzzz", status: http.StatusBadRequest,
			answer: "the push's command list could not be read", outcome: types.AuditRefused,
			refusal: host.RefusalCommands},
		{name: "a command list cut short", body: pkt(create(head, "refs/heads/cut") + "\x00report-status\n")[:40],
			status: http.StatusBadRequest, answer: "the push's command list could not be read",
			outcome: types.AuditFailed},
		{name: "ids in capitals land", body: pkt(create(upper, "refs/heads/upper")+"\x00report-status\n") + "0000" +
			pack, status: http.StatusOK, answer: "ok refs/heads/upper", outcome: types.AuditApplied,
			lands: "refs/heads/upper"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, ran, stored, logged := len(c.Fleet.Audited()), pushReceives(calls), len(objects(t, c)),
				len(l.at("ERROR"))
			resp, answer := post(t, c, 0, "ceo", "git-receive-pack", "", tc.body)
			if resp.StatusCode != tc.status {
				t.Fatalf("answered %d %q, want %d", resp.StatusCode, answer, tc.status)
			}
			if tc.banded {
				data, _, err := demux(answer)
				if err != nil {
					t.Fatalf("the answer to a push asking for side-band on its second line is not side-band: "+
						"%v: %q", err, answer)
				}
				answer = data
			}
			if !strings.Contains(answer, tc.answer) {
				t.Errorf("answered %.300q, want it to say %q", answer, tc.answer)
			}
			if tc.absent != "" && strings.Contains(answer, tc.absent) {
				t.Errorf("answered %.300q, which says %q", answer, tc.absent)
			}
			if runs := pushReceives(calls) - ran; runs != 0 && tc.lands == "" && !tc.attempt {
				t.Errorf("ran receive-pack %d times for a push refused before it", runs)
			}
			if got := len(objects(t, c)); got != stored {
				t.Errorf("stored %d objects", got-stored)
			}
			if lines := l.at("ERROR")[logged:]; len(lines) > 0 {
				t.Errorf("logged at ERROR: %q", lines)
			}
			if audited := c.Fleet.Audited()[before:]; len(audited) != 1 || audited[0].Outcome != tc.outcome ||
				audited[0].Refusal != string(tc.refusal) {
				t.Errorf("recorded as %+v, want one %s/%s", audited, tc.outcome, tc.refusal)
			}
			for ref, at := range c.Rows().Refs {
				if ref != "refs/heads/main" && (ref != tc.lands || at != head) {
					t.Errorf("%.40s… is at %s after the push", ref, at)
				}
			}
		})
	}
}

// A PROPOSAL ITS RECEIVER REFUSES IS NEVER SENT, AND ITS UPLOAD IS ENDED: once
// the introduced commits are listed, while the bundle still uploads, the
// receiver holds its proposal to every rule its committer will, so a
// receiver's bug is answered as the committer would, nobody asked and nothing
// stored. The check stands in for that bug, since no push the commands' bound
// admits reaches it. It refuses only once the upload is held at its fault
// point, so the refusal ends an upload in flight; still waiting after ten
// seconds fails the case.
//
// Mutation: ask the check before the upload starts (introduceAndStore): the
// upload never reaches its hold while the check waits, red.
func TestAProposalItsReceiverRefusesIsNeverSent(t *testing.T) {
	l, e := &logs{}, &recording{}
	c := newCase(t, gitlettest.SoloOptions{Logger: l.logger(), Shape: gitlettest.Shape{WrapEstate: e.wrap}},
		gitlettest.Settings())
	held, reached := make(chan struct{}), make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(held) }) })
	c.Fleet.Faults().Arm(gitletfault.HostUpload, gitletfault.Action{Once: true, Block: held, Reached: reached})
	checked := make(chan struct{})
	host.SetProposalCheck(c.Fleet.Nodes()[0].Host(), func(gitlet.Proposal) error {
		select {
		case <-reached:
		case <-time.After(10 * time.Second): //fixedwait:liveness
			t.Error("the proposal's check waited ten seconds and its push's upload never reached its hold: " +
				"the refusal had no upload in flight to end")
		}
		close(checked)
		return fmt.Errorf("%w: a receiver's bug", gitlet.ErrInvalidProposal)
	})
	go func() { // a check never asked must not hold the push for ever
		select {
		case <-checked:
		case <-time.After(10 * time.Second): //fixedwait:liveness
			release.Do(func() { close(held) })
		}
	}()
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	p.Commit(work, map[string]string{"README.md": "one\n"}, "one")

	res := p.PushOnce(c.Ctx, work, c.URL(0), "main")
	if reason, _ := res.Rejected("refs/heads/main"); !strings.Contains(reason,
		"(unavailable: the engine refused its own proposal: ") || !strings.Contains(reason, "a receiver's bug") {
		t.Errorf("a push whose proposal its receiver refused printed %q: %s", reason, res)
	}
	if n := len(e.seen("propose")); n != 0 {
		t.Errorf("a proposal its receiver refused was sent %d times", n)
	}
	if names := objects(t, c); len(names) > 0 {
		t.Errorf("a push whose proposal its receiver refused stored %v", names)
	}
	if n := l.count("code_push_invalid", `"level":"ERROR"`); n != 1 {
		t.Errorf("code_push_invalid logged %d times at ERROR, want once: it is the receiver's bug", n)
	}
	if audited := c.Fleet.Audited(); len(audited) != 1 || audited[0].Outcome != types.AuditFailed {
		t.Errorf("the push was recorded as %+v, want one failed", audited)
	}
}

// THE CAPABILITIES ARE THE FIRST COMMAND LINE'S, WHATEVER ITS REF: a push whose
// first ref is past the longest still asked for side-band and --atomic, so it
// is refused whole before receive-pack, framed in its band. A refusal line
// naming the longest ref a pkt-line holds still fits one: the ref whole, the
// sentence cut to the room left.
func TestTheFirstCommandsCapabilitiesAreReadWhateverItsRef(t *testing.T) {
	path, calls := gittest.Recording(t)
	c := newCase(t, gitlettest.SoloOptions{GitPath: path}, gitlettest.Settings())
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	head := p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	c.MustPush(p, work, "main")

	// The longest ref the first command line's pkt-line holds beside both
	// ids and these capabilities.
	const caps = "\x00report-status side-band-64k atomic\n"
	ids := gitrefZero + " " + head + " "
	long := "refs/heads/" + strings.Repeat("l", largePacketDataMax-len(ids)-len(caps)-len("refs/heads/"))
	body := pkt(ids+long+caps) + pkt(gitrefZero+" "+head+" refs/heads/other\n") + "0000"
	before, ran := len(c.Fleet.Audited()), receivePacks(calls)
	resp, answer := post(t, c, 0, "ceo", "git-receive-pack", "", body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("a push whose first ref is %d bytes answered %d %q", len(long), resp.StatusCode, answer)
	}
	report, progress, err := demux(answer)
	if err != nil {
		t.Fatalf("the report of a push that asked for side-band is not side-band: %v", err)
	}
	if !strings.Contains(progress, "crewlet: refused before anything was stored") {
		t.Errorf("band 2 carried %q", progress)
	}
	lines, err := pktLines(report)
	if err != nil {
		t.Fatalf("the report is not pkt-lines git reads: %v", err)
	}
	if len(lines) != 3 || lines[0] != "unpack ok\n" ||
		!strings.HasPrefix(lines[1], "ng "+long+" bad_ref: ") ||
		!strings.HasPrefix(lines[2], "ng refs/heads/other atomic: ") {
		short := make([]string, len(lines))
		for i, l := range lines {
			short[i] = strings.Replace(l, long, "<the long ref>", 1)
		}
		t.Errorf("the report read %q, want unpack ok, the long ref refused bad_ref and other refused atomic",
			short)
	}
	if n := receivePacks(calls) - ran; n != 0 {
		t.Errorf("an --atomic push one ref of which the receiver refused ran receive-pack %d times", n)
	}
	if audited := c.Fleet.Audited()[before:]; len(audited) != 1 || audited[0].Outcome != types.AuditRefused ||
		audited[0].Refusal != string(gitlet.RefusalBadRef) {
		t.Errorf("the push was recorded as %+v, want one refused/bad_ref", audited)
	}
	if got := c.Rows().Refs["refs/heads/other"]; got != "" {
		t.Errorf("other is at %s after an --atomic push refused whole", got)
	}
}

// A refusal the receiver synthesises is what git prints, per ref; and a push
// option of a namespace Gitlet does not read — a forge's — is read by
// nobody: the push lands, told nothing of a change it never asked for.
func TestASynthesizedReportIsWhatGitPrints(t *testing.T) {
	c := newCase(t, gitlettest.SoloOptions{}, gitlettest.Settings())
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	head := p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	var refs strings.Builder
	for i := range gitlet.MaxCommandsPerPush + 1 {
		fmt.Fprintf(&refs, "create refs/heads/b%04d %s\n", i, head)
	}
	if _, stderr, err := p.Git().Try(t, work, strings.NewReader(refs.String()), "update-ref", "--stdin"); err != nil {
		t.Fatalf("make the branches: %v\n%s", err, stderr)
	}
	res := p.PushOnce(c.Ctx, work, c.URL(0), "refs/heads/b*:refs/heads/b*")
	if reason, _ := res.Rejected("refs/heads/b0000"); !strings.Contains(reason, "[remote rejected]") ||
		!strings.Contains(reason, fmt.Sprintf("this push names more than %d refs", gitlet.MaxCommandsPerPush)) {
		t.Errorf("a push of %d refs printed %q for the first", gitlet.MaxCommandsPerPush+1, reason)
	}
	for ref := range res.Refs {
		if res.OK(ref) {
			t.Errorf("a push past the command limit printed %s ok", ref)
		}
	}
	options := p.PushOnceArgs(c.Ctx, work, []string{"-o", "ci.skip"}, c.URL(0), "main")
	if options.Err != nil || !options.OK("refs/heads/main") || strings.Contains(options.Stderr, "crewlet: change") {
		t.Errorf("a push with a forge's option: %s", options)
	}
}

// A push waiting on its record keeps the connection alive with a line on the
// client's stderr naming the step it waits on.
//
// The case paces the keepalive with ticks (host.SetKeepaliveTicks) while the
// push waits at its proposal: a session takes a tick only after writing the
// line before it, so three taken means two lines written, however a loaded
// runner schedules it.
//
// Mutation: stop the keepalive before the proposal: no tick taken, no line
// printed, red.
func TestAKeepaliveFlowsWhileAPushWaits(t *testing.T) {
	ticks := make(chan time.Time)
	e := &recording{propose: func(ctx context.Context, inner host.Estate, p gitlet.Proposal) (gitlet.ProposeResult, error) {
		for range 3 {
			select {
			case ticks <- time.Time{}:
			case <-time.After(10 * time.Second): //fixedwait:liveness
				t.Error("the session took no keepalive tick in 10 s while its push waited at its proposal")
				return inner.Propose(ctx, p)
			}
		}
		return inner.Propose(ctx, p)
	}}
	c := newCase(t, gitlettest.SoloOptions{Shape: gitlettest.Shape{Timing: fast, WrapEstate: e.wrap}},
		gitlettest.Settings())
	host.SetKeepaliveTicks(c.Fleet.Nodes()[0].Host(), ticks)
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	res := p.PushOnce(c.Ctx, work, c.URL(0), "main")
	if !res.OK("refs/heads/main") {
		t.Fatalf("a push held at its proposal for three keepalive ticks: %s", res)
	}
	if n := strings.Count(res.Stderr, "remote: crewlet: committing the push ("); n < 2 {
		t.Errorf("a push held at its proposal for three keepalive ticks printed %d keepalives: %s", n, res)
	}
}

// An atomic push is never answered in part: a ref the receiver refuses
// refuses every other and nothing is uploaded; refused by a rule, it is
// proposed once, as an attempt that stores nothing.
func TestAnAtomicPushIsNeverAnsweredMixed(t *testing.T) {
	settings := gitlettest.Settings()
	settings.Protections = append(settings.Protections,
		gitlet.Protection{PushRule: gitlet.PushRule{Pattern: "refs/heads/release/*", DirectPush: gitlet.DirectNone}})
	e := &recording{}
	c := newCase(t, gitlettest.SoloOptions{Shape: gitlettest.Shape{WrapEstate: e.wrap}}, settings)
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	c.MustPush(p, work, "main")
	stored, proposed := len(objects(t, c)), len(e.seen("propose"))
	p.Commit(work, map[string]string{"README.md": "two\n"}, "two")
	res := p.PushOnceArgs(c.Ctx, work, []string{"--atomic"}, c.URL(0), "main", "HEAD:refs/heads/release/1")
	for ref, code := range map[string]string{"refs/heads/release/1": "protected_direct", "refs/heads/main": "atomic"} {
		if reason, _ := res.Rejected(ref); !strings.Contains(reason, "("+code+": ") {
			t.Errorf("%s printed %q, want (%s: …): %s", ref, reason, code, res)
		}
	}
	if got := len(objects(t, c)); got != stored {
		t.Errorf("a refused atomic push stored %d objects", got-stored)
	}
	if got := len(e.seen("propose")); got != proposed+1 {
		t.Errorf("a refused atomic push was proposed %d times, want once, as an attempt", got-proposed)
	}

	// AND ONE THE SESSION REFUSES IN PART: a forced update of protected main is
	// known only in the hook, once its objects are, and takes the new branch
	// beside it down too.
	p.Git().Run(t, work, "reset", "--quiet", "--hard", "HEAD~1")
	p.Git().Run(t, work, "commit", "--quiet", "--amend", "-m", "one, rewritten")
	res = p.PushOnceArgs(c.Ctx, work, []string{"--atomic", "--force"}, c.URL(0), "main", "HEAD:refs/heads/topic")
	for ref, code := range map[string]string{"refs/heads/main": "protected_force", "refs/heads/topic": "atomic"} {
		if reason, _ := res.Rejected(ref); !strings.Contains(reason, "("+code+": ") {
			t.Errorf("%s printed %q, want (%s: …): %s", ref, reason, code, res)
		}
	}
	if got := len(objects(t, c)); got != stored {
		t.Errorf("an atomic push the session refused in part stored %d objects", got-stored)
	}
	if got := len(e.seen("propose")); got != proposed+2 {
		t.Errorf("an atomic push the session refused in part was proposed %d times, want once, as an attempt",
			got-proposed-1)
	}
}

// O5: the force check runs over a push's branch updates in parallel, as wide as
// the read lane's free slots, and still names exactly the updates that are
// forced — every other update of the push lands.
func TestEveryForcedUpdateOfAWidePushIsFound(t *testing.T) {
	settings := gitlettest.Settings()
	settings.Protections = []gitlet.Protection{{PushRule: gitlet.PushRule{Pattern: "refs/heads/**",
		DirectPush: gitlet.DirectPersons}}}
	c := newCase(t, gitlettest.SoloOptions{MaxProcesses: 4}, settings)
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	base := p.Commit(work, map[string]string{"README.md": "base\n"}, "base")
	const branches = 24
	var specs []string
	for i := range branches {
		name := fmt.Sprintf("b%02d", i)
		p.Git().Run(t, work, "checkout", "--quiet", "-B", name, base)
		p.Commit(work, map[string]string{"f.txt": name + "\n"}, name)
		specs = append(specs, name)
	}
	c.MustPush(p, work, specs...)
	forced := map[string]bool{}
	for i, name := range specs {
		p.Git().Run(t, work, "checkout", "--quiet", name)
		if i%3 == 0 {
			// REWRITTEN: no longer a descendant of what the remote holds.
			p.Git().Run(t, work, "commit", "--quiet", "--amend", "-m", name+", rewritten")
			forced["refs/heads/"+name] = true
		} else {
			p.Commit(work, map[string]string{"g.txt": name + "\n"}, name+" again")
		}
	}
	res := p.PushOnceArgs(c.Ctx, work, []string{"--force"}, c.URL(0), specs...)
	for _, name := range specs {
		ref := "refs/heads/" + name
		reason, rejected := res.Rejected(ref)
		switch {
		case forced[ref] && (!rejected || !strings.Contains(reason, "(protected_force: ")):
			t.Errorf("forced %s printed %q, want (protected_force: …)", ref, reason)
		case !forced[ref] && !res.OK(ref):
			t.Errorf("fast-forward %s printed %q, want it through", ref, reason)
		}
	}
}

// O11: a receive-pack's loan of read cores is repaid once its index-pack is
// done (its hook reaches the relay), never held through the push's upload:
// with the push held in its object-store put, the lane lends nothing and the
// gauge says so.
//
// The lane is polled until whole, not read once: the push lists its introduced
// commits beside its upload (introduceAndStore), holding a read slot (a run,
// not a loan) that may end after the upload reaches its put. A loan outliving
// its index-pack would last as long as the upload, so the lane never comes
// whole and the case fails at the deadline.
func TestALoanIsRepaidBeforeThePushsUpload(t *testing.T) {
	c := newCase(t, gitlettest.SoloOptions{MaxProcesses: 4}, gitlettest.Settings())
	node := c.Fleet.Nodes()[0]
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	p.Commit(work, map[string]string{"big.bin": randomText(256 << 10)}, "big")
	held, reached := make(chan struct{}), make(chan struct{})
	c.Fleet.Faults().Arm(gitletfault.HostUpload, gitletfault.Action{Once: true, Block: held, Reached: reached})
	done := make(chan gitlettest.Pushed, 1)
	go func() { done <- p.PushOnce(c.Ctx, work, c.URL(0), "main") }()
	reachedFirst(t, reached, done)
	slots := node.Pool().Slots(gitproc.ClassRead)
	free := node.Pool().Free(gitproc.ClassRead)
	//fixedwait:measure a poll's own deadline: the lane is asserted whole after it
	for deadline := time.Now().Add(5 * time.Second); free != slots && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond) //fixedwait:liveness
		free = node.Pool().Free(gitproc.ClassRead)
	}
	lent := -1.0
	for _, s := range node.Metrics().Read() {
		if s.Name == metrics.CodeGitLentCores {
			lent = s.Value
		}
	}
	close(held)
	if res := <-done; !res.OK("refs/heads/main") {
		t.Fatalf("the push held at its upload: %s", res)
	}
	if free != slots {
		t.Errorf("with a push held in its upload the read lane had %d of %d slots free after five seconds: "+
			"a loan outlived its index-pack", free, slots)
	}
	if lent != 0 {
		t.Errorf("with a push held in its upload %s reads %v, want 0", metrics.CodeGitLentCores, lent)
	}
}

// A PUSH LANDS ONLY WHILE WHOEVER SENT IT IS LET IN, however long its pack was in coming:
// they are asked for once it is stored, just before it is proposed.
//
// Mutations: ask nothing; ask before the pack is stored; land where nobody can tell.
func TestAPushLandsOnlyWhileItsPusherIsLetIn(t *testing.T) {
	for _, tc := range []struct {
		name string
		why  error
		says string
	}{
		{"their seat has gone", nil, "not_permitted"},
		{"nobody can tell", errors.New("the org can't be read"), "the engine could not check this push"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := gitlettest.SoloNode(t, gitlettest.SoloOptions{})
			f.Declare(t, gitlet.Declared{Name: gitlettest.RepoName, Settings: gitlettest.Settings()})
			c := &gitlettest.Case{T: t, Fleet: f, Ctx: t.Context()}
			p := gitlettest.NewPerson(t, c.Fleet, "ceo")
			work := p.Init()
			p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
			held, reached := make(chan struct{}), make(chan struct{})
			f.Faults().Arm(gitletfault.HostAfterUpload, gitletfault.Action{Once: true, Block: held, Reached: reached})
			pushed := make(chan gitlettest.Pushed, 1)
			go func() { pushed <- p.PushOnce(c.Ctx, work, c.URL(0), "main") }()
			reachedFirst(t, reached, pushed)
			f.Credentials().Unseat("ceo", tc.why)
			close(held)
			if res := <-pushed; res.OK("refs/heads/main") || !strings.Contains(res.String(), tc.says) {
				t.Errorf("a push whose pusher isn't let in any more: %s; want %q", res, tc.says)
			}
			if at, moved := c.Rows().Refs["refs/heads/main"]; moved {
				t.Errorf("main is at %s: it was pushed by somebody who isn't let in any more", at)
			}
		})
	}
}

// A PUSH WHOSE CLIENT HANGS UP AFTER ITS PROPOSAL is recorded as its session
// concluded it — the committer runs a batch under its own lifetime, so the
// push may have landed — never as failed; and a client that hung up is no code
// log failing, so nothing says it is.
func TestAPushAbandonedAfterItsProposalIsRecordedAsItsSession(t *testing.T) {
	var (
		reached = make(chan struct{})
		once    sync.Once
	)
	e := &recording{propose: func(ctx context.Context, inner host.Estate, p gitlet.Proposal) (gitlet.ProposeResult, error) {
		res, err := inner.Propose(ctx, p)
		once.Do(func() { close(reached) })
		<-ctx.Done()
		if err == nil {
			err = context.Cause(ctx)
		}
		return res, err
	}}
	timing := fast
	timing.Keepalive = 30 * time.Second // no line on receive-pack's stderr: nothing starts the response
	var l logs
	c := newCase(t, gitlettest.SoloOptions{Shape: gitlettest.Shape{Timing: timing, WrapEstate: e.wrap},
		Logger: l.logger()}, gitlettest.Settings())
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	head := p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	ctx, cancel := context.WithCancel(c.Ctx)
	pushed := make(chan gitlettest.Pushed, 1)
	go func() { pushed <- p.PushOnce(ctx, work, c.URL(0), "main") }()
	reachedFirst(t, reached, pushed)
	cancel()
	<-pushed
	eventually(t, "the push's record", func() bool { return len(c.Fleet.Audited()) == 1 })
	if got := c.Fleet.Audited()[0].Outcome; got != types.AuditUnknown && got != types.AuditApplied {
		t.Errorf("a push whose client hung up after its proposal landed was recorded %q, want unknown or "+
			"applied", got)
	}
	if got := p.LsRemote(c.URL(0), 0)["refs/heads/main"]; got != head {
		t.Errorf("main is at %q after the abandoned push's batch, want %s", got, head)
	}
	if n := l.count("code_git_unavailable"); n != 0 {
		t.Errorf("a client that hung up was logged %d times as the code log failing", n)
	}
}

// A RECEIVE-PACK THAT FAILS BY ITSELF AFTER WRITING ITS REPORT ends the
// response as git ended it: the client reads the report — every ref it
// names — rather than a connection cut short, which git prints as `RPC
// failed`; the failure is logged as the push's.
func TestAReceivePackFailingAfterItsReportEndsTheResponse(t *testing.T) {
	// The stand-in runs the real receive-pack of a push — never its
	// advertisement's — and then fails, having written all it writes.
	fake := gittest.Wrap(t, `case " $* " in
*" --advertise-refs "*) ;;
" receive-pack "*) "$real_git" "$@"; exit 3 ;;
esac`)
	var l logs
	c := newCase(t, gitlettest.SoloOptions{GitPath: fake, Logger: l.logger()}, gitlettest.Settings())
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	head := p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	res := p.PushOnce(c.Ctx, work, c.URL(0), "main")
	if !res.OK("refs/heads/main") || strings.Contains(res.Stderr, "RPC failed") {
		t.Errorf("a push whose receive-pack failed after its report: %s", res)
	}
	if got := p.LsRemote(c.URL(0), 0)["refs/heads/main"]; got != head {
		t.Errorf("main is at %q, want %s", got, head)
	}
	if n := l.count("code_push_failed"); n != 1 {
		t.Errorf("a receive-pack that failed after its report was logged code_push_failed %d times, want 1", n)
	}
}

// A PUSH WHOSE BODY FAILED BEFORE GIT WROTE A BYTE IS TOLD SO, 400 naming the
// body as a fetch's is, never the empty 200 git cannot tell from a push that
// did nothing. The failure is one the CLIENT is still there to read: a gzip
// checksum found wrong only at its end, from a client that asked for no report
// (so receive-pack writes nothing of its own). A body cut short is not this
// case: net/http ends the request's context, answered as a client gone. It is
// recorded failed and lands nothing.
func TestAPushWhoseBodyFailedIsToldSo(t *testing.T) {
	c := newCase(t, gitlettest.SoloOptions{}, gitlettest.Settings())
	var zipped bytes.Buffer
	z := gzip.NewWriter(&zipped)
	if _, err := io.WriteString(z, pkt(gitrefZero+" "+oidN(1)+" refs/heads/main\n")+"0000"+
		"PACK\x00\x00\x00\x02\x00\x00\x00\x01"); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	body := zipped.Bytes()
	body[len(body)-8] ^= 0xff // the trailer's CRC-32
	node := c.Fleet.Nodes()[0]
	req, err := http.NewRequestWithContext(c.Ctx, http.MethodPost,
		node.URL()+"/git/"+gitlettest.RepoName+"/git-receive-pack", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
	req.Header.Set("Content-Encoding", "gzip")
	req.SetBasicAuth("crewlet", c.Fleet.Token(t, "ceo"))
	resp, err := node.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(string(answer), "the push's body could not be read: ") {
		t.Errorf("a push whose gzip stream failed its checksum answered %d %q", resp.StatusCode, answer)
	}
	eventually(t, "the push's record", func() bool { return len(c.Fleet.Audited()) == 1 })
	if got := c.Fleet.Audited()[0].Outcome; got != types.AuditFailed {
		t.Errorf("a push whose body failed was recorded %q, want failed", got)
	}
	if _, ok := c.Rows().Refs["refs/heads/main"]; ok {
		t.Error("a push whose body failed created main")
	}
}

// A REFUSAL THE RECEIVER WRITES FITS THE PROPOSAL it travels in, whatever the
// ref and rule: a ref of the longest a push may name, under a literal
// protection of itself, is refused protected_direct alone and the rest of the
// push lands, never refused whole by the committer as the engine's own bug.
func TestALongProtectedRefIsRefusedAlone(t *testing.T) {
	frozen := "refs/heads/frozen/" + strings.Repeat("x", gitlet.MaxRefNameBytes-len("refs/heads/frozen/"))
	settings := gitlettest.Settings()
	settings.Protections = append([]gitlet.Protection{{PushRule: gitlet.PushRule{Pattern: frozen,
		DirectPush: gitlet.DirectNone}}}, settings.Protections...)
	var l logs
	c := newCase(t, gitlettest.SoloOptions{Logger: l.logger()}, settings)
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	head := p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	res := p.PushOnce(c.Ctx, work, c.URL(0), "main", "HEAD:"+frozen)
	if !res.OK("refs/heads/main") {
		t.Errorf("main, pushed beside a protected ref of %d bytes: %s", len(frozen), res)
	}
	if reason, rejected := res.Rejected(frozen); !rejected ||
		!strings.Contains(reason, "(protected_direct: takes no direct push (protection "+frozen+": direct_push none))") {
		t.Errorf("the protected ref printed %q, want its rule named: %s", reason, res)
	}
	if got := p.LsRemote(c.URL(0), 0)["refs/heads/main"]; got != head {
		t.Errorf("main is at %q, want %s", got, head)
	}
	if n := l.count("code_push_invalid"); n != 0 {
		t.Errorf("the push's proposal was refused as invalid %d times", n)
	}
}

// THE HOOK ASKS THE PROTECTIONS AGAIN ONLY WHAT FORCED CAN CHANGE: a forced
// update, and a command the handler did not judge as it stands. Every other
// verdict is the handler's, over the same rules and ids.
func TestTheHookAsksTheProtectionsOnlyWhatForcedChanges(t *testing.T) {
	var rules []gitlet.PushRule
	for i := range gitlet.MaxProtectionsPerRepo - 1 {
		rules = append(rules, gitlet.PushRule{Pattern: fmt.Sprintf("refs/heads/r%02d/**", i),
			DirectPush: gitlet.DirectPersons})
	}
	rules = append(rules, gitlet.PushRule{Pattern: "refs/heads/z*", DirectPush: gitlet.DirectPersons})
	var cmds, judged []gitlet.Command
	for i := range gitlet.MaxCommandsPerPush {
		c := gitlet.Command{Ref: fmt.Sprintf("refs/heads/z%04d", i), Old: oidN(i), New: oidN(i + gitlet.MaxCommandsPerPush)}
		judged = append(judged, c)
		c.Forced = i%250 == 0
		cmds = append(cmds, c)
	}
	// One the handler never judged, handed to the hook as it stands.
	cmds[1].New = oidN(3 * gitlet.MaxCommandsPerPush)
	asked, err := host.ProtectAfterForce(cmds, rules, gitlet.PrincipalOperator, judged)
	if err != nil {
		t.Fatal(err)
	}
	if asked != 5 {
		t.Errorf("the hook asked the protections about %d of %d commands, want the 4 forced and the 1 the "+
			"handler did not judge", asked, len(cmds))
	}
	for i, c := range cmds {
		forced := i%250 == 0
		if refused := c.Result == gitlet.ResultNG; refused != forced ||
			(forced && (c.Reason != gitlet.RefusalProtectedForce ||
				c.Detail != "refuses a force-push (protection refs/heads/z*: allow_force)")) {
			t.Errorf("command %d (forced %v) came to %q %q %q", i, forced, c.Result, c.Reason, c.Detail)
		}
	}
}

// A PUSH'S UPLOAD DOES NOT WAIT FOR THE LISTING of the commits it introduces:
// the listing only fills the proposal, refusing nothing, so the push's two
// longest steps overlap. The stand-in git holds the listing until the upload
// starts, which a push storing only after listing never reaches.
func TestAPushsUploadOverlapsItsListing(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	fake := gittest.Wrap(t, `case " $* " in
" rev-list "*" --alternate-refs "*) while [ ! -e `+shellword.Quote(release)+` ]; do sleep 0.02; done ;;
esac`)
	c := newCase(t, gitlettest.SoloOptions{GitPath: fake}, gitlettest.Settings())
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	reached := make(chan struct{})
	c.Fleet.Faults().Arm(gitletfault.HostUpload, gitletfault.Action{Once: true, Reached: reached})
	pushed := make(chan gitlettest.Pushed, 1)
	go func() { pushed <- p.PushOnce(c.Ctx, work, c.URL(0), "main") }()
	select {
	case <-reached:
	case <-time.After(10 * time.Second): //fixedwait:liveness
		t.Error("the push's upload did not start while its listing was held: it waited for the listing")
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if res := <-pushed; !res.OK("refs/heads/main") {
		t.Errorf("the push, its listing released: %s", res)
	}
}

// A STALE UPDATE IS STALE BESIDE DAMAGE GIT READS AROUND. The force check runs
// `merge-base --is-ancestor <old> <new>` in the push's scratch (alternate: the
// cache); an old no object exists for is "Not a valid commit name"
// (gitproc.ErrMissingObject), refused stale. A multi-pack-index naming another
// hash version git reports (gitproc.ErrCorrupt) and reads around while it
// searches every index for the missing object, so the run names both and its
// Kind is the higher, the index's. Every kind named answers errors.Is, so the
// update is refused stale, as on a sound copy. (A damaged commit-graph header
// is no such case: merge-base never opens the graph for an id no pack holds.)
//
// Mutation: make gitproc.ExitError match its Kind alone, and the push is
// answered as a failure.
func TestAStaleForcedPushBesideADamagedIndexIsStale(t *testing.T) {
	t.Parallel()
	var l logs
	c := newCase(t, gitlettest.SoloOptions{Logger: l.logger()}, gitlettest.Settings())
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	head := p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	c.MustPush(p, work, "main")
	// The header's sixth byte is the hash version the index's ids are in.
	midx := filepath.Join(maintainersBitmap(t, c, &l), "objects", "pack", "multi-pack-index")
	overwriteFile(t, midx, 5, []byte{7})

	unheld := randomOID()
	body := pkt(unheld+" "+head+" refs/heads/main\x00report-status\n") + "0000" + emptyPack(t, p.Git(), work)
	resp, answer := post(t, c, 0, "ceo", "git-receive-pack", "", body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(answer, "ng refs/heads/main stale") {
		t.Fatalf("a push of main from %s, which the repository never held, beside a damaged multi-pack-index: "+
			"answered %d %.300q, want it refused stale", unheld, resp.StatusCode, answer)
	}
	if got := c.Rows().Refs["refs/heads/main"]; got != head {
		t.Errorf("main is at %s after the stale push, want %s", got, head)
	}
}

// AN OLD COMMIT GIT CANNOT READ IS NO STALE UPDATE. Over an old whose pack entry
// is damaged, merge-base reports the damage (gitproc.ErrCorrupt) and, because of
// it, "Not a valid commit name" (gitproc.ErrMissingObject). Stale would say the
// company never held the old and hide the damage: the update is a check the
// engine could not make, logged code_push_unchecked, and the branch stays. On a
// served copy, whose commit-graph passes receive-pack's connectivity check;
// whether the force check meets the damage is git's call (2.56 answers a damaged
// zlib stream from the graph, and lands), so one arm damages the data, one the
// type, none may answer stale, and one must meet it.
//
// Mutations: answer stale whenever the run named a missing object (the arm that
// meets the damage answers stale); no debounced in cache's settle (no bitmap).
func TestAnOldCommitInADamagedPackIsNoStaleUpdate(t *testing.T) {
	t.Parallel()
	var unchecked atomic.Int32
	// Judged once both arms end, as a cleanup: a sequential group around them would
	// wait for a parallel slot again after they end, behind every test queued.
	t.Cleanup(func() {
		if unchecked.Load() == 0 {
			t.Errorf("no arm's force check met the damage on this git: the case asserts nothing about it")
		}
	})
	for _, tc := range []struct {
		name   string
		damage func(t *testing.T, pack string, start, data int64)
	}{
		{"its zlib stream", func(t *testing.T, pack string, _, data int64) {
			overwriteFile(t, pack, data+4, mangled(readAt(t, pack, data+4, 6)))
		}},
		{"its type", func(t *testing.T, pack string, start, _ int64) {
			b := readAt(t, pack, start, 1)[0]
			overwriteFile(t, pack, start, []byte{b&0x8f | 5<<4}) // type 5 is reserved
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var l logs
			c := newCase(t, gitlettest.SoloOptions{Logger: l.logger()}, gitlettest.Settings())
			p := gitlettest.NewPerson(t, c.Fleet, "ceo")
			work := p.Init()
			old := p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
			c.MustPush(p, work, "main")
			next := p.Commit(work, map[string]string{"README.md": "two\n"}, "two")
			c.MustPush(p, work, "HEAD:refs/heads/side")
			dir := maintainersBitmap(t, c, &l)
			eventually(t, "the maintainer's commit-graph", func() bool {
				_, err := os.Stat(filepath.Join(dir, "objects", "info", "commit-graph"))
				return err == nil
			})
			pack, start, data := entryOf(t, dir, old)
			tc.damage(t, pack, start, data)

			body := pkt(old+" "+next+" refs/heads/main\x00report-status\n") + "0000" +
				emptyPack(t, p.Git(), work)
			resp, answer := post(t, c, 0, "ceo", "git-receive-pack", "", body)
			if resp.StatusCode != http.StatusOK || strings.Contains(answer, "stale") ||
				!strings.Contains(answer, "ok refs/heads/main") && !strings.Contains(answer, "ng refs/heads/main") {
				t.Fatalf("a fast-forward of main from %s, whose pack entry is damaged: answered %d %.300q, "+
					"want it landed from the graph or refused, never stale", old, resp.StatusCode, answer)
			}
			met := l.count("code_push_unchecked", `"level":"WARN"`, "git read a pack")
			if met > 0 {
				unchecked.Add(1)
				if got := c.Rows().Refs["refs/heads/main"]; got != old {
					t.Errorf("main is at %s after the unchecked push, want %s", got, old)
				}
			}
			t.Logf("answered %q; the force check met the damage: %v", answer, met > 0)
		})
	}
}

// oidN is a distinct object id for n.
func oidN(n int) string { return fmt.Sprintf("%040x", n+1) }

// A PROTECTED BRANCH IS NOT FORCED THROUGH A DAMAGED GRAPH. git answers the
// force check's ancestry from the commit-graph unchecked, so a graph a
// previous process left naming another first parent for the tip makes a force
// look like a fast-forward (2.55 and 2.56 answer from it; 2.40 to 2.48 read the
// commit). The serving process's first round holds the graph to its trailer
// before answering anything and drops it, so the push is refused as a force.
//
// Mutation: skip the check (sync.go apply): on 2.56 the force passes the
// protection and main moves; on every git the graph is left in place.
func TestAProtectedBranchIsNotForcedThroughADamagedGraph(t *testing.T) {
	t.Parallel()
	var l logs
	c := newCase(t, gitlettest.SoloOptions{Logger: l.logger()}, gitlettest.Settings())
	p := gitlettest.NewPerson(t, c.Fleet, "ceo")
	work := p.Init()
	first := p.Commit(work, map[string]string{"README.md": "one\n"}, "one")
	side := strings.TrimSpace(p.Git().Run(t, work, "commit-tree", first+"^{tree}", "-p", first, "-m", "side"))
	c.MustPush(p, work, side+":refs/heads/main")
	p.Commit(work, map[string]string{"README.md": "two\n"}, "two")
	tip := p.Commit(work, map[string]string{"b.txt": "three\n"}, "three")
	c.MustPush(p, work, "HEAD:refs/heads/dev")
	dir := maintainersBitmap(t, c, &l)
	graph := filepath.Join(dir, "objects", "info", "commit-graph")
	eventually(t, "the maintainer's commit-graph", func() bool {
		_, err := os.Stat(graph)
		return err == nil
	})

	// A previous process's copy: its graph says the tip's parent is side.
	node := c.Fleet.(*gitlettest.SoloFleet).GitletNode(0)
	node.Stop(t.Context())
	gittest.Damage(t, dir, gittest.GraphParentOther, tip, side)
	node.Restart(t)

	body := pkt(side+" "+tip+" refs/heads/main\x00report-status\n") + "0000" + emptyPack(t, p.Git(), work)
	resp, answer := post(t, c, 0, "ceo", "git-receive-pack", "", body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(answer, "ng refs/heads/main") ||
		!strings.Contains(answer, "force") {
		t.Errorf("a force of protected main from %s to %s over a damaged graph: answered %d %.300q, want it "+
			"refused as a force", side, tip, resp.StatusCode, answer)
	}
	if got := c.Rows().Refs["refs/heads/main"]; got != side {
		t.Errorf("main is at %s after the force, want %s", got, side)
	}
	var damaged uint64
	for _, s := range node.Node().Metrics().Read() {
		if s.Name == metrics.CodeCacheChecks && s.Attrs["file"] == "commit-graph" && s.Attrs["outcome"] == "damaged" {
			damaged += s.Total
		}
	}
	if damaged != 1 {
		t.Errorf("%s{file=commit-graph,outcome=damaged} = %d, want the one graph the first round found",
			metrics.CodeCacheChecks, damaged)
	}
}
