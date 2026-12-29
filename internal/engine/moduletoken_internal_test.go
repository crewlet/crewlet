package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// issuingDesk is a made-up desk that issues each agent what it works with, in two
// steps: a passport for the key somebody gave the agent, and for that a session, and a
// grant of two values, which a file has beside another secret of the agent's. Its answer
// to the agent's check says who the agent is.
const issuingDesk = `format: 1
name: desk
version: 1.0.0
title: Acme Desk
summary: A support desk nobody runs.
category: work
hosts: [sign.desk.example, api.desk.example]
agent:
  settings:
    key: {kind: secret, label: Key}
    hook: {kind: secret, label: Hook key}
  keeps:
    grant:
      secret: true
      issued: {post: "https://sign.desk.example/grant", as: passport, parts: {id: id, secret: secret}, expires: ends}
    passport:
      secret: true
      issued: {post: "https://sign.desk.example/passport", as: own, value: token, expires: ends}
    session:
      secret: true
      issued: {post: "https://sign.desk.example/session", as: passport, value: token, expires: ends}
  check:
    get: https://api.desk.example/me
    account: {id: id}
  box:
    env: {DESK_ID: "{agent.grant.id}", DESK_FILES: "{box.folder}"}
    files:
      config.json: '{{"id": "{agent.grant.id}", "secret": "{agent.grant.secret}", "hook": "{agent.hook}"}}'
      session: "{agent.session}"
auth:
  own: {headers: {X-Key: "{agent.key}"}}
  passport: {headers: {Authorization: "Bearer {agent.passport}"}}
  agent: {headers: {Authorization: "Bearer {agent.session}"}}
answers:
  gone: {status: 422, when: {code: NoSuchAgent}}
  busy: {status: 403, when: {header.X-Remaining: "0"}}
  says: message
tools:
  look: {about: Look at the desk., get: "https://api.desk.example/look"}
`

const (
	deskName      = "desk"
	buildersDesk  = "MODULE_DESK__SESSION__BUILDER"
	buildersGrant = "MODULE_DESK__GRANT__BUILDER"

	deskSession = ".crewlet/apps/desk/session"
	deskConfig  = ".crewlet/apps/desk/config.json"
)

// sealedForBuilder is what is sealed for the builder at the desk, without a hook key where
// hook is "".
func sealedForBuilder(hook string) config.MapSource {
	sealed := config.MapSource{"MODULE_DESK__KEY__BUILDER": "key-of-the-builder", "MODULE_DESK__TOKEN__BUILDER": "token-of-the-builder"}
	if hook != "" {
		sealed["MODULE_DESK__HOOK__BUILDER"] = hook
	}
	return sealed
}

// deskIssues is the desk's vendor, whose sessions and grants last what lasts says, and a
// passport a minute, so that each ask signs in again.
func deskIssues(lasts time.Duration) *turnedVendor {
	return &turnedVendor{
		where: func(r *http.Request) string { return strings.TrimPrefix(r.URL.Path, "/") },
		good: func(w http.ResponseWriter, r *http.Request, n int) {
			switch r.URL.Path {
			case "/passport":
				vendorSays{status: 200, body: `{"token": "passport", "ends": 60}`}.write(w)
			case "/grant":
				vendorSays{status: 200, body: fmt.Sprintf(`{"id": "id-%d", "secret": "s\"%d", "ends": %v}`, n, n, lasts.Seconds())}.write(w)
			case "/session":
				vendorSays{status: 200, body: fmt.Sprintf(`{"token": "session-%d", "ends": %v}`, n, lasts.Seconds())}.write(w)
			default:
				vendorSays{status: 200, body: `{}`}.write(w)
			}
		}}
}

// deskDocument is a company connected to a desk: its builder is on, with its keys, its
// planner is on without them, and its idle is off.
const deskDocument = "name: Acme\n" + moduletest.Installed + `
providers:
  llm:
    zulu: {model: claude-sonnet-5}
  sandbox: {fake: true}
integrations: {desk: {}}
roles:
  - {name: Owner, handle: owner, kind: human}
  - {name: Builder, handle: builder, llm: zulu, integrations: {desk: {enabled: true}}}
  - {name: Planner, handle: planner, llm: zulu, integrations: {desk: {enabled: true}}}
  - {name: Idle, handle: idle, llm: zulu}
`

