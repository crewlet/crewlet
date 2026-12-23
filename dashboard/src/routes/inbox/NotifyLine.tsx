/**
 * The Inbox's word about notifications, at the list's foot: an offer where this
 * browser could tell its reader what waits for them and does not, and the news
 * that it has stopped. Both lead to the Account page, where they are turned on.
 *
 * NOT A NOTICE, so there is nothing to put away: one more quiet word beside what
 * was snoozed and what was read already. The news stands here because a reader who
 * turned them on takes silence for nothing waiting, and this is where they come
 * to find that something was.
 */

import { Link, Text } from "@crewlethq/ui";
import { notificationsHref, usePushMarker } from "~/lib/push.ts";
import { pushSupport } from "~/lib/pushDevice.ts";
import { useReader } from "~/lib/reader.ts";
import { useRest } from "~/lib/useRest.ts";
import { auth } from "~/protocol/index.ts";

export function NotifyLine() {
  const reader = useReader();
  const held = usePushMarker();
  const marker = held?.person === reader ? held : null;
  const support = pushSupport();
  const silent =
    (marker === null || marker.ended === true) &&
    (support === "ready" || support === "home_screen");
  // ASKED ONLY WHERE THE ANSWER IS DRAWN, and nothing is drawn on an engine that
  // sends none: an offer nobody can take up is a dead end on every visit.
  const { data } = useRest(silent ? "/auth/push" : null, (signal) => auth.pushDevices(signal));
  if (!silent || !data?.available) return null;
  // AN OFFER IS AS QUIET as the words beside it; that they stopped is news.
  return marker === null ? (
    <Text variant="caption" tone="tertiary">
      <Link variant="plain" size="inherit" href={notificationsHref()}>
        Get notifications here
      </Link>
    </Text>
  ) : (
    <Link variant="subtle" size="caption" href={notificationsHref()}>
      Notifications stopped here
    </Link>
  );
}
