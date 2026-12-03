# ADR-0189: An engine hands its own mail to a signed hook and sends none itself

- **Status:** accepted
- **Authority:** `internal/platformmail`
- **Enforced-by:**
  - `internal/platformmail.TestTheSignatureMatchesTheContractsVectors`
  - `internal/platformmail.TestAnInvitationRendersOnlyItsTemplatesFields`
  - `internal/platformmail.TestAMailCarriesOnlyADeclaredTemplateAndItsFields`
  - `internal/platformmail.TestAMailTheHookWouldRefuseIsRefusedHere`
  - `internal/platformmail.TestAnOutageDelaysMailAndNeverLosesIt`
  - `internal/platformmail.TestARefusedMailIsDroppedAndNeverRetried`
  - `internal/platformmail.TestAMailPastItsDeadlineIsDroppedUnsent`
  - `internal/platformmail.TestEachAttemptIsSentByOneNode`
  - `internal/platformmail.TestTheQueueHoldsTheMailSealedToItsKey`
  - `internal/api/iamapi.TestAnInvitationWhoseMailIsNotQueuedIsStillIssued`
  - `internal/config.TestThePlatformMailKeyIsACredentialPosition`
- **Tag-status:** unreleased

## The decision

The engine sends no mail of its own. Where Tier A sets `platform_mail`, it
hands each mail to a hook the operator runs: an HTTP `POST` of a template's
name and that template's fields, signed with HMAC-SHA256 under a key the hook
knows by id. The hook renders and sends the mail. Unset, nothing is mailed and
every link is shown to whoever made it, as before. The wire contract is
`docs/guides/platform-mail.md`; the engine's half is `internal/platformmail`.

A mail is queued in the coordination store, sealed under the fleet keyring,
before the gesture that made it is answered, and sent until the hook takes or
refuses it or the link it carries expires. An attempt is a compare-and-set on
the queued record, so one node sends each attempt, and every attempt carries
the mail's one idempotency key. Only templates the contract declares are sent,
and only their declared fields, each checked against the hook's own rule before
it is queued.

## Why the obvious alternative is wrong

The obvious alternative is an SMTP client in the engine with a mail server's
credential in Tier A. It puts a sender's reputation, bounce handling and a
credential that can mail anybody in every engine, and every template's wording,
styling and language in the engine's source, where an operator cannot change
them. A hook keeps the credential, the templates and the delivery with the
operator, and the engine holds only a key that can do nothing but ask that one
hook to send its own templates.

Sending inline, without a queue, loses mail to any outage of the hook, and a
queue on one node's disk loses what that node held when it is replaced.

## What this does not decide

Which mail exists beyond invitations: a password link has no template, so it
stays a link its issuer hands over until the contract gains one. How the hook
delivers, renders or rate-limits mail is the hook's.
