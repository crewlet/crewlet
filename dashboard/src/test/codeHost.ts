/**
 * The company's apps as `link_hosts` answers them: each a connection to an
 * installed module, whose row says how its pages are addressed and written.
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

/** A chat at `url`, a workspace of the company's, whose file says where a message is. */
export function chatHost(url: string): LinkHost {
  return {
    url: `${url}/archives`,
    app: {
      title: "Acme Lounge",
      logo: '<svg id="Lounge"/>',
      forms: [
        {
          address: `${url}/archives/{channel}/{message}`,
          shown: `Message in ${new URL(url).host}`,
          change: false,
        },
      ],
    },
  };
}

/** The mark drawn in `el`: the logo a module brought, or none. */
export function markIn(el: Element): "logo" | null {
  return el.querySelector("img.module-logo") ? "logo" : null;
}
