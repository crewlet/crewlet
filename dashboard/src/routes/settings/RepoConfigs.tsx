/**
 * Settings › Access › Repository configs (ADR-0214): every repository config a
 * seat trusts, read off `GET /setup/access/repo-config-trusts`, each with its
 * revoke (`components/RepoConfigTrusts.tsx`). A seat's own are on its Settings
 * tab too.
 *
 * An administrator's, as every `/setup` read is: anybody else is told so by
 * the engine's refusal. The search narrows the rows on screen by seat,
 * repository, harness, digest or reason; the listing is read whole, since a
 * seat holds at most 16 trusts of one repository and harness.
 */

import { Input, PageNote } from "@crewlethq/ui";
import { SearchGlyph } from "@crewlethq/icons/glyphs";
import { useParam } from "~/app/router.tsx";
import { PageToolbar } from "~/app/frame/PageToolbar.tsx";
import { RepoConfigTrusts } from "~/components/RepoConfigTrusts.tsx";
import type { RepoConfigTrust } from "~/contract/repoConfig.ts";

/** Whether a trust matches the search: its seat, repository, harness, digest or reason. */
export function trustMatches(t: RepoConfigTrust, seatName: string, q: string): boolean {
  const needle = q.trim().toLowerCase();
  if (!needle) return true;
  return [seatName, t.handle, t.repo, t.branch ?? "", t.harness, t.digest, t.reason ?? ""].some(
    (s) => s.toLowerCase().includes(needle),
  );
}

export function RepoConfigs() {
  const [q, setQ] = useParam("q", "");
  return (
    <>
      <PageNote>
        The repositories whose own harness config (hooks, servers, rules, skills) each agent has
        read and trusted. Its harness loads that config only while the files still match what was
        trusted.
      </PageNote>
      <PageToolbar>
        <Input
          inputSize="sm"
          type="search"
          value={q}
          onChange={(e) => setQ(e.target.value)}
          onClear={() => setQ("")}
          clearLabel="Clear the search"
          leading={<SearchGlyph size="sm" />}
          placeholder="Seat, repository, harness or reason"
          aria-label="Search trusted repository configs"
          width="md"
        />
      </PageToolbar>
      <RepoConfigTrusts seat={null} matches={(t, name) => trustMatches(t, name, q)} />
    </>
  );
}
