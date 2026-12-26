package handler

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// nothingSyncedPausedText answers a sync of all accounts when every one it
// would sync is paused.
const nothingSyncedPausedText = "Nothing was synced because sync is paused."

// nothingSyncedPaused answers that everything is paused. The header lets the
// sidebar show it as a note rather than as a failed sync.
func nothingSyncedPaused(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Gofer-Sync-Paused", "true")
	htmlStatus(w, r, http.StatusBadRequest, nothingSyncedPausedText)
}

// accountSyncPaused reports whether the person paused the account. One whose
// state can't be read counts as not paused, so a passing storage error never
// stops its sync.
func (h *Handler) accountSyncPaused(ctx context.Context, accountID string) bool {
	paused, err := false, error(nil)
	if h.userStorage != nil {
		err = h.userStorage.WithAccount(ctx, accountID, func(db *storage.DB, _ string) error {
			var err error
			paused, err = db.AccountSyncPaused(ctx, accountID)
			return err
		})
	} else {
		paused, err = h.db.AccountSyncPaused(ctx, accountID)
	}
	return err == nil && paused
}

// accountsNotPaused leaves the user's paused accounts out of ids, for a sync
// of all accounts. Only a sync of one account goes on while it is paused.
func accountsNotPaused(ctx context.Context, db *storage.DB, userID string, ids []string) ([]string, error) {
	paused, err := db.PausedAccountIDs(ctx, userID)
	if err != nil || len(paused) == 0 {
		return ids, err
	}
	kept := make([]string, 0, len(ids))
	for _, id := range ids {
		if !paused[id] {
			kept = append(kept, id)
		}
	}
	return kept, nil
}

// syncPausedValue reads what the account's menu asks for: true to pause,
// false to resume.
func syncPausedValue(w http.ResponseWriter, r *http.Request) (paused, ok bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err == nil {
		switch r.PostFormValue("paused") {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	http.Error(w, i18n.T(r.Context(), "server.error.invalid_form"), http.StatusBadRequest)
	return false, false
}

// handleAccountSyncPaused pauses or resumes the sync of one of the user's
// accounts, from its menu in Settings → Accounts, and answers with its card.
func (h *Handler) handleAccountSyncPaused(w http.ResponseWriter, r *http.Request) {
	paused, ok := syncPausedValue(w, r)
	if !ok {
		return
	}
	ctx, userID, accountID := r.Context(), h.userID(r.Context()), r.PathValue("id")
	if err := h.db.SetAccountSyncPausedGuarded(ctx, userID, accountID, paused, nil); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		log.Printf("pause sync account=%s paused=%t: %v", accountID, paused, err)
		http.Error(w, i18n.T(ctx, "server.error.couldn_t_save_the_change"), http.StatusInternalServerError)
		return
	}
	if h.syncer != nil {
		h.syncer.SyncPauseChanged(accountID)
	}
	if !paused {
		h.syncContactsInBackground(accountID)
	}
	h.publishSyncPaused(userID, accountID, paused)
	account, err := accountForCard(ctx, h.db, userID, accountID)
	if err != nil {
		http.Error(w, i18n.T(ctx, "server.error.account_not_found"), http.StatusNotFound)
		return
	}
	h.renderUserAccountCard(ctx, w, userID, account)
}

// accountForCard reads the account as the Accounts page does for its cards,
// with its tags and what it still waits for. An unknown account is
// sql.ErrNoRows.
func accountForCard(ctx context.Context, db *storage.DB, userID, accountID string) (models.Account, error) {
	accounts, err := db.GetAccounts(ctx, userID)
	if err != nil {
		return models.Account{}, err
	}
	for _, account := range accounts {
		if account.ID == accountID {
			return account, nil
		}
	}
	return models.Account{}, sql.ErrNoRows
}

// syncContactsInBackground refreshes the account's contacts now, instead of
// at their next turn.
func (h *Handler) syncContactsInBackground(accountID string) {
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, err := h.SyncContactAccount(bg, accountID); err != nil && !errors.Is(err, errContactSyncAlreadyRunning) {
			log.Printf("contacts sync %s: %v", accountID, err)
		}
	}()
}

// handleUserAccountSyncPaused pauses or resumes an account kept in the
// user's own storage.
func (h *Handler) handleUserAccountSyncPaused(w http.ResponseWriter, r *http.Request) {
	paused, ok := syncPausedValue(w, r)
	if !ok {
		return
	}
	ctx, owner, accountID := r.Context(), h.userID(r.Context()), r.PathValue("id")
	var account models.Account
	err := h.userAccounts.WithAccountForUser(ctx, owner, accountID, func(_ *config.AccountStore, db *storage.DB) error {
		if err := db.SetAccountSyncPausedGuarded(ctx, owner, accountID, paused, nil); err != nil {
			return err
		}
		var err error
		account, err = accountForCard(ctx, db, owner, accountID)
		return err
	})
	if err != nil {
		userAccountError(w, r, err)
		return
	}
	if err := h.userStorage.WithAccountActivityForUser(ctx, owner, accountID, func() error {
		return h.userAccountHooks.Updated(ctx, accountID)
	}); err != nil {
		// The choice is saved and every sync reads it, so it holds without
		// the restart, which only makes it take effect at once.
		log.Printf("pause sync account=%s paused=%t: restart: %v", accountID, paused, err)
	}
	h.publishSyncPaused(owner, accountID, paused)
	h.renderUserAccountCard(ctx, w, owner, account)
}

// publishSyncPaused tells the user's open pages, so the pause icon comes and
// goes in their sidebar.
func (h *Handler) publishSyncPaused(userID, accountID string, paused bool) {
	events := h.mailRuleRunEvents()
	if events == nil {
		return
	}
	status := "resumed"
	if paused {
		status = "paused"
	}
	events.Publish(mail.Event{Type: mail.EventAccountSyncStatus, UserID: userID, AccountID: accountID, Payload: map[string]any{
		"account_id": accountID, "status": status,
	}})
}
