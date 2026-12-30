/**
 * A DIALOG'S FOOT KEEPS ITS ROW, measured. A write control in the foot drew its
 * refusal in the foot's own wrapping row, so the primary action and the
 * refusal fell onto left-aligned lines of their own under the foot and Cancel
 * stood alone at its end. With the refusal above the foot, the foot is the
 * height it is without one and its two buttons share a line, at its end.
 *
 * WHAT A PRESS CAME TO STANDS ON THAT FOOT, WHOLE, whatever the body is made of and however far
 * it is scrolled, and takes no room while there is nothing to say.
 *
 * AND A LIST OPENED IN A DIALOG IS OVER IT: the dialog stands on the body, and the list was drawn
 * in the page's layer below it, where it could be seen by nobody and pressed by nobody.
 */
import "~/test/layout.tsx";
import { afterEach, expect, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import type { ReactElement, ReactNode } from "react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { AppShell, Button, Callout, FormField, Input, Select } from "@crewlethq/ui";
import { ConfirmModal, Modal, type ConfirmModalProps, type ModalProps } from "./Modal.tsx";
import { WriteButton } from "./WriteButton.tsx";
import type { Act } from "~/lib/useAct.ts";
import { laidOut } from "~/test/laidOut.ts";
import { eventually } from "~/test/settle.ts";

let root: Root | null = null;

afterEach(() => {
  flushSync(() => root?.unmount());
  root = null;
  document.body.querySelectorAll("[data-host]").forEach((el) => el.remove());
});

function approve(refused: boolean): Act<"code_review_change"> {
  return {
    access: { can: true, as: "jane", acts: ["code_review_change"] },
    busy: false,
    refusal: refused
      ? {
          sentence:
            "That change is not yours to make here, and nothing was written. Ask whoever owns it.",
          hint: "",
          hostRefusal: "",
          retryable: false,
          grants: [],
          reason: "",
        }
      : null,
    run: vi.fn(async () => null),
    retry: vi.fn(async () => null),
    dismiss: vi.fn(),
  };
}

/** The foot's box and its two buttons', with the press refused or not. */
function measure(refused: boolean) {
  const host = document.createElement("div");
  host.dataset.host = "";
  document.body.append(host);
  root = createRoot(host);
  flushSync(() =>
    root!.render(
      <Modal
        open
        size="md"
        title="Approve web!1"
        onClose={() => {}}
        footer={
          <>
            <Button variant="secondary">Cancel</Button>
            <WriteButton write={approve(refused)} variant="primary" onPress={() => {}}>
              Approve
            </WriteButton>
          </>
        }
      >
        <p>Looks good.</p>
      </Modal>,
    ),
  );
  const foot = document.querySelector(".crewlet-modal__footer")!.getBoundingClientRect();
  const box = (name: string) =>
    [...document.querySelectorAll(".crewlet-modal__footer button")]
      .find((b) => b.textContent === name)!
      .getBoundingClientRect();
  const out = { foot, cancel: box("Cancel"), approve: box("Approve") };
  flushSync(() => root!.unmount());
  root = null;
  host.remove();
  return out;
}

test("a refused primary action keeps the dialog's foot on one row, at its end", async () => {
  await page.viewport(1440, 900);
  const calm = measure(false);
  const refused = measure(true);
  expect(refused.foot.height).toBe(calm.foot.height);
  expect(refused.approve.top).toBe(refused.cancel.top);
  expect(refused.approve.left).toBeGreaterThan(refused.cancel.right);
  expect(refused.approve.right).toBe(calm.approve.right);
});

/** A refusal that takes several lines in a dialog of any width. */
const REFUSED = (
  <Callout variant="danger" title="Nothing was saved">
    <ul>
      <li>The engine cannot run its reader where the rest of the company runs.</li>
      <li>The key it was given is not one the company holds. Save the key first.</li>
      <li>The seat it names has left the company. Choose somebody who is in it.</li>
    </ul>
  </Callout>
);

/** More lines than any window here holds. */
const LINES = Array.from({ length: 40 }, (_, line) => <p key={line}>Line {line + 1}</p>);

/** More fields than any window here holds, each with something on its label's line. */
const FIELDS = Array.from({ length: 16 }, (_, field) => (
  <FormField key={field} label={`Field ${field + 1}`} labelAction={<span>Choose</span>}>
    {({ id }) => <Input id={id} />}
  </FormField>
));

const dialog = (
  shape: Partial<ModalProps>,
  outcome: ModalProps["outcome"] = REFUSED,
  holds: ReactElement[] = LINES,
) => (
  <Modal
    {...shape}
    open
    title="Set it up"
    onClose={() => {}}
    outcome={outcome}
    footer={<Button variant="primary">Save</Button>}
  >
    {shape.fill ? <div style={{ overflowY: "auto" }}>{holds}</div> : holds}
  </Modal>
);

const confirmation = (
  shape: ConfirmModalProps["shape"],
  outcome: ModalProps["outcome"] = REFUSED,
  holds: ReactElement[] = LINES,
) => (
  <ConfirmModal
    open
    shape={shape}
    title="Stop it?"
    onClose={() => {}}
    onConfirm={() => {}}
    outcome={outcome}
  >
    {holds}
  </ConfirmModal>
);

/** Draw one dialog: its body, the place for what its press came to, and its foot. */
function draw(asked: ReactElement) {
  const host = document.createElement("div");
  host.dataset.host = "";
  document.body.append(host);
  root = createRoot(host);
  flushSync(() => root!.render(asked));
  const part = (name: string) => document.querySelector<HTMLElement>(`.${name}`)!;
  return {
    body: part("crewlet-modal__body"),
    place: part("modal-outcome"),
    foot: part("crewlet-modal__footer"),
  };
}

test.each([
  ["a dialog", dialog({})],
  ["a dialog with a stacked body", dialog({ stackBody: true })],
  ["a sheet", dialog({ stackBody: true, variant: "sheet" })],
  ["a flush sheet", dialog({ flush: true, variant: "sheet" })],
  ["a dialog whose body one child fills", dialog({ fill: true })],
  ["a confirmation", confirmation("prompt")],
  ["a confirmation with a form", confirmation("framed")],
])("what a press came to stands whole on the foot of %s", async (_, asked) => {
  for (const [width, height] of [
    [1440, 780],
    [390, 740],
  ] as const) {
    await page.viewport(width, height);
    const { body, place, foot } = draw(asked);
    const { paddingTop, paddingBottom } = getComputedStyle(place);
    const inset = parseFloat(paddingTop) + parseFloat(paddingBottom);
    const scroller = [body, body.firstElementChild!].find(
      (el) => el.scrollHeight > el.clientHeight,
    );
    for (const at of [0, scroller!.scrollHeight]) {
      scroller!.scrollTop = at;
      const band = place.getBoundingClientRect();
      const said = place.firstElementChild!.getBoundingClientRect();
      // ITS OWN HEIGHT, neither a share of the body's nor cut to one.
      expect(band.height).toBeCloseTo(said.height + inset, 1);
      expect(said.top).toBeGreaterThan(body.getBoundingClientRect().top);
      // OFF THE EDGES, in a flush body too, which has no inset of its own.
      expect(said.left).toBeGreaterThan(body.getBoundingClientRect().left);
      expect(band.bottom - said.bottom).toBeGreaterThan(0);
      // Within a pixel: a centred dialog stands on half of one, and a scroll on a whole one.
      expect(Math.abs(band.bottom - foot.getBoundingClientRect().top)).toBeLessThan(1);
    }
    flushSync(() => root!.unmount());
  }
});

/** What a reader sees at the middle of `el`. */
function seenAt(el: Element): Element | null {
  const { left, top, width, height } = el.getBoundingClientRect();
  return document.elementFromPoint(left + width / 2, top + height / 2);
}

/** Every kind of body that scrolls under the place, holding a form. */
const FORMS: [string, (outcome?: ModalProps["outcome"]) => ReactElement][] = [
  ["a dialog", (said) => dialog({ stackBody: true }, said, FIELDS)],
  ["a sheet", (said) => dialog({ stackBody: true, variant: "sheet" }, said, FIELDS)],
  ["a flush sheet", (said) => dialog({ flush: true, variant: "sheet" }, said, FIELDS)],
  ["a confirmation", (said) => confirmation("prompt", said, FIELDS)],
];

// THE PLACE COVERS THE BODY'S LAST LINES, and a browser takes what is under it for in view.
// Mutation: tell the body nothing of the place's height, and the focus goes to fields that
// nobody sees, in every one of these windows.
test.each(FORMS)("no field of %s has the focus under what a press came to", async (_, form) => {
  for (const [width, height] of [
    [1440, 780],
    [1366, 625],
    [390, 740],
    [844, 390],
  ] as const) {
    await page.viewport(width, height);
    const { body } = draw(form());
    await laidOut();
    const fields = [...body.querySelectorAll("input")];
    fields[0]!.focus();
    for (const field of fields) {
      expect(document.activeElement).toBe(field);
      expect(seenAt(field), `${field.id} at ${width}x${height}`).toBe(field);
      await userEvent.tab();
    }
    flushSync(() => root!.unmount());
  }
});

/** The last field that stands whole above `edge`. */
const lastAbove = (body: Element, edge: number): HTMLInputElement =>
  [...body.querySelectorAll("input")]
    .filter((field) => field.getBoundingClientRect().bottom <= edge)
    .at(-1)!;

// ENTER IN A FIELD SENDS THE FORM, so the focus is in the body when the answer comes. Mutation:
// leave the focused field where it is as the place grows, and what is typed next can't be read.
test.each(FORMS)(
  "the field of %s that has the focus is seen as an answer comes",
  async (_, form) => {
    await page.viewport(1366, 625);
    const { body, foot } = draw(form(null));
    await laidOut();
    const field = lastAbove(body, foot.getBoundingClientRect().top);
    field.focus();
    flushSync(() => root!.render(form()));
    expect(seenAt(field)).not.toBe(field);
    await eventually(() => expect(seenAt(field)).toBe(field));
  },
);

// Mutation: keep a share of the window clear instead of the place's own height, and the first
// letter typed into a field in full view throws the whole form up.
test.each(FORMS)("typing into a field of %s that is in view moves nothing", async (_, form) => {
  await page.viewport(1440, 780);
  const { body, place } = draw(form());
  await laidOut();
  const field = lastAbove(body, place.getBoundingClientRect().top);
  field.focus({ preventScroll: true });
  const { top } = field.getBoundingClientRect();
  await userEvent.keyboard("a");
  expect(field.value).toBe("a");
  expect(field.getBoundingClientRect().top).toBe(top);
});

// THE KIT RAISES PARTS OF A FORM over what stands beside them. Mutation: leave the place on the
// body's own step, and a label's control is painted over the reason.
test.each(FORMS)("nothing of %s is drawn over what a press came to", async (_, form) => {
  await page.viewport(1440, 780);
  const { body, place } = draw(form());
  await laidOut();
  const raised = [...body.querySelectorAll(".crewlet-label__action")];
  expect(raised).toHaveLength(FIELDS.length);
  for (const action of raised.slice(8)) {
    const band = place.getBoundingClientRect();
    const { top, height } = action.getBoundingClientRect();
    body.scrollTop += top + height / 2 - (band.top + band.height / 2);
    const under = action.getBoundingClientRect();
    // Only where the scroll took it under the place: the last ones stop above it.
    if (under.top < band.top || under.bottom > band.bottom) continue;
    expect(place.contains(seenAt(action))).toBe(true);
  }
});

// A REASON LONGER THAN THE WINDOW is read by scrolling it, and leaves a label and its field their
// room. Mutation: let the place grow with its words, and the foot is pushed out or the form is
// gone; bound it by half of the window alone, and the form is gone in the lower one.
test.each(FORMS)("a long answer in %s scrolls and leaves the form its room", async (_, form) => {
  for (const [width, height] of [
    [1440, 780],
    [844, 390],
  ] as const) {
    await page.viewport(width, height);
    const { body, place, foot } = draw(form(<Callout variant="danger">{LINES}</Callout>));
    await laidOut();
    const [asks, says] = [body.getBoundingClientRect(), place.getBoundingClientRect()];
    const field = body.querySelector("input")!.closest(".crewlet-form-field")!;
    expect(says.height).toBeLessThanOrEqual(height / 2);
    expect(says.top - asks.top).toBeGreaterThan(field.getBoundingClientRect().height);
    expect(foot.getBoundingClientRect().bottom).toBeLessThanOrEqual(height);
    place.scrollTop = place.scrollHeight;
    const last = [...place.querySelectorAll("p")].at(-1)!;
    expect(seenAt(last)).toBe(last);
    flushSync(() => root!.unmount());
  }
});

// THE KIT DRAWS A SHEET'S SUBTITLE AS ITS BODY'S FIRST LINE. Mutation: leave a flush body's line
// without an inset, and its first letter stands on the sheet's edge.
test("a flush sheet's first line stands off the edges, as the rest of it does", () => {
  const { body } = draw(dialog({ flush: true, variant: "sheet", subtitle: "What it is" }));
  const line = document.createRange();
  line.selectNodeContents([...body.children].find((el) => el.textContent === "What it is")!);
  const words = line.getBoundingClientRect();
  const { left, top } = body.getBoundingClientRect();
  expect(words.left - left).toBeGreaterThanOrEqual(16);
  expect(words.top - top).toBeGreaterThanOrEqual(8);
});

/** The colour that the window shows at each point. */
async function shownAt(...points: [x: number, y: number][]): Promise<string[]> {
  const image = new Image();
  image.src = `data:image/png;base64,${await page.screenshot({ save: false })}`;
  await image.decode();
  const canvas = Object.assign(document.createElement("canvas"), {
    width: innerWidth,
    height: innerHeight,
  });
  const drawn = canvas.getContext("2d")!;
  drawn.drawImage(image, 0, 0, innerWidth, innerHeight);
  return points.map(([x, y]) => String(drawn.getImageData(x, y, 1, 1).data));
}

// A PROMPT'S FOOT HAS NO BAND, so the place ends where its buttons begin. Mutation: leave the
// foot under the place, and the ring of the focused button is cut along its top.
test("the place covers nothing of the ring of a confirmation's focused button", async () => {
  await page.viewport(390, 740);
  const { foot } = draw(confirmation("prompt"));
  // IT RISES AS IT OPENS, the button with it.
  await Promise.all(document.getAnimations().map((opening) => opening.finished));
  const focused = foot.querySelector(":focus-visible")!.getBoundingClientRect();
  const x = focused.left + focused.width / 2;
  const [over, under, beyond] = await shownAt(
    [x, focused.top - 3],
    [x, focused.bottom + 3],
    [x, focused.bottom + 12],
  );
  expect(over).toBe(under);
  expect(over).not.toBe(beyond);
});

test("a dialog keeps no place for what its press came to while that says nothing", () => {
  expect(draw(dialog({ stackBody: true }, <div role="status" />)).place.offsetHeight).toBe(0);
  flushSync(() => root!.unmount());
  const said = <p role="alert">Nothing was saved.</p>;
  expect(draw(dialog({ stackBody: true }, said)).place.offsetHeight).toBeGreaterThan(0);
});

test("a list opened in a dialog over the shell can be pressed", async () => {
  await page.viewport(1280, 900);
  const host = document.createElement("div");
  host.dataset.host = "";
  document.body.append(host);
  root = createRoot(host);
  flushSync(() =>
    root!.render(
      <AppShell pageLabel="Page" pageScope="document">
        <Modal open variant="sheet" title="Send it" onClose={() => {}}>
          <Select
            ariaLabel="To"
            value=""
            options={[{ value: "maya", label: "Maya" }]}
            onChange={() => {}}
          />
        </Modal>
      </AppShell>,
    ),
  );
  await page.getByRole("combobox", { name: "To" }).click();
  await expect.element(page.getByRole("option", { name: "Maya" })).toBeVisible();
  const option = page.getByRole("option", { name: "Maya" }).element();
  const { x, y, width, height } = option.getBoundingClientRect();
  expect(option.contains(document.elementFromPoint(x + width / 2, y + height / 2))).toBe(true);
});

// NOTHING TO SAY IS NO BAND: the place for an answer made the kit draw a body, and it stood
// empty between the head's rule and the foot's. Mutation: leave the body drawn.
test("a dialog with nothing in its body has its foot right under its head", async () => {
  await page.viewport(1440, 900);
  const gap = (body: ReactNode, outcome?: ModalProps["outcome"]) => {
    const host = document.createElement("div");
    host.dataset.host = "";
    document.body.append(host);
    root = createRoot(host);
    flushSync(() =>
      root!.render(
        <Modal
          open
          title="Remove Stripe?"
          subtitle="You can install it again."
          onClose={() => {}}
          footer={<Button>Remove</Button>}
          outcome={outcome}
        >
          {body}
        </Modal>,
      ),
    );
    const box = (part: string) => document.querySelector(`.crewlet-modal__${part}`)!;
    const head = box("header").getBoundingClientRect();
    const foot = box("footer").getBoundingClientRect();
    const rule = parseFloat(getComputedStyle(box("footer")).borderTopWidth);
    flushSync(() => root!.unmount());
    root = null;
    host.remove();
    return { room: Math.round(foot.top - head.bottom), rule };
  };
  const said = (
    <div className="ceiling-status">
      <span>Saving…</span>
    </div>
  );
  expect(gap(undefined)).toEqual({ room: 0, rule: 0 });
  expect(gap(<div className="int-dialog" />)).toEqual({ room: 0, rule: 0 });
  for (const full of [gap("Looks good."), gap(<p>Looks good.</p>), gap(undefined, said)]) {
    expect(full.room).toBeGreaterThan(16);
    expect(full.rule).toBe(1);
  }
});
