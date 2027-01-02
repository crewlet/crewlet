package estate

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/artifactdata"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/atlasdomain"
	"github.com/crewlet/crewlet/internal/caveat"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/inbox"
	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// throughWire is err as the asking node rebuilds it.
func throughWire(t *testing.T, err error) error {
	t.Helper()
	raw, marshalErr := json.Marshal(encodeError(err))
	if marshalErr != nil {
		t.Fatalf("encode %v: %v", err, marshalErr)
	}
	var w wireError
	if unmarshalErr := json.Unmarshal(raw, &w); unmarshalErr != nil {
		t.Fatalf("decode %s: %v", raw, unmarshalErr)
	}
	return decodeError(&w)
}

// EVERY SENTINEL ANSWERS errors.Is ON THE FAR SIDE, wrapped as a caller
// wraps it, and the words cross unchanged: a tool told a remote "no such task"
// was not one would misreport it to a model, or file the item again.
func TestEverySentinelKeepsItsIdentityAcrossTheWire(t *testing.T) {
	t.Parallel()
	for _, s := range sentinels {
		wrapped := fmt.Errorf("worklet: while doing the thing: %w", s.err)
		got := throughWire(t, wrapped)
		if !errors.Is(got, s.err) {
			t.Errorf("%s: errors.Is is false after the wire", s.code)
		}
		if got.Error() != wrapped.Error() {
			t.Errorf("%s: the message became %q, want %q", s.code, got, wrapped)
		}
		for _, other := range sentinels {
			if other.code != s.code && errors.Is(got, other.err) && !errors.Is(wrapped, other.err) {
				t.Errorf("%s: the rebuilt error also claims to be %s", s.code, other.code)
			}
		}
	}
}

// A REFUSAL THAT IS TWO SENTINELS AT ONCE KEEPS BOTH.
//
// A page's bad parent is [doclet.ErrInvalid] AND [doclet.ErrParent], as the
// pages store builds it; a stateless node's tool branches on either, so the
// wire carries both rather than whichever it met first.
func TestARefusalThatIsTwoSentinelsKeepsBoth(t *testing.T) {
	t.Parallel()
	original := fmt.Errorf("%w (%w)",
		fmt.Errorf("%w: parent_id: page x is in the trash", doclet.ErrInvalid),
		doclet.ErrParent)
	got := throughWire(t, original)
	if !errors.Is(got, doclet.ErrInvalid) || !errors.Is(got, doclet.ErrParent) {
		t.Fatalf("a parent refusal lost an identity across the wire: %v", got)
	}
	if got.Error() != original.Error() {
		t.Fatalf("the message became %q, want %q", got, original)
	}
}

// AN ARTIFACT'S CREATE OF WHAT IS THERE CROSSES AS BOTH OF ITS SENTINELS AND
// ITS WORDS: [artifactsdomain.ErrExists], which a tool and the artifacts API
// class it by, and [statelog.ErrExists], which a person's surface tells it by
// ([statelog.Sentence]) — in its chain, not its words. The sentinels cross
// either way; the [artifactsdomain.AlreadyExists] type is what a caller reads
// What from.
//
// Mutation: drop AlreadyExists from typedKinds and errors.As finds nothing.
func TestAnArtifactsCreateOfWhatIsThereKeepsBothSentinels(t *testing.T) {
	t.Parallel()
	original := fmt.Errorf("publish: %w", &artifactsdomain.AlreadyExists{What: "a-1"})
	got := throughWire(t, original)
	if !errors.Is(got, artifactsdomain.ErrExists) || !errors.Is(got, statelog.ErrExists) {
		t.Fatalf("a create of what is there lost a sentinel across the wire: %v", got)
	}
	var exists *artifactsdomain.AlreadyExists
	if !errors.As(got, &exists) || exists.What != "a-1" {
		t.Errorf("errors.As(*artifactsdomain.AlreadyExists) after the wire = %+v", exists)
	}
	if got.Error() != original.Error() || strings.Contains(got.Error(), "statelog") {
		t.Errorf("the message became %q, want %q", got, original)
	}
	if said, _ := statelog.Sentence(got); said != statelog.AlreadyThere {
		t.Errorf("the far side tells a person %q, want %q", said, statelog.AlreadyThere)
	}
}

