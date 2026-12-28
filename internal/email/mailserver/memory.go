package mailserver

import "github.com/crewlet/crewlet/internal/email/mailread"

// Deliveries is how many emails whoever calls [Server.Deliver] may have on their way out at once,
// and so how many [Memory] counts. Each has a process that mostly waits for the other side: RFC
// 5321 has it wait ten minutes for one answer (section 4.5.3.2.6), so with fewer a handful of
// servers that hang would hold up everybody's email, and more would take the memory of another
// email at work.
const Deliveries = 8

// Greetings is how many hellos whoever calls [Server.Greet] may have under way at once, and so how many
// [Memory] counts beside those: one for each of the two mail servers that the engine greets every hour.
const Greetings = 2

// What a process takes of the machine's memory besides its limit, or instead of it.
const (
	// atStart is what each has taken by the time its work begins, which no limit counts.
	atStart = 28 << 20
	// aSmallOne is a process whose work is small: a delivery, whose email is our own and never
	// long, a greeting, and each of the trial's.
	aSmallOne = 40 << 20
	// whileItWaits is a proof that waits for the DNS, beside its email.
	whileItWaits = 10 << 20
)

// Memory is how much of its machine's memory the processes of a server may take together, with
// [Deliveries] on their way out and [Greetings] beside them.
//
// THESE ARE THE LIMITS WHEREVER A STRANGER CHOOSES WHAT THE PROCESS IS AT, and not what was
// measured: somebody may write a heavier email than the heaviest that is known, and a machine that
// has less to give than his process may take ends something else. A delivery is counted as it was
// measured, since only somebody who got into one has it take more.
func Memory() int64 {
	talks := limits[JobTalk].memory + atStart
	atWork := atOnce * (max(limits[JobProof].memory, limits[JobReading].memory) + atStart)
	// As many proofs can wait as there are texts of the longest kind at once ([mostTexts]).
	waiting := int64(mostResting + mostTexts/mailread.MaxMessage*whileItWaits)
	// The trial has its talks and one other process at a time ([Server.Try]).
	trial := int64(2 * aSmallOne)
	return talks + atWork + waiting + (Deliveries+Greetings)*aSmallOne + trial
}
