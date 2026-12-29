package engine

import (
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
)

const samsToken = "MODULE_DESK__TOKEN__SAM"

// leaving is a node whose company disconnects the robots, whose program made an account for Ada
// and one for Sam, who has left the company since.
type leaving struct {
	*Engine
	t      *testing.T
	ledger seataccess.Ledger

	mu     sync.Mutex
	on     map[string]bool   // each account there is, by its agent
	asked  []string          // each change, and who the program was told is on
	no     *ask.Refused      // the vendor's word on the company's key
	unread map[string]string // why an account can't be read
	refuse map[string]string // why a change is not made
	fails  map[string]error  // what a question ends with, by its name or its change and agent
}

// errVendorSilent has the program ask the vendor something, which nobody answers there.
var errVendorSilent = errors.New("the vendor is silent")

// awayVendor is a way to a vendor that nobody is at.
type awayVendor struct{}

func (awayVendor) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
}

// ends is how a question ends that has no answer.
func (l *leaving) ends(ctx context.Context, q asktest.Question, name string) error {
	l.mu.Lock()
	err := l.fails[name]
	l.mu.Unlock()
	if errors.Is(err, errVendorSilent) {
		_, err = q.Get(ctx, "https://api.robots.example.com/v1/me", "company")
	}
	return err
}

func newLeaving(t *testing.T) *leaving {
	t.Helper()
	l := &leaving{t: t, Engine: connectedEngine(t, ""), on: map[string]bool{"ada": true, "sam": true}}
	l.connections.http = &http.Client{Transport: awayVendor{}}
	(&standInHost{Program: asktest.Program{"accounts": l.accounts, "change": l.change}}).on(l.Engine)
	runs(t, l.Engine, `integrations: {desk: {settings: {key: "${DESK_KEY}"}}}
roles: [{name: Ada, integrations: {desk: {enabled: true, level: build}}}]
`, moduletest.Robots)
	sink, err := l.SetupSink(testParty)
	if err != nil {
		t.Fatal(err)
	}
	if l.ledger, err = l.SeatAccessLedger(); err != nil {
		t.Fatal(err)
	}
	names := map[string]string{"ada": "Ada", "sam": "Sam"}
	for handle, token := range map[string]string{"ada": adasToken, "sam": samsToken} {
		err = errors.Join(err, sink.Record(t.Context(), token, "tok-"+handle), l.ledger.Put(t.Context(), seataccess.Record{
			Kind: "desk", Handle: handle, Name: names[handle], Account: &seataccess.Account{ID: "rob-" + handle, State: seataccess.AccountActive},
			Credential: &seataccess.Credential{ID: "tok-" + handle, Variable: token},
		}))
	}
	if err = errors.Join(err, sink.Flush(t.Context())); err != nil {
		t.Fatal(err)
	}
	l.refreshSecrets(t.Context())
	return l
}

func (l *leaving) accounts(ctx context.Context, q asktest.Question) (any, error) {
	var about ask.AccountsQuestion
	if err := errors.Join(q.Into(&about), l.ends(ctx, q, "accounts")); err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.no != nil {
		return ask.AccountsAnswer{Refused: l.no}, nil
	}
	all := map[string]*ask.Seen{}
	for _, m := range about.Agents {
		if m.On {
			l.asked = append(l.asked, m.Handle+" is on")
		}
		on, there := l.on[m.Handle]
		switch why := l.unread[m.Handle]; {
		case why != "":
			all[m.Handle] = &ask.Seen{Failed: why}
		case there:
			all[m.Handle] = &ask.Seen{There: true, On: on, ID: "rob-" + m.Handle, Name: m.Handle, Credential: ask.Good}
		default:
			all[m.Handle] = &ask.Seen{}
		}
	}
	return ask.AccountsAnswer{Agents: all}, nil
}

func (l *leaving) change(ctx context.Context, q asktest.Question) (any, error) {
	var about ask.ChangeQuestion
	if err := q.Into(&about); err != nil {
		return nil, err
	}
	handle := about.Agent.Handle
	l.mu.Lock()
	l.asked = append(l.asked, handle+" "+about.Change)
	l.mu.Unlock()
	if err := l.ends(ctx, q, about.Change+" "+handle); err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if why := l.refuse[about.Change+" "+handle]; why != "" {
		return ask.ChangeAnswer{Refused: &ask.Refused{Said: why}}, nil
	}
	switch seataccess.Op(about.Change) {
	case seataccess.OpDisable:
		l.on[handle] = false
	case seataccess.OpRemove:
		delete(l.on, handle)
	}
	return ask.ChangeAnswer{}, nil
}