// deskEngine is an engine on [deskDocument] with a desk that issues, reached through v,
// whose builder has an account there.
func deskEngine(t *testing.T, v http.Handler) (*Engine, *Company) {
	t.Helper()
	return engineAt(t, v, issuingDesk)
}

// engineAt is [deskEngine] with what file defines in the desk's place.
func engineAt(t *testing.T, v http.Handler, file string) (*Engine, *Company) {
	t.Helper()
	e := &Engine{environ: sealedForBuilder("hook-of-the-builder"), backends: &Backends{Fleet: coordmemory.NewFleet()}}
	e.connections.http = &http.Client{Transport: vendorHere{v}}
	(&standInHost{}).on(e)
	c := companyAt(t, e, deskDocument, file)
	e.epoch.current.Store(c)
	atTheDesk(t, e, true, 0)
	return e, c
}

// companyAt is e's company of document, where file defines the desk.
func companyAt(t *testing.T, e *Engine, document, file string) *Company {
	t.Helper()
	cfg, err := config.ParseCompanyDocument([]byte(document))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: file}); err != nil {
		t.Fatal(err)
	}
	c, err := NewCompanyWith(cfg, e.resolver())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// atTheDesk records what is known of the builder at the desk: whether it ever got in,
// and how long a change of it still settles there.
func atTheDesk(t *testing.T, e *Engine, gotIn bool, settles time.Duration) {
	t.Helper()
	ledger, err := e.SeatAccessLedger()
	if err != nil {
		t.Fatal(err)
	}
	rec := seataccess.Record{Kind: deskName, Handle: "builder"}
	if gotIn {
		rec.Account = &seataccess.Account{ID: "U-builder", Name: "builder", CreatedAt: time.Now(), CreatedByPass: "test",
			State: seataccess.AccountActive}
	}
	if settles > 0 {
		rec.Lanes = map[seataccess.Lane]seataccess.LaneRecord{deskName: {Settling: &seataccess.Settling{Reason: "changing",
			Until: seataccess.SettleClock(fleettime.New(time.Now, nil)).DeadlineIn(settles)}}}
	}
	if err := ledger.Put(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
}

// THE ISSUERS ARE IN ONE ORDER, the connections' and each one's values as its file has
// them: a variable two of them gave would be answered by the first on every node.
// Mutation: go through the connections in another order.
func TestTheIssuersStandInTheConnectionsOrder(t *testing.T) {
	t.Parallel()
	e, _ := deskEngine(t, deskIssues(time.Hour))
	c := companyAt(t, e, strings.Replace(deskDocument, "{desk: {}}", "{desk_eu: {module: desk}, desk: {}}", 1), issuingDesk)
	var got []string
	for _, issuer := range e.seatIssuers(c) {
		got = append(got, issuer.variable(c, "builder"))
	}
	want := []string{"MODULE_DESK__GRANT__BUILDER", "MODULE_DESK__PASSPORT__BUILDER", "MODULE_DESK__SESSION__BUILDER",
		"CONNECTION_DESK_EU__DESK__GRANT__BUILDER", "CONNECTION_DESK_EU__DESK__PASSPORT__BUILDER",
		"CONNECTION_DESK_EU__DESK__SESSION__BUILDER"}
	if !slices.Equal(got, want) {
		t.Errorf("the issuers give %q, want %q", got, want)
	}
}

func deskRig(t *testing.T, refused bool) issuerRig {
	v := deskIssues(time.Hour)
	if refused {
		v.at, v.says = "session", vendorSays{status: 403, body: `{"message": "the app was suspended"}`}
	}
	e, c := deskEngine(t, v)
	return issuerRig{e: e, c: c, kind: deskName, ready: "builder", waiting: "planner", says: "the app was suspended"}
}

// deskAnswers is the desk as [answersOfEveryIssuer] has each issuer: what it calls a
// clear no is what its file says, at each of the two steps.
func deskAnswers() issuerAnswers {
	says := func(status int, message string) vendorSays {
		return vendorSays{status: status, body: `{"message": "` + message + `"}`}
	}
	cases := noVendorsWord("passport", "session")
	for _, at := range []string{"passport", "session"} {
		cases = append(cases,
			vendorCase{name: "a request it does not take", at: at, says: says(400, "no such field")},
			vendorCase{name: "its limit, as its file says", at: at, passes: true, says: vendorSays{status: 403,
				header: [2]string{"X-Remaining", "0"}, body: `{"message": "try again later"}`}},
			vendorCase{name: "the key refused", at: at, no: true, says: says(401, "bad key")},
			vendorCase{name: "suspended", at: at, no: true, says: says(403, "suspended")},
			vendorCase{name: "gone", at: at, no: true, says: says(404, "not found")},
			vendorCase{name: "gone, as its file says", at: at, no: true,
				says: vendorSays{status: 422, body: `{"code": "NoSuchAgent"}`}})
	}
	return issuerAnswers{bubble: true, holds: 11 * time.Minute, engine: deskEngine, cases: cases,
		vendor: func() *turnedVendor { return deskIssues(45 * time.Minute) }}
}

// EACH VALUE HAS ITS OWN LIFE, which its vendor's answer says: a launch is promised no
// more than the vendor gives, a box's file is written anew with a third of it left, and a
// tool server is started again then. An hour is served as every other issuer's.
//
// Mutations, each red: ask for the hour's lives of a shorter one; renew at a fixed ten
// minutes.
func TestAModulesCredentialIsAskedForByItsOwnLife(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ lasts, launch, renew time.Duration }{
		{time.Hour, 50 * time.Minute, 10 * time.Minute},
		{15 * time.Minute, 10 * time.Minute, 5 * time.Minute},
		{90 * time.Second, time.Minute, 30 * time.Second},
	} {
		t.Run(tc.lasts.String(), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, c := deskEngine(t, deskIssues(tc.lasts))
				read := func(life time.Duration) issuedToken {
					t.Helper()
					_, tokens := e.seatResolver(t.Context(), c, c.Org.AgentSeatByHandle("builder"), life)
					tokens.link(buildersDesk).Lookup(buildersDesk)
					issued, ok := tokens.link(buildersDesk).issued()
					if !ok {
						t.Fatalf("the premise: the desk issues, not %s", tokens.link(buildersDesk).unissued(buildersDesk))
					}
					return issued
				}
				first := read(runTokenLife)
				if left, ahead := time.Until(first.ExpiresAt), first.ExpiresAt.Sub(first.RenewAt); left != tc.lasts || ahead != tc.renew {
					t.Errorf("it lasts %v and is asked for again %v before, want %v and %v", left, ahead, tc.lasts, tc.renew)
				}
				until := func(d time.Duration) { time.Sleep(time.Until(first.ExpiresAt.Add(-d))) }
				until(tc.launch + time.Second)
				if got := read(runTokenLife); got.Token != first.Token {
					t.Errorf("a launch with %v left asked for another", tc.launch+time.Second)
				}
				until(tc.renew + time.Second)
				if got := read(refreshTokenLife); got.Token != first.Token {
					t.Errorf("a box's file was written anew with %v left", tc.renew+time.Second)
				}
				until(tc.renew)
				if got := read(refreshTokenLife); got.Token == first.Token {
					t.Errorf("with %v left a box's file still holds the first", tc.renew)
				}
			})
		})
	}
}

