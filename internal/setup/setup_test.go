package setup_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/setup"
)

var pinned = time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)

// --- names ----------------------------------------------------------------- //

// A DERIVED NAME MUST BE ONE A ${VAR} CAN REFERENCE, or the secret is stored
// somewhere the config it points at cannot reach. The grammar is envref's
// own, so a handle with a hyphen in it is the ordinary case rather than an
// exotic one.
func TestADerivedSecretNameIsAlwaysReferenceable(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		kind integration.Kind
		req  setup.Requirement
		want string
	}{
		"the plain case": {
			desk,
			setup.Requirement{Field: "webhook_token"},
			"DESK_WEBHOOK_TOKEN",
		},
		"a per-seat requirement carries its handle": {
			desk,
			setup.Requirement{Field: "bot_token", Seat: "sre-lead"},
			"DESK_BOT_TOKEN_SRE_LEAD",
		},
		"a handle the grammar refuses becomes one it accepts": {
			desk,
			setup.Requirement{Field: "bot_token", Seat: "nova.1-eu"},
			"DESK_BOT_TOKEN_NOVA_1_EU",
		},
		"the third-party app's own declaration wins": {
			desk,
			setup.Requirement{Field: "webhook_token", SecretName: "DD_TOKEN"},
			"DD_TOKEN",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := setup.SecretNameFor(tc.kind, tc.req)
			if got != tc.want {
				t.Fatalf("SecretNameFor = %q, want %q", got, tc.want)
			}
			if !setup.ValidSecretName(got) {
				t.Fatalf("%q is not a name a ${VAR} can reference", got)
			}
		})
	}
}

// EVERY VENDOR KIND DERIVES A NAME THE GRAMMAR ACCEPTS, which is what lets
// the slug skip the leading-digit rule: a derived name always begins with the
// kind, and a kind that did not start with a letter would break that
// silently, on one third-party app, for the seats whose handles start with a
// digit.
func TestEveryVendorKindDerivesAReferenceableName(t *testing.T) {
	t.Parallel()
	for _, kind := range integration.Kinds {
		for _, seat := range []string{"", "1st-line", "nova.1"} {
			got := setup.SecretNameFor(kind,
				setup.Requirement{Field: "bot_token", Seat: seat})
			if !setup.ValidSecretName(got) {
				t.Errorf("%s/%q derives %q, which no ${VAR} can reference", kind, seat, got)
			}
		}
	}
}

// And two seats whose handles differ only by a separator stay two names. A
// slug that dropped the separator would seal one seat's credential under the
// other's name.
func TestTwoSeatsNeverCollideOnOneName(t *testing.T) {
	t.Parallel()
	a := setup.SecretNameFor(desk,
		setup.Requirement{Field: "bot_token", Seat: "nova-1"})
	b := setup.SecretNameFor(desk,
		setup.Requirement{Field: "bot_token", Seat: "nova1"})
	if a == b {
		t.Fatalf("nova-1 and nova1 both derive %q", a)
	}
}

// --- pointers -------------------------------------------------------------- //

// THREE OUTCOMES, and they are three different situations. An empty slot gets
// a new pointer; a slot already naming a variable is written THROUGH, which
// is what makes a rotation a change to the store rather than to the company;
// a slot holding a literal is refused, because overwriting it would edit the
// company from a setup form and destroy a credential somebody put there.
func TestAPointerIsMintedReusedOrRefused(t *testing.T) {
	t.Parallel()
	req := setup.Requirement{
		Field: "webhook_token", ConfigPath: "integrations.desk.webhook_token",
		SecretName: "DESK_WEBHOOK_TOKEN", Kind: setup.KindSecret,
	}

	name, writes, err := setup.PointerFor(desk, req, "")
	if err != nil || name != "DESK_WEBHOOK_TOKEN" || !writes {
		t.Fatalf("empty slot = (%q, %v, %v), want a new pointer", name, writes, err)
	}

	name, writes, err = setup.PointerFor(desk, req, "  ${OLD_EXISTING}  ")
	if err != nil || name != "OLD_EXISTING" || writes {
		t.Fatalf("existing pointer = (%q, %v, %v), want a write through it", name, writes, err)
	}

	var literal *setup.ErrLiteralInConfig
	if _, _, err = setup.PointerFor(desk, req, "plain-text"); !errors.As(err, &literal) {
		t.Fatalf("a literal was not refused: %v", err)
	} else if literal.Path != req.ConfigPath {
		t.Errorf("the refusal names %q, not the path", literal.Path)
	}

	// A COMPOSITE is refused too, and it is the case a "does it contain
	// ${" check would wave through: the variable holds a fragment, so
	// writing a credential into it would replace a hostname.
	if _, _, err = setup.PointerFor(desk, req, "https://${HOST}/x"); !errors.As(err, &literal) {
		t.Fatalf("a composite was not refused: %v", err)
	}
}

// --- resolution ------------------------------------------------------------ //

// PRESENT AND RESOLVED ARE TWO FACTS, and the gap between them is the silent
// outage: the config shows a secret, the third-party app shows a healthy
// hook, and every delivery is refused with nothing naming the variable.
func TestResolutionSeparatesWrittenDownFromUsable(t *testing.T) {
	t.Parallel()
	store := map[string]string{"HAVE": "value", "EMPTY": ""}
	resolve := func(name string) (string, bool) { v, ok := store[name]; return v, ok }

	for name, tc := range map[string]struct {
		stored          string
		resolve         func(string) (string, bool)
		wantPresent     bool
		wantResolved    *bool
		wantNilResolved bool
	}{
		"nothing written down":   {"", resolve, false, nil, true},
		"a reference that holds": {"${HAVE}", resolve, true, boolPtr(true), false},
		"a reference that does not": {
			"${MISSING}", resolve, true, boolPtr(false), false,
		},
		"a reference resolving to nothing": {
			"${EMPTY}", resolve, true, boolPtr(false), false,
		},
		// A literal in the document IS the value: present and resolved,
		// whatever the store holds.
		"a literal": {"plain", resolve, true, boolPtr(true), false},
		// AND A PROCESS THAT CANNOT SAY SAYS SO. Reporting false here
		// would tell an operator a working credential is broken.
		"no resolver at all": {"${HAVE}", nil, true, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			present, resolved := setup.Resolution(tc.stored, tc.resolve)
			if present != tc.wantPresent {
				t.Errorf("present = %v, want %v", present, tc.wantPresent)
			}
			switch {
			case tc.wantNilResolved:
				if resolved != nil {
					t.Errorf("resolved = %v, want null", *resolved)
				}
			case resolved == nil:
				t.Errorf("resolved = null, want %v", *tc.wantResolved)
			case *resolved != *tc.wantResolved:
				t.Errorf("resolved = %v, want %v", *resolved, *tc.wantResolved)
			}
		})
	}
}

