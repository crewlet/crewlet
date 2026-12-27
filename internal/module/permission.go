package module

// PermissionLevel is how much of one of an app's permissions an agent holds. The zero
// value is no access, and the document leaves such a one out.
type PermissionLevel string

// The two there are, least first.
const (
	PermissionRead  PermissionLevel = "read"
	PermissionWrite PermissionLevel = "write"
)

// Valid reports whether l is one of the two.
func (l PermissionLevel) Valid() bool { return l == PermissionRead || l == PermissionWrite }

// Label is what a person calls it: "Read-only", "Read and write", or "No access" for
// an absent one.
func (l PermissionLevel) Label() string {
	switch l {
	case PermissionRead:
		return "Read-only"
	case PermissionWrite:
		return "Read and write"
	default:
		return "No access"
	}
}

// Rank is its place: no access, read, write.
func (l PermissionLevel) Rank() int {
	switch l {
	case PermissionRead:
		return 1
	case PermissionWrite:
		return 2
	default:
		return 0
	}
}