// A NODE HAS ONE CREDENTIAL OF A KIND, for a vendor may end the last as it gives the next:
// a tool's request goes out with what a launch put in the box, and a box that was given
// an earlier one is written the one that a request had to fetch.
//
// Mutation: issue through a caller of the issuer's own.
func TestABoxAndAToolCallShareOneCredential(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		v, signed := deskIssues(time.Hour), ""
		answers := v.good
		v.good = func(w http.ResponseWriter, r *http.Request, n int) {
			if r.URL.Path == "/look" {
				signed = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			}
			answers(w, r, n)
		}
		e, c := deskEngine(t, v)
		seat := c.Org.AgentSeatByHandle("builder")
		given := givenNow(t, e, c, seat, launchable(t, c, seat))
		asked := v.issued.Load()
		file := func(given sandbox.Given) string { return given.Setup[0].Files[deskSession] }
		signs := func() string {
			t.Helper()
			running, err := e.connection(deskName)
			if err != nil {
				t.Fatal(err)
			}
			by, err := e.moduleSender(running)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := by.caller.Send(t.Context(), &running.Module.Tools[0].Request, call.For{Agent: "builder"}); err != nil {
				t.Fatal(err)
			}
			return signed
		}
		if got := signs(); got == "" || got != file(given) || v.issued.Load() != asked+1 {
			t.Errorf("a tool's request is signed with %q, after %d more asks, want the box's %q after its own alone",
				got, v.issued.Load()-asked, file(given))
		}
		time.Sleep(59 * time.Minute)
		got := signs()
		box := sandbox.NewFakeSandbox("box-1")
		box.Put(deskSession, file(given))
		e.refreshTokenFiles(t.Context(), nil, sandbox.PendingRun{TurnID: "t", AgentHandle: "builder"}, box, takesEveryToken)
		if held, _ := box.ReadFile(t.Context(), deskSession); string(held) != got || got == file(given) {
			t.Errorf("the box's file holds %q, and requests go out with %q", held, got)
		}
	})
}

