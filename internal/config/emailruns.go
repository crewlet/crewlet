package config

import (
	"sync/atomic"

	"github.com/crewlet/crewlet/internal/testbinary"
)

// emailRuns is whether this version of Crewlet can run agents' email. THE ONE PLACE that
// says so: while it is false a write that turns email on is refused
// ([Company.validateEmail]), and [Company.EmailOn] says no of a revision that holds it.
//
// No setting, flag or variable of the environment moves it. It is a variable so that a
// test can run what a company with email runs, and [RunEmailInTests] alone sets it.
var emailRuns atomic.Bool

// EmailRuns reports whether this version of Crewlet can run agents' email.
func EmailRuns() bool { return emailRuns.Load() }

// RunEmailInTests makes the rest of this test binary a version that can run agents'
// email. Anything but a test binary it ends with a panic, so that no engine somebody runs
// can be brought to it, and TestOnlyATestRunsEmail keeps the call out of shipping code.
//
// FOR GOOD, since tests run side by side: one that is about a version that can't run
// email belongs in a package where no test calls this.
func RunEmailInTests() {
	if !testbinary.Running() {
		panic("config: only a test, or its TestMain, may have this version of Crewlet run email")
	}
	emailRuns.Store(true)
}
