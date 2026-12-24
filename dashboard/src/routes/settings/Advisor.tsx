/**
 * Settings › Advisor: what the Advisor's model may do with nobody asked
 * (`advisor.acts_alone`, ADR-3361), the engine's own row of it changed in place.
 *
 * WHAT IT MAY DO IS SAID WITH THE SWITCH, in the engine's own few things, so an
 * administrator decides about those and not about "automatic fixes". The engine holds the
 * switch to an administrator signed in as themselves, whom it asks to confirm who they are.
 */

import { Card, Link, PageNote, SettingsTable, Skeleton } from "@crewlethq/ui";
import { ListChecksGlyph } from "@crewlethq/icons/glyphs";
import { href } from "~/app/router.tsx";
import { QueryState } from "~/components/common.tsx";
import { UnreadSetting } from "~/components/SettingEditor.tsx";
import { TextSetting } from "~/components/TextSetting.tsx";
import { useQuery } from "~/lib/useQuery.ts";

const LABEL = "What it may do by itself";

/** What the switch's two states let it do. */
const MAY = { on: "A few harmless things", off: "Nothing" };

export function AdvisorSettings() {
  const settings = useQuery("settings");
  const row = settings.data?.settings.find((r) => r.key === "advisor.acts_alone");
  return (
    <>
      <PageNote>
        The{" "}
        <Link href={href(["advisor"])} size="inherit">
          Advisor
        </Link>{" "}
        looks for what goes wrong in how this company runs, and says what would fix it. Its model is
        chosen in{" "}
        <Link href={href(["settings", "models"])} size="inherit">
          Models &amp; Fleets
        </Link>
        .
      </PageNote>
      <Card as="section" padding="none">
        <Card.Header
          icon={<ListChecksGlyph size="sm" />}
          count={1}
          subtitle="It may test a model or a tool server, ask a model's vendor again, try again what is down of a tool server, and repair damaged copies of repositories. Each is written on the finding it was for. Everything else waits for an administrator."
        >
          <Card.Title id="advisor-alone">Without asking</Card.Title>
        </Card.Header>
        <QueryState
          error={settings.error}
          refusal={settings.refusal}
          loading={settings.loading && !settings.data}
          placeholder={<Skeleton variant="text" rows={2} label="Loading" />}
        >
          <SettingsTable aria-labelledby="advisor-alone">
            {row ? (
              <TextSetting
                row={row}
                label={LABEL}
                area="Advisor"
                reread="Reload to see what the Advisor may do as it is now."
                onApplied={settings.refetch}
                words={(on) => (on === true ? MAY.on : MAY.off)}
                switchWords={MAY}
              />
            ) : (
              <UnreadSetting label={LABEL} settingKey="advisor.acts_alone">
                Not known here
              </UnreadSetting>
            )}
          </SettingsTable>
        </QueryState>
      </Card>
    </>
  );
}
