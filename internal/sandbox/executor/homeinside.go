package executor

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// homeSide is where a directory lies, the box's home its measure.
type homeSide int

const (
	homeInside  homeSide = iota
	homeOutside          // really elsewhere
	homeUnknown          // behind a link that leads nowhere the box can enter
	homeLinked           // at a link the launch leaves standing, wherever it leads (memorysetuplink.go, memoryaround.go)
)

// homeInsideShell defines crinhome, which answers the [homeSide] of the directory
// $1 as its exit code, on physical paths compared name by name, a link inside the
// home being inside it whatever its spelling (the dot keeps a name's last
// newline). What is not there, or is no directory the box can enter, lies where
// the one above it does; a link the box cannot follow is not known to be inside.
// OUTSIDE, A DIRECTORY MAY BE THE PERSON'S OWN AND ANOTHER BOX'S TOO: nothing in
// it is this box's alone.
func homeInsideShell(home string) string {
	return `crih=$(cd -P -- ` + shellword.Quote(home) + ` 2> /dev/null && pwd -P && echo .) || crih=; crih=${crih%?.}
crinhome() { [ -n "$crih" ] || return 2; crid=$1; while :; do
if crip=$(cd -P -- "$crid" 2> /dev/null && pwd -P && echo .); then case ${crip%?.}/ in "$crih"/*) return 0 ;; esac; return 1; fi
[ ! -L "$crid" ] || return 2; case $crid in /*/*) crid=${crid%/*} ;; *) return 1 ;; esac; done; }
`
}

// homeFileShell defines crocin, which answers of the file $1 as crinhome does of
// a directory ([homeInsideShell]), its own links followed first: a file in the
// home may be a link out of it. crof is then the path it leads to.
const homeFileShell = `crocin() { crof=$1 cron=; while [ -L "$crof" ]; do
case $cron in ????????????????????) return 2 ;; esac; cron=x$cron
crol=$(readlink "$crof" && echo .) || return 2; crol=${crol%?.}
case $crol in /*) crof=$crol ;; *) crof=${crof%/*}/$crol ;; esac; done; crinhome "$crof"; }
`

// linkPlaceShell defines crgone, which removes what stands at $1, where the run's
// own home of a harness has a link into the home it stands for, and says so on
// the run's error stream where that held anything: a file put in the link's place
// may be an agent's work, which nothing else keeps. A link or an empty directory
// goes without a word.
const linkPlaceShell = `crgone() { crgo=; [ -L "$1" ] || [ ! -e "$1" ] || rmdir "$1" 2> /dev/null || crgo=1
rm -rf "$1" || return 1; [ -z "$crgo" ] || echo "crewlet: $1 stood in the place of a link, so it was removed with what it held" >&2; }
`

// uncheckedShell defines unchecked, which says $1 on the run's error stream and
// keeps it in $unc for the session record's `unchecked` line ([sessionRecord]):
// nobody reads the error stream of a run that succeeds.
const uncheckedShell = "unc=\nunchecked() { printf 'crewlet: %s\\n' \"$1\" >&2; unc=\"$unc${unc:+; }$1\"; }\n"

// signInKept is what a run says that signs in with what its harness's directory,
// named as a person knows it and linked out of the box, holds in place of the
// login the company set ([sandbox.RunRequest.Logins]).
func signInKept(directory string) string {
	return "this box's " + directory + " is a link out of it, so the run uses the sign-in kept there, not the login the company set for the seat"
}

// loginsBelow is those of files, a login's by their paths in the box's home, whose
// place is below dir, a directory of it.
func loginsBelow(files []string, paths Paths, dir string) []string {
	return slices.DeleteFunc(slices.Clone(files),
		func(rel string) bool { return !strings.HasPrefix(paths.Home+"/"+rel, dir+"/") })
}