// disconnects has the engine take the connection away, and wants the program to have been asked
// for these changes.
func (l *leaving) disconnects(remove bool, want ...string) error {
	l.t.Helper()
	pass, ok := l.connectionPass("desk")
	if !ok {
		l.t.Fatal("the connection has no pass")
	}
	_, err := vendorDisconnect{engine: l.Engine, kind: "desk", pass: pass.(teardown)}.Disconnect(
		l.t.Context(), integration.TeardownRequest{RemoveSeats: remove, By: testParty})
	l.mu.Lock()
	defer l.mu.Unlock()
	if !slices.Equal(l.asked, want) {
		l.t.Errorf("the program was asked for %q, want %q", l.asked, want)
	}
	l.asked = nil
	return err
}

// kept is what the engine has of the agents: whose record, and whose token.
func (l *leaving) kept() []string {
	l.t.Helper()
	l.refreshSecrets(l.t.Context())
	records, err := l.ledger.Records(l.t.Context(), "desk")
	if err != nil {
		l.t.Fatal(err)
	}
	var out []string
	for handle, token := range map[string]string{"ada": adasToken, "sam": samsToken} {
		if _, there := records[handle]; there {
			out = append(out, handle)
		}
		if _, held := l.LookupSecret(token); held {
			out = append(out, handle+"'s token")
		}
	}
	slices.Sort(out)
	return out
}

// A DISCONNECT TAKES EACH AGENT'S ACCESS AWAY AT THE VENDOR, of one that has left the company
// too, and removes the accounts where that is asked for. Only then is what the engine keeps of
// them forgotten, which is all that names an account the program made.
func TestADisconnectTakesTheAgentsAccessAway(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		remove bool
		asks   []string
		left   int // accounts at the vendor, each of them off
	}{
		"turned off": {false, []string{"ada disable", "ada revoke", "sam disable", "sam revoke"}, 2},
		"removed":    {true, []string{"ada remove", "sam remove"}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLeaving(t)
			if err := l.disconnects(tc.remove, tc.asks...); err != nil {
				t.Fatal(err)
			}
			if got := l.kept(); len(got) != 0 {
				t.Errorf("the engine still has %q", got)
			}
			if len(l.on) != tc.left || l.on["ada"] || l.on["sam"] {
				t.Errorf("the vendor has %v, want %d and none of them on", l.on, tc.left)
			}
		})
	}
}

