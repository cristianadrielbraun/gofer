package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/runtimeguard"
)

var ErrUserStorageMigrationSource = errors.New("shared database cannot be migrated to per-user storage")

const (
	migrationCentral       = "central-copy"
	migrationUsers         = "central-copy-local-stub"
	migrationLocal         = "local-copy"
	migrationPreferences   = "split-explicit-owner-contract"
	migrationOAuth         = "central-transform"
	migrationGenerated     = "generated"
	migrationSearch        = "local-rebuild-compare"
	migrationSearchShadow  = "local-rebuild-shadow"
	migrationRetiredSearch = "retired-search-index"
	migrationRetiredEmpty  = "retired-empty-table"
	migrationLegacySenders = "attributable-legacy-transform"
	migrationSchema        = "metadata-initialize-validate"
	migrationSequence      = "metadata-preserve-high-water"
	migrationPlanner       = "metadata-rebuild-planner"
	migrationDerived       = "local-rebuild-derived"
)

type migrationTableRule struct{ destination, owner, columns string }
type migrationLink struct {
	child, parent string
	from, to      []string
}

// Table inventory and row counts contain no credential or mailbox content.
type UserStorageMigrationTable struct {
	Name        string                          `json:"name"`
	Destination string                          `json:"destination"`
	Columns     []string                        `json:"columns"`
	References  []UserStorageMigrationReference `json:"references,omitempty"`
	Rows        int64                           `json:"rows"`
}

type UserStorageMigrationReference struct {
	Columns       []string `json:"columns"`
	Table         string   `json:"table"`
	TargetColumns []string `json:"target_columns"`
	Required      bool     `json:"required"`
}

type UserStorageMigrationPreflight struct {
	SchemaVersion       int                         `json:"schema_version"`
	TargetSchemaVersion int                         `json:"target_schema_version"`
	Owners              int64                       `json:"owners"`
	Accounts            int64                       `json:"accounts"`
	RetiredSearchRows   int64                       `json:"retired_search_rows,omitempty"`
	Tables              []UserStorageMigrationTable `json:"tables"`
}

