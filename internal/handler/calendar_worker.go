package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

const calendarSourceTimeout = 90 * time.Second

type calendarSyncRun struct {
	start, end time.Time
	done       chan struct{}
	count      int
	err        error
}

// StartCalendarSync is independent of the active browser tab and mail sync.
// The persistent due time uses each owner's existing sync interval.
func (h *Handler) StartCalendarSync(ctx context.Context) {
	h.calendarWorkerOnce.Do(func() {
		go func() {
			h.runCalendarTicks(ctx, time.Now())
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case now := <-ticker.C:
					_ = calendarStep("calendar reminders", func() error { h.runCalendarReminderTick(ctx, now); return nil })
					h.runCalendarTicks(ctx, now)
				}
			}
		}()
	})
}

// runCalendarTicks does the calendars' background work once. One kind of work
// going wrong doesn't keep the others from running.
func (h *Handler) runCalendarTicks(ctx context.Context, now time.Time) {
	for _, tick := range []struct {
		what string
		run  func(context.Context)
	}{
		{"calendar sync", func(ctx context.Context) { h.runCalendarSyncTick(ctx, now) }},
		{"calendar incoming replies", h.runCalendarIncomingTick},
		{"calendar invitations from email", h.runCalendarInvitationTick},
		{"calendar Meet draft cleanup", h.runCalendarMeetDraftCleanupTick},
		{"calendar Teams draft cleanup", h.runCalendarTeamsDraftCleanupTick},
	} {
		_ = calendarStep(tick.what, func() error { tick.run(ctx); return nil })
	}
}

func (h *Handler) calendarSyncInterval(ctx context.Context, userID string) time.Duration {
	minutes := h.syncMinutes(ctx, userID, h.db.GetSyncInterval(ctx, userID))
	if minutes < 1 {
		minutes = 5
	}
	return time.Duration(minutes) * time.Minute
}

// calendarSourceInterval is how long a calendar waits for its next refresh:
// a subscription its own interval, others the owner's sync interval.
func (h *Handler) calendarSourceInterval(ctx context.Context, source storage.CalendarSource) time.Duration {
	if source.Provider == storage.CalendarSourceProviderICS && source.RefreshMinutes > 0 {
		return time.Duration(source.RefreshMinutes) * time.Minute
	}
	return h.calendarSyncInterval(ctx, source.UserID)
}

// calendarBackgroundWindow is the span kept up to date without anyone
// looking: last month through three months ahead, plus the six days a month
// grid can show of its neighbours on either side, so the window covers those
// grids whatever day the owner's weeks start on.
func calendarBackgroundWindow(now time.Time, location *time.Location) (time.Time, time.Time) {
	now = now.In(location)
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, location)
	return month.AddDate(0, -1, -6), month.AddDate(0, 4, 6)
}

// calendarSyncJob is a calendar to download, or with check, to ask first
// whether it changed since mark.
type calendarSyncJob struct {
	source storage.CalendarSource
	check  bool
	mark   calendarChangeMark
}

func (h *Handler) runCalendarSyncTick(ctx context.Context, now time.Time) {
	sources, err := h.db.ListInstanceCalendarSyncSources(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("calendar sync: list sources: %v", err)
		}
		return
	}
	// A calendar due for its refresh is downloaded; one of someone who has
	// Gofer open is asked every minute whether it changed in between, and
	// downloaded if it did.
	jobs := make(chan calendarSyncJob)
	var workers sync.WaitGroup
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for job := range jobs {
				_ = calendarStep("calendar sync "+job.source.ID, func() error {
					h.runCalendarSyncJob(ctx, job, now)
					return nil
				})
			}
		}()
	}
	owners := map[string][]storage.CalendarSource{}
	for _, source := range sources {
		owners[source.UserID] = append(owners[source.UserID], source)
	}
	for owner, selected := range owners {
		h.calendarChanges.forget(owner, selected)
	}
send:
	for _, source := range sources {
		if source.SyncPaused {
			continue
		}
		next := calendarSyncJob{source: source}
		if source.NextAttemptAt != nil && source.NextAttemptAt.After(now) {
			mark, known := h.calendarChanges.get(source)
			if !h.syncer.UserActive(source.UserID) || !calendarChangeDue(source, mark, known, now) {
				continue
			}
			next.check, next.mark = true, mark
		}
		select {
		case <-ctx.Done():
			break send
		case jobs <- next:
		}
	}
	close(jobs)
	workers.Wait()
}

// runCalendarSyncJob refreshes one calendar, and its account's list of
// calendars when that is due.
func (h *Handler) runCalendarSyncJob(ctx context.Context, job calendarSyncJob, now time.Time) {
	source := job.source
	settings := h.db.GetUISettings(ctx, source.UserID)
	start, end := calendarBackgroundWindow(now, viewsCalendarLocation(settings))
	credentials := make(map[string]calendarCredentials)
	var err error
	if job.check {
		var changed bool
		changed, err = h.calendarSourceChanged(ctx, source, job.mark, credentials)
		h.calendarChanges.checked(source, time.Now())
		if err != nil && ctx.Err() == nil {
			log.Printf("calendar check %s: %v", source.ID, err)
		}
		if err == nil && !changed {
			return
		}
	}
	if err == nil {
		if _, err = h.syncCalendarSource(ctx, source, start, end, !job.check, credentials); err != nil && ctx.Err() == nil {
			log.Printf("calendar sync %s: %v", source.ID, err)
		}
	}
	if ctx.Err() == nil && source.Provider != storage.CalendarSourceProviderICS && h.calendarListDue(source.AccountID, time.Now(), calendarSourceGone(err)) {
		if err := h.refreshCalendarList(ctx, source, credentials); err != nil && ctx.Err() == nil {
			log.Printf("calendar list %s: %v", source.AccountID, err)
		}
	}
}

