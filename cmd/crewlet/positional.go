package main

import "flag"

// How a command reads its positional arguments.
//
// # Why a value can arrive from two places
//
// Go's flag package stops parsing at the FIRST non-flag token, so `crewlet run
// /etc/crewlet.yaml -debug` parses no flags and would boot from ./crewlet.yaml.
// Every command therefore peels a LEADING positional with [splitSubject]
// before parsing, and the value may also arrive TRAILING; both are accepted.
//
// # Why the count, rather than an ok
//
// `len(tail)+1` reports THREE for `config import a.yaml b.yaml`: done once, here.

// onePositional resolves the single value a command takes, whether it arrived
// leading or trailing, and reports how many were given in total.
//
// leading is what [splitSubject] already peeled — "" when there was none.
//
// A command that takes the value OPTIONALLY refuses `given > 1`; one that
// REQUIRES it refuses `given != 1`. That distinction is the command's, not
// this function's: "at most one config document" and "exactly one company
// document" are different contracts and each says so in its own usage line.
func onePositional(fs *flag.FlagSet, leading string) (value string, given int) {
	tail := fs.Args()
	given = len(tail)
	if leading != "" {
		return leading, given + 1
	}
	if given == 1 {
		return tail[0], 1
	}
	// Either nothing was given or too much was; the caller judges which,
	// and there is no single value to hand back for the second.
	return "", given
}
