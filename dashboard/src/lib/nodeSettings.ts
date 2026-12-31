/**
 * A node's own settings as a person reads them: what each is called, the card
 * it is on, and what a value of it says.
 *
 * WORDS ONLY. Which settings there are, what each takes and who may change it
 * are the engine's (`GET /fleet/settings`). One this build has no words for,
 * which a newer node can have, is drawn by its path.
 */

import type { NodeSettingInForce, SETTING_SOURCES } from "~/contract/nodeSettings.ts";
import { fmtSetting, REDACTED } from "~/lib/format.ts";
import { numberFormat } from "~/lib/formatters.ts";
import { FROM_NODE_FILE } from "~/lib/nodeFile.ts";

/** The address key of the page's search, by which a link opens it on one setting. */
export const NODE_SETTING_SEARCH = "q";

/** One card of a node's settings. */
export interface NodeSettingGroup {
  readonly key: string;
  readonly title: string;
  /**
   * What each setting is called, by its path, in the order they are drawn. NO
   * TWO SHARE A NAME: a change is reviewed as a list of names, where no card
   * says which is which.
   */
  readonly labels: Readonly<Record<string, string>>;
}

export const SETTING_GROUPS: readonly NodeSettingGroup[] = [
  {
    key: "node",
    title: "Node",
    labels: {
      "node.id": "Node id",
      "node.roles": "Roles",
      "node.labels": "Labels",
      "node.max_concurrent": "Turns at once",
      "node.boxes.max_cores": "Cores for agents’ runs",
      "node.boxes.max_memory_mib": "Memory for agents’ runs",
      "node.managed_by": "Tool that writes this file",
    },
  },
  {
    key: "logging",
    title: "Logging",
    labels: {
      "logging.level": "Log level",
      "logging.format": "Log format",
      "logging.stderr": "Log to standard error",
      "logging.file.path": "Log file",
      "logging.file.level": "Log file’s level",
      "logging.file.format": "Log file’s format",
      "logging.file.max_size_mb": "Log file’s largest size",
      "logging.file.max_backups": "Older log files kept",
    },
  },
  {
    key: "api",
    title: "Addresses and ports",
    labels: {
      "api.external_url": "Address people open",
      "api.host": "API listening address",
      "api.port": "API port",
      "api.trusted_proxies": "Trusted proxies",
      "api.public.external_url": "Address vendors reach",
      "api.public.host": "Public listening address",
      "api.public.port": "Public port",
      "api.artifacts.external_url": "Address artifacts open at",
      "api.artifacts.host": "Artifacts listening address",
      "api.artifacts.port": "Artifacts port",
    },
  },
  {
    key: "sign-in",
    title: "Sign-in and access",
    labels: {
      "api.auth.tokens": "This node’s API tokens",
      "api.auth.company_writers": "Tokens that may change the company",
      "api.auth.admin": "Admin access through this node",
      "api.auth.allowed_origins": "Other addresses browsers may use",
      "api.auth.accept_insecure": "Accept a setup that isn’t secure",
      "api.auth.oidc.issuer": "Sign-in provider",
      "api.auth.oidc.client_id": "Client id at the sign-in provider",
      "api.auth.oidc.offline_access": "Ask the sign-in provider to allow later checks",
      "api.auth.limits.second_factor": "Two-step verification",
      "api.auth.limits.issuer_second_factor": "Two-step verification at the sign-in provider",
      "api.auth.limits.min_password_length": "Shortest password the company may allow",
      "api.auth.limits.max_session_lifetime": "Longest session",
      "api.auth.limits.max_idle_timeout": "Longest unused session",
      "api.auth.limits.max_step_up": "Longest step-up window",
      "api.auth.limits.max_issuer_grace": "Longest time without the sign-in provider’s answer",
      "api.auth.audit.sessions": "Sign-ins are kept for",
      "api.auth.audit.changes": "Changes of access are kept for",
      "api.auth.founder.email": "First person’s email",
      "api.auth.founder.seat": "First person’s seat",
      "api.auth.founder.invitation_id": "First invitation’s id",
      "api.auth.founder.invitation_sha256": "First invitation’s fingerprint",
    },
  },
  {
    key: "operate",
    title: "Operate routes",
    labels: {
      "operate.credential_sha256": "Operate credential’s fingerprint",
      "operate.allowed_sources": "Addresses that may use them",
      "operate.backup_dir": "Folder for operate backups",
      "operate.backup_limit": "Most operate backups held",
    },
  },
  {
    key: "modules",
    title: "The store",
    labels: {
      "modules.store": "Where the store’s list is read",
    },
  },
  {
    key: "store",
    title: "Files on this server",
    labels: {
      "store.path": "Database file",
      "store.replicated_path": "Replicated database file",
      "store.snapshot_dir": "Folder for snapshots",
      "store.scratch": "Delete the databases at every start",
      "store.max_open_conns": "Database readers",
      "store.busy_timeout_seconds": "Longest wait for a database lock",
    },
  },
  {
    key: "objects",
    title: "The company’s files",
    labels: {
      "store.objects.backend": "Where files are kept",
      "store.objects.nats_max_bytes": "Room for files on the broker",
      "store.objects.s3.endpoint": "Files: S3 address",
      "store.objects.s3.region": "Files: S3 region",
      "store.objects.s3.bucket": "Files: S3 bucket",
      "store.objects.s3.prefix": "Files: S3 key prefix",
      "store.objects.s3.path_style": "Files: S3 bucket in the path",
      "store.objects.s3.access_key_id": "Files: S3 access key id",
      "store.objects.s3.secret_access_key": "Files: S3 secret access key",
    },
  },
  {
    key: "backups",
    title: "Backups",
    labels: {
      "backup.enabled": "Scheduled backups",
      "backup.interval": "Time between backups",
      "backup.dir": "Folder for backups",
      "backup.keep_last": "Newest backups kept",
      "backup.keep_daily": "Days with a backup kept",
      "retention.backup_owner": "Who answers for backups",
      "backup.offsite.keep_last": "Newest backups kept in the bucket",
      "backup.offsite.keep_daily": "Days with a backup kept in the bucket",
      "backup.offsite.s3.endpoint": "Backups: S3 address",
      "backup.offsite.s3.region": "Backups: S3 region",
      "backup.offsite.s3.bucket": "Backups: S3 bucket",
      "backup.offsite.s3.prefix": "Backups: S3 key prefix",
      "backup.offsite.s3.path_style": "Backups: S3 bucket in the path",
      "backup.offsite.s3.access_key_id": "Backups: S3 access key id",
      "backup.offsite.s3.secret_access_key": "Backups: S3 secret access key",
    },
  },
  {
    key: "broker",
    title: "Broker",
    labels: {
      "stream.type": "Broker",
      "stream.store_dir": "Broker’s folder",
      "stream.store_max_bytes": "Room for the broker",
      "stream.replicas": "Copies of every stream",
      "stream.sync": "When a write has to be on the disk",
      "stream.event_retention_hours": "Events are kept for",
      "stream.debug": "Broker’s debug log",
      "coordination.type": "Coordination",
      "coordination.lease_ttl_seconds": "How long a lease lasts",
      "stream.cluster.name": "Cluster name",
      "stream.cluster.host": "Cluster listening address",
      "stream.cluster.port": "Cluster port",
      "stream.cluster.advertise": "Address the other members dial",
      "stream.cluster.peers": "The other members",
      "stream.leaf.host": "Leaf listening address",
      "stream.leaf.port": "Leaf port",
      "stream.leaf.advertise": "Address leaves dial",
      "stream.leaf.urls": "Members this node joins as a leaf",
      "stream.url": "External broker’s address",
      "stream.token": "External broker’s token",
      "stream.credentials": "External broker’s credentials file",
      "stream.tls.ca": "External broker’s CA certificates",
      "stream.tls.cert": "Client certificate for the external broker",
      "stream.tls.key": "Client key for the external broker",
    },
  },
  {
    key: "logs",
    title: "Log sizes",
    labels: {
      "stream.tracker_log_max_bytes": "Worklet’s log",
      "stream.pages_log_max_bytes": "Doclet’s log",
      "stream.chat_log_max_bytes": "Chatlet’s log",
      "stream.code_log_max_bytes": "Gitlet’s log",
      "stream.artifacts_log_max_bytes": "Artifacts’ log",
      "stream.artifact_data_log_max_bytes": "Artifact data’s log",
      "stream.atlas_log_max_bytes": "Atlas’s log",
      "stream.iam_log_max_bytes": "People and sign-in log",
      "stream.access_log_max_bytes": "Agents’ access log",
      "stream.executor_log_max_bytes": "Agents’ sessions log",
      "stream.usage_log_max_bytes": "Usage log",
      "stream.assistant_log_max_bytes": "Ask Crewlet’s log",
      "stream.advisor_log_max_bytes": "Advisor’s log",
      "stream.email_log_max_bytes": "Agents’ email log",
    },
  },
  {
    key: "trim",
    title: "How long the logs are kept",
    labels: {
      "stream.tracker_retention.min_age": "Records are kept for at least",
      "stream.tracker_retention.backup_max_age": "Oldest backup that counts",
      "stream.tracker_retention.backup_floor": "Whose backups count",
      "stream.tracker_retention.snapshot_interval": "Time between snapshots",
      "stream.tracker_retention.rejoin_window": "Longest a node may take to catch up",
    },
  },
  {
    key: "artifacts",
    title: "Artifacts",
    labels: {
      "artifacts.limits.artifacts": "Most artifacts the company may hold",
      "artifacts.limits.company_bytes": "Room for artifacts",
      "artifacts.limits.pending_bytes": "Room for one person’s uploads",
      "artifacts.limits.data_bytes": "Room for artifacts’ data",
      "artifacts.limits.data_store_bytes": "Room for one artifact’s data",
      "artifacts.render.browser_url": "Browser that draws artifacts",
    },
  },
  {
    key: "gitlet",
    title: "Gitlet",
    labels: {
      "gitlet.cache_dir": "Folder for repositories",
      "gitlet.cache_max_bytes": "Room for repositories",
      "gitlet.max_processes": "Git reads at once",
      "gitlet.max_transfers": "Clones, fetches and pushes at once",
      "gitlet.max_checks": "Checks at once",
      "gitlet.import_allow_private": "Mirrors may reach private addresses",
    },
  },
  {
    key: "email",
    title: "Agents’ email",
    labels: {
      "mail.host": "Address email is taken at",
      "mail.port": "Email port",
      "mail.trusted_proxies": "Load balancers that name the writer",
    },
  },
  {
    key: "dictation",
    title: "Dictation",
    labels: {
      "dictation.enabled": "Voice dictation",
      "dictation.recognizer_dir": "Recognizer’s folder",
      "dictation.max_concurrent": "Dictations at once",
      "dictation.session_seconds": "Longest dictation",
      "dictation.idle_seconds": "Silence that ends a dictation",
    },
  },
  {
    key: "mail",
    title: "Mail",
    labels: {
      "platform_mail.url": "Mail hook’s address",
      "platform_mail.key_id": "Mail hook’s key id",
      "platform_mail.key": "Mail hook’s key",
    },
  },
  {
    key: "keys",
    title: "Encryption keys",
    labels: {
      "secrets.keys": "Keys",
      "secrets.active_key_id": "Key this server signs in to the others with",
      "secrets.vault.address": "Vault’s address",
      "secrets.vault.ca_file": "Vault’s CA certificates",
      "secrets.vault.auth_mount": "Vault’s sign-in mount",
      "secrets.vault.role": "Vault role",
      "secrets.vault.token_file": "File with the Vault sign-in token",
      "secrets.vault.transit_mount": "Vault’s transit mount",
      "secrets.vault.transit_key": "Vault’s transit key",
      "secrets.vault.wrapped_dir": "Folder of the wrapped keys",
    },
  },
];

