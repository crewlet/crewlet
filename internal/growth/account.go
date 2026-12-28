package growth

// Account is the vendor account a held call acts on.
type Account struct {
	Kind string `json:"product"`
	// Connection is the block's connection that reaches it.
	Connection string `json:"connection,omitempty"`
	ID         string `json:"account"`
	// Name is the vendor's name for it, somebody's words.
	Name     string `json:"account_name" untrusted:"name"`
	Currency string `json:"currency,omitempty"`
	TimeZone string `json:"time_zone,omitempty"`
}
