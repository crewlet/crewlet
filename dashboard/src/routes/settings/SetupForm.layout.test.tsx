/** The setup form where it is laid out: what a mark on a field does to the buttons under it. */
import { screen } from "@testing-library/react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, expect, test, vi } from "vitest";
import { commands, page, userEvent } from "vitest/browser";
import { LayerHost, ToastProvider } from "@crewlethq/ui";
import "~/test/layout.tsx";
import "~/styles/integrations.css";
import { laidOut } from "~/test/laidOut.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { eventually } from "~/test/settle.ts";
import type { SetupToolState } from "~/protocol/index.ts";
import { SetupForm } from "./SetupForm.tsx";

const WRONG = "Organization ID has to be three small letters.";
const tool: SetupToolState = {
  key: "acme",
  configured: false,
  enabled: false,
  satisfied: false,
  agents_waiting: [],
  requirements: [
    {
      field: "org",
      label: "Organization ID",
      kind: "text",
      config_path: "modules.acme.settings.org",
      required: true,
      present: false,
      resolved: false,
      format: "three small letters",
      pattern: "(?:[a-z]){3,3}",
    },
  ],
};

let root: Root | null = null;
let host: HTMLElement | null = null;

afterEach(() => {
  flushSync(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.unstubAllGlobals();
});

// SAVE IS HOW THE LAST FIELD IS USUALLY LEFT: the field is left as the button goes
// down, and a mark drawn there and then moves Save away before it comes up. A real
// mouse, since a click sent to the button lands wherever it is. Mutation: mark at once.
test.each([684, 390])(
  "a press on Save that leaves a wrong value is a press on Save at %ipx",
  async (width) => {
    const saves: string[] = [];
    vi.stubGlobal("fetch", (_: unknown, init?: RequestInit) => {
      if ((init?.method ?? "GET") !== "GET") saves.push(String(init?.body));
      return Promise.resolve(engineJson({ error: "invalid_input", message: "No." }, 400));
    });
    await page.viewport(width, 900);
    host = document.createElement("div");
    host.style.cssText = `width: ${width}px;`;
    document.body.append(host);
    root = createRoot(host);
    flushSync(() =>
      root!.render(
        <LayerHost>
          <ToastProvider>
            <SetupForm
              sections={[{ name: "Acme", tool }]}
              title="Acme"
              onClose={() => {}}
              onDone={() => {}}
            />
          </ToastProvider>
        </LayerHost>,
      ),
    );
    await document.fonts.ready;
    await userEvent.fill(screen.getByLabelText(/Organization ID/), "acme");
    await laidOut();
    const save = screen.getByRole("button", { name: /^(Save|Connect)/ });
    const box = save.getBoundingClientRect();
    // NEAR ITS TOP, where the least move of the button is felt.
    await commands.realClick(box.x + box.width / 2, box.y + 3);
    await eventually(() => expect(saves).toHaveLength(1));
    expect(saves[0]).toContain('"acme"');
    await eventually(() => expect(host!.textContent).toContain(WRONG));
    // THE MARK DOES TAKE A LINE, or this case would hold nothing.
    expect(save.getBoundingClientRect().top).toBeGreaterThan(box.top + 3);
  },
);