// A RECORD A NEWER BUILD WROTE KEEPS WHAT IT IS ABOUT ACROSS THE WIRE:
// [statelog.UnreadError]'s subject (which a deferral files it under) and the
// fields this build does not read are fields of it, which its message alone
// would lose.
//
// Mutation: drop statelog.UnreadError from typedKinds and errors.As finds
// nothing.
func TestARecordFromANewerBuildKeepsItsSubjectAcrossTheWire(t *testing.T) {
	t.Parallel()
	unread := &statelog.UnreadError{Domain: "executordomain",
		Subject: executordomain.ConversationSubject("swe", "C0FOUNDER/1700000000.000100", "").String(),
		Fields:  []string{"Capture.FromANewerBuild"}}
	original := fmt.Errorf("apply: %w", unread)
	got := throughWire(t, original)
	var crossed *statelog.UnreadError
	if !errors.As(got, &crossed) || !reflect.DeepEqual(crossed, unread) {
		t.Fatalf("errors.As(*statelog.UnreadError) after the wire = %+v, from %v", crossed, got)
	}
	if got.Error() != original.Error() {
		t.Errorf("the message became %q, want %q", got, original)
	}
}

// A RECORD NOBODY HERE CAN OPEN KEEPS ITS PLACE AND ITS KEY ACROSS THE WIRE:
// which record and which key are what a person acts on, and whether it's one
// signed under a key the node lacks or one this fleet never signed decides what
// they do, so the cause stays what it was, under the type and beside it.
//
// Mutation: drop statelog.UnopenedRecord from typedKinds and errors.As finds
// nothing.
func TestARecordThatDoesNotOpenKeepsItsKeyAcrossTheWire(t *testing.T) {
	t.Parallel()
	causes := []error{statelog.ErrRecordUnverified, statelog.ErrRecordTampered}
	for i, cause := range causes {
		original := fmt.Errorf("reanchor: %w",
			&statelog.UnopenedRecord{Seq: 41, KeyID: "key-of-before", Err: cause})
		got := throughWire(t, original)
		var unopened *statelog.UnopenedRecord
		if !errors.As(got, &unopened) || unopened.Seq != 41 || unopened.KeyID != "key-of-before" {
			t.Fatalf("errors.As(*statelog.UnopenedRecord) after the wire = %+v, from %v", unopened, got)
		}
		for _, err := range []error{got, unopened} {
			if !errors.Is(err, cause) || errors.Is(err, causes[1-i]) {
				t.Errorf("%v no longer says it is %v and that alone", err, cause)
			}
		}
		if got.Error() != original.Error() {
			t.Errorf("the message became %q, want %q", got, original)
		}
	}
}

// A FLOOR OF A LATER GENERATION IS STILL THAT ACROSS THE WIRE: a caller tells
// it from a floor nobody could read, and only one of the two is waited out.
//
// Mutation: drop statelog.ErrFloorAhead from sentinels and errors.Is is false.
func TestAFloorOfALaterGenerationIsStillThatAcrossTheWire(t *testing.T) {
	t.Parallel()
	original := fmt.Errorf("floor: %w", fmt.Errorf("%w: it is at 3 and the rows are on 2", statelog.ErrFloorAhead))
	got := throughWire(t, original)
	if !errors.Is(got, statelog.ErrFloorAhead) || got.Error() != original.Error() {
		t.Errorf("a later generation's floor crossed as %v, want %v and what it is", got, original)
	}
}

