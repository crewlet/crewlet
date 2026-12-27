/** The panel one setting of a node is typed in: what it opens on, what it adds, and what it refuses. */

import { Announcer } from "@crewlethq/ui";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, test, vi } from "vitest";
import type { NodeSetting, NodeSettingInForce } from "~/contract/nodeSettings.ts";
import { REDACTED } from "~/lib/format.ts";
import { settingKind } from "~/lib/nodeSettingChange.ts";
import { pick } from "~/testing.tsx";
import { NodeSettingEditor } from "./NodeSettingEditor.tsx";
import { SETTINGS } from "./nodeSettingsFixtures.ts";

afterEach(cleanup);

const added = vi.fn<(value: unknown) => void>();

/** Opens the panel of the setting at `path`, whose value is `held` in the file and `runs` on the node. */
function open(path: string, held?: unknown, runs?: Partial<NodeSettingInForce>, over = {}) {
  added.mockReset();
  const setting: NodeSetting = { ...SETTINGS.find((s) => s.path === path)!, ...over };
  const kind = settingKind(setting, held);
  if (!kind) throw new Error(`${path} is changed in the file itself`);
  render(
    <>
      <NodeSettingEditor
        kind={kind}
        setting={setting}
        held={held}
        inForce={{ path, value: held, from: "default", ...runs }}
        onAdd={added}
        onClose={() => {}}
      />
      <Announcer label="Announcements" />
    </>,
  );
}

const add = () => screen.getByRole("button", { name: "Add change" });
const isHeld = () => add().getAttribute("aria-disabled") === "true";
const typed = (value: string) =>
  fireEvent.change(screen.queryByRole("spinbutton") ?? screen.getByRole("textbox"), {
    target: { value },
  });

/** Presses Add, and says what that added: nothing where the panel holds it. */
function adds(): unknown {
  fireEvent.click(add());
  return added.mock.calls.length === 0 ? "nothing" : added.mock.calls.at(-1)![0];
}

describe("the panel of a setting", () => {
  // Mutations: open on the default rather than on what the file has; add what is there already.
  test("opens on what the file has, and adds nothing until that is another", () => {
    open("node.max_concurrent", 4, { from: "file" });
    const field = screen.getByRole("spinbutton");
    expect(field).toHaveProperty("value", "4");
    expect(isHeld()).toBe(true);
    typed("8");
    expect(isHeld()).toBe(false);
    expect(adds()).toBe(8);
    typed("4");
    expect(isHeld()).toBe(true);
  });

  // Mutation: send the value, and have the node refuse it.
  test("refuses what the setting doesn't take, with its bounds", () => {
    open("node.max_concurrent", 4);
    typed("0");
    expect(screen.getAllByText("It takes 1 to 100.").length).toBeGreaterThan(0);
    expect(isHeld()).toBe(true);
    expect(adds()).toBe("nothing");
  });

  // EMPTY IS OUT OF THE FILE, where the node goes by its default.
  // Mutation: add an empty text, or 0.
  test("takes the setting out of the file where its field is emptied", () => {
    for (const [path, held] of [
      ["node.max_concurrent", 4],
      ["stream.store_max_bytes", 10 * 1024 ** 3],
      ["api.external_url", "https://crew.example.com"],
      ["platform_mail.key", "${MAIL_KEY}"],
      ["backup.interval", "6h"],
    ] as const) {
      open(path, held);
      typed("");
      expect(adds(), path).toBeNull();
      cleanup();
    }
  });

  test("offers what a setting can be, and its default by what that is", () => {
    open("logging.stderr", undefined, { value: true });
    expect(screen.getByRole("radio", { name: "Default (On)" }).getAttribute("aria-checked")).toBe(
      "true",
    );
    fireEvent.click(screen.getByRole("radio", { name: "Off" }));
    expect(adds()).toBe(false);
    cleanup();
    open("logging.level", "info");
    pick(screen.getByRole("combobox", { name: "Log level" }), "debug");
    expect(adds()).toBe("debug");
    pick(screen.getByRole("combobox", { name: "Log level" }), /^Default/);
    expect(adds()).toBeNull();
  });

  // Mutations: show the bytes; read the size in another unit than it is typed in.
  test("takes a size and a length of time as a person says them", () => {
    open("stream.store_max_bytes", 10 * 1024 ** 3);
    expect(screen.getByRole("textbox")).toHaveProperty("value", "10 GiB");
    typed("12.5 GiB");
    expect(adds()).toBe(12.5 * 1024 ** 3);
    cleanup();
    open("backup.interval", "90m");
    typed("120");
    expect(adds()).toBe("2h");
  });

  // Mutation: lose an entry that nobody touched.
  test("changes one entry of a map or a list, and leaves the others", () => {
    open("node.labels", { zone: "eu", disk: "fast" });
    const values = screen.getAllByRole("textbox", { name: /Value/ });
    fireEvent.change(values[0]!, { target: { value: "us" } });
    expect(adds()).toEqual({ zone: "us", disk: "fast" });
    cleanup();
    open("node.roles", ["data", "seats"]);
    fireEvent.click(screen.getByRole("button", { name: /^Remove seats/ }));
    expect(adds()).toEqual(["data"]);
  });

  // THE FILE HOLDS THE NAME, and so does the field, whatever the setting takes.
  // Mutation: open on the value that the name stands for, which would write that into the file.
  test("shows a variable by its name, also where the setting takes a number", () => {
    open("api.port", "${PORT}", { value: 8080, from: "file" });
    expect(screen.getByRole("textbox")).toHaveProperty("value", "${PORT}");
    typed("9090");
    expect(adds()).toBe(9090);
  });
});

describe("a credential", () => {
  // IT WOULD BE ON THE PAGE, IN THE REQUEST AND IN THE FILE.
  // Mutation: take what is typed.
  test("is named by its variable, and never typed", () => {
    open("platform_mail.key", "${MAIL_KEY}");
    typed("hunter2");
    expect(screen.getAllByText(/^Name the variable that holds it/).length).toBeGreaterThan(0);
    expect(adds()).toBe("nothing");
    typed("${NEW_KEY}");
    expect(adds()).toBe("${NEW_KEY}");
  });

  // ONE THAT THE FILE WRITES OUT ISN'T SENT, so its field is empty, and that says nothing yet.
  // Mutations: show what stands for it, as though it were a name; take it out as the panel is opened.
  test("that the file writes out is left alone until somebody names another", () => {
    open("platform_mail.key", REDACTED);
    expect(screen.getByRole("textbox")).toHaveProperty("value", "");
    expect(isHeld()).toBe(true);
    expect(adds()).toBe("nothing");
    typed("${MAIL_KEY}");
    expect(adds()).toBe("${MAIL_KEY}");
    typed("");
    expect(adds()).toBeNull();
  });
});
