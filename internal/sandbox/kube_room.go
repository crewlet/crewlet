package sandbox

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/words"
)

// THE ROOM THE BOXES' NAMESPACE HAS (ADR-3163): a box that is a pod takes nothing of its
// node's machine; what bounds it is the namespace's quota, which every node of the
// company makes boxes against. So a turn whose box is a pod waits in its node's line
// (roomline.go) for what the quota has left, READ EACH TIME THE LINE IS JUDGED, since
// what frees it is mostly another node's box. Each node weighs its own agents alone: of
// two that give the same room out at once, one is refused at the create
// ([KubeBoxes.createRefusal]), and its message keeps its place ([RoomClaim.KeepPlace]).

// podRoomRead bounds one reading of the namespace's room: TWO SECONDS. A list of a few
// quotas answers in milliseconds, and a meet's seat reads it twice within the five
// seconds its caller waits.
const podRoomRead = 2 * time.Second

// podThings is what a quota can hold a box's pod to: what Kubernetes calls it, how many
// of what is counted here one of it is, a processor being a thousand, and how much the
// quotas say of it.
var podThings = [...]struct {
	name  corev1.ResourceName
	per   float64
	taken func(*coord.BoxQuota) *coord.QuotaTaken
}{
	{corev1.ResourcePods, 1, func(q *coord.BoxQuota) *coord.QuotaTaken { return q.Pods }},
	{corev1.ResourceRequestsCPU, 1000, func(q *coord.BoxQuota) *coord.QuotaTaken { return q.RequestsCores }},
	{corev1.ResourceRequestsMemory, 1, func(q *coord.BoxQuota) *coord.QuotaTaken { return q.RequestsMemory }},
	{corev1.ResourceLimitsCPU, 1000, func(q *coord.BoxQuota) *coord.QuotaTaken { return q.LimitsCores }},
	{corev1.ResourceLimitsMemory, 1, func(q *coord.BoxQuota) *coord.QuotaTaken { return q.LimitsMemory }},
}

// podAmounts is an amount of each of [podThings]: what a box takes, or what a quota has
// left.
type podAmounts [len(podThings)]int64

// leftOf is what q has left of each thing, all there is of one it does not bound.
func leftOf(q *coord.BoxQuota) podAmounts {
	var left podAmounts
	for i, thing := range podThings {
		left[i] = math.MaxInt64
		if taken := thing.taken(q); taken != nil {
			if amount := math.Round((taken.Hard - taken.Used) * thing.per); amount < math.MaxInt64 {
				left[i] = int64(amount)
			}
		}
	}
	return left
}

func (a podAmounts) plus(o podAmounts) podAmounts {
	for i := range a {
		a[i] += o[i]
	}
	return a
}

func (a podAmounts) minus(o podAmounts) podAmounts {
	for i := range a {
		a[i] -= o[i]
	}
	return a
}

// past is how far each of a goes past what is left, nothing where it does not.
func (a podAmounts) past(left podAmounts) podAmounts {
	for i := range a {
		a[i] = max(0, a[i]-left[i])
	}
	return a
}

// String is a by what a quota calls each thing, "" for nothing.
func (a podAmounts) String() string {
	var said []words.Said
	for i, thing := range podThings {
		if a[i] == 0 {
			continue
		}
		amount := strconv.FormatFloat(float64(a[i])/thing.per, 'f', -1, 64)
		if thing.name == corev1.ResourceRequestsMemory || thing.name == corev1.ResourceLimitsMemory {
			amount = fmt.Sprintf("%d MiB", (a[i]+1<<20-1)>>20)
		}
		said = append(said, words.Said(amount+" in "+string(thing.name)))
	}
	if len(said) == 0 {
		return ""
	}
	return words.And(said)
}

// podRoom is what the namespace has left for more of a node's boxes, as one reading found
// it, and what a box takes of it.
type podRoom struct {
	left podAmounts
	// least is the size any box may start at, most what each may grow to, and beside
	// what the cluster gives each of its own accord ([podExtras]).
	least, most KubeSize
	beside      BoxRoom
	// made is the turns whose box left has counted already.
	made map[string]bool
}

// box is what a box of size takes.
func (r podRoom) box(size KubeSize) podAmounts {
	asks, may := size.room().plus(r.beside), r.most.room().plus(r.beside)
	return podAmounts{1, asks.CPU, asks.Memory, may.CPU, may.Memory}
}

// room is s as a node's machine is counted in.
func (s KubeSize) room() BoxRoom {
	return BoxRoom{Memory: int64(s.MemoryMiB) << 20, CPU: int64(s.CPUMillicores)}
}

// next is what the next box of a seat takes whose last boxes used used at most: at the
// size it has learned where that is left, else at the least, as its create asks for it
// ([KubeBoxes.Create]).
func (r podRoom) next(used coord.BoxUse) podAmounts {
	if box := r.box(kubeSizeFor(used, r.least, r.most)); box.past(r.left) == (podAmounts{}) {
		return box
	}
	return r.box(r.least)
}

