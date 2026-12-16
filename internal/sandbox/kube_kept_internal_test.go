package sandbox

import (
	"slices"
	"testing"
)

// A TAKE ENDS AT ONCE ONLY WHERE NO NODE CAN EVER REACH THE VOLUME: every node
// the scheduler counts names the volume's node affinity, or the claim is gone
// or going (its words at Kubernetes v1.37.3). A node short of capacity, or any
// other reason beside them, is one the pod may yet land on.
//
// Mutation: read any affinity reason as unreachable, or miss the PreFilter
// refusals, and this goes red.
func TestOnlyANodeSetThatCanNeverReachTheVolumeEndsATakeAtOnce(t *testing.T) {
	t.Parallel()
	for said, want := range map[string]bool{
		"0/2 nodes are available: 2 node(s) didn't match PersistentVolume's node affinity. preemption: 0/2 " +
			"nodes are available: 2 Preemption is not helpful for scheduling.": true,
		"0/3 nodes are available: 1 Insufficient cpu, 2 node(s) didn't match PersistentVolume's node affinity. " +
			"preemption: 0/3 nodes are available: 1 No preemption victims found for incoming pod, 2 Preemption " +
			"is not helpful for scheduling.": false,
		"0/1 nodes are available: persistentvolumeclaim \"home-box-1\" not found. preemption: 0/1 nodes are " +
			"available: 1 Preemption is not helpful for scheduling.": true,
		"0/1 nodes are available: persistentvolumeclaim \"home-box-1\" is being deleted. preemption: 0/1 nodes " +
			"are available: 1 Preemption is not helpful for scheduling.": true,
		"0/2 nodes are available: 2 node(s) had untolerated taint {boxes: }. preemption: 0/2 nodes are " +
			"available: 2 Preemption is not helpful for scheduling.": false,
		"":                                     false,
		"waiting for volume binding to finish": false,
	} {
		if got := kubeVolumeUnreachable(said); got != want {
			t.Errorf("kubeVolumeUnreachable(%q) = %v, want %v", said, got, want)
		}
	}
}

// A NEW HOME IS GIVEN UP ONLY FOR A REFUSAL OF ITS CLAIM ITSELF: the
// PreFilter's unbound immediate claim (a class gone), or every node finding no
// volume to bind (its words at v1.36.8 and v1.37.3). A node short of a
// resource is one the pod may yet land on.
//
// Mutation: miss either reason, or read one node's as every node's, and this
// goes red.
func TestOnlyARefusalOfTheClaimItselfGivesUpANewHome(t *testing.T) {
	t.Parallel()
	for said, want := range map[string]bool{
		"0/2 nodes are available: pod has unbound immediate PersistentVolumeClaims. preemption: 0/2 nodes " +
			"are available: 2 Preemption is not helpful for scheduling.": true,
		"0/2 nodes are available: 2 node(s) didn't find available persistent volumes to bind. preemption: 0/2 " +
			"nodes are available: 2 Preemption is not helpful for scheduling.": true,
		"0/3 nodes are available: 1 Insufficient memory, 2 node(s) didn't find available persistent volumes " +
			"to bind. preemption: 0/3 nodes are available: 1 No preemption victims found for incoming pod, 2 " +
			"Preemption is not helpful for scheduling.": false,
		"0/2 nodes are available: 2 Insufficient cpu. preemption: 0/2 nodes are available: 2 No preemption " +
			"victims found for incoming pod.": false,
		"":                                     false,
		"waiting for volume binding to finish": false,
	} {
		if got := kubeClaimUnbindable(said); got != want {
			t.Errorf("kubeClaimUnbindable(%q) = %v, want %v", said, got, want)
		}
	}
}

// THE KEEP'S SCAN IS READ WHOLE OR REFUSED: each path it removed, once and
// sorted, and the bytes that stay; a scan that never said its bytes did not
// run to its end, and nothing of it is kept.
//
// Mutation: accept a scan with no bytes line, or keep a path twice, and this
// goes red.
func TestAKeepScanIsReadWholeOrRefused(t *testing.T) {
	t.Parallel()
	removed, bytes, err := kubeScanSaid("removed token\nremoved .config/(a name in it)\nremoved token\nbytes 4096\n")
	if err != nil || bytes != 4096 || !slices.Equal(removed, []string{".config/(a name in it)", "token"}) {
		t.Errorf("kubeScanSaid = %v, %d, %v", removed, bytes, err)
	}
	for _, out := range []string{"removed token\n", "", "bytes many\n"} {
		if _, _, err := kubeScanSaid(out); err == nil {
			t.Errorf("kubeScanSaid(%q) was accepted", out)
		}
	}
}