const LABELS = new Map(SETTING_GROUPS.flatMap((g) => Object.entries(g.labels)));
const TITLES = new Map(
  SETTING_GROUPS.flatMap((g) => Object.keys(g.labels).map((path) => [path, g.title] as const)),
);

/** The card of what this build has no words for. */
export const OTHER_SETTINGS = "Other";

/** What a setting is called, or its path where this build has no words for it. */
export function settingLabel(path: string): string {
  return LABELS.get(path) ?? path;
}

/** The title of the card that a setting is on. */
export function settingCard(path: string): string {
  return TITLES.get(path) ?? OTHER_SETTINGS;
}

/** The cards that the settings at `paths` are on, each with its own in the order they are drawn. */
export function settingCards(
  paths: Iterable<string>,
): { key: string; title: string; paths: string[] }[] {
  const there = new Set(paths);
  return [
    ...SETTING_GROUPS.map(({ key, title, labels }) => ({
      key,
      title,
      paths: Object.keys(labels).filter((path) => there.has(path)),
    })),
    {
      key: "other",
      title: OTHER_SETTINGS,
      paths: [...there].filter((path) => settingCard(path) === OTHER_SETTINGS),
    },
  ].filter((card) => card.paths.length > 0);
}

/** The settings that are a length of time, which the file writes as Go does: `90m`, `720h`. */
const DURATIONS: ReadonlySet<string> = new Set([
  "api.auth.audit.changes",
  "api.auth.audit.sessions",
  "api.auth.limits.max_idle_timeout",
  "api.auth.limits.max_issuer_grace",
  "api.auth.limits.max_session_lifetime",
  "api.auth.limits.max_step_up",
  "backup.interval",
  "stream.tracker_retention.backup_max_age",
  "stream.tracker_retention.min_age",
  "stream.tracker_retention.rejoin_window",
  "stream.tracker_retention.snapshot_interval",
]);