// A DELETE OF ONE FILE OF A SKILL KEEPS ITS SKILL ACROSS THE WIRE: the engine
// answers a person with the directory to delete instead, which
// [executordomain.PartOfSkillError] carries as a field, and the refusal stays
// an ErrInvalid.
//
// Mutation: drop executordomain.PartOfSkillError from typedKinds and errors.As
// finds nothing.
func TestAPartOfASkillKeepsItsSkillAcrossTheWire(t *testing.T) {
	t.Parallel()
	original := fmt.Errorf("remove: %w",
		&executordomain.PartOfSkillError{Path: "skills/deploy/go.sh", Skill: "skills/deploy"})
	got := throughWire(t, original)
	var part *executordomain.PartOfSkillError
	if !errors.As(got, &part) || part.Skill != "skills/deploy" || part.Path != "skills/deploy/go.sh" ||
		!errors.Is(got, executordomain.ErrInvalid) {
		t.Fatalf("errors.As(*executordomain.PartOfSkillError) after the wire = %+v, from %v", part, got)
	}
}

// A REFUSAL CROSSES WITH ITS REASON AND ITS CAUSE: a tool branches on the
// reason (`op_reused` has a remedy of its own), and the cause still answers
// errors.Is (a stream recreated behind `wrong_stream`). The copy's writer and
// whether the named record is the operation's own cross too, since its remedy
// turns on whose standing the reason is and whether the write landed at all.
func TestATypedRefusalCrossesWithItsFieldsAndItsCause(t *testing.T) {
	t.Parallel()
	original := fmt.Errorf("write: %w", &statelog.Unavailable{
		Reason: statelog.ReasonOpReused, Detail: "the op wrote elsewhere",
		Position: statelog.Position{Stream: trackerStream, Generation: 2, Seq: 41},
		OpID:     "op-1", CopyWriter: "node-b", Dropped: true,
		Cause: fmt.Errorf("because: %w", statelog.ErrStreamRecreated),
	})
	got := throughWire(t, original)
	var refusal *statelog.Unavailable
	if !errors.As(got, &refusal) {
		t.Fatalf("errors.As(*statelog.Unavailable) is false after the wire: %v", got)
	}
	if refusal.Reason != statelog.ReasonOpReused || refusal.OpID != "op-1" ||
		refusal.Position.Seq != 41 || refusal.Detail != "the op wrote elsewhere" ||
		refusal.CopyWriter != "node-b" || !refusal.Dropped {
		t.Errorf("the refusal's fields did not survive: %+v", refusal)
	}
	if !errors.Is(refusal.Cause, statelog.ErrStreamRecreated) {
		t.Errorf("the refusal's cause lost its identity: %v", refusal.Cause)
	}
	if !errors.Is(got, statelog.ErrUnavailable) || !errors.Is(got, statelog.ErrStreamRecreated) {
		t.Error("the chain's sentinels did not survive beside the typed value")
	}
}

// AN IDENTITY RECORD'S REFUSAL CROSSES SAYING WHETHER A PERMISSION LIFTS IT.
//
// A refusal names the permission that lifts it, none when the record's own
// rule made it, or that a person must be present when asked through a machine
// token — all read off its fields and chain — and carries what it was about
// ([iamdomain.Refusal.About]) for the asking node's log, while the person
// reads the sentence alone ([iamdomain.Sentence]).
// Mutations: drop the refusal's typed row and errors.As finds nothing on the
// far side; leave About off the wire and the asking node's sentence carries
// the ids.
func TestAnIdentityRefusalCrossesWithWhatLiftsIt(t *testing.T) {
	t.Parallel()
	for _, original := range []*iamdomain.Refusal{
		{Grants: []iam.Grant{iam.GrantAdmin},
			Err:   errors.New("only an admin can do that"),
			About: "enrol, by a party holding tracker"},
		{Grants: []iam.Grant{},
			Err:   fmt.Errorf("%w. Sign in and do it yourself", iamdomain.ErrTokenRefused),
			About: "remove, through pat:0192f"},
	} {
		got := throughWire(t, fmt.Errorf("write: %w", original))
		var refusal *iamdomain.Refusal
		if !errors.As(got, &refusal) {
			t.Fatalf("errors.As(*iamdomain.Refusal) is false after the wire: %v", got)
		}
		if !reflect.DeepEqual(refusal.Grants, original.Grants) {
			t.Errorf("the refusal names %v after the wire, want %v", refusal.Grants,
				original.Grants)
		}
		if !errors.Is(got, iamdomain.ErrRefused) {
			t.Error("the refusal is no longer ErrRefused after the wire")
		}
		if errors.Is(original, iamdomain.ErrTokenRefused) !=
			errors.Is(got, iamdomain.ErrTokenRefused) {
			t.Errorf("the token refusal's identity did not cross: %v", got)
		}
		if refusal.About != original.About || !strings.Contains(got.Error(),
			original.About) {
			t.Errorf("what the refusal was about crossed as %q in %q, want %q",
				refusal.About, got.Error(), original.About)
		}
		if said := iamdomain.Sentence(got); said != "write: "+original.Err.Error() {
			t.Errorf("the asking node tells a person %q, want %q", said,
				"write: "+original.Err.Error())
		}
	}
}

