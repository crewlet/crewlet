package control

import (
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/statelog"
)

// refusalWords is what the model is told of a browser call refused while
// holder, their seat's handle, has held its browser since since: who, from
// when, and that its run goes on. b is the job's session fence.
func refusalWords(b provenance.Boundary, holder string, since time.Time) string {
	return fmt.Sprintf("%s has had your browser since %s UTC. Do other work until they hand it back. "+
		"Never end your run because a person has your browser.", holderName(b, holder), clockOf(since))
}

// cutWords is what the model is told of a browser call it made before holder
// took its browser and the box stopped at browser.ArmLimit, then the refusal:
// the call may have partly run, so making it again is the model's to judge.
// The bound is a fixed deadline, so it is said to the nearest unit
// (statelog.Spoken), never rounded up as a wait is.
func cutWords(b provenance.Boundary, holder string, since time.Time) string {
	return fmt.Sprintf("This browser call was still running %s after %s took your browser, so it was "+
		"stopped, and it may have partly run. ", statelog.Spoken(browser.ArmLimit), holderName(b, holder)) +
		refusalWords(b, holder, since)
}

// lostWords is what the model is told of a hold whose end never reached its
// box: true of a lapse, of a run's end, and of any end the box missed alike.
func lostWords(b provenance.Boundary, holder string, since time.Time) string {
	return fmt.Sprintf("%s had your browser from %s UTC, and Crewlet lost touch with it before it was handed back.",
		holderName(b, holder), clockOf(since))
}

// holderName is holder as the words name them: neutralised under the job's
// session fence, so no name can open or close a fence the session's tools
// answer in, whatever the lease's record carries.
func holderName(b provenance.Boundary, holder string) string { return provenance.Neutralise(b, holder) }

// clockOf is an instant as the words show it: hours and minutes, UTC, the
// zone every reader of a run shares.
func clockOf(t time.Time) string { return t.UTC().Format("15:04") }
