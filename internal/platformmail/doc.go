// Package platformmail hands the engine's own mail to a mail hook the operator
// runs (ADR-0189). The engine speaks no SMTP, holds no mail credential and
// writes no mail: it sends the hook a template's name and the template's
// fields, signed, and the hook renders and sends the mail. Off unless Tier A
// sets `platform_mail`; then an invitation's link is mailed to the person
// invited, and still shown once to whoever issued it. docs/guides/platform-mail.md
// is the wire contract an operator's hook implements.
//
// # Template only
//
// A Mail is a template and exactly the fields that template declares, each
// held to the hook's own rule before it is queued (Mail.Check): names are
// plain text, a link is https on the default port and is built on
// `api.external_url`, an expiry is UTC and within thirty days. A mail the hook
// would refuse is refused here instead (ErrRefused), where the person issuing
// it is still there to be told, rather than dropped by the hook after they
// left. There is no free-text field, so nothing the engine holds reaches a
// mail unless a template names it.
//
// # An outage delays mail and never loses it
//
// A mail is queued in the coordination store (coord.PlatformMails), the
// fleet's durable KV on every topology, sealed under the fleet keyring and
// bound to its key, so the queue holds no address or link in the clear. The
// node that queued it makes the first attempt at once; every node that runs
// workers sweeps the queue and retries what is due, five seconds doubling to
// five minutes, or the hook's Retry-After where that is longer. An attempt
// is claimed by a compare-and-set on the record's version, so of the nodes
// that find one mail due, one sends; a claim holds peers off for twice an
// attempt's bound, and a node that dies holding one hands it on when the hold
// lapses. Every attempt carries the same idempotency key, so a mail sent
// twice (a claim lapsed mid-attempt, a settle that did not land) is one mail
// at the hook. Every attempt is signed when it is sent, with the key the node
// holds then, since the hook refuses a signature five minutes old.
//
// A mail leaves the queue when the hook takes it (202, 200), refuses it (400,
// 401, 413, 415, 422: sending it again changes nothing) or its deadline
// passes: an invitation's is its link's expiry, after which the mail would
// only mislead. Every other answer, and no answer, is retried, a status the
// contract does not name included, so a hook that is down, moved or
// misconfigured is fixed without losing what waited for it. The queue holds
// at most MaxQueued; past it a mail is not queued and its link is shown to
// whoever made it, as it is with platform mail off.
//
// # What is mailed
//
// Only invitations, the hook's one template. A password link (a created
// person's first, a reset) has no template, so it stays a link its issuer
// hands over.
package platformmail