// THE ROUTER'S OWN WORDS CROSS TOO, and every answer its failover turns on:
// an unserved estate says who was asked across a second hop and whether they
// were data or Gitlet nodes, and a rebuilt unvouched step still reads as one
// another node's ledger may answer, or the router would stop at it rather
// than ask the next under its operation id.
func TestTheRouterReadsARefusalTheWayItWasSent(t *testing.T) {
	t.Parallel()
	var unserved *ErrUnserved
	if !errors.As(throughWire(t, &ErrUnserved{Detail: "data-a: no answer", NodeSilent: true}), &unserved) ||
		unserved.Detail != "data-a: no answer" || !unserved.Silent() || unserved.Git {
		t.Fatalf("an unserved estate crossed as %+v", unserved)
	}
	if !errors.As(throughWire(t, &ErrUnserved{Detail: "git-a: no answer", Git: true}), &unserved) ||
		!unserved.Git || !strings.Contains(unserved.Error(), "no Gitlet node") {
		t.Fatalf("an unserved git walk crossed as %+v", unserved)
	}
	unvouchedStep := throughWire(t, fmt.Errorf("walk: %w", worklet.ErrStepUnvouched))
	if !unvouched(opCreateTask.spec, nil, unvouchedStep) {
		t.Errorf("an unvouched step crossed as %v, which the router reads as final", unvouchedStep)
	}
	if unvouched(opCommentPage.spec, nil, unvouchedStep) {
		t.Error("a page write — never repeated — was read as one to ask again")
	}
}

// A TAG CLASH CROSSES AS A TAG CLASH, whose other tag is what the tool names
// back to the model.
func TestAStructuredRefusalKeepsItsValue(t *testing.T) {
	t.Parallel()
	original := &worklet.TagClash{Project: "ENG", Slug: "bug-fix", Label: "Bug fix",
		Other: worklet.Tag{Slug: "bugfix", Label: "Bugfix"}}
	var clash *worklet.TagClash
	if !errors.As(throughWire(t, original), &clash) {
		t.Fatal("errors.As(*worklet.TagClash) is false after the wire")
	}
	if !reflect.DeepEqual(clash, original) {
		t.Errorf("clash = %+v, want %+v", clash, original)
	}
}

// A REFUSAL'S WORDS FOR A PERSON CROSS WITH IT (ADR-0060), whether beside its
// error or carried by a typed refusal. AND A ROLLING UPGRADE DEGRADES TO THE
// FLOOR: an older peer's refusal reads as unphrased, which the act route
// answers with its code's own sentence, never the model's message.
func TestARefusalsPersonWordsCrossTheRouter(t *testing.T) {
	t.Parallel()
	said := throughWire(t, fmt.Errorf("thread: %w", caveat.Saying(
		fmt.Errorf("worklet: the choice is not an option: %w", worklet.ErrInvalid),
		caveat.NotAnOption())))
	if got := caveat.RefusalOf(said); got != caveat.NotAnOption() {
		t.Errorf("a phrased refusal crossed as %q", got.Person())
	}
	if !errors.Is(said, worklet.ErrInvalid) {
		t.Error("the phrasing hid the refusal's class on the wire")
	}
	capped := throughWire(t, &worklet.TextCapError{Field: worklet.TextTitle,
		Size: 300, Limit: 256})
	if got := caveat.RefusalOf(capped); got != caveat.TitleTooLong() {
		t.Errorf("a title over its cap crossed as %q", got.Person())
	}
	older := decodeError(&wireError{Message: "worklet: the choice \"x\" is not an " +
		"option of the decision", Sentinels: []string{"worklet.ErrInvalid"}})
	if got := caveat.RefusalOf(older); !got.IsZero() {
		t.Errorf("an older peer's refusal read as phrased: %q", got.Person())
	}
}

