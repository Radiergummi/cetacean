package cache

// Transition is one value a change moved. From is empty on a create, and
// where the value before was never seen.
type Transition struct {
	Field string `json:"field"`
	From  string `json:"from,omitempty"`
	To    string `json:"to"`
}

// The fields a transition can name, in the order an entry lists them.
const (
	TransitionState        = "state"
	TransitionAvailability = "availability"
	TransitionUpdateState  = "update_state"
	TransitionReplicas     = "replicas"
	TransitionImage        = "image"
)
