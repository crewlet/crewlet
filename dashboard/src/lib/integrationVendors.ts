/**
 * Each integration's mark, by its tool key (`INTEGRATION_TOOLS`): what the
 * integrations catalogue draws on a tile and Ask Crewlet on a vendor page card.
 */

import type { Vendor } from "@crewlethq/icons";
import type { INTEGRATION_TOOLS } from "~/contract/integrations.ts";

export const INTEGRATION_VENDORS: Record<keyof typeof INTEGRATION_TOOLS, Vendor> = {
  slack: "slack",
  mattermost: "mattermost",
  atlassian: "atlassian",
  github: "github",
  gitlab: "gitlab",
  datadog: "datadog",
  cloudflare: "cloudflare",
  scaleway: "scaleway",
  expo: "expo",
  meta_ads: "meta-ads",
  app_store_connect: "app-store-connect",
  apple_ads: "apple-ads",
  google_play: "google-play",
  digitalocean: "digitalocean",
  aws: "aws",
  google_cloud: "google-cloud",
  ssh: "ssh",
  google_analytics: "google-analytics",
  admob: "google-admob",
  adsense: "google-adsense",
  google_ads: "google-ads",
  search_console: "google-search-console",
};