/** What a number of a setting is of, or that its text is a length of time. */
export type SettingUnit = "bytes" | "MiB" | "seconds" | "hours" | "duration" | "port" | "";

/** A setting's unit, which the engine puts at the end of its name. */
export function settingUnit(path: string): SettingUnit {
  if (DURATIONS.has(path)) return "duration";
  if (path.endsWith(".port")) return "port";
  if (path.endsWith("_bytes")) return "bytes";
  // THE ENGINE'S `_mb` IS 1024 KiB TOO (`logging.MaxSizeMBCeiling`).
  if (path.endsWith("_mib") || path.endsWith("_mb")) return "MiB";
  if (path.endsWith("_seconds")) return "seconds";
  if (path.endsWith("_hours")) return "hours";
  return "";
}

/** What a number of a setting counts, "" where that is typed with it or there is nothing to say. */
export function settingCounts(path: string): string {
  const unit = settingUnit(path);
  return unit === "MiB" || unit === "seconds" || unit === "hours" ? unit : "";
}

const GO_SECONDS: Readonly<Record<string, number>> = {
  ns: 1e-9,
  us: 1e-6,
  µs: 1e-6,
  ms: 1e-3,
  s: 1,
  m: 60,
  h: 3600,
};
const GO_PART = String.raw`(\d+(?:\.\d+)?)(ns|us|µs|ms|s|m|h)`;
const GO_DURATION = new RegExp(`^(?:${GO_PART})+$`);

