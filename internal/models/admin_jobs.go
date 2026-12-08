package models

import "time"

// Kinds of work the console's Jobs page lists.
const (
	AdminJobAvatarCheck  = "avatar-check"
	AdminJobContactCheck = "contact-check"
)

// States of a job on the Jobs page. Running and stopping jobs are still
// going; the rest are finished.
const (
	AdminJobRunning  = "running"
	AdminJobStopping = "stopping"
	AdminJobDone     = "done"
	AdminJobStopped  = "stopped"
	AdminJobFailed   = "failed"
)

// AdminJob is one piece of long-running work on the console's Jobs page.
// ForUserID and ForUsername are empty when the work is for everyone, and
// StartedBy when Gofer started it on its own schedule.
type AdminJob struct {
	ID          string    `json:"id"`
	Kind        string    `json:"kind"`
	ForUserID   string    `json:"for_user_id,omitempty"`
	ForUsername string    `json:"for_username,omitempty"`
	StartedBy   string    `json:"started_by,omitempty"`
	State       string    `json:"state"`
	Done        int       `json:"done"`
	Total       int       `json:"total"`
	Error       string    `json:"error,omitempty"`
	StartedAt   time.Time `json:"started_at"`
	FinishedAt  time.Time `json:"finished_at,omitzero"`
	CanStop     bool      `json:"can_stop"`
}

// Running reports whether the job is still going, stopping included.
func (j AdminJob) Running() bool {
	return j.State == AdminJobRunning || j.State == AdminJobStopping
}
