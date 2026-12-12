package handler

import (
	"context"
	"io/fs"
	"log"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// The health collector keeps one small row per person in the system
// database, so the console can list whose mail isn't working without
// opening everyone's store. It refreshes the oldest rows first, and people
// marked to refresh after something happened to their mail sooner. The
// marks stay in memory: nothing is written on each sync or request.
const (
	// healthInterval is how old a row gets before it's refreshed.
	healthInterval = 15 * time.Minute
	// healthStorageInterval is how often a person's files are measured:
	// their message files are walked one by one.
	healthStorageInterval = 24 * time.Hour
	// healthTick is how often the collector looks for rows to refresh.
	healthTick = time.Minute
	// healthWorkers stores are read at once, each for at most
	// healthReadLimit.
	healthWorkers   = 2
	healthReadLimit = 30 * time.Second
	// healthBatch rows are written in one transaction.
	healthBatch = 50
)

// healthState is the collector's: the people marked to refresh, and
// whether each account's sync failed when it last said.
type healthState struct {
	mu          sync.Mutex
	stale       map[string]bool
	syncFailing map[string]bool
	// now replaces time.Now, for tests.
	now func() time.Time
}

func (s *healthState) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// StartHealthCollector fills everyone's health row, then keeps the rows
// fresh until ctx ends.
func (h *Handler) StartHealthCollector(ctx context.Context) {
	if h.db == nil {
		return
	}
	h.watchHealthEvents(ctx)
	h.healthWorkers.Add(1)
	go func() {
		defer h.healthWorkers.Done()
		started := time.Now()
		if collected, err := h.collectDueHealth(ctx, true); err != nil {
			log.Printf("health: %v", err)
		} else if collected > 0 {
			log.Printf("health: checked %d people in %s", collected, time.Since(started).Round(time.Second))
		}
		ticker := time.NewTicker(healthTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if _, err := h.collectDueHealth(ctx, false); err != nil && ctx.Err() == nil {
				log.Printf("health: %v", err)
			}
		}
	}()
}

// watchHealthEvents marks people to refresh from the sync and send events
// until ctx ends.
func (h *Handler) watchHealthEvents(ctx context.Context) {
	if h.syncer == nil {
		return
	}
	subscription := h.syncer.Events().SubscribeFor(mail.SubscribeOptions{All: true,
		Types: []mail.EventType{mail.EventAccountSyncStatus, mail.EventSendResult}})
	h.healthWorkers.Add(1)
	go func() {
		defer h.healthWorkers.Done()
		defer subscription.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case <-subscription.Ready():
				for _, event := range subscription.Take() {
					h.healthEvent(ctx, event)
				}
			}
		}
	}()
}

// WaitHealthCollector waits for the collector to stop.
func (h *Handler) WaitHealthCollector() { h.healthWorkers.Wait() }

// markHealthStale has owner's health row refreshed at the collector's next
// look, within a minute. Use healthChanged, which finds the collector.
func (h *Handler) markHealthStale(owner string) {
	if owner == "" {
		return
	}
	state := &h.health
	state.mu.Lock()
	if state.stale == nil {
		state.stale = map[string]bool{}
	}
	state.stale[owner] = true
	state.mu.Unlock()
}

// healthChanged marks owner to refresh on the handler that keeps the
// rows: this one, or the one people's own stores were set up from.
func (h *Handler) healthChanged(owner string) {
	if h.healthMark != nil {
		h.healthMark(owner)
		return
	}
	h.markHealthStale(owner)
}

// healthAccountChanged marks the owner of the account with id to refresh.
func (h *Handler) healthAccountChanged(ctx context.Context, id string) {
	owner, err := h.healthAccountOwner(ctx, id)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("health: find the owner of account %s: %v", id, err)
		}
		return
	}
	h.healthChanged(owner)
}

