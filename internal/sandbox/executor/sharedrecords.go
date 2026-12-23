package executor

import (
	"context"
	"path"

	"github.com/crewlet/crewlet/internal/boxhome"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// recordHomes tells the records of one directory of a harness's apart by the
// home they name, where that directory lies out of the box's own (package
// boxhome); every record in the home is the box's.
type recordHomes struct {
	inside bool
	homes  boxhome.Homes
}

// recordHomesOf is how to tell the records in dir, a harness's directory of box,
// apart ([homeSides]).
func recordHomesOf(ctx context.Context, box sandbox.Sandbox, paths Paths, dir string) (recordHomes, error) {
	sides, err := homeSides(ctx, box, paths.Home, map[string]string{dir: dir})
	if err != nil {
		return recordHomes{}, err
	}
	if sides[dir] == homeInside {
		return recordHomes{inside: true}, nil
	}
	really, err := boxRealpath(ctx, box, paths.Home, "the box's home")
	return recordHomes{homes: boxhome.Homes{path.Clean(paths.Home), really}}, err
}

// of is whose a record naming the directory dir is.
func (h recordHomes) of(dir string) boxhome.Whose {
	if h.inside {
		return boxhome.Own
	}
	return h.homes.Of(dir)
}

// whoseShell defines crwhose, which answers of the directory $1 what
// [boxhome.Homes.Of] does of the box at home, as its exit code: 0 for the box's
// own, 1 for another box's, 2 for neither. It wants [homeInsideShell]'s crih.
func whoseShell(home string) string {
	return `crwhose() { case $1 in /*) ;; *) return 2 ;; esac; case $1/ in *//* | */./* | */../*) return 2 ;; esac
crw=2; for crh in ` + shellword.Quote(path.Clean(home)) + ` "$crih"; do [ -n "$crh" ] || continue
case $1/ in "$crh"/*) return 0 ;; esac
crb=${crh%/*}; crb=${crb%/*}; [ -n "$crb" ] || continue
case $1 in "$crb"/*/*) crr=${1#"$crb"/}; case ${crr#*/}/ in "${crh##*/}"/*) crw=1 ;; esac ;; esac; done; return $crw; }
`
}
