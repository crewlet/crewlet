// Package kubetest is TEST-ONLY: the box helpers of the pods a stand-in API
// server (kubeapitest) holds, so a suite drives the kubernetes cell end to
// end. Each pod gets a real helper ([boxserve.One]) over the backend the suite
// gives, served over TLS 1.3 with the certificate the engine put in the pod's
// Secret, as `crewlet box-serve` serves it, and the engine reaches it through
// [Helpers.URL] ([sandbox.KubeBoxes.ReachHelpersAt]).
package kubetest

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/boxproto"
	"github.com/crewlet/crewlet/internal/boxserve"
	"github.com/crewlet/crewlet/internal/kubeapi"
	"github.com/crewlet/crewlet/internal/kubeapi/kubeapitest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// Helpers are the helpers a suite's pods run, by pod name.
type Helpers struct {
	mu    sync.Mutex
	urls  map[string]string
	sent  map[string][]string
	usage map[string]*boxproto.Usage
}

// New is a suite's helpers, none started.
func New() *Helpers {
	return &Helpers{urls: map[string]string{}, sent: map[string][]string{}, usage: map[string]*boxproto.Usage{}}
}

// Serve starts pod's helper over backend from its Secret and marks the pod
// ready on api; a helper that cannot start is said on t and ends its pod.
func (h *Helpers) Serve(t testing.TB, api *kubeapitest.Server, backend sandbox.Provider, pod kubeapi.Pod,
	secret kubeapi.Secret) {
	if !h.start(t, backend, pod, secret) {
		api.SetPod(pod.Metadata.Name, func(p *kubeapi.Pod) { p.Status.Phase = kubeapi.PodFailed })
		return
	}
	api.Ready(pod.Metadata.Name, "127.0.0.1")
}

func (h *Helpers) start(t testing.TB, backend sandbox.Provider, pod kubeapi.Pod, secret kubeapi.Secret) bool {
	var req boxproto.CreateBox
	if err := json.Unmarshal(secret.Data[sandbox.KubeBoxCreate], &req); err != nil {
		t.Errorf("the box's %s: %v", sandbox.KubeBoxCreate, err)
		return false
	}
	cert, err := tls.X509KeyPair(secret.Data[sandbox.KubeBoxCert], secret.Data[sandbox.KubeBoxKey])
	if err != nil {
		t.Errorf("the box's certificate: %v", err)
		return false
	}
	name := pod.Metadata.Name
	one, err := boxserve.NewOne(t.Context(), backend, name, req, string(secret.Data[sandbox.KubeBoxToken]),
		boxserve.OneOptions{Usage: func() *boxproto.Usage { return h.usageOf(name) }})
	if err != nil {
		t.Errorf("NewOne: %v", err)
		return false
	}
	handler := one.Handler()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.sent[name] = append(h.sent[name], r.Header.Get("Authorization"))
		h.mu.Unlock()
		handler.ServeHTTP(w, r)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	h.Point(name, srv.URL)
	return true
}

// URL is where pod's helper listens, "" where none does.
func (h *Helpers) URL(pod string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.urls[pod]
}

// Point sends the engine's calls for pod to url, another pod's helper for a
// suite that asks what a helper with the wrong certificate is told.
func (h *Helpers) Point(pod, url string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.urls[pod] = url
}

// Sent are the Authorization headers pod's helper was sent.
func (h *Helpers) Sent(pod string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.sent[pod])
}

// SetUsage has pod's helper say its box used u; nil says nothing.
func (h *Helpers) SetUsage(pod string, u *boxproto.Usage) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if u == nil {
		delete(h.usage, pod)
		return
	}
	h.usage[pod] = u
}

func (h *Helpers) usageOf(pod string) *boxproto.Usage {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.usage[pod]
}
