package config

// SeatAccessConnected reports whether the company connects kind's integration
// at all, which is the only place its seats' access means anything.
func (c *Company) SeatAccessConnected(kind string) bool { return c != nil && c.connected(kind) }

// SeatAccessProvisioned reports whether the engine sets up agents' access at
// kind for this company: every connected module, and ssh while its block is on.
func (c *Company) SeatAccessProvisioned(kind string) bool {
	if c == nil {
		return false
	}
	if kind == "ssh" {
		return c.Integrations.SSH != nil && c.Integrations.SSH.Enabled && c.Integrations.SSH.Provisioning != nil
	}
	return c.connects(kind)
}
