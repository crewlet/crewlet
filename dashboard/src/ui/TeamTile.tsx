/**
 * A team's sign: its first letter on a quiet tint, as an agent's face is its character. It stands
 * in the avatars' own sizes, so a row of teams and faces is one line.
 *
 * THE TINT COMES FROM THE TEAM'S KEY (`Unit.id`), which a rename keeps and everybody is served
 * alike, and never from its name or its place in the tree. It tells two teams apart that start
 * with one letter and says nothing else: amber and rose are left out of the kit's hues, since
 * beside a state they read as one (docs/reference/dashboard-design.md, "The one rule").
 */

const TINTS = ["blue", "green", "purple", "cyan"] as const;

/** FNV-1a: keys that differ in one letter get tints of their own as readily as any two. */
export function teamTint(id: string): (typeof TINTS)[number] {
  let hash = 0x811c9dc5;
  for (const letter of id) hash = Math.imul(hash ^ letter.codePointAt(0)!, 0x01000193) >>> 0;
  return TINTS[(hash >>> 16) % TINTS.length]!;
}

/** Decorative: whoever draws it says the team's name beside it. */
export function TeamTile({
  team,
  size = "sm",
}: {
  team: { id: string; name: string };
  size?: "xs" | "sm" | "md" | "lg";
}) {
  return (
    <span className="team-tile" data-tint={teamTint(team.id)} data-size={size} aria-hidden="true">
      {[...team.name.trim()][0]?.toUpperCase()}
    </span>
  );
}
