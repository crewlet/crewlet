// Package kubemsg words the refusals Kubernetes' scheduler and API server
// give, for kubetest's model of them, so a suite asserts on the words a real
// cluster says. Each function is adapted from the upstream source it names, at
// the tag it names, under the Apache License 2.0 (LICENSE, beside this file);
// "changed" says how it differs.
package kubemsg

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
)

// FitError is the scheduler's message for a pod no node takes, over nodes:
// preFilter's message where a PreFilter refused it, else each filter reason
// with the count of nodes giving it, then postFilter's message. Adapted from
// kubernetes pkg/scheduler/framework/types.go@v1.37.3 (FitError.Error, with
// its sortReasonsHistogram); changed: it takes the messages and the counted
// reasons in place of a Diagnosis.
func FitError(nodes int, preFilter string, reasons map[string]int, postFilter string) string {
	reasonMsg := fmt.Sprintf("0/%v nodes are available:", nodes)
	if preFilter != "" {
		reasonMsg += fmt.Sprintf(" %v.", preFilter)
	}
	if preFilter == "" {
		var reasonStrings []string
		for k, v := range reasons {
			reasonStrings = append(reasonStrings, fmt.Sprintf("%v %v", v, k))
		}
		sort.Strings(reasonStrings)
		if len(reasonStrings) != 0 {
			reasonMsg += fmt.Sprintf(" %v.", strings.Join(reasonStrings, ", "))
		}
	}
	if postFilter != "" {
		reasonMsg += fmt.Sprintf(" %v", postFilter)
	}
	return reasonMsg
}

// ResourceList is list as the quota admission prints one in its refusal.
// Adapted from k8s.io/apiserver
// pkg/admission/plugin/resourcequota/controller.go@v0.37.3 (prettyPrint);
// changed: its keys are sorted by slices.Sorted.
func ResourceList(list corev1.ResourceList) string {
	parts := []string{}
	for _, key := range slices.Sorted(maps.Keys(list)) {
		value := list[key]
		parts = append(parts, string(key)+"="+value.String())
	}
	return strings.Join(parts, ",")
}

// InvalidObject is the storage layer's refusal of a write whose preconditions
// the object stored at Key fails, which the API server answers as a conflict
// wrapping it. Adapted from k8s.io/apiserver pkg/storage/errors.go@v0.37.3
// (StorageError.Error, as NewInvalidObjError makes one: code 4, no
// ResourceVersion); changed: it holds only the key and the message.
type InvalidObject struct {
	Key, Msg string
}

func (e InvalidObject) Error() string {
	return fmt.Sprintf("StorageError: %s, Code: %d, Key: %s, ResourceVersion: %d, AdditionalErrorMsg: %v",
		"invalid object", 4, e.Key, 0, e.Msg)
}

// UIDMismatch and VersionMismatch are the refusals of a write whose
// precondition names another UID or resourceVersion than the object at key
// holds. Adapted from k8s.io/apiserver pkg/storage/interfaces.go@v0.37.3
// (Preconditions.Check); changed: each takes the two values compared in place
// of the preconditions and the object.
func UIDMismatch(key string, want, held types.UID) InvalidObject {
	return InvalidObject{Key: key, Msg: fmt.Sprintf(
		"Precondition failed: UID in precondition: %v, UID in object meta: %v", want, held)}
}

// VersionMismatch is [UIDMismatch]'s refusal for a resourceVersion.
func VersionMismatch(key, want, held string) InvalidObject {
	return InvalidObject{Key: key, Msg: fmt.Sprintf(
		"Precondition failed: ResourceVersion in precondition: %v, ResourceVersion in object meta: %v", want, held)}
}
