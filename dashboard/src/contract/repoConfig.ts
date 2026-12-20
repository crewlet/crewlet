/**
 * The repository configs seats trust (ADR-0214), as
 * `/setup/access/repo-config-trusts` sends them (`internal/api/repoconfigapi`):
 * each one seat's trust in one digest of one repository's own config for one
 * harness, which that harness's next start loads while the files still match.
 *
 * EXACTLY WHAT THE ROUTES SEND, held there by
 * `TestTheTrustScreensReadWhatTheRoutesSend` in both directions. The
 * repository's name, its branch and the seat's reason are words its owners,
 * pushers and the seat wrote: a screen draws them as plain text.
 */

/** One config directory of the harness's the trusted config held. */
export interface RepoConfigRoot {
  /** The directory, relative to the checkout (`.agents`). */
  path: string;
  files: number;
  bytes: number;
}

/** One trust, with its address, its version and its seat's handle. */
export interface RepoConfigTrust {
  /** Its one address: what a read and a revoke name. */
  id: string;
  /** The seat's handle, "" for a seat the chart no longer names. */
  handle: string;
  /** The store's version, which a revoke sends back as If-Match. */
  version: number;
  /** The seat's agent id. */
  seat: string;
  /** `gitlet:<repository id>` or `git:<host>/<path>`. */
  repo_key: string;
  harness: string;
  /** The config's digest, lowercase hex. */
  digest: string;
  /** The repository as a person reads it: its Gitlet name, or a remote's host and path. */
  repo: string;
  commit?: string;
  branch?: string;
  roots: RepoConfigRoot[];
  /** Why the seat trusted it, in the seat's words. */
  reason?: string;
  /** Who trusted it, as the audit names them. */
  by: string;
  at: string;
}

/** `GET /setup/access/repo-config-trusts`: every seat's, or the one `?seat=` names. */
export interface RepoConfigTrustsAnswer {
  trusts: RepoConfigTrust[];
}

/** A revoke's answer: the trust as it was removed. */
export interface RepoConfigRevokeAnswer {
  revoked: RepoConfigTrust;
}
