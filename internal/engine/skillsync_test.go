package engine_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// CONNECTING THE KNOWLEDGE BASE BY AN APPLY LOADS ITS SKILLS, AND DISCONNECTING
// IT RETIRES THEM, with no restart: otherwise a disconnected wiki's guidance
// is served for the process's life, under a credential the revision revoked.
func TestConnectingTheKnowledgeBaseLoadsItsSkillsAndDisconnectingRetiresThem(t *testing.T) {
	t.Parallel()
	e := newEngine(t, engine.WithShelf(engine.Options{},
		ask.WikiPage{ID: "7", Space: "TS", Title: "Deploying", Version: "3", Text: engine.SkillPage + "Tag the release."}))
	if err := e.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if e.Skills().Len() != 0 {
		t.Fatal("a company with no knowledge base has skills")
	}

	connected, err := config.ParseCompanyDocument([]byte(companyDoc + moduletest.Installed + engine.ItsWiki))
	if err != nil {
		t.Fatal(err)
	}
	if err := connected.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Shelf}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.Apply(t.Context(), connected, time.Now()); err != nil {
		t.Fatalf("Apply with the wiki: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, ok := e.Skills().Get("deploy"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("connecting the knowledge base loaded no skills: the apply " +
				"never walked the skills space")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// DISCONNECTED: the revision names another backend, so the wiki's skills
	// go with the apply.
	if _, _, err := e.Apply(t.Context(), parsedCompany(t, companyDoc), time.Now()); err != nil {
		t.Fatalf("Apply without the wiki: %v", err)
	}
	if got := e.Skills().Len(); got != 0 {
		t.Fatalf("a disconnected knowledge base left %d skill(s) registered", got)
	}
}
