package kubetest

import (
	"io"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// A POD'S REAPER ENDS CLEAN WITH ITS POD: the suite closing the spawn socket
// is the pod's end, which Go reads off a seqpacket socket as EOF, and the
// reaper exits 0 on it, its processes killed, rather than failing.
//
// Mutation: read the EOF as a failed read, and this goes red.
func TestAPodsReaperEndsCleanWithItsPod(t *testing.T) {
	t.Parallel()
	c := New(t)
	c.Add(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "box-a", Namespace: "ns"}})
	c.Ready("box-a")
	code, err := c.api.Exec(t.Context(), "ns", "box-a", []string{"/bin/sh", "-c", "exit 0"},
		strings.NewReader("1\n\n"), io.Discard, io.Discard)
	if err != nil || code != 0 {
		t.Fatalf("exec = %d, %v; want the pod's reaper to run it", code, err)
	}
	if err := c.api.Core.CoreV1().Pods("ns").Delete(t.Context(), "box-a", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete the pod: %v", err)
	}
	c.mu.Lock()
	errs := c.reaperErrs
	c.mu.Unlock()
	if len(errs) != 0 {
		t.Errorf("the pod's end left its reaper failing: %v", errs)
	}
}
