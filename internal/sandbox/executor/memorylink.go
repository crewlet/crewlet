package executor

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A SCOPE THAT IS A LINK is read where it leads, so where it leads is held to
// what a directory standing there would be: in a checkout it is the
// repository's, and at, around or in a harness's own directory, or another
// scope's, it would bring that in as the seat's memory. ONLY A LINK AT THE SCOPE
// is judged. One above it (a person's `~/.claude` kept in a dotfiles checkout)
// is the way to the home the harness itself reads, whose directories all lie
// behind it.

// memoryLinkedMaxNames bounds the names under a linked scope searched for a
// checkout's `.git`: past it the scope is left out as past the listing's bound,
// since a link may lead to a tree no search outlasts a command over. Twice the
// files a listing reads ([memoryListingMaxFiles]), so a tree of that many, each
// in a directory of its own, is still searched whole: about 1.1 seconds under
// GNU find and busybox's.
const memoryLinkedMaxNames = 2 * memoryListingMaxFiles

// linkRefusals is what [linkLeadsCommand] answers of a linked scope a take may
// not enter, and why.
var linkRefusals = map[byte]executorkeep.LeftOutReason{'C': executorkeep.LeftInCheckout,
	'H': executorkeep.LeftHoldsHarnessFiles, 'U': executorkeep.LeftUnlisted}

// linkShell are the shell functions a link is judged with: `real` sets r to the physical path
// of the directory at its argument, and fails where none is there to enter; `in_dir` says
// whether its first argument is its second or lies in it.
const linkShell = `LC_ALL=C; export LC_ALL
real() { r=$(cd -P -- "$1" 2>/dev/null && pwd -P && echo .) || return 1; r=${r%??}; r=${r%/}; }
in_dir() { case $1/ in "$2"/*) return 0 ;; esac; return 1; }
`

// harnessOwnDirs is every directory, under the box's home, a link at a scope may
// neither lead to, into nor around: what any runner loads its configuration
// from ([homeLoads]), where a profile keeps a login, and the executor's own.
func harnessOwnDirs(paths Paths) []string {
	own := slices.Concat(allHomeLoads(paths).Dirs, []string{workDirName})
	for _, name := range harnessprofile.ExecutorRunners() {
		prof, _ := harnessprofile.Builtin(name)
		for _, login := range slices.Concat(prof.CredentialPaths, prof.HostCredentialPaths) {
			if dir := path.Dir(login); dir != "." {
				own = append(own, dir)
			}
		}
	}
	slices.Sort(own)
	return slices.Compact(own)
}

// passLinkedAway adds to passed, and names in left, each scope of row a take
// would enter through a link of its own that leads where a directory standing
// there would be refused ([linkLeadsCommand]): nothing in it is read, so nothing
// is taken or read as deleted. A folder around others is judged apart
// ([memoryStore.scopesElsewhere]), and a link into it leads to the scope's own.
func (row memoryStore) passLinkedAway(ctx context.Context, box sandbox.Sandbox, paths Paths,
	places map[string]string, passed map[string]bool, left *executorkeep.LeftOuts) error {
	at := map[string]string{} // each scope looked in, stored: its directory in the box
	for _, s := range row.Scopes {
		if dir, ok := s.inBox(places); ok && !s.File && !s.Around {
			at[s.stored()] = path.Join(row.Root(paths), dir)
		}
	}
	var calls strings.Builder
	for _, s := range row.Scopes {
		dir, ok := at[s.stored()]
		if !ok || passed[s.stored()] {
			continue
		}
		calls.WriteString("leads " + shellword.Quote(s.stored()) + " " + shellword.Quote(dir))
		for _, o := range row.Scopes {
			if other, ok := at[o.stored()]; ok && other != dir {
				calls.WriteString(" " + shellword.Quote(other))
			}
		}
		calls.WriteString("\n")
	}
	if calls.Len() == 0 {
		return nil
	}
	res, err := box.Exec(ctx, linkLeadsCommand(paths.Home, harnessOwnDirs(paths), memoryLinkedMaxNames)+calls.String()+"exit 0",
		sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return fmt.Errorf("executor: reading where the seat's memory directories lead: %w", err)
	}
	for said := range strings.SplitSeq(res.Stdout, "\x00") {
		if said == "" {
			continue
		}
		if why, ok := linkRefusals[said[0]]; ok && !passed[said[1:]] {
			passed[said[1:]] = true
			left.Add(said[1:], why)
		}
	}
	return nil
}

// linkLeadsCommand defines the shell function `leads`: of a scope, stored, its
// directory and the row's other scopes' directories, it prints [linkRefusals]'
// letter and the scope, NUL-ended, where the directory is a link and what it
// leads to, on its physical path, lies in a checkout (a `.git` at it or above
// it, up to the home, which is the box's own), is, holds or lies in the home or
// one of own, the scope itself aside, or holds a checkout or more than maxNames
// names. own is resolved too, since a person may keep `~/.claude` behind a link,
// and is matched by name at any depth, as [homeLoads.holds] matches it, so
// another home's is found. Another scope that is itself a link has no directory
// of its own. A link the box cannot enter is the listing's to name.
func linkLeadsCommand(home string, own []string, maxNames int) string {
	q := shellword.Quote
	dirs := make([]string, len(own))
	for i, d := range own {
		dirs[i] = q(d)
	}
	most := strconv.Itoa(maxNames + 1)
	return linkShell + `meets() { real "$1" && { in_dir "$p" "$r" || in_dir "$r" "$p"; }; }
real ` + q(home) + ` || exit 1; h=$r
leads() {
	s=$1 o=$2; { [ -L "$o" ] && real "$o"; } || return 0
	p=$r a=$r v=$r; shift 2
	while [ "$a" != "$h" ]; do
		if [ -e "$a/.git" ] || [ -L "$a/.git" ]; then printf 'C%s\0' "$s"; return 0; fi
		[ -n "$a" ] || break
		a=${a%/*}
	done
	if in_dir "$h" "$p"; then printf 'H%s\0' "$s"; return 0; fi
	if in_dir "$p" "$h"; then v=${p#"$h"}; fi
	for d in ` + strings.Join(dirs, " ") + `; do
		[ "$o" != ` + q(home) + `"/$d" ] || continue
		case $v/ in */"$d"/*) printf 'H%s\0' "$s"; return 0 ;; esac
		if [ -e "$p/$d" ] || meets "$h/$d"; then printf 'H%s\0' "$s"; return 0; fi
	done
	for d; do
		if [ ! -L "$d" ] && meets "$d"; then printf 'H%s\0' "$s"; return 0; fi
	done
	case $(find -H "$p" -print0 2>/dev/null | tr '\n\000' ' \n' | head -n ` + most + ` |
		sed -n -e '/\/\.git$/{s/.*/C/p;q;}' -e '` + most + `s/.*/U/p') in
	C*) printf 'C%s\0' "$s" ;;
	U*) printf 'U%s\0' "$s" ;;
	esac
}
`
}
