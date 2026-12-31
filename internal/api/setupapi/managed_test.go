package setupapi_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// tierA is the principal the guard composes for the Tier A token id: its own
// credential, under its whole login, holding every grant and fresh for a
// step-up as every Tier A bearer is.
func tierA(id string) iam.Principal {
	return iam.Principal{
		ID: uuid.NewSHA1(auth.TokenNamespace, []byte(id)), Login: iam.TokenLogin(id),
		Kind: iam.KindMachine, Stage: iam.StageActive, Grants: iam.AllGrants,
		ReauthAt: fleettime.New(nil, nil).LapseIn(time.Hour),
	}
}

// managedSetup is a node whose Tier A names the token `operator` as the
// company document's only writer, with the fixture company imported by that
// writer.
func managedSetup(t *testing.T) *surface {
	t.Helper()
	s := newManagedSurface(t, "operator")
	res := s.doAs(t, tierA("operator"), http.MethodPut, "/config", deskDoc,
		map[string]string{"X-Summary": "first import"})
	if res.Code != http.StatusCreated {
		t.Fatalf("import = %d: %s", res.Code, res.Body)
	}
	return s
}

// refusedAsManaged asserts the shared refusal: 403, the code, the writer.
func refusedAsManaged(t *testing.T, res interface {
	Result() *http.Response
}, body string) {
	t.Helper()
	if code := res.Result().StatusCode; code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403: %s", code, body)
	}
	if !strings.Contains(body, `"error":"config_managed"`) || !strings.Contains(body, `"managed_by":["operator"]`) {
		t.Errorf("the refusal does not say the document is managed by operator: %s", body)
	}
}

// A CONNECT THAT WOULD CHANGE A MANAGED DOCUMENT IS REFUSED BEFORE ANY VALUE
// IS SEALED, and the listed writer's own connect goes through.
func TestAManagedDocumentRefusesAConnectBeforeSealing(t *testing.T) {
	t.Parallel()
	s := managedSetup(t)

	res := s.doAs(t, tierA("alice"), http.MethodPost, "/setup/integrations/desk/inputs", deskConnect, nil)
	refusedAsManaged(t, res, res.Body.String())
	if _, sealed := s.vault.get("MODULE_DESK__KEY"); sealed {
		t.Error("a refused connect sealed a credential nothing points at")
	}

	res = s.doAs(t, tierA("operator"), http.MethodPost, "/setup/integrations/desk/inputs", deskConnect, nil)
	if res.Code != http.StatusCreated {
		t.Fatalf("the writer's connect = %d: %s", res.Code, res.Body)
	}
}

// AND A ROTATION IS OPEN TO EVERY CREDENTIAL the authority table admits: the
// pointer is already in the document, so the submission seals the new value
// and reloads the revision unchanged — the break-glass a person keeps when a
// key leaks and the system that manages the document cannot know.
func TestARotationOnAManagedDocumentIsOpen(t *testing.T) {
	t.Parallel()
	s := managedSetup(t)
	if res := s.doAs(t, tierA("operator"), http.MethodPost, "/setup/integrations/desk/inputs",
		deskConnect, nil); res.Code != http.StatusCreated {
		t.Fatalf("the writer's connect = %d: %s", res.Code, res.Body)
	}
	res := s.doAs(t, tierA("alice"), http.MethodPost, "/setup/integrations/desk/inputs",
		deskRotate, nil)
	if res.Code/100 != 2 {
		t.Fatalf("alice's rotation = %d: %s", res.Code, res.Body)
	}
	if !strings.Contains(res.Body.String(), `"reloaded":true`) {
		t.Errorf("the rotation did not reload the unchanged document: %s", res.Body)
	}
	if got, _ := s.vault.get("MODULE_DESK__KEY"); got != "sk-2" {
		t.Errorf("the rotated value was not sealed: %q", got)
	}
}

// A DISCONNECT REMOVES A BLOCK, so it is refused before the teardown is
// queued — forced or not — and the writer's goes through.
func TestAManagedDocumentRefusesADisconnect(t *testing.T) {
	t.Parallel()
	s := managedSetup(t)
	if res := s.doAs(t, tierA("operator"), http.MethodPost, "/setup/integrations/desk/inputs",
		deskConnect, nil); res.Code != http.StatusCreated {
		t.Fatalf("the writer's connect = %d: %s", res.Code, res.Body)
	}
	before, _, err := s.status.LoadIntegration(t.Context(), "desk")
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{``, `{"force": true}`} {
		res := s.doAs(t, tierA("alice"), http.MethodDelete, "/setup/integrations/desk", body, nil)
		refusedAsManaged(t, res, res.Body.String())
	}
	if row, _, err := s.status.LoadIntegration(t.Context(), "desk"); err != nil || !reflect.DeepEqual(row, before) {
		t.Errorf("a refused disconnect changed the status row to %+v, %v; it was %+v", row, err, before)
	}
	res := s.doAs(t, tierA("operator"), http.MethodDelete, "/setup/integrations/desk", `{"force": true}`, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("the writer's forced disconnect = %d: %s", res.Code, res.Body)
	}
}
