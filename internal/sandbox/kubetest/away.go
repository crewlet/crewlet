package kubetest

import (
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
)

// away is the calls of one kind an API server that is away fails.
type away struct {
	calls  int
	landed bool
}

// Fail answers the next calls of verb on resource 503, as an API server that
// restarts does. landed carries each out first, so only its answer is lost.
func (c *Cluster) Fail(verb, resource string, calls int, landed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failing == nil {
		c.failing = map[string]*away{}
	}
	c.failing[verb+" "+resource] = &away{calls: calls, landed: landed}
}

// Failing is how many calls [Cluster.Fail] has yet to fail.
func (c *Cluster) Failing() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, f := range c.failing {
		n += f.calls
	}
	return n
}

// failed takes one call off those to fail, and answers its error, nil for one
// the cluster answers.
func (c *Cluster) failed(action k8stesting.Action) (landed bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f := c.failing[action.GetVerb()+" "+action.GetResource().Resource]
	if f == nil || f.calls == 0 {
		return false, nil
	}
	f.calls--
	return f.landed, apierrors.NewServiceUnavailable("the server is currently unable to handle the request")
}

// failingFirst is react behind [Cluster.Fail].
func (c *Cluster) failingFirst(react k8stesting.ReactionFunc) k8stesting.ReactionFunc {
	return func(action k8stesting.Action) (bool, runtime.Object, error) {
		landed, err := c.failed(action)
		if err == nil {
			return react(action)
		}
		if landed {
			if _, _, refused := react(action); refused != nil {
				return true, nil, refused
			}
		}
		return true, nil, err
	}
}
