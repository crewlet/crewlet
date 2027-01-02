package control

import (
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/toolname"
)

// The words a wait for a hand-back answers with no end to tell ([Job.Wait]),
// each true of what the job knows as it answers, and naming the tool where
// calling it again can help.
const (
	// notTakenWords is a wait at its bound, the job's last read finding
	// nobody holding the browser and its word not spent.
	notTakenWords = "Nobody has your browser. Call " + toolname.WaitForBrowser + " again to go on waiting " +
		"for a person to take it and hand it back, or go on with your work."
	// untakableWords is a wait nobody can take the browser for: its node
	// follows no control, its hub serves no browser to take, or its box
	// cannot hold.
	untakableWords = "Nobody can take your browser now, so there is nothing to wait for."
	// unknownWords is a wait at its bound while the lease is unread, or with
	// no opening of the job's to ask: unknown is no end.
	unknownWords = "Crewlet cannot tell right now whether a person has your browser. Call " +
		toolname.WaitForBrowser + " again to go on waiting."
)

// refusalWords is what the model is told of a browser call refused while
// holder, their seat's handle, has held its browser since since: who, from
// when, and that its run goes on. b is the job's session fence.
func refusalWords(b provenance.Boundary, holder string, since time.Time) string {
	return fmt.Sprintf("%s has had your browser since %s UTC. ", holderName(b, holder), clockOf(since)) +
		browser.OtherWorkWords + " " + browser.GoOnWords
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
// box: true of a lapse, of a run's end, of a hand-back and of any end the box
// missed alike, so it names none.
func lostWords(b provenance.Boundary, holder string, since time.Time) string {
	return fmt.Sprintf("%s had your browser from %s UTC, and Crewlet lost touch with it before telling you how "+
		"their control ended.", holderName(b, holder), clockOf(since))
}

// endWords is what the model is told of a person's control that ended, t its
// tenure: who had control of its browser, from when to when, both the store's
// instants, and how it ended, an end this build does not know told without
// how. Control, not the browser: a take let go before it reached the box
// held the agent off nothing, and is told all the same. "" for job_ended,
// whose job's model is gone. The idle bound is a fixed deadline, said to the
// nearest unit as the cut's is.
func endWords(b provenance.Boundary, t coord.BrowserControlTenure) string {
	how := ""
	switch t.EndedBy {
	case coord.ControlJobEnded:
		return ""
	case coord.ControlReleased:
		how = ", and let it go"
	case coord.ControlHandedBack:
		how = ", and handed it back"
	case coord.ControlLapsed:
		how = ", until their control timed out"
	case coord.ControlIdle:
		how = fmt.Sprintf(", until %s passed without input", statelog.Spoken(browser.IdleLimit))
	case coord.ControlRevoked:
		how = ", until they lost the right to control it"
	}
	return controlledWords(b, t) + how + "."
}

// controlledWords is who had control of the browser in t and from when to
// when, the store's instants, which every end's words open with.
func controlledWords(b provenance.Boundary, t coord.BrowserControlTenure) string {
	return fmt.Sprintf("%s had control of your browser from %s to %s UTC", holderName(b, t.Holder.Seat),
		clockOf(t.TakenAt), clockOf(t.EndedAt))
}

// handedWords is what the model is told of t, a person's control that ended
// as they handed the browser back through this job: who, from when to when,
// what they said they did, and their note, where they gave one, fenced as
// their words for self, the job's seat. A result this build does not know is
// told as any hand-back is ([endWords]), its note with it.
func handedWords(b provenance.Boundary, self string, t coord.BrowserControlTenure, result browser.HandBackResult,
	note string) string {

	words := endWords(b, t)
	if said := result.Said(); said != "" {
		words = controlledWords(b, t) + ", and handed it back, saying they " + said + "."
	}
	if note == "" {
		return words
	}
	return words + " Their note:\n" + noteLabel(self, t.Holder.Seat).Fence(b, note)
}

// noteLabel is the label of a note holder, their seat's handle, handed the
// browser of self's job back with: the hosted rule's, since a hand-back is a
// person's words on a surface the engine hosts, every one of them named.
func noteLabel(self, holder string) provenance.Label {
	return provenance.LabelForHosted(self, provenance.SourceBrowserHandBack,
		[]provenance.Author{{Kind: iam.ActorHuman, Seat: holder}}, true)
}

// holderName is holder as the words name them: on their line, and neutralised
// under the job's session fence, so no name can open or close a fence the
// session's tools answer in, whatever the lease's record carries.
func holderName(b provenance.Boundary, holder string) string {
	return provenance.OneLine(b, holder, iam.MaxLogin)
}

// clockOf is an instant as the words show it: hours and minutes, UTC, the
// zone every reader of a run shares.
func clockOf(t time.Time) string { return t.UTC().Format("15:04") }
