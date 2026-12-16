package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/google/uuid"
)

const userLabelsSQL = `CREATE TABLE IF NOT EXISTS user_labels (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	account_id TEXT REFERENCES accounts(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	name_key TEXT NOT NULL,
	color TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_user_labels_global ON user_labels(user_id, name_key) WHERE account_id IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_user_labels_account ON user_labels(user_id, account_id, name_key) WHERE account_id IS NOT NULL;
CREATE TABLE IF NOT EXISTS message_user_labels (
	message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
	label_id TEXT NOT NULL REFERENCES user_labels(id) ON DELETE CASCADE,
	PRIMARY KEY (message_id, label_id)
);
CREATE INDEX IF NOT EXISTS idx_message_user_labels_label ON message_user_labels(label_id, message_id);`

var ErrUserLabelConflict = errors.New("label is managed by the mail provider or has pending provider changes")

// migrateV167ToV168 adds Gofer-owned tags and preserves tags from the version 167 preview.
func migrateV167ToV168(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 168 {
		return nil
	}
	// The version 167 tag preview did not have the catch-all domains table.
	if _, err := tx.Exec(accountCatchAllDomainsTableSQL); err != nil {
		return fmt.Errorf("create catch-all domains table: %w", err)
	}
	if _, err := tx.Exec(userLabelsSQL); err != nil {
		return fmt.Errorf("create tag tables: %w", err)
	}
	if err := markSchemaVersion(tx, 168); err != nil {
		return err
	}
	return tx.Commit()
}

func readUserLabel(row interface{ Scan(...any) error }) (models.Label, error) {
	label := models.Label{ProviderType: models.UserLabelProvider, ScopeConvertible: true}
	err := row.Scan(&label.ID, &label.AccountID, &label.Name, &label.Color)
	label.ProviderID = label.ID
	return label, err
}

func (db *DB) UserLabels(ctx context.Context, owner string) ([]models.Label, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT l.id, COALESCE(l.account_id, ''), l.name, l.color
		FROM user_labels l LEFT JOIN accounts a ON a.id=l.account_id
		WHERE l.user_id=? AND (l.account_id IS NULL OR (a.user_id=l.user_id AND COALESCE(a.is_deleting,0)=0))
		ORDER BY l.name_key, l.id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var labels []models.Label
	for rows.Next() {
		label, err := readUserLabel(rows)
		if err != nil {
			return nil, err
		}
		labels = append(labels, label)
	}
	return labels, rows.Err()
}

type userLabelQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func catalogLabel(ctx context.Context, q userLabelQueryer, owner, id string) (models.Label, error) {
	return readUserLabel(q.QueryRowContext(ctx, `SELECT l.id, COALESCE(l.account_id,''), l.name, l.color
		FROM user_labels l LEFT JOIN accounts a ON a.id=l.account_id WHERE l.user_id=? AND l.id=?
		AND (l.account_id IS NULL OR (a.user_id=l.user_id AND COALESCE(a.is_deleting,0)=0))`, owner, id))
}

func accountLabel(ctx context.Context, q userLabelQueryer, owner, id string) (models.Label, error) {
	var label models.Label
	err := q.QueryRowContext(ctx, `SELECT l.id,l.account_id,l.name,l.color,l.provider_type
		FROM labels l JOIN accounts a ON a.id=l.account_id WHERE a.user_id=? AND l.id=? AND COALESCE(a.is_deleting,0)=0`, owner, id).
		Scan(&label.ID, &label.AccountID, &label.Name, &label.Color, &label.ProviderType)
	if err != nil {
		return models.Label{}, err
	}
	if label.ProviderType != LabelProviderLocal {
		return models.Label{}, ErrUserLabelConflict
	}
	if err := checkAccountLabelName(ctx, q, label.AccountID, label.Name); err != nil {
		return models.Label{}, err
	}
	return label, nil
}

