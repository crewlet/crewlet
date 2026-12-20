package executor

import "errors"

// errNoDataLimit refuses a store's rebuild on macOS, whose kernel holds no
// process to a data limit: the driver evaluating a box's schema there could
// take all the engine's memory, so the store is refused, never rebuilt
// unbounded.
var errNoDataLimit = errors.New("macOS holds no process to a data limit, so a store's rebuild there would " +
	"run unbounded")

// dataLimit refuses every rebuild ([errNoDataLimit]).
func dataLimit(uint64) (uint64, error) { return 0, errNoDataLimit }

// dataLimitHeld is never reached: [dataLimit] refuses first.
func dataLimitHeld(uint64) error { return errNoDataLimit }
