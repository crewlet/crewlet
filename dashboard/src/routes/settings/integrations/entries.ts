/**
 * The third-party apps this build serves (`CATALOG`), and a tool's state off
 * the engine's roll-up of it (`entryState`): what the directory, an app's page
 * and peek, the setup steps and Settings' widget on Home all name a tool by.
 *
 * A MODULE OF ITS OWN, never exported from `catalogue.tsx`: Home's board
 * (`routes/home/board/registry.tsx`) loads every widget module with Home, so
 * the widget that took these from `catalogue.tsx` fetched the whole catalogue
 * on every visit to Home.
 *
 * An app is the tool, not the engine's plumbing for it. Atlassian is one entry
 * although the engine reaches it over three surfaces (Jira, Confluence and the
 * Forge relay), because that is how the company thinks of it; its state is the
 * ENGINE's roll-up of its surfaces (`integration.Rollup`, sent as the answer's
 * `tools`).
 */

import type { Vendor } from "@crewlethq/icons";
import type { Tone } from "@crewlethq/ui";
import type { ModuleCategory, ModuleRow } from "~/contract/modules.ts";
import type { SetupToolState } from "~/contract/setup.ts";
import {
  INTEGRATION_TOOLS,
  type IntegrationRow,
  type IntegrationTool,
} from "~/contract/integrations.ts";
import { growthProductName } from "~/components/growth/words.ts";
import { INTEGRATION_VENDORS } from "~/lib/integrationVendors.ts";
import { TOOL_TONE } from "~/lib/toolState.ts";

/** One engine surface behind a tool: the key the API row carries, named. */
export interface Surface {
  key: string;
  name: string;
}

export interface Entry {
  key: string;
  name: string;
  /**
   * What the tool covers for the company, in one sentence: the line a tile
   * carries when nothing is owed on it, and the line under its name on its
   * page.
   *
   * A SENTENCE RATHER THAN A CATEGORY. It read "Team communication" and
   * "Code and pull requests", which named a shelf in a shop: every reader
   * already knows what Slack is, and what they did not know is what the
   * engine reaches there: the channels and threads, the zones and DNS, the
   * alerts a monitor routes by its tags.
   *
   * AND NEVER HOW EACH AGENT GETS IN. That is the story's `identity`, which
   * the page draws under "Each agent" beside this line, so a line that said
   * it too ("Each agent posts as its own bot" over "Each agent posts as its
   * own Slack app") said one fact twice on every page.
   */
  description: string;
  /** The app's mark, for an app this build has itself; a module brings its own logo. */
  vendor?: Vendor;
  /** The installed module this is a connection to. `asks`: it has a tool whose calls an administrator allows. */
  module?: { name: string; category: ModuleCategory; logo: string; asks: boolean };
  /** The API rows that together are this tool. Most tools have one. */
  surfaces: Surface[];
  /**
   * This tool's page on docs.crewlet.com, `docs/integrations/<doc>.md` in the
   * engine's tree, for the one tile that has nothing a person can do from
   * here: Learn more. A module has none: what it says of itself is on its own
   * page in the store.
   */
  doc?: string;
}

/**
 * How a sentence on this screen names each surface.
 *
 * WHICH surfaces make up a tool, and in what order, is the engine's
 * (`INTEGRATION_TOOLS`, held against `integration.Tools`); only the words are
 * this screen's. Atlassian's organization is first because it is where an
 * agent's account is created, and the two products are what that account
 * then works in.
 */
const SURFACE_NAMES: Record<string, string> = {
  slack: "Slack",
  atlassian: "Organization",
  confluence: "Confluence",
  jira: "Jira",
  forge: "Forge relay",
  github: "GitHub",
  gitlab: "GitLab",
  datadog: "Datadog",
  cloudflare: "Cloudflare",
  expo: "Expo",
  digitalocean: "DigitalOcean",
  scaleway: "Scaleway",
  aws: "AWS",
  google_cloud: "Google Cloud",
  ssh: "SSH",
  meta_ads: "Meta Ads Manager",
  app_store_connect: "App Store Connect",
  apple_ads: "Apple Ads",
  google_analytics: "Google Analytics",
  admob: "AdMob",
  adsense: "AdSense",
  google_ads: "Google Ads",
  search_console: "Search Console",
  google_play: "Google Play",
};

