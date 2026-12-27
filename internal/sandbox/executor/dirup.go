package executor

// dirUp is the shell function `dirup PATH` setting dru to the directory PATH is in, as
// dirname has it: without a slash at its end, "/" for "/" and "." for a bare name. IN THE
// SHELL ITSELF, SO THAT A WALK UP ENDS: each step shortens the path to "/" or ".", where one
// asking dirname goes on for ever in a box that can start no program just then.
const dirUp = `dirup() { dru=$1; until [ "$dru" = "${dru%/}" ]; do dru=${dru%/}; done; ` +
	`case $dru in */*) dru=${dru%/*};; ?*) dru=.;; esac; ` +
	`until [ "$dru" = "${dru%/}" ]; do dru=${dru%/}; done; [ -n "$dru" ] || dru=/; }; `
