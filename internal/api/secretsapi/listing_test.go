package secretsapi_test

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/secrets"
)

// A LISTING READS THE BUCKET ONCE: GET /secrets answers the operator's names
// and the engine's count from one pass, since each pass carries every sealed
// value across the node's link, and crewlet-operator's sync lists on every
// reconcile.
//
// Mutation: answer the listing from fleetsecrets' List and EngineKeys, and it
// passes twice.
func TestAListingReadsTheBucketOnce(t *testing.T) {
	t.Parallel()
	h, fleet := countedSurface(t)
	call(t, h, http.MethodPut, "/secrets/A", "first")
	if _, err := fleetsecrets.New(fleet.Fleet, cipherFor(t, "k1")).Estate().Create(t.Context(),
		"iam/blind-index-key", "key", secrets.Author{Name: "node-a", Kind: "system"}, secrets.SourceIAM,
		clock); err != nil {
		t.Fatal(err)
	}
	fleet.passes.Store(0)
	code, body := call(t, h, http.MethodGet, "/secrets", "")
	if code != http.StatusOK || !strings.Contains(body, `"A"`) || !strings.Contains(body, `"total":1`) {
		t.Fatalf("GET /secrets = %d %s, want A named and one engine key counted", code, body)
	}
	if n := fleet.passes.Load(); n != 1 {
		t.Errorf("GET /secrets passed over the bucket %d times, want once", n)
	}
}

// A KEY MADE FOR A SETUP NOBODY FINISHED SAYS SO, on its own answer as in the
// listing: no path reads it, and whoever clears out what nothing reads would take
// it for one nobody needs. A node that can't read the settings, or a module, says
// neither yes nor no of the rest, and lists the rows all the same.
//
// Mutation: answer null where something can't be read, or fail the listing.
func TestAKeyOfAnUnfinishedSetupSaysWhichSetup(t *testing.T) {
	t.Parallel()
	const key, other = "MODULE_CLOUD__AUTHORITY", "OTHER"
	c := &company{setups: map[string]connection.Setup{key: {Connection: "cloud", Title: "Acme Cloud", Name: "Acme Cloud"}}}
	h := over(t, c)
	for _, name := range []string{key, other} {
		call(t, h, http.MethodPut, "/secrets/"+name, "v")
	}
	rows := func() map[string]map[string]any {
		t.Helper()
		out := map[string]map[string]any{}
		code, body := call(t, h, http.MethodGet, "/secrets", "")
		listed, _ := decoded(t, body)["secrets"].([]any)
		for _, row := range listed {
			row := row.(map[string]any)
			out[row["name"].(string)] = row
		}
		for _, name := range []string{key, other} {
			one, answer := call(t, h, http.MethodGet, "/secrets/"+name, "")
			if row := decoded(t, answer); code != http.StatusOK || one != http.StatusOK || !reflect.DeepEqual(row, out[name]) {
				t.Errorf("%s alone answers %d %v, and in the listing (%d) %v", name, one, row, code, out[name])
			}
		}
		return out
	}
	got := rows()
	if want := map[string]any{"connection": "cloud", "title": "Acme Cloud", "name": "Acme Cloud"}; !reflect.DeepEqual(got[key]["made_for"], want) {
		t.Errorf("the key is made for %v, want %v", got[key]["made_for"], want)
	}
	if made, said := got[other]["made_for"]; !said || made != nil {
		t.Errorf("a value of no setup is made for %v (said: %v), want null", made, said)
	}
	c.unread = errors.New("one module can't be read")
	got = rows()
	if made := got[key]["made_for"]; made == nil {
		t.Error("beside a module that can't be read, the key of another is made for nothing")
	}
	if made, said := got[other]["made_for"]; said {
		t.Errorf("a node that can't read a module says %s is made for %v", other, made)
	}
}