/** The tool an engine surface belongs to (`google_cloud` is Google Cloud's). */
export function entryOfSurface(key: string): Entry | undefined {
  return CATALOG.find((e) => e.surfaces.some((s) => s.key === key));
}

/** One tool's surfaces, in the engine's grouping, named for this screen. */
function surfacesOf(tool: keyof typeof INTEGRATION_TOOLS): Surface[] {
  return INTEGRATION_TOOLS[tool].map((key) => ({ key, name: SURFACE_NAMES[key] ?? key }));
}

/**
 * The catalogue: every tool this build serves, in the console's own words.
 * The surface keys match the `integrations` answer's rows and the tool keys
 * its `tools`, so the three join by name.
 */
export const CATALOG: Entry[] = [
  {
    key: "slack",
    name: "Slack",
    description: "Mentions, threads and direct messages in your workspace.",
    vendor: INTEGRATION_VENDORS.slack,
    surfaces: surfacesOf("slack"),
    doc: "slack",
  },
  {
    key: "atlassian",
    name: "Atlassian",
    description: "Jira issues and Confluence pages.",
    vendor: INTEGRATION_VENDORS.atlassian,
    surfaces: surfacesOf("atlassian"),
    doc: "jira",
  },
  {
    key: "github",
    name: "GitHub",
    description: "Issues, pull requests and failed checks.",
    vendor: INTEGRATION_VENDORS.github,
    surfaces: surfacesOf("github"),
    doc: "github",
  },
  {
    key: "gitlab",
    name: "GitLab",
    description: "Merge requests, pipelines and code.",
    vendor: INTEGRATION_VENDORS.gitlab,
    surfaces: surfacesOf("gitlab"),
    doc: "gitlab",
  },
  {
    key: "datadog",
    name: "Datadog",
    description: "Alerts reach seats by tag.",
    vendor: INTEGRATION_VENDORS.datadog,
    surfaces: surfacesOf("datadog"),
    doc: "datadog",
  },
  {
    key: "cloudflare",
    name: "Cloudflare",
    description: "Zones, cache and DNS.",
    vendor: INTEGRATION_VENDORS.cloudflare,
    surfaces: surfacesOf("cloudflare"),
    doc: "cloudflare",
  },
  {
    key: "scaleway",
    name: "Scaleway",
    description: "Projects, servers, networks and storage.",
    vendor: INTEGRATION_VENDORS.scaleway,
    surfaces: surfacesOf("scaleway"),
    doc: "scaleway",
  },
  {
    key: "expo",
    name: "Expo",
    description: "EAS builds, updates and submissions.",
    vendor: INTEGRATION_VENDORS.expo,
    surfaces: surfacesOf("expo"),
    doc: "expo",
  },
  {
    key: "meta_ads",
    name: "Meta Ads Manager",
    description:
      "Ad accounts, campaigns, ad sets, budgets and insights for Facebook and Instagram ads.",
    vendor: INTEGRATION_VENDORS.meta_ads,
    surfaces: surfacesOf("meta_ads"),
    doc: "meta-ads",
  },
  {
    key: "app_store_connect",
    name: growthProductName("app_store_connect"),
    description: "Apps, listings, reviews and replies, TestFlight, prices, sales and analytics.",
    vendor: INTEGRATION_VENDORS.app_store_connect,
    surfaces: surfacesOf("app_store_connect"),
    doc: "app-store-connect",
  },
  {
    key: "apple_ads",
    name: "Apple Ads",
    description:
      "Campaigns, ad groups, keywords, budgets and reports for App Store and Apple Maps ads.",
    vendor: INTEGRATION_VENDORS.apple_ads,
    surfaces: surfacesOf("apple_ads"),
    doc: "apple-ads",
  },
  {
    key: "google_play",
    name: "Google Play",
    description: "Store listings, reviews and replies, releases, products, prices and vitals.",
    vendor: INTEGRATION_VENDORS.google_play,
    surfaces: surfacesOf("google_play"),
    doc: "google-play",
  },
  {
    key: "digitalocean",
    name: "DigitalOcean",
    description: "Droplets, Kubernetes, databases and DNS.",
    vendor: INTEGRATION_VENDORS.digitalocean,
    surfaces: surfacesOf("digitalocean"),
    doc: "digitalocean",
  },
  {
    key: "aws",
    name: "AWS",
    description: "EC2, ECS, EKS, Lambda, RDS, S3 and CloudWatch.",
    vendor: INTEGRATION_VENDORS.aws,
    surfaces: surfacesOf("aws"),
    doc: "aws",
  },
  {
    key: "google_cloud",
    name: "Google Cloud",
    description: "Projects, VMs, GKE, Cloud Run and Cloud SQL.",
    vendor: INTEGRATION_VENDORS.google_cloud,
    surfaces: surfacesOf("google_cloud"),
    doc: "google-cloud",
  },
  {
    key: "ssh",
    name: "SSH",
    description: "Your own servers, over SSH.",
    // NO THIRD PARTY: SSH is a protocol, so the kit draws Crewlet's own key for
    // it, never the brand mark the built-in services carry.
    vendor: INTEGRATION_VENDORS.ssh,
    surfaces: surfacesOf("ssh"),
    doc: "ssh",
  },
  {
    key: "google_analytics",
    name: "Google Analytics",
    description: "Properties, traffic and conversion reports, and every setting.",
    vendor: INTEGRATION_VENDORS.google_analytics,
    surfaces: surfacesOf("google_analytics"),
    doc: "google-analytics",
  },
  {
    key: "admob",
    name: "AdMob",
    description: "App earnings, ad units and mediation, and every setting the API offers.",
    vendor: INTEGRATION_VENDORS.admob,
    surfaces: surfacesOf("admob"),
    doc: "admob",
  },
  {
    key: "adsense",
    name: "AdSense",
    description:
      "Website earnings, sites, ad units, channels and policy alerts, and every setting the API offers.",
    vendor: INTEGRATION_VENDORS.adsense,
    surfaces: surfacesOf("adsense"),
    doc: "adsense",
  },
  {
    key: "google_ads",
    name: "Google Ads",
    description: "Campaigns, budgets, bids, ads and reports, spend held to your caps.",
    vendor: INTEGRATION_VENDORS.google_ads,
    surfaces: surfacesOf("google_ads"),
    doc: "google-ads",
  },
  {
    key: "search_console",
    name: "Search Console",
    description:
      "Search performance, sitemaps, URL inspection, verification and Indexing API notices.",
    vendor: INTEGRATION_VENDORS.search_console,
    surfaces: surfacesOf("search_console"),
    doc: "google-search-console",
  },
];

