package executordomain

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// everyFieldOf is a T with every field set at every depth, by its type, so a
// field added to a payload is set here with nobody naming it.
func everyFieldOf[T any](t *testing.T) T {
	t.Helper()
	var out T
	setEveryField(t, reflect.ValueOf(&out).Elem())
	return out
}

func setEveryField(t *testing.T, v reflect.Value) {
	t.Helper()
	switch {
	case !v.CanSet():
		t.Fatalf("a payload holds a %s no test can set: build it by hand here", v.Type())
	case v.Type() == reflect.TypeFor[time.Time]():
		v.Set(reflect.ValueOf(monday))
	case v.Type() == reflect.TypeFor[executorkeep.FileKind]():
		v.SetString(string(executorkeep.FileConfig)) // the one kind with a field's row of its own
	case v.Kind() == reflect.String:
		v.SetString("x")
	case v.Kind() == reflect.Bool:
		v.SetBool(true)
	case v.CanInt():
		v.SetInt(1)
	case v.CanUint():
		v.SetUint(1)
	case v.Kind() == reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		setEveryField(t, v.Elem())
	case v.Kind() == reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		setEveryField(t, v.Index(0))
	case v.Kind() == reflect.Struct:
		for i := range v.NumField() {
			setEveryField(t, v.Field(i))
		}
	default:
		t.Fatalf("a payload holds a %s this does not set: add its kind here", v.Type())
	}
}

