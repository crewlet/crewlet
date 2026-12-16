package kubemsg

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// THE WORDS ARE THE SERVER'S, byte for byte: a suite asserting on them reads
// what a real cluster's scheduler, quota admission and storage layer say.
func TestTheRefusalsAreWordedAsKubernetesWordsThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, got, want string }{
		{"a filter refusal with preemption's", FitError(3, "", map[string]int{
			"node(s) didn't match PersistentVolume's node affinity": 2, "Insufficient cpu": 1},
			"preemption: "+FitError(3, "", map[string]int{"No preemption victims found for incoming pod": 1,
				"Preemption is not helpful for scheduling": 2}, "")),
			"0/3 nodes are available: 1 Insufficient cpu, 2 node(s) didn't match PersistentVolume's node " +
				"affinity. preemption: 0/3 nodes are available: 1 No preemption victims found for incoming " +
				"pod, 2 Preemption is not helpful for scheduling."},
		{"a PreFilter refusal", FitError(2, `persistentvolumeclaim "home-a" not found`, nil, ""),
			`0/2 nodes are available: persistentvolumeclaim "home-a" not found.`},
		{"a quota's resource list", ResourceList(corev1.ResourceList{
			"requests.storage": resource.MustParse("10Gi"), "persistentvolumeclaims": resource.MustParse("3")}),
			"persistentvolumeclaims=3,requests.storage=10Gi"},
		{"a stale version", VersionMismatch("/registry/persistentvolumeclaims/ns/home-a", "7", "9").Error(),
			"StorageError: invalid object, Code: 4, Key: /registry/persistentvolumeclaims/ns/home-a, " +
				"ResourceVersion: 0, AdditionalErrorMsg: Precondition failed: ResourceVersion in precondition: 7, " +
				"ResourceVersion in object meta: 9"},
		{"another UID", UIDMismatch("/registry/pods/ns/box-a", "u1", "u2").Error(),
			"StorageError: invalid object, Code: 4, Key: /registry/pods/ns/box-a, ResourceVersion: 0, " +
				"AdditionalErrorMsg: Precondition failed: UID in precondition: u1, UID in object meta: u2"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, tc.got, tc.want)
		}
	}
}
