package models

import "time"

// Kinds of work the console's Jobs page lists.
const (
	AdminJobAvatarCheck  = "avatar-check"
	AdminJobContactCheck = "contact-check"
	// A person's mail export, import or transfer, from Settings.
	AdminJobMailExport   = "mail-export"
	AdminJobMailImport   = "mail-import"
	AdminJobMailTransfer = "mail-transfer"
	// A change to many people from the Users page, too many for one step.
	AdminJobBulkChange = "bulk-change"
	// Checks Gofer runs on its own: everyone's mail and storage for the
	// Users list, and which mailboxes the allowed mail lists refuse.
	AdminJobHealthCheck  = "health-check"
	AdminJobRefusalCheck = "refusal-check"
	// Downloading an account's mail to keep it on the server, as its level
	// asks.
	AdminJobKeepMail = "keep-mail"
)

// States of a job on the Jobs page. Running, stopping and paused jobs are
// not finished; the rest are. Only a person's mail jobs pause, on an error
// they can continue after.
const (
	AdminJobRunning  = "running"
	AdminJobStopping = "stopping"
	AdminJobPaused   = "paused"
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
	// Action is the change a bulk change makes, such as "disable".
	Action string `json:"action,omitempty"`
	// StartedByID is the administrator who started a bulk change, who
	// alone sees its result.
	StartedByID string `json:"-"`
}

// Running reports whether the job is not finished yet: running, stopping
// or paused.
func (j AdminJob) Running() bool {
	return j.State == AdminJobRunning || j.State == AdminJobStopping || j.State == AdminJobPaused
}
