/**
 * The products of a module, on the page of a connection to it: each is connected there by
 * itself, or not yet. One that is has a page of its own, which this is the way to.
 */

import { useState } from "react";
import { Button, Section, StatusLine } from "@crewlethq/ui";
import { href, useNavigator } from "~/app/router.tsx";
import type { ModuleAsks } from "~/contract/modules.ts";
import { AnotherDialog } from "./Another.tsx";
import { EntryMark } from "./EntryMark.tsx";
import { BUCKET_WORDS, connectionUnfinished, type Model, type Tool } from "./model.ts";

type Product = ModuleAsks["products"][number];

const pageOf = (name: string): string[] => ["company", "integrations", name];

/** The connections that rest on the one called `base`, by the product each is to. */
export function connectedProducts(model: Model, base: string): Map<string, Tool> {
  return new Map(
    model.tools
      .filter((t) => t.configured && t.entry.module?.base === base)
      .map((t) => [t.entry.module!.product, t]),
  );
}

export function Products({
  tool,
  products,
  model,
}: {
  tool: Tool;
  products: readonly Product[];
  model: Model;
}) {
  const nav = useNavigator();
  const [naming, setNaming] = useState<Product | null>(null);
  const base = tool.entry.key;
  const connected = connectedProducts(model, base);
  const held =
    model.managed ??
    (connectionUnfinished(tool) ? `Finish setting up ${tool.entry.name} first.` : undefined);
  const connect = (product: Product) => {
    // UNDER ITS OWN NAME where no connection has it, so that nobody is asked for one.
    if (model.byKey.get(product.name)?.configured) setNaming(product);
    else nav.to(pageOf(product.name), { base, product: product.name, edit: "settings" });
  };
  return (
    <Section
      title="Products"
      description={`Connect each one your agents use. They share what ${tool.entry.name} is set up with.`}
    >
      <ul className="int-products">
        {products.map((product) => {
          const here = connected.get(product.name);
          return (
            <li key={product.name} className="int-product">
              <EntryMark entry={tool.entry} size={24} />
              <div className="int-product-main">
                {here ? (
                  <a className="int-product-name" href={href(pageOf(here.entry.key))}>
                    {here.entry.name}
                  </a>
                ) : (
                  <span className="int-product-name">{product.title}</span>
                )}
                <p className="t-caption int-product-does">{product.summary}</p>
                {here && <StatusLine {...BUCKET_WORDS[here.bucket]} />}
              </div>
              <div className="int-product-end">
                {!here && (
                  <Button
                    size="small"
                    variant="secondary"
                    aria-label={`Connect ${product.title}`}
                    disabledReason={held}
                    onClick={() => !held && connect(product)}
                  >
                    Connect
                  </Button>
                )}
              </div>
            </li>
          );
        })}
      </ul>
      {naming && (
        <AnotherDialog
          to={{ base, product: naming.name }}
          title={`Connect ${naming.title}`}
          onClose={() => setNaming(null)}
        />
      )}
    </Section>
  );
}