// A DISCONNECT WAITS WHILE AN ACCOUNT IS STILL ON, or is not removed yet, and says what it waits
// for: with the connection goes what the engine knows of the account, and nobody could name it
// after that. The page reads it in a person's words, and the log the chain of faults with the
// disconnect named once. The try that gets through ends it.
//
// Mutations: leave out what somebody has to do; hand the page the fault's own line.
func TestADisconnectWaitsForAnAccountThatIsStillOn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		remove bool
		breaks func(*leaving)
		asks   []string
		says   string // on the page
		logs   string
		kept   []string
		again  []string
	}{
		"a step the vendor refuses": {
			breaks: func(l *leaving) { l.refuse = map[string]string{"disable sam": "Sam's robot is busy."} },
			asks:   []string{"ada disable", "ada revoke", "sam disable"},
			says: "The account of Sam at Acme Robots is not turned off yet: Sam's robot is busy. " +
				"Check it at Acme Robots, then disconnect again.",
			logs:  "1 agent account(s) are not turned off yet, so the integration stays connected until each one is (sam: Sam's robot is busy)",
			kept:  []string{"ada", "sam", "sam's token"},
			again: []string{"sam disable", "sam revoke"},
		},
		"an account it can't read": {
			breaks: func(l *leaving) { l.unread = map[string]string{"ada": "it timed out"} },
			asks:   []string{"sam disable", "sam revoke"},
			says:   "The account of Ada at Acme Robots is not turned off yet: Acme Robots did not say what its account is: it timed out.",
			logs:   "(ada: Acme Robots did not say what its account is: it timed out)",
			kept:   []string{"ada", "ada's token", "sam"},
			again:  []string{"ada disable", "ada revoke"},
		},
		"a key the vendor takes no longer": {
			breaks: func(l *leaving) { l.no = &ask.Refused{Said: "The admin key was deleted."} },
			says: "The accounts of Ada and Sam at Acme Robots are not turned off yet: The admin key was deleted. " +
				"Check it at Acme Robots, then disconnect again.",
			logs: "2 agent account(s) are not turned off yet, so the integration stays connected until each one is " +
				"(ada: The admin key was deleted; sam: The admin key was deleted)",
			kept:  []string{"ada", "ada's token", "sam", "sam's token"},
			again: []string{"ada disable", "ada revoke", "sam disable", "sam revoke"},
		},
		"an account the vendor keeps": {
			remove: true,
			breaks: func(l *leaving) { l.refuse = map[string]string{"remove ada": "It owns a project."} },
			asks:   []string{"ada remove", "sam remove"},
			says: "The account of Ada at Acme Robots is not removed yet: It owns a project. " +
				"Check it at Acme Robots, then disconnect again.",
			logs:  "1 agent account(s) are not removed yet, so the integration stays connected until each one is (ada: It owns a project)",
			kept:  []string{"ada", "ada's token"},
			again: []string{"ada remove"},
		},
		"a reason for each": {
			breaks: func(l *leaving) {
				l.refuse = map[string]string{"disable sam": "Sam's robot is busy."}
				l.fails = map[string]error{"disable ada": errVendorSilent}
			},
			asks: []string{"ada disable", "sam disable"},
			says: "The accounts of Ada and Sam at Acme Robots are not turned off yet. " +
				"Ada: Acme Robots could not be reached: the connection was refused or timed out. " +
				"Sam: Sam's robot is busy. Check it at Acme Robots, then disconnect again.",
			logs:  "2 agent account(s) are not turned off yet",
			kept:  []string{"ada", "ada's token", "sam", "sam's token"},
			again: []string{"ada disable", "ada revoke", "sam disable", "sam revoke"},
		},
		"a module that breaks at a step": {
			breaks: func(l *leaving) { l.fails = map[string]error{"disable sam": errors.New("it has no such robot")} },
			asks:   []string{"ada disable", "ada revoke", "sam disable"},
			says:   "The account of Sam at Acme Robots is not turned off yet: The Acme Robots module failed: it has no such robot.",
			logs:   "(sam: The Acme Robots module failed: it has no such robot)",
			kept:   []string{"ada", "sam", "sam's token"},
			again:  []string{"sam disable", "sam revoke"},
		},
		"a vendor that is silent": {
			breaks: func(l *leaving) { l.fails = map[string]error{"accounts": errVendorSilent} },
			says: "The agents' accounts at Acme Robots may still be on: Acme Robots could not be reached: " +
				"the connection was refused or timed out.",
			logs:  "GET https://api.robots.example.com/v1/me",
			kept:  []string{"ada", "ada's token", "sam", "sam's token"},
			again: []string{"ada disable", "ada revoke", "sam disable", "sam revoke"},
		},
		"a program that is not ready": {
			remove: true,
			breaks: func(l *leaving) {
				l.fails = map[string]error{"accounts": &host.RunError{Module: "robots", Reason: host.NotReady, Why: "it is still getting ready"}}
			},
			says:  "The agents' accounts at Acme Robots may still be there: Acme Robots is still getting ready on this server.",
			logs:  "it is still getting ready",
			kept:  []string{"ada", "ada's token", "sam", "sam's token"},
			again: []string{"ada remove", "sam remove"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLeaving(t)
			tc.breaks(l)
			held, _ := integration.ObserveTeardown(integration.State{}, "desk", l.disconnects(tc.remove, tc.asks...), time.Now())
			if held.LastProblem != tc.says {
				t.Errorf("the page says\n %s\nwant\n %s", held.LastProblem, tc.says)
			}
			if !strings.Contains(held.LastError, tc.logs) || strings.Count(held.LastError, "engine: desk teardown: ") != 1 {
				t.Errorf("the log says %q, want %q in it and the disconnect named once", held.LastError, tc.logs)
			}
			if got := l.kept(); !slices.Equal(got, tc.kept) {
				t.Errorf("the engine has %q, want %q", got, tc.kept)
			}
			l.no, l.unread, l.refuse, l.fails = nil, nil, nil, nil
			if err := l.disconnects(tc.remove, tc.again...); err != nil {
				t.Errorf("once nothing is in its way it ends with %v", err)
			}
			if got := l.kept(); len(got) != 0 {
				t.Errorf("after that the engine still has %q", got)
			}
		})
	}
}
