/**
 * The repository configs seats trust, each with its revoke: one seat's on its
 * Settings tab, every seat's on Settings › Access › Repository configs
 * (`lib/repoConfigTrusts.ts`, ADR-0214).
 *
 * A row names the repository, where its config was read, the harness, the
 * digest and what each config directory held, who trusted it, when and why.
 * The repository's name, its branch and the seat's reason are words its owners,
 * pushers and the seat wrote, drawn as plain text.
 *
 * ASKED FIRST, NEVER OPTIMISTIC: the dialog says what the seat's next start
 * loses and that a run going now keeps what its harness loaded. Nothing on
 * screen moves until the engine has the revoke; its refusal stays in the
 * dialog in the engine's words, and one about the trust itself (moved since it
 * was read, or gone) reads the list again and leaves only a way out.
 */

import { useState } from "react";
import { Button, Callout, Card, EmptyState, Skeleton, Tag, useToast } from "@crewlethq/ui";
import { GitBranchGlyph, TrashGlyph } from "@crewlethq/icons/glyphs";
import { href } from "~/app/router.tsx";
import { QueryState } from "~/components/common.tsx";
import { Modal } from "~/components/Modal.tsx";
import type { RepoConfigTrust } from "~/contract/repoConfig.ts";
import { useNow } from "~/lib/clock.ts";
import { fmtDateTime, relTime } from "~/lib/format.ts";
import { refusalText } from "~/lib/refusal.ts";
import {
  readAtWords,
  readTrusts,
  revokeTrust,
  revokeWords,
  rootWords,
  shortDigest,
  TRUSTS_PATH,
} from "~/lib/repoConfigTrusts.ts";
import { seatPath, useOrgIndex } from "~/lib/seats.ts";
import { useRest } from "~/lib/useRest.ts";

/** The seat a trust names, as the chart calls it now: its name, else its handle, else its id. */
function useSeatName(): (t: Pick<RepoConfigTrust, "handle" | "seat">) => string {
  const index = useOrgIndex();
  return (t) => (t.handle ? (index.byHandle.get(t.handle)?.name ?? t.handle) : t.seat);
}

/**
 * The trusts of one seat (`seat`, its agent id) or of every seat (`null`),
 * narrowed by `matches` where the caller filters; every seat's rows name their
 * seat.
 */
export function RepoConfigTrusts({
  seat,
  matches,
}: {
  seat: string | null;
  matches?: (t: RepoConfigTrust, seatName: string) => boolean;
}) {
  const read = useRest(`${TRUSTS_PATH}?seat=${seat ?? ""}`, (signal) => readTrusts(seat, signal));
  const seatName = useSeatName();
  const now = useNow();
  const all = read.data ?? [];
  const shown = matches ? all.filter((t) => matches(t, seatName(t))) : all;
  return (
    <Card padding="none">
      <Card.Header
        icon={<GitBranchGlyph size="sm" />}
        subtitle={
          seat
            ? "Repositories whose own config this seat's harness loads"
            : "Repositories whose own config each seat's harness loads"
        }
      >
        <Card.Title as="h3">Trusted repository configs</Card.Title>
      </Card.Header>
      {read.loading && !read.data && (
        <Skeleton variant="text" rows={3} label="Loading the trusted repository configs" />
      )}
      <QueryState error={read.code} refusal={read.refusal} loading={read.loading && !read.data}>
        {read.data &&
          (shown.length === 0 ? (
            <EmptyState
              size="compact"
              icon={<GitBranchGlyph size={32} />}
              title={
                all.length === 0
                  ? "No repository config is trusted"
                  : "No trusted config matches the search"
              }
              description={
                all.length === 0
                  ? "A seat trusts a repository's own config from a run, after reading it. Until then its harness loads none of it."
                  : undefined
              }
            />
          ) : (
            <div className="list">
              {shown.map((t) => (
                <TrustRow
                  key={t.id}
                  trust={t}
                  seatName={seatName(t)}
                  named={seat === null}
                  now={now}
                  onRevoked={() => void read.reload({ quiet: true })}
                />
              ))}
            </div>
          ))}
      </QueryState>
    </Card>
  );
}

