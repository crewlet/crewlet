import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import type { CodeBlobAnswer } from "~/protocol/index.ts";
import { COPY_MAX_BYTES, FileBytes, copyHeld } from "./FileActions.tsx";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const blob = (extra: Partial<CodeBlobAnswer> = {}) =>
  ({ path: "a.go", oid: "a".repeat(40), size: 10, lines: 1, ...extra }) as CodeBlobAnswer;

// COPY IS HELD PAST ITS BOUND, for a binary file and an empty one. Mutation: hold at
// another bound, and this fails.
test("Copy is held past 1 MiB, for a binary file and for an empty one", () => {
  expect(copyHeld(blob({ size: COPY_MAX_BYTES }))).toBeUndefined();
  expect(copyHeld(blob({ size: COPY_MAX_BYTES + 1 }))).toBe(
    "This file is 1.0 MiB: copy one past 1 MiB from Raw.",
  );
  expect(copyHeld(blob({ binary: true }))).toMatch(/^A binary file/);
  expect(copyHeld(blob({ size: 0, lines: 0 }))).toBe("This file is empty.");
});

// RAW, DOWNLOAD AND A COPY THAT MUST READ wait for the commit. Mutation: link the
// branch while the commit is unknown, and this fails.
test("Raw, Download and Copy wait for the commit the file was read at", () => {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(null, { status: 405 })),
  );
  render(<FileBytes repo="web" path="a.go" commit="" file={blob()} loaded={null} />);
  for (const name of ["Raw", "Download a.go", "Copy the file's contents"]) {
    const held = screen.getByRole("button", { name });
    expect(held.getAttribute("aria-disabled"), name).toBe("true");
  }
  expect(screen.queryByRole("link")).toBeNull();
});