func checkAccountLabelName(ctx context.Context, q userLabelQueryer, account, name string) error {
	var conflict bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM labels WHERE account_id=? AND name=? COLLATE NOCASE AND (provider_type!='local' OR is_system!=0))
		OR EXISTS (SELECT 1 FROM message_label_copies c JOIN labels l ON l.id=c.label_id WHERE l.account_id=? AND l.name=? COLLATE NOCASE)
		OR EXISTS (SELECT 1 FROM label_mutation_queue WHERE account_id=? AND label_name=? COLLATE NOCASE)`, account, name, account, name, account, name).Scan(&conflict)
	if err != nil {
		return err
	}
	if conflict {
		return ErrUserLabelConflict
	}
	return nil
}

func (db *DB) LabelForScopeChange(ctx context.Context, owner, id string) (models.Label, error) {
	label, err := catalogLabel(ctx, db.Read(), owner, id)
	if errors.Is(err, sql.ErrNoRows) {
		return accountLabel(ctx, db.Read(), owner, id)
	}
	return label, err
}

func labelInScope(ctx context.Context, tx *sql.Tx, owner, account, name string) (models.Label, error) {
	return readUserLabel(tx.QueryRowContext(ctx, `SELECT id, COALESCE(account_id,''), name, color FROM user_labels
		WHERE user_id=? AND account_id IS NULLIF(?, '') AND name_key=?`, owner, account, strings.ToLower(name)))
}

func insertUserLabel(ctx context.Context, tx *sql.Tx, owner, account, name, color string) (models.Label, error) {
	if color == "" {
		color = defaultLabelColor(name)
	}
	id := "gofer-label-" + uuid.NewString()
	_, err := tx.ExecContext(ctx, `INSERT INTO user_labels (id, user_id, account_id, name, name_key, color)
		VALUES (?,?,NULLIF(?,''),?,?,?)`, id, owner, account, name, strings.ToLower(name), color)
	return models.Label{ID: id, AccountID: account, Name: name, Color: color, ProviderID: id, ProviderType: models.UserLabelProvider, ScopeConvertible: true}, err
}

// ApplyUserLabel verifies the selected messages and persists the definition and links together.
func (db *DB) ApplyUserLabel(ctx context.Context, owner, id, newName string, messageIDs []int64, add bool) (models.Label, error) {
	newName = strings.TrimSpace(newName)
	if owner == "" || len(messageIDs) == 0 || (id == "" && (!add || newName == "")) {
		return models.Label{}, sql.ErrNoRows
	}
	ids := slices.Compact(slices.Sorted(slices.Values(messageIDs)))
	encoded, err := json.Marshal(ids)
	if err != nil {
		return models.Label{}, err
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return models.Label{}, err
	}
	defer tx.Rollback()
	var label models.Label
	if id != "" {
		label, err = catalogLabel(ctx, tx, owner, id)
	} else {
		label, err = labelInScope(ctx, tx, owner, "", newName)
		if errors.Is(err, sql.ErrNoRows) {
			label, err = insertUserLabel(ctx, tx, owner, "", newName, "")
		}
	}
	if err != nil {
		return models.Label{}, err
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages m JOIN accounts a ON a.id=m.account_id
		WHERE m.id IN (SELECT value FROM json_each(?)) AND a.user_id=? AND COALESCE(a.is_deleting,0)=0
		AND (?='' OR a.id=?) AND EXISTS (SELECT 1 FROM message_folder_state s WHERE s.message_id=m.id AND s.is_deleted=0)`,
		string(encoded), owner, label.AccountID, label.AccountID).Scan(&count); err != nil {
		return models.Label{}, err
	}
	if count == 0 || count != len(ids) {
		return models.Label{}, sql.ErrNoRows
	}
	if add {
		_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO message_user_labels (message_id,label_id) SELECT value,? FROM json_each(?)`, label.ID, string(encoded))
	} else {
		_, err = tx.ExecContext(ctx, `DELETE FROM message_user_labels WHERE label_id=? AND message_id IN (SELECT value FROM json_each(?))`, label.ID, string(encoded))
	}
	if err != nil {
		return models.Label{}, err
	}
	return label, tx.Commit()
}

// ChangeUserLabelScope only changes Gofer definitions and their links.
func (db *DB) ChangeUserLabelScope(ctx context.Context, owner, id, account string, consolidate bool) (models.Label, error) {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return models.Label{}, err
	}
	defer tx.Rollback()
	label, err := catalogLabel(ctx, tx, owner, id)
	if errors.Is(err, sql.ErrNoRows) && account == "" {
		label, err = accountLabel(ctx, tx, owner, id)
	}
	if err != nil {
		return models.Label{}, err
	}
	if account == label.AccountID || (account != "" && label.AccountID != "") {
		return models.Label{}, ErrUserLabelConflict
	}
	if account != "" {
		var owned string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE user_id=? AND id=? AND COALESCE(is_deleting,0)=0 AND provider NOT IN ('dav', 'carddav')`, owner, account).Scan(&owned); err != nil {
			return models.Label{}, err
		}
		if err := checkAccountLabelName(ctx, tx, account, label.Name); err != nil {
			return models.Label{}, err
		}
		if err := mergeUserLabelScope(ctx, tx, owner, label, account); err != nil {
			return models.Label{}, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM message_user_labels WHERE label_id=? AND message_id NOT IN (SELECT id FROM messages WHERE account_id=?)`, label.ID, account); err != nil {
			return models.Label{}, err
		}
		if err := moveUserLabelScope(ctx, tx, label.ID, account); err != nil {
			return models.Label{}, err
		}
		label.AccountID = account
		return label, tx.Commit()
	}

	global, err := labelInScope(ctx, tx, owner, "", label.Name)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return models.Label{}, err
	}
	if errors.Is(err, sql.ErrNoRows) {
		if label.ProviderType == models.UserLabelProvider {
			if err := moveUserLabelScope(ctx, tx, label.ID, ""); err != nil {
				return models.Label{}, err
			}
			global = label
			global.AccountID = ""
		} else {
			global, err = insertUserLabel(ctx, tx, owner, "", label.Name, label.Color)
			if err != nil {
				return models.Label{}, err
			}
		}
	}
	if global.ID != label.ID {
		if err := mergeUserLabel(ctx, tx, global.ID, label); err != nil {
			return models.Label{}, err
		}
	}
	if consolidate {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM accounts WHERE user_id=? AND COALESCE(is_deleting,0)=0`, owner)
		if err != nil {
			return models.Label{}, err
		}
		var accounts []string
		for rows.Next() {
			var candidate string
			if err := rows.Scan(&candidate); err != nil {
				rows.Close()
				return models.Label{}, err
			}
			accounts = append(accounts, candidate)
		}
		if err := rows.Close(); err != nil {
			return models.Label{}, err
		}
		if err := rows.Err(); err != nil {
			return models.Label{}, err
		}
		for _, candidate := range accounts {
			if err := mergeUserLabelScope(ctx, tx, owner, global, candidate); err != nil {
				return models.Label{}, err
			}
		}
	}
	return global, tx.Commit()
}

