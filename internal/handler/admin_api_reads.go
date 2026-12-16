package handler

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/buildinfo"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providerquota"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// What the admin API only reads: policies, which change only in the
// console for now, Activity, System health and Jobs. Each shows what the
// console's page of the same name shows the service account's role.

// adminAPIPolicy is a policy as the API lists it.
type adminAPIPolicy struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// Default is the policy everyone has, last in order.
	Default bool `json:"default"`
	// Priority orders the policies: a lower one wins over a higher one.
	Priority  int       `json:"priority"`
	Version   int64     `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// Settings are the keys of the settings it sets.
	Settings []string `json:"settings"`
	// Security says it sets a sign-in or mail security setting.
	Security bool `json:"security"`
	Groups   int  `json:"groups"`
	People   int  `json:"people"`
}

// adminAPIPolicyDetail is a policy with its values and who it's assigned
// to.
type adminAPIPolicyDetail struct {
	ID          string                     `json:"id"`
	Name        string                     `json:"name"`
	Description string                     `json:"description"`
	Default     bool                       `json:"default"`
	Priority    int                        `json:"priority"`
	Version     int64                      `json:"version"`
	CreatedAt   time.Time                  `json:"created_at"`
	UpdatedAt   time.Time                  `json:"updated_at"`
	Values      []adminAPIPolicyValue      `json:"values"`
	Assignments []adminAPIPolicyAssignment `json:"assignments"`
}

type adminAPIPolicyValue struct {
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
	// Locked: people can't change it for themselves.
	Locked bool `json:"locked"`
	// Enforced: no other policy can change it (the Default policy only).
	Enforced  bool      `json:"enforced"`
	UpdatedAt time.Time `json:"updated_at"`
}

type adminAPIPolicyAssignment struct {
	// Kind is "group" or "user".
	Kind       string    `json:"kind"`
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	AssignedAt time.Time `json:"assigned_at"`
}

func (h *Handler) handleAPIPolicies(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	fields := map[string]string{}
	page := adminAPIPageFrom(r, fields)
	if len(fields) > 0 {
		writeAdminAPIError(w, r, http.StatusBadRequest, string(admin.CodeInvalid), fields)
		return
	}
	policies, err := h.adminService().ListPolicies(r.Context(), actor)
	if err != nil {
		writeAdminAPIRefusal(w, r, adminAPIChange{doing: "list policies"}, err)
		return
	}
	list := adminAPIList[adminAPIPolicy]{Data: []adminAPIPolicy{}, Matching: len(policies)}
	for _, found := range policies[min(page.Offset, len(policies)):min(page.Offset+page.Limit, len(policies))] {
		list.Data = append(list.Data, adminAPIPolicy{
			ID: found.ID, Name: found.Name, Description: found.Description, Default: found.Default, Priority: found.Priority,
			Version: found.Version, CreatedAt: found.CreatedAt, UpdatedAt: found.UpdatedAt,
			Settings: append([]string{}, found.Keys...), Security: found.Security, Groups: found.Groups, People: found.People,
		})
	}
	if next := page.Offset + page.Limit; next < len(policies) {
		list.NextCursor = adminAPICursor(next)
	}
	writeAdminAPIJSON(w, http.StatusOK, list)
}

func (h *Handler) handleAPIPolicy(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	found, err := h.adminService().Policy(r.Context(), actor, r.PathValue("id"))
	if err != nil {
		if admin.CodeOf(err) == admin.CodeUnavailable {
			writeAdminAPIError(w, r, http.StatusNotFound, string(admin.CodeNotFound), nil)
			return
		}
		writeAdminAPIRefusal(w, r, adminAPIChange{doing: "read a policy"}, err)
		return
	}
	detail := adminAPIPolicyDetail{
		ID: found.Policy.ID, Name: found.Policy.Name, Description: found.Policy.Description, Default: found.Policy.Default,
		Priority: found.Policy.Priority, Version: found.Policy.Version, CreatedAt: found.Policy.CreatedAt, UpdatedAt: found.Policy.UpdatedAt,
		Values: make([]adminAPIPolicyValue, 0, len(found.Values)), Assignments: make([]adminAPIPolicyAssignment, 0, len(found.Assignments)),
	}
	for _, value := range found.Values {
		detail.Values = append(detail.Values, adminAPIPolicyValue{Key: value.Key, Value: value.JSON, Locked: value.Locked, Enforced: value.Enforced, UpdatedAt: value.UpdatedAt})
	}
	for _, assignment := range found.Assignments {
		detail.Assignments = append(detail.Assignments, adminAPIPolicyAssignment{
			Kind: string(assignment.Kind), ID: assignment.ID, Name: assignment.Name, AssignedAt: assignment.CreatedAt,
		})
	}
	writeAdminAPIJSON(w, http.StatusOK, map[string]any{"data": detail})
}

// adminAPIEvent is one record of the Activity log.
type adminAPIEvent struct {
	ID         string    `json:"id"`
	OccurredAt time.Time `json:"occurred_at"`
	// Action is what happened, such as "user.disabled".
	Action string `json:"action"`
	// Outcome is "success", or "denied" for a refused attempt.
	Outcome       string                  `json:"outcome"`
	Actor         adminAPIEventActor      `json:"actor"`
	Target        adminAPIEventTarget     `json:"target"`
	Changes       map[string]audit.Change `json:"changes"`
	Metadata      map[string]any          `json:"metadata"`
	UserAgent     string                  `json:"user_agent"`
	CorrelationID string                  `json:"correlation_id"`
}

type adminAPIEventActor struct {
	// Kind is "admin", "token", "operator" or "system".
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Label string `json:"label"`
	// TokenID names the API token a change was made with.
	TokenID string `json:"token_id,omitempty"`
}

type adminAPIEventTarget struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Label string `json:"label"`
}

// adminAPIEventCursor is the cursor for the Activity page that goes on
// from before, the log's own position.
func adminAPIEventCursor(before int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte("b:" + strconv.FormatInt(before, 10)))
}

func adminAPIEventCursorBefore(cursor string) (int64, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, false
	}
	value, found := strings.CutPrefix(string(raw), "b:")
	before, err := strconv.ParseInt(value, 10, 64)
	return before, found && err == nil && before > 0 && strconv.FormatInt(before, 10) == value
}

// handleAPIActivity lists the Activity log, newest first, with the
// filters the query names.
func (h *Handler) handleAPIActivity(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	query := r.URL.Query()
	locale := i18n.FromRequest(r)
	fields := map[string]string{}
	limit := adminAPIDefaultLimit
	if value := query.Get("limit"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 || parsed > adminAPIMaxLimit {
			fields["limit"] = i18n.Translate(locale, "admin.api.field.limit", "max", adminAPIMaxLimit)
		}
		limit = parsed
	}
	var before int64
	if value := query.Get("cursor"); value != "" {
		var ok bool
		if before, ok = adminAPIEventCursorBefore(value); !ok {
			fields["cursor"] = i18n.Translate(locale, "admin.api.field.cursor")
		}
	}
	filter := audit.Filter{
		ActorID: query.Get("actor"), TargetKind: query.Get("target_kind"), TargetID: query.Get("target"),
	}
	switch kind, action := query.Get("kind"), query.Get("action"); {
	case kind != "" && action != "":
		fields["kind"] = i18n.Translate(locale, "admin.api.field.kind_or_action")
	case kind != "" && !slices.Contains(views.AdminAuditKinds, kind):
		fields["kind"] = i18n.Translate(locale, "admin.api.field.kind", "kinds", strings.Join(views.AdminAuditKinds, ", "))
	case kind != "":
		filter.Action = kind + "."
	case action != "" && (strings.HasSuffix(action, ".") || !strings.Contains(action, ".")):
		fields["action"] = i18n.Translate(locale, "admin.api.field.action")
	default:
		filter.Action = action
	}
	switch outcome := audit.Outcome(query.Get("outcome")); outcome {
	case "", audit.OutcomeSuccess, audit.OutcomeDenied:
		filter.Outcome = outcome
	default:
		fields["outcome"] = i18n.Translate(locale, "admin.api.field.outcome")
	}
	for name, into := range map[string]*time.Time{"since": &filter.Since, "until": &filter.Until} {
		if value := query.Get(name); value != "" {
			parsed, err := time.Parse(time.RFC3339, value)
			if err != nil {
				fields[name] = i18n.Translate(locale, "admin.api.field.time")
			}
			*into = parsed.UTC()
		}
	}
	if len(fields) > 0 {
		writeAdminAPIError(w, r, http.StatusBadRequest, string(admin.CodeInvalid), fields)
		return
	}
	page, err := h.auth.ListAdministrationEvents(r.Context(), actor.UserID, actor.SessionID, filter, before, limit)
	if err != nil {
		writeAdminAPIRefusal(w, r, adminAPIChange{doing: "list Activity"}, err)
		return
	}
	list := struct {
		Data       []adminAPIEvent `json:"data"`
		NextCursor string          `json:"next_cursor,omitempty"`
	}{Data: make([]adminAPIEvent, 0, len(page.Records))}
	// Activity stores what a change set and noted as {} when there's
	// nothing, so neither comes back null.
	for _, record := range page.Records {
		event := adminAPIEvent{
			ID: record.ID, OccurredAt: record.OccurredAt, Action: record.Action, Outcome: string(record.Outcome),
			Actor:   adminAPIEventActor{Kind: string(record.Actor.Kind), ID: record.Actor.ID, Label: record.Actor.Label, TokenID: record.Actor.TokenID},
			Target:  adminAPIEventTarget{Kind: record.Target.Kind, ID: record.Target.ID, Label: record.Target.Label},
			Changes: record.Changes, Metadata: record.Metadata, UserAgent: record.Client.UserAgent, CorrelationID: record.CorrelationID,
		}
		list.Data = append(list.Data, event)
	}
	if page.Next > 0 {
		list.NextCursor = adminAPIEventCursor(page.Next)
	}
	writeAdminAPIJSON(w, http.StatusOK, list)
}

// adminAPIHealth is what the System health page shows, without where
// Gofer keeps its files.
type adminAPIHealth struct {
	ReadAt  time.Time           `json:"read_at"`
	People  adminAPIHealthCount `json:"people"`
	Mail    adminAPIHealthMail  `json:"mail"`
	Storage adminAPIStorage     `json:"storage"`
	Version adminAPIVersion     `json:"version"`
	// Capacity is the background mail work against its limits; null
	// when Gofer doesn't run people's mail itself.
	Capacity *adminAPICapacity `json:"capacity"`
	// MailServersCoolingDown are servers that refused too many sign-ins,
	// which Gofer waits for.
	MailServersCoolingDown []adminAPICooldown `json:"mail_servers_cooling_down"`
	GmailPaused            adminAPIGmailPause `json:"gmail_paused"`
}

type adminAPIHealthCount struct {
	Total int `json:"total"`
	// NotChecked have no health snapshot yet; CheckFailing are those whose
	// data couldn't be read the last time.
	NotChecked   int        `json:"not_checked"`
	CheckFailing int        `json:"check_failing"`
	OldestCheck  *time.Time `json:"oldest_check_at"`
}

type adminAPIHealthMail struct {
	Accounts              int `json:"accounts"`
	AccountsFailing       int `json:"accounts_failing"`
	PeopleFailing         int `json:"people_failing"`
	RefusedMailboxes      int `json:"refused_mailboxes"`
	OutgoingPending       int `json:"outgoing_pending"`
	OutgoingFailed        int `json:"outgoing_failed"`
	PeopleOutgoingFailing int `json:"people_outgoing_failing"`
	OperationsPending     int `json:"operations_pending"`
	OperationsFailed      int `json:"operations_failed"`
	PeopleOperationsFail  int `json:"people_operations_failing"`
	ContactSyncErrors     int `json:"contact_sync_errors"`
	PeopleContactsFailing int `json:"people_contacts_failing"`
}

type adminAPIStorage struct {
	SystemDatabaseBytes int64      `json:"system_database_bytes"`
	PeopleDatabaseBytes int64      `json:"people_database_bytes"`
	MessageFileBytes    int64      `json:"message_file_bytes"`
	MeasuredAt          *time.Time `json:"measured_at"`
	SchemaVersion       int        `json:"schema_version"`
}

type adminAPIVersion struct {
	// Version is the release, "" for a build from source.
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	GoVersion string `json:"go_version"`
}

type adminAPICapacity struct {
	Workers        int                  `json:"workers"`
	WorkersBusy    int                  `json:"workers_busy"`
	Waiting        int                  `json:"waiting"`
	PerServerLimit int                  `json:"per_server_limit"`
	SyncServers    []adminAPIServerLoad `json:"sync_servers"`
	IdleHeld       int                  `json:"idle_held"`
	IdleLimit      int                  `json:"idle_limit"`
	IdleServers    []adminAPIServerLoad `json:"idle_servers"`
}

type adminAPIServerLoad struct {
	Host    string `json:"host"`
	Busy    int    `json:"busy"`
	Waiting int    `json:"waiting"`
}

type adminAPICooldown struct {
	Host      string    `json:"host"`
	Mailboxes int       `json:"mailboxes"`
	Until     time.Time `json:"until"`
}

type adminAPIGmailPause struct {
	Mailboxes int        `json:"mailboxes"`
	Until     *time.Time `json:"until"`
}

func (h *Handler) handleAPIHealth(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	summary, err := h.db.SummarizeUserHealth(r.Context())
	if err != nil {
		adminAPIInternal(w, r, "read system health", err)
		return
	}
	build := buildinfo.Get()
	health := adminAPIHealth{
		ReadAt: time.Now().UTC(),
		People: adminAPIHealthCount{Total: summary.People, NotChecked: summary.NotChecked, CheckFailing: summary.CollectFailing, OldestCheck: summary.OldestCollectedAt},
		Mail: adminAPIHealthMail{
			Accounts: summary.Accounts, AccountsFailing: summary.AccountsFailing, PeopleFailing: summary.PeopleFailing,
			RefusedMailboxes: summary.RefusedMailboxes, OutgoingPending: summary.OutgoingPending, OutgoingFailed: summary.OutgoingFailed,
			PeopleOutgoingFailing: summary.PeopleOutgoingFailing, OperationsPending: summary.MailOpsPending, OperationsFailed: summary.MailOpsFailed,
			PeopleOperationsFail: summary.PeopleMailOpsFailing, ContactSyncErrors: summary.ContactSyncErrors, PeopleContactsFailing: summary.PeopleContactsFailing,
		},
		Storage: adminAPIStorage{
			SystemDatabaseBytes: storage.DatabaseFileBytes(h.storageLocation.SystemDatabase), PeopleDatabaseBytes: summary.DBBytes,
			MessageFileBytes: summary.FileBytes, MeasuredAt: summary.OldestStorageAt, SchemaVersion: storage.CurrentSchemaVersion,
		},
		Version:                adminAPIVersion{Version: build.Version, Commit: build.Commit, GoVersion: build.GoVersion},
		MailServersCoolingDown: []adminAPICooldown{},
	}
	if h.ownedMailbox != nil && h.ownedMailbox.userIMAP != nil {
		capacity := adminSystemCapacity(h.ownedMailbox.userIMAP.Capacity())
		loads := func(servers []views.AdminSystemServer) []adminAPIServerLoad {
			out := []adminAPIServerLoad{}
			for _, server := range servers {
				out = append(out, adminAPIServerLoad{Host: server.Host, Busy: server.Busy, Waiting: server.Waiting})
			}
			return out
		}
		health.Capacity = &adminAPICapacity{
			Workers: capacity.Workers, WorkersBusy: capacity.WorkersBusy, Waiting: capacity.Waiting, PerServerLimit: capacity.PerServerLimit,
			SyncServers: loads(capacity.SyncServers), IdleHeld: capacity.IdleHeld, IdleLimit: capacity.IdleLimit, IdleServers: loads(capacity.IdleServers),
		}
	}
	for _, server := range imap.LoginCooldowns() {
		health.MailServersCoolingDown = append(health.MailServersCoolingDown, adminAPICooldown{Host: server.Host, Mailboxes: server.Mailboxes, Until: server.Until})
	}
	paused := providerquota.GmailPaused()
	health.GmailPaused.Mailboxes = paused.Mailboxes
	if paused.Mailboxes > 0 && !paused.Until.IsZero() {
		until := paused.Until
		health.GmailPaused.Until = &until
	}
	writeAdminAPIJSON(w, http.StatusOK, map[string]any{"data": health})
}

// adminAPIJob is one of the jobs on the Jobs page.
type adminAPIJob struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	// Action is the change a change to many people makes, such as
	// "add-to-group".
	Action string `json:"action,omitempty"`
	// State is "running", "stopping", "paused", "done", "failed" or
	// "stopped".
	State       string     `json:"state"`
	Done        int        `json:"done"`
	Total       int        `json:"total"`
	Error       string     `json:"error,omitempty"`
	ForUserID   string     `json:"for_user_id,omitempty"`
	ForUsername string     `json:"for_username,omitempty"`
	StartedBy   string     `json:"started_by,omitempty"`
	StartedAt   time.Time  `json:"started_at"`
	FinishedAt  *time.Time `json:"finished_at"`
}

func adminAPIJobFrom(job models.AdminJob) adminAPIJob {
	out := adminAPIJob{
		ID: job.ID, Kind: job.Kind, Action: job.Action, State: job.State, Done: job.Done, Total: job.Total, Error: job.Error,
		ForUserID: job.ForUserID, ForUsername: job.ForUsername, StartedBy: job.StartedBy, StartedAt: job.StartedAt,
	}
	if !job.FinishedAt.IsZero() {
		finished := job.FinishedAt
		out.FinishedAt = &finished
	}
	return out
}

// handleAPIJobs lists the Jobs page, newest first, a page at a time. The
// list lives in memory and new jobs come in on top, so a job that starts
// between two pages pushes one down into the next: a script may see a
// job twice, never miss one.
func (h *Handler) handleAPIJobs(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	fields := map[string]string{}
	page := adminAPIPageFrom(r, fields)
	if len(fields) > 0 {
		writeAdminAPIError(w, r, http.StatusBadRequest, string(admin.CodeInvalid), fields)
		return
	}
	jobs := h.adminJobsAll(r.Context())
	list := adminAPIList[adminAPIJob]{Data: []adminAPIJob{}, Matching: len(jobs)}
	for _, job := range jobs[min(page.Offset, len(jobs)):min(page.Offset+page.Limit, len(jobs))] {
		list.Data = append(list.Data, adminAPIJobFrom(job))
	}
	if next := page.Offset + page.Limit; next < len(jobs) {
		list.NextCursor = adminAPICursor(next)
	}
	writeAdminAPIJSON(w, http.StatusOK, list)
}

// adminAPIJobResult is what a finished change to many people did.
type adminAPIJobResult struct {
	Changed int                  `json:"changed"`
	LeftOut []adminAPIJobLeftOut `json:"left_out"`
}

type adminAPIJobLeftOut struct {
	ID       string `json:"id"`
	Username string `json:"username,omitempty"`
	// Reason says why, such as "unchanged" or "stopped".
	Reason string `json:"reason"`
}

// handleAPIJob shows one job: any job, to a role that sees the Jobs page,
// and the service account's own changes to many people, with what they
// did once they're done, to any role.
func (h *Handler) handleAPIJob(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	id := r.PathValue("id")
	job, result, own := h.jobs.bulkFor(id, actor.UserID)
	if !own {
		// Someone else's job is the Jobs page's, for the roles that see it.
		if _, err := h.auth.CheckAdministratorPermission(r.Context(), actor.UserID, "", authz.DiagnosticsRead); err != nil {
			writeAdminAPIRefusal(w, r, adminAPIChange{doing: "read a job"}, err)
			return
		}
		jobs := h.adminJobsAll(r.Context())
		found := slices.IndexFunc(jobs, func(job models.AdminJob) bool { return job.ID == id })
		if found < 0 {
			writeAdminAPIError(w, r, http.StatusNotFound, string(admin.CodeNotFound), nil)
			return
		}
		job = jobs[found]
	}
	answer := map[string]any{"data": adminAPIJobFrom(job)}
	if result != nil {
		done := adminAPIJobResult{Changed: len(result.Change), LeftOut: []adminAPIJobLeftOut{}}
		for _, person := range result.LeftOut {
			done.LeftOut = append(done.LeftOut, adminAPIJobLeftOut{ID: person.ID, Username: person.Username, Reason: person.Reason})
		}
		answer["result"] = done
	}
	writeAdminAPIJSON(w, http.StatusOK, answer)
}
