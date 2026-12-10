// Package httprelay carries one HTTP exchange from the node that received it to
// the process that holds what answers it, over the queue's ephemeral request
// and reply.
//
// # What it is for
//
// Some requests can be answered by one process only, because what answers them
// is live state in that process rather than fleet state any node can read: a
// detached run's tool session is the seat's live tool surface, in the process
// holding the seat (internal/api/mcpbridge). The request still arrives wherever
// the network put it — a load balancer in front of several nodes, or the node a
// box was launched from after its seat moved to a peer. This package hands the
// whole exchange to the holder and streams its answer back, so the node that
// received the request answers it exactly as the holder would have, an event
// stream included.
//
// # Over the broker, never a proxy to the holder's address
//
// The nodes of a fleet have no HTTP address for each other, and several have
// none at all: a node without the ingress role serves its probes and nothing
// else, and a satellite at the edge of a network accepts no inbound connection.
// What reaches every node is the broker — the fabric the estate router, the
// steer channel and the memory read already ride — so an exchange goes there.
// A reverse proxy would need an address per node that every other node can
// dial, which is a deployment fact nothing records and many deployments do not
// have.
//
// # The shape of one exchange
//
// The node that received the request (the ENTRY) first serves a subject of the
// exchange's own, then sends the request to the holder's node subject (OPEN).
// The holder decides whether it holds what the request needs ([Verdict]), runs
// the request through its own handler, and PUSHES the response back as frames
// on the exchange's subject: the status and header once, then the body as it is
// written, each frame acknowledged after the entry has written it to its
// client. A frame is pushed again until it is acknowledged, and the entry
// writes each sequence number once, so a lost frame or a lost acknowledgement
// costs a repeat and never a gap or a duplicate.
//
// STOP AND WAIT, deliberately. One frame is in flight per exchange, and the
// next is sent only once the entry's client has taken the last: that is the
// back-pressure that keeps a large answer from sitting whole in either process,
// and the holder's handler blocks on its own writes once a frame's worth is
// waiting. The cost is a broker round trip per frame, which an event stream's
// sparse, small events never notice.
//
// A SUBJECT PER EXCHANGE, because a registration answers at most the bound it
// is served with at once — [queue.ConcurrentAnswers], for work done now — and
// an event stream lives for as long as its run. A stream's frames answered on
// one registration per node would hold one of its slots for hours each, and
// the sixty-fifth stream would wait behind them. The holder's node subject
// carries only OPEN and CLOSE, which are answered at once.
//
// # Both sides know when the other has gone
//
// A holder whose response has nothing new to say pushes an empty frame every
// [Heartbeat], so an idle event stream is still a conversation: an entry that
// hears nothing for [Idle] treats the holder as gone and ends its response —
// abruptly where the status has been written, so the client sees a broken
// stream rather than a complete one that was cut. A holder whose frames go
// unacknowledged for [Idle] treats the entry as gone and cancels the exchange's
// request. An entry whose client hangs up sends CLOSE, and the holder cancels
// at once; so does an entry whose OPEN went unanswered, since the holder may
// have started the exchange all the same, and a CLOSE that overtakes its OPEN
// keeps the request from starting at all.
//
// EACH SIDE TRIES AGAIN AT MOST ONCE A ROUND TRIP: a holder pushing a frame
// until it is acknowledged or [Idle] ends the exchange, and an entry sending
// its OPEN until it is answered or its [openTries] are spent. A try not
// answered — empty, refused, or with a reply that does not open — returns only
// once its round trip has passed, because an ask to a side that is gone comes
// back at once with nothing, as both queue backends answer a subject nobody
// serves. Tried again at once, a frame would go as fast as the broker carries
// it, on every exchange whose entry left without its CLOSE arriving, and an
// entry would spend its tries in microseconds, then report that the holder had
// answered none in their whole span. A try still ends at once on what it waits
// for — an acknowledgement, a believed reply, or the exchange's first frame,
// which answers an OPEN as surely — and when its exchange ends; and a push
// whose entry holds the acknowledgement until its client has the frame has
// spent its round trip by the time it comes back, so neither a healthy
// exchange nor a slow reader waits for this. A CLOSE is sent once, with
// nothing after it to pace, so it waits up to a round trip for its reply and
// no longer.
//
// A CALLER CAN STOP WAITING FOR THE HOLDER ([Relay.Forward]'s giveUp): a node
// that is stopping, or a wait whose own bound has passed. No OPEN goes out
// after the ask under way and none is waited out, so the tries end as their
// running out does, [Unanswered] with the CLOSE sent; but that ask is answered
// as it comes, and the holder is asked once even by a caller that stopped
// waiting before it began. A holder that is there answers at once and serves
// the request, which turned away unasked would fail its client for nothing:
// what is given up is the wait for a holder that does not answer, up to its
// [openTries] round trips. Nothing is given up once the holder has answered or
// pushed a frame: its request runs for as long as its client keeps it.
//
// An OPEN repeated after a lost or late reply names the same exchange, so the
// holder answers it as it answered the first, admitting and starting nothing
// twice: a copy that arrives while the first is still being admitted waits for
// the first's verdict, as long as its entry reads the reply.
//
// # Every message is signed
//
// The broker authenticates nothing (ADR-0031), and both directions are
// instructions: OPEN has the holder run a request as whoever its credential
// names, and a frame is written to a client as the holder's answer. So both
// ride a [signedask.Channel] under the fleet's keyring, each request bound to
// an id and a deadline, each acknowledgement bound to the frame it answers.
//
// NEITHER KEEPS AN ID PAST A RESTART (internal/signedask's "A restart
// forgets, so a write names the process it is for"), because no replay of
// either outlives the process it reached: an OPEN names the holder's incarnation, new at every boot, so a
// restarted holder answers [Elsewhere] and runs nothing, and a frame goes to
// one exchange's subject, which nobody serves once its entry restarts. A
// wider admission window changes neither.
//
// A relay's name scopes its two channels, `<name>.open` and `<name>.frame`, so
// two relays never share a signing domain. [New] and [Relay.Domains] build them
// in one place, which is how the engine's channel gate holds every domain a
// relay signs under.
package httprelay