/** One trust: what was trusted, where and by whom, and its revoke. */
export function TrustRow({
  trust,
  seatName,
  named,
  now,
  onRevoked,
}: {
  trust: RepoConfigTrust;
  seatName: string;
  /** Whether the row names its seat: on the company's list, not a seat's own. */
  named: boolean;
  now: number;
  onRevoked: () => void;
}) {
  const [open, setOpen] = useState(false);
  const at = readAtWords(trust);
  return (
    <div className="thread-entry" role="group" aria-label={`${seatName}'s trust in ${trust.repo}`}>
      <div className="row gap-1 wrap">
        {named &&
          (trust.handle ? (
            <a
              className="prose-link"
              href={href(seatPath({ handle: trust.handle, name: seatName }), {
                tab: "repo-configs",
              })}
            >
              {seatName}
            </a>
          ) : (
            <span className="mono t-caption">{seatName}</span>
          ))}
        <span className="mono t-cell">{trust.repo}</span>
        {at && <span className="t-caption mono">{at}</span>}
        <Tag size="xs" appearance="outline">
          {trust.harness}
        </Tag>
        <span className="spacer" />
        <Button
          size="small"
          variant="ghost"
          leadingIcon={<TrashGlyph />}
          onClick={() => setOpen(true)}
          aria-label={`Revoke ${seatName}'s trust in ${trust.repo}`}
        >
          Revoke
        </Button>
      </div>
      <div className="row gap-1 wrap">
        <span className="t-caption">
          Config{" "}
          <span className="mono" title={trust.digest}>
            {shortDigest(trust.digest)}
          </span>
        </span>
        {trust.roots.map((root) => (
          <span key={root.path} className="t-caption mono">
            {rootWords(root)}
          </span>
        ))}
        <span className="spacer" />
        <span className="t-caption" title={fmtDateTime(trust.at)}>
          Trusted by {trust.by} · {relTime(trust.at, now)}
        </span>
      </div>
      {trust.reason && <p className="t-caption">Why: {trust.reason}</p>}
      {open && (
        <RevokeTrustDialog
          trust={trust}
          seatName={seatName}
          onClose={() => setOpen(false)}
          onRevoked={onRevoked}
        />
      )}
    </div>
  );
}

/** The revoke, asked first: it changes nothing until the engine has it. */
export function RevokeTrustDialog({
  trust,
  seatName,
  onClose,
  onRevoked,
}: {
  trust: RepoConfigTrust;
  seatName: string;
  onClose: () => void;
  /** Read the list again: after a revoke, and after a refusal about the trust itself. */
  onRevoked: () => void;
}) {
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const [refused, setRefused] = useState<{ words: string; settled: boolean } | null>(null);
  const submit = async () => {
    if (busy || refused?.settled) return;
    setBusy(true);
    setRefused(null);
    try {
      const outcome = await revokeTrust(trust);
      if (outcome.kind === "revoked") {
        toast.ok(`Revoked ${seatName}'s trust in ${outcome.trust.repo}`);
        onRevoked();
        onClose();
        return;
      }
      setRefused({ words: refusalText(outcome.error), settled: outcome.settled });
      if (outcome.settled) onRevoked();
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal
      open
      size="sm"
      title={`Revoke ${seatName}'s trust in ${trust.repo}?`}
      icon={<TrashGlyph />}
      onClose={onClose}
      onSubmit={() => void submit()}
      footer={
        refused?.settled ? (
          <Button variant="primary" onClick={onClose}>
            Close
          </Button>
        ) : (
          <>
            <Button variant="secondary" onClick={onClose} disabled={busy}>
              Cancel
            </Button>
            <Button variant="danger" onClick={() => void submit()} disabled={busy}>
              {busy ? "Revoking…" : "Revoke"}
            </Button>
          </>
        )
      }
    >
      <div className="col gap-3">
        <p>{revokeWords(trust, seatName)}</p>
        {refused && (
          <Callout variant="danger" role="alert">
            {refused.words}
          </Callout>
        )}
      </div>
    </Modal>
  );
}