// A REFUSAL A PERSON IS SHOWN CROSSES AS THE SENTENCE THEY ARE SHOWN.
//
// Each package's Sentence finds the writer's words by unwrapping the package's
// refusal TYPE, so the type must cross with its fields or the person reads
// "worklet: …", "doclet: invalid: …" or "chatlet: invalid: …". The class must
// survive too (a surface picks by it), and every sentinel the refusal holds,
// its own beside its class included, which a caller acting on that refusal
// tests.
func TestARefusalsSentenceSurvivesTheWire(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		refusal  error
		marks    []error
		sentence func(error) string
		// typed is the refusal's own value out of an error, or nil.
		typed func(error) error
	}{
		{"tracker invalid", &worklet.Refusal{Mark: worklet.ErrInvalid,
			Err: errors.New("a title is required — give the item one")},
			[]error{worklet.ErrInvalid}, worklet.Sentence, trackerRefusal},
		{"tracker forbidden", &worklet.Refusal{Mark: worklet.ErrForbidden,
			Err: errors.New("only ana may close this — ask her")},
			[]error{worklet.ErrForbidden}, worklet.Sentence, trackerRefusal},
		{"tracker forbidden with a sentinel of its own", &worklet.Refusal{
			Mark: worklet.ErrForbidden, Also: worklet.ErrRestoresOthers,
			Err: errors.New("2 other tasks went to the trash with it — ask ana")},
			[]error{worklet.ErrForbidden, worklet.ErrRestoresOthers},
			worklet.Sentence, trackerRefusal},
		{"pages", &doclet.InvalidError{Field: "title",
			Why: "is empty — give the page one"},
			[]error{doclet.ErrInvalid}, doclet.Sentence, pagesRefusal},
		{"chat", &chatlet.InvalidError{Field: "name",
			Why: "is longer than 80 bytes — shorten it"},
			[]error{chatlet.ErrInvalid}, chatlet.Sentence, chatRefusal},
		// A mark on a person's inbox, decided on the data node whose copy
		// holds it. Mutation: drop inbox.Refusal from typedKinds and this fails.
		{"inbox", &inbox.Refusal{Mark: inbox.ErrFull,
			Why: "the read list holds 256 notices — mark them read through one"},
			[]error{inbox.ErrFull}, inbox.Sentence, inboxRefusal},
		// A retention gesture's told refusal, reached through the router.
		// Mutation: drop statelog.Telling from typedKinds and this fails.
		{"a told gesture", &statelog.Telling{Say: "the window is held by node-2",
			Err: statelog.ErrReanchorRefused},
			[]error{statelog.ErrReanchorRefused}, toldSentence, toldRefusal},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			want := c.sentence(c.refusal)
			if want == c.refusal.Error() {
				t.Fatalf("the original %q has no sentence apart from its message, so "+
					"this case would pass whatever the wire did", want)
			}
			got := throughWire(t, c.refusal)
			if said := c.sentence(got); said != want {
				t.Errorf("a person is shown %q across the wire, want %q", said, want)
			}
			if got.Error() != c.refusal.Error() {
				t.Errorf("the message became %q, want %q", got, c.refusal)
			}
			rebuilt := c.typed(got)
			if rebuilt == nil {
				t.Fatalf("the refusal's type did not cross: %v", got)
			}
			for _, mark := range c.marks {
				if !errors.Is(got, mark) {
					t.Errorf("the error lost %v across the wire: %v", mark, got)
				}
				if !errors.Is(rebuilt, mark) {
					t.Errorf("the rebuilt refusal no longer answers %v: %#v", mark, rebuilt)
				}
			}
		})
	}
}