// A FILE THAT HOLDS MORE THAN A CREDENTIAL IS KEPT WHOLE: the poll writes all of it as
// the launch did, what else is in it as it is by now, and each value that is a credential is
// recorded first, one that was issued with its end. While the agent lacks an answer it is
// given nothing of the connection, so its files stay as they are. So does the launch know
// what of its environment is issued, by the part that stands there.
//
// Mutations, each red: write the credential alone; write what there is of the file; keep
// only files that are one; record what is issued for good, or not the rest; name the file
// with a value that is not all of it; go by the whole credential where a variable holds a
// part.
func TestAFileWithMoreThanACredentialIsKept(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, c := deskEngine(t, deskIssues(time.Hour))
		seat := c.Org.AgentSeatByHandle("builder")
		given := givenNow(t, e, c, seat, launchable(t, c, seat))
		first := given.Setup[0].Files[deskConfig]
		if id := given.Env["DESK_ID"]; !strings.HasPrefix(id, "id-") || !slices.Contains(given.Issued, id) ||
			!strings.Contains(first, `"id": "`+id+`"`) || !strings.Contains(first, `"hook": "hook-of-the-builder"`) {
			t.Fatalf("the box is given DESK_ID %q (issued: %q) and the file %s", id, given.Issued, first)
		}
		if !maps.Equal(given.IssuedFiles, map[string]bool{deskSession: true, deskConfig: true}) {
			t.Errorf("the box may keep %v, want both files", given.IssuedFiles)
		}

		box := sandbox.NewFakeSandbox("box-1")
		box.Put(deskConfig, first)
		box.Put(deskSession, given.Setup[0].Files[deskSession])
		type recorded struct {
			ends  time.Time
			files []string
		}
		var records map[string]recorded
		var before []byte
		record := func(ctx context.Context, value string, ends time.Time, files ...string) error {
			held, _ := box.ReadFile(ctx, deskConfig)
			for _, part := range redact.HandedValue(value)[1:] {
				if known := redact.NewKnown([]string{part}, len(held)); known.Within(held) && !known.Within(before) {
					t.Errorf("the file was written with %q before that was recorded", part)
				}
			}
			records[value] = recorded{ends, files}
			return nil
		}
		poll := func() string {
			records = map[string]recorded{}
			before, _ = box.ReadFile(t.Context(), deskConfig)
			e.refreshTokenFiles(t.Context(), nil, sandbox.PendingRun{TurnID: "t", LaunchID: "l", AgentHandle: "builder"}, box, record)
			held, _ := box.ReadFile(t.Context(), deskConfig)
			return string(held)
		}
		if got := poll(); got != first || len(records) != 0 {
			t.Errorf("with nothing new the file is %s, and %v was recorded", got, records)
		}

		time.Sleep(51 * time.Minute)
		ends := time.Now().Add(time.Hour)
		second := poll()
		if second == first || !strings.Contains(second, `"hook": "hook-of-the-builder"`) {
			t.Fatalf("once its credential is renewed the file is %s", second)
		}
		var grants int
		for value, r := range records {
			switch parts := redact.HandedValue(value); {
			case len(parts) == 3:
				grants++
				for _, part := range parts[1:] {
					if !redact.NewKnown([]string{part}, len(second)).Within([]byte(second)) {
						t.Errorf("the file is %s, where %q would not be found", second, part)
					}
				}
				if !r.ends.Equal(ends) || r.files != nil {
					t.Errorf("the grant is recorded until %v in %q, want its end, %v, and no file", r.ends, r.files, ends)
				}
			case value == "hook-of-the-builder":
				if !r.ends.IsZero() || r.files != nil {
					t.Errorf("the hook key is recorded until %v in %q, want for good and in no file", r.ends, r.files)
				}
			case !strings.HasPrefix(value, "session-") || !slices.Equal(r.files, []string{deskSession}):
				t.Errorf("%q is recorded, in %q", value, r.files)
			}
		}
		if grants != 1 || len(records) != 3 {
			t.Errorf("recorded are %d grants in %v, want the grant, the hook key and the session", grants, records)
		}

		e.environ = sealedForBuilder("hook-replaced")
		third := poll()
		if !strings.Contains(third, `"hook": "hook-replaced"`) {
			t.Errorf("once the hook key beside it is replaced the file is %s", third)
		}
		e.environ = sealedForBuilder("")
		time.Sleep(51 * time.Minute)
		if got := poll(); got != third || len(records) != 0 {
			t.Errorf("without an answer the file is %s, want it as it was, and %v was recorded", got, records)
		}
	})
}

