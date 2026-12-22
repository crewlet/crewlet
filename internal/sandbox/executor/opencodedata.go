package executor

import (
	"strings"

	"github.com/crewlet/crewlet/internal/shellword"
)

// openCodeDataDir is, in the box's shell, where OpenCode keeps its data
// (measured on 2.3.2, `opencode debug paths`), and openCodeDB, once
// [openCodeOwnData] has run, the database of its sessions and its logins.
const (
	openCodeDataDir = `${XDG_DATA_HOME:-$HOME/.local/share}/opencode`
	openCodeDB      = `$crodb`
)

// openCodeDataWas is the variable that holds, for a run with data of its own, the
// XDG_DATA_HOME its box had, empty for none, and openCodeDBWas the OPENCODE_DB a run
// does not get. opencode_toolenv.js gives the commands the model runs each back
// ([openCodeRestores]).
const (
	openCodeDataWas = "CREWLET_XDG_DATA_HOME"
	openCodeDBWas   = "CREWLET_OPENCODE_DB"
)

// openCodeRestores is each variable a run may move, by the one that holds its old
// value.
var openCodeRestores = map[string]string{"XDG_DATA_HOME": openCodeDataWas, "OPENCODE_DB": openCodeDBWas}

// openCodeOwnData is the shell a script with the run's environment starts with before
// it runs OpenCode (one without: [openCodeRunData]). A DATABASE NOT KNOWN TO LIE IN
// THE HOME IS LEFT ALONE, as a person's or another box's: a run removes every login its
// database holds ([openCodeForgetLogins]) and deletes sessions. So OpenCode gets a data
// directory of the box's own ([Paths.OpenCodeData]), by XDG_DATA_HOME, which moves its
// log too. OPENCODE_DB names the database whatever that says, relative to the data
// directory: unset where it leads out, its value kept as croleft for the launch to name
// ([openCodeDocs]), and where empty, with which 2.3.2 does not start (both measured).
//
// crocin answers of the file $1 as crinhome does of a directory, its own links
// followed first, to crof: a database in the home may be a link out of it. crodb
// is the file itself, beside which SQLite keeps what it has not written back yet.
func openCodeOwnData(paths Paths) string {
	return homeInsideShell(paths.Home) + `crocin() { crof=$1 cron=; while [ -L "$crof" ]; do
case $cron in ????????????????????) return 2 ;; esac; cron=x$cron
crol=$(readlink "$crof" && echo .) || return 2; crol=${crol%?.}
case $crol in /*) crof=$crol ;; *) crof=${crof%/*}/$crol ;; esac; done; crinhome "$crof"; }
croleft=; if crinhome "` + openCodeDataDir + `" && crocin "` + openCodeDataDir + `/opencode.db"; then crodb=$crof
else export ` + openCodeDataWas + `="${XDG_DATA_HOME-}" XDG_DATA_HOME=` + shellword.Quote(paths.OpenCodeData()) + `; crodb="` + openCodeDataDir + `/opencode.db"; fi
[ -n "${OPENCODE_DB-}" ] || unset OPENCODE_DB
case ${OPENCODE_DB-} in '' | :memory:) cronamed= ;; /*) cronamed=$OPENCODE_DB ;; *) cronamed="` + openCodeDataDir + `/$OPENCODE_DB" ;; esac
if [ -n "$cronamed" ]; then if crocin "$cronamed"; then crodb=$crof; else croleft=$OPENCODE_DB; export ` + openCodeDBWas + `="$OPENCODE_DB"; unset OPENCODE_DB; fi; fi
`
}

// startsFrom is [openCodeOwnData] ([startsFrom]).
func (OpenCode) startsFrom(paths Paths) string { return openCodeOwnData(paths) }

// openCodeSettleData is [openCodeOwnData] for a run's script, which then records
// what it settled on ([Paths.OpenCodeDatabase]) before the first OpenCode starts:
// XDG_DATA_HOME, OPENCODE_DB and the database, a line each, the first two after
// an `=` where they are set. A value of more than one line leaves no record.
//
// THE DIGESTS ARE OF THE ARCHIVES ONE DATABASE HOLDS ([Paths.SessionDigests]), so
// where the last run's was another, or is not known, OpenCode's are dropped before
// [openCodeSessionGate] reads them: the copy in this one may lack that run's work,
// and the archive carried in replaces it. The box's own data goes once the home's
// is used again.
func openCodeSettleData(paths Paths) string {
	q := shellword.Quote
	return openCodeOwnData(paths) + strings.NewReplacer("%AT%", q(paths.OpenCodeDatabase()), "%NEXT%", q(paths.OpenCodeDatabase()+".next"),
		"%DIGESTS%", q(paths.SessionDigests()), "%OWN%", q(paths.OpenCodeData())).Replace(openCodeSettleShell)
}

const openCodeSettleShell = `cronow=$(printf '%s\n' "${XDG_DATA_HOME+=$XDG_DATA_HOME}" "${OPENCODE_DB+=$OPENCODE_DB}" "$crodb")
if [ "$(cat %AT% 2> /dev/null)" != "$cronow" ]; then
  rm -f %AT%
  if [ -f %DIGESTS% ]; then
    croother=$(grep -v '^ses_' %DIGESTS%)
    { [ -z "$croother" ] || printf '%s\n' "$croother"; } > %DIGESTS% || rm -f %DIGESTS%
  fi
  [ "$(printf '%s\n' "$cronow" | wc -l | tr -d ' ')" != 3 ] || { printf '%s\n' "$cronow" > %NEXT% && mv -f %NEXT% %AT%; }
fi
[ "${XDG_DATA_HOME-}" = %OWN% ] || rm -rf %OWN%
`

// openCodeRunData is the shell a save and a pack on demand start with: neither has
// the environment of the run whose session it packs, so it takes the data the run
// recorded ([openCodeSettleData]), judging nothing again, though a link moved since.
// With no record, from a run that never got that far, it judges its own.
func openCodeRunData(paths Paths) string {
	at := shellword.Quote(paths.OpenCodeDatabase())
	return `crodb=; if [ -f ` + at + ` ] && [ ! -L ` + at + ` ]; then { IFS= read -r croxdg && IFS= read -r cronamed && IFS= read -r crodb; } 2> /dev/null < ` + at + ` || crodb=; fi
if [ -n "$crodb" ]; then
case $croxdg in =*) export XDG_DATA_HOME="${croxdg#=}" ;; *) unset XDG_DATA_HOME ;; esac
case $cronamed in =*) export OPENCODE_DB="${cronamed#=}" ;; *) unset OPENCODE_DB ;; esac
else
` + openCodeOwnData(paths) + "fi\n"
}
