/** What the engine says needs somebody, and what clears it. */

import {
  Button,
  ButtonLink,
  Inline,
  ReadingPaneLead,
  ReadingPaneTitle,
  Stack,
  Text,
} from "@crewlethq/ui";
import { href } from "~/app/router.tsx";
import { LimitRemedy } from "~/components/LimitRemedy.tsx";
import { RedirectMovedClients } from "~/components/RedirectMoved.tsx";
import { PUT_OFF_CHOICES, putOffHolds, usePutOff } from "~/lib/putOff.ts";
import { TechnicalDetails } from "~/components/common.tsx";
import { fmtAt } from "~/lib/format.ts";
import type { Attention } from "~/lib/attention.ts";
import { moment } from "../model.ts";
import type { KindProps, PlatformRow } from "./pane.ts";

export function ConditionPane({ row, frame, now }: KindProps<PlatformRow>) {
  const { item } = row;
  return (
    <>
      {frame.byline(
        <>
          <strong>{frame.name}</strong>
          {item.at ? ` since ${moment(item.at, now)}` : ""}
        </>,
      )}
      <ReadingPaneTitle>{item.title}</ReadingPaneTitle>
      <ReadingPaneLead>
        <p>{item.detail}</p>
      </ReadingPaneLead>
      {item.redirect && <RedirectMovedClients moved={item.redirect} />}
      <TechnicalDetails text={item.technical} />
      {item.remedy ? (
        <Stack gap={2} align="start">
          <LimitRemedy remedy={item.remedy} />
        </Stack>
      ) : (
        item.path && (
          <Stack gap={2} align="start">
            <ButtonLink variant="secondary" size="small" href={href(item.path, item.query)}>
              {item.action}
            </ButtonLink>
          </Stack>
        )
      )}
      <Text as="p" variant="caption">
        {item.clears}
      </Text>
      {item.spread !== undefined && <PutOffControls item={item} now={now} />}
    </>
  );
}

/**
 * A PLATFORM NOTICE THE READER ACCEPTS FOR NOW is put off on this browser for
 * a stated time, and comes back by itself when its condition worsens
 * (`lib/putOff.ts`). One put off says until when, with the way back now.
 */
function PutOffControls({ item, now }: { item: Attention; now: number }) {
  const { marks, putOff, bringBack } = usePutOff();
  const mark = marks[item.id];
  if (putOffHolds(mark, item, now)) {
    return (
      <Stack gap={2} align="start">
        <Text as="p" variant="caption">
          {`Put off on this browser until ${fmtAt(mark!.until, now)}. It comes back sooner if it worsens.`}
        </Text>
        <Button variant="secondary" size="small" onClick={() => bringBack(item.id)}>
          Bring back now
        </Button>
      </Stack>
    );
  }
  return (
    <Stack gap={2} align="start">
      <Text as="p" variant="caption">
        Accept it for now: put it off on this browser. It comes back when the time is up, or sooner
        if it worsens.
      </Text>
      <Inline gap={2}>
        {PUT_OFF_CHOICES.map((choice) => (
          <Button
            key={choice.hours}
            variant="ghost"
            size="small"
            onClick={() => putOff(item, choice.hours, now)}
          >
            {`Put off ${choice.label.toLowerCase()}`}
          </Button>
        ))}
      </Inline>
    </Stack>
  );
}
