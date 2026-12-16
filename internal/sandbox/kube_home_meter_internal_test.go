package sandbox

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/crewlet/crewlet/internal/coord"
)

// homeMeterAt is the API server's time a case's first pass reads the claims.
var homeMeterAt = time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

// homeMeterBoxes is a kubernetes backend whose meters are in its memory.
func homeMeterBoxes() *KubeBoxes {
	return &KubeBoxes{uses: &kubeUseMemory{uses: map[uuid.UUID]coord.SeatBoxUse{}}}
}

// homeClaim is a claim of uid asking request, made created before
// [homeMeterAt]; bound, where capacity is set, to a volume of capacity.
func homeClaim(uid, request, capacity string, created time.Duration) corev1.PersistentVolumeClaim {
	pvc := corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "home-" + uid, UID: types.UID(uid),
		CreationTimestamp: metav1.NewTime(homeMeterAt.Add(-created))}}
	pvc.Spec.Resources.Requests = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(request)}
	pvc.Status.Phase = corev1.ClaimPending
	if capacity != "" {
		pvc.Status.Phase = corev1.ClaimBound
		pvc.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(capacity)}
	}
	return pvc
}

// homeFigure is the figure the home meter files for uid, 0 where it files none.
func homeFigure(t *testing.T, k *KubeBoxes, uid string) int64 {
	t.Helper()
	s, err := k.uses.BoxHomeMeterShard(context.Background(), coord.BoxHomeMeterShardOf(uid))
	if err != nil {
		t.Fatal(err)
	}
	if e := s.Find(uid); e != nil {
		return e.HomeGiBSeconds
	}
	return 0
}

// A HOME COUNTS THE VOLUME IT HOLDS: once bound, its volume's capacity, which
// a provisioner may round up past the request; until then, its request. The
// figure is rounded down to whole GiB-seconds once, from the bytes.
//
// Mutation: count the request of a bound claim, count nothing of a pending
// one, or round the size to whole GiB first, and this fails.
func TestAHomeCountsItsBoundCapacityAndItsRequestUntilBound(t *testing.T) {
	t.Parallel()
	k := homeMeterBoxes()
	claims := []corev1.PersistentVolumeClaim{
		homeClaim("00000000-0000-4000-8000-000000000001", "10Gi", "12Gi", time.Minute),
		homeClaim("00000000-0000-4000-8000-000000000002", "10Gi", "", time.Minute),
		homeClaim("00000000-0000-4000-8000-000000000003", "1536Mi", "", time.Minute),
	}
	if err := k.meterHomes(context.Background(), claims, homeMeterAt); err != nil {
		t.Fatal(err)
	}
	for uid, want := range map[string]int64{
		"00000000-0000-4000-8000-000000000001": 12 * 60,
		"00000000-0000-4000-8000-000000000002": 10 * 60,
		"00000000-0000-4000-8000-000000000003": 90,
	} {
		if got := homeFigure(t, k, uid); got != want {
			t.Errorf("home %s counted %d GiB·s, want %d", uid, got, want)
		}
	}
}

