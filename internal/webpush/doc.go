// Package webpush sends one encrypted message to one browser, through the push
// service that browser chose: Web Push as the IETF and the W3C define it
// (RFC 8030, RFC 8291, RFC 8292 and the Push API), on the standard library.
//
// A browser that agrees to be told hands the dashboard a [Subscription]: an
// address at its maker's push service (Google's, Apple's, Mozilla's,
// Microsoft's), and two keys. No account with any of them is needed, and no key
// of theirs is held: the engine proves who it is with a key of its own ([Key]),
// which the browser bound the subscription to, so an address that leaked is no
// use to anybody else.
//
// # What a push service learns
//
// That this engine sent this device a message now, and the address of the
// dashboard ([Options.Contact]), which the standard asks for so the service can
// reach whoever sends. Never what the message says: it is encrypted to keys only
// that browser holds ([seal]). Never how much it says: every message is padded
// to one size ([MaxPayloadBytes]). Never what it is about, or that two devices
// belong to one person: the topic that lets a later message replace an earlier
// one is a keyed digest over the device's own address ([Key.topic]).
//
// # What an answer means
//
// [Sender.Send] makes one attempt and says what became of it ([Outcome]).
// Whether to try again, when, and for how long the message is still worth
// sending belong to the caller, who knows what the message is about. A
// [Gone] subscription is over for good (the browser dropped it, or the person
// turned notifications off there), unless it was made seconds ago: Google's
// service may not know it yet, and answers alike of both.
//
// # Where it may go
//
// The address is one a browser named, so a request goes out on the guarded
// client ([httpx.Guarded], ADR-0072): https on its own port, a public address,
// and no redirect followed. There is no list of known push services: the
// standard makes the address opaque, and a list would refuse the next browser.
package webpush