/** A length of time as the file writes it (`1h30m`), in seconds, or null for a text that is none. */
export function goSeconds(text: string): number | null {
  if (!GO_DURATION.test(text)) return null;
  let seconds = 0;
  for (const part of text.matchAll(new RegExp(GO_PART, "g"))) {
    seconds += Number(part[1]) * GO_SECONDS[part[2]!]!;
  }
  return seconds;
}

/** Each unit a size is said in, with its bytes, the largest first. */
export const SIZE_UNITS = [
  ["TiB", 1024 ** 4],
  ["GiB", 1024 ** 3],
  ["MiB", 1024 ** 2],
  ["KiB", 1024],
] as const;

/**
 * A size to the byte, in the largest unit that holds it in two decimals: 10
 * and "GiB", else the bytes themselves. A SETTING, NOT A READING: `fmtBytes`
 * rounds, so a change of a few bytes would read as from one size to the same.
 */
export function sizeIn(bytes: number): { count: number; unit: string } {
  for (const [unit, size] of SIZE_UNITS) {
    const hundredths = (bytes / size) * 100;
    if (bytes >= size && Number.isInteger(hundredths)) return { count: hundredths / 100, unit };
  }
  return { count: bytes, unit: bytes === 1 ? "byte" : "bytes" };
}

const TENTHS = { minimumFractionDigits: 1, maximumFractionDigits: 1 } as const;