func trackerRefusal(err error) error {
	var r *worklet.Refusal
	if errors.As(err, &r) {
		return r
	}
	return nil
}

func pagesRefusal(err error) error {
	var r *doclet.InvalidError
	if errors.As(err, &r) {
		return r
	}
	return nil
}

func toldSentence(err error) string {
	said, _ := statelog.Tell(err)
	return said
}

func toldRefusal(err error) error {
	var r *statelog.Telling
	if errors.As(err, &r) {
		return r
	}
	return nil
}

func chatRefusal(err error) error {
	var r *chatlet.InvalidError
	if errors.As(err, &r) {
		return r
	}
	return nil
}

func inboxRefusal(err error) error {
	var r *inbox.Refusal
	if errors.As(err, &r) {
		return r
	}
	return nil
}

// AN IDENTITY THIS BUILD DOES NOT KNOW IS DROPPED AND THE WORDS KEPT — a
// newer peer's sentinel mid-upgrade must not turn an answer into a failure to
// decode one.
func TestAnUnknownIdentityKeepsItsMessage(t *testing.T) {
	t.Parallel()
	got := decodeError(&wireError{Message: "something new went wrong",
		Sentinels: []string{"worklet.ErrFromTheFuture"},
		Typed:     []typedError{{Code: "worklet.FutureRefusal"}}})
	if got == nil || got.Error() != "something new went wrong" {
		t.Fatalf("got %v", got)
	}
}

// neverCrosses is every error type of the crossing packages that never
// crosses the wire as itself, each with why, answered once in review rather
// than skipped by its spelling. An entry whose type is gone fails the gate.
var neverCrosses = map[string]string{
	"estate.remoteError": "the wire's own rebuilt error, which is what every " +
		"other value here crosses AS: it never crosses itself",
	"statelog.nodeFault": "a join's mark on a failure of its node's own, read " +
		"by the Adopter alone, which answers it as ErrJoinerFault: a join runs " +
		"on the node joining and answers nobody over the wire",
	"statelog.givenUp": "a join's mark on what ended it before its install with " +
		"no donor at fault, opened by Adopter.Join alone; Adopter.AdoptOwn hands " +
		"it on to the same node's join, as the error it wraps: a join runs on " +
		"the node joining and answers nobody over the wire",
	"statelog.NoOffer": "what the donors answered a join that found no snapshot, " +
		"read by the engine that asked: a join runs on the node joining and " +
		"answers nobody over the wire, and its message is every refusal's own",
	"statelog.lost": "an offer refused because adopting it would lose this node's " +
		"records, read by Adopter.Join alone, which files its logs in " +
		"NoOffer.NotHeld: a join runs on the node joining and answers nobody " +
		"over the wire",
	"statelog.stopError": "why an applier stopped, which the runner holding the " +
		"stop alone asks for (Runner.Halted) to raise this node's own alarm: its " +
		"message is the error it wraps, and what it is crosses as that error's " +
		"identities, statelog.ErrStopped among them",
	"statelog.RowMissingError": "an applier's failure at a record whose row is " +
		"missing, which the runner retrying it alone asks for (Runner.StandsAt): its " +
		"message is the error it wraps, and what it is crosses as that error's " +
		"identities",
	"statelog.UnreadGates": "the gate records a node can't read, which its own " +
		"publisher alone asks for and answers as the registered statelog.Unavailable, " +
		"each of them in its Name; anywhere else what it is crosses as the " +
		"identities of the errors it wraps",
	"statelog.unreadGate": "one of statelog.UnreadGates on its way there, which " +
		"the fold over the log's gates alone asks for, in the call that read it",
	"caveat.saying": "caveat.Saying's wrapper, which holds nothing of its own " +
		"to rebuild: its message is the error it wraps, and what it is crosses " +
		"as that error's identities and as the caveat.Said beside it, which is " +
		"registered; nothing outside caveat can ask errors.As for it",
	"estate.declined": "a half that ran nothing for a reason of its own, which " +
		"the server answers as the unserved status no_backend with the half's " +
		"reason as its detail (ranNothingDetail), and the router's own walk " +
		"reads in process: the asker moves on, so no error crosses",
	"estate.unreadyGit": "a git half's gitlet.ErrGitUnready as the walk reads it, " +
		"which the server answers as the unserved status behind with the " +
		"half's sentence as its detail and its reason beside it (reply.Unready): " +
		"what crosses is that status, never this wrapper",
	"gitlet.checksFileError": "a .crewlet/checks.yaml refused where its bytes are " +
		"read, and answered there: no estate operation answers one, and its " +
		"faults' kinds, errors, would not survive the wire's JSON; a caller " +
		"reads it as a join of *config.Fault that IS gitlet.ErrInvalid, never " +
		"as the type",
	"gitlet.formatError": "a layer file's bytes refused by the Gitlet node reading " +
		"them, which CheckLayer and LayLayer answer as gitlet.ErrBadLayer — the " +
		"registered sentinel — and isFormat alone asks errors.As for it, in " +
		"the gitlet package itself",
}

