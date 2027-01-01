package builtin_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/words"
)

// decisionAsker is ask_to_operate beside ssh_operate, for a seat that may operate api-1, the turn it asks in and
// the tracker its decision lands on.
func decisionAsker(t *testing.T) (*tools.Registry, *turnctx.Turn, *fakeTracker) {
	t.Helper()
	cfg, o, chart := sshFixture(t, "  - {name: Founder, kind: human}\n")
	trk, reg, clock := newFakeTracker(), tools.NewRegistry(), fleettime.New(nil, nil)
	if _, err := builtin.Register(reg, gated(builtin.Deps{Authorize: builtin.Decide(chart, clock), Work: accessDeps(t, trk),
		SSH: builtin.SSHDeps{Clock: clock, Servers: &fakeServers{cfg: cfg}, Requesters: healthRequesters(), Chart: chart},
	})); err != nil {
		t.Fatal(err)
	}
	return reg, sshTurn(o, "sre", "", nil), trk
}

// askToRun asks the founder on ENG-1 to approve command with stdin on api-1, for reason.
func askToRun(t *testing.T, reg *tools.Registry, turn *turnctx.Turn, command, stdin, reason string) tools.Result {
	t.Helper()
	ask, ok := reg.Lookup(builtin.SSHAskOperateTool)
	if !ok {
		t.Fatal("ask_to_operate is not registered")
	}
	res, err := asSeatCallable(t, ask.Tool).CallForTurn(asExecutor("sre"), turn, map[string]any{
		"item": "ENG-1", "ask": "founder", "host": "api-1", "command": command, "stdin": stdin, "reason": reason})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// A DECISION ON A COMMAND SHOWS ALL THAT ITS OPTION APPROVES, to whoever reads the item: the server, the command and
// its standard input whole, each as long as it may be, and the input's size and digest. Without one it names none.
//
// Mutation: cut the input that the decision quotes, or leave it, the command or the server out.
func TestADecisionOnACommandShowsAllThatItApproves(t *testing.T) {
	t.Parallel()
	longest := "true " + strings.Repeat("x", accessdomain.CommandMaxBytes-len("true "))
	for name, c := range map[string]struct{ command, stdin string }{
		"no standard input":      {"systemctl restart api", ""},
		"a short one":            {"mysql crm", "update parts set price = 7;\n\tand more"},
		"the longest":            {longest, strings.Repeat("a", accessdomain.CommandMaxBytes-len("last")) + "last"},
		"with fences of its own": {"sh -s", "echo '```'\n````\nrm -rf /srv\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg, turn, trk := decisionAsker(t)
			res := askToRun(t, reg, turn, c.command, c.stdin, "It is stuck.")
			if res.Failed || len(trk.patched) != 1 || trk.patched[0].Comment == nil || trk.patched[0].Comment.Ask != "founder" {
				t.Fatalf("it answers %+v and leaves %+v, want one comment that asks the founder", res, trk.patched)
			}
			body := trk.patched[0].Comment.Body
			wants := []string{"`api-1`", words.CodeBlock(c.command)}
			if c.stdin != "" {
				digest := sha256.Sum256([]byte(c.stdin))
				wants = append(wants, fmt.Sprintf("%d bytes, SHA-256 `%s`", len(c.stdin), hex.EncodeToString(digest[:])),
					words.CodeBlock(c.stdin))
			}
			for _, want := range wants {
				if !strings.Contains(body, want) {
					t.Errorf("the decision does not show %.80q:\n%.600s", want, body)
				}
			}
			if c.stdin == "" && strings.Contains(body, "Standard input") {
				t.Errorf("a command without a standard input shows one:\n%s", body)
			}
		})
	}
}

