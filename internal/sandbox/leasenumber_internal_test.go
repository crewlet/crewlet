package sandbox

import (
	"strconv"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/crewlet/crewlet/internal/coord/kv/kvtest"
)

// THE NEXT LEASE'S LAUNCH HAS A KEPT HOME, even where the record of the leases' numbers was lost between the two.
//
// Mutation: count on from the record alone.
func TestTheNextLeasesLaunchHasTheHomeAcrossALoss(t *testing.T) {
	t.Parallel()
	older, newer := kvtest.AcrossALoss(t)
	home := func(by int64) *corev1.PersistentVolumeClaim {
		return &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
			Annotations:     map[string]string{kubeAnnotateEpoch: strconv.FormatInt(by, 10)},
			OwnerReferences: []metav1.OwnerReference{{UID: types.UID("pod-of-" + strconv.FormatInt(by, 10))}}}}
	}
	if !(homeTaker{turn: "t1", epoch: newer}).mayOwn(home(older), "", "two") {
		t.Errorf("the launch under %d may not have the home that one under %d had", newer, older)
	}
	if (homeTaker{turn: "t1", epoch: older}).mayOwn(home(newer), "", "one") {
		t.Errorf("the launch under %d takes the home from the one under %d", older, newer)
	}
}
