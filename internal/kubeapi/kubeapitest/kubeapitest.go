// Package kubeapitest is a stand-in Kubernetes API server for the kubernetes
// cell's suites: pods, their Secrets and ConfigMaps in memory, a pod quota,
// finalizers that hold a deleted pod until [Server.Release], owner-reference
// collection of a removed pod's Secrets, and watches that answer each change. A test moves a pod's status itself
// ([Server.SetPod]); nothing here schedules or runs a container.
package kubeapitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/kubeapi"
)

// Token is the bearer token the server knows.
const Token = "test-token"

// Server is the stand-in API server.
type Server struct {
	*httptest.Server

	// Quota, where at least zero, is how many pods that have not ended the
	// namespace may hold; a create past it is refused as a ResourceQuota
	// refuses it. Set it before the server is used, or with [Server.SetQuota].
	Quota int
	// RequestsMemoryMiB, where above zero, is how much memory the requests of
	// the pods that have not ended may add up to, in MiB; a create past it is
	// refused as a ResourceQuota on requests.memory refuses it.
	RequestsMemoryMiB int
	// OnSecret, where set, is told each Secret as it is created and the pod
	// it belongs to: a test starts the box's helper there.
	OnSecret func(pod kubeapi.Pod, secret kubeapi.Secret)

	mu         sync.Mutex
	expire     int
	watches    int
	noSecrets  bool
	refused    int
	dryRefused int
	rv         int
	pods       map[string]*kubeapi.Pod
	secrets    map[string]*kubeapi.Secret
	configMaps map[string]*kubeapi.ConfigMap
	changed    chan struct{}
}

// New starts a server, stopped with t.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{
		Quota: -1, pods: map[string]*kubeapi.Pod{}, secrets: map[string]*kubeapi.Secret{},
		configMaps: map[string]*kubeapi.ConfigMap{}, changed: make(chan struct{}),
	}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

// Client is a client of s, its token in a file of t's.
func (s *Server) Client(t testing.TB) *kubeapi.Client {
	t.Helper()
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(Token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := kubeapi.New(kubeapi.Options{Server: s.URL, TokenFile: file, Transport: s.Server.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Pod is the pod named name, false where there is none.
func (s *Server) Pod(name string) (kubeapi.Pod, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pods[name]
	if !ok {
		return kubeapi.Pod{}, false
	}
	return *p, true
}

// Secret is the Secret named name, false where there is none.
func (s *Server) Secret(name string) (kubeapi.Secret, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sec, ok := s.secrets[name]
	if !ok {
		return kubeapi.Secret{}, false
	}
	return *sec, true
}

// Pods are the names of the pods held.
func (s *Server) Pods() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.pods))
	for name := range s.pods {
		out = append(out, name)
	}
	return out
}

// SetPod changes the pod named name and answers its watchers.
func (s *Server) SetPod(name string, change func(*kubeapi.Pod)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.pods[name]; ok {
		change(p)
		s.bumpLocked(&p.Metadata)
	}
}

// Ready marks the pod named name running and ready at ip.
func (s *Server) Ready(name, ip string) {
	s.SetPod(name, func(p *kubeapi.Pod) {
		p.Status.Phase, p.Status.PodIP = kubeapi.PodRunning, ip
		p.Status.Conditions = []kubeapi.PodCondition{{Type: "Ready", Status: "True"}}
	})
}

// Delete deletes the pod named name, as a DELETE of it does.
func (s *Server) Delete(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.pods[name]; ok {
		s.deleteLocked(p)
	}
}

// ExpireWatches answers the next n watches 410 Expired, as the API server
// answers one from a version it no longer holds.
func (s *Server) ExpireWatches(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire = n
}

// Watches is how many watches the server was asked for.
func (s *Server) Watches() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.watches
}

// SetQuota sets [Server.Quota] while the server is in use.
func (s *Server) SetQuota(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Quota = n
}

// Refused is how many pod creates the quota refused, dry runs apart.
func (s *Server) Refused() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refused
}

// DryRunsRefused is how many dry-run pod creates (dryRun=All) the quota
// refused: each is answered as its create would be, and none is stored.
func (s *Server) DryRunsRefused() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dryRefused
}

// RefuseSecrets refuses every Secret create, as RBAC refuses one.
func (s *Server) RefuseSecrets() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noSecrets = true
}

// SetConfigMap stores a ConfigMap.
func (s *Server) SetConfigMap(name string, data map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cm := &kubeapi.ConfigMap{Metadata: kubeapi.ObjectMeta{Name: name}, Data: data}
	s.bumpLocked(&cm.Metadata)
	s.configMaps[name] = cm
}