// UserStorageMigrationInventory returns an independent, sorted policy snapshot.
// Optional SQLite planner tables are included even if not created by Gofer.
func UserStorageMigrationInventory() []UserStorageMigrationTable {
	result := make([]UserStorageMigrationTable, 0, len(userStorageMigrationTables))
	for name, rule := range userStorageMigrationTables {
		table := UserStorageMigrationTable{Name: name, Destination: rule.destination, Columns: strings.Split(rule.columns, ",")}
		for _, group := range []struct {
			links    []migrationLink
			required bool
		}{{userStorageMigrationLinks, true}, {userStorageMigrationOptionalLinks, false}} {
			for _, link := range group.links {
				if link.child == name {
					table.References = append(table.References, UserStorageMigrationReference{Columns: append([]string(nil), link.from...), Table: link.parent, TargetColumns: append([]string(nil), link.to...), Required: group.required})
				}
			}
		}
		result = append(result, table)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

func (r migrationTableRule) ownerSQL(schema, alias string) string {
	prefix := ""
	if schema != "" {
		prefix = quoteStoreIdentifier(schema) + "."
	}
	return strings.ReplaceAll(strings.ReplaceAll(r.owner, "@", prefix), "r.", alias+".")
}

var migrationOwnerLookup = regexp.MustCompile(`^\(SELECT ([a-z]+)\.user_id FROM (.+) WHERE ([a-z]+\.id)=r\.([a-z_]+)\)$`)

// ownerFilter selects the rows owned by a bound user. A lookup through a
// parent's primary key becomes an uncorrelated IN list, which SQLite can answer
// from the child's index instead of evaluating the lookup for every row.
func (r migrationTableRule) ownerFilter(schema, alias string) string {
	match := migrationOwnerLookup.FindStringSubmatch(r.owner)
	if match == nil {
		return `(` + r.ownerSQL(schema, alias) + `)=?`
	}
	lookup := migrationTableRule{owner: `SELECT ` + match[3] + ` FROM ` + match[2] + ` WHERE ` + match[1] + `.user_id=?`}
	return alias + `.` + quoteStoreIdentifier(match[4]) + ` IN (` + lookup.ownerSQL(schema, alias) + `)`
}

// InspectUserStorageMigration is offline and read-only. The same exclusive
// runtime lock used by the server/operator stays held for the entire inspection.
// It neither upgrades the source nor creates destination files or a manifest.
func InspectUserStorageMigration(ctx context.Context, sourcePath string) (UserStorageMigrationPreflight, error) {
	if err := ctx.Err(); err != nil {
		return UserStorageMigrationPreflight{}, err
	}
	if err := requireExistingDatabase(sourcePath); err != nil {
		return UserStorageMigrationPreflight{}, err
	}
	lock, err := runtimeguard.Acquire(sourcePath)
	if err != nil {
		return UserStorageMigrationPreflight{}, err
	}
	defer lock.Close()
	source, err := openUserStorageMigrationSource(ctx, sourcePath)
	if err != nil {
		return UserStorageMigrationPreflight{}, err
	}
	defer source.Close()
	return inspectUserStorageMigration(ctx, source)
}

func migrationSharedVersionSupported(version int) bool {
	return version >= 105 && version <= 180
}

// These recognized shared schemas differ only in the explicitly handled push
// revision and response-claim additions. Older schemas need a separate reviewed
// upgrade path; never run application migrations against the original source.
func openUserStorageMigrationSource(ctx context.Context, path string) (*DB, error) {
	if err := requireExistingDatabase(path); err != nil {
		return nil, err
	}
	tuning := []string{"cache_size(" + migrationCacheSize + ")", "mmap_size(" + migrationMmapSize + ")"}
	read, err := openReadOnlyDB(path, tuning...)
	if err != nil {
		return nil, err
	}
	read.SetMaxOpenConns(4)
	write, err := openReadOnlyDB(path, tuning...)
	if err != nil {
		read.Close()
		return nil, err
	}
	write.SetMaxOpenConns(1)
	source := &DB{read: read, write: write, path: path}
	var version int
	if err := read.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil {
		source.Close()
		return nil, err
	}
	if !migrationSharedVersionSupported(version) {
		source.Close()
		return nil, migrationSourceError("schema_version", "source version is not a recognized shared schema")
	}
	return source, nil
}

// The eventual copier calls this under its already-held source lock and keeps
// that lock through verification/publication. It must not inspect, release the
// lock, then copy a source that another process could have changed.
func inspectUserStorageMigration(ctx context.Context, source *DB) (report UserStorageMigrationPreflight, err error) {
	tx, err := source.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return report, err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_version`).Scan(&report.SchemaVersion); err != nil {
		return report, err
	}
	if !migrationSharedVersionSupported(report.SchemaVersion) {
		return report, ErrUserStorageMigrationSource
	}
	report.TargetSchemaVersion = CurrentSchemaVersion
	rows, err := tx.QueryContext(ctx, `SELECT name FROM sqlite_schema WHERE type='table' ORDER BY name`)
	if err != nil {
		return report, err
	}
	present := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return report, err
		}
		present[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return report, err
	}
	rows.Close()
	if present["gofer_storage_layout"] {
		return report, migrationSourceError("gofer_storage_layout", "source is already a managed layout")
	}
	if present["gofer_user_store"] {
		return report, migrationSourceError("gofer_user_store", "source is already a user store")
	}
	if err := requireSharedMigrationTables(ctx, present, report.SchemaVersion); err != nil {
		return report, err
	}
	if err := migrationRetiredSearchTables(ctx, tx, present); err != nil {
		return report, err
	}
	for _, policy := range UserStorageMigrationInventory() {
		if !present[policy.Name] {
			continue
		}
		if err := migrationSourceColumns(ctx, tx, &policy, report.SchemaVersion); err != nil {
			return report, err
		}
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+quoteStoreIdentifier(policy.Name)).Scan(&policy.Rows); err != nil {
			return report, err
		}
		if policy.Destination == migrationGenerated && policy.Rows != 0 {
			return report, migrationSourceError(policy.Name, "source contains a mixed storage layout")
		}
		if policy.Destination == migrationRetiredEmpty && policy.Rows != 0 {
			return report, migrationSourceError(policy.Name, "retired table contains data requiring a migration policy")
		}
		report.Tables = append(report.Tables, policy)
	}
	for name := range present {
		if _, known := userStorageMigrationTables[name]; !known {
			return report, migrationSourceError(name, "table has no migration policy")
		}
	}
	var integrity string
	if err := tx.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&integrity); err != nil {
		return report, err
	}
	if integrity != "ok" {
		return report, migrationSourceError("sqlite", "source integrity check failed")
	}
	if err := migrationSourceForeignKeys(ctx, tx); err != nil {
		return report, err
	}
	for _, table := range report.Tables {
		rule := userStorageMigrationTables[table.Name]
		if rule.owner == "" || rule.destination == migrationUsers {
			continue
		}
		owner := rule.ownerSQL("", "r")
		allowed := `u.user_type='webmail' AND u.is_admin=0`
		if rule.destination == migrationPreferences {
			allowed = `((u.user_type='webmail' AND u.is_admin=0) OR u.user_type='management')`
		}
		invalidOwner := `NOT EXISTS(SELECT 1 FROM users u WHERE u.id=(` + owner + `) AND ` + allowed + `)`
		if rule.destination == migrationSearch {
			// A derived index may retain rows after message/account deletion.
			// Only rows with an authoritative message require a current owner.
			invalidOwner = `EXISTS(SELECT 1 FROM messages m WHERE m.id=r.rowid) AND (` + invalidOwner + `)`
		}
		if err := migrationRejectRows(ctx, tx, table.Name, invalidOwner, "row has no valid storage owner"); err != nil {
			return report, err
		}
	}
	for _, link := range userStorageMigrationLinks {
		if !present[link.child] {
			continue
		}
		if link.child == "outbound_proxies" && report.SchemaVersion < 142 {
			continue // Proxies had no owners before migrateV141ToV142.
		}
		if link.child == "mail_login_servers" && report.SchemaVersion < 179 {
			continue // New people had no group before migrateV178ToV179.
		}
		if err := migrationCheckLink(ctx, tx, link, present, true); err != nil {
			return report, err
		}
	}
	for _, link := range userStorageMigrationOptionalLinks {
		if present[link.child] {
			if err := migrationCheckLink(ctx, tx, link, present, false); err != nil {
				return report, err
			}
		}
	}
	if err := migrationRejectRows(ctx, tx, "message_search", `EXISTS(SELECT 1 FROM messages m WHERE m.id=r.rowid AND m.account_id IS NOT r.account_id)`, "search row does not match its original message"); err != nil {
		return report, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM message_search r WHERE NOT EXISTS(SELECT 1 FROM messages m WHERE m.id=r.rowid)`).Scan(&report.RetiredSearchRows); err != nil {
		return report, err
	}
	// Existing upload namespaces trim owner IDs, while store paths use the exact
	// identity. Never migrate an identity that could alias another owner's files.
	rows, err = tx.QueryContext(ctx, `SELECT id FROM users WHERE user_type='webmail' AND is_admin=0`)
	if err != nil {
		return report, err
	}
	for rows.Next() {
		var owner string
		if err := rows.Scan(&owner); err != nil {
			rows.Close()
			return report, err
		}
		if owner == "" || strings.TrimSpace(owner) != owner {
			rows.Close()
			return report, migrationSourceError("users", "owner identity conflicts with the existing upload namespace")
		}
		report.Owners++
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return report, err
	}
	rows.Close()
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts`).Scan(&report.Accounts); err != nil {
		return report, err
	}
	if err := migrationSourceSequences(ctx, tx, present); err != nil {
		return report, err
	}
	if err := migrationSourcePayloads(ctx, tx); err != nil {
		return report, err
	}
	return report, tx.Commit()
}

func migrationSourceError(table, reason string) error {
	return fmt.Errorf("%w: %s: %s", ErrUserStorageMigrationSource, table, reason)
}

func migrationRejectRows(ctx context.Context, tx *sql.Tx, table, condition, reason string) error {
	var invalid bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+quoteStoreIdentifier(table)+" r WHERE "+condition+")").Scan(&invalid); err != nil {
		return err
	}
	if invalid {
		return migrationSourceError(table, reason)
	}
	return nil
}

// Some upgraded installations retain the pre-v36 index and its insert trigger.
// Only recognize the complete native FTS5 table family, never arbitrary tables
// sharing its prefix. Current message_search rows are independently copied and
// compared; this retired derived index and its triggers are not published.
func migrationRetiredSearchTables(ctx context.Context, tx *sql.Tx, present map[string]bool) error {
	for name, rule := range userStorageMigrationTables {
		if rule.destination != migrationRetiredSearch || !present[name] {
			continue
		}
		for member, memberRule := range userStorageMigrationTables {
			if memberRule.destination == migrationRetiredSearch && !present[member] {
				return migrationSourceError(member, "retired search index is incomplete")
			}
		}
		var kind string
		if err := tx.QueryRowContext(ctx, `SELECT type FROM pragma_table_list WHERE schema='main' AND name=?`, name).Scan(&kind); err != nil {
			return err
		}
		want := "shadow"
		if name == "message_fts" {
			want = "virtual"
		}
		if kind != want {
			return migrationSourceError(name, "retired search table is not a native FTS index")
		}
	}
	return nil
}

func migrationSourceColumns(ctx context.Context, tx *sql.Tx, table *UserStorageMigrationTable, version int) error {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_xinfo(?) WHERE hidden<>1`, table.Name)
	if err != nil {
		return err
	}
	defer rows.Close()
	actual := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		actual[name] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Before 119 message rows kept a provider id, which each folder state
	// keeps now; it isn't copied.
	if table.Name == "messages" && version < 119 {
		delete(actual, "remote_message_id")
	}
	if table.Name == "calendar_response_requests" && actual["claim_id"] {
		var kind, defaultValue string
		var required int
		if err := tx.QueryRowContext(ctx, `SELECT type,"notnull",dflt_value FROM pragma_table_xinfo('calendar_response_requests') WHERE name='claim_id'`).Scan(&kind, &required, &defaultValue); err != nil {
			return migrationSourceError(table.Name, "claim representation is incompatible")
		}
		if !strings.EqualFold(kind, "TEXT") || required != 1 || defaultValue != "''" {
			return migrationSourceError(table.Name, "claim representation is incompatible")
		}
	}
	// Older supported databases recorded only version numbers. The application
	// schema upgrader deliberately does not require historical timestamps.
	if table.Name == "schema_version" && len(actual) == 1 && actual["version"] {
		table.Columns = []string{"version"}
		return nil
	}
	var missing []string
	if table.Name == "calendar_response_requests" && version < 107 {
		missing = []string{"claim_id"}
	} else if table.Name == "web_push_subscriptions" && version < 106 {
		missing = []string{"revision"}
	} else if table.Name == "calendar_events" && version < 109 {
		missing = []string{"reminder_minutes", "show_as", "is_private", "event_type"}
	} else if table.Name == "calendar_events" && version < 110 {
		missing = []string{"show_as", "is_private", "event_type"}
	} else if table.Name == "calendar_events" && version < 111 {
		missing = []string{"is_private", "event_type"}
	} else if table.Name == "calendar_events" && version < 112 {
		missing = []string{"event_type"}
	} else if table.Name == "accounts" && version < 114 {
		missing = []string{"jmap_session_url", "provider_push_enabled", "sort_order", "hidden", "proxy_id", "sender_name", "default_identity_id"}
	} else if table.Name == "accounts" && version < 122 {
		missing = []string{"provider_push_enabled", "sort_order", "hidden", "proxy_id", "sender_name", "default_identity_id"}
	} else if table.Name == "accounts" && version < 124 {
		missing = []string{"sort_order", "hidden", "proxy_id", "sender_name", "default_identity_id"}
	} else if table.Name == "message_folder_state" && version < 118 {
		missing = []string{"remote_message_id", "message_date", "message_has_attachments", "deleted_at"}
	} else if table.Name == "message_folder_state" && version < 125 {
		missing = []string{"message_date", "message_has_attachments", "deleted_at"}
	} else if table.Name == "message_folder_state" && version < 126 {
		missing = []string{"deleted_at"}
	} else if table.Name == "contact_profiles" && version < 123 {
		missing = []string{"trashed_at", "home"}
	} else if table.Name == "contact_profiles" && version < 137 {
		missing = []string{"home"}
	} else if table.Name == "account_identities" && version < 129 {
		missing = []string{"smtp_host", "smtp_port", "smtp_tls_mode", "smtp_username", "encrypted_smtp_password"}
	} else if table.Name == "folders" && version < 130 {
		missing = []string{"role_choice"}
	} else if table.Name == "messages" && version < 132 {
		missing = []string{"list_id"}
	} else if table.Name == "calendar_sources" && version < 133 {
		missing = []string{"created_in_gofer", "refresh_minutes"}
	} else if table.Name == "calendar_sources" && version < 136 {
		missing = []string{"refresh_minutes"}
	} else if table.Name == "accounts" && version < 134 {
		missing = []string{"hidden", "proxy_id", "sender_name", "default_identity_id"}
	} else if table.Name == "accounts" && version < 141 {
		missing = []string{"proxy_id", "sender_name", "default_identity_id"}
	} else if table.Name == "accounts" && version < 144 {
		missing = []string{"sender_name", "default_identity_id"}
	} else if table.Name == "outbound_proxies" && version < 142 {
		missing = []string{"owner_user_id", "everyone"}
	} else if table.Name == "mail_rules" && version < 135 {
		missing = []string{"accounts_chosen"}
	} else if table.Name == "auth_system_state" && version < 149 {
		missing = []string{"admin_audit_retention_days"}
	} else if table.Name == "users" && version < 147 {
		missing = []string{"passkey_totp_required", "mfa_passkey_counts"}
	} else if table.Name == "users" && version < 148 {
		missing = []string{"mfa_passkey_counts"}
	} else if (table.Name == "message_mutations" || table.Name == "label_mutation_queue") && version < 151 {
		missing = mailActionColumns
	}
	if version < 154 {
		switch table.Name {
		case "folders":
			missing = append(missing, "mailbox_attributes", "flags_metadata_synced")
		case "message_folder_state":
			missing = append(missing, "remote_keywords")
		}
	}
	if version < 155 && table.Name == "calendar_sources" {
		missing = append(missing, "chosen_color")
	}
	if version < 163 && table.Name == "folders" {
		missing = append(missing, "shared_mailbox", "shared_role")
	}
	if version < 165 && table.Name == "message_mutations" {
		missing = append(missing, "target_flag_color", "target_flag_copy")
	}
	if version < 168 && (table.Name == "accounts" || table.Name == "folders") {
		missing = append(missing, "keep_content")
	}
	if version < 171 && table.Name == "accounts" {
		missing = append(missing, "keep_opened")
	}
	if version < 173 && table.Name == "accounts" {
		missing = append(missing, "sync_paused")
	}
	if version < 174 && table.Name == "message_folder_state" {
		missing = append(missing, "is_further_copy")
	}
	if version < 175 && table.Name == "web_push_subscriptions" {
		missing = append(missing, "session_id", "auth_version")
	}
	if version < 179 && table.Name == "mail_login_servers" {
		missing = append(missing, "new_people", "new_people_group_id")
	}
	if version < 180 && table.Name == "messages" {
		missing = append(missing, "graph_mailbox")
	}
	for _, name := range missing {
		if actual[name] {
			continue
		}
		columns := make([]string, 0, len(table.Columns)-1)
		for _, column := range table.Columns {
			if column != name {
				columns = append(columns, column)
			}
		}
		table.Columns = columns
	}
	if len(actual) != len(table.Columns) {
		return migrationSourceError(table.Name, "columns have no complete migration policy")
	}
	for _, column := range table.Columns {
		if !actual[column] {
			return migrationSourceError(table.Name, "columns have no complete migration policy")
		}
	}
	return nil
}

