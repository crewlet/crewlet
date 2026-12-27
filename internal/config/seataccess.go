package config

import "strings"

// RefuseEngineWritten is the refusal of a write, by anybody but the engine,
// that changes a field only the engine writes ([EngineWrittenChanges]): a
// GitHub App's id, slug or installation, which the engine records after GitHub
// answers. Nil where the write changes none.
//
// A person or a model writing an app's record would point an agent at an app
// that is not its own, so the refusal names every path the write changed.
func RefuseEngineWritten(prior, next *Company) error {
	paths := EngineWrittenChanges(prior, next)
	if len(paths) == 0 {
		return nil
	}
	return fault(nil, ErrConflict, "%s %s written only by the engine, and no other writer "+
		"may change them; leave them as they are",
		strings.Join(paths, ", "), pluralAre(len(paths)))
}

func pluralAre(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}

// SeatAccessConnected reports whether the company connects kind's integration
// at all, which is the only place its seats' access means anything: Jira or
// Confluence for atlassian, and the integration's own block for every other
// kind, a connected module's among them.
func (c *Company) SeatAccessConnected(kind string) bool {
	if c == nil {
		return false
	}
	in := c.Integrations
	switch kind {
	case "gitlab":
		return in.GitLab != nil
	case "atlassian":
		return in.Jira != nil || in.Confluence != nil
	case "github":
		return in.GitHub != nil
	case "slack":
		return in.Slack != nil
	case "cloudflare":
		return in.Cloudflare != nil
	case "digitalocean":
		return in.DigitalOcean != nil
	case "scaleway":
		return in.Scaleway != nil
	case "aws":
		return in.AWS != nil
	case "google_cloud":
		return in.GoogleCloud.Started()
	case "ssh":
		return in.SSH != nil
	}
	return c.connects(kind) || isGrowthSeat(kind) && in.growthBlock(kind) != nil
}