func (s *Server) bumpLocked(m *kubeapi.ObjectMeta) {
	s.rv++
	m.ResourceVersion = strconv.Itoa(s.rv)
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+Token {
		refuse(w, http.StatusUnauthorized, "Unauthorized", "no token this server knows")
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/"), "/")
	if len(parts) < 2 {
		refuse(w, http.StatusNotFound, kubeapi.ReasonNotFound, "no such path")
		return
	}
	kind, name := parts[1], ""
	if len(parts) > 2 {
		name = parts[2]
	}
	switch {
	case kind == "pods" && r.Method == http.MethodPost:
		s.createPod(w, r)
	case kind == "pods" && r.Method == http.MethodGet && name == "" && r.URL.Query().Get("watch") == "1":
		s.watchPod(w, r)
	case kind == "pods" && r.Method == http.MethodGet && name == "":
		s.listPods(w, r)
	case kind == "pods" && r.Method == http.MethodGet:
		answerObject(w, s, s.pods, "pods", name)
	case kind == "pods" && r.Method == http.MethodDelete:
		s.deletePod(w, name)
	case kind == "secrets" && r.Method == http.MethodPost:
		s.createSecret(w, r)
	case kind == "secrets" && r.Method == http.MethodGet:
		answerObject(w, s, s.secrets, "secrets", name)
	case kind == "configmaps" && r.Method == http.MethodGet:
		answerObject(w, s, s.configMaps, "configmaps", name)
	default:
		refuse(w, http.StatusMethodNotAllowed, "MethodNotAllowed", r.Method+" "+r.URL.Path)
	}
}

func (s *Server) createPod(w http.ResponseWriter, r *http.Request) {
	var p kubeapi.Pod
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		refuse(w, http.StatusBadRequest, "BadRequest", err.Error())
		return
	}
	dry := r.URL.Query().Get("dryRun") == "All"
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.pods[p.Metadata.Name]; ok {
		refuse(w, http.StatusConflict, kubeapi.ReasonAlreadyExists, "pods \""+p.Metadata.Name+"\" already exists")
		return
	}
	running, requested := 0, 0
	for _, held := range s.pods {
		if held.Status.Phase != kubeapi.PodSucceeded && held.Status.Phase != kubeapi.PodFailed {
			running++
			requested += requestedMiB(held)
		}
	}
	// quotaRefuses answers a create the quota refuses, counting dry runs apart.
	quotaRefuses := func(msg string) {
		if dry {
			s.dryRefused++
		} else {
			s.refused++
		}
		refuse(w, http.StatusForbidden, kubeapi.ReasonForbidden, msg)
	}
	if s.Quota >= 0 && running >= s.Quota {
		quotaRefuses(fmt.Sprintf("pods %q is forbidden: exceeded quota: crewlet-company, requested: pods=1, "+
			"used: pods=%d, limited: pods=%d", p.Metadata.Name, running, s.Quota))
		return
	}
	if asks := requestedMiB(&p); s.RequestsMemoryMiB > 0 && requested+asks > s.RequestsMemoryMiB {
		quotaRefuses(fmt.Sprintf("pods %q is forbidden: exceeded quota: crewlet-company, requested: "+
			"requests.memory=%dMi, used: requests.memory=%dMi, limited: requests.memory=%dMi",
			p.Metadata.Name, asks, requested, s.RequestsMemoryMiB))
		return
	}
	now := time.Now().UTC()
	p.Metadata.UID = "uid-" + p.Metadata.Name
	p.Metadata.CreationTimestamp = &now
	p.Status = kubeapi.PodStatus{Phase: kubeapi.PodPending}
	if dry {
		answer(w, http.StatusCreated, p)
		return
	}
	s.bumpLocked(&p.Metadata)
	s.pods[p.Metadata.Name] = &p
	answer(w, http.StatusCreated, p)
}

// requestedMiB is the memory p's containers request, in MiB; a quantity in
// another unit counts as none.
func requestedMiB(p *kubeapi.Pod) int {
	total := 0
	for _, c := range p.Spec.Containers {
		if n, err := strconv.Atoi(strings.TrimSuffix(c.Resources.Requests["memory"], "Mi")); err == nil {
			total += n
		}
	}
	return total
}

func (s *Server) createSecret(w http.ResponseWriter, r *http.Request) {
	var sec kubeapi.Secret
	if err := json.NewDecoder(r.Body).Decode(&sec); err != nil {
		refuse(w, http.StatusBadRequest, "BadRequest", err.Error())
		return
	}
	s.mu.Lock()
	if s.noSecrets {
		s.mu.Unlock()
		refuse(w, http.StatusForbidden, kubeapi.ReasonForbidden, "secrets is forbidden: cannot create secrets")
		return
	}
	s.bumpLocked(&sec.Metadata)
	s.secrets[sec.Metadata.Name] = &sec
	var owner *kubeapi.Pod
	for _, ref := range sec.Metadata.OwnerReferences {
		if p, ok := s.pods[ref.Name]; ok && ref.Kind == "Pod" && p.Metadata.UID == ref.UID {
			owned := *p
			owner = &owned
		}
	}
	on := s.OnSecret
	s.mu.Unlock()
	if on != nil && owner != nil {
		on(*owner, sec)
	}
	answer(w, http.StatusCreated, sec)
}

