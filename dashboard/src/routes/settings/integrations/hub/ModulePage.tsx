/**
 * One module before it is set up: what it says about itself, its version and
 * who made it, and the way to install, update or remove it.
 */

import {
  Button,
  ButtonLink,
  Callout,
  DescriptionList,
  Disclosure,
  InlineCode,
  Skeleton,
} from "@crewlethq/ui";
import type { ModuleRow, CatalogModule, CatalogModulePage } from "~/contract/modules.ts";
import { ObjectHeader } from "~/app/frame/ObjectHeader.tsx";
import { href } from "~/app/router.tsx";
import { ModuleLogo } from "~/components/AppMark.tsx";
import { renderMarkdown, withoutTitle } from "~/lib/markdown.ts";
import { fmtCivilDay, listed as joined } from "~/lib/format.ts";
import type { ActivatedRevision } from "~/lib/nodeStanding.ts";
import { refusalText } from "~/lib/refusal.ts";
import type { RestResult } from "~/lib/useRest.ts";
import { isListed, updateOf } from "./modules.ts";
import { Asks, asksNothing } from "./Asks.tsx";
import { Managed } from "./parts.tsx";
import { Nodes } from "./Nodes.tsx";
import { HubMark } from "./HubMark.tsx";

/** An install made here: the version, and the change that named it. */
export interface Saved {
  digest: string;
  write: ActivatedRevision;
}

export function ModulePage({
  installed,
  offered: listedAs,
  beside,
  looking,
  held,
  managedBy,
  saved,
  onReady,
  onInstall,
  onRemove,
}: {
  installed: ModuleRow | undefined;
  offered: CatalogModule | undefined;
  /** What the Hub has of `offered` beside its tile, read where none is installed. */
  beside: RestResult<CatalogModulePage>;
  /** A look of its package is under way. */
  looking: boolean;
  /** Why this reader can't change the settings now, or null. */
  held: string | null;
  /** Who manages the settings instead, or null. */
  managedBy: readonly string[] | null;
  /** The install made on this page, until it is left. */
  saved: Saved | null;
  /** A node has it now. */
  onReady: () => void;
  onInstall: () => void;
  onRemove: () => void;
}) {
  // ONE ANSWER FOR THE WHOLE PAGE, once it is here: another node may have another list.
  const offered = (installed ? null : beside.data) ?? listedAs;
  const shown = (installed ?? offered)!;
  const words = installed ?? beside.data;
  const asks = words?.asks;
  const products = installed?.asks.products ?? offered?.products ?? [];
  const newest = offered?.newest ?? null;
  const version = installed ?? newest;
  const listed = offered && newest && newest.digest === version?.digest ? newest : null;
  const tooNew = !installed && offered && !newest;
  // ON ITS WAY ALREADY, whatever this node still has: it is not offered again.
  const arriving = saved !== null && saved.digest !== installed?.digest;
  const next = arriving ? null : installed ? updateOf(installed, offered) : newest;
  const facts: [string, React.ReactNode][] = [];
  if (version) {
    facts.push([
      "Version",
      listed
        ? `${version.version}, from ${fmtCivilDay(listed.published.slice(0, 10))}`
        : version.version,
    ]);
  }
  if (version && products.length > 0) {
    facts.push(["Products", joined(products.map((p) => p.title))]);
  }
  if (offered && (!installed || isListed(installed, offered))) {
    facts.push(["Made by", offered.publisher]);
  }
  if (words?.licence) facts.push(["Licence", words.licence]);
  if (version) {
    facts.push(["Package", version.source ? <InlineCode>{version.source}</InlineCode> : "A file"]);
  }
  return (
    <>
      <ObjectHeader
        kind="Integration"
        icon="plug"
        mark={
          installed ? (
            <ModuleLogo logo={installed.logo} size={36} />
          ) : (
            <HubMark module={offered!} size={36} />
          )
        }
        title={shown.title}
        description={shown.summary}
        actions={
          managedBy ? undefined : (
            <>
              {next && (
                <Button
                  variant={installed ? "secondary" : "primary"}
                  loading={looking}
                  {...(held ? { disabled: true, disabledReason: held } : {})}
                  onClick={onInstall}
                >
                  {installed ? `Update to ${next.version}` : "Install"}
                </Button>
              )}
              {installed && installed.connections.length === 0 && (
                <ButtonLink
                  variant={next ? "secondary" : "primary"}
                  href={href(["company", "integrations", installed.name], { edit: "settings" })}
                >
                  Set up
                </ButtonLink>
              )}
              {installed && (
                <Button
                  variant="ghost"
                  {...(held ? { disabled: true, disabledReason: held } : {})}
                  onClick={onRemove}
                >
                  Remove
                </Button>
              )}
            </>
          )
        }
      />
      {tooNew && <p>Every version of it needs a newer Crewlet than this one.</p>}
      {managedBy && next && (
        <Managed
          by={managedBy}
          module={{ name: shown.name, ...next }}
          update={installed !== undefined}
        />
      )}
      {saved && <Nodes write={saved.write} onReady={onReady} />}
      <div className="int-module">
        {words ? (
          <div className="prose md">
            {renderMarkdown(withoutTitle(words.readme, shown.title), { headingsFrom: 3 })}
          </div>
        ) : beside.error ? (
          <Callout
            variant="neutral"
            title="Its README can't be read"
            action={
              <Button size="small" onClick={() => void beside.reload()}>
                Try again
              </Button>
            }
          >
            {refusalText(beside.error)}
          </Callout>
        ) : (
          <Skeleton variant="text" rows={6} label="Loading the README" />
        )}
        <DescriptionList className="int-module-facts" items={facts} />
      </div>
      {version && asks && !asksNothing(asks) && (
        <Disclosure title="What it may do">
          <Asks asks={asks} title={shown.title} />
        </Disclosure>
      )}
    </>
  );
}
