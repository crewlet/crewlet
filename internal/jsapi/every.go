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
// every answer passed on ([ServeEveryAnswer]), and a question refused on the API's own
// subject is put there next ([heard]).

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

// heard is what read makes of the leader's answer to one question, put on the API's own
// subject: a fleet whose copies are all written pays nothing for one that stopped.
//
// AN ANSWER THAT NAMES NO LEADER ([jsprovision.Leaderless]), an error or an info that has
// none, comes back as [jsprovision.StillAsked]: the question goes on where every answer comes
// back. WHERE NO MEMBER SERVES IT SO, the refusal stands: an external cluster, and a leaf whose
// member is starting or runs another build.
func heard[T any](ctx context.Context, conn requester, subject string, req []byte,
	read func(*nats.Msg) (T, error)) (T, error) {

	var v T
	reply, err := conn.RequestWithContext(ctx, subject, req)
	if err == nil {
		v, err = read(reply)
	}
	every, served := withEveryAnswer(subject)
	nc, ok := conn.(*nats.Conn)
	if !jsprovision.Leaderless(err) || !served || !ok {
		return v, err
	}
	return v, &jsprovision.StillAsked[T]{Err: err, Next: func() (T, error) {
		return listen(ctx, nc, every, req, read, err)
	}}
}

// listen puts req on subject and reads its answers until one is no refusal for want of a
// leader; refused is what it answers where nobody serves subject.
//
// NOTHING IS SENT FOR A CALLER THAT HAS LEFT, which a publish doesn't look at: a removal made
// then is one its caller was told had not been asked for.
func listen[T any](ctx context.Context, nc *nats.Conn, subject string, req []byte,
	read func(*nats.Msg) (T, error), refused error) (T, error) {

	var none T
	inbox, answer, stop, err := openInbox(nc)
	if err != nil {
		return none, err
	}
	if err = ctx.Err(); err == nil {
		err = nc.PublishRequest(subject, inbox, req)
	}
	if err != nil {
		stop()
		return none, err
	}
	var next func() (T, error)
	next = func() (T, error) {
		reply, lost := answer(ctx)
		if lost != nil {
			stop()
			return none, lost
		}
		if len(reply.Data) == 0 && reply.Header.Get(statusHeader) == statusNoResponders {
			stop()
			return none, refused
		}
		v, why := read(reply)
		if jsprovision.Leaderless(why) {
			return v, &jsprovision.StillAsked[T]{Err: why, Next: next}
		}
		stop()
		return v, why
	}
	return next()
}

// openInbox is an inbox, the next message that came there, and how to stop listening.
//
// NOBODY ELSE LISTENS ON IT, so it is none under the client's shared one
// (Conn.NewRespInbox), which is listened on for as long as the client is up: every message
// would cross the connection for that one too, and the server keeps a question's return path
// until nobody listens for it.
//
// AND NO ROOM IS MADE AHEAD, as Conn.SubscribeSync does for 64 Ki messages, half a MiB of
// heap each time: what came and was not taken waits in the client's own list, which a pass's
// flow control bounds, and the members that can answer one question.
func openInbox(nc *nats.Conn) (inbox string, next func(context.Context) (*nats.Msg, error), stop func(), err error) {
	came, over, closed := make(chan *nats.Msg), make(chan struct{}), make(chan struct{})
	sub, err := nc.Subscribe(nc.NewInbox(), func(msg *nats.Msg) {
		select {
		case came <- msg:
		case <-over:
		}
	})
	if err != nil {
		return "", nil, nil, err
	}
	sub.SetClosedHandler(func(string) { close(closed) })
	next = func(ctx context.Context) (*nats.Msg, error) {
		if err := ctx.Err(); err != nil { // Before what has come: the caller left.
			return nil, err
		}
		select {
		case msg := <-came:
			return msg, nil
		case <-closed:
			return nil, nats.ErrConnectionClosed
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	stop = func() {
		close(over)
		_ = sub.Unsubscribe() // Fails only on a connection that is gone.
	}
	return sub.Subject, next, stop, nil
}
