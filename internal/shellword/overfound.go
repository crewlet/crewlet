package shellword

import "strconv"

// batchBytes is the longest command [OverFound] runs: half the least a kernel
// takes, 128 KiB, the rest left to the environment and to a pointer an argument.
const batchBytes = 64 << 10

// OverFound is a command that runs run, a program and its first arguments, over
// every path names prints, each NUL-ended (`find … -print0`), in as many batches
// as they need, none where there is none. It succeeds only where names and every
// batch did, so its status says whether each path was handed over; a path longer
// than a batch fails it. run reads no input, and one that exits 255 ends it.
//
// NEVER find's OWN `-exec … {} +` (TestNoBoxScriptBatchesWithFind): a batch
// that cannot run is an error here, never an empty answer.
//
// The statuses leave by descriptor 3, as a pipeline has only its last command's,
// and run's output by 4, made inside braces so a caller may redirect the whole.
func OverFound(names, run string) string { return OverFoundInto(names, run, "") }

// OverFoundInto is [OverFound] with run's output read by into, a command, whose
// failure is the whole's too: a count or a sum of what every file gave, which a
// pipe after OverFound would say of the files it was handed alone.
func OverFoundInto(names, run, into string) string {
	run = `xargs -0 -r -s ` + strconv.Itoa(batchBytes) + ` ` + run
	if into != "" {
		run = `{ ` + run + ` || echo failed >&3; } | ` + into
	}
	return `{ { crover=$({ { ` + names + `; echo "$?" >&3; } | ` + run +
		` >&4 || echo failed >&3; } 3>&1) && [ "$crover" = 0 ]; } 4>&1; }`
}