/** A tool's rolled-up state: the pill under its name, and what is owed when something is. */
export interface EntryState {
  /**
   * The word in the badge: the engine's roll-up label — a phase's own label,
   * or Connecting, Paused, Not in use.
   *
   * A TOOL'S OWN PAGE CARRIES IT WHATEVER IT SAYS, Not in use included: it is
   * the page's one statement about the tool. The DIRECTORY draws a state only
   * for a tool the company set up (its rows, in `Directory.tsx`), and an
   * unconnected row draws none: the same word on every one of them would be a
   * column a reader learns to skip. EMPTY only while no roll-up for an
   * unconfigured tool is in hand, before the integrations answer arrives.
   */
  tag: string;
  tone: Tone;
  /** Drawn outlined when the tool is absent or paused, filled when it is live. */
  outline: boolean;
  /**
   * Whether the engine or the third-party app is mid-flight on this card.
   *
   * A CARD IN MOTION OFFERS NOTHING, which is what this exists to say. It is
   * the window between a connect and the loop's first report, and the one
   * between asking for a disconnect and its finishing: a person has nothing
   * to do in either, and a button beside "Connecting" invites them to act on
   * a card whose state is about to change under them.
   */
  busy?: boolean;
  /** The engine's one sentence on why, about `surface`. */
  reason?: string;
  /** The surface the state was taken from. */
  surface?: string;
}

