package smtptalk

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"testing/synctest"
)

// TestGreetSaysHelloAndLeaves: a server hears who we are and goodbye, and never of a
// message. What it answers is what a delivery would have come to.
func TestGreetSaysHelloAndLeaves(t *testing.T) {
	for name, test := range map[string]struct {
		script []string
		want   Result
	}{
		"a server that would go on": {[]string{"S: 220 hi", "C: EHLO crewlet.example", "S: 250-here", "S: 250 STARTTLS", "C: QUIT"},
			Result{Outcome: Greeted, Step: StepHello, Code: 250, Text: "here STARTTLS"}},
		"an old one": {[]string{"S: 220 hi", "C: EHLO crewlet.example", "S: 502 what", "C: HELO crewlet.example", "S: 250 here", "C: QUIT"},
			Result{Outcome: Greeted, Step: StepHello, Code: 250, Text: "here"}},
		"one that knows us": {[]string{"S: 554 5.7.1 your address is on a list", "C: QUIT"},
			Result{Outcome: Refused, Step: StepGreeting, Code: 554, Enhanced: "5.7.1", Text: "your address is on a list"}},
		"one that dislikes our name": {[]string{"S: 220 hi", "C: EHLO crewlet.example", "S: 550 no", "C: HELO crewlet.example", "S: 550 no", "C: QUIT"},
			Result{Outcome: Refused, Step: StepHello, Code: 550, Text: "no"}},
		"one that is busy": {[]string{"S: 421 4.3.2 later", "C: QUIT"}, Result{Outcome: Later, Step: StepGreeting, Code: 421, Enhanced: "4.3.2", Text: "later"}},
		"one that leaves":  {[]string{"S: END"}, Result{Outcome: Later, Step: StepGreeting}},
		"no mail server":   {[]string{"S: HTTP/1.1 400 Bad Request"}, Result{Outcome: Later, Step: StepGreeting}},
	} {
		t.Run(name, func(t *testing.T) {
			got := respondTo(t, func(ctx context.Context, conn net.Conn) (Result, error) { return Greet(ctx, conn, "crewlet.example") }, test.script...)
			if got != test.want {
				t.Errorf("Greet gives %+v, want %+v", got, test.want)
			}
		})
	}

	synctest.Test(t, func(t *testing.T) {
		quiet := visiting(t, func(ctx context.Context, conn net.Conn) (Result, error) { return Greet(ctx, conn, "crewlet.example") })
		quiet.lines("220 hi")
		<-quiet.done
		if want := (Result{Outcome: Later, Step: StepHello}); quiet.result != want || quiet.err != nil || quiet.took != commandTime {
			t.Errorf("a server that falls silent gives %+v and %v after %v, want %+v after %v", quiet.result, quiet.err, quiet.took, want, commandTime)
		}

		named := visiting(t, func(ctx context.Context, conn net.Conn) (Result, error) { return Greet(ctx, conn, "a.example\r\nRSET") })
		named.lines("220 hi")
		<-named.done
		if !errors.Is(named.err, ErrUnfit) || named.result != (Result{}) {
			t.Errorf("with a name of two lines Greet gives %+v and %v, want an error", named.result, named.err)
		}
		named.exactly(nil)
	})
}

// TestAResultThatNoTalkCanEndIn is what somebody who got into the process that talks could
// say: an outcome that its own answer speaks against.
func TestAResultThatNoTalkCanEndIn(t *testing.T) {
	for _, r := range []Result{
		{},
		{Outcome: Delivered},
		{Outcome: "taken", Step: StepMessage, Code: 250},
		{Outcome: Later, Step: "quit"},
		{Outcome: Delivered, Step: StepMessage},
		{Outcome: Delivered, Step: StepMessage, Code: 251},
		{Outcome: Delivered, Step: StepRcpt, Code: 250},
		{Outcome: Unsure, Step: StepData},
		{Outcome: Unsure, Step: StepMessage, Code: 250},
		{Outcome: Unsure, Step: StepMessage, Code: 451},
		{Outcome: Refused, Step: StepRcpt},
		{Outcome: Refused, Step: StepRcpt, Code: 450},
		{Outcome: Refused, Step: StepEncrypt, Code: 554},
		{Outcome: Greeted, Step: StepGreeting, Code: 220},
		{Outcome: Greeted, Step: StepHello, Code: 550},
		{Outcome: Greeted, Step: StepHello, Code: 250, Encrypted: true},
		{Outcome: Later, Step: StepMail, Code: 250},
		{Outcome: Later, Step: StepMail, Code: 550},
		{Outcome: Later, Step: StepEncrypt, Code: 454},
		{Outcome: Later, Step: StepData, Code: 354},
		{Outcome: Later, Step: StepMessage, Code: 354},
		{Outcome: Later, Step: StepMessage, Code: 250},
		{Outcome: Later, Step: StepRcpt, Code: 199},
		{Outcome: Later, Step: StepRcpt, Code: -451},
		{Outcome: Later, Step: StepRcpt, Code: 600},
		{Outcome: Later, Step: StepRcpt, Text: "words of nobody"},
		{Outcome: Later, Step: StepRcpt, Enhanced: "4.0.0"},
		{Outcome: Later, Step: StepRcpt, Code: 450, Enhanced: "5.1.1"},
		{Outcome: Later, Step: StepRcpt, Code: 450, Enhanced: "4.1.1 and more"},
		{Outcome: Later, Step: StepRcpt, Code: 450, Text: "two\r\nlines"},
		{Outcome: Later, Step: StepRcpt, Code: 450, Text: strings.Repeat("x", 501)},
		{Outcome: Later, Step: StepGreeting, Encrypted: true},
		{Outcome: Later, Step: StepRcpt, EncryptionFailed: true},
		{Outcome: Later, Step: StepEncrypt, Code: 421, EncryptionFailed: true},
	} {
		if r.Valid() {
			t.Errorf("%+v is a result", r)
		}
	}
	for _, r := range []Result{
		{Outcome: Later, Step: StepRcpt, Code: 450, Enhanced: "4.1.1", Text: strings.Repeat("x", 500), Encrypted: true},
		{Outcome: Later, Step: StepEncrypt, EncryptionFailed: true},
		{Outcome: Later, Step: StepHello, Encrypted: true, EncryptionFailed: true},
		{Outcome: Later, Step: StepEncrypt, Code: 421},
		{Outcome: Unsure, Step: StepMessage, Code: 354},
	} {
		if !r.Valid() {
			t.Errorf("%+v is no result", r)
		}
	}
}
