/**
 * The company's encryption key on Settings › Secrets: how old it is, when the next
 * one comes by itself, the button that asks for one now, and whom one that is made
 * still waits for.
 *
 * WHAT A NEW KEY DOESN'T DO IS SAID WHERE IT IS ASKED FOR. Whoever fears that
 * somebody else has a key looks for this button first, and it shuts nobody out.
 */

import { Button, Callout, InlineCode, Link, StatCard, useToast } from "@crewlethq/ui";
import { useState } from "react";
import { ConfirmModal } from "~/components/Modal.tsx";
import { docsHref } from "~/lib/docsSite.ts";
import { fmtDateCompact, plural, tsKey } from "~/lib/format.ts";
import { andList } from "~/lib/words.ts";
import { rest } from "~/protocol/index.ts";
import type { KeyRenewal, KeyWaiting } from "~/protocol/index.ts";
import { OrderRefusal, refusedBy, type Refused } from "./NodeOrders.tsx";
import { FLEET_POLL_MS, UNDER_WAY_POLL_MS } from "./useFleet.ts";

const DAY_MS = 86_400_000;

/** What to do where no answer came. */
const LOST = "There may be a new key all the same: look at its age before asking again.";

/** How old the key in use is, and when the next one comes by itself. */
export function KeyTile({
  renewal,
  now,
  onRenew,
}: {
  renewal: KeyRenewal;
  now: number;
  onRenew: () => void;
}) {
  const days = Math.floor((now - tsKey(renewal.in_use_since)) / DAY_MS);
  let next = `renews itself on ${fmtDateCompact(renewal.due_at, now)}`;
  if (renewal.next) next = "a new one is on its way";
  else if (tsKey(renewal.due_at) <= now) next = "a new one is due";
  return (
    <StatCard
      label="Encryption key"
      value={days < 1 ? "<1" : days.toLocaleString()}
      unit={days <= 1 ? "day old" : "days old"}
      sub={next}
      trend={
        <Button variant="secondary" size="small" onClick={onRenew}>
          Renew
        </Button>
      }
    />
  );
}

/** What one node still needs, as the end of a sentence that its name begins. */
function needs(waiting: KeyWaiting): string {
  if (!lacksKey(waiting)) return "hasn’t said yet that it has the new key.";
  const keys = andList(waiting.needs.map((key) => `“${key}”`));
  return `needs the ${waiting.needs.length === 1 ? "key" : "keys"} ${keys} in the secrets.keys of its file, as the other nodes have.`;
}

/**
 * How often to read how the key stands: ONE THAT IS ON ITS WAY comes into use while the page is
 * open, within seconds, but for a node whose file somebody has to change first.
 */
export function readsKeyEvery(renewal: KeyRenewal | null | undefined): number | undefined {
  if (!renewal?.next) return undefined;
  return renewal.next.waits_for.some(lacksKey) ? FLEET_POLL_MS : UNDER_WAY_POLL_MS;
}

const lacksKey = (waiting: KeyWaiting) => waiting.needs.length > 0;

/** Whom a key that is made waits for before it is used, and nothing where none does. */
export function KeyWaits({ renewal }: { renewal: KeyRenewal }) {
  const waits = renewal.next?.waits_for ?? [];
  if (waits.length === 0) return null;
  return (
    <Callout
      variant={waits.some(lacksKey) ? "warning" : "info"}
      role="status"
      title={`A new encryption key waits for ${plural(waits.length, "node")}`}
    >
      <span className="col" style={{ gap: 4 }}>
        {waits.map((w) => (
          <span key={w.node}>
            <InlineCode>{w.node}</InlineCode> {needs(w)}
          </span>
        ))}
        <span className="t-caption">It comes into use by itself once every node has it.</span>
      </span>
    </Callout>
  );
}

/** Asking for a new key, with what that does and what it doesn't. */
export function RenewKeyDialog({
  onAsked,
  onClose,
}: {
  /** Reads again how the key stands, whichever way it went. */
  onAsked: () => Promise<void>;
  onClose: () => void;
}) {
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const [refused, setRefused] = useState<Refused | null>(null);
  async function renew() {
    setBusy(true);
    setRefused(null);
    try {
      const is = (await rest.post("/secrets/rekey", {})) as KeyRenewal;
      toast.show(
        is.next
          ? {
              variant: "info",
              title: "A new key is on its way",
              message: "It comes into use by itself once every node has it.",
            }
          : { variant: "success", title: "The encryption key is renewed" },
      );
      onClose();
    } catch (err) {
      setRefused(refusedBy(err, LOST));
    } finally {
      setBusy(false);
    }
    await onAsked();
  }
  return (
    <ConfirmModal
      open
      title="Renew the encryption key?"
      message="From then on everything is sealed under the new key, and what can move to it does so by itself. Older keys are kept, nothing stops, and nobody is signed out."
      confirmLabel="Renew"
      submitting={busy}
      onConfirm={renew}
      onClose={onClose}
      outcome={refused && <OrderRefusal refused={refused} />}
    >
      <span className="t-caption">
        If somebody else may have a key, a new one alone doesn’t shut them out.{" "}
        <Link
          external
          size="inherit"
          href={docsHref("docs/concepts/secret-store.md#where-somebody-else-may-have-a-key")}
        >
          What to do then
        </Link>
      </span>
    </ConfirmModal>
  );
}