// Single-flight per owned source: matching reads join, different windows wait,
// and scheduled reads skip active work. No provider or cache writes overlap.
func (h *Handler) syncCalendarSource(ctx context.Context, source storage.CalendarSource, start, end time.Time, scheduled bool, credentials map[string]calendarCredentials) (int, error) {
	if paused, err := h.calendarSubscriptionPaused(ctx, source); paused || err != nil {
		return 0, err
	}
	key := source.UserID + "\x00" + source.ID
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		h.calendarSyncMu.Lock()
		if h.calendarSyncRunning == nil {
			h.calendarSyncRunning = make(map[string]*calendarSyncRun)
		}
		if active := h.calendarSyncRunning[key]; active != nil {
			h.calendarSyncMu.Unlock()
			if scheduled {
				return 0, nil
			}
			select {
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-active.done:
				if !active.start.After(start) && !active.end.Before(end) && !errors.Is(active.err, context.Canceled) {
					return active.count, active.err
				}
				continue
			}
		}
		if scheduled {
			// Recheck after queueing: a manual refresh may have just completed.
			latest, err := h.db.ListSelectedCalendarSources(ctx, source.UserID)
			if err != nil {
				h.calendarSyncMu.Unlock()
				return 0, err
			}
			var current *storage.CalendarSource
			for i := range latest {
				if latest[i].ID == source.ID {
					current = &latest[i]
					break
				}
			}
			if current == nil || (current.NextAttemptAt != nil && current.NextAttemptAt.After(time.Now())) {
				h.calendarSyncMu.Unlock()
				return 0, nil
			}
			source = *current
		}
		run := &calendarSyncRun{start: start, end: end, done: make(chan struct{})}
		h.calendarSyncRunning[key] = run
		h.calendarSyncMu.Unlock()
		// Whatever happens, the calls waiting for this one must go on.
		var count int
		err := calendarStep("calendar sync "+source.ID, func() (err error) {
			count, err = h.performCalendarSourceSync(ctx, source, start, end, credentials)
			return err
		})
		h.calendarSyncMu.Lock()
		run.count, run.err = count, err
		delete(h.calendarSyncRunning, key)
		close(run.done)
		h.calendarSyncMu.Unlock()
		return count, err
	}
}

func (h *Handler) performCalendarSourceSync(parent context.Context, source storage.CalendarSource, start, end time.Time, credentials map[string]calendarCredentials) (int, error) {
	ctx, cancel := context.WithTimeout(parent, calendarSourceTimeout)
	defer cancel()
	if err := h.db.StartCalendarSync(ctx, source.UserID, source.ID); err != nil {
		return 0, err
	}
	h.publishCalendarSync(ctx, source, false)
	// What the calendar was like as the download began, for the quick
	// checks that follow; a change during the download is seen by them.
	began, tag := time.Now(), h.calendarSourceChangeTag(ctx, source, credentials)
	page, err := h.fetchCalendarSource(ctx, source, calendar.EventQuery{WindowStart: start, WindowEnd: end, IncludeDeleted: true}, credentials)
	if err == nil && (page.NextPageToken != "" || page.FullSyncRequired) {
		err = fmt.Errorf("incomplete calendar snapshot; keeping cached events")
	}
	count := 0
	if err == nil {
		events := make([]storage.CalendarEvent, 0, len(page.Events))
		for _, remote := range page.Events {
			events = append(events, calendarStorageEvent(source.UserID, source.ID, remote))
			if !remote.Deleted {
				count++
			}
		}
		err = h.db.ReplaceCalendarEvents(ctx, source.UserID, source.ID, events, start, end, calendarUnread(source, page.Unread))
		if err == nil {
			h.calendarChanges.downloaded(source, tag, began)
		}
	}
	// Cancellation must not leave a durable "syncing" state after work stops.
	stateCtx, finish := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer finish()
	if err != nil {
		count = 0
		if markErr := h.db.FailCalendarSync(stateCtx, source.UserID, source.ID, err.Error()); markErr != nil && parent.Err() == nil {
			log.Printf("calendar sync %s: record failure: %v", source.ID, markErr)
		}
	}
	if scheduleErr := h.db.ScheduleCalendarSync(stateCtx, source.UserID, source.ID, time.Now().Add(h.calendarSourceInterval(stateCtx, source))); scheduleErr != nil {
		log.Printf("calendar sync %s: schedule next refresh: %v", source.ID, scheduleErr)
	}
	h.publishCalendarSync(stateCtx, source, err == nil)
	return count, err
}

func calendarSyncPayload(source storage.CalendarSource, changed, snapshot bool) map[string]any {
	stamp := func(at *time.Time) string {
		if at == nil {
			return ""
		}
		return at.UTC().Format(time.RFC3339Nano)
	}
	return map[string]any{
		"source_id": source.ID, "account_id": source.AccountID,
		"state": source.SyncState, "attempt": source.SyncAttempt, "error": source.SyncError,
		"last_synced_at": stamp(source.LastSuccessAt), "next_attempt_at": stamp(source.NextAttemptAt),
		"changed": changed, "snapshot": snapshot, "paused": source.SyncPaused,
	}
}

func (h *Handler) publishCalendarSync(ctx context.Context, source storage.CalendarSource, changed bool) {
	if h.syncer == nil {
		return
	}
	sources, err := h.db.ListSelectedCalendarSources(ctx, source.UserID)
	if err != nil {
		return
	}
	for _, current := range sources {
		if current.ID == source.ID {
			h.syncer.Events().Publish(mail.Event{Type: mail.EventCalendarSync, UserID: current.UserID, Payload: calendarSyncPayload(current, changed, false)})
			return
		}
	}
}