export type Present = { surface: Surface; row: IntegrationRow };

/**
 * An entry for each connection to an installed module, and for each module
 * nobody has connected: what the catalogue says of an app, in the module's own
 * words. A CONNECTION UNDER A NAME OF ITS OWN SAYS IT, so two accounts of one
 * app are told apart wherever one is named.
 */
export function moduleEntries(
  rows: ReadonlyMap<string, IntegrationRow>,
  setup: ReadonlyMap<string, SetupToolState> = new Map(),
  installed: readonly ModuleRow[] = [],
): Entry[] {
  const keys = new Set([
    ...[...rows.values()].filter((r) => r.module).map((r) => r.key),
    ...[...setup.values()].filter((t) => t.module).map((t) => t.key),
  ]);
  return [...keys].sort().map((key) => {
    const row = rows.get(key);
    const state = setup.get(key)?.module;
    const of = state?.name ?? row?.module ?? key;
    const module = installed.find((m) => m.name === of);
    const title = state?.title ?? row?.title ?? module?.title ?? of;
    const name = key === of ? title : `${title} (${key})`;
    return {
      key,
      name,
      description: module?.summary ?? "",
      module: {
        name: of,
        category: state?.category ?? module?.category ?? "other",
        logo: module?.logo ?? "",
        asks: module?.asks.tools.some((t) => t.asks !== "") ?? false,
      },
      surfaces: [{ key, name }],
    };
  });
}

export function presentSurfaces(entry: Entry, rows: Map<string, IntegrationRow>): Present[] {
  return entry.surfaces
    .map((s) => ({ surface: s, row: rows.get(s.key) }))
    .filter((p): p is Present => p.row !== undefined);
}

/**
 * A tool's card state, from the ENGINE's roll-up of it.
 *
 * NO RULE LIVES HERE. Which surface's word wins, when a ready phase still
 * needs a person and what a surface no pass converges reads as are decided
 * once, in `integration.Rollup`, and arrive as `tools` on the answer. This
 * screen used to decide them itself — its own copy of the phase order, its own
 * ingress override, its own reading of the setup listing — and the copy had
 * drifted: a card being disconnected drew neutral while the surface it named
 * drew amber. What is left is presentation: which tone and outline a state
 * takes, and that a tool with no configured surface takes the roll-up's word
 * only when it is "Not in use" — in the neutral outline, see [EntryState.tag] —
 * and never a state a surface the rows no longer carry would draw.
 */
export function entryState(
  entry: Entry,
  rows: Map<string, IntegrationRow>,
  tools: IntegrationTool[] | undefined,
): EntryState {
  const tool = tools?.find((t) => t.key === entry.key);
  if (presentSurfaces(entry, rows).length === 0) {
    // NOTHING CONFIGURED IS NOT IN USE WHATEVER THE ROLL-UP SAYS. The rows
    // are the fresher half (see `actionFor`, in `catalogue.tsx`), and a
    // roll-up still describing a surface the rows no longer carry would draw
    // a state over a tile whose only action is Connect.
    return { tag: tool?.state === "not_in_use" ? tool.label : "", tone: "neutral", outline: true };
  }
  if (!tool) {
    // AN ANSWER WITH NO ROLL-UP FOR A TOOL IT HAS ROWS FOR cannot be judged
    // here, and inventing a state is the one thing this screen must not do.
    return { tag: "Status unavailable", tone: "neutral", outline: true, busy: true };
  }
  return {
    tag: tool.label,
    tone: TOOL_TONE[tool.state] ?? "neutral",
    outline: tool.state === "not_in_use",
    // NOT CONNECTED IS THE ENGINE MID-FLIGHT, or a node that cannot say:
    // nothing a person does moves the card, so it offers nothing.
    busy: tool.state === "not_connected",
    reason: tool.reason,
    surface: tool.surface,
  };
}