// deletePod deletes a pod: one with finalizers is marked deleting and kept
// until they are released, as the API server does.
func (s *Server) deletePod(w http.ResponseWriter, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pods[name]
	if !ok {
		refuse(w, http.StatusNotFound, kubeapi.ReasonNotFound, "pods \""+name+"\" not found")
		return
	}
	s.deleteLocked(p)
	answer(w, http.StatusOK, p)
}

func (s *Server) deleteLocked(p *kubeapi.Pod) {
	if len(p.Metadata.Finalizers) == 0 {
		s.removeLocked(p)
		return
	}
	if p.Metadata.DeletionTimestamp == nil {
		now := time.Now().UTC()
		p.Metadata.DeletionTimestamp = &now
		s.bumpLocked(&p.Metadata)
	}
}

// Release removes the finalizers of the pod named name, as their owner does,
// and the pod with them where it is deleting.
func (s *Server) Release(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pods[name]
	if !ok {
		return
	}
	p.Metadata.Finalizers = nil
	if p.Metadata.DeletionTimestamp != nil {
		s.removeLocked(p)
		return
	}
	s.bumpLocked(&p.Metadata)
}

// removeLocked removes p and, as the garbage collector does, every Secret it
// owns.
func (s *Server) removeLocked(p *kubeapi.Pod) {
	delete(s.pods, p.Metadata.Name)
	for key, sec := range s.secrets {
		for _, ref := range sec.Metadata.OwnerReferences {
			if ref.UID == p.Metadata.UID {
				delete(s.secrets, key)
			}
		}
	}
	s.bumpLocked(&p.Metadata)
}

func (s *Server) listPods(w http.ResponseWriter, r *http.Request) {
	want := map[string]string{}
	for _, term := range strings.Split(r.URL.Query().Get("labelSelector"), ",") {
		if k, v, ok := strings.Cut(term, "="); ok {
			want[k] = v
		}
	}
	s.mu.Lock()
	items := []kubeapi.Pod{}
	for _, p := range s.pods {
		match := true
		for k, v := range want {
			match = match && p.Metadata.Labels[k] == v
		}
		if match {
			items = append(items, *p)
		}
	}
	s.mu.Unlock()
	answer(w, http.StatusOK, map[string]any{"metadata": map[string]any{}, "items": items})
}

// watchPod streams the watched pod's every change from the version asked,
// and its deletion.
func (s *Server) watchPod(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Query().Get("fieldSelector"), "metadata.name=")
	sent, _ := strconv.Atoi(r.URL.Query().Get("resourceVersion"))
	s.mu.Lock()
	s.watches++
	expired := s.expire > 0
	if expired {
		s.expire--
	}
	s.mu.Unlock()
	if expired {
		refuse(w, http.StatusGone, kubeapi.ReasonExpired, "too old resource version")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	enc := json.NewEncoder(w)
	for {
		s.mu.Lock()
		p, ok := s.pods[name]
		var snapshot kubeapi.Pod
		if ok {
			snapshot = *p
		}
		changed := s.changed
		s.mu.Unlock()
		if !ok {
			_ = enc.Encode(map[string]any{"type": "DELETED", "object": map[string]any{}})
			return
		}
		if rv, _ := strconv.Atoi(snapshot.Metadata.ResourceVersion); rv > sent {
			sent = rv
			if enc.Encode(map[string]any{"type": "MODIFIED", "object": snapshot}) != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		select {
		case <-changed:
		case <-r.Context().Done():
			return
		}
	}
}

// answerObject answers a copy of the object named name, taken under the lock.
func answerObject[T any](w http.ResponseWriter, s *Server, held map[string]*T, kind, name string) {
	s.mu.Lock()
	v, ok := held[name]
	var copied T
	if ok {
		copied = *v
	}
	s.mu.Unlock()
	if !ok {
		refuse(w, http.StatusNotFound, kubeapi.ReasonNotFound, kind+" \""+name+"\" not found")
		return
	}
	answer(w, http.StatusOK, copied)
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func refuse(w http.ResponseWriter, code int, reason, message string) {
	answer(w, code, map[string]any{"kind": "Status", "status": "Failure", "code": code, "reason": reason,
		"message": message})
}