// THE REGISTRY IS COMPLETE: every exported sentinel and error type of the
// packages whose errors cross is registered, parsed from their source, since
// what a tool compares grows in other packages and nothing else would tell.
func TestEveryErrorOfTheCrossingPackagesIsRegistered(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	registeredSentinels := map[string]bool{}
	for _, s := range sentinels {
		registeredSentinels[s.code] = true
	}
	registeredTypes := map[string]bool{}
	for _, k := range typedKinds {
		registeredTypes[k.code] = true
	}
	var found int
	exempt := map[string]bool{}
	// Every domain an operation floors on, read off the domains
	// ([crossingDomains]) rather than a hand list that could miss one and
	// cross its refusals as words alone. Beside them, the packages whose
	// errors every domain's answers carry: this one's (the router's, and a
	// second hop's), the state log's, the identity vocabulary's and the
	// session's, the artifacts' vocabularies, caveat's (ADR-0060), the inbox
	// rules', the search index's, email's and executorkeep's session bound. A code is
	// the identifier as Go spells it, so a nested package is named by its
	// last element.
	packages := append([]string{"statelog", "estate", "iam", "iam/session", "executorkeep",
		"artifacts", "artifacts/manifest", "artifacts/mediatype",
		"artifactdata/canon", "artifactdata/query", "caveat", "inbox", "search", "email", "email/book"},
		crossingDomains(t)...)
	for _, pkg := range packages {
		vars, types := declaredErrors(t, filepath.Join(root, "internal", filepath.FromSlash(pkg)))
		name := path.Base(pkg)
		for _, v := range vars {
			found++
			if !registeredSentinels[name+"."+v] {
				t.Errorf("%s.%s is an exported sentinel that does not cross the wire: "+
					"register it in estate's sentinels", name, v)
			}
		}
		for _, ty := range types {
			found++
			if _, never := neverCrosses[name+"."+ty]; never {
				exempt[name+"."+ty] = true
				continue
			}
			if !ast.IsExported(ty) {
				// An unexported error type cannot cross: the wire
				// rebuilds a type from its exported fields, so it arrives
				// as its message alone (package doc, "Errors keep their
				// identity").
				t.Errorf("%s.%s is an unexported error type, which the wire "+
					"rebuilds as its message alone: export it with its fields "+
					"and register it in estate's typedKinds", name, ty)
				continue
			}
			if !registeredTypes[name+"."+ty] {
				t.Errorf("%s.%s is an error type that does not cross the wire: "+
					"register it in estate's typedKinds", name, ty)
			}
		}
	}
	for ty := range neverCrosses {
		if !exempt[ty] {
			t.Errorf("%s is listed as never crossing the wire, and no crossing "+
				"package declares it any more: drop it from neverCrosses", ty)
		}
	}
	// A GATE THAT READ NOTHING PASSES — so it says what it read.
	if found < 30 {
		t.Fatalf("the gate found only %d declarations; it is not reading the packages", found)
	}
}

