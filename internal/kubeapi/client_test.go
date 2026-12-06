package kubeapi_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/kubeapi"
	"github.com/crewlet/crewlet/internal/kubeapi/kubeapitest"
)

// THE TOKEN IS READ AGAIN FOR EVERY CALL, so a token the kubelet replaced is
// sent at once, and a redirect is never followed with it.
//
// Mutation: read the token once in New, or follow redirects, and this fails.
func TestTheTokenIsReadForEveryCallAndNeverFollowsARedirect(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/elsewhere") {
			http.Redirect(w, r, "https://attacker.example/steal", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"metadata":{"name":"cm"},"data":{}}`))
	}))
	t.Cleanup(srv.Close)
	file := filepath.Join(t.TempDir(), "token")
	write := func(token string) {
		if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("first")
	c, err := kubeapi.New(kubeapi.Options{Server: srv.URL, TokenFile: file, Transport: srv.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetConfigMap(t.Context(), "ns", "cm"); err != nil {
		t.Fatal(err)
	}
	write("second\n")
	if _, err := c.GetConfigMap(t.Context(), "ns", "cm"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetConfigMap(t.Context(), "ns", "elsewhere"); err == nil {
		t.Error("a redirect was answered as the ConfigMap")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 || seen[0] != "Bearer first" || seen[1] != "Bearer second" {
		t.Errorf("the API server saw %q, want each call to carry the token as it then stood", seen)
	}
}

// A QUOTA'S REFUSAL IS TOLD FROM ANY OTHER, and a delete of a pod already gone
// is no error.
//
// Mutation: read every 403 as a quota, or fail a delete of a missing pod, and
// this fails.
func TestAQuotasRefusalIsToldFromAnyOther(t *testing.T) {
	t.Parallel()
	api := kubeapitest.New(t)
	api.Quota = 0
	c := api.Client(t)
	_, err := c.CreatePod(t.Context(), "ns", &kubeapi.Pod{Metadata: kubeapi.ObjectMeta{Name: "box-1"},
		Spec: kubeapi.PodSpec{Containers: []kubeapi.Container{{Name: "box", Image: "i"}}}})
	if !kubeapi.QuotaExceeded(err) {
		t.Errorf("a create past the quota = %v, want it read as the quota's", err)
	}
	forbidden := &kubeapi.Status{Code: http.StatusForbidden, Reason: kubeapi.ReasonForbidden,
		Message: `pods is forbidden: User "x" cannot create resource "pods"`}
	if kubeapi.QuotaExceeded(forbidden) {
		t.Error("a refusal of the engine's right was read as a quota")
	}
	if err := c.DeletePod(t.Context(), "ns", "box-gone", ""); err != nil {
		t.Errorf("a delete of a pod already gone = %v, want none", err)
	}
	if _, err := c.GetPod(t.Context(), "ns", "box-gone"); !kubeapi.IsNotFound(err) {
		t.Errorf("a read of a missing pod = %v, want not found", err)
	}
	var status *kubeapi.Status
	if !errors.As(err, &status) || status.Code != http.StatusForbidden {
		t.Errorf("the quota's refusal = %v, want the API server's status", err)
	}
}

// A DRY-RUN CREATE STORES NOTHING and is refused past the quota as the create
// would be, so a caller asks for room without making a pod.
//
// Mutation: send the dry run without dryRun=All, and this fails.
func TestADryRunCreateStoresNothingAndMeetsTheQuota(t *testing.T) {
	t.Parallel()
	api := kubeapitest.New(t)
	c := api.Client(t)
	pod := func() *kubeapi.Pod {
		return &kubeapi.Pod{Metadata: kubeapi.ObjectMeta{Name: "box-1"},
			Spec: kubeapi.PodSpec{Containers: []kubeapi.Container{{Name: "box", Image: "i"}}}}
	}
	if err := c.DryRunPod(t.Context(), "ns", pod()); err != nil {
		t.Fatalf("a dry run with room = %v, want none", err)
	}
	if _, err := c.GetPod(t.Context(), "ns", "box-1"); !kubeapi.IsNotFound(err) {
		t.Errorf("the dry run's pod read back = %v, want none stored", err)
	}
	api.SetQuota(0)
	if err := c.DryRunPod(t.Context(), "ns", pod()); !kubeapi.QuotaExceeded(err) {
		t.Errorf("a dry run past the quota = %v, want the quota's refusal", err)
	}
	if api.DryRunsRefused() != 1 || api.Refused() != 0 {
		t.Errorf("refused %d dry runs and %d creates, want the one dry run alone", api.DryRunsRefused(), api.Refused())
	}
}
