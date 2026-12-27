package daemon

import "time"

type SessionState string

const (
	StateRunning SessionState = "running"
	StateStopped SessionState = "stopped"
)

type SessionMeta struct {
	Name      string           `json:"name"`
	Command   string           `json:"command"`
	PID       int              `json:"pid"`
	State     SessionState     `json:"state"`
	CreatedAt time.Time        `json:"created_at"`
	StoppedAt *time.Time       `json:"stopped_at,omitempty"`
	ExitCode  *int             `json:"exit_code,omitempty"`
	ReadPos   int64            `json:"read_pos"`
	Cursors   map[string]int64 `json:"cursors,omitempty"`
	Cols      int              `json:"cols"`
	Rows      int              `json:"rows"`
	TUIMode   bool             `json:"tui_mode,omitempty"`
}

type OutputStorage interface {
	Append(session string, data []byte) error
	ReadFrom(session string, offset int64) ([]byte, error)
	ReadAll(session string) ([]byte, error)
	// Size counts all output since the last Clear. Offsets use the same count, also after a full buffer drops its start.
	Size(session string) (int64, error)
	// Buffered counts the output that is still kept.
	Buffered(session string) (int64, error)
	Clear(session string) error

	Create(session string, meta *SessionMeta) error
	Delete(session string) error
	Exists(session string) bool

	LoadMeta(session string) (*SessionMeta, error)
	SaveMeta(session string, meta *SessionMeta) error
	UpdateMeta(session string, fn func(meta *SessionMeta)) error
	ListSessions() ([]string, error)
}
