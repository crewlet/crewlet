# ADR-0198: A deployment's notice to the members is written on the limits record

- **Status:** accepted
- **Authority:** `docs/guides/operate.md`
- **Enforced-by:**
  - `internal/api.TestOperateNoticesAreKeptByAWriteThatLeavesThemOut`
  - `internal/api/queries.TestAMemberIsShownTheOpenOperatorNoticesMostSevereFirst`
  - `internal/api/queries.TestOperatorNoticesThatCannotBeReadAreUnavailable`
- **Tag-status:** unreleased

## The decision

**What whatever runs the engine tells the company's members is a notice it
writes on the company's limits record, and every member reads it.** A notice
(`coord.OperatorNotice`) has an id, a kind, a severity, a title, an optional
body and an optional end. It is written only through `PUT /operate/v1/limits`,
at the record's version, beside the limits it so often explains, and it is
shown while it is open: until its end passes or a write removes it. Every
member reads the open ones at `GET /operator-notices` and the dashboard draws
each as a banner. Nobody in the company dismisses or answers one.

A limits write that leaves `notices` out keeps the notices the record holds,
so a caller written before notices existed never clears them.

## Why the obvious alternative is wrong

**Raising them as platform notices** ([ADR-0116](0116-an-administrator-notice-is-read-off-its-condition.md))
puts them where only an administrator looks, about a condition only the
engine can see. A maintenance window or a billing problem is neither: whatever
runs the engine knows it, the engine cannot detect it, and every member is
affected by it. Read off a condition, it would need a condition to read; the
record IS the condition, so it is written, and ADR-0116's rule holds for what
the engine detects.

**A record of its own** would be a second write a caller has to keep in step
with the limits: "the company is at its people limit" written in one record
while the limit itself moves in another, each at its own version.

## What this does not decide

What a deployment says, or when it says it: the engine stores and shows the
words and enforces none of them. Limits are enforced where each is written
(`docs/guides/operate.md`), whatever a notice says.
