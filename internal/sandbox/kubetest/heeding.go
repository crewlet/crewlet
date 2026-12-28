package kubetest

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
)

// heeding has a clientset's pods answer no caller whose context is done, as a real one's do.
// client-go's fake reads none, so a pod left behind by a clean-up on its caller's dead
// context would be deleted there.
type heeding struct{ kubernetes.Interface }

func (h heeding) CoreV1() typedcorev1.CoreV1Interface { return heedingCore{h.Interface.CoreV1()} }

type heedingCore struct{ typedcorev1.CoreV1Interface }

func (h heedingCore) Pods(namespace string) typedcorev1.PodInterface {
	return heedingPods{h.CoreV1Interface.Pods(namespace)}
}

type heedingPods struct{ typedcorev1.PodInterface }

func (h heedingPods) Create(ctx context.Context, pod *corev1.Pod, opts metav1.CreateOptions) (*corev1.Pod, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return h.PodInterface.Create(ctx, pod, opts)
}

func (h heedingPods) Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.Pod, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return h.PodInterface.Get(ctx, name, opts)
}

func (h heedingPods) List(ctx context.Context, opts metav1.ListOptions) (*corev1.PodList, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return h.PodInterface.List(ctx, opts)
}

func (h heedingPods) Watch(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return h.PodInterface.Watch(ctx, opts)
}

func (h heedingPods) Delete(ctx context.Context, name string, opts metav1.DeleteOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return h.PodInterface.Delete(ctx, name, opts)
}
