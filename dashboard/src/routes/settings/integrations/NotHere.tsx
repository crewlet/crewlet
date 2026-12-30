/**
 * What an integration's address shows where the company has none of that name: that
 * the app isn't connected or isn't installed, with the way to where it can be, or that
 * there is no such integration at all.
 */

import { ButtonLink, EmptyState, Skeleton } from "@crewlethq/ui";
import { PlugGlyph } from "@crewlethq/icons/glyphs";
import { href } from "~/app/router.tsx";
import type { ModuleRow, ModulesAnswer, StoreModule } from "~/contract/modules.ts";
import type { RestResult } from "~/lib/useRest.ts";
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
  drawn = () => true,
}: {
  kind: string;
  /** What the company has installed: it decides before the store's list does. */
  modules?: RestResult<ModulesAnswer>;
  /** Whether a module's own page can be drawn yet. */
  drawn?: (name: string) => boolean;
}) {
  const here = had(kind, modules?.data?.modules ?? []);
  const shelf = useShelf(!here);
  const icon = <PlugGlyph size={32} />;

  if (here) {
    const { title, module } = here;
    // A PRODUCT IS CONNECTED on the page of the connection that it rests on.
    const base = module.connections.includes(module.name) ? module.name : module.connections[0];
    // JUST INSTALLED: the list has it before its form can be drawn.
    if (!drawn(base ?? module.name)) {
      return (
        <EmptyState
          size="compact"
          icon={icon}
          title={`${title} is getting ready`}
          description="It's installed. What it asks for shows here in a moment."
        />
      );
    }
    const part = module.name !== kind;
    return (
      <EmptyState
        size="compact"
        icon={icon}
        title={`${title} isn't connected`}
        description={
          !part
            ? "It's installed."
            : base
              ? `It comes with ${module.title}, which is connected. Connect it there.`
              : `It comes with ${module.title}, which is installed. Connect that first.`
        }
        action={
          <ButtonLink
            href={integrationAddress(base ?? module.name, part && base ? { tab: "products" } : {})}
          >
            Open {module.title}
          </ButtonLink>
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