// A requirement written down but unresolved is NOT satisfied. That is the
// whole point of asking two questions.
func TestSatisfiedNeedsBothHalves(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		req  setup.Requirement
		want bool
	}{
		{"absent", setup.Requirement{}, false},
		{"present and resolved", setup.Requirement{Present: true, Resolved: boolPtr(true)}, true},
		{"present and unresolved", setup.Requirement{Present: true, Resolved: boolPtr(false)}, false},
		// Where resolution is unknown, present is the most that can be
		// claimed and it is claimed: a reader with no resolver must not
		// show a permanent list of things to fix that are already fine.
		{"present, cannot say", setup.Requirement{Present: true}, true},
	}
	for _, tc := range cases {
		if got := tc.req.Satisfied(); got != tc.want {
			t.Errorf("%s: Satisfied() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func boolPtr(v bool) *bool { return &v }

// --- the ordered write ------------------------------------------------------ //

// founder is the party every submission here is made by: a person through
// their own machine token, so each part of the attribution is distinct.
var founder = iam.Actor{Name: "founder", Kind: iam.ActorHuman,
	OperatorID: "pat:0192f00d-0000-7000-8000-00000000000a"}

// deployToken is the Tier A token a managed document names as its writer:
// the deployment's own credential, acting as itself.
var deployToken = iam.Actor{Name: iam.TokenLogin("deploy"), Kind: iam.ActorOperator,
	OperatorID: iam.TokenLogin("deploy")}

// founderRecorded is founder as the recorder logs a write's author.
const founderRecorded = "founder/human/pat:0192f00d-0000-7000-8000-00000000000a"

// recorder stands in for the two stores, and records the ORDER, which is what
// this whole file is about.
type recorder struct {
	events  []string
	secrets map[string]string
	// failSet is what Set answers once failSetAfter values are sealed, so a
	// case can fail the second credential of a submission rather than the
	// first. failApp is what every document write answers: a patch, a
	// seat and a reload.
	failSet      error
	failSetAfter int
	failApp      error
	active       string
	seat         []byte
	// writers, when set, are the only CREDENTIALS a check admits — a
	// managed document, the way the config surface answers one: it judges
	// the credential a write came through, never the author's name.
	writers []string
	// refuses is what every check of a document answers, as one that the
	// change leaves invalid does.
	refuses error
	// checked is every write that was asked about, as events has it once it is
	// made, and kept apart from them so the order the other cases pin is unchanged.
	checked []string
}

// errManaged is the recorder's refusal of a credential it does not admit.
var errManaged = errors.New("the company document is managed")

func (r *recorder) check(write string, by iam.Actor) error {
	r.checked = append(r.checked, write)
	if len(r.writers) > 0 && !slices.Contains(r.writers, by.OperatorID) {
		return errManaged
	}
	return r.refuses
}

func (r *recorder) Check(_ context.Context, patch []byte, by iam.Actor, expect string) error {
	return r.check(string(patch)+" expect="+expect, by)
}

func (r *recorder) CheckSeat(_ context.Context, handle string, body []byte, by iam.Actor, expect string) error {
	return r.check(handle+" body="+string(body)+" expect="+expect, by)
}

func (r *recorder) Set(_ context.Context, name, value string, by secrets.Author,
	source secrets.Source, _ time.Time) error {

	if r.failSet != nil && len(r.secrets) >= r.failSetAfter {
		return r.failSet
	}
	if r.secrets == nil {
		r.secrets = map[string]string{}
	}
	r.secrets[name] = value
	r.events = append(r.events, "secret:"+name+" by="+by.Name+"/"+by.Kind+"/"+
		by.OperatorID+" source="+string(source))
	return nil
}

func (r *recorder) Apply(_ context.Context, patch []byte, summary string, by iam.Actor,
	expect string) (string, int64, error) {

	if r.failApp != nil {
		return "", 0, r.failApp
	}
	r.events = append(r.events, "patch:"+string(patch)+" summary="+summary+
		" expect="+expect+" by="+by.Name+"/"+string(by.Kind)+"/"+by.OperatorID)
	return "rev-1", 7, nil
}

func (r *recorder) Seat(_ context.Context, handle string) ([]byte, error) {
	if r.seat == nil {
		return []byte(`{"name":"` + handle + `","handle":"` + handle + `"}`), nil
	}
	return r.seat, nil
}

func (r *recorder) SetSeat(
	_ context.Context, handle string, body []byte, summary string, by iam.Actor,
	expect string,
) (string, int64, error) {
	if r.failApp != nil {
		return "", 0, r.failApp
	}
	r.events = append(r.events,
		"seat:"+handle+" body="+string(body)+" summary="+summary+" expect="+expect+
			" by="+by.Name+"/"+string(by.Kind)+"/"+by.OperatorID)
	return "rev-3", 9, nil
}

func (r *recorder) StillStands(_ context.Context, expect string) (string, bool, error) {
	active := cmp.Or(r.active, "rev-0")
	return active, active == expect, nil
}

func (r *recorder) Reload(_ context.Context, summary string, _ iam.Actor,
	expect string) (string, int64, error) {

	if r.failApp != nil {
		return "", 0, r.failApp
	}
	r.events = append(r.events, "reload:"+summary+" expect="+expect)
	return "rev-2", 8, nil
}

// withStored copies a requirement list with one field's stored value set,
// which is how a test says "the document already holds this here".
func withStored(reqs []setup.Requirement, field, stored string) []setup.Requirement {
	out := make([]setup.Requirement, len(reqs))
	copy(out, reqs)
	for i := range out {
		if out[i].Field == field {
			out[i].Stored = stored
		}
	}
	return out
}

func writer(rec *recorder) setup.Writer {
	return setup.Writer{Secrets: rec, Config: rec, Now: func() time.Time { return pinned }}
}

// desk is a made-up service these cases connect.
const desk = integration.Kind("desk")

var deskReqs = []setup.Requirement{
	{
		Field: "webhook_token", Kind: setup.KindSecret, Required: true,
		ConfigPath: "integrations.desk.webhook_token", SecretName: "DESK_WEBHOOK_TOKEN",
	},
	{
		Field: "route_to", Kind: setup.KindHandle, Required: true,
		ConfigPath: "integrations.desk.route_to",
	},
}

// A WRITER MISSING A HALF REFUSES BY FIELD, before it writes anything.
//
// Every Writer the API builds carries both, so this is a wiring mistake rather
// than a node shape, and the refusal names the field to set rather than a
// process with no store. The config half is checked before anything is sealed,
// and the secret half before the first credential is, so neither leaves a
// value in the store with nothing pointing at it.
func TestAWriterMissingAHalfRefusesByField(t *testing.T) {
	t.Parallel()
	submit := setup.Submission{
		Kind:   desk,
		Values: map[string]string{"webhook_token": "s3cr3t-value", "route_to": "sre-lead"},
	}

	_, err := setup.Writer{}.Write(context.Background(), deskReqs, submit)
	if err == nil || !strings.Contains(err.Error(), "Writer.Config") {
		t.Errorf("a writer with no config surface = %v, want a refusal naming Writer.Config", err)
	}

	rec := &recorder{}
	_, err = setup.Writer{Config: rec}.Write(context.Background(), deskReqs, submit)
	if err == nil || !strings.Contains(err.Error(), "Writer.Secrets") {
		t.Errorf("a writer with no secret store = %v, want a refusal naming Writer.Secrets", err)
	}
	if len(rec.events) != 0 {
		t.Errorf("the refused submission still wrote %v", rec.events)
	}
}

// THE SECRET IS DURABLE BEFORE THE POINTER LANDS. The other order leaves the
// config naming a secret with nothing behind it, and the route it guards
// answering 503 to every delivery for the length of the window, which looks
// exactly like an attack.
func TestTheSecretIsWrittenBeforeTheConfigPointsAtIt(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	result, err := writer(rec).Write(context.Background(), deskReqs, setup.Submission{
		Kind:    desk,
		Values:  map[string]string{"webhook_token": "s3cr3t-value", "route_to": "sre-lead"},
		Summary: "connect desk", By: founder,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.events) != 2 {
		t.Fatalf("events = %v", rec.events)
	}
	if !strings.HasPrefix(rec.events[0], "secret:DESK_WEBHOOK_TOKEN") {
		t.Fatalf("the first write was %q, want the secret", rec.events[0])
	}
	if !strings.HasPrefix(rec.events[1], "patch:") {
		t.Fatalf("the second write was %q, want the config", rec.events[1])
	}
	// The pointer, never the value.
	if strings.Contains(rec.events[1], "s3cr3t-value") {
		t.Fatalf("the patch carries the credential: %s", rec.events[1])
	}
	if !strings.Contains(rec.events[1], `"webhook_token":"${DESK_WEBHOOK_TOKEN}"`) {
		t.Fatalf("the patch does not point at the secret: %s", rec.events[1])
	}
	// Both fields of one third-party app merge into one object rather than the
	// second replacing the first.
	if !strings.Contains(rec.events[1], `"route_to":"sre-lead"`) {
		t.Fatalf("the patch lost the non-secret field: %s", rec.events[1])
	}
	if len(result.Secrets) != 1 || result.Secrets[0] != "DESK_WEBHOOK_TOKEN" {
		t.Errorf("wrote_secrets = %v", result.Secrets)
	}
	// BOTH WRITES ARE THE SUBMITTER'S, whole: the author, their kind and
	// the credential they submitted through, on the sealed row and on the
	// revision alike. Mutation: hand either write only the name and its
	// half fails.
	for i, what := range []string{"the sealed row", "the revision"} {
		if !strings.Contains(rec.events[i], " by="+founderRecorded) {
			t.Errorf("%s is written %q, want by=%s", what, rec.events[i],
				founderRecorded)
		}
	}
	if rec.secrets["DESK_WEBHOOK_TOKEN"] != "s3cr3t-value" {
		t.Errorf("the sealed value is %q", rec.secrets["DESK_WEBHOOK_TOKEN"])
	}
}

// AN APP IS CONNECTED BY ITS BLOCK, so a submission that changes the document
// names it, even where everything it writes is another block's. The engine
// starts no app whose block is missing, and a form that saved its other answers
// would say the app is connected.
//
// Mutation: leave the block out where the patch has none, and the first case
// writes the chat's setting alone.
func TestASubmissionNamesTheAppsOwnBlock(t *testing.T) {
	t.Parallel()
	elsewhere := setup.Requirement{Field: "chat.typing_status", Kind: setup.KindChoice, ConfigPath: "chat.typing_status"}
	reqs := append([]setup.Requirement{elsewhere}, deskReqs...)
	for _, tc := range []struct {
		name   string
		values map[string]string
		want   string
	}{
		{"an answer that is another block's", map[string]string{"chat.typing_status": "always"},
			`{"chat":{"typing_status":"always"},"integrations":{"desk":{}}}`},
		{"beside one of its own", map[string]string{"chat.typing_status": "always", "route_to": "sre-lead"},
			`{"chat":{"typing_status":"always"},"integrations":{"desk":{"route_to":"sre-lead"}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := &recorder{}
			if _, err := writer(rec).Write(t.Context(), reqs, setup.Submission{Kind: desk, Values: tc.values}); err != nil {
				t.Fatal(err)
			}
			if len(rec.events) != 1 || !strings.Contains(rec.events[0], tc.want) {
				t.Errorf("events = %v, want one patch of %s", rec.events, tc.want)
			}
		})
	}
}

// A ROTATION PUBLISHES ANYWAY. The pointer is already correct, so the patch
// is empty, and a value written into the store after the last apply is
// invisible to every running seat until something activates.
func TestRotatingAValueStillAdvancesTheEpoch(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	rotating := withStored(deskReqs, "webhook_token", "${DESK_WEBHOOK_TOKEN}")
	result, err := writer(rec).Write(context.Background(), rotating, setup.Submission{
		Kind:    desk,
		Values:  map[string]string{"webhook_token": "fresh"},
		Summary: "rotate desk", By: founder,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Reloaded {
		t.Fatal("a rotation did not report the reload")
	}
	if len(rec.events) != 2 || !strings.HasPrefix(rec.events[1], "reload:") {
		t.Fatalf("events = %v, want the secret then a reload", rec.events)
	}
}

// A field the third-party app does not declare is refused HAVING WRITTEN
// NOTHING. Ignoring it while answering 201 is the worst of both: the caller
// believes the value landed and nothing holds it.
func TestAnUnknownFieldIsRefusedBeforeAnythingIsWritten(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	_, err := writer(rec).Write(context.Background(), deskReqs, setup.Submission{
		Kind:   desk,
		Values: map[string]string{"webhook_token": "tok", "site": "eu"},
	})
	if err == nil {
		t.Fatal("an unknown field was accepted")
	}
	if !strings.Contains(err.Error(), "site") {
		t.Errorf("the refusal does not name the field: %v", err)
	}
	if len(rec.events) != 0 {
		t.Fatalf("a refused submission wrote %v", rec.events)
	}
}

// A LITERAL IN THE SLOT IS REFUSED, and nothing is written. Overwriting it
// would edit the company from a setup form and destroy the credential
// somebody put there deliberately.
func TestALiteralInTheConfigIsRefused(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	held := withStored(deskReqs, "webhook_token", "already-a-plain-token")
	_, err := writer(rec).Write(context.Background(), held, setup.Submission{
		Kind:   desk,
		Values: map[string]string{"webhook_token": "tok"},
	})
	var literal *setup.ErrLiteralInConfig
	if !errors.As(err, &literal) {
		t.Fatalf("err = %v, want a literal refusal", err)
	}
	if len(rec.events) != 0 {
		t.Fatalf("a refused submission wrote %v", rec.events)
	}
}

// THE SECRET SURVIVES A FAILED PATCH, and the caller is told which. A value
// sealed under a name nothing points at is inert; deleting it here would be a
// second write on the path where one has already failed.
func TestAFailedPatchLeavesTheSealedValueAndNamesIt(t *testing.T) {
	t.Parallel()
	rec := &recorder{failApp: errors.New("the plane refused")}
	result, err := writer(rec).Write(context.Background(), deskReqs, setup.Submission{
		Kind:   desk,
		Values: map[string]string{"webhook_token": "tok"},
	})
	if err == nil {
		t.Fatal("a failed patch was reported as success")
	}
	if len(result.Secrets) != 1 {
		t.Fatalf("the failure does not name the sealed secret: %v", result.Secrets)
	}
	if rec.secrets["DESK_WEBHOOK_TOKEN"] != "tok" {
		t.Error("the sealed value was rolled back")
	}
}

// seatReqs is one seat's two credentials, the per-seat half's
// requirement list.
var seatReqs = []setup.Requirement{
	{
		Field: "bot_token", Kind: setup.KindSecret, Required: true,
		ConfigPath: "integrations.desk.bot_token", Seat: "sre-lead",
		SecretName: "DESK_BOT_TOKEN_SRE_LEAD",
	},
	{
		Field: "app_token", Kind: setup.KindSecret, Required: true,
		ConfigPath: "integrations.desk.app_token", Seat: "sre-lead",
		SecretName: "DESK_APP_TOKEN_SRE_LEAD",
	},
}

// A SEAL THAT FAILS NAMES ITSELF AND WHAT WAS SEALED BEFORE IT, on both
// halves.
//
// The second of two credentials can fail on the very error a pointer read
// fails with, after the first is stored. The first must still be named (nothing
// points at it yet) and the failure must say it was a seal, or the operator is
// told the wrong thing failed.
//
// Mutations: return an empty Result from either seal loop, and that half's
// first name is lost; wrap the failure in a plain error, and SealError is not
// found.
func TestAFailedSealNamesItselfAndWhatWasSealedBeforeIt(t *testing.T) {
	t.Parallel()
	unanswered := errors.New("the secret store did not answer")
	for _, tc := range []struct {
		name string
		reqs []setup.Requirement
		in   setup.Submission
	}{
		{"company-wide", []setup.Requirement{deskReqs[0], {
			Field: "api_key", Kind: setup.KindSecret, Required: true,
			ConfigPath: "integrations.desk.provisioning.api_key",
			SecretName: "DESK_API_KEY",
		}}, setup.Submission{Kind: desk,
			Values: map[string]string{"webhook_token": "tok", "api_key": "key"}}},
		{"per seat", seatReqs, setup.Submission{Kind: desk,
			Seat:   "sre-lead",
			Values: map[string]string{"bot_token": "xoxb", "app_token": "xapp"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := &recorder{failSet: unanswered, failSetAfter: 1}
			result, err := writer(rec).Write(context.Background(), tc.reqs, tc.in)
			var seal *setup.SealError
			if !errors.As(err, &seal) || !errors.Is(err, unanswered) {
				t.Fatalf("err = %v, want a SealError wrapping the store's failure", err)
			}
			if len(rec.secrets) != 1 {
				t.Fatalf("sealed %v, want the first credential alone", rec.secrets)
			}
			for name := range rec.secrets {
				if !slices.Equal(result.Secrets, []string{name}) {
					t.Errorf("wrote_secrets = %v, want the %s sealed before the failure",
						result.Secrets, name)
				}
				if seal.Name == name || seal.Name == "" {
					t.Errorf("the failure names %q, want the credential after %s", seal.Name, name)
				}
			}
			if len(rec.events) != 1 {
				t.Errorf("events = %v, want the one seal and no write to the document", rec.events)
			}
		})
	}
}

// A ROTATION RELOADS THE REVISION IT WAS READ FROM, and a reload that fails
// still names what it sealed, on both halves.
//
// A rotation writes through the `${VAR}` the document it read holds, so its
// reload is held to that revision, as a patch is: a reload of whatever the
// pointer names by then could republish a document whose slot no longer reads
// the value. And a reload that raced, went unanswered or could not read the
// pointer has still overwritten the value in the store.
//
// Mutations: hand Reload anything but the submission's Expect, and the first
// assertion fails; return an empty Result from either reload branch, and its
// failure loses the name.
func TestARotationReloadsTheRevisionItReadAndNamesWhatItSealed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		reqs   []setup.Requirement
		in     setup.Submission
		sealed string
	}{
		{"company-wide", withStored(deskReqs, "webhook_token", "${DESK_WEBHOOK_TOKEN}"),
			setup.Submission{Kind: desk,
				Values: map[string]string{"webhook_token": "fresh"}},
			"DESK_WEBHOOK_TOKEN"},
		{"per seat", withStored(seatReqs[:1], "bot_token", "${DESK_BOT_TOKEN_SRE_LEAD}"),
			setup.Submission{Kind: desk, Seat: "sre-lead",
				Values: map[string]string{"bot_token": "xoxb-fresh"}},
			"DESK_BOT_TOKEN_SRE_LEAD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := tc.in
			in.Summary, in.Expect = "rotate", "rev-0"
			rec := &recorder{}
			result, err := writer(rec).Write(context.Background(), tc.reqs, in)
			if err != nil || !result.Reloaded {
				t.Fatalf("rotation = %+v, %v; want a reload", result, err)
			}
			if got := rec.events[len(rec.events)-1]; got != "reload:rotate expect=rev-0" {
				t.Errorf("the reload was %q, want it held to rev-0, the revision the "+
					"submission read", got)
			}

			failing := &recorder{failApp: errors.New("another write activated first")}
			result, err = writer(failing).Write(context.Background(), tc.reqs, in)
			if err == nil {
				t.Fatal("a failed reload was reported as success")
			}
			if !slices.Equal(result.Secrets, []string{tc.sealed}) {
				t.Errorf("wrote_secrets = %v, want %s: the value is in the store whatever "+
					"became of the reload", result.Secrets, tc.sealed)
			}
		})
	}
}

// A STALE BASE IS REFUSED BEFORE ANYTHING IS SEALED. Apply would catch it
// too, but only after the credential is already in the store under a name
// nothing points at, which somebody then has to find and remove.
func TestAStaleBaseIsRefusedBeforeAnythingIsSealed(t *testing.T) {
	t.Parallel()
	rec := &recorder{active: "rev-9"}
	_, err := writer(rec).Write(context.Background(), deskReqs, setup.Submission{
		Kind:   desk,
		Values: map[string]string{"webhook_token": "tok"},
		Expect: "rev-1",
	})
	var stale *setup.ErrStaleBase
	if !errors.As(err, &stale) {
		t.Fatalf("err = %v, want a stale-base refusal", err)
	}
	if stale.Current != "rev-9" || stale.Base != "rev-1" {
		t.Errorf("the refusal carries %q/%q", stale.Base, stale.Current)
	}
	if len(rec.events) != 0 {
		t.Fatalf("a refused submission wrote %v", rec.events)
	}
}

// A TOGGLE IS A BOOLEAN in the document. The strict reader refuses "true" for
// a bool field, so a toggle written as a string would be rejected on every
// submission.
func TestAToggleIsWrittenAsABoolean(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	reqs := []setup.Requirement{{
		Field: "enabled", Kind: setup.KindToggle, Required: true,
		ConfigPath: "integrations.desk.enabled",
	}}
	if _, err := writer(rec).Write(context.Background(), reqs, setup.Submission{
		Kind: desk, Values: map[string]string{"enabled": "true"},
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rec.events[0], `"enabled":true`) {
		t.Fatalf("the patch carries %s, want a JSON boolean", rec.events[0])
	}
}

// A PER-SEAT SUBMISSION WRITES THROUGH THE SEAT, and the path it sets is
// relative to it. A merge patch replaces an array wholesale, so patching the
// roster to change one seat would delete every other one.
func TestAPerSeatSubmissionWritesThroughTheSeat(t *testing.T) {
	t.Parallel()
	rec := &recorder{seat: []byte(`{"name":"SRE Lead","handle":"sre-lead"}`)}
	reqs := []setup.Requirement{{
		Field: "bot_token", Kind: setup.KindSecret, Required: true,
		ConfigPath: "integrations.desk.bot_token", Seat: "sre-lead",
		SecretName: "DESK_BOT_TOKEN_SRE_LEAD",
	}}
	result, err := writer(rec).Write(context.Background(), reqs, setup.Submission{
		Kind: desk, Seat: "sre-lead",
		Values: map[string]string{"bot_token": "xoxb-value"}, By: founder,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.events) != 2 {
		t.Fatalf("events = %v", rec.events)
	}
	// The secret first, then the seat, exactly as the company-wide path.
	if !strings.HasPrefix(rec.events[0], "secret:DESK_BOT_TOKEN_SRE_LEAD") {
		t.Fatalf("the first write was %q", rec.events[0])
	}
	if !strings.HasPrefix(rec.events[1], "seat:sre-lead") {
		t.Fatalf("the second write was %q", rec.events[1])
	}
	// THE POINTER, NEVER THE VALUE, and spliced into the seat that was
	// read rather than replacing it.
	if strings.Contains(rec.events[1], "xoxb-value") {
		t.Fatalf("the seat carries the credential: %s", rec.events[1])
	}
	if !strings.Contains(rec.events[1], `"bot_token":"${DESK_BOT_TOKEN_SRE_LEAD}"`) {
		t.Fatalf("the seat does not point at the secret: %s", rec.events[1])
	}
	if !strings.Contains(rec.events[1], `"handle":"sre-lead"`) {
		t.Fatalf("the write dropped what it did not send: %s", rec.events[1])
	}
	if len(result.Secrets) != 1 {
		t.Errorf("wrote_secrets = %v", result.Secrets)
	}
	// A SEAT IS PART OF THE COMPANY DOCUMENT, so its write is a revision
	// and an epoch like every other.
	if result.RevisionID != "rev-3" || result.Epoch != 9 {
		t.Errorf("result = %+v, want the revision and epoch the seat write made", result)
	}
}

// A path with a list position is refused rather than guessed at: a merge
// patch replaces an array wholesale, so a patch built that way would delete
// every other seat.
func TestAListPositionIsRefused(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	reqs := []setup.Requirement{{
		Field: "bot_token", Kind: setup.KindText,
		ConfigPath: "roles[2].integrations.desk.channel",
	}}
	_, err := writer(rec).Write(context.Background(), reqs, setup.Submission{
		Kind: desk, Values: map[string]string{"bot_token": "x"},
	})
	if err == nil || !strings.Contains(err.Error(), "list position") {
		t.Fatalf("err = %v, want a refusal naming the list position", err)
	}
	if len(rec.events) != 0 {
		t.Fatalf("a refused submission wrote %v", rec.events)
	}
}

// A SUBMITTED `${VAR}` NAMES A CREDENTIAL RATHER THAN BEING ONE.
//
// An operator who keeps a token in the sealed store and points the field at
// it is doing what this whole package exists to make possible. Sealing the
// reference as a value would store the literal text "${SHARED_TOKEN}" under
// the field's own name and point the config at THAT: a credential whose
// value is the spelling of another credential, refused by the vendor with
// nothing on any surface saying why.
func TestASubmittedReferenceIsStoredAsAPointer(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	result, err := writer(rec).Write(context.Background(), deskReqs, setup.Submission{
		Kind:    desk,
		Values:  map[string]string{"webhook_token": "${SHARED_TOKEN}", "route_to": "sre-lead"},
		Summary: "point desk at a stored secret", By: founder,
	})
	if err != nil {
		t.Fatal(err)
	}
	// NOTHING WAS SEALED. Naming an entry is not writing one.
	if len(result.Secrets) != 0 {
		t.Errorf("wrote_secrets = %v, want nothing sealed", result.Secrets)
	}
	if len(rec.secrets) != 0 {
		t.Errorf("the store was written: %v", rec.secrets)
	}
	if len(rec.events) != 1 || !strings.HasPrefix(rec.events[0], "patch:") {
		t.Fatalf("events = %v, want the config write alone", rec.events)
	}
	if !strings.Contains(rec.events[0], `"webhook_token":"${SHARED_TOKEN}"`) {
		t.Fatalf("the patch does not carry the operator's pointer: %s", rec.events[0])
	}
	// NOT THE FIELD'S OWN DERIVED NAME, which is what a pass that sealed
	// first and pointed afterwards would have written.
	if strings.Contains(rec.events[0], "DESK_WEBHOOK_TOKEN") {
		t.Errorf("the patch points at the derived name: %s", rec.events[0])
	}
}

// AND A COMPOSITE IS NOT A POINTER. `https://${HOST}/hook` names a variable
// and carries an address beside it, so writing it through as a reference
// would leave the field holding a fragment of a URL where a credential
// belongs. It is a value, and it is sealed like one.
func TestACompositeIsSealedRatherThanPointedAt(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	if _, err := writer(rec).Write(context.Background(), deskReqs, setup.Submission{
		Kind:    desk,
		Values:  map[string]string{"webhook_token": "https://${HOST}/hook"},
		Summary: "connect desk", By: founder,
	}); err != nil {
		t.Fatal(err)
	}
	if rec.secrets["DESK_WEBHOOK_TOKEN"] != "https://${HOST}/hook" {
		t.Errorf("the composite was not sealed: %v", rec.secrets)
	}
}

// A CREDENTIAL'S REFERENCE REACHES THE FORM; THE CREDENTIAL NEVER DOES.
//
// The form has to open showing which entry of the sealed store a field
// reads, or an operator cannot tell whether they are editing a pointer or
// about to replace it. A literal in the same position IS the credential, and
// a company that wrote one by hand must not have it read back to a screen.
func TestOnlyAReferenceLeavesOnTheWire(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ stored, want string }{
		"a reference": {stored: "${DESK_TOKEN}", want: "${DESK_TOKEN}"},
		"padded":      {stored: "  ${DESK_TOKEN}  ", want: "${DESK_TOKEN}"},
		"a literal":   {stored: "ATATT-real-credential", want: ""},
		"a composite": {stored: "https://${HOST}/x", want: ""},
		"nothing yet": {stored: "", want: ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body, err := json.Marshal(setup.Requirement{
				Field: "token", Kind: setup.KindSecret,
				ConfigPath: "integrations.desk.token", Stored: tc.stored,
			})
			if err != nil {
				t.Fatal(err)
			}
			var out struct {
				Value string `json:"value"`
			}
			if err := json.Unmarshal(body, &out); err != nil {
				t.Fatal(err)
			}
			if out.Value != tc.want {
				t.Errorf("value = %q, want %q", out.Value, tc.want)
			}
			if tc.want == "" && strings.Contains(string(body), tc.stored) && tc.stored != "" {
				t.Errorf("the payload carries the stored value: %s", body)
			}
		})
	}
}

// A CREDENTIAL'S RESOLVED VALUE HAS NO PATH ONTO THIS WIRE, and the one
// function that resolves anything for the form is where that has to hold.
//
// The links a form draws are built out of these values, so a field naming an
// entry of the store has to say what it currently reads. A credential is the
// exception, and it is not a narrow one: no link in this tree is built out of
// a secret, and the day one is, it must not be this that supplies it.
func TestOnlyANonCredentialSaysWhatItsReferenceReads(t *testing.T) {
	t.Parallel()
	resolve := func(name string) (string, bool) {
		return map[string]string{"ORG": "org-42", "KEY": "the-credential"}[name], true
	}
	reqs := []setup.Requirement{
		{Field: "org_id", Kind: setup.KindID, Stored: "${ORG}"},
		{Field: "api_key", Kind: setup.KindSecret, Stored: "${KEY}"},
		{Field: "url", Kind: setup.KindURL, Stored: "https://acme.example.com"},
		{Field: "cloud_id", Kind: setup.KindID, Stored: "${GONE}"},
	}
	setup.FillEffective(reqs, resolve)

	if reqs[0].Effective != "org-42" {
		t.Errorf("org_id effective = %q, want the resolved organization", reqs[0].Effective)
	}
	if reqs[1].Effective != "" {
		t.Errorf("a credential's resolved value reached the wire: %q", reqs[1].Effective)
	}
	// A LITERAL IS ALREADY THE VALUE, so there is nothing to say about it and
	// saying it anyway would put the same string on the wire twice.
	if reqs[2].Effective != "" {
		t.Errorf("a literal was given an effective value: %q", reqs[2].Effective)
	}
	// A reference naming nothing reads as nothing, which is what stops a
	// link being drawn to an address with a hole in it.
	if reqs[3].Effective != "" {
		t.Errorf("an unresolved reference = %q, want empty", reqs[3].Effective)
	}
	body, err := json.Marshal(reqs[1])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "the-credential") {
		t.Fatalf("the credential is on the wire: %s", body)
	}
}

// A SUBMITTED VALUE IS TRIMMED, and a space INSIDE a single token is refused.
//
// The two are different mistakes. A trailing space is a paste artifact with
// one obvious intent, and sending an operator back to a form to delete a
// character they cannot see is not a fix. A space in the middle is a value
// nothing answers to, so it is refused naming the field.
func TestASubmissionIsTrimmedAndRefusesASpaceInsideAToken(t *testing.T) {
	t.Parallel()
	reqs := []setup.Requirement{
		{Field: "url", Kind: setup.KindURL, ConfigPath: "integrations.desk.url"},
		{Field: "email", Kind: setup.KindEmail, ConfigPath: "integrations.desk.email"},
		{Field: "role", Kind: setup.KindText, ConfigPath: "integrations.desk.provisioning.role"},
	}

	rec := &recorder{}
	if _, err := writer(rec).Write(context.Background(), reqs, setup.Submission{
		Kind: "desk",
		Values: map[string]string{
			"url":   "  https://acme.example.com  ",
			"email": "\tops@acme.example.com\n",
			// FREE TEXT KEEPS ITS SPACES. A role is several words.
			"role": "  Read only role  ",
		},
		Summary: "connect the desk", By: founder,
	}); err != nil {
		t.Fatal(err)
	}
	patch := rec.events[0]
	for _, want := range []string{
		`"url":"https://acme.example.com"`,
		`"email":"ops@acme.example.com"`,
		`"role":"Read only role"`,
	} {
		if !strings.Contains(patch, want) {
			t.Errorf("the patch does not carry %s: %s", want, patch)
		}
	}

	_, err := writer(&recorder{}).Write(context.Background(), reqs, setup.Submission{
		Kind:    "desk",
		Values:  map[string]string{"email": "ops@acme example.com"},
		Summary: "connect the desk", By: founder,
	})
	if err == nil {
		t.Fatal("a space inside an email was accepted")
	}
	if !strings.Contains(err.Error(), "integrations.desk.email") {
		t.Errorf("the refusal does not name the field: %v", err)
	}
}

// THE REFUSAL SHOWS THE VALUE THAT HAS THE SPACE IN IT.
//
// It quoted the field NAME, which by construction has no space in it, so the
// message asserted something false about the one identifier it showed and
// withheld the only thing an operator can act on: which of the things they
// pasted is wrong. Every kind that reaches this branch is Kind.Tight — a URL,
// an id, an email — and KindSecret is deliberately not one, so the value
// echoed here is never a credential.
func TestAnInteriorSpaceIsRefusedNamingTheValue(t *testing.T) {
	t.Parallel()
	reqs := []setup.Requirement{{
		Field: "url", Kind: setup.KindURL, Required: true,
		ConfigPath: "integrations.desk.url",
	}}
	rec := &recorder{}
	_, err := writer(rec).Write(context.Background(), reqs, setup.Submission{
		Kind:    "desk",
		Values:  map[string]string{"url": "https://desk example.com"},
		Summary: "connect the desk", By: founder,
	})
	if err == nil {
		t.Fatal("a url with a space in the middle was accepted")
	}
	if !strings.Contains(err.Error(), "https://desk example.com") {
		t.Errorf("the refusal is %q; it does not show the value that has the "+
			"space in it, which is the only thing an operator can act on",
			err.Error())
	}
	if len(rec.events) != 0 {
		t.Errorf("a refused submission wrote %v", rec.events)
	}
}

// A GATED REQUIREMENT IS NEEDED EXACTLY WHEN ITS ANSWER IS GIVEN.
//
// Neither `Required` alone can say this. An organization's token is the pair it
// exists for, where the form asks which repositories to hear of: it is the one
// thing standing between "every one" and that being true, and a credential the
// other answer never uses. Required, it blocked a connect that needed nothing; optional, it
// let the API store a choice the engine cannot carry out.
func TestAGatedRequirementFollowsTheAnswerItIsGatedOn(t *testing.T) {
	t.Parallel()
	const on, off = "true", "false"
	token := setup.Requirement{
		Field:     "token",
		Required:  true,
		AskedWhen: &setup.Gate{Field: "coverage", In: []string{"auto", on}},
	}
	list := func(answer string) []setup.Requirement {
		return []setup.Requirement{{Field: "coverage", Stored: answer, Default: off}, token}
	}

	for _, answer := range []string{on, "auto"} {
		if !token.Needed(list(answer)) {
			t.Errorf("a field the stored answer %q demands is not needed, so the API "+
				"stores a choice it cannot carry out", answer)
		}
	}
	for _, answer := range []string{off, ""} {
		if token.Needed(list(answer)) {
			t.Errorf("a field the answer %q does not demand is needed, so a company taking the "+
				"recommendation cannot connect without a credential it never uses", answer)
		}
	}
	// WHAT THE FORM OFFERS IS THE ANSWER until somebody gives another.
	offered := []setup.Requirement{{Field: "coverage", Default: on}, token}
	if !token.Needed(offered) {
		t.Error("a field the offered answer demands is not needed while nobody has answered")
	}
	// AN ANSWER MAY ASK FOR SOMETHING THAT IS STILL OPTIONAL.
	token.Required = false
	if token.Needed(list(on)) {
		t.Error("an optional field became needed because an answer asked for it")
	}
	// AN UNGATED REQUIREMENT IS UNCHANGED, whatever else the list holds.
	plain := setup.Requirement{Field: "org", Required: true}
	if !plain.Needed(list(off)) {
		t.Error("an ungated requirement stopped answering to Required")
	}
}

// AND A GATE NAMING A FIELD THAT IS NOT THERE IS SHUT.
//
// The alternative reads a vendor's typo as "always required", which turns one
// package's mistake into every company's blocked connect — and the failure is
// silent, because a field demanded for no reason looks exactly like a field
// that is genuinely needed.
func TestAGateOnAMissingFieldIsShut(t *testing.T) {
	t.Parallel()
	r := setup.Requirement{
		Field:     "token",
		Required:  true,
		AskedWhen: &setup.Gate{Field: "typo", In: []string{"true"}},
	}
	if r.Needed([]setup.Requirement{{Field: "coverage", Stored: "true"}}) {
		t.Error("a gate on a field nobody declares reads as open, so a typo " +
			"blocks every connect")
	}
}

// An answer nobody is asked for any more is still stored, and must not go on
// asking for what it once needed.
func TestAGateBehindAShutGateIsShut(t *testing.T) {
	t.Parallel()
	region := setup.Requirement{Field: "region", Stored: "eu", Required: true,
		AskedWhen: &setup.Gate{Field: "plan", In: []string{"enterprise"}}}
	contract := setup.Requirement{Field: "contract", Required: true,
		AskedWhen: &setup.Gate{Field: "region", In: []string{"eu"}}}
	for plan, want := range map[string]bool{"enterprise": true, "team": false} {
		if got := contract.Needed([]setup.Requirement{{Field: "plan", Stored: plan}, region, contract}); got != want {
			t.Errorf("under plan %q the contract is needed = %v, want %v", plan, got, want)
		}
	}
}

// A MANAGED DOCUMENT REFUSES A SUBMISSION THAT WOULD CHANGE IT BEFORE ANY
// VALUE IS SEALED — company-wide and per seat — so a refused connect leaves
// no credential in the store under a name nothing points at.
func TestAManagedDocumentRefusesAChangeBeforeAnythingIsSealed(t *testing.T) {
	t.Parallel()
	seatReqs := []setup.Requirement{{
		Field: "bot_token", Kind: setup.KindSecret, Required: true,
		ConfigPath: "integrations.desk.bot_token", Seat: "sre-lead",
		SecretName: "DESK_BOT_TOKEN_SRE_LEAD",
	}}
	for name, tc := range map[string]struct {
		reqs []setup.Requirement
		in   setup.Submission
	}{
		"company-wide": {deskReqs, setup.Submission{
			Kind:   desk,
			Values: map[string]string{"webhook_token": "s3cr3t-value", "route_to": "sre-lead"},
		}},
		"per seat": {seatReqs, setup.Submission{
			Kind: desk, Seat: "sre-lead",
			Values: map[string]string{"bot_token": "xoxb-value"},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, by := range []iam.Actor{founder, deployToken} {
				rec := &recorder{writers: []string{deployToken.OperatorID}}
				in := tc.in
				in.By = by
				_, err := writer(rec).Write(context.Background(), tc.reqs, in)
				if by == founder {
					if !errors.Is(err, errManaged) {
						t.Fatalf("a non-writer's submission = %v, want the refusal", err)
					}
					if len(rec.events) != 0 {
						t.Errorf("a refused submission wrote %v", rec.events)
					}
					continue
				}
				if err != nil || len(rec.events) != 2 {
					t.Errorf("the writer's submission = %v, events %v", err, rec.events)
				}
			}
		})
	}
}

// AND A ROTATION IS NOT A CHANGE TO THE DOCUMENT: the pointer is already
// right, the value is sealed and the revision reloaded, whoever submits it —
// the break-glass a person keeps when another system manages the document.
func TestARotationOfAManagedDocumentIsNotAsked(t *testing.T) {
	t.Parallel()
	rec := &recorder{writers: []string{deployToken.OperatorID}}
	rotating := withStored(deskReqs, "webhook_token", "${DESK_WEBHOOK_TOKEN}")
	result, err := writer(rec).Write(context.Background(), rotating, setup.Submission{
		Kind:    desk,
		Values:  map[string]string{"webhook_token": "fresh"},
		Summary: "rotate desk", By: founder,
	})
	if err != nil || !result.Reloaded {
		t.Fatalf("a rotation by a non-writer = %+v, %v; want sealed and reloaded", result, err)
	}
	if len(rec.checked) != 0 {
		t.Errorf("a rotation asked about %v; it changes nothing in the document", rec.checked)
	}
}

// NOTHING IS SEALED, OR SET ASIDE, FOR A DOCUMENT THAT IS REFUSED. What is asked about is what
// is written then, on the revision that the submission read, and what has to be kept is kept
// after it and before the first value is sealed.
//
// Mutations: check after the seals; run Before ahead of the check, or after the seals; check
// another document, or on no revision.
func TestARefusedDocumentLeavesTheStoreAsItWas(t *testing.T) {
	t.Parallel()
	refusal, unkept := errors.New("the document is invalid"), errors.New("it could not be kept")
	for name, tc := range map[string]struct {
		reqs    []setup.Requirement
		in      setup.Submission
		written string
	}{
		"company-wide": {deskReqs, setup.Submission{Kind: desk,
			Values: map[string]string{"webhook_token": "tok", "route_to": "sre-lead"}}, "patch:"},
		"per seat": {seatReqs[:1], setup.Submission{Kind: desk, Seat: "sre-lead",
			Values: map[string]string{"bot_token": "xoxb"}}, "seat:"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			save := func(rec *recorder, kept error) (setup.Result, error) {
				in := tc.in
				in.By, in.Expect = founder, "rev-0"
				in.Before = func(context.Context) error {
					rec.events = append(rec.events, "kept")
					return kept
				}
				return writer(rec).Write(t.Context(), tc.reqs, in)
			}

			rec := &recorder{refuses: refusal}
			result, err := save(rec, nil)
			if !errors.Is(err, refusal) || len(rec.checked) != 1 {
				t.Fatalf("the save answered %v, having asked about %v", err, rec.checked)
			}
			if len(rec.events) != 0 || len(result.Secrets) != 0 {
				t.Errorf("a refused save wrote %v, and names %v", rec.events, result.Secrets)
			}

			rec = &recorder{}
			if _, err := save(rec, unkept); !errors.Is(err, unkept) || !slices.Equal(rec.events, []string{"kept"}) {
				t.Errorf("a save that could not keep what it replaces answered %v, and wrote %v", err, rec.events)
			}

			rec = &recorder{}
			if _, err := save(rec, nil); err != nil {
				t.Fatal(err)
			}
			if len(rec.events) != 3 || rec.events[0] != "kept" || !strings.HasPrefix(rec.events[1], "secret:") {
				t.Fatalf("a save wrote %v, want what it keeps, the secret and the document", rec.events)
			}
			body, expect, _ := strings.Cut(rec.checked[0], " expect=")
			if wrote := rec.events[2]; expect != "rev-0" || !strings.HasPrefix(wrote, tc.written+body+" ") {
				t.Errorf("it asked about %s, and wrote %s", rec.checked[0], wrote)
			}
		})
	}
}

// A SECRET THE DOCUMENT NAMES NOWHERE IS ONLY SEALED: no line of the document
// may hand it to another agent. So a new one beside answers that stand already
// is a rotation, which a managed document is not asked about, and a name in its
// place is refused, since nothing would read it.
//
// Mutation: have [setup.PointerFor] mint a pointer for one, and the seat carries
// it; drop the compare in writeSeat, and the rotation is a change.
func TestASecretTheDocumentNamesNowhereIsOnlySealed(t *testing.T) {
	t.Parallel()
	reqs := []setup.Requirement{
		{Field: "on", Kind: setup.KindToggle, ConfigPath: "integrations.desk.enabled"},
		{Field: "queue", Kind: setup.KindText, ConfigPath: "integrations.desk.settings.queue"},
		{Field: "tags", Kind: setup.KindText, ConfigPath: "integrations.desk.settings.tags", Shape: setup.ShapeLines},
		{Field: "note", Kind: setup.KindText, ConfigPath: "integrations.desk.settings.note"},
		{Field: "token", Kind: setup.KindSecret, ConfigPath: "integrations.desk.settings.token",
			SecretName: "MODULE_DESK__TOKEN__ADA", SealedOnly: true},
	}
	const sealed = "secret:MODULE_DESK__TOKEN__ADA by=" + founderRecorded + " source=setup"
	for name, tc := range map[string]struct {
		values map[string]string
		want   []string
	}{
		"beside what stands": {
			map[string]string{"on": "true", "queue": "billing", "tags": "a\nb", "token": "pat-1"},
			[]string{sealed, "reload: expect="},
		},
		"nothing new": {map[string]string{"queue": "billing"}, []string{"reload: expect="}},
		"a first answer": {
			map[string]string{"note": "Hello"},
			[]string{`seat:ada body={"handle":"ada","integrations":{"desk":{"enabled":true,` +
				`"settings":{"note":"Hello","queue":"billing","tags":["a","b"]}}}} summary= expect= by=` + founderRecorded},
		},
		"beside an answer": {
			map[string]string{"queue": "support", "token": "pat-1"},
			[]string{sealed, `seat:ada body={"handle":"ada","integrations":{"desk":{"enabled":true,` +
				`"settings":{"queue":"support","tags":["a","b"]}}}} summary= expect= by=` + founderRecorded},
		},
	} {
		rec := &recorder{seat: []byte(`{"handle":"ada","integrations":{"desk":{"enabled":true,` +
			`"settings":{"queue":"billing","tags":["a","b"]}}}}`)}
		if len(tc.want) == 0 || strings.HasPrefix(tc.want[len(tc.want)-1], "reload") {
			rec.writers = []string{deployToken.OperatorID}
		}
		result, err := writer(rec).Write(t.Context(), reqs, setup.Submission{Kind: "desk", Seat: "ada", Values: tc.values, By: founder})
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if !slices.Equal(rec.events, tc.want) || result.RevisionID == "" {
			t.Errorf("%s wrote\n%q\nwant\n%q", name, rec.events, tc.want)
		}
	}

	rec := &recorder{}
	_, err := writer(rec).Write(t.Context(), reqs, setup.Submission{Kind: "desk", Seat: "ada",
		Values: map[string]string{"token": "${SHARED_TOKEN}"}, By: founder})
	if refused, ok := errors.AsType[*setup.ValueError](err); !ok || refused.Field != "token" || len(rec.events) != 0 {
		t.Errorf("a name for it answered %v and wrote %q", err, rec.events)
	}
	if _, err := writer(rec).Write(t.Context(), reqs, setup.Submission{Kind: "desk", Seat: "ada", By: founder}); err == nil ||
		!strings.Contains(err.Error(), "carried no values") || len(rec.events) != 0 {
		t.Errorf("a form that says nothing answered %v and wrote %q", err, rec.events)
	}
}

// A CONSENT REQUIREMENT TAKES NO VALUE: it is a sign-in a person makes at the
// vendor, so a value submitted for one is refused rather than written into the
// document, and the refusal says to sign in.
//
// Mutation: drop the consent arm of ValueProblem, and the value is taken.
func TestAConsentRequirementTakesNoValue(t *testing.T) {
	t.Parallel()
	r := setup.Requirement{Field: "sign_in", Label: "The shop's sign-in", Kind: setup.KindConsent}
	for _, value := range []string{"anything", "${SHOP_REFRESH_TOKEN}"} {
		if refused := r.Refusal(value); refused == nil || !strings.Contains(refused.Problem, "Sign in") {
			t.Errorf("a consent requirement took %q (%v)", value, refused)
		}
	}
}

// A STEP AT THE VENDOR TAKES NO VALUE AND HOLDS UP NOTHING: a redirect URI is
// refused as a value like a sign-in, and a required sign-in or address is never
// outstanding, since the pass, not the form, reports whether it was taken.
//
// Mutation: drop the AtVendor check from Needed, and a required sign-in blocks the pass.
func TestAStepAtTheVendorTakesNoValueAndHoldsUpNothing(t *testing.T) {
	t.Parallel()
	redirect := setup.Requirement{Field: "redirect_uri", Label: "Authorized redirect URI", Kind: setup.KindRedirect,
		Required: true}
	if refused := redirect.Refusal("https://hooks.example.com/webhooks/mcp-oauth"); refused == nil ||
		!strings.Contains(refused.Problem, "register at the vendor") {
		t.Errorf("a redirect requirement took a value (%v)", refused)
	}
	reqs := []setup.Requirement{redirect,
		{Field: "sign_in", Label: "Sign in to the shop", Kind: setup.KindConsent, Required: true}}
	if out := setup.Outstanding(reqs); len(out) != 0 {
		t.Errorf("steps at the vendor are outstanding: %+v", out)
	}
	setup.FillRedirects(reqs, "https://hooks.example.com/webhooks/mcp-oauth", "api.public.external_url")
	if got := reqs[0].Redirect; got == nil || got.URL != "https://hooks.example.com/webhooks/mcp-oauth" ||
		got.Key != "api.public.external_url" {
		t.Errorf("the redirect = %+v", got)
	}
	if reqs[1].Redirect != nil {
		t.Errorf("a sign-in was given a redirect: %+v", reqs[1].Redirect)
	}
}

// THE STEP A PERSON IS ON IS THE FIRST NOT DONE: a step is done once the field
// it yields holds a value that resolves, or the integration it connects first
// is connected, and every step before a done one is done, since they run in
// order. Mutation: mark a step done by its own field alone, and the Cloud
// Shell step reads undone once the provider is saved.
func TestTheStepAPersonIsOnIsTheFirstNotDone(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	steps := func() []setup.Step {
		return []setup.Step{{}, {Yields: "provisioner"}, {}, {Yields: "provider"}}
	}
	for name, c := range map[string]struct {
		reqs []setup.Requirement
		want []bool
	}{
		"nothing saved": {[]setup.Requirement{{Field: "provisioner"}, {Field: "provider"}},
			[]bool{false, false, false, false}},
		"the provisioner saved": {[]setup.Requirement{{Field: "provisioner", Present: true},
			{Field: "provider"}}, []bool{true, true, false, false}},
		"a reference to nothing": {[]setup.Requirement{{Field: "provisioner", Present: true,
			Resolved: &no}, {Field: "provider"}}, []bool{false, false, false, false}},
		"the provider saved": {[]setup.Requirement{{Field: "provisioner", Present: true,
			Resolved: &yes}, {Field: "provider", Present: true}}, []bool{true, true, true, true}},
	} {
		got := steps()
		setup.MarkDone(got, c.reqs)
		for i, step := range got {
			if step.Done != c.want[i] {
				t.Errorf("%s: step %d done = %v, want %v", name, i+1, step.Done, c.want[i])
			}
		}
	}
	needs := []setup.Step{{Needs: "suite", Connected: &yes}, {Yields: "id"}}
	setup.MarkDone(needs, nil)
	if !needs[0].Done || needs[1].Done {
		t.Errorf("a step connecting what is connected = %+v", needs)
	}
}