func moveUserLabelScope(ctx context.Context, tx *sql.Tx, id, account string) error {
	_, err := tx.ExecContext(ctx, `UPDATE user_labels SET account_id=NULLIF(?, '') WHERE id=?`, account, id)
	return err
}

func mergeUserLabelScope(ctx context.Context, tx *sql.Tx, owner string, into models.Label, account string) error {
	if scoped, err := labelInScope(ctx, tx, owner, account, into.Name); err == nil {
		if scoped.ID != into.ID {
			if err := mergeUserLabel(ctx, tx, into.ID, scoped); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// A provider may have recreated a label with this name. Leave its local data alone.
	if err := checkAccountLabelName(ctx, tx, account, into.Name); errors.Is(err, ErrUserLabelConflict) {
		return nil
	} else if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO message_user_labels (message_id,label_id)
		SELECT ml.message_id,? FROM message_labels ml JOIN labels l ON l.id=ml.label_id
		JOIN messages m ON m.id=ml.message_id AND m.account_id=l.account_id
		WHERE l.account_id=? AND l.provider_type='local' AND l.name=? COLLATE NOCASE`, into.ID, account, into.Name); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM labels WHERE account_id=? AND provider_type='local' AND name=? COLLATE NOCASE`, account, into.Name)
	return err
}

func mergeUserLabel(ctx context.Context, tx *sql.Tx, into string, from models.Label) error {
	if from.ProviderType == models.UserLabelProvider {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO message_user_labels (message_id,label_id)
			SELECT message_id,? FROM message_user_labels WHERE label_id=?`, into, from.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM user_labels WHERE id=?`, from.ID)
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO message_user_labels (message_id,label_id)
		SELECT ml.message_id,? FROM message_labels ml JOIN messages m ON m.id=ml.message_id
		WHERE ml.label_id=? AND m.account_id=?`, into, from.ID, from.AccountID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM labels WHERE id=?`, from.ID)
	return err
}
