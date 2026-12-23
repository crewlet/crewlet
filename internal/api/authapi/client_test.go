package authapi_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/webpush/webpushtest"
)

// THE RESET SCREEN READS WHAT THE RESET VIEW SENDS.
//
// `ResetView` (`contract/identity.ts`) types `GET /auth/reset/{id}`; ONE screen
// serves both links (an administrator's reset, a created person's first
// password), told apart by `first` alone, so a key renamed here would draw
// every first link as a reset warning with nothing failing. HELD BOTH WAYS:
// every declared member is sent by some answer, every REQUIRED one by every
// answer, and every key sent is declared.
//
// Mutation: rename `first` on [resetView] and the first two directions fail;
// add a field the screen does not declare and the third does.
func TestTheResetScreenReadsWhatTheResetViewSends(t *testing.T) {
	t.Parallel()
	var answers []map[string]any
	for _, person := range []func(*estate){created, passwordOnly} {
		r, h := passwordRig(t)
		person(r.estate)
		id, secret := withResetLink(t, r.estate, nil)
		rec := viewReset(t, h, id, secret)
		if rec.Code != http.StatusOK {
			t.Fatalf("the view answered %d: %s", rec.Code, rec.Body)
		}
		var answer map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		answers = append(answers, answer)
	}
	heldBothWays(t, "ResetView", 4, answers...)
}

// THE NOTIFICATIONS CARD READS WHAT A PERSON'S DEVICES ANSWER, AND STATES WHAT
// THEY READ (`contract/push.ts`). A key renamed on one side alone turns nothing
// on, in a person's browser, with every test green.
//
// Mutation: rename `reached` or `server_key` on either side.
func TestTheDashboardReadsWhatItsDevicesAnswer(t *testing.T) {
	t.Parallel()
	r := newDeviceRig(t, session.RowValid)
	pressed := r.statement(t, webpushtest.NewBrowser(t, "https://push.example.net/one"), true)
	restated := r.statement(t, webpushtest.NewBrowser(t, "https://push.example.net/two"), false)
	heldBothWays(t, "PushStatement", 6, pressed, restated)

	_, on := r.ask(t, http.MethodPost, "/auth/push", pressed, fresh, "")
	_, off := r.ask(t, http.MethodPost, "/auth/push", restated, lapsed, "")
	if on["on"] != true || off["on"] != false {
		t.Fatalf("the statements answered %v and %v, want one on and one off", on, off)
	}
	heldBothWays(t, "PushStated", 4, on, off)

	_, held := r.ask(t, http.MethodGet, "/auth/push", nil, lapsed, "")
	heldBothWays(t, "PushDevices", 3, held)
	devices, _ := held["devices"].([]any)
	if len(devices) != 1 {
		t.Fatalf("the devices answered %v, want the one that is on", held)
	}
	device, _ := devices[0].(map[string]any)
	heldBothWays(t, "PushDevice", 6, device)
}

// heldBothWays holds what one question or statement carries, over every shape it
// has here, to the type the dashboard declares for it: every declared member is
// carried by one, every REQUIRED one by each, and every key carried is declared.
// least is how many members there are at the least, so a gate that read nothing
// passes for no agreement.
func heldBothWays(t *testing.T, declaration string, least int, carried ...map[string]any) {
	t.Helper()
	members, err := clientsource.Interface(clientsource.Tree(t), declaration)
	if err != nil {
		t.Fatalf("%v — this gate cannot run without the dashboard's "+
			"declaration, and skipping would certify nothing", err)
	}
	declared := map[string]bool{} // member → required
	for _, m := range members {
		declared[m.Name] = !m.Optional
	}
	if len(declared) < least {
		t.Fatalf("%s declares %v, so this gate compares less than there is", declaration, members)
	}
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		by := 0
		for _, body := range carried {
			if _, ok := body[name]; ok {
				by++
			}
		}
		switch {
		case by == 0:
			t.Errorf("%s declares %q and nothing the engine speaks carries it — "+
				"the screen reads it as undefined", declaration, name)
		case declared[name] && by != len(carried):
			t.Errorf("%s declares %q REQUIRED and %d of %d carry it", declaration, name, by, len(carried))
		}
	}
	for _, body := range carried {
		for _, key := range slices.Sorted(maps.Keys(body)) {
			if _, ok := declared[key]; !ok {
				t.Errorf("the engine speaks %q and %s does not declare it", key, declaration)
			}
		}
	}
}

// THE DASHBOARD SENDS A LINK'S SECRET IN THE HEADER ITS VIEW READS.
//
// The invitation and reset screens open a link with its secret beside the id,
// in a header, because the view is a GET and the secret must never ride a URL.
// The engine and the dashboard each spell the two headers, and nothing held the
// spellings equal: one renamed on either side alone and the screen presents no
// secret, so every link it opens is the one `410` an id nobody issued answers —
// at runtime, in a person's browser, with every test green. The dashboard
// declares both in `contract/identity.ts`.
//
// Mutation: respell either declaration there and its row fails.
func TestTheDashboardSendsALinksSecretInTheHeaderItsViewReads(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"INVITE_SECRET_HEADER": authapi.InviteSecretHeader,
		"RESET_SECRET_HEADER":  authapi.ResetSecretHeader,
	} {
		got, err := clientsource.Scalar(clientsource.Tree(t), name)
		if err != nil {
			t.Fatalf("%v — this gate cannot run without the dashboard's declaration, "+
				"and skipping would certify nothing", err)
		}
		if got != want {
			t.Errorf("the dashboard sends %s as %q and the view reads %q", name, got, want)
		}
	}
}
