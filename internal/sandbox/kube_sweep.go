package sandbox

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A BOX WHOSE NODE LEFT THE FLEET IS ENDED BY THE BOX METER: nothing inside a
// kubernetes box keeps it alive or ends it, and only the node that made a box
// drives it (ADR-0065), so a node gone for good would leave its boxes to run
// to their pods' deadlines, holding the namespace's quota. Each meter pass
// asks the fleet's roster about every node of its own fleet that owns a box
// pod not yet ended; one gone for longer than [kubeAbandonedAfter] has its
// boxes counted to their end and deleted, paused ones alike. A node of
// another fleet is never judged: this fleet's roster cannot see it.

// kubeSweepMargin is past the host grace a node must be gone before its boxes
// are: the waiter judges a node gone on its poll ticks, so four of them keep
// the sweep from ending a box its node's own runs have not yet been judged on.
const kubeSweepMargin = 4 * DefaultPollInterval

// kubeAbandonedAfter is how long a box's node must be gone before the sweep
// ends its boxes.
func (k *KubeBoxes) kubeAbandonedAfter() time.Duration { return k.opts.HostGrace + kubeSweepMargin }

// sweep ends the box pods among pods whose node has been gone from roster for
// [KubeBoxes.kubeAbandonedAfter] at at, the API server's time of the list.
func (k *KubeBoxes) sweep(ctx context.Context, roster NodeRoster, pods []corev1.Pod, at time.Time) {
	fleet, _, _ := strings.Cut(k.opts.Owner, "/")
	byNode := map[string][]*corev1.Pod{}
	for i := range pods {
		p := &pods[i]
		owner := p.Annotations[kubeLabelOwner]
		prefix, node, ok := strings.Cut(owner, "/")
		if !ok || prefix != fleet || node == "" || owner == k.opts.Owner || podEnded(p) ||
			p.DeletionTimestamp != nil || !kubeBoxID().MatchString(p.Name) {
			continue
		}
		byNode[node] = append(byNode[node], p)
	}
	k.mu.Lock()
	for node := range k.absent {
		if _, owns := byNode[node]; !owns {
			delete(k.absent, node)
		}
	}
	k.mu.Unlock()
	for _, node := range slices.Sorted(maps.Keys(byNode)) {
		if ctx.Err() != nil {
			return
		}
		present, err := roster.Present(ctx, node)
		if err != nil {
			log.WarnContext(ctx, "kubernetes_box_owner_unknown", "node", node, "error", err.Error(),
				"detail", "the fleet's roster could not say whether the node that made these boxes is present; "+
					"nothing is decided about them this pass")
			continue
		}
		k.mu.Lock()
		since, seen := k.absent[node]
		switch {
		case present:
			delete(k.absent, node)
		case !seen:
			since = at
			k.absent[node] = at
		}
		k.mu.Unlock()
		if present || at.Sub(since) < k.kubeAbandonedAfter() {
			continue
		}
		for _, p := range byNode[node] {
			k.abandoned(ctx, p, at)
		}
	}
}

// abandoned counts p, a box whose node left the fleet, to its end and deletes
// its pod, keeping what it used for its seat.
func (k *KubeBoxes) abandoned(ctx context.Context, p *corev1.Pod, at time.Time) {
	peak, err := k.countEnd(ctx, p, at)
	if err != nil {
		log.WarnContext(ctx, "kubernetes_box_end_not_counted", "sandbox_id", p.Name, "error", err.Error(),
			"detail", "the abandoned box is kept until its end is counted")
		return
	}
	if err := k.givingHome(ctx, p, func(loss executorkeep.BoxLoss) error {
		return k.retire(ctx, p, peak, loss)
	}); err != nil {
		log.WarnContext(ctx, "kubernetes_box_abandoned_not_removed", "sandbox_id", p.Name, "error", err.Error())
		return
	}
	log.InfoContext(ctx, "kubernetes_box_abandoned_removed", "sandbox_id", p.Name,
		"owner", p.Annotations[kubeLabelOwner], "detail", "the node that made the box left the fleet")
}
