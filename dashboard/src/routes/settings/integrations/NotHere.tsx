/**
 * What an integration's address shows where the company has none of that name: that
 * the app isn't connected or isn't installed, with the way to where it can be, or that
 * there is no such integration at all.
 */

import { ButtonLink, EmptyState, Skeleton } from "@crewlethq/ui";
import { PlugGlyph } from "@crewlethq/icons/glyphs";
import { href } from "~/app/router.tsx";
import type { ModuleRow, ModulesAnswer, StoreModule } from "~/contract/modules.ts";
import type { IntegrationRow } from "~/contract/integrations.ts";
import type { RestResult } from "~/lib/useRest.ts";
import { andList } from "~/lib/words.ts";
import { integrationAddress } from "./address.ts";
import { storeHref, useShelf } from "./store/modules.ts";

/** The listed module that `kind` names, or the one it is a product of. */
function offered(kind: string, listed: readonly StoreModule[]) {
  const named = listed.find((m) => m.name === kind);
  if (named) return { title: named.title, module: named };
  for (const module of listed) {
    const product = module.newest?.asks.products.find((p) => p.name === kind);
    if (product) return { title: product.title, module };
  }
  return undefined;
}

/** The installed module that `kind` is or is a product of. */
function had(kind: string, installed: readonly ModuleRow[]) {
  for (const module of installed) {
    const named = module.name === kind ? module : undefined;
    const of = named ?? module.asks.products.find((p) => p.name === kind);
    if (of) return { title: of.title, module };
  }
  return undefined;
}

export function NotHere({
  kind,
  modules,
  rows,
  drawn = () => true,
}: {
  kind: string;
  /** What the company has installed: it decides before the store's list does. */
  modules?: RestResult<ModulesAnswer>;
  /** The company's connections, each with the module or the product that it is to. */
  rows: ReadonlyMap<string, IntegrationRow>;
  /** Whether a module's own page can be drawn yet. */
  drawn?: (name: string) => boolean;
}) {
  const here = had(kind, modules?.data?.modules ?? []);
  const shelf = useShelf(!here);
  const icon = <PlugGlyph size={32} />;

  if (here) {
    const { title, module } = here;
    const part = module.name !== kind;
    const to = (product: string) =>
      [...rows.values()]
        .filter((r) => r.module === module.name && (r.product ?? "") === product)
        .map((r) => r.key)
        .sort();
    const named = to(part ? kind : "");
    // A PRODUCT IS CONNECTED on the page of the connection that it rests on.
    const bases = part && named.length === 0 ? to("") : [];
    const [only, second] = named.length > 0 ? named : bases;
    // JUST INSTALLED: the list has it before its form can be drawn.
    if (!drawn(only ?? module.name)) {
      return (
        <EmptyState
          size="compact"
          icon={icon}
          title={`${title} is getting ready`}
          description="It's installed. What it asks for shows here in a moment."
        />
      );
    }
    let said = part
      ? `It comes with ${module.title}, which is installed. Connect that first.`
      : "It's installed.";
    if (named.length > 0) said = `It is here as ${andList(named)}.`;
    else if (second) {
      said = `It comes with ${module.title}, which is connected more than once. Connect it at the one it is for.`;
    } else if (only) {
      said = `It comes with ${module.title}, which is connected. Connect it there.`;
    }
    return (
      <EmptyState
        size="compact"
        icon={icon}
        title={
          named.length > 0 ? `${title} is connected under another name` : `${title} isn't connected`
        }
        description={said}
        action={
          second ? (
            <ButtonLink href={href(["company", "integrations"])}>See all integrations</ButtonLink>
          ) : (
            <ButtonLink
              href={integrationAddress(
                only ?? module.name,
                bases.length > 0 ? { tab: "products" } : {},
              )}
            >
              Open {named.length > 0 ? title : module.title}
            </ButtonLink>
          )
        }
      />
    );
  }
  if (modules?.loading && !modules.data) {
    return <Skeleton variant="text" rows={3} label="Looking at what is installed" />;
  }
  if (shelf.loading && !shelf.data) {
    return <Skeleton variant="text" rows={3} label="Looking in the store" />;
  }

  const found = offered(kind, shelf.data?.modules ?? []);
  if (found) {
    const part = found.title !== found.module.title;
    return (
      <EmptyState
        size="compact"
        icon={icon}
        title={`${found.title} isn't installed`}
        description={
          part
            ? `It comes with ${found.module.title}. See in the store what that does and install it.`
            : "See in the store what it does and install it."
        }
        action={
          <ButtonLink href={storeHref(found.module.name)}>
            See {found.module.title} in the store
          </ButtonLink>
        }
      />
    );
  }

  // THE STORE'S LIST MAY BE WHERE IT IS: unread, it isn't said to have none.
  const unread = shelf.error !== null || !!shelf.data?.problem;
  return (
    <EmptyState
      size="compact"
      icon={icon}
      title={`There is no integration called “${kind}”`}
      description={
        unread
          ? "The company has none, and the store's list can't be read right now."
          : "Neither the company nor the store has one."
      }
      action={
        <ButtonLink href={href(["company", "integrations"])}>See all integrations</ButtonLink>
      }
    />
  );
}
