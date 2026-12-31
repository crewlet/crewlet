// Package pushdevice is the browsers a person is told on: which of them take
// push notifications (internal/webpush) of what waits on the person
// (internal/personpush), who turned each on, and when each is over.
//
// # A device outlives its session's deadlines, and nothing else
//
// A sign-in runs out after a week, or half a day unused (the defaults), so a
// phone told only while it is signed in would be told nothing most mornings. A
// device therefore stays on once its session has run out, and ends with
// everything that ends a session sooner: signed out there, signed out
// everywhere, a changed password, a reset second factor, the person suspended
// or removed, every session of the company ended.
//
// Nothing has to find a person's devices for that. The record keeps what the
// session's bearer stated, and [Devices] puts it through the table a cookie goes
// through (session.Standing), its deadlines aside, against this node's identity
// rows. A session's row is kept a week past its end (iamdomain.SessionRowGrace)
// and the sweep runs every quarter of an hour, so a sign-out is seen before its
// row goes; a row that is gone is a session that ran out. A node that cannot say
// (it is behind, its rows cannot be read) ends nothing.
//
// That table believes what the bearer stated, which whoever has a key of the
// fleet's can write. So the record keeps which key signed it as well, and the
// device ends once everybody is signed out with another: also one that was turned
// on, under the company's newest number, on a node that hadn't heard of that key
// yet.
//
// Because a device outlives the session, turning one on asks a fresh proof of
// who the person is, as minting a token does: a stolen cookie must not leave
// behind something that goes on telling its thief what the company says.
//
// # One browser, one person
//
// The record's id is a digest of the browser's address at its push service, so a
// browser has one record whoever uses it. The next person to turn notifications
// on there takes it over, and nobody is shown somebody else's.
//
// # The browser states, the engine keeps
//
// Only the browser knows whether it still takes messages, so the dashboard
// states its subscription at every load ([Devices.Keep]), and the engine answers
// whether it is still on. A confirmation moves the device to the session it came
// from. A record the engine lost comes back with it where the person has just
// signed in; without a fresh proof the browser is told it is off and why, so the
// person can be told too. A browser its push service gave a new address is a new
// device by the same rule: all that could show it is the old one lies beside the
// cookie a thief took. A device its person removed from another one stays
// removed, whatever its browser states and whatever ends their sessions, until
// they turn it on there again.
//
// Turning one on ([Devices.TurnOn]) sends a first message at once. It is the
// only proof that messages arrive, and a push service that refuses the browser
// says so while the person is still looking. One that has no such browser may not
// have heard of it YET, so that is believed only of a device added a while ago
// ([knownWithin]): a press asks again until then, and a later message waits.
//
// # A message goes only where this node can vouch
//
// [Devices.Tell] asks the same table as each message goes, and there a node that
// cannot say sends nothing: a sign-out must stop the messages at once, and one
// held back a moment is only late. What the push service then answers decides
// what follows. One that no longer has the subscription ends the device. One
// that cannot answer is left alone for a while, and so is a device it asks to
// slow down for, so that an outage costs one attempt a minute and not one for
// every message. One that will not take the company's TOKEN ends nothing: a node
// whose clock is hours off is refused by every service, for every device.
//
// # What is kept, and where
//
// A record of the coordination store (coord.PushDevices). The address, its two
// keys and the browser's own description are sealed under the fleet keyring,
// bound to the device and its person, since the three together identify a
// person's device; the sweep seals each again under the active key, so a key can
// be retired. The company's own push key ([SecretName]) is minted once, on first
// use. Losing it loses no more than the devices made for it, which are over and
// come back as their browsers do.
package pushdevice
