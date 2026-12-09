package kubeapi_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/kubeapi"
	"github.com/crewlet/crewlet/internal/kubeapi/kubeapitest"
)

// A TIMED READ ANSWERS THE API SERVER'S CLOCK, to the second its Date header
// carries, and refuses an answer that carries none rather than reading this
// node's clock in its place.
//
// Mutation: answer time.Now() where the header is missing, and this fails.
func TestATimedReadAnswersTheServersClockAndRefusesNone(t *testing.T) {
	t.Parallel()
	srv := kubeapitest.New(t)
	at := time.Date(2026, 12, 6, 9, 30, 15, 0, time.UTC)
	srv.SetNow(at)
	c := srv.Client(t)
	ctx := t.Context()
	if _, err := c.CreatePod(ctx, "boxes", &kubeapi.Pod{Metadata: kubeapi.ObjectMeta{Name: "b-1",
		Labels: map[string]string{"app": "box"}}}); err != nil {
		t.Fatal(err)
	}
	if _, got, err := c.GetPodAt(ctx, "boxes", "b-1"); err != nil || !got.Equal(at) {
		t.Fatalf("GetPodAt answered %v, %v; want %v", got, err, at)
	}
	srv.Advance(90 * time.Second)
	pods, got, err := c.ListPodsAt(ctx, "boxes", "app=box")
	if err != nil || len(pods) != 1 || !got.Equal(at.Add(90*time.Second)) {
		t.Fatalf("ListPodsAt answered %d pods at %v, %v", len(pods), got, err)
	}
	srv.OmitDate()
	if _, _, err := c.GetPodAt(ctx, "boxes", "b-1"); err == nil {
		t.Error("GetPodAt answered an answer with no Date")
	}
	if _, _, err := c.ListPodsAt(ctx, "boxes", "app=box"); err == nil {
		t.Error("ListPodsAt answered an answer with no Date")
	}
	if _, err := c.GetPod(ctx, "boxes", "b-1"); err != nil {
		t.Errorf("GetPod, which asks no time, refused an answer with no Date: %v", err)
	}
}

// THE RESOURCE METRICS API IS READ PER NAMESPACE, and a cluster that serves
// none, or an account that may not read it, is answered as its status says.
func TestPodMetricsAreListedAndARefusalIsItsStatus(t *testing.T) {
	t.Parallel()
	srv := kubeapitest.New(t)
	at := time.Date(2026, 12, 6, 9, 30, 15, 0, time.UTC)
	srv.SetNow(at)
	srv.SetMetrics("b-1", "250m", "300Mi", 15*time.Second)
	c := srv.Client(t)
	got, err := c.ListPodMetrics(t.Context(), "boxes")
	if err != nil || len(got) != 1 {
		t.Fatalf("ListPodMetrics answered %+v, %v", got, err)
	}
	m := got[0]
	if m.Metadata.Name != "b-1" || !m.Timestamp.Equal(at) || m.Window != "15s" ||
		m.Containers[0].Usage["cpu"] != "250m" || m.Containers[0].Usage["memory"] != "300Mi" {
		t.Errorf("ListPodMetrics answered %+v", m)
	}
	srv.RefuseMetrics(http.StatusNotFound)
	if _, err := c.ListPodMetrics(t.Context(), "boxes"); !kubeapi.IsNotFound(err) {
		t.Errorf("a cluster serving no metrics answered %v; want not found", err)
	}
	srv.RefuseMetrics(http.StatusForbidden)
	if _, err := c.ListPodMetrics(t.Context(), "boxes"); !kubeapi.IsReason(err, kubeapi.ReasonForbidden) {
		t.Errorf("an account not allowed the metrics answered %v; want forbidden", err)
	}
}

// A QUANTITY IS READ EXACTLY AND ROUNDED DOWN once scaled, in every suffix
// the resource metrics API answers, and nothing negative or past an int64 is
// read as a figure.
func TestAQuantityIsReadExactlyAndRoundedDown(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		q     string
		scale int64
		want  int64
	}{
		{"250m", 1000, 250}, {"1", 1000, 1000}, {"1.5", 1000, 1500}, {"1200000n", 1000, 1},
		{"1999999n", 1000, 1}, {"0", 1000, 0}, {"2e3", 1, 2000}, {"1E3", 1, 1000}, {"5e-1", 1000, 500},
		{"300Mi", 1, 300 << 20}, {"12345Ki", 1, 12345 << 10}, {"1Gi", 1, 1 << 30}, {"2k", 1, 2000},
		{"3M", 1, 3_000_000}, {"750u", 1000, 0}, {"+4", 1, 4},
	} {
		got, err := kubeapi.ParseQuantity(c.q, c.scale)
		if err != nil || got != c.want {
			t.Errorf("ParseQuantity(%q, %d) = %d, %v; want %d", c.q, c.scale, got, err, c.want)
		}
	}
	for _, q := range []string{"", "-1", "m", "1x", "1Mii", "10Ei", "1e19", "abc"} {
		if got, err := kubeapi.ParseQuantity(q, 1000); err == nil {
			t.Errorf("ParseQuantity(%q) = %d; want a refusal", q, got)
		}
	}
}
