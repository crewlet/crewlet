import type { ReactNode } from "react";

/** Facts of the trace, each a name and its value; one with nothing to draw is left out. */
export function Facts({ rows }: { rows: [string, ReactNode][] }) {
  const shown = rows.filter(([, v]) => v != null && v !== "" && v !== false);
  if (!shown.length) return null;
  return (
    <dl className="span-facts">
      {shown.map(([k, v]) => (
        <div key={k} className="span-fact">
          <dt>{k}</dt>
          <dd>{v}</dd>
        </div>
      ))}
    </dl>
  );
}