// A KEY IN THE REASON IS SHOWN NOWHERE: the question quotes the reason and the decision gives it as why the option is
// recommended, and both stay on the item for whoever reads it.
//
// Mutation: redact the one and not the other.
func TestAKeyInTheReasonOfADecisionIsShownNowhere(t *testing.T) {
	t.Parallel()
	key := "ghp_" + strings.Repeat("a1B2", 9)
	reg, turn, trk := decisionAsker(t)
	if res := askToRun(t, reg, turn, "systemctl restart api", "", "It is stuck as "+key+" shows."); res.Failed ||
		len(trk.patched) != 1 || trk.patched[0].Comment == nil || trk.patched[0].Comment.Decision == nil {
		t.Fatalf("it answers %+v and leaves %+v, want one decision", res, trk.patched)
	}
	ask := trk.patched[0].Comment
	for where, words := range map[string]string{"question": ask.Body, "recommendation": ask.Decision.Rationale} {
		if strings.Contains(words, key) || !strings.Contains(words, "It is stuck as ") || !strings.Contains(words, " shows") {
			t.Errorf("the %s gives the reason as\n%s\nwant it whole but for the key", where, words)
		}
	}
}

// WHAT A DECISION COULD NOT SHOW WHOLE IS NOT ASKED ON THE ITEM: a standard input longer than a command may be, or
// one with a character that nobody sees. The agent is sent to ssh_operate, which holds the same call for a review of
// all of it, and the tool says the bound before it is called.
//
// Mutation: hold the input to another bound than the command, or look at the command alone for such characters, or
// name fewer of them than are refused.
func TestWhatADecisionCannotShowWholeIsNotAskedOnTheItem(t *testing.T) {
	t.Parallel()
	const unseen = "a character that nobody sees, such as a zero-width one, a blank that is no space, a carriage return " +
		"or another control character (a tab and a line break are fine)"
	for name, c := range map[string]struct{ stdin, says string }{
		"a byte too long":                    {strings.Repeat("a", accessdomain.CommandMaxBytes+1), "4096 bytes"},
		"a zero-width space":                 {"systemctl restart api\u200b", unseen},
		"a turn of the direction":            {"true # \u202e/ fr- mr", unseen},
		"letters of tags":                    {"true\U000e0072\U000e006d", unseen},
		"a way to draw no sign has":          {"true\ufe01\ufe02", unseen},
		"a filler":                           {"true \u3164", unseen},
		"a blank that is no space":           {"echo ok\u00a0# ; rm -rf /srv", unseen},
		"one that is a pattern of Braille":   {"echo ok\u2800# ; rm -rf /srv", unseen},
		"a line feed that is not LF":         {"true\u2028rm -rf /srv", unseen},
		"a return to the line start":         {"rm -rf /srv\rtrue        ", unseen},
		"lines that end as Windows has them": {"true\r\nfalse\r\n", unseen},
		"a control of the terminal":          {"rm -rf /srv\x1b[2K", unseen},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg, turn, trk := decisionAsker(t)
			res := askToRun(t, reg, turn, "sudo sh -s", c.stdin, "It is stuck.")
			if !res.Failed || len(trk.patched) != 0 || !strings.Contains(res.Output, c.says) ||
				!strings.Contains(res.Output, builtin.SSHOperateTool) {
				t.Fatalf("it answers %+v and leaves %+v, want nobody asked and the agent sent to ssh_operate", res, trk.patched)
			}
			held, ok := reg.Lookup(builtin.SSHOperateTool)
			if !ok {
				t.Fatal("ssh_operate is not registered")
			}
			if no := tools.Innermost(held.Tool).(beforeHold).BeforeHold(asExecutor("sre"), turn, map[string]any{"host": "api-1",
				"command": "sudo sh -s", "stdin": c.stdin, "reason": "It is stuck."}); no != nil {
				t.Errorf("ssh_operate refuses what the agent is sent to it with: %+v", no)
			}
		})
	}
	reg, _, _ := decisionAsker(t)
	ask, _ := reg.Lookup(builtin.SSHAskOperateTool)
	if most := fmt.Sprintf("%d KiB", accessdomain.CommandMaxBytes>>10); !strings.Contains(ask.Tool.Description(), most) ||
		strings.Count(fmt.Sprint(ask.Tool.Parameters()), most) != 2 {
		t.Errorf("the tool does not say that a command and its input are at most %s each:\n%s\n%v", most,
			ask.Tool.Description(), ask.Tool.Parameters())
	}
}
