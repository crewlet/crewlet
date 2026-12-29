/**
 * GitHub as the company's own code host: a connection to an installed module,
 * whose `link_hosts` row says how its pages are addressed and written.
 */

import type { LinkHost } from "~/contract/integrations.ts";

/** GitHub at `url`, with the company's `owners` there, or naming none. */
export function githubHost(owners?: string[], url = "https://github.com"): LinkHost {
  return {
    url,
    ...(owners ? { owners } : {}),
    app: {
      title: "GitHub",
      logo: '<svg id="GitHub"/>',
      forms: [
        {
          address: `${url}/{owner}/{name}/issues/{number}`,
          shown: "{repository}#{number}",
          change: false,
        },
        {
          address: `${url}/{owner}/{name}/pull/{number}`,
          shown: "{repository}#{number}",
          change: true,
        },
        {
          address: `${url}/{owner}/{name}/commit/{commit}`,
          shown: "{repository}@{commit}",
          change: false,
        },
        { address: `${url}/{owner}/{name}`, shown: "{repository}", change: false },
      ],
    },
  };
}

/** A host whose repositories stand in groups, as GitLab's do, at `url` with the company's `owners`. */
export function groupedHost(owners: string[], url = "https://git.example.com"): LinkHost {
  return {
    url,
    owners,
    app: {
      title: "Acme Forge",
      logo: '<svg id="Forge"/>',
      forms: [
        {
          address: `${url}/{repository}/-/issues/{number}`,
          shown: "{repository}#{number}",
          change: false,
        },
        {
          address: `${url}/{repository}/-/merge_requests/{number}`,
          shown: "{repository}!{number}",
          change: true,
        },
        { address: `${url}/{repository}`, shown: "{repository}", change: false },
      ],
    },
  };
}

/** The mark drawn in `el`: a vendor's own, the logo a module brought, or none. */
export function markIn(el: Element): string | null {
  const vendor = el.querySelector("[data-vendor]")?.getAttribute("data-vendor");
  return vendor ?? (el.querySelector("img") ? "logo" : null);
}
