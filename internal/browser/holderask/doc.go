// Package holderask asks the node holding a seat on one of the browser's
// signed channels (internal/signedask): the one loop every such ask goes
// through, generic over the channel's request and reply, so each channel's
// package asks without importing another's and the loop is written once
// (ADR-0008). internal/browser/screen's view channel and
// internal/browser/control's input channel are its instances.
//
// # The holder the seat's lease names
//
// An ask reads the seat's lease ([coord.Holder]: the store's word, never this
// node's clock) and asks the incarnation it names, on that node's own subject
// of the channel, the request naming that incarnation ([Binding]), so only the
// holder's node verifies it and only that process answers for the seat. A
// lease that cannot be read asks nobody and is logged, and a seat nobody holds
// asks nobody: either is heard as nobody, for the channel's caller to show.
//
// # Only a reply bound to the ask, from the incarnation named
//
// Each reply is judged as it arrives (signedask's OpenReply), since the broker
// names no sender: one not the fleet's, under a key this node does not hold,
// or bound to another request is logged and passed over while the ask goes
// on; one the fleet signed for this ask that this build cannot decode is a
// newer build's, and ends the ask, nothing later replacing it. Another process
// of the holder's node can serve its subject for a moment, as it restarts, so
// its answer is kept only where the incarnation named says nothing. A reply in
// another version than the one this build speaks on the channel is read as
// another build's ([Reply.Foreign]), never as this build's shape, whatever it
// says: its members may mean something else.
//
// # One budget, carried
//
// The channel's budget bounds the whole ask: the lease's read, each request
// and a move followed. A request carries what is left of it as its asker's
// wait (signedask.WaitMS), which its holder counts from the request's arrival,
// and the budget's end as its deadline; with nothing left it is not sent, and
// the holder is silent to the ask. A holder answering moved is followed where
// the lease, read again, names another incarnation, within what is left; one
// named again keeps its moved, so a seat between nodes is never asked in a
// loop. An error is the asker's context ending: a holder that is silent, has
// moved or is of another build is an answer for the caller to show.
//
// # What each channel gives
//
// A channel gives its wire, the version its requests are sent in, the subject
// a node answers it on, its budget, and the names its ask's lines are logged
// under, with its own package's logger so they carry that package's component
// ([Options]). The loop binds its request to each holder it asks
// ([Request.Bound]), and reads its reply in the three words every holder's
// channel answers alike ([Moved], [Undeclared], [Invalid]), which each
// channel's own list of answers declares as these; every other answer is the
// channel's, handed back as heard. A copy of the loop in each channel's
// package would be a second place for every judgment above to drift.
//
// This package's suite holds every judgment above over a channel of its own;
// what a channel's messages tell the loop ([Request.About], [Request.Bound],
// [Reply.Said], [Reply.Foreign]) is that channel's suite's to hold.
package holderask
