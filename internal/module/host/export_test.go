package host

// The programs of the package's own cases, for those that ask one as the engine does.
type Step = step

var (
	Built = built
	Say   = say
	Hear  = hear
)

// Programs is the folder they are compiled into.
func Programs() string { return programs }

// Shipped is wasm as module's program.
func Shipped(module string, wasm []byte) Program { return shipped(module, wasm) }
