package configapi

import (
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
)

// WithheldError is a write taking up a feature whatever runs the engine
// withholds at Path (ADR-0209): `409 feature_withheld`, naming the feature,
// the plan page to ask for it on, where the draft took it up, and, where one
// does, what a write may do instead (Hint).
type WithheldError struct {
	Path    config.Path
	Refused *coord.FeatureWithheldError
	Hint    string
}

func (e *WithheldError) Error() string {
	return fmt.Sprintf("configapi: %s takes up a withheld feature: %v", e.Path, e.Refused)
}

func (e *WithheldError) Unwrap() error { return e.Refused }

// WithheldUnreadError is a write taking up a feature this node cannot say is
// withheld, its record not read yet: refused `503 unavailable` rather than let
// past, nothing written.
type WithheldUnreadError struct {
	Feature coord.Feature
	Err     error
}

func (e *WithheldUnreadError) Error() string {
	return fmt.Sprintf("configapi: read whether %s is withheld: %v", e.Feature, e.Err)
}

func (e *WithheldUnreadError) Unwrap() error { return e.Err }

// withheldUse is one feature a draft takes up, where, and what a write may do
// instead.
type withheldUse struct {
	feature coord.Feature
	path    config.Path
	hint    string
}

// delegationHint is what a write refused for approvals may do instead: a
// write may narrow delegated decisions while on, and change them while off.
const delegationHint = "turn delegated decisions off in the same write to change their rules"

// admitWithheld refuses a draft that takes up, over prior, a feature whatever
// runs the engine withholds: turning delegated decisions on or changing them
// while on by more than narrowing them (approvals), and adding or changing a
// ceiling beneath the company's own (team budgets). Keeping either as prior
// holds it, narrowing it or giving it up is admitted. A feature this node
// cannot say about refuses the write.
func (s *Service) admitWithheld(company, prior *config.Company) error {
	if s.withheld == nil {
		return nil
	}
	var uses []withheldUse
	if config.DelegationTakenUp(company, prior) {
		uses = append(uses, withheldUse{coord.FeatureApprovals, config.Path{"delegated_decisions"},
			delegationHint})
	}
	if path, taken := config.SubCeilingTakenUp(company, prior); taken {
		uses = append(uses, withheldUse{coord.FeatureTeamBudgets, path, ""})
	}
	for _, use := range uses {
		err := s.withheld(use.feature)
		var refused *coord.FeatureWithheldError
		switch {
		case errors.As(err, &refused):
			return &WithheldError{Path: use.path, Refused: refused, Hint: use.hint}
		case err != nil:
			return &WithheldUnreadError{Feature: use.feature, Err: err}
		}
	}
	return nil
}
