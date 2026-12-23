// Package pushduty tells the company's people, on the devices they turned
// notifications on in, what has come to wait on them.
//
// # Looked at, never queued
//
// Nothing is sent off when something happens. One node of the fleet, the holder
// of the duty's lease, looks every [Tick] at what waits on each person who has a
// device ([personpush]), read as they would read it, and tells them what is new.
// So a thing settled before its person was told of it is never told, whoever
// writes a comment or raises an alarm knows nothing of phones, and a node that
// stops loses nothing: the next holder reads the same rows (ADR-3320).
//
// # What is news
//
// A thing is news once, and again each time it has something new to say: a
// room's next message, a limit raised and spent again. It is not news
//
//   - where its person has seen it, by having used a dashboard, on any node, for
//     a minute since it came ([presence.People]);
//   - where it waited before they turned notifications on;
//   - where none of their devices takes its group, so that a switch turned on
//     later tells what comes from then on;
//   - a week after it came, which is how long an outage or a do-not-disturb may
//     last before anything goes untold.
//
// WHILE THEY ARE USING A DASHBOARD, or have asked in chat not to be disturbed,
// nothing is told and nothing given up: what still waits when that ends is news
// then.
//
// When a thing came is what it says of itself where it does ([personpush.Item]),
// and otherwise the first look that had it. WHAT THEY HAVE SEEN is judged by no
// earlier an instant than the last look that did not have it: a row a node
// applied late was on no screen until then.
//
// # What is kept
//
// What each person was told, or need not be, is a record of the coordination
// store ([coord.PushTold]): a digest of each thing, and its instant or its mark,
// for as long as it waits and a little after. The record is written once the
// messages have gone. A holder that stops in between has one told again, which
// takes the place of the first on the device; written before, it would be lost.
//
// The holder remembers the rest: when each thing came, and which device could
// not be reached. A thing is told once any device has taken it, and the others
// are owed it for as long as this holder runs; where none could be reached it is
// news still, to whoever holds the lease.
//
// # How it is told
//
// One message for each thing, which takes the place of the last about it. More
// than three of a group at one look are one message that names the newest, and a
// device takes five of a group in ten minutes: what comes past that is told
// together once there is room. Three switches decide what a device takes
// ([personpush.Group]); how a message is sealed, sent and answered is the
// devices' ([pushdevice.Devices.Tell]).
//
// A device whose browser has not opened the dashboard for nearly as long as ends
// it is told so itself: somebody who reads notifications off a locked phone, and
// answers on a laptop, would otherwise hear nothing more one day and never know
// why.
package pushduty
