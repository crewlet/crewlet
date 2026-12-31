package executor

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A SKILL A RUN LINKED INTO ITS HARNESS'S FOLDER is taken as the files behind the link, for
// that is how an installer leaves one: `npx skills add` keeps a skill in `~/.agents/skills`
// and links it into the folder of each harness, but where it is asked for one alone (measured,
// 1.13.1). ONLY A TAKE READS THROUGH ONE. A stored file has no link, so the seat's next box,
// and the next launch in this one, has the skill as a directory of the folder's own.

// linkedSkills are the links to a skill directly in row's folders that read them, by stored
// path: read, each a take lists as the directory it leads to; doubles, each that adds none to
// a harness that knows a skill by its place ([memoryStore.SkillsByPlace]); and refused, why a
// take reads none of the others.
type linkedSkills struct {
	read    []string
	doubles map[string]bool
	refused map[string]executorkeep.LeftOutReason
}

// skillLinkRead is what [linkedSkillsCommand] answers of a link a take reads, skillLinkDouble of
// one to a skill in another of the row's folders, and skillLinkRefusals of each other, with why.
const (
	skillLinkRead   = 'r'
	skillLinkDouble = 'd'
)

var skillLinkRefusals = map[byte]executorkeep.LeftOutReason{'c': executorkeep.LeftInCheckout,
	'h': executorkeep.LeftHoldsHarnessFiles, 'o': executorkeep.LeftOutsideHome}

// linkedSkills finds them in box, whose placed scopes places names, in each folder but one of
// passed. One theirs reports the launch's or the setup's is neither, nor is one whose name the
// folder holds nothing of the seat's by. READ ARE AS MANY AS ONE COMMAND NAMES
// ([memoryCommandBytes]), more than hundreds, where a set holds no more files.
func (row memoryStore) linkedSkills(ctx context.Context, box sandbox.Sandbox, paths Paths, places map[string]string,
	passed map[string]bool, theirs func(p string) bool) (linkedSkills, error) {
	var folders, scopes, known []string
	for _, s := range row.Scopes {
		dir, ok := s.inBox(places)
		if !ok || s.File || s.Around {
			continue
		}
		scopes = append(scopes, path.Join(row.Root(paths), dir))
		if s.Folder != nil && s.Folder.Links && !passed[s.stored()] {
			folders = append(folders, s.stored())
			if row.SkillsByPlace {
				known = append(known, path.Join(row.Root(paths), dir))
			}
		}
	}
	if len(folders) == 0 {
		return linkedSkills{}, nil
	}
	res, err := box.Exec(ctx, linkedSkillsCommand(paths.Home, row.Root(paths), folders, scopes, harnessOwnDirs(paths), known),
		sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return linkedSkills{}, fmt.Errorf("executor: reading where the seat's linked skills lead: %w", err)
	}
	found, words := linkedSkills{doubles: map[string]bool{}, refused: map[string]executorkeep.LeftOutReason{}}, 0
	for said := range strings.SplitSeq(res.Stdout, "\x00") {
		if said == "" {
			continue
		}
		p := said[1:]
		if _, in := row.scopeOf(paths, p); !in || theirs(p) || !executorkeep.ValidHarnessPath(p) {
			continue
		}
		if said[0] == skillLinkDouble {
			found.doubles[p] = true
			continue
		}
		why, refused := skillLinkRefusals[said[0]]
		if !refused && said[0] == skillLinkRead {
			if words += len(shellword.Quote(p)) + 1; words <= memoryCommandBytes {
				found.read = append(found.read, p)
				continue
			}
			why = executorkeep.LeftUnlisted
		}
		found.refused[p] = why
	}
	return found, nil
}

// linkedSkillsCommand prints, NUL-ended, a letter and the path under root of each link
// directly in one of folders that leads to a directory holding a skill's file: [skillLinkRead],
// [skillLinkDouble] for one that leads into one of known, or one of [skillLinkRefusals] for a
// link that leads, on its physical path, into a checkout in the workspace, which the repository
// keeps; out of the home; into the executor's own directory; or to what is or holds a scope or
// one of own, a harness's directories, as the home does.
// UNLIKE A SCOPE'S LINK ([linkLeadsCommand]) one may lead into one of own, where an installer
// keeps skills, and into a checkout elsewhere in the home, a skill cloned for the seat alone.
func linkedSkillsCommand(home, root string, folders, scopes, own, known []string) string {
	q := shellword.Quote
	return linkShell + `double() { for d in ` + shellQuoteAll(known) + `; do ! real "$d" || ! in_dir "$p" "$r" || return 0; done; return 1; }
real ` + q(home) + ` || exit 1; h=$r w= k=
! real "$h/` + sandbox.WorkspaceSubdir + `" || w=$r
! real "$h/` + workDirName + `" || k=$r
set --; for d in ` + shellQuoteAll(own) + `; do ! real "$h/$d" || set -- "$@" "$r"; done
for d in ` + shellQuoteAll(scopes) + `; do ! real "$d" || set -- "$@" "$r"; done
for s in ` + shellQuoteAll(folders) + `; do
	at=` + q(root) + `/$s
	for l in "$at"/* "$at"/.[!.]* "$at"/..?*; do
		f=$l/` + executorkeep.SkillFile + `
		{ [ -L "$l" ] && [ -f "$f" ] && [ ! -L "$f" ] && real "$l"; } || continue
		p=$r a=$r v=` + string(skillLinkRead) + `
		while [ -n "$w" ] && in_dir "$a" "$w"; do
			if [ -e "$a/.git" ] || [ -L "$a/.git" ]; then v=c; break; fi
			[ "$a" != "$w" ] || break
			a=${a%/*}
		done
		if [ "$v" = c ]; then :
		elif double; then v=` + string(skillLinkDouble) + `
		elif ! in_dir "$p" "$h"; then v=o
		elif [ -n "$k" ] && in_dir "$p" "$k"; then v=h
		else for d; do ! in_dir "$d" "$p" || { v=h; break; }; done; fi
		printf "$v"'%s/%s\0' "$s" "${l##*/}"
	done
done
exit 0`
}
