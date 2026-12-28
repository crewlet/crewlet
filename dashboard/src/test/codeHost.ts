/**
 * GitHub as the company's own code host: a connection to an installed module,
 * whose `link_hosts` row says how its pages are addressed and written.
 */

import type { LinkHost } from "~/contract/integrations.ts";

/** GitHub at `url`, with the company's `owners` there, or naming none. */
export function githubHost(owners?: string[], url = "https://github.com"): LinkHost {
  return {
    kind: "module",
    url,
    ...(owners ? { owners } : {}),
    app: {
      title: "GitHub",
      logo: '<svg id="GitHub"/>',
      forms: [
        { address: `${url}/{owner}/{name}/issues/{number}`, shown: "{repository}#{number}" },
        { address: `${url}/{owner}/{name}/pull/{number}`, shown: "{repository}#{number}" },
        { address: `${url}/{owner}/{name}/commit/{commit}`, shown: "{repository}@{commit}" },
        { address: `${url}/{owner}/{name}`, shown: "{repository}" },
      ],
    },
  };
}

/** The mark drawn in `el`: a vendor's own, the logo a module brought, or none. */
export function markIn(el: Element): string | null {
  const vendor = el.querySelector("[data-vendor]")?.getAttribute("data-vendor");
  return vendor ?? (el.querySelector("img") ? "logo" : null);
}