// healthAccountOwner is the person the account with id belongs to, or ""
// when Gofer has no record of it.
func (h *Handler) healthAccountOwner(ctx context.Context, id string) (string, error) {
	if id == "" {
		return "", nil
	}
	if routing := h.healthRouting(); routing != nil {
		return routing.AccountOwner(ctx, id)
	}
	return h.db.GetAccountUserID(ctx, id)
}

// healthEvent marks the person an event is about when it changes what
// their row shows: an account's sync starts or stops failing, or mail
// couldn't be sent. A sync that goes on working or failing as before
// marks no one, so ordinary syncs cost nothing here.
func (h *Handler) healthEvent(ctx context.Context, event mail.Event) {
	switch event.Type {
	case mail.EventAccountSyncStatus:
		if event.AccountID == "" {
			return
		}
		status, _ := event.Payload["status"].(string)
		if status != "ok" && status != "error" {
			return
		}
		failing := status == "error"
		state := &h.health
		state.mu.Lock()
		if state.syncFailing == nil {
			state.syncFailing = map[string]bool{}
		}
		before, known := state.syncFailing[event.AccountID]
		state.syncFailing[event.AccountID] = failing
		state.mu.Unlock()
		// Since Gofer started, a sync that fails for the first time is
		// news; one that works is what the row most likely says already.
		if known && before == failing || !known && !failing {
			return
		}
	case mail.EventSendResult:
		if event.Status != storage.OutgoingSendFailed && event.Status != storage.OutgoingSendAmbiguous {
			return
		}
	default:
		return
	}
	if event.UserID != "" {
		h.healthChanged(event.UserID)
		return
	}
	h.healthAccountChanged(ctx, event.AccountID)
}

// collectDueHealth refreshes the rows that are missing, older than
// healthInterval or marked stale, oldest first, and says how many it
// refreshed. progress logs N/total after each batch, for the first fill.
//
// A run longer than one batch, such as the first fill after an upgrade,
// shows on the Jobs page while it runs.
func (h *Handler) collectDueHealth(ctx context.Context, progress bool) (done int, err error) {
	state := &h.health
	now := state.clock()
	people, err := h.db.ListAdminWebmailUsers(ctx)
	if err != nil {
		return 0, err
	}
	rows, err := h.db.ListUserHealth(ctx)
	if err != nil {
		return 0, err
	}
	state.mu.Lock()
	stale := state.stale
	state.stale = nil
	state.mu.Unlock()
	type due struct {
		owner string
		since time.Time
	}
	var queue []due
	for _, person := range people {
		row, ok := rows[person.ID]
		switch {
		case stale[person.ID]:
			// Marked people go first.
			queue = append(queue, due{person.ID, time.Time{}})
		case !ok || row.CollectedAt == nil:
			queue = append(queue, due{person.ID, time.Time{}})
		case now.Sub(*row.CollectedAt) >= healthInterval:
			queue = append(queue, due{person.ID, *row.CollectedAt})
		}
	}
	sort.SliceStable(queue, func(i, j int) bool { return queue[i].since.Before(queue[j].since) })
	jobID := ""
	if len(queue) > healthBatch {
		jobID = h.jobs.start(models.AdminJobHealthCheck, "", "", "", nil, true)
		h.jobs.progress(jobID, 0, len(queue))
		defer func() { h.jobs.finishBackground(ctx, jobID, err) }()
	}
	for start := 0; start < len(queue); start += healthBatch {
		if err := ctx.Err(); err != nil {
			return done, err
		}
		end := min(start+healthBatch, len(queue))
		batch := make([]storage.UserHealth, end-start)
		var wait sync.WaitGroup
		slots := make(chan struct{}, healthWorkers)
		for i, item := range queue[start:end] {
			wait.Add(1)
			slots <- struct{}{}
			go func() {
				defer wait.Done()
				defer func() { <-slots }()
				before, ok := rows[item.owner]
				if !ok {
					before = storage.UserHealth{UserID: item.owner}
				}
				batch[i] = h.collectHealth(ctx, before, now)
			}()
		}
		wait.Wait()
		if err := h.db.SaveUserHealth(ctx, batch); err != nil {
			return done, err
		}
		done = end
		h.jobs.progress(jobID, done, len(queue))
		if progress && len(queue) > healthBatch {
			log.Printf("health: checked %d/%d people", done, len(queue))
		}
	}
	return done, nil
}

