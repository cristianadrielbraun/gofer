package storage

import (
	"context"
	"encoding/json"
	"fmt"
)

// PolicyUse is what someone uses now, in their own store, that a policy
// change could stop: the mail accounts they added, the calendars they
// subscribe to by web address, how often they chose to have their accounts
// checked, and their settings as saved. The devices that get their
// notifications are in the system database (CountWebPushSubscriptions).
type PolicyUse struct {
	Mailboxes             []AdminMailbox
	CalendarSubscriptions int
	// SyncInterval is the minutes apart they chose, or Gofer's 5.
	SyncInterval int
	// UISettings are their settings as saved, without built-in values or
	// what policies set.
	UISettings map[string]string
}

// ReadPolicyUse reads what owner uses that a policy change could stop.
func (db *DB) ReadPolicyUse(ctx context.Context, owner string) (PolicyUse, error) {
	use := PolicyUse{UISettings: map[string]string{}}
	var err error
	if use.Mailboxes, err = db.ListAdminMailboxes(ctx, owner); err != nil {
		return use, fmt.Errorf("read someone's mail accounts: %w", err)
	}
	if err := db.Read().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM calendar_sources WHERE user_id = ? AND provider = 'ics' AND is_deleted = 0`, owner,
	).Scan(&use.CalendarSubscriptions); err != nil {
		return use, fmt.Errorf("count someone's calendar subscriptions: %w", err)
	}
	use.SyncInterval = db.GetSyncInterval(ctx, owner)
	raw, err := db.GetSetting(ctx, owner, "ui_settings")
	if err != nil {
		return use, fmt.Errorf("read someone's settings: %w", err)
	}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &use.UISettings); err != nil {
			return use, fmt.Errorf("read someone's settings: %w", err)
		}
	}
	return use, nil
}
