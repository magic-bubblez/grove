package child

import (
	"context"
	"sync"
)

// State decides how the hub reacts to what happens to a child.
type State string

const (
	Creating State = "creating" // from the request until the runner says ready
	Working  State = "working"  // from ready until the end
	Ended    State = "ended"    // finished, killed or crashed; never leaves this state
)

// Reasons for ending.
const (
	reasonFailed  = "could not be created"
	reasonCrashed = "connection lost"
	reasonKilled  = "killed"
)

// record is what the hub knows about one child. It stays after the child has
// ended, so a name is never used twice.
type record struct {
	token string

	// The manager's mutex guards these.
	state     State
	reason    string
	connected bool

	ready chan struct{} // closed when the state becomes Working
	ended chan struct{} // closed when the state becomes Ended

	// stopCreating interrupts Create if the child ends before it is ready.
	stopCreating context.CancelFunc

	// vm is held while the child's VM and folder are being made or removed, so
	// that nobody removes a VM that is still being cloned.
	vm sync.Mutex
}