/**
 * [sizeIn] as it is read: "10 GiB". ONE THAT NOBODY CHOSE, which the engine
 * reckons, comes to no such number: it is said to a tenth and rounded down,
 * "12.8 GiB", as the engine's own sentences say it (`objstore.SizeAbout`), and
 * a few bytes over ten as "10.0 GiB". Its editor has the bytes.
 */
function sizeWords(bytes: number): string {
  const { count, unit } = sizeIn(bytes);
  const about = SIZE_UNITS.find(([, size]) => bytes >= size && size >= 1024 ** 2);
  if (!about || (unit !== "KiB" && unit !== "bytes")) return `${count.toLocaleString()} ${unit}`;
  const [largest, size] = about;
  const tenths = Math.floor((bytes * 10 + 5) / size) / 10;
  return `${numberFormat(undefined, TENTHS).format(tenths)} ${largest}`;
}

/** A number of a setting, in the unit its name ends in. */
function amountWords(path: string, n: number): string {
  if (n === 0) return "0";
  switch (settingUnit(path)) {
    case "bytes":
      return sizeWords(n);
    case "MiB":
      return sizeWords(n * 1024 ** 2);
    case "seconds":
      return fmtSetting(n);
    case "hours":
      return fmtSetting(n * 3600);
    case "port":
      return String(n);
    default:
      return n.toLocaleString();
  }
}

/** What is said of a credential that is written out in the file, which the engine never sends. */
const HIDDEN_VALUE = "Set, not shown";

/** One entry of a list: a text as it is, a block by its id. */
function entryWords(entry: unknown): string {
  if (typeof entry !== "object" || entry === null) return String(entry);
  const { id } = entry as { id?: unknown };
  return typeof id === "string" && id !== "" ? id : JSON.stringify(entry);
}

/** What a value is called where the file's own word for it says little, by its setting. */
const CALLED: Readonly<Record<string, Readonly<Record<string, string>>>> = {
  "store.objects.backend": { nats: "Inside the fleet", s3: "In an S3 bucket" },
};

/** A value of a setting in words. An `undefined` one is nobody's: the file doesn't give it. */
export function settingWords(path: string, value: unknown): string {
  if (value === undefined || value === null) return "Not set";
  if (typeof value === "boolean") return value ? "On" : "Off";
  if (typeof value === "number") return amountWords(path, value);
  if (typeof value === "string") {
    if (value === "") return "Empty";
    const called = CALLED[path]?.[value];
    if (called) return called;
    if (value === REDACTED) return HIDDEN_VALUE;
    const seconds = settingUnit(path) === "duration" ? goSeconds(value) : null;
    return seconds === null ? value : fmtSetting(seconds);
  }
  const entries = Array.isArray(value)
    ? value.map(entryWords)
    : Object.entries(value).map(([key, held]) => `${key}=${String(held)}`);
  return entries.length === 0 ? "None" : entries.join(", ");
}

const FROM: Record<(typeof SETTING_SOURCES)[number], string> = {
  file: FROM_NODE_FILE,
  flag: "Command line",
  environment: "Environment",
  fleet: "Set for all nodes",
  default: "Default",
};

/** What gives a node a setting: `undefined` for one that nobody gives and that is empty. */
export function sourceWords(inForce: NodeSettingInForce | undefined): string {
  if (!inForce) return FROM.default;
  const from = (FROM as Record<string, string>)[inForce.from] ?? inForce.from;
  return inForce.by ? `${from} (${inForce.by})` : from;
}

/** What is left of a setting that is taken out of the file: "Default (6 hours)", where that is known. */
export function defaultWords(path: string, inForce: NodeSettingInForce | undefined): string {
  return inForce?.from === ("default" satisfies (typeof SETTING_SOURCES)[number])
    ? `${FROM.default} (${settingWords(path, inForce.value)})`
    : FROM.default;
}

/** What `block`, the settings of a node's file, holds at `path`, `undefined` where it gives nothing. */
export function fileGives(block: Record<string, unknown> | null, path: string): unknown {
  let at: unknown = block ?? undefined;
  for (const name of path.split(".")) {
    if (typeof at !== "object" || at === null || !Object.hasOwn(at, name)) return undefined;
    at = (at as Record<string, unknown>)[name];
  }
  return at;
}
