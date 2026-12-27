package engine

import (
	"context"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// followCompany brings everything derived from a company up to the one now
// published, and reports the steps it ran, in order. A boot and a config apply
// both publish a company and both run this ONE list: a step on one path only
// leaves a seat the other path added unaddressable, with no mailbox, on no
// dashboard and firing no schedule until something unrelated runs the step.
//
// Every step notices for itself that it has nothing to do, so re-applying an
// unchanged revision (the credential-rotation gesture) costs a comparison per
// step. Order matters: a released inbox runs a turn at once, so everything a
// turn reads is current BEFORE mailboxes are ensured and held mail let
// through. The report is what an apply records as the subsystems it got
// through ([Engine.Apply]), so a step that found nothing to do is still named.
func (e *Engine) followCompany(ctx context.Context, c *Company) []string {
	if c == nil {
		return nil
	}
	steps := make([]string, 0, 8)
	// A NEWER PASS SUPERSEDES what an older one left pending ([pendingStep]).
	was := e.supersedeFollowSteps()
	if !e.indexes(c) {
		// The party registry answers for one org permanently. An apply
		// indexes it before publishing; a boot has only this moment.
		e.refreshParties(ctx, c)
	}
	steps = append(steps, "parties")

	// The vendor account a seat holds is read from its credential, so an
	// added or rotated token needs a lookup or the previous account's
	// deliveries keep routing to the seat. Lookups are cached by TOKEN, so
	// an unchanged company spends no requests; each refuses itself when its
	// surface is not configured.
	e.rewireJira(ctx, c)
	e.rewireGitLab(ctx, c)
	e.rewireGitHub(ctx, c)
	steps = append(steps, "seat_identities")

	// Each held seat's tool registry is a clone of the company's surface,
	// refiled at once or a turn runs with the previous builtins and knobs;
	// its children then converge on this company and the secret snapshot
	// on the seat's own runner, NOT WAITED FOR: a start can take a whole
	// startup timeout and every step below would wait on a vendor's
	// handshake. See seatservers.go.
	e.reconcileSeatServers(ctx)
	// Nor for the programs of its modules, which some of those tools ask.
	e.prepareModules(c.Config) //nolint:contextcheck // they are compiled on the node's lifetime, past this apply
	e.prepareQuestionBoxes(c)  //nolint:contextcheck // its image is fetched on the node's lifetime, likewise
	steps = append(steps, "seat_tools")
	// The steps that write a store, before any mail is released
	// ([Engine.followWrites]).
	steps = append(steps, e.runFollowWrites(ctx, e.followWrites(c), was)...)

	if e.node != nil {
		// Unconditional because it converges: it asks the broker what is
		// missing and writes only that. "Nothing changed the roster" compares
		// two companies, while a missing mailbox is a fact about the broker,
		// lost under a company nobody edited. Nil node: `crewlet validate`.
		e.node.EnsureMailboxes(ctx)
		// Mail a company with no model held back, released only now that
		// the seat tools are refiled: a released inbox runs a turn at once.
		if c.Models != nil {
			e.releaseModelHolds(ctx)
		}
		// Likewise a budget park whose ceilings changed: a released inbox
		// first judges a delivery against the ceilings now current.
		e.reconcileBudgetParks(ctx, c)
		// A park on the models' limit decided under another registry is
		// released. An entry still calling as the same account finds its
		// sign-in's sit-out ([harness.Plans]) and refuses before any harness
		// starts; a seat whose run holds its mail is parked again on the
		// carried limit when the readmit below re-fires the completion
		// ([Engine.collectedRefusal]).
		e.reconcileProviderParks(ctx, c)
		// A published company can bring a model, move a ceiling or rebuild
		// every entry (each unchanged one keeping its sit-out), so resumes
		// waiting on any of them are re-checked; one still refused waits.
		if c.Models != nil {
			e.readmitResumes(waitTurnEngine)
			e.readmitResumes(waitProvider)
		}
		e.readmitResumes(waitBudget)
		// A resume that keeps failing may have been failing on the company just
		// replaced: tried now, not at the end of its wait.
		e.readmitResumes(sandbox.ResumeFailing)
		// Mail waiting by the choice of a seat that no longer decides what it
		// takes on (intake.go).
		e.releaseIntakes(ctx)
		// State keyed on a seat, model or server this company removed goes
		// with it: seatpause.go, accessreview.go (so a reused handle starts
		// with no review), boxuse.go, modelretry.go, mcprestart.go,
		// mcpcheck.go, ssh.go (the SSH tests), modelcheckrun.go,
		// devicesignin.go and repoconfigsweep.go.
		e.clearRemovedSeatPauses(ctx, c)
		e.liftChangedFailurePauses(ctx, c)
		e.clearRemovedConversationHolds(ctx, c)
		e.clearRemovedBoxReadings(ctx, c)
		e.clearRemovedBoxUses(ctx, c)
		e.rereadConversationHolds()
		e.clearRemovedSeatReviews(ctx, c)
		e.clearRemovedModelRetries(ctx, c)
		e.clearRemovedMCPRestarts(ctx, c)
		e.clearRemovedMCPChecks(ctx, c)
		e.clearRemovedSSHTests(ctx, c)
		e.clearRemovedModelChecks(ctx, c)
		e.clearRemovedDeviceSignIns(ctx, c)
		e.clearRemovedRepoConfigTrusts(ctx, c)
		steps = append(steps, "mailboxes")
	}

	// Armed after the pointer moves, never before: the scheduler reads the
	// CURRENT company, so arming early fires the outgoing one's crons. A
	// first schedule starts its loop; the last one removed stops it.
	e.reconcileScheduler(ctx, c)
	steps = append(steps, "scheduler")

	// Last, so a surface reading the company on this signal reads the one
	// now serving.
	e.notifyCompanyPublished(ctx)
	steps = append(steps, "published")
	return steps
}

// followWrite is one of [Engine.followCompany]'s steps that write a store:
// its name in the follow_step lines, what the apply records it as ("" where
// the next one reports for both), and whether a refusal for now keeps it
// pending ([pendingStep]).
type followWrite struct {
	name, report string
	retried      bool
	run          func(context.Context, *followRun)
}

// followWrites is the steps that write a store, in followCompany's order:
// projects, containers, chart-staffed rooms and declared repositories before
// any mail is released, as a new unit's seats first file work into its
// project and talk in its room; then the first person, while nobody is
// enrolled, whose seat must be the company's (founder.go). ONE TABLE, so a
// test holds which are retried. The repositories are not: their reconcile is
// stamped with the activation and decided beside the apply, with a backoff of
// its own ([Engine.applyCodeRepos]).
func (e *Engine) followWrites(c *Company) []followWrite {
	return []followWrite{
		{"tracker_projects", "tracker_projects", true, func(ctx context.Context, run *followRun) {
			e.applyChart(ctx, c, run)
		}},
		{"knowledge_containers", "knowledge_containers", true, func(ctx context.Context, run *followRun) {
			e.applyContainers(ctx, c, run)
		}},
		{"unit_rooms", "", true, func(ctx context.Context, run *followRun) {
			e.applyUnitRooms(ctx, c, run)
		}},
		{"auto_join_rooms", "chat_rooms", true, func(ctx context.Context, run *followRun) {
			e.applyAutoJoinRooms(ctx, c, run)
		}},
		{"code_repos", "code_repos", false, func(ctx context.Context, _ *followRun) {
			e.applyCodeRepos(ctx, c, c.ActivatedAt)
		}},
		{"founder_seed", "founder_seed", true, func(ctx context.Context, run *followRun) {
			e.seedFounder(ctx, c, run)
		}},
	}
}

// runFollowWrites runs writes in order, each retried one through the pending
// set ([Engine.followStep]), and answers what the apply records them as.
func (e *Engine) runFollowWrites(ctx context.Context, writes []followWrite,
	was map[string]bool) []string {

	reported := make([]string, 0, len(writes))
	for _, w := range writes {
		if w.retried {
			e.followStep(ctx, w.name, was, w.run)
		} else {
			w.run(ctx, &followRun{})
		}
		if w.report != "" {
			reported = append(reported, w.report)
		}
	}
	return reported
}
