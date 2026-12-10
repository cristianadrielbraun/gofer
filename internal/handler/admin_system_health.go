package handler

import (
	"log"
	"net/http"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/buildinfo"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/providerquota"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// handleAdminSystemHealth shows how the server is doing: totals from the
// health snapshots, background mail work against its limits, mail servers
// holding Gofer back, storage and version. It reads one query, counters in
// memory and a few file sizes; it never opens a person's store, and it
// reads once, when the page opens.
func (h *Handler) handleAdminSystemHealth(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.auth == nil || !h.auth.IsEnabled() {
		http.NotFound(w, r)
		return
	}
	summary, err := h.db.SummarizeUserHealth(ctx)
	if err != nil {
		log.Printf("system health: %v", err)
		http.Error(w, i18n.T(ctx, "server.error.failed_to_load_system_health"), http.StatusInternalServerError)
		return
	}
	data := views.AdminSystemHealthData{
		ReadAt:         time.Now(),
		Health:         summary,
		OperationsHref: views.AdminOperationsPath,
		Build:          buildinfo.Get(),
		Storage: views.AdminSystemStorage{
			SystemDatabaseBytes: storage.DatabaseFileBytes(h.storageLocation.SystemDatabase),
			SystemDatabase:      h.storageLocation.SystemDatabase,
			PeopleDatabases:     h.storageLocation.PeopleDatabases,
			MessageFiles:        h.storageLocation.MessageFiles,
			SchemaVersion:       storage.CurrentSchemaVersion,
		},
	}
	if views.AdminCan(ctx, authz.UsersRead) {
		data.UsersFailingHref = views.AdminUsersQuery{Attention: string(auth.AdministratorUserAttentionSyncFailing)}.Path(1)
		data.UsersRefusedHref = views.AdminUsersQuery{Attention: string(auth.AdministratorUserAttentionMailRefused)}.Path(1)
		data.UsersNotSentHref = views.AdminUsersQuery{Attention: string(auth.AdministratorUserAttentionMailNotSent)}.Path(1)
	}
	// Background mail work and its limits are managed mode's.
	if h.ownedMailbox != nil && h.ownedMailbox.userIMAP != nil {
		capacity := adminSystemCapacity(h.ownedMailbox.userIMAP.Capacity())
		data.Capacity = &capacity
	}
	for _, server := range imap.LoginCooldowns() {
		data.LoginCooldowns = append(data.LoginCooldowns, views.AdminSystemCooldown{Host: server.Host, Mailboxes: server.Mailboxes, Until: server.Until})
	}
	paused := providerquota.GmailPaused()
	data.GmailPaused, data.GmailPausedUntil = paused.Mailboxes, paused.Until

	h.renderAdminPage(w, r, http.StatusOK, views.AdminShellPage{
		Section: views.AdminSectionSystemHealth,
		Content: views.AdminSystemHealthPage(data),
	})
}

// handleAdminSystemHealthUpdateCheck asks GitHub whether a newer Gofer
// exists, when the administrator presses the button, as the About tab does.
func (h *Handler) handleAdminSystemHealthUpdateCheck(w http.ResponseWriter, r *http.Request) {
	renderUpdateCheck(w, r, views.AdminSystemHealthUpdateCheckPath)
}

func adminSystemCapacity(capacity mail.UserIMAPCapacity) views.AdminSystemCapacity {
	servers := func(loads []mail.ServerLoad) []views.AdminSystemServer {
		var out []views.AdminSystemServer
		for _, load := range loads {
			out = append(out, views.AdminSystemServer{Host: load.Host, Busy: load.Busy, Waiting: load.Waiting})
		}
		return out
	}
	return views.AdminSystemCapacity{
		Started: capacity.Started, Workers: capacity.Workers, WorkersBusy: capacity.WorkersBusy, Waiting: capacity.Waiting,
		PerServerLimit: capacity.PerServerLimit, SyncServers: servers(capacity.SyncServers),
		IdleHeld: capacity.IdleHeld, IdleLimit: capacity.IdleLimit, IdlePerServerLimit: capacity.IdlePerServerLimit, IdleServers: servers(capacity.IdleServers),
	}
}