// without is r once box is taken of it.
func (r podRoom) without(box podAmounts) podRoom {
	r.left = r.left.minus(box)
	return r
}

// lacks is what t's box takes, after those of the turns before it in line, and how much
// more than is left that is, with a box of the least size left free where t is to leave
// one.
func (r podRoom) lacks(t turnRoom) (box, lacks podAmounts) {
	for _, ahead := range t.beside {
		r = r.without(r.next(ahead.Used))
	}
	box = r.next(t.needs.Used)
	all := box
	if t.leaves.Pod {
		all = all.plus(r.box(r.least))
	}
	return box, all.past(r.left)
}

// podRoom reads what the namespace has left now. claimed asks which turns have a box of
// this node's already, LISTED BEFORE THE QUOTAS, which have then counted each: one made
// between the two is counted twice until the next reading, and never not at all.
//
// QUOTAS THE ENGINE'S ACCOUNT MAY NOT READ bound nothing as far as it knows, so nobody
// waits for them, and a create they refuse is tried again as before (ADR-0198).
func (k *KubeBoxes) podRoom(ctx context.Context, claimed bool) (podRoom, error) {
	bounded, cancel := context.WithTimeout(ctx, podRoomRead)
	defer cancel()
	room := podRoom{least: k.opts.DefaultSize, most: k.opts.Ceiling, made: map[string]bool{}}
	if claimed {
		boxes, err := k.RunBoxes(bounded)
		if err != nil {
			return podRoom{}, err
		}
		for _, box := range boxes {
			room.made[box.TurnID] = true
		}
	}
	quotas, err := k.quotas(bounded)
	if err != nil && !apierrors.IsForbidden(err) {
		return podRoom{}, kubeRefusal(ctx, "read the namespace's quotas", err)
	}
	extras, err := k.boxExtras(bounded)
	if err != nil {
		return podRoom{}, err
	}
	room.beside, room.left = extras.takes, leftOf(quotaOf(quotas, extras.class))
	return room, nil
}

// podExtras is what the cluster gives a box's pod of its own accord: what its runtime
// class takes beside the box, which a quota counts too, and its priority class, which
// some count pods by.
type podExtras struct {
	takes BoxRoom
	class string
}

func extrasOf(p *corev1.Pod) *podExtras {
	over := p.Spec.Overhead
	return &podExtras{takes: BoxRoom{Memory: over.Memory().Value(), CPU: over.Cpu().MilliValue()},
		class: p.Spec.PriorityClassName}
}

func (k *KubeBoxes) noteExtras(made *corev1.Pod) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.extras = extrasOf(made)
}

// boxExtras is what the cluster gives the next box, by the last one this node made. UNTIL
// IT HAS MADE ONE, since it started or its company was last applied, by the newest there
// of any node's: taken to be nothing, a quota on the class the cluster gives would read
// as one that holds no box, however full. Nothing is known where there is none to read.
func (k *KubeBoxes) boxExtras(ctx context.Context) (podExtras, error) {
	k.mu.Lock()
	noted := k.extras
	k.mu.Unlock()
	if noted != nil {
		return *noted, nil
	}
	pods, err := k.pods().List(ctx, metav1.ListOptions{
		LabelSelector: kubeLabelManagedBy + "=crewlet," + kubeLabelComponent + "=box"})
	if err != nil {
		return podExtras{}, kubeRefusal(ctx, "list the boxes' pods", err)
	}
	if len(pods.Items) == 0 {
		return podExtras{}, nil
	}
	newest := slices.MaxFunc(pods.Items, func(a, b corev1.Pod) int {
		return a.CreationTimestamp.Compare(b.CreationTimestamp.Time)
	})
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.extras == nil { // Else this node has made one since.
		k.extras = extrasOf(&newest)
	}
	return *k.extras, nil
}

// podRoomer is a backend whose boxes are pods of a namespace that quotas may bound
// ([KubeBoxes.podRoom]).
type podRoomer interface {
	podRoom(ctx context.Context, claimed bool) (podRoom, error)
}

// podRoom is what the namespace of the current catalogue's boxes has left now
// ([KubeBoxes.podRoom]), room for any where it makes none that are pods: a turn that
// waited for one is then to ask again, for where its box is made now.
func (m *Manager) podRoom(ctx context.Context, claimed bool) (podRoom, error) {
	if boxes, ok := m.providers[Kubernetes].(podRoomer); ok {
		return boxes.podRoom(ctx, claimed)
	}
	return podRoom{left: leftOf(&coord.BoxQuota{})}, nil
}

// readPods is what the boxes' namespace has left now, and which turns of those given room
// there have their box already.
func (c *Coordinator) readPods(ctx context.Context) (podRoom, error) {
	c.mu.Lock()
	manager, claimed := c.manager, false
	for claim := range c.room.claims {
		claimed = claimed || claim.box != (podAmounts{})
	}
	c.mu.Unlock()
	return manager.podRoom(ctx, claimed)
}