// collectHealth reads one person's health, keeping before's sizes unless
// they're due to be measured again. A store that can't be read leaves
// before as it was, marked with when reading it failed: one failing store
// doesn't stop the others.
func (h *Handler) collectHealth(ctx context.Context, before storage.UserHealth, now time.Time) storage.UserHealth {
	readCtx, cancel := context.WithTimeout(ctx, healthReadLimit)
	defer cancel()
	owner := before.UserID
	var reading storage.UserHealthReading
	var err error
	routing := h.healthRouting()
	if routing != nil {
		reading, err = routing.ReadUserHealth(readCtx, owner)
	} else {
		reading, err = h.db.ReadUserHealth(readCtx, owner)
	}
	if err == nil && routing != nil {
		// The allowed mail lists apply where each person has a store.
		reading.Health.RefusedMailboxes, err = h.refusedMailboxes(readCtx, owner, reading.Mailboxes)
	}
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("health: read %s's store: %v", owner, err)
		}
		failed := before
		at := now
		failed.CollectFailedAt = &at
		return failed
	}
	health := reading.Health
	health.UserID = owner
	health.DBBytes, health.FileBytes, health.StorageAt = before.DBBytes, before.FileBytes, before.StorageAt
	// Sizes are measured once a day, or sooner when the accounts change.
	if before.StorageAt == nil || now.Sub(*before.StorageAt) >= healthStorageInterval || before.Accounts != health.Accounts {
		measured := now
		health.DBBytes, health.FileBytes, health.StorageAt = reading.DBBytes, h.accountFileBytes(readCtx, reading.AccountIDs), &measured
	}
	collected := now
	health.CollectedAt = &collected
	return health
}

// healthRouting is the access to people's own stores, or nil when everyone
// shares one database.
func (h *Handler) healthRouting() *storage.AccountRouting {
	if h.ownedMailbox != nil && h.ownedMailbox.userStorage != nil {
		return h.ownedMailbox.userStorage
	}
	return h.userStorage
}

// refusedMailboxes counts the mailboxes owner's allowed mail lists refuse.
func (h *Handler) refusedMailboxes(ctx context.Context, owner string, mailboxes []storage.AdminMailbox) (int, error) {
	if len(mailboxes) == 0 {
		return 0, nil
	}
	list, err := policy.MailAllowlistForUser(ctx, h.db, owner)
	if err != nil {
		return 0, err
	}
	refused := 0
	for _, mailbox := range mailboxes {
		if list.CheckMailboxTransports(mailbox.DiagnosticTransportAccount) != nil {
			refused++
		}
	}
	return refused, nil
}

// accountFileBytes adds up the files kept for the accounts with ids, in
// their folders of the blob store. A folder that isn't there counts 0.
func (h *Handler) accountFileBytes(ctx context.Context, ids []string) int64 {
	blobs := h.blobStore
	if h.ownedMailbox != nil && h.ownedMailbox.blobStore != nil {
		blobs = h.ownedMailbox.blobStore
	}
	if blobs == nil {
		return 0
	}
	var total int64
	for _, id := range ids {
		dir := blobs.AccountDir(id)
		if dir == "" {
			continue
		}
		_ = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
			// A folder or file removed while it's walked counts 0.
			if err != nil {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if entry.Type().IsRegular() {
				if info, err := entry.Info(); err == nil {
					total += info.Size()
				}
			}
			return nil
		})
	}
	return total
}
