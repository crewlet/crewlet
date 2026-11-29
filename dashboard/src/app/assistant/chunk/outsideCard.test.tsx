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

const users = {
  integration: "google_play",
  place: "users",
  label: ["Play Console", "Users and permissions"],
  url: "https://play.google.com/console/developers/users-and-permissions",
  host: "play.google.com",
};

test("a vendor page opens only in a new tab, named in the vendor's words with its host", () => {
  draw({ type: "open_outside", open_outside: users });
  expect(screen.getByText("Play Console › Users and permissions")).toBeTruthy();
  expect(screen.getByText("play.google.com")).toBeTruthy();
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