// A WAIT ASKS FOR EVERY FIELD ITS WRITER MAY PUT ON A RECORD, and for nothing no
// such record needs: one missing from the wait's set is written while a node
// applying the log still retains the record, and the seat's later records behind
// it there. A wait covers a whole record, or the part of one its writer leaves
// off until every reader reads it; the part is what the record needs beyond the
// same record without it.
//
// Mutation: drop any name from a wait's set, or add a field with its row to a
// payload a wait covers and not to the set, and its case goes red.
func TestAWaitAsksForEveryFieldItsWriterMayPutOnARecord(t *testing.T) {
	t.Parallel()
	const seat, conversation = "ana", "chat:room"
	turn := newTurn()
	e := &estate{t: t} // it encodes, and applies nothing
	about := ConversationSubject(seat, conversation, turn)
	whole := func(subject Subject, op OpKind, payload any) []string {
		return statedNeeds(t, e.encode(subject, op, seatScope(seat), payload))
	}
	part := func(op OpKind, with, without any) []string {
		plain := whole(about, op, without)
		return slices.DeleteFunc(whole(about, op, with), func(name string) bool {
			return slices.Contains(plain, name)
		})
	}
	capture := capturing(seat, conversation, turn, 1, 1, 100, budget)
	capturedWith := func(set func(*Capture)) []string {
		with := capture
		set(&with)
		return part(OpCapture, with, capture)
	}
	keptOn := executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted, KeptOn: "node-a"}
	workedOn := ending(seat, conversation, turn, "", completed)
	workedOn.WorkItem, workedOn.WorkedFor = "jira:A-1", everyFieldOf[*executorkeep.WorkedFor](t)
	wordless, whom := workedOn, *workedOn.WorkedFor
	whom.WordsOf, wordless.WorkedFor = "", &whom
	late := everyFieldOf[HarnessFiles](t)
	harness := late
	harness.AsOf = time.Time{}
	freed := everyFieldOf[FollowUpSet](t)
	emailed := freed
	emailed.Asked.Freed = false
	withWords := emailed
	withWords.Emails = executorkeep.EmailNone
	asked := withWords
	asked.WorkingFor = asked.WorkingFor.WithoutWords()
	onWork := asked
	onWork.Asked = types.Asked{}
	onNone := onWork
	onNone.WorkItem = nil

	for name, c := range map[string]struct {
		asked  []string
		stated [][]string
	}{
		"a capture naming media": {MediaCaptureNeeds(), [][]string{capturedWith(func(c *Capture) {
			c.Media, c.ArchiveBytes = everyFieldOf[[]CaptureMedia](t), 1
		})}},
		"a capture stating its plaintext": {PlainCaptureNeeds(), [][]string{capturedWith(func(c *Capture) {
			c.PlainBytes = 1
		})}},
		"a capture naming its shed plans": {ShedCaptureNeeds(), [][]string{capturedWith(func(c *Capture) {
			c.ShedPlans = everyFieldOf[*executorkeep.ShedPlans](t)
		})}},
		"an end naming the node that kept its box": {KeptOnEndNeeds(), [][]string{part(OpEnd,
			ending(seat, conversation, turn, "", keptOn), ending(seat, conversation, turn, "", completed))}},
		"an end naming whom its turn worked for": {WorkedForEndNeeds(), [][]string{part(OpEnd, wordless,
			ending(seat, conversation, turn, "", completed))}},
		"an end naming whose words came with that": {WordsEndNeeds(), [][]string{part(OpEnd, workedOn,
			ending(seat, conversation, turn, "", completed))}},
		"a seat's harness files": {HarnessRecordNeeds(), [][]string{
			whole(HarnessSubject(seat, "claude-code"), OpHarnessApply, harness),
			whole(HarnessSubject(seat, "claude-code"), OpHarnessRemove, harness),
			whole(HarnessSubject(seat, "claude-code"), OpHarnessRemoveEntry, harness),
		}},
		"harness files applied late": {HarnessLateRecordNeeds(), [][]string{
			whole(HarnessSubject(seat, "claude-code"), OpHarnessApply, late),
			whole(HarnessSubject(seat, "claude-code"), OpHarnessRemove, harness),
			whole(HarnessSubject(seat, "claude-code"), OpHarnessRemoveEntry, harness),
		}},
		"a sealed box": {BoxArchiveNeeds(), [][]string{
			whole(about, OpBoxArchive, everyFieldOf[BoxArchive](t)),
			whole(about, OpBoxArchive, BoxArchive{Act: BoxArchiveReturn, Held: &BoxHeld{}})}},
		"a plan reset": {PlanResetNeeds(), [][]string{
			whole(about, OpPlansReset, everyFieldOf[PlansReset](t))}},
		"a seat's follow-ups": {FollowUpNeeds(), [][]string{
			whole(SeatSubject(seat), OpFollowUpSet, onNone),
			whole(SeatSubject(seat), OpFollowUpCancel, everyFieldOf[FollowUpCancel](t)),
			whole(SeatSubject(seat), OpFollowUpFired, everyFieldOf[FollowUpFired](t)),
		}},
		"a follow-up naming its work item": {FollowUpItemNeeds(), [][]string{
			whole(SeatSubject(seat), OpFollowUpSet, onWork),
			whole(SeatSubject(seat), OpFollowUpCancel, everyFieldOf[FollowUpCancel](t)),
			whole(SeatSubject(seat), OpFollowUpFired, everyFieldOf[FollowUpFired](t)),
		}},
		"a follow-up naming its order": {FollowUpAskedNeeds(), [][]string{
			whole(SeatSubject(seat), OpFollowUpSet, asked),
			whole(SeatSubject(seat), OpFollowUpCancel, everyFieldOf[FollowUpCancel](t)),
			whole(SeatSubject(seat), OpFollowUpFired, everyFieldOf[FollowUpFired](t)),
		}},
		"a follow-up naming whose words it came with": {FollowUpWordsNeeds(), [][]string{
			whole(SeatSubject(seat), OpFollowUpSet, withWords),
			whole(SeatSubject(seat), OpFollowUpCancel, everyFieldOf[FollowUpCancel](t)),
			whole(SeatSubject(seat), OpFollowUpFired, everyFieldOf[FollowUpFired](t)),
		}},
		"a follow-up planned out of an email": {FollowUpEmailsNeeds(), [][]string{
			whole(SeatSubject(seat), OpFollowUpSet, emailed),
			whole(SeatSubject(seat), OpFollowUpCancel, everyFieldOf[FollowUpCancel](t)),
			whole(SeatSubject(seat), OpFollowUpFired, everyFieldOf[FollowUpFired](t)),
		}},
		"a follow-up that takes a person's word along": {FollowUpFreedNeeds(), [][]string{
			whole(SeatSubject(seat), OpFollowUpSet, freed),
			whole(SeatSubject(seat), OpFollowUpCancel, everyFieldOf[FollowUpCancel](t)),
			whole(SeatSubject(seat), OpFollowUpFired, everyFieldOf[FollowUpFired](t)),
		}},
	} {
		stated := slices.Concat(c.stated...)
		slices.Sort(stated)
		stated = slices.Compact(stated)
		slices.Sort(c.asked)
		if !slices.Equal(stated, c.asked) {
			t.Errorf("%s: its records need %q, and its writer waits for every node to read %q", name, stated,
				c.asked)
		}
	}
}
