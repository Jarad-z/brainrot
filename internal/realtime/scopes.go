package realtime

import "github.com/google/uuid"

// Scope identifies a "room" of WebSocket subscribers. The Key() form is
// used as a map key in Hub.rooms; equal scopes must produce equal keys.
type Scope struct {
	Name string
	ID   uuid.UUID
}

func (s Scope) Key() string { return s.Name + ":" + s.ID.String() }

const (
	ScopeWorkspace = "workspace"
	ScopeProject   = "project"
	ScopeTask      = "task"
	ScopeUser      = "user"
)
