import { afterEach, describe, expect, it, vi } from "vitest";
import { auth } from "./auth.ts";

afterEach(() => vi.restoreAllMocks());

describe("an export's download", () => {
  it("posts the secret as a form field to the export, never in its URL, and leaves no form behind", () => {
    const posted: { action: string; method: string; secret: string | null }[] = [];
    vi.spyOn(HTMLFormElement.prototype, "submit").mockImplementation(function (
      this: HTMLFormElement,
    ) {
      posted.push({
        action: this.getAttribute("action") ?? "",
        method: this.method,
        secret: new FormData(this).get("secret") as string | null,
      });
    });
    auth.downloadExport("0192f4c8-0000-7000-8000-000000000001", "s3cret");
    expect(posted).toEqual([
      { action: "/export/0192f4c8-0000-7000-8000-000000000001", method: "post", secret: "s3cret" },
    ]);
    expect(document.querySelector("form")).toBeNull();
  });
});