// A FILE THAT WAITS FOR MORE THAN ITS CREDENTIAL SAYS FOR WHAT, once: in a line of its own,
// since the credential was issued, and as a warning once it holds one that ends. The first
// poll that has the rest writes it, and none before. Without an answer that is every file
// of the connection, and else the one that needs what is missing.
//
// Not parallel: it reads the process-wide logger. Mutations, each red: tell it as a
// credential that was not issued; say it at every poll; never warn of it; pass over what
// is not a person's to give.
func TestAFileThatLacksTheRestSaysSo(t *testing.T) {
	const asked, made = "    hook: {kind: secret, label: Hook key}\n  keeps:\n", "  keeps:\n    hook: {secret: true, make: token}\n"
	issued := map[string]string{deskConfig: buildersGrant, deskSession: buildersDesk}
	for name, tc := range map[string]struct {
		file, lacks string
		waits       []string
	}{
		"an answer":             {issuingDesk, `Fill in its "Hook key"`, []string{deskConfig, deskSession}},
		"what the engine makes": {strings.Replace(issuingDesk, asked, made, 1), "MODULE_DESK__HOOK__BUILDER", []string{deskConfig}},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureEngineLogs(t)
			synctest.Test(t, func(t *testing.T) {
				e, _ := engineAt(t, deskIssues(time.Hour), tc.file)
				box := sandbox.NewFakeSandbox("box-1")
				for i, hook := range []string{"", "hook-of-the-builder", ""} {
					e.environ = sealedForBuilder(hook)
					for range 2 {
						e.refreshTokenFiles(t.Context(), nil, sandbox.PendingRun{TurnID: "t", LaunchID: "l", AgentHandle: "builder"}, box, takesEveryToken)
					}
					held, _ := box.ReadFile(t.Context(), deskConfig)
					if whole := strings.Contains(string(held), "hook-of-the-builder"); whole != (i > 0) {
						t.Errorf("the hook key is sealed as %q, and the file holds %q", hook, held)
					}
				}
			})
			for msg, keeps := range map[string]bool{"sandbox_token_waiting": false, "sandbox_token_refresh_failed": true} {
				var paths []string
				for _, told := range logs.records(msg, "builder") {
					path, _ := told["file"].(string)
					detail, _ := told["detail"].(string)
					if told["variable"] != issued[path] || !strings.Contains(detail, tc.lacks) ||
						strings.Contains(detail, "it keeps the token it holds") != keeps {
						t.Errorf("%s: the line is %v", msg, told)
					}
					paths = append(paths, path)
				}
				if !slices.Equal(paths, tc.waits) {
					t.Errorf("%s: it is told of %q, want of %q, once each", msg, paths, tc.waits)
				}
			}
		})
	}
}