// A HOME KEEPS COUNTING WHILE IT WAITS, owned by no box, and STOPS AT ITS
// DELETION: a claim a pod still holds after its delete counts to the instant
// it was deleted, however late a pass reads it. A figure is only raised, so a
// pass that reads an older list lowers nothing.
//
// Mutation: count a deleting claim to the pass's time, or overwrite a figure
// with a lower one, and this fails.
func TestAHomeCountsWhileItWaitsAndStopsAtItsDeletion(t *testing.T) {
	t.Parallel()
	k := homeMeterBoxes()
	const waiting, deleted = "00000000-0000-4000-8000-000000000004", "00000000-0000-4000-8000-000000000005"
	ctx := context.Background()
	gone := homeClaim(deleted, "1Gi", "1Gi", time.Hour)
	gone.DeletionTimestamp = &metav1.Time{Time: homeMeterAt.Add(-30 * time.Minute)}
	claims := []corev1.PersistentVolumeClaim{homeClaim(waiting, "1Gi", "1Gi", time.Hour), gone}
	for _, at := range []time.Time{homeMeterAt, homeMeterAt.Add(time.Hour)} {
		if err := k.meterHomes(ctx, claims, at); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := homeFigure(t, k, waiting), int64(2*3_600); got != want {
		t.Errorf("a waiting home counted %d GiB·s over two hours, want %d", got, want)
	}
	if got, want := homeFigure(t, k, deleted), int64(1_800); got != want {
		t.Errorf("a deleted home counted %d GiB·s, want %d: half an hour, to its deletion", got, want)
	}
	if err := k.meterHomes(ctx, claims, homeMeterAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, want := homeFigure(t, k, waiting), int64(2*3_600); got != want {
		t.Errorf("an older pass left the waiting home at %d GiB·s, want it still %d", got, want)
	}
}

// A GONE HOME IS FOLDED WITHOUT THE SUM FALLING: filed for the retention after
// its claim goes, then folded into its shard in the same write, so the total
// is the same before and after.
//
// Mutation: drop a gone home without folding it, or fold it before the
// retention, and this fails.
func TestAGoneHomeIsFoldedWithoutTheSumFalling(t *testing.T) {
	t.Parallel()
	k := homeMeterBoxes()
	ctx := context.Background()
	const uid = "00000000-0000-4000-8000-000000000006"
	if err := k.meterHomes(ctx, []corev1.PersistentVolumeClaim{homeClaim(uid, "2Gi", "2Gi", time.Hour)},
		homeMeterAt); err != nil {
		t.Fatal(err)
	}
	before, err := coord.BoxHomeMeterTotal(ctx, k.uses)
	if err != nil || before != 2*3_600 {
		t.Fatalf("the total after one pass is %d, %v; want %d", before, err, 2*3_600)
	}
	for _, at := range []time.Time{homeMeterAt.Add(KubeMeterInterval),
		homeMeterAt.Add(KubeMeterInterval + coord.BoxMeterRetention - time.Second),
		homeMeterAt.Add(KubeMeterInterval + coord.BoxMeterRetention)} {
		if err := k.meterHomes(ctx, nil, at); err != nil {
			t.Fatal(err)
		}
		s, err := k.uses.BoxHomeMeterShard(ctx, coord.BoxHomeMeterShardOf(uid))
		if err != nil {
			t.Fatal(err)
		}
		folded := at.Equal(homeMeterAt.Add(KubeMeterInterval + coord.BoxMeterRetention))
		if filed := s.Find(uid) != nil; filed == folded || s.Sum() != before {
			t.Fatalf("at %s the shard files the home %t and sums %d; want it filed %t and the sum %d",
				at, filed, s.Sum(), !folded, before)
		}
	}
}

// homeUIDIn is the i-th UID the box home meter files in shard.
func homeUIDIn(shard, i int) string {
	for n := 0; ; n++ {
		if uid := fmt.Sprintf("00000000-0000-4000-8000-%012d", n); coord.BoxHomeMeterShardOf(uid) == shard {
			if i == 0 {
				return uid
			}
			i--
		}
	}
}

// A FULL SHARD COUNTS WHAT IT FILES AND LEAVES THE REST UNCOUNTED, never
// refusing the homes it files nor folding a gone one early to make room.
//
// Mutation: refuse the whole shard's write, or file past the bound, and this
// fails.
func TestAFullShardCountsWhatItFilesAndLeavesTheRest(t *testing.T) {
	t.Parallel()
	k := homeMeterBoxes()
	ctx := context.Background()
	var claims []corev1.PersistentVolumeClaim
	for i := range coord.MaxBoxHomeMeterHomes + 1 {
		claims = append(claims, homeClaim(homeUIDIn(7, i), "1Gi", "1Gi", time.Minute))
	}
	if err := k.meterHomes(ctx, claims, homeMeterAt); err != nil {
		t.Fatalf("a pass with one home past a full shard failed: %v", err)
	}
	s, err := k.uses.BoxHomeMeterShard(ctx, 7)
	if err != nil || len(s.Homes) != coord.MaxBoxHomeMeterHomes {
		t.Fatalf("the shard files %d homes, %v; want %d", len(s.Homes), err, coord.MaxBoxHomeMeterHomes)
	}
	if homeFigure(t, k, homeUIDIn(7, coord.MaxBoxHomeMeterHomes)) != 0 {
		t.Fatal("the home past the bound was filed")
	}
}

// A STALE PASS FILES NO HOME and moves no gone mark: one that read the claims
// half the retention before the shard's last pass could file again a home
// folded since. It still raises the homes the shard files.
//
// Mutation: file a home on a stale pass, or settle the shard on an older one,
// and this fails.
func TestAStalePassFilesNoHome(t *testing.T) {
	t.Parallel()
	k := homeMeterBoxes()
	ctx := context.Background()
	held, late := homeClaim(homeUIDIn(9, 0), "1Gi", "1Gi", time.Hour), homeClaim(homeUIDIn(9, 1), "1Gi", "1Gi", time.Hour)
	if err := k.meterHomes(ctx, []corev1.PersistentVolumeClaim{held}, homeMeterAt); err != nil {
		t.Fatal(err)
	}
	stale := homeMeterAt.Add(-coord.BoxMeterRetention / 2)
	if err := k.meterHomes(ctx, []corev1.PersistentVolumeClaim{late}, stale); err != nil {
		t.Fatal(err)
	}
	s, err := k.uses.BoxHomeMeterShard(ctx, 9)
	if err != nil {
		t.Fatal(err)
	}
	if s.Find(string(late.UID)) != nil {
		t.Error("a pass half the retention older than the shard's last filed a new home")
	}
	if e := s.Find(string(held.UID)); e == nil || !e.Gone.IsZero() {
		t.Errorf("an older pass marked the held home %+v; want it filed and not gone", e)
	}
}

// NO FIGURE WRAPS: a size times a life past the largest int64 is held there,
// whether the quotient passes it or the product passes 128 bits' reach.
//
// Mutation: multiply unchecked, or drop either hold, and this fails.
func TestAHomesFigureIsHeldAtTheLargest(t *testing.T) {
	t.Parallel()
	for name, created := range map[string]time.Time{
		"a quotient past the largest":        homeMeterAt.Add(-1_000_000 * time.Hour),
		"a product past the divisor's reach": time.Date(1600, 1, 1, 0, 0, 0, 0, time.UTC),
	} {
		pvc := homeClaim("00000000-0000-4000-8000-000000000008", "4Ei", "4Ei", 0)
		pvc.CreationTimestamp = metav1.NewTime(created)
		if got := kubeHomeGiBSeconds(&pvc, homeMeterAt); got != math.MaxInt64 {
			t.Errorf("%s: a 4 EiB home counted %d, want it held at %d", name, got, int64(math.MaxInt64))
		}
	}
}
