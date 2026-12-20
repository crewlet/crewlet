/**
 * The repository configs seats trust (ADR-0215): the read Settings › Access ›
 * Repository configs and a seat's section of the same name draw from, the
 * revoke both offer, and the words they say it in
 * (`internal/api/repoconfigapi`, docs/guides/tools-and-mcp.md).
 *
 * A seat trusts one digest of a repository's own harness config from a run
 * (`trust_repository_config`); its harness loads that config at a later start
 * only while the files still match the digest. A person reads the trusts here
 * and revokes one, which is an administrator's at the step-up: the transport
 * asks for the second factor and replays the request (`app/StepUp.tsx`).
 *
 * A REVOKE STATES THE VERSION IT READ (If-Match), so a trust the seat trusted
 * again since it was read is refused as moved rather than removed unseen. It is
 * SENT WITHOUT A SIGNAL: a revoke stopped part way would leave a person unsure
 * whether the next start still loads the config.
 */

import type {
  RepoConfigRevokeAnswer,
  RepoConfigRoot,
  RepoConfigTrust,
  RepoConfigTrustsAnswer,
} from "~/contract/repoConfig.ts";
import { fmtBytes, plural } from "~/lib/format.ts";
import { pathSegment, rest, RestError } from "~/protocol/rest.ts";

/** The routes' root: the listing, and each trust under its id. */
export const TRUSTS_PATH = "/setup/access/repo-config-trusts";

/**
 * Every seat's trusts, or the one seat's `seat` names by its agent id
 * (`AgentRow.agent_id`, never its handle).
 */
export async function readTrusts(
  seat: string | null,
  signal: AbortSignal,
): Promise<RepoConfigTrust[]> {
  const answer = await rest.request("GET", TRUSTS_PATH, {
    ...(seat ? { query: { seat } } : {}),
    signal,
  });
  return (answer.body as RepoConfigTrustsAnswer).trusts;
}

/** What a revoke came to. */
export type RevokeOutcome =
  | { kind: "revoked"; trust: RepoConfigTrust }
  /**
   * The engine said no, in its words. `settled` where pressing again cannot
   * change it: the trust moved since it was read, or is gone.
   */
  | { kind: "refused"; error: RestError; settled: boolean };

/** `DELETE …/{id}` at the version the trust was read at. Rejects only for a
 *  failure of the dashboard's own, never for the engine's answer. */
export async function revokeTrust(
  t: Pick<RepoConfigTrust, "id" | "version">,
): Promise<RevokeOutcome> {
  try {
    const answer = await rest.request(
      "DELETE",
      `/setup/access/repo-config-trusts/${pathSegment(t.id)}`,
      {
        headers: { "If-Match": `"${t.version}"` },
      },
    );
    return { kind: "revoked", trust: (answer.body as RepoConfigRevokeAnswer).revoked };
  } catch (err) {
    if (!(err instanceof RestError)) throw err;
    return { kind: "refused", error: err, settled: settledRefusal(err) };
  }
}

/**
 * Whether a revoke's refusal is about the trust rather than the request: the
 * ENGINE'S `412 version_moved` or `404 not_found` ([RestError.unanswered]), so
 * the same press would be refused the same and the list is read again.
 */
export function settledRefusal(err: RestError): boolean {
  return (
    !err.unanswered &&
    ((err.status === 412 && err.code === "version_moved") ||
      (err.status === 404 && err.code === "not_found"))
  );
}

/** How many hex digits of a digest a row shows: as a short commit id does. */
export const DIGEST_SHOWN = 12;

/** A digest as a row shows it, the whole on hover. */
export function shortDigest(digest: string): string {
  return digest.slice(0, DIGEST_SHOWN);
}

/** What the trusted config held, root by root: `.agents: 3 files, 2.1 KiB`. */
export function rootWords(root: RepoConfigRoot): string {
  return `${root.path}: ${plural(root.files, "file")}, ${fmtBytes(root.bytes)}`;
}

/** Where the config was read, as far as the seat said: `main at 3f2a9c1`. */
export function readAtWords(t: Pick<RepoConfigTrust, "branch" | "commit">): string {
  const commit = t.commit ? t.commit.slice(0, 7) : "";
  if (t.branch && commit) return `${t.branch} at ${commit}`;
  return t.branch || commit;
}

/**
 * What the revoke dialog says before the press: what the seat's next start
 * loses, that a run going now keeps what it loaded, and how it comes back.
 */
export function revokeWords(
  t: Pick<RepoConfigTrust, "repo" | "harness" | "digest">,
  seat: string,
): string {
  return (
    `${seat}'s next ${t.harness} start treats ${t.repo}'s config at ${shortDigest(t.digest)} ` +
    `as untrusted: its hooks and servers no longer run. A run going now keeps what its ` +
    `harness loaded at its start. ${seat} can trust it again from a run.`
  );
}
