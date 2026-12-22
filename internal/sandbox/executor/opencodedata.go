package executor

import "github.com/crewlet/crewlet/internal/shellword"

// openCodeDataDir is, in the box's shell, where OpenCode keeps its data
// (measured on 2.3.2, `opencode debug paths`), and openCodeDB, once
// [openCodeOwnData] has run, the database of its sessions and its logins.
const (
	openCodeDataDir = `${XDG_DATA_HOME:-$HOME/.local/share}/opencode`
	openCodeDB      = `$crodb`
)

// openCodeDataWas is the variable that holds, for a run with data of its own, the
// XDG_DATA_HOME its box had, empty for none: opencode_toolenv.js gives it back
// to the commands the model runs.
const openCodeDataWas = "CREWLET_XDG_DATA_HOME"

// openCodeOwnData is the shell every script of the runner's starts with before it
// runs OpenCode. A DATABASE NOT KNOWN TO LIE IN THE HOME IS LEFT ALONE: it may be
// a person's or another box's too, and a run removes every login its database
// holds ([openCodeForgetLogins]) and deletes sessions. So OpenCode is given a data
// directory of the box's own ([Paths.OpenCodeData]), by XDG_DATA_HOME, which moves
// its log too (measured on 2.3.2). OPENCODE_DB, which names the database whatever
// that says, relative to the data directory, is unset where it leads out of the
// home, its value kept as croleft for the launch to name ([openCodeDocs]).
//
// crocin answers of the file $1 as crinhome does of a directory, its own links
// followed first: a database in the home may be a link out of it.
func openCodeOwnData(paths Paths) string {
	return homeInsideShell(paths.Home) + `crocin() { crof=$1 cron=; while [ -L "$crof" ]; do
case $cron in ????????????????????) return 2 ;; esac; cron=x$cron
crol=$(readlink "$crof" && echo .) || return 2; crol=${crol%?.}
case $crol in /*) crof=$crol ;; *) crof=${crof%/*}/$crol ;; esac; done; crinhome "$crof"; }
{ crinhome "` + openCodeDataDir + `" && crocin "` + openCodeDataDir + `/opencode.db"; } || export ` + openCodeDataWas +
		`="${XDG_DATA_HOME-}" XDG_DATA_HOME=` + shellword.Quote(paths.OpenCodeData()) + `
croleft= crodb="` + openCodeDataDir + `/opencode.db"
case ${OPENCODE_DB-} in '' | :memory:) cronamed= ;; /*) cronamed=$OPENCODE_DB ;; *) cronamed="` + openCodeDataDir + `/$OPENCODE_DB" ;; esac
if [ -n "$cronamed" ]; then if crocin "$cronamed"; then crodb=$cronamed; else croleft=$OPENCODE_DB; unset OPENCODE_DB; fi; fi
`
}