func requireSharedMigrationTables(ctx context.Context, present map[string]bool, version int) error {
	// Use Gofer's actual embedded schema to identify required shared tables. New
	// source tables cannot silently disappear merely because an old policy omitted
	// them. This disposable native SQLite connection has no filesystem data.
	memory, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer memory.Close()
	memory.SetMaxOpenConns(1)
	schema, err := schemaFS.ReadFile("schema.sql")
	if err != nil {
		return err
	}
	if _, err := memory.ExecContext(ctx, string(schema)); err != nil {
		return err
	}
	rows, err := memory.QueryContext(ctx, `SELECT name FROM sqlite_schema WHERE type='table'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if !present[name] {
			if name == "web_push_subscriptions" && version == 105 {
				continue // Same recognized historical absence as migrateV105ToV106.
			}
			if name == "folder_thread_dirty" && version < 108 {
				continue // Added by migrateV107ToV108; destinations rebuild it.
			}
			if name == "folder_conversation_dirty" && version < 145 {
				continue // Added by migrateV144ToV145; destinations rebuild it.
			}
			if name == "account_idle_limits" && version < 146 {
				continue // Added empty by migrateV145ToV146; destinations learn again.
			}
			if name == "account_stale_uidnext" && version < 166 {
				continue // Added empty by migrateV165ToV166; destinations learn again.
			}
			if name == "account_catch_all_domains" && version < 167 {
				continue // Added empty by migrateV166ToV167.
			}
			if name == "kept_content_failures" && version < 168 {
				continue // Added empty by migrateV167ToV168.
			}
			if name == "kept_ahead_messages" && version < 169 {
				continue // Added empty by migrateV168ToV169.
			}
			if name == "folder_keep_content_presets" && version < 170 {
				continue // Added empty by migrateV169ToV170.
			}
			if name == "opened_messages" && version < 171 {
				// Added by migrateV170ToV171; the copied mail is dated when
				// its account first removes opened mail.
				continue
			}
			if name == "calendar_invitation_messages" && version < 113 {
				continue // Added by migrateV112ToV113; destinations rebuild it.
			}
			if name == "message_folder_copies" && version < 120 {
				continue // Added empty by migrateV119ToV120.
			}
			if name == "imap_folder_copies" && version < 174 {
				continue // Added empty by migrateV173ToV174.
			}
			if name == "account_identities" && version < 128 {
				continue // Added empty by migrateV127ToV128.
			}
			if name == "message_label_copies" && version < 121 {
				continue // Added empty by migrateV120ToV121.
			}
			if (name == "mail_allowlist_entries" || name == "mail_allowlist_exempt_users") && version < 131 {
				continue // Added empty by migrateV130ToV131.
			}
			if (name == "mail_rules" || name == "mail_rule_pending" || name == "mail_rule_runs") && version < 132 {
				continue // Added empty by migrateV131ToV132.
			}
			if (name == "mail_rule_accounts" || name == "mail_rule_transfers") && version < 135 {
				continue // Added by migrateV134ToV135.
			}
			if name == "mail_rule_age_checks" && version < 172 {
				continue // Added empty by migrateV171ToV172.
			}
			if name == "mail_rule_tags" && version < 153 {
				continue // Added empty by migrateV152ToV153.
			}
			if name == contactRemoteDeletionsTable && version < 139 {
				continue // Added empty by migrateV138ToV139.
			}
			if name == "outbound_proxies" && version < 141 {
				continue // Added empty by migrateV140ToV141.
			}
			if (name == "outbound_proxy_users" || name == "outbound_proxy_policy") && version < 142 {
				continue // Added empty by migrateV141ToV142.
			}
			if (name == "audit_events" || name == "audit_checkpoints") && version < 149 {
				continue // Added empty by migrateV148ToV149.
			}
			if name == "mail_logins" && version < 176 {
				continue // Added empty by migrateV175ToV176.
			}
			if name == "mail_login_servers" && version < 177 {
				continue // Added empty by migrateV176ToV177.
			}
			if name == "mail_login_setups" && version < 178 {
				continue // Added empty by migrateV177ToV178.
			}
			if name == "mail_login_kept_out" && version < 179 {
				continue // Added empty by migrateV178ToV179.
			}
			if (name == "directory_groups" || name == "directory_group_members" || name == "admin_revisions") && version < 150 {
				continue // Added empty by migrateV149ToV150.
			}
			if (name == "message_provider_keywords" || name == "retired_keyword_labels") && version < 154 {
				continue // Added empty by migrateV153ToV154.
			}
			if (name == "policies" || name == "policy_values" || name == "policy_assignments") && version < 156 {
				continue // Added by migrateV155ToV156.
			}
			if name == "user_health" && version < 158 {
				continue // Added empty by migrateV157ToV158.
			}
			if (name == "admin_role_assignments" || name == "admin_role_scope_groups") && version < 159 {
				continue // Added by migrateV158ToV159; the copy gives administrators their role.
			}
			if (name == "service_accounts" || name == "api_tokens") && version < 162 {
				continue // Added empty by migrateV161ToV162.
			}
			if (name == "shared_mailboxes" || name == "shared_mailbox_identities") && version < 163 {
				continue // Added empty by migrateV162ToV163.
			}
			if strings.HasPrefix(name, "mcp_") && version < 164 {
				continue // Added empty by migrateV163ToV164.
			}
			return migrationSourceError(name, "required shared table is missing")
		}
	}
	return rows.Err()
}

func migrationSourceForeignKeys(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return migrationSourceError("sqlite", "source contains a foreign-key violation")
	}
	return rows.Err()
}

func migrationCheckLink(ctx context.Context, tx *sql.Tx, link migrationLink, present map[string]bool, required bool) error {
	if !present[link.parent] {
		return migrationSourceError(link.child, "reference target table is missing")
	}
	var join, nonnull []string
	for i, from := range link.from {
		join = append(join, "p."+quoteStoreIdentifier(link.to[i])+"=r."+quoteStoreIdentifier(from))
		nonnull = append(nonnull, "r."+quoteStoreIdentifier(from)+" IS NOT NULL")
	}
	match := strings.Join(join, " AND ")
	if required {
		if err := migrationRejectRows(ctx, tx, link.child, strings.Join(nonnull, " AND ")+` AND NOT EXISTS(SELECT 1 FROM `+quoteStoreIdentifier(link.parent)+` p WHERE `+match+`)`, "required relationship is missing"); err != nil {
			return err
		}
	}
	child, parent := userStorageMigrationTables[link.child], userStorageMigrationTables[link.parent]
	// User lifecycle actor links stay central. An administrator disabling or
	// deleting another user is expected; local profile stubs omit these links.
	if child.destination == migrationUsers && parent.destination == migrationUsers {
		return nil
	}
	if child.owner == "" || parent.owner == "" {
		return nil
	}
	return migrationRejectRows(ctx, tx, link.child, `EXISTS(SELECT 1 FROM `+quoteStoreIdentifier(link.parent)+` p WHERE `+match+` AND (`+child.ownerSQL("", "r")+`) IS NOT (`+parent.ownerSQL("", "p")+`))`, "relationship crosses storage owners")
}

func migrationSourceSequences(ctx context.Context, tx *sql.Tx, present map[string]bool) error {
	if !present["sqlite_sequence"] {
		return nil
	}
	if err := migrationRejectRows(ctx, tx, "sqlite_sequence", `typeof(r.seq)<>'integer' OR r.seq<0`, "invalid AUTOINCREMENT high-water mark"); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT name FROM sqlite_sequence`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if _, known := userStorageMigrationSequences[name]; !known || !present[name] {
			return migrationSourceError("sqlite_sequence", "sequence has no supported destination")
		}
	}
	return rows.Err()
}