// flooredDomains is every domain an operation may carry its floor on, as the
// domain declares itself — held against [floorStreams] by [crossingDomains],
// so a domain the router floors is one whose package the error gate reads.
var flooredDomains = []statelog.Domain{
	worklet.Domain{}, doclet.Domain{}, usage.Domain{}, gitlet.Domain{},
	iamdomain.Domain{}, artifactsdomain.Domain{}, artifactdata.Domain{},
	chatlet.Domain{}, executordomain.Domain{}, accessdomain.Domain{}, atlasdomain.Domain{},
	advisordomain.Domain{}, emaildomain.Domain{},
}

// crossingDomains is the package of every domain an operation floors on,
// relative to internal/ — after holding [flooredDomains] to [floorStreams] in
// both directions, the stream each names included.
func crossingDomains(t *testing.T) []string {
	t.Helper()
	internal := path.Dir(reflect.TypeFor[Backend]().PkgPath())
	held := map[string]bool{}
	var out []string
	for _, d := range flooredDomains {
		stream, floored := floorStreams[d.Name()]
		if !floored || stream != d.Stream().Name {
			t.Errorf("%s floors on %q in floorStreams, and its own declaration names %q: "+
				"keep flooredDomains to the domains an operation floors on",
				d.Name(), stream, d.Stream().Name)
		}
		held[d.Name()] = true
		out = append(out, strings.TrimPrefix(reflect.TypeOf(d).PkgPath(), internal+"/"))
	}
	for name := range floorStreams {
		if !held[name] {
			t.Errorf("operations floor on the %s domain's log and flooredDomains does not "+
				"name it: add its Domain, so the error gate reads its package", name)
		}
	}
	return out
}

// declaredErrors is every exported Err* package variable and every type with
// an `Error() string` method — exported or not — in one package directory,
// tests excluded.
func declaredErrors(t *testing.T, dir string) (vars, types []string) {
	t.Helper()
	fset := token.NewFileSet()
	matches, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range matches {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if d.Tok != token.VAR {
					continue
				}
				for _, spec := range d.Specs {
					for _, name := range spec.(*ast.ValueSpec).Names {
						if name.IsExported() && strings.HasPrefix(name.Name, "Err") {
							vars = append(vars, name.Name)
						}
					}
				}
			case *ast.FuncDecl:
				if d.Recv == nil || d.Name.Name != "Error" || len(d.Type.Params.List) != 0 {
					continue
				}
				recv := d.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				if ident, ok := recv.(*ast.Ident); ok {
					types = append(types, ident.Name)
				}
			}
		}
	}
	slices.Sort(vars)
	slices.Sort(types)
	return slices.Compact(vars), slices.Compact(types)
}

// A GITLET REFUSAL CROSSES NAMING ITS FIELD as a value: a write refused on a data node still names
// its field on the asking node (ADR-0060) and stays ErrInvalid with its sentence.
// Mutation: drop gitlet.FieldRefused's typed row and errors.As finds nothing.
func TestAGitletRefusalCrossesNamingItsField(t *testing.T) {
	t.Parallel()
	original := &gitlet.FieldRefused{Field: "close.reason",
		Err: fmt.Errorf("%w: close.reason: 5000 bytes: at most 2048", gitlet.ErrInvalid)}
	got := throughWire(t, fmt.Errorf("propose: %w", original))
	var refused *gitlet.FieldRefused
	if !errors.As(got, &refused) || refused.Field != "close.reason" {
		t.Fatalf("the refusal crossed as %v (%+v), want one naming close.reason", got, refused)
	}
	if !errors.Is(got, gitlet.ErrInvalid) || got.Error() != "propose: "+original.Error() {
		t.Errorf("the refusal crossed as %q, want ErrInvalid saying %q", got, "propose: "+original.Error())
	}
}
