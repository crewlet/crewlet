/**
 * A vendor page card: the vendor's mark, the page in the vendor's words, its
 * host and one Open in new tab that withholds the opener and the referrer;
 * never an Open here, and nothing for an address off the host it names.
 */

import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import type { AssistantCardEvent } from "~/contract/assistant.ts";
import { Router } from "~/app/router.tsx";
import { CardBlock, type CardHandlers } from "./blocks.tsx";

afterEach(cleanup);

const on: CardHandlers = {
  approve: () => {},
  decline: () => {},
  prepareAgain: () => {},
  openHere: () => {},
  ask: () => {},
  undo: () => {},
};

function draw(card: AssistantCardEvent["card"]) {
  return render(
    <Router>
      <CardBlock
        event={{ card_id: "c", message_id: "m", card }}
        local={undefined}
        on={on}
        opened={false}
      />
    </Router>,
  );
}

/** The card's address line, whose text is split into one element per segment. */
function addressShown(text: string) {
  return screen.getByText(
    (_, el) => el?.classList.contains("outside-card-address") === true && el.textContent === text,
  );
}

const users = {
  integration: "google_play",
  place: "users",
  root: "home",
  path: "developers/users-and-permissions",
  declared: true,
  label: ["Play Console", "Users and permissions"],
  url: "https://play.google.com/console/developers/users-and-permissions",
  host: "play.google.com",
};

test("a vendor page opens only in a new tab, named in the vendor's words with its host", () => {
  draw({ type: "open_outside", open_outside: users });
  expect(screen.getByText("Play Console › Users and permissions")).toBeTruthy();
  expect(addressShown("play.google.com/console/developers/users-and-permissions")).toBeTruthy();
  expect(screen.queryByText(/^Page at /)).toBeNull();
  const open = screen.getByRole("link", { name: /Open in new tab/ });
  expect(open.getAttribute("href")).toBe(users.url);
  expect(open.getAttribute("target")).toBe("_blank");
  expect(open.getAttribute("rel")).toBe("noopener noreferrer");
  expect(screen.getAllByRole("link")).toHaveLength(1);
  expect(screen.queryByRole("button", { name: /Open here/ })).toBeNull();
});

test("an address that is not https at the host the card names opens nothing", () => {
  for (const url of [
    "http://play.google.com/console",
    "https://play.google.com.evil.example/console",
    "javascript:alert(1)",
  ]) {
    draw({ type: "open_outside", open_outside: { ...users, url } });
    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.getByText("You cannot open this from here.")).toBeTruthy();
    cleanup();
  }
});

const variable = {
  integration: "github",
  root: "repo",
  path: "settings/variables/actions/new",
  declared: false,
  label: ["GitHub", "acme/web", "settings", "variables", "actions", "new"],
  url: "https://github.com/acme/web/settings/variables/actions/new",
  host: "github.com",
};

test("a composed page is marked as a page at its host, with the whole path shown", () => {
  draw({ type: "open_outside", open_outside: variable });
  expect(screen.getByText("GitHub › acme/web › settings › variables › actions › new")).toBeTruthy();
  expect(screen.getByText("Page at github.com")).toBeTruthy();
  expect(addressShown("github.com/acme/web/settings/variables/actions/new")).toBeTruthy();
});

test("a declared query is opened but never shown as the page's address", () => {
  const console = {
    integration: "google_cloud",
    root: "console",
    path: "apis/library",
    declared: false,
    label: ["Google Cloud console", "acme-prod", "apis", "library"],
    url: "https://console.cloud.google.com/apis/library?project=acme-prod",
    host: "console.cloud.google.com",
  };
  draw({ type: "open_outside", open_outside: console });
  expect(addressShown("console.cloud.google.com/apis/library")).toBeTruthy();
  expect(screen.queryByText(/project=/)).toBeNull();
  expect(screen.getByRole("link", { name: /Open in new tab/ }).getAttribute("href")).toBe(
    console.url,
  );
});

test("a long address breaks after a slash before it breaks inside a segment", () => {
  draw({ type: "open_outside", open_outside: variable });
  const address = addressShown("github.com/acme/web/settings/variables/actions/new");
  expect(address.querySelectorAll("wbr")).toHaveLength(6);
  expect(address.querySelectorAll(".outside-card-segment")).toHaveLength(7);
});