// loginLinksSaid is the shell that says ([uncheckedShell], [homeFileShell]), where a
// file of the company's login whose place is below dir is a link there, each login
// file the run was not given, what is there, and what harness makes of it. All are
// written or none, so it names those the box lacks too, and a link that is a
// settings file alone ([sandbox.RunRequest.LoginFiles]) as the reason. A FILE THAT
// IS THERE IS NOT NAMED: the seed may have written it before a setup step made the
// link. NEVER WHOSE SIGN-IN WINS, which the files decide.
func loginLinksSaid(req sandbox.RunRequest, paths Paths, dir, harness string) string {
	logins, beside := loginsBelow(req.Logins, paths, dir), ""
	if settings := slices.DeleteFunc(loginsBelow(req.LoginFiles, paths, dir), func(rel string) bool {
		return slices.Contains(logins, rel)
	}); len(settings) > 0 {
		beside = strings.NewReplacer("%BOX%", shellword.Quote(paths.Home), "%SETTINGS%", shellQuoteAll(settings)).Replace(
			`  [ -n "$lgl" ] || [ -z "$lgk" ] || for lgf in %SETTINGS%; do
    if [ -L %BOX%/"$lgf" ] || ! crocin %BOX%/"$lgf"; then lgl="${lgk#, }, since $lgf is a link that leads elsewhere and a login's files are given whole or not at all" lgk=; break; fi
  done
`)
	}
	return strings.NewReplacer("%BOX%", shellword.Quote(paths.Home), "%LOGINS%", shellQuoteAll(logins), "%HARNESS%", harness,
		"%BESIDE%", beside).Replace(`lgl= lgk=
  for lgf in %LOGINS%; do
    if [ -L %BOX%/"$lgf" ] || ! crocin %BOX%/"$lgf"; then lgl="$lgl${lgl:+, }$lgf (a link there leads elsewhere, and %HARNESS% finds what stands where it leads)"
    elif [ ! -e %BOX%/"$lgf" ]; then lgk="$lgk, $lgf (not in this box)"; fi
  done
%BESIDE%  [ -z "$lgl" ] || unchecked "not given to the run, of the login the company set for the seat: $lgl$lgk"
`)
}

// homeSides is the [homeSide] of each of dirs, a directory of box by a name the
// caller gives it ([homeInsideShell]); one inside is not named. One of itself, by those
// names, is [homeLinked] where it is a link.
func homeSides(ctx context.Context, box sandbox.Sandbox, home string, dirs map[string]string,
	itself ...string) (map[string]homeSide, error) {
	out := map[string]homeSide{}
	if len(dirs) == 0 {
		return out, nil
	}
	cmd := strings.Builder{}
	cmd.WriteString(homeInsideShell(home))
	for _, name := range slices.Sorted(maps.Keys(dirs)) {
		dir, side := shellword.Quote(dirs[name]), "crinhome "+shellword.Quote(dirs[name])
		if slices.Contains(itself, name) {
			side = "{ [ ! -L " + dir + " ] || (exit " + strconv.Itoa(int(homeLinked)) + "); } && " + side
		}
		cmd.WriteString(side + ` || printf '%s%s\0' $? ` + shellword.Quote(name) + "\n")
	}
	res, err := box.Exec(ctx, cmd.String()+"exit 0", sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return nil, fmt.Errorf("executor: reading which directories lie in the box's home: %w", err)
	}
	for said := range strings.SplitSeq(res.Stdout, "\x00") {
		switch {
		case strings.HasPrefix(said, "1"):
			out[said[1:]] = homeOutside
		case strings.HasPrefix(said, "2"):
			out[said[1:]] = homeUnknown
		case strings.HasPrefix(said, "3"):
			out[said[1:]] = homeLinked
		}
	}
	return out, nil
}

// makeInHome makes each of dirs in box, and answers where in the home each really
// lies, the path to write it by. ONE THAT LIES ELSEWHERE FAILS IT: the caller
// judged them all inside, and a home file's write follows a link out of the home
// ([homeFiles]), where the files are not this box's alone.
func makeInHome(ctx context.Context, box sandbox.Sandbox, home string, dirs []string) (map[string]string, error) {
	at := make(map[string]string, len(dirs))
	for len(dirs) > 0 {
		n, size := 0, 0
		for ; n < len(dirs) && (n == 0 || size+len(dirs[n]) < memoryCommandBytes); n++ {
			size += len(shellword.Quote(dirs[n])) + 1
		}
		res, err := box.Exec(ctx, homeInsideShell(home)+"set -- "+shellQuoteAll(dirs[:n])+`
mkdir -p -- "$@" || exit
for crid; do crip=$(cd -P -- "$crid" && pwd -P && echo .) || exit; crip=${crip%?.}
case $crip/ in "${crih:-//}"/*) printf '.%s\0' "${crip#"$crih"}" ;; *) printf '\0' ;; esac; done`, sandbox.ExecOptions{})
		if err == nil && res.ExitCode != 0 {
			err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
		}
		if err != nil {
			return nil, err
		}
		said := strings.Split(res.Stdout, "\x00")
		if len(said) != n+1 || said[n] != "" {
			return nil, fmt.Errorf("the box named %d places for %d directories", len(said)-1, n)
		}
		for i, dir := range dirs[:n] {
			if said[i] == "" {
				return nil, fmt.Errorf("%s has come to lie outside the box's home %s", dir, home)
			}
			at[dir] = path.Join(home, said[i])
		}
		dirs = dirs[n:]
	}
	return at, nil
}
