# Platform Mail

The engine sends no mail of its own. An invitation's link is shown once to the person who issued it, for them to send. A deployment that wants the engine's mail sent for it runs a **mail hook**: an HTTP service that takes a template's name and its fields from the engine, signed, and renders and sends the mail itself. The engine holds no mail credential, no template wording and no sender address; the hook holds all three.

Platform mail is off unless the node's Tier A sets `platform_mail`. The decision is [ADR-0189](../../adr/0189-an-engine-hands-its-own-mail-to-a-signed-hook-and-sends-none-itself.md).

## What is mailed

| Gesture | Mailed | Template |
| --- | --- | --- |
| `POST /iam/invitations` (an administrator's invitation, or the first person's from a Tier A token) | Yes, to the invited address | `invitation` |
| `POST /iam/people` (a created person's first password link) | No | none yet |
| `POST /iam/people/{id}/password-reset` | No | none yet |

An invitation's link is still answered once to whoever issued it, so a mail that does not arrive costs nobody their invitation. The answer says what happened to the mail ([`POST /iam/invitations`](../reference/api-endpoints.md#values-that-are-shown-once)): `mail` is `queued`, or `not_queued` with `mail_detail` saying why (the queue is full, a name the hook would refuse, the queue unreachable), and then the link is the issuer's to send as it is with platform mail off. Cancelling an invitation (`DELETE /iam/invitations/{id}`) takes its mail off the queue; a mail the hook already took is past recall, and its link answers `410` like any cancelled one.

## Configuration

```yaml
# crewlet.yaml (Tier A), the same block on every node of the company
platform_mail:
  url: http://mail-hook.example.internal/v1/mail
  key_id: 6f1c0a9e2b7d4c3a8e5f1b2c3d4e5f60
  key: "${CREWLET_MAIL_HOOK_KEY}"   # 32 to 64 bytes, standard base64
```

| Field | Rule |
| --- | --- |
| `url` | The hook's mail route, an absolute `http` or `https` URL with no user information, query or fragment, at most 2,048 characters. Every request carries a link that signs a person in, so plain `http` belongs only on a network nobody else can read. |
| `key_id` | The id the hook knows the key by: 16 to 64 lowercase letters and digits. |
| `key` | The signing key: 32 to 64 bytes, standard base64, or a `${VAR}` reference to it. A credential: it is masked wherever the engine shows its configuration and never logged. |

`crewlet validate` refuses a block with any of these wrong, and `platform_mail` beside an [`api.external_url`](../getting-started/configuration.md#tier-a) that is not `https` on the default port: every link a mail carries is built on that address, and a hook takes only `https` links.

**Set the block on every node.** The node that issues an invitation queues its mail and makes the first attempt; the nodes that run `workers` retry what is due. A node without the block queues nothing and retries nothing.

**Rotating the key.** The engine reads the key at start and signs every attempt with the key it holds then. Have the hook accept the new key beside the old, restart the nodes with the new `key_id` and `key`, and only then retire the old key at the hook: mail queued before the restart is signed with the new key when it is next attempted.

## The wire contract (version 1)

### Request

```http
POST /v1/mail HTTP/1.1
Content-Type: application/json
User-Agent: crewlet-engine
Crewlet-Signature: t=1764755400,k=6f1c0a9e2b7d4c3a8e5f1b2c3d4e5f60,v1=176faf786af7111bc5de8140f20401215bf79d4a473185eecffcc71d73a62713

{"version":1,"idempotency_key":"inv-01JEX3Q4M2T8V6N0B5R7K9C1D3","template":"invitation","to":"ada@example.com","fields":{"company_name":"Acme","expires_at":"2026-12-10T09:00:00Z","inviter_name":"Grace Hopper","link":"https://acme.example.com/dashboard#/invite/7Yx2kQ","role":"member"}}
```

| Member | Rule |
| --- | --- |
| `version` | `1`. |
| `idempotency_key` | 1 to 128 characters of `A-Z a-z 0-9 . _ : -`, picked once per mail and sent on every attempt. An invitation's is `inv-` and its id, so issuing it again under the same `Idempotency-Key` is one mail. |
| `template` | One of the templates below. |
| `to` | One address in printable ASCII, without a display name or spaces, at most 254 bytes. |
| `fields` | Exactly the template's fields. |

The body is compact JSON with the members in this order and the fields sorted, at most 16 KiB.

### Signing

```text
signed = <t> "." <raw request body>
v1     = lowercase hex of HMAC-SHA256(key, signed)
header = "Crewlet-Signature: t=" <t> ",k=" <key_id> ",v1=" <v1>
```

`t` is the Unix time in seconds at which the attempt was signed: each attempt is signed when it is sent, so a hook may refuse a `t` more than a few minutes from its own clock. The HMAC covers the exact bytes sent. The example above is signed with the 32-byte key whose every byte is 7 (`BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc=`); a hook can check its implementation against it.

### Templates

| Template | Field | Rule |
| --- | --- | --- |
| `invitation` | `company_name` | The company's `name`. Plain text, 1 to 100 characters. |
| | `inviter_name` | The name the org chart gives the issuer's seat, or the company's name for an issuer that holds no seat (a Tier A token, a service account). Plain text, 1 to 100 characters. |
| | `link` | The invitation's link: `https`, on the default port, built on `api.external_url`, only the characters RFC 3986 allows in a URI. At most 2,048 bytes. |
| | `expires_at` | When the link stops working: RFC 3339 in UTC, at most 30 days ahead. |
| | `role` | What redeeming the invitation makes the person: `admin` where it confers the [`admin`](../concepts/identity-and-access.md#access-admin-and-one-permission-per-app) grant, `member` where it confers only apps or nothing. |

A template may gain a field within version 1, so a hook renders the fields it knows and ignores any other.

**Plain text** is text a mail client cannot turn into markup or into a link:

- no `<`, `>` or `@`, and no `://`;
- nothing that reads as a domain: no `www.`, and no letter or digit followed by a dot and two more letters or digits (`example.com`), where a dot is also any separator IDNA treats as one (U+3002, U+FF0E, U+FF61). `Acme Inc.` and `J. R. R. Tolkien` pass;
- only letters, marks, numbers, punctuation, symbols and spaces: no control, format, private use, surrogate or unassigned code point, and no line or paragraph separator;
- no leading or trailing space.

The engine checks every field against its rule before it queues the mail, so a name a hook would refuse is reported to the person issuing the invitation, who is then shown the link to send themselves. Nothing in a mail is markup: the hook renders each field into its own template and escapes it there.

### Responses

| Status | The engine |
| --- | --- |
| `202` with `{"status": "queued"}`, or `200` with `{"status": "duplicate"}` | Done: the mail leaves the queue. A `200` or `202` with any other body is not the hook's word (a proxy's page, say) and is retried. |
| `400`, `401`, `405`, `413`, `415`, `422` | Refused: the mail leaves the queue unsent and `platform_mail_refused` is logged with the hook's `error` and `detail`. A `401` is a key the hook does not know, and refuses every mail until the keys agree. |
| `429`, `503` | Retried, no sooner than `Retry-After` seconds, up to five minutes. |
| Anything else, or no answer | Retried with backoff. |

## Queueing and retries

An invitation's mail is queued before the invitation's answer is sent, in the coordination store every node shares, sealed under [the fleet's own keys](../concepts/secret-store.md#the-files-keys-and-the-fleets-own), so neither the address nor the link is held in the clear. A restart, a node lost or a hook that is down delays the mail; it does not lose it.

- **Attempts.** The node that queued a mail makes the first attempt at once. A failed attempt waits 5 seconds, doubling to 5 minutes, with a fifth of jitter, or the hook's `Retry-After` where that is longer, up to the same 5 minutes. Each attempt is claimed by one node, and a node that stops mid-attempt hands the mail on within about a minute.
- **One refusal per backlog.** An attempt the hook could not take (a `429`, a `503`, no answer) holds that node's other attempts off the hook for the same wait, so a backlog after an outage meets one `429` rather than one per mail, and is sent once the wait has passed. Each node holds its own attempts: a fleet's sweeping nodes ask once each.
- **Duplicates.** An attempt whose answer was lost is sent again with the same `idempotency_key`; a hook answers it `200`.
- **Giving up.** A mail still unsent when its link expires (an invitation's, a week after it was issued) is dropped and `platform_mail_expired` is logged.
- **The bound.** At most 1,000 mails wait at once, counted after each write: of two mails racing for the last place, neither is kept past it. Past that, an invitation is issued with `mail: not_queued` and its link is the issuer's to send.
- **Without the block.** A mail past its deadline that no outbox dropped (a fleet that removed `platform_mail` while it waited) is dropped by the maintenance sweep an hour later.
- **One clock.** A mail's next attempt, its claim and its deadline are counted from the instants the coordination store stamped on its record, against the same store's clock read now, never a node's own, so nodes whose clocks disagree by hours neither attempt one mail twice nor drop it early ([ADR-0210](../../adr/0210-every-instant-a-store-stamps-is-judged-on-its-own-buckets-clock.md)). The deadline is the time the link has left at the fleet's earliest reading of it, counted from when the mail was queued: a mail is never dropped while its link still works, and is attempted at most twenty seconds (twice the queueing node's clock error) past the link's end, and up to two hours more across a change of the store's leader. A dead link sent then answers that it expired; a live one dropped early would be an invitation nobody resends.

Four metrics follow the queue ([Metrics](../reference/metrics.md)): `crewlet.platform_mail.queued`, the mail waiting as the last sweep read it; `crewlet.platform_mail.attempts` by `outcome` (`sent`, `refused`, `retried`) and `status` (each status the contract names, then `5xx`, `other`, `none`), so a `refused` at `401` can page; `crewlet.platform_mail.expired`, mail dropped unsent, which is worth an alarm; and `crewlet.platform_mail.not_queued` by `reason` (`full`, `refused`, `unavailable`), invitations whose issuer was shown the link instead.

| Log event | Level | Meaning |
| --- | --- | --- |
| `platform_mail_queued` | info | A mail was queued, by its key and template. |
| `platform_mail_sent` | info | The hook took it, with the attempts it took. |
| `platform_mail_retry` | warn | An attempt failed, with the hook's status and answer and when the next is due. |
| `platform_mail_refused` | error | The hook refused it; it will not be sent. |
| `platform_mail_expired` | error | Its link expired before the hook took it. |
| `platform_mail_withdrawn` | info | Its invitation was cancelled before the hook took it. |
| `platform_mail_unopened` | error | This node could not open it. Its warning `fleet_key_shut` names the key that its `secrets.keys` needs. |
| `platform_mail_unread`, `platform_mail_unclaimed`, `platform_mail_unsettled` | warn | The coordination store did not answer; the mail stays queued. |

A log line names a mail by its key and template, never its address, names or link.
