package api

import (
	"github.com/crewlet/crewlet/internal/api/knowledgeapi"
	"github.com/crewlet/crewlet/internal/engine"
)

// NewKnowledgeSurface is `/knowledge` over e: the knowledge base of the company it runs. One
// constructor, as [NewModuleSurface] is.
func NewKnowledgeSurface(e *engine.Engine) (*knowledgeapi.Service, error) {
	return knowledgeapi.New(knowledgeapi.Options{Base: e.KnowledgeBase, Skills: e.SkillSource, Clock: e.FleetTime()})
}