// A NO COUNTS ONCE THE AGENT WAS SET UP THERE. While the vendor applies a change to it,
// and before it ever got in, the words for it are those for an agent that was taken out,
// so it is told as waiting and asked again, and what the agent holds stays in use. What
// nobody can read says neither.
//
// Mutations, each red: judge by the vendor's words alone; drop what is held while a change
// settles; read a ledger that does not answer as an agent that was set up.
func TestAModulesNoIsJudgedByWhatIsKnownOfTheAgent(t *testing.T) {
	t.Parallel()
	const waits, counts, unread = "waits", "counts", "unread"
	for name, tc := range map[string]struct {
		gotIn   bool
		settles time.Duration
		silent  bool
		want    string
	}{
		"set up long ago":        {gotIn: true, want: counts},
		"a change being applied": {gotIn: true, settles: time.Hour, want: waits},
		"a change applied":       {gotIn: true, settles: time.Minute, want: counts},
		"never in":               {want: waits},
		"nobody can say":         {gotIn: true, silent: true, want: unread},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				v := deskIssues(45 * time.Minute)
				e, c := deskEngine(t, v)
				atTheDesk(t, e, tc.gotIn, tc.settles)
				read := func(life time.Duration) *seatToken {
					_, tokens := e.seatResolver(t.Context(), c, c.Org.AgentSeatByHandle("builder"), life)
					tokens.link(buildersDesk).Lookup(buildersDesk)
					return tokens.link(buildersDesk)
				}
				if _, issued := read(runTokenLife).issued(); !issued {
					t.Fatal("the premise: the desk issues")
				}
				time.Sleep(11 * time.Minute)
				v.at, v.says = "session", vendorSays{status: 403, body: `{"message": "suspended"}`}
				if tc.silent {
					e.backends = nil
				}
				no := read(runTokenLife)
				said, passes := no.refusal()
				got := counts
				switch {
				case said == "" && passes && errors.Is(no.err, errIssueSettling):
					got = waits
				case said != "" && passes:
					got = unread
				}
				if got != tc.want || no.withdrawn() != (tc.want == counts) {
					t.Errorf("the desk's no %s (%q, %t; takes it away: %t), want that it %s", got, said, passes, no.withdrawn(), tc.want)
				}
				if _, held := read(refreshTokenLife).issued(); held == (tc.want == counts) {
					t.Errorf("a box's file may keep what the agent has: %t", held)
				}
			})
		})
	}
}

// AN AGENT THAT IS OFF IS ISSUED NOTHING, and a person never is; one that lacks what it
// is asked for with waits for the person who has it.
func TestWhoAModuleIssuesNothing(t *testing.T) {
	t.Parallel()
	v := deskIssues(time.Hour)
	e, c := deskEngine(t, v)
	for handle, want := range map[string]struct{ declared, tried bool }{
		"idle": {true, false}, "planner": {true, true}, "owner": {false, false},
	} {
		name := strings.ReplaceAll(buildersDesk, "BUILDER", strings.ToUpper(handle))
		if declared := e.mintedFor(c, handle)[name] == deskName; declared != want.declared {
			t.Errorf("%s: %s is the desk's: %t", handle, name, declared)
		}
		_, tokens := e.seatResolver(t.Context(), c, c.Org.AgentSeatByHandle(handle), toolTokenLife)
		link := tokens.link(name)
		if link == nil {
			continue
		}
		if _, issued := link.Lookup(name); issued || (link.err != nil) != want.tried || tokens.refused() || tokens.settling() {
			t.Errorf("%s: issued %t (%v), told as refused %t, as settling %t", handle, issued, link.err, tokens.refused(), tokens.settling())
		}
	}
	if v.issued.Load() != 0 {
		t.Errorf("the desk was asked %d times", v.issued.Load())
	}
}

