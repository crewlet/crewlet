package gitlettest_test

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
)

// A SETUP PUSH RIDES OUT A NODE ANSWERING 503: a stalled broker or a node
// behind refuses the push for a moment, and a case whose claim is not the push
// pushes again rather than failing on the runner's load; PushOnce answers the
// first refusal. The tip lands once.
//
// Mutation: return the first answer — the push fails on the 503.
func TestASetupPushRidesOutANodeAnswering503(t *testing.T) {
	t.Parallel()
	f := gitlettest.SoloNode(t, gitlettest.SoloOptions{})
	f.Declare(t, gitlet.Declared{Name: gitlettest.RepoName, Settings: gitlettest.Settings()})
	p := gitlettest.NewPerson(t, f, "ceo")
	work := p.Init()
	head := p.Commit(work, map[string]string{"f": "1\n"}, "one")

	node, err := url.Parse(f.Nodes()[0].URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(node) }}
	var refused atomic.Int32
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && refused.Load() < 2 {
			refused.Add(1)
			http.Error(w, "the code log's barrier was not confirmed", http.StatusServiceUnavailable)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)

	if once := p.PushOnce(t.Context(), work, front.URL+"/git/"+gitlettest.RepoName, "main"); once.Err == nil {
		t.Fatalf("a single push through a node answering 503 landed: %s", once)
	}
	res := p.Push(t.Context(), work, front.URL+"/git/"+gitlettest.RepoName, "main")
	if res.Err != nil {
		t.Fatalf("a push through a node that answered 503 twice: %s", res)
	}
	if n := refused.Load(); n != 2 {
		t.Errorf("the node refused %d pushes, want the two it was set to: one to the single push, one to the setup push", n)
	}
	if got := p.Git().Run(t, work, "ls-remote", f.Nodes()[0].URL()+"/git/"+gitlettest.RepoName,
		"refs/heads/main"); len(got) < len(head) || got[:len(head)] != head {
		t.Errorf("the node's main is %q, want %s", got, head)
	}
}
