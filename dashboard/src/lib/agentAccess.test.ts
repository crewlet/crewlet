import { expect, test } from "vitest";
import { boxWords, integrationWords, toolServerWords } from "./agentAccess.ts";

// A BOX NO RUN HAS READ SAYS SO rather than claiming what its image lacks.
test("a box is said by where it runs, its memory, and what a run found", () => {
  expect(boxWords({ cell: "direct" })).toBe(
    "A directory on the engine host, as the engine's user. No run has read it yet.",
  );
  expect(boxWords({ cell: "container", memory_bytes: 2 ** 31, observed: true })).toBe(
    "A container on the engine host, 2 GB of memory, with no browser and no container runtime.",
  );
  expect(
    boxWords({ cell: "direct", observed: true, browser: "firefox", container_runtime: "docker" }),
  ).toBe(
    "A directory on the engine host, as the engine's user, with a browser (firefox) and a container runtime (docker).",
  );
  expect(boxWords({ cell: "kubernetes" })).toBe(
    "A pod the engine started in its cluster, on another machine. No run has read it yet.",
  );
});

// WHAT AN AGENT MAY WRITE is named; what it may only read is left out.
test("a vendor is said with its level and the permissions it writes with", () => {
  expect(
    integrationWords({
      kind: "github",
      lane: "github",
      on: true,
      shared: false,
      permissions: { pull_requests: "write", issues: "read" },
    }),
  ).toBe("github (pull requests: write)");
  expect(
    integrationWords({
      kind: "google_analytics",
      lane: "google_analytics",
      on: true,
      shared: false,
      level_name: "Operate",
    }),
  ).toBe("google_analytics (Operate)");
  expect(integrationWords({ kind: "lounge", lane: "lounge", on: true, shared: false })).toBe(
    "lounge",
  );
});

// WHOSE ACCOUNT the vendor sees is part of what an agent may do there.
test("an integration used with the company's account says so", () => {
  expect(
    integrationWords({
      kind: "google_ads",
      lane: "google_ads",
      on: true,
      shared: true,
      level_name: "Read",
      scope: ["c-1"],
    }),
  ).toBe("google_ads (Read) on c-1, with the company's account");
});

// A SERVER GRANTED BY ITS DEFAULT GRANTS EVERY TOOL: what the lists do not name
// is said by the default, or by the server's own marks where there is none.
test("a tool server says its named tools and what every other tool does", () => {
  const none = { allow: [], approve: [], blocked: [] };
  expect(toolServerWords({ server: "pager", ...none, default: "allow" })).toBe(
    "pager: every tool runs directly",
  );
  expect(toolServerWords({ server: "pager", ...none })).toBe(
    "pager: every tool runs at the level its server marks it with",
  );
  expect(
    toolServerWords({
      server: "pager",
      allow: [],
      approve: ["delete"],
      blocked: [],
      default: "allow",
    }),
  ).toBe("pager: 1 tool needs a person's approval; every other tool runs directly");
  expect(
    toolServerWords({ server: "linear", allow: ["a", "b"], approve: [], blocked: ["c"], more: 3 }),
  ).toBe(
    "linear: 2 tools run directly, 1 tool blocked, 3 more named tools not shown; every other tool runs at the level its server marks it with",
  );
});

// WHERE AN AGENT ACTS is said: each scope entry by its label, the count past
// the shown ones, and an SSH host with how many read commands it admits.
test("an integration says where it acts", () => {
  expect(
    integrationWords({
      kind: "github",
      lane: "github",
      on: true,
      shared: false,
      permissions: { pull_requests: "write" },
      scope: ["r-1", "r-2"],
      scope_labels: { "r-1": "web", "r-2": "api" },
      scope_more: 4,
    }),
  ).toBe("github (pull requests: write) on web, api, 4 more");
  expect(
    integrationWords({
      kind: "ssh",
      lane: "ssh_read",
      on: true,
      shared: false,
      scope: ["db-1"],
      commands: [{ host: "db-1", run: ["df -h", "uptime"], more: 1 }],
    }),
  ).toBe("ssh on db-1 (3 read commands)");
});
