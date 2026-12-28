package jsapi

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// EVERY ANSWER TO A LEADER'S QUESTION.
//
// A question only a leader answers is refused by any member that thinks its group has none.
// One whose copy stopped while it led thinks so until it restarts, with a leader there, and
// where the question is put through it, its refusal comes before the leader's answer
// (crewlet/crewlet#4008). The asker's server passes on the FIRST answer alone: the account's
// `$JS.API.>` is served as one answer a question.
//
// So a member serves the leader's questions on a subject of the engine's own as well, with
// every answer passed on ([ServeEveryAnswer]), and [heard] reads past a refusal.

// everyAnswer is what the subjects [ServeEveryAnswer] serves begin with, in place of the
// account's own [accountPrefix].
const everyAnswer = "$CREWLET.API."

// leadersQuestions are the questions served so, as the account's own API names them.
var leadersQuestions = [...]string{
	server.JSApiMsgGet, server.JSApiStreamInfo, server.JSApiMsgDelete, server.JSApiStreamPurge,
	server.JSApiStreams, server.JSApiConsumers, server.JSApiConsumerList,
}

// ServeEveryAnswer has ns, a member that has started, serve its global account the leader's
// questions with every answer passed on. A leaf of it is served too, across the link.
//
// NOBODY REACHES MORE BY IT: it is the global account's import of the system account's API,
// as the server's own `$JS.API.>` is, so whoever can publish here could ask there.
func ServeEveryAnswer(ns *server.Server) error {
	system := ns.SystemAccount()
	if system == nil {
		return errors.New("jsapi: the server has no system account to serve its JetStream API from")
	}
	for _, question := range leadersQuestions {
		if err := system.AddServiceExportWithResponse(question, server.Streamed, nil); err != nil {
			return fmt.Errorf("jsapi: serve every answer to %s: %w", question, err)
		}
		own := everyAnswer + strings.TrimPrefix(question, accountPrefix)
		if err := ns.GlobalAccount().AddServiceImport(system, own, question); err != nil {
			return fmt.Errorf("jsapi: serve every answer to %s: %w", question, err)
		}
	}
	return nil
}

// withEveryAnswer is where a question put on subject is served with every answer passed on:
// by the embedded fleet's members alone, never by somebody else's cluster.
func withEveryAnswer(subject string) (string, bool) {
	question, ours := strings.CutPrefix(subject, "$JS."+Domain+".API.")
	return everyAnswer + question, ours
}

// heard is what read makes of the leader's answer to one question. An answer that names no
// leader ([jsprovision.Leaderless]) comes back as [jsprovision.StillAsked], and the question
// stays out for the next.
//
// WHERE NO MEMBER SERVES IT SO, the question is put on subject itself, whose first answer is
// all there is: an external cluster, and a leaf whose member is starting or runs another build.
func heard[T any](ctx context.Context, conn requester, subject string, req []byte,
	read func(*nats.Msg) (T, error)) (T, error) {

	if nc, ok := conn.(*nats.Conn); ok {
		if every, served := withEveryAnswer(subject); served {
			v, err := listen(ctx, nc, every, req, read)
			if !errors.Is(err, nats.ErrNoResponders) {
				return v, err
			}
		}
	}
	reply, err := conn.RequestWithContext(ctx, subject, req)
	if err != nil {
		var none T
		return none, err
	}
	return read(reply)
}

// listen puts req on subject and reads its answers until one is no refusal for want of a
// leader. ON AN INBOX NOBODY ELSE LISTENS ON, so never one under the client's shared inbox
// ([nats.Conn.NewRespInbox]), which is listened on for as long as the client is up: the server
// keeps a question's return path until nobody listens for it, and an answer heard by two
// comes in twice.
func listen[T any](ctx context.Context, nc *nats.Conn, subject string, req []byte,
	read func(*nats.Msg) (T, error)) (T, error) {

	var none T
	inbox := nc.NewInbox()
	answers, err := nc.SubscribeSync(inbox)
	if err != nil {
		return none, err
	}
	var next func() (T, error)
	next = func() (T, error) {
		v := none
		reply, err := answers.NextMsgWithContext(ctx)
		if err == nil {
			v, err = read(reply)
		}
		if jsprovision.Leaderless(err) {
			return v, &jsprovision.StillAsked[T]{Err: err, Next: next}
		}
		_ = answers.Unsubscribe() // Fails only on a connection that is gone, and the inbox with it.
		return v, err
	}
	if err := nc.PublishRequest(subject, inbox, req); err != nil {
		_ = answers.Unsubscribe()
		return none, err
	}
	return next()
}