// NOTHING IS ASKED FOR AN ACCOUNT THAT IS NOT THERE, where the module's program makes
// them: until the sync made the agent's, and once it was turned off or deleted, what is
// issued with it is told as waiting. A ledger that does not answer says neither.
//
// Mutations, each red: ask all the same; ask for one that is turned off; read a silent
// ledger as an account that is there, or as one that is not.
func TestAnAccountThatIsNotThereIsIssuedNothing(t *testing.T) {
	t.Parallel()
	const token = "    token: {label: Token, secret: true, by: program}\n"
	robots := strings.Replace(moduletest.Robots, token, token+`    session:
      secret: true
      issued: {post: "https://api.robots.example.com/session", as: agent, value: token, expires: ends}
  box:
    env: {ROBOTS_SESSION: "{agent.session}"}
`, 1)
	const issues, waits, unread = "issues", "waits", "unread"
	for name, tc := range map[string]struct {
		state  seataccess.AccountState
		silent bool
		want   string
	}{
		"made":           {state: seataccess.AccountActive, want: issues},
		"not made yet":   {want: waits},
		"turned off":     {state: seataccess.AccountDisabled, want: waits},
		"deleted":        {state: seataccess.AccountClosed, want: waits},
		"nobody can say": {state: seataccess.AccountActive, silent: true, want: unread},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := deskIssues(time.Hour)
			e, c := engineAt(t, v, robots)
			ledger, err := e.SeatAccessLedger()
			if err != nil {
				t.Fatal(err)
			}
			rec := seataccess.Record{Kind: deskName, Handle: "builder"}
			if tc.state != "" {
				rec.Account = &seataccess.Account{ID: "robot-1", CreatedAt: time.Now(), CreatedByPass: "test", State: tc.state}
			}
			if err := ledger.Put(t.Context(), rec); err != nil {
				t.Fatal(err)
			}
			if tc.silent {
				e.backends = nil
			}
			_, tokens := e.seatResolver(t.Context(), c, c.Org.AgentSeatByHandle("builder"), runTokenLife)
			link, got := tokens.link(buildersDesk), issues
			if _, issued := link.Lookup(buildersDesk); !issued {
				said, passes := link.refusal()
				if got = waits; said != "" || !tokens.settling() {
					got = unread
				}
				if !passes || link.withdrawn() {
					t.Errorf("a wait clears it: %t, and it takes away what was issued before: %t", passes, link.withdrawn())
				}
			}
			if got != tc.want || (v.issued.Load() > 0) != (tc.want == issues) {
				t.Errorf("it %s (%v), after %d requests, want that it %s", got, link.err, v.issued.Load(), tc.want)
			}
		})
	}
}

