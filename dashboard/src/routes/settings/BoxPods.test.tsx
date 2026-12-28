/**
 * What the boxes on Kubernetes use together: a bar for each thing the quota on their
 * namespace limits, and in words what is open, what it uses, and what is not known.
 */

import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";

import type { BoxPods } from "~/protocol/types.ts";
import { BoxPodsCard } from "./BoxPods.tsx";

afterEach(cleanup);

const GIB = 1024 ** 3;

/** Six boxes open, five measured, under a quota that limits all it can. */
const whole: BoxPods = {
  at: "2026-12-22T12:00:00Z",
  runs: 5,
  checks: 1,
  questions: 0,
  measured: 5,
  cores: 1.75,
  memory_bytes: 1.5 * GIB,
  quota: {
    pods: { used: 6, hard: 20 },
    requests_cores: { used: 3, hard: 16 },
    requests_memory_bytes: { used: 6 * GIB, hard: 64 * GIB },
    limits_cores: { used: 12, hard: 32 },
    limits_memory_bytes: { used: 24 * GIB, hard: 128 * GIB },
  },
};

/** Each bar on screen: its name, its words, and how much of it is full. */
const bars = () =>
  screen
    .queryAllByRole("meter")
    .map((bar) => [
      document.getElementById(bar.getAttribute("aria-labelledby") ?? "")?.textContent,
      bar.getAttribute("aria-valuetext"),
      Number(bar.getAttribute("aria-valuenow")) / Number(bar.getAttribute("aria-valuemax")),
    ]);

/** What the card says beside its bars, by term. */
function said(pods: BoxPods) {
  cleanup();
  const { container } = render(<BoxPodsCard pods={pods} />);
  return Object.fromEntries(
    [...container.querySelectorAll("dt")].map((term) => [
      term.textContent,
      term.parentElement?.querySelector("dd")?.textContent,
    ]),
  );
}

test("each thing the quota limits is a bar of what is taken, and nothing else is", () => {
  expect(said(whole)).toEqual({
    Open: "5 runs and 1 check",
    "In use": "1.75 cores and 1.5 GiB of memory, by the 5 measured so far",
  });
  expect(bars()).toEqual([
    ["Boxes", "6 of 20", 0.3],
    ["CPU set aside", "3 of 16 cores", 3 / 16],
    ["Memory set aside", "6.0 GiB of 64 GiB", 6 / 64],
    ["CPU ceilings", "12 of 32 cores", 12 / 32],
    ["Memory ceilings", "24 GiB of 128 GiB", 24 / 128],
  ]);
  said({ ...whole, quota: { requests_cores: { used: 0.5, hard: 1 } } });
  expect(bars()).toEqual([["CPU set aside", "0.5 of 1 core", 0.5]]);
});

// ASK CREWLET'S BOXES COUNT AMONG THE REST, which the quota holds alike. Mutation: leave
// them out of the count, or of what the measured are a part of.
test("a box of Ask Crewlet's is open like any other", () => {
  expect(said({ ...whole, questions: 2, measured: 6 })).toEqual({
    Open: "5 runs, 1 check and 2 for Ask Crewlet",
    "In use": "1.75 cores and 1.5 GiB of memory, by the 6 measured so far",
  });
  expect(screen.getByText("8")).toBeDefined();
});

// A LIMIT REACHED IS WHY A RUN WAITS, so its bar says so, and one closed at nothing is
// the fullest there is. Mutation: hand the bar the limit of nothing, which it draws as
// no limit, or say it of a bar with room, and this fails.
test("a limit that is reached says the next run waits", () => {
  const full = "Full. The next run waits until a box ends.";
  said(whole);
  expect(screen.queryByText(full)).toBeNull();
  said({ ...whole, quota: { pods: { used: 20, hard: 20 }, limits_cores: { used: 12, hard: 32 } } });
  expect(screen.getAllByText(full)).toHaveLength(1);
  said({ ...whole, quota: { pods: { used: 0, hard: 0 } } });
  expect(bars()).toEqual([["Boxes", "0 of 0", 1]]);
  expect(screen.getByText(full)).toBeDefined();
});

// NOT KNOWN IS NOT NONE: neither a use nobody measured nor a quota nobody could read is
// told as nothing, and no limit is told as that. Mutation: draw the absent use as 0, or
// say the one quota's words for the other's, and this fails.
test("what is not known is said in words, and nothing open is not", () => {
  const { cores: _cores, memory_bytes: _memory, quota: _quota, ...bare } = whole;
  expect(said({ ...bare, measured: 0 })).toEqual({
    Open: "5 runs and 1 check",
    "In use":
      "Not measured. The cluster measures a box within a minute, where it runs a metrics server.",
    Quota: "It can’t be read. The log of the node that counts the boxes says why.",
  });
  expect(bars()).toEqual([]);
  expect(said({ ...whole, measured: 6, quota: {} })).toEqual({
    Open: "5 runs and 1 check",
    "In use": "1.75 cores and 1.5 GiB of memory",
    Quota: "None. Only the cluster’s own size limits them.",
  });
  const none = { ...whole, runs: 0, checks: 0, measured: 0, cores: 0, memory_bytes: 0 };
  expect(said(none)).toEqual({ Open: "None" });
  expect(said({ ...none, questions: 1, cores: undefined })).toMatchObject({
    Open: "1 for Ask Crewlet",
  });
  expect(bars()).toHaveLength(5);
});
