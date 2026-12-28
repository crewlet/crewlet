package config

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
	case "atlassian":
		return in.Jira != nil || in.Confluence != nil
	case "slack":
		return in.Slack != nil
	case "google_cloud":
		return in.GoogleCloud.Started()
	case "ssh":
		return in.SSH != nil
	}
	return c.connects(kind) || isGrowthSeat(kind) && in.growthBlock(kind) != nil
}
