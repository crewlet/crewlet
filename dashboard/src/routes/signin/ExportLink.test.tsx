import { describe, expect, it, vi, afterEach } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { ExportLink } from "./ExportLink.tsx";
import { auth, RestError } from "~/protocol/index.ts";

afterEach(() => vi.restoreAllMocks());

describe("an export link", () => {
  it("reads the export with the secret beside the id and downloads it the same way", async () => {
    const view = vi.spyOn(auth, "viewExport").mockResolvedValue({
      id: "0192f4c8-0000-7000-8000-000000000001",
      state: "ready",
      size_bytes: 2048,
      expires_at: "2030-01-08T09:00:00Z",
    });
    const download = vi.spyOn(auth, "downloadExport").mockImplementation(() => undefined);
    render(<ExportLink link="0192f4c8-0000-7000-8000-000000000001.s3cret" />);
    await screen.findByText("Your company export is ready");
    expect(view).toHaveBeenCalledWith("0192f4c8-0000-7000-8000-000000000001", "s3cret");
    fireEvent.click(screen.getByRole("button", { name: "Download the archive" }));
    await waitFor(() =>
      expect(download).toHaveBeenCalledWith("0192f4c8-0000-7000-8000-000000000001", "s3cret"),
    );
    expect(view).toHaveBeenCalledTimes(2);
  });

  it("says what a download met when the export moved on since the screen opened, and posts nothing", async () => {
    vi.spyOn(auth, "viewExport")
      .mockResolvedValueOnce({
        id: "0192f4c8-0000-7000-8000-000000000001",
        state: "ready",
        size_bytes: 2048,
        expires_at: "2030-01-08T09:00:00Z",
      })
      .mockRejectedValueOnce(
        new RestError(
          410,
          { error: "export_expired", message: "This export's link has expired." },
          null,
          true,
        ),
      );
    const download = vi.spyOn(auth, "downloadExport").mockImplementation(() => undefined);
    render(<ExportLink link="0192f4c8-0000-7000-8000-000000000001.s3cret" />);
    fireEvent.click(await screen.findByRole("button", { name: "Download the archive" }));
    await screen.findByText("This export link has expired");
    expect(download).not.toHaveBeenCalled();
  });

  it("says an expired link has expired", async () => {
    vi.spyOn(auth, "viewExport").mockRejectedValue(
      new RestError(
        410,
        { error: "export_expired", message: "This export's link has expired." },
        null,
        true,
      ),
    );
    render(<ExportLink link="id.secret" />);
    await screen.findByText("This export link has expired");
  });

  it("names an incomplete link without reading anything", () => {
    const view = vi.spyOn(auth, "viewExport");
    render(<ExportLink link="no-secret" />);
    expect(screen.getByText("This export link is incomplete")).toBeTruthy();
    expect(view).not.toHaveBeenCalled();
  });
});
