// Package deliver reads one webhook delivery by a module's definition: whether
// the vendor sent it, whether it only tries the address, and what it says and
// to whom. It is given bytes and answers with values. It sends nothing, keeps
// nothing and knows no app by name, so each rule here is tested with bytes.
//
// # The order is the caller's, and there is one
//
//  1. [Delivery.Doc] decodes the message. Decoding persists nothing, and it
//     comes first only for a definition with an unsigned handshake.
//  2. [Handshake] answers a delivery that tries the address.
//  3. [Verify] proves the raw bytes. Nothing is stored, queued or shown before.
//  4. [Read] says which event it is, and [Reading.Wakes] whom it wakes.
//
// # One event, a copy at each address
//
// Where each agent is an app of its own at the vendor, every agent's address may be sent
// a copy of one event, and the company's one more. A copy at an agent's address wakes that
// agent alone, where the event names it, and the company's wakes those it names who have
// no address of their own. So nobody is woken twice, and no copy has to know of another:
// they come in any order, to any node. The price is that an agent hears nothing of what
// the vendor does not send to its own address, since the company's copy can't tell. An
// event only the company is sent says so in the file ([module.Event].Address), and wakes
// everybody it names.
//
// # A credential is not part of the message
//
// Where the proof is a token, the header or query value that carries it is the
// secret itself. [Delivery.Doc] therefore has no such value, so no event can
// show one, and [Delivery.Public] is the request as it may be written down.
//
// # A message two readers could read differently is refused
//
// A key written twice in one object means one thing to a reader that takes the
// first and another to one that takes the last. The signature covers both, so
// it settles nothing, and such a message is refused ([ErrMalformed]).
package deliver
