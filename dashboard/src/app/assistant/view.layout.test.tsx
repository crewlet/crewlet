/**
 * The outline in a browser, which lays out what jsdom does not: a box drawn
 * as its contents has none of its own, so the browser's own check says it is
 * not drawn.
 */
import { afterEach, expect, test } from "vitest";
import { buildPageView } from "./view.ts";

afterEach(() => {
  document.getElementById("main")?.remove();
});

/** The outline of a main pane drawn from `html`. */
function outline(html: string) {
  const main = document.createElement("main");
  main.id = "main";
  main.innerHTML = html;
  document.body.append(main);
  return buildPageView(main).nodes;
}

// A BOX DRAWN AS ITS CONTENTS (`display: contents`) holds what it draws, as
// the kit's lists lend their columns to a grid. Mutations: take the browser's
// word that it is not drawn, and the entries and the name inside one are
// lost; call one drawn without asking what holds it or whether it is
// invisible, and so is what is hidden.
test("outlines what a box drawn as its contents holds, where what holds it is drawn", () => {
  expect(
    outline(`
      <div style="display: contents"><h2>Findings</h2>
        <p style="display: contents"><button>Fix</button> <a href="#why">Why</a></p></div>
      <button><span style="display: contents">Save</span><span style="display: contents; visibility: hidden"> draft</span></button>
      <div style="display: contents; visibility: hidden"><button>Unseen</button></div>
      <div role="alert">Not saved
        <span style="display: none"><a href="#gone" style="display: contents">Gone</a></span></div>`),
  ).toEqual([
    { role: "heading", name: "Findings", level: 2 },
    { role: "button", name: "Fix" },
    { role: "link", name: "Why" },
    { role: "button", name: "Save" },
    { role: "alert", name: "Not saved" },
  ]);
});
