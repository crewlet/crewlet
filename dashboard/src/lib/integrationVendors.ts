/**
 * Each integration's mark, by its tool key (`INTEGRATION_TOOLS`): what the
 * integrations catalogue draws on a tile and Ask Crewlet on a vendor page card.
 */

import type { Vendor } from "@crewlethq/icons";
import type { INTEGRATION_TOOLS } from "~/contract/integrations.ts";

export const INTEGRATION_VENDORS: Record<keyof typeof INTEGRATION_TOOLS, Vendor> = {
  slack: "slack",
  atlassian: "atlassian",
  meta_ads: "meta-ads",
  apple_ads: "apple-ads",
  google_play: "google-play",
  google_cloud: "google-cloud",
  ssh: "ssh",
  admob: "google-admob",
  adsense: "google-adsense",
};