// A REVISION IS ISSUED WHAT IT ASKS FOR ONCE IT RUNS HERE. Read for before that, or after
// it, its connection may be to another version of the module or gone, so nothing is asked
// for it and nothing refused.
//
// Mutation: ask for whichever revision reads.
func TestAModuleIssuesForTheRevisionThatRuns(t *testing.T) {
	t.Parallel()
	v := deskIssues(time.Hour)
	e, first := deskEngine(t, v)
	second := companyAt(t, e, strings.Replace(deskDocument, "version: 1.0.0", "version: 1.0.1", 1),
		strings.Replace(issuingDesk, "version: 1.0.0", "version: 1.0.1", 1))
	without := companyAt(t, e, strings.NewReplacer("integrations: {desk: {}}\n", "",
		", integrations: {desk: {enabled: true}}", "").Replace(deskDocument), issuingDesk)
	issued := func(c *Company) bool {
		t.Helper()
		before := v.issued.Load()
		_, tokens := e.seatResolver(t.Context(), c, c.Org.AgentSeatByHandle("builder"), toolTokenLife)
		_, issued := tokens.link(buildersDesk).Lookup(buildersDesk)
		if !issued && (!tokens.settling() || v.issued.Load() != before) {
			t.Errorf("it is told as %v, after %d requests, want as waiting and none", tokens.link(buildersDesk).err, v.issued.Load()-before)
		}
		return issued
	}
	for _, runs := range []struct {
		name          string
		c             *Company
		first, second bool
	}{{"the first", first, true, false}, {"the second", second, false, true}, {"one without the desk", without, false, false}} {
		e.epoch.current.Store(runs.c)
		if a, b := issued(first), issued(second); a != runs.first || b != runs.second {
			t.Errorf("while %s runs, the first is issued its credential: %t, and the second: %t", runs.name, a, b)
		}
	}
}

// ONE FILE HAS ONE WRITER: a setup step's at the path of an integration's credential is
// written by no launch, nor by the poll, which would put the one's text and the other's
// there by turns.
//
// Mutation: list the step's file all the same.
func TestAStepsFileAtAnIntegrationsPathIsNotKept(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, c := deskEngine(t, deskIssues(time.Hour))
		steps := []sandbox.SetupStep{{Name: "mine", Files: map[string]string{"~/" + deskConfig: "${" + buildersDesk + "}"}}}
		if got := filesWith(e.issuedFiles(c, c.Org.AgentSeatByHandle("builder"), steps), buildersDesk); !slices.Equal(got, []string{deskSession}) {
			t.Errorf("the session is kept in %q, want its own file alone", got)
		}
		box, recorded := sandbox.NewFakeSandbox("box-1"), 0
		record := func(context.Context, string, time.Time, ...string) error { recorded++; return nil }
		for poll, writes := range []bool{true, false} {
			before := recorded
			e.refreshTokenFiles(t.Context(), steps, sandbox.PendingRun{TurnID: "t", AgentHandle: "builder"}, box, record)
			if held, _ := box.ReadFile(t.Context(), deskConfig); !strings.Contains(string(held), `"hook": "hook-of-the-builder"`) {
				t.Errorf("after poll %d the integration's file holds %s", poll+1, held)
			}
			if wrote := recorded > before; wrote != writes {
				t.Errorf("poll %d wrote into the box: %t, want %t", poll+1, wrote, writes)
			}
		}
	})
}

// WHAT THE LEDGER SAYS OF AN AGENT IS READ ONCE FOR THE REQUESTS OF A MOMENT, each agent's
// apart, and a read that failed is kept for nobody. Mutation: hold it for good, and an
// agent never signs in with a raise that a pass has found.
func TestARecordIsReadOnceForTheRequestsOfAMoment(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var reads []string
		var fails error
		seen := &lastSeen{held: map[string]seenRecord{}, read: func(_ context.Context, agent string) (seataccess.Record, error) {
			reads = append(reads, agent)
			return seataccess.Record{Handle: agent}, fails
		}}
		ask := func(agent string) error {
			rec, err := seen.of(t.Context(), agent)
			if err == nil && rec.Handle != agent {
				t.Errorf("%s is told of %q", agent, rec.Handle)
			}
			return err
		}
		fails = errModuleUnread
		if err := ask("ada"); !errors.Is(err, errModuleUnread) {
			t.Errorf("a record that can't be read: %v", err)
		}
		fails = nil
		for _, agent := range []string{"ada", "ben", "ada", "ben"} {
			if err := ask(agent); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(seenFor)
		if err := ask("ada"); err != nil {
			t.Fatal(err)
		}
		if want := []string{"ada", "ada", "ben", "ada"}; !slices.Equal(reads, want) {
			t.Errorf("the ledger was read for %v, want %v", reads, want)
		}
	})
}
