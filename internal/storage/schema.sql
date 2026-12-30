-- Gofer schema
-- Version 1: Initial schema

CREATE TABLE IF NOT EXISTS schema_version (
    version INTEGER PRIMARY KEY,
    applied_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

-- Accounts
CREATE TABLE IF NOT EXISTS accounts (
    id TEXT PRIMARY KEY,
    user_id TEXT REFERENCES users(id) ON DELETE CASCADE,
    provider TEXT NOT NULL DEFAULT 'imap',
    provider_account_id TEXT NOT NULL DEFAULT '',
    email_address TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    color TEXT NOT NULL DEFAULT '',
    initials TEXT NOT NULL DEFAULT '',
    imap_host TEXT NOT NULL DEFAULT '',
    imap_port INTEGER NOT NULL DEFAULT 993,
    imap_tls_mode TEXT NOT NULL DEFAULT 'tls',
    smtp_host TEXT NOT NULL DEFAULT '',
    smtp_port INTEGER NOT NULL DEFAULT 465,
    smtp_tls_mode TEXT NOT NULL DEFAULT 'tls',
    username TEXT NOT NULL DEFAULT '',
    encrypted_password BLOB,
    auth_method TEXT NOT NULL DEFAULT 'plain',
    smtp_username TEXT NOT NULL DEFAULT '',
    encrypted_smtp_password BLOB,
    jmap_session_url TEXT NOT NULL DEFAULT '',
    email_sync_enabled INTEGER NOT NULL DEFAULT 1,
    provider_push_enabled INTEGER NOT NULL DEFAULT 1 CHECK (provider_push_enabled IN (0, 1)),
    email_sync_error TEXT NOT NULL DEFAULT '',
    email_sync_error_at DATETIME,
    is_deleting INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    sort_order INTEGER NOT NULL DEFAULT 0,
    -- 1 when the user hid the account from the sidebar and move targets.
    hidden INTEGER NOT NULL DEFAULT 0,
    -- '' uses the default proxy, 'direct' none, else an outbound_proxies id.
    proxy_id TEXT NOT NULL DEFAULT '',
    -- The name the account's own address sends under; '' uses display_name,
    -- which otherwise only labels the account in Gofer.
    sender_name TEXT NOT NULL DEFAULT '',
    -- The account_identities id new messages start from; '' is the account's
    -- own address.
    default_identity_id TEXT NOT NULL DEFAULT '',
    -- How much mail is downloaded ahead of time and kept on disk: '' when
    -- opened, 'days:N' the last N days, 'all' everything.
    keep_content TEXT NOT NULL DEFAULT '',
    -- How long mail stays on disk after it was last opened: '' always,
    -- 'days:N' N days.
    keep_opened TEXT NOT NULL DEFAULT '',
    -- Set while the person has paused the account: Gofer syncs it only when
    -- they ask.
    sync_paused INTEGER NOT NULL DEFAULT 0 CHECK (sync_paused IN (0, 1))
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_accounts_local_folders ON accounts(COALESCE(user_id, '')) WHERE provider = 'local';

CREATE INDEX IF NOT EXISTS idx_accounts_user ON accounts(user_id);
CREATE INDEX IF NOT EXISTS idx_accounts_provider_identity ON accounts(provider, provider_account_id);

-- Folders
CREATE TABLE IF NOT EXISTS folders (
    id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    parent_id TEXT REFERENCES folders(id) ON DELETE CASCADE,
    remote_id TEXT,
    provider_remote_id TEXT NOT NULL DEFAULT '',
    name TEXT NOT NULL,
    icon TEXT NOT NULL DEFAULT 'folder',
    role TEXT NOT NULL DEFAULT 'custom',
    selectable INTEGER NOT NULL DEFAULT 1,
    sort_order INTEGER NOT NULL DEFAULT 0,
    uid_validity INTEGER,
    uid_next INTEGER,
    sync_cursor TEXT,
    sync_progress_current INTEGER NOT NULL DEFAULT 0,
    sync_progress_started_at DATETIME,
    highest_seen_uid INTEGER NOT NULL DEFAULT 0,
    highest_modseq INTEGER,
    last_full_sync_at DATETIME,
    last_incremental_sync_at DATETIME,
    sync_error TEXT,
    total_count INTEGER NOT NULL DEFAULT 0,
    unread_count INTEGER NOT NULL DEFAULT 0,
    provider_count_drift_first_seen_at DATETIME,
    provider_count_drift_last_seen_at DATETIME,
    provider_count_drift_local_count INTEGER NOT NULL DEFAULT 0,
    provider_count_drift_remote_count INTEGER NOT NULL DEFAULT 0,
    provider_count_drift_cursor TEXT NOT NULL DEFAULT '',
    provider_count_drift_confirmations INTEGER NOT NULL DEFAULT 0,
    last_seen_at DATETIME,
    missing_since DATETIME,
    discovery_state TEXT NOT NULL DEFAULT 'active',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    -- A role the user gave an IMAP folder by hand, which the folder sync puts
    -- before the one the server reports, or gave a Local folder, which has no
    -- server to report one; '' for none.
    role_choice TEXT NOT NULL DEFAULT '',
    mailbox_attributes TEXT,
    flags_metadata_synced INTEGER NOT NULL DEFAULT 0,
    -- The address of the shared mailbox the folder is in; '' for the
    -- account's own folders.
    shared_mailbox TEXT NOT NULL DEFAULT '',
    -- The folder's role inside that shared mailbox: a folder role, or 'root'
    -- for the mailbox's own folder and 'namespace' for the folder that holds
    -- the shared mailboxes. Its role column stays 'custom'.
    shared_role TEXT NOT NULL DEFAULT '',
    -- The folder's own choice about keeping its mail on disk: '' follows the
    -- account (Spam and Trash keep nothing), 'on' or 'off'.
    keep_content TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS folder_id_aliases (
    old_id TEXT PRIMARY KEY,
    new_id TEXT NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_folders_account_provider_remote
ON folders(account_id, provider_remote_id)
WHERE provider_remote_id != '';

CREATE UNIQUE INDEX IF NOT EXISTS idx_folders_account_remote
ON folders(account_id, remote_id)
WHERE provider_remote_id = '' AND COALESCE(remote_id, '') != '';

-- Messages
CREATE TABLE IF NOT EXISTS messages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    internet_message_id TEXT,
    message_id_normalized TEXT NOT NULL DEFAULT '',
    thread_id TEXT,
    thread_parent_id INTEGER REFERENCES messages(id) ON DELETE SET NULL,
    provider_thread_id TEXT,
    in_reply_to TEXT NOT NULL DEFAULT '',
    "references" TEXT NOT NULL DEFAULT '',
    normalized_subject TEXT NOT NULL DEFAULT '',
    subject TEXT NOT NULL DEFAULT '',
    from_name TEXT NOT NULL DEFAULT '',
    from_email TEXT NOT NULL DEFAULT '',
    date_sent DATETIME,
    date_received DATETIME,
    snippet TEXT NOT NULL DEFAULT '',
    preview_text TEXT NOT NULL DEFAULT '',
    body_text_path TEXT,
    body_html_path TEXT,
    body_html_original_path TEXT,
    raw_path TEXT,
    size_bytes INTEGER NOT NULL DEFAULT 0,
    has_attachments INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    list_id TEXT NOT NULL DEFAULT '',
    graph_mailbox TEXT NOT NULL DEFAULT ''
);

-- Conversation threads
CREATE TABLE IF NOT EXISTS threads (
    id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    subject TEXT NOT NULL DEFAULT '',
    normalized_subject TEXT NOT NULL DEFAULT '',
    root_message_id INTEGER REFERENCES messages(id) ON DELETE SET NULL,
    last_message_at DATETIME,
    message_count INTEGER NOT NULL DEFAULT 0,
    unread_count INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Ordered RFC References chain for each message
CREATE TABLE IF NOT EXISTS message_references (
    message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    referenced_message_id TEXT NOT NULL,
    ordinal INTEGER NOT NULL,
    PRIMARY KEY (message_id, ordinal)
);

-- References whose parent message has not arrived yet
CREATE TABLE IF NOT EXISTS unresolved_references (
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    referenced_message_id TEXT NOT NULL,
    child_message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    ordinal INTEGER NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (account_id, referenced_message_id, child_message_id, ordinal)
);

-- Message-to-folder mapping (a message can be in multiple folders/labels)
CREATE TABLE IF NOT EXISTS message_folder_state (
    message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    folder_id TEXT NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
    remote_uid INTEGER,
    is_read INTEGER NOT NULL DEFAULT 0,
    is_starred INTEGER NOT NULL DEFAULT 0,
    is_flagged INTEGER NOT NULL DEFAULT 0,
    is_draft INTEGER NOT NULL DEFAULT 0,
    is_deleted INTEGER NOT NULL DEFAULT 0,
    is_archived INTEGER NOT NULL DEFAULT 0,
    synced_at DATETIME,
    remote_message_id TEXT,
    message_date DATETIME,
    message_has_attachments INTEGER NOT NULL DEFAULT 0,
    deleted_at DATETIME,
    remote_keywords TEXT,
    -- 1 for a copy that joined a message already stored from another copy,
    -- which the message's details and body are never taken from.
    is_further_copy INTEGER NOT NULL DEFAULT 0 CHECK (is_further_copy IN (0, 1)),
    PRIMARY KEY (message_id, folder_id)
);

-- Further provider copies of a message in a folder whose state belongs to
-- another copy, such as both copies of mail sent to oneself in Trash.
CREATE TABLE IF NOT EXISTS message_folder_copies (
    message_id INTEGER NOT NULL,
    folder_id TEXT NOT NULL,
    remote_message_id TEXT NOT NULL CHECK (remote_message_id != ''),
    PRIMARY KEY (message_id, folder_id, remote_message_id),
    FOREIGN KEY (message_id, folder_id) REFERENCES message_folder_state(message_id, folder_id) ON DELETE CASCADE
);

-- Further IMAP copies of a message in a folder whose state has another copy's
-- UID, such as mail delivered twice.
CREATE TABLE IF NOT EXISTS imap_folder_copies (
    message_id INTEGER NOT NULL,
    folder_id TEXT NOT NULL,
    remote_uid INTEGER NOT NULL CHECK (remote_uid > 0),
    PRIMARY KEY (folder_id, remote_uid),
    FOREIGN KEY (message_id, folder_id) REFERENCES message_folder_state(message_id, folder_id) ON DELETE CASCADE
);

-- JMAP keywords belong to an Email, which may appear in multiple mailboxes.
-- A legacy row with an empty copy ID has unknown copy provenance.
CREATE TABLE IF NOT EXISTS message_provider_keywords (
    message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    remote_message_id TEXT NOT NULL,
    keywords TEXT NOT NULL,
    fetched INTEGER NOT NULL,
    PRIMARY KEY (message_id, remote_message_id)
);

CREATE TABLE IF NOT EXISTS folder_thread_state (
    folder_id TEXT NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
    thread_key TEXT NOT NULL,
    head_message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    last_message_at DATETIME,
    thread_count INTEGER NOT NULL DEFAULT 1,
    thread_is_read INTEGER NOT NULL DEFAULT 1,
    thread_is_starred INTEGER NOT NULL DEFAULT 0,
    thread_has_attachments INTEGER NOT NULL DEFAULT 0,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (folder_id, thread_key)
);

-- Recipients (normalized, not JSON)
CREATE TABLE IF NOT EXISTS message_recipients (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    email TEXT NOT NULL DEFAULT ''
);

-- Attachments
CREATE TABLE IF NOT EXISTS attachments (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    filename TEXT NOT NULL DEFAULT '',
    content_type TEXT NOT NULL DEFAULT 'application/octet-stream',
    size_bytes INTEGER NOT NULL DEFAULT 0,
    content_id TEXT,
    inline INTEGER NOT NULL DEFAULT 0,
    storage_path TEXT NOT NULL,
    sha256 TEXT,
    provider_remote_id TEXT NOT NULL DEFAULT ''
);

-- Labels
CREATE TABLE IF NOT EXISTS labels (
    id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    color TEXT NOT NULL DEFAULT '',
    provider_id TEXT NOT NULL DEFAULT '',
    provider_type TEXT NOT NULL DEFAULT '',
    is_system INTEGER NOT NULL DEFAULT 0,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Message-label mapping
CREATE TABLE IF NOT EXISTS message_labels (
    message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    label_id TEXT NOT NULL REFERENCES labels(id) ON DELETE CASCADE,
    PRIMARY KEY (message_id, label_id)
);

-- The provider copies carrying each label of a message with more than one
-- copy, such as both copies of mail sent to oneself. The message shows the
-- labels of all its copies; each copy's sync replaces only its own.
CREATE TABLE IF NOT EXISTS message_label_copies (
    message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    label_id TEXT NOT NULL REFERENCES labels(id) ON DELETE CASCADE,
    remote_message_id TEXT NOT NULL CHECK (remote_message_id != ''),
    PRIMARY KEY (message_id, label_id, remote_message_id)
);

CREATE TABLE IF NOT EXISTS label_sync_state (
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    provider_type TEXT NOT NULL,
    scope TEXT NOT NULL DEFAULT '',
    cursor TEXT NOT NULL DEFAULT '',
    last_full_sync_at DATETIME,
    last_success_at DATETIME,
    last_error TEXT NOT NULL DEFAULT '',
    last_run_started_at DATETIME,
    last_run_finished_at DATETIME,
    last_total_messages INTEGER NOT NULL DEFAULT 0,
    last_synced_messages INTEGER NOT NULL DEFAULT 0,
    last_with_labels INTEGER NOT NULL DEFAULT 0,
    last_without_labels INTEGER NOT NULL DEFAULT 0,
    last_missing_provider_messages INTEGER NOT NULL DEFAULT 0,
    last_skipped_messages INTEGER NOT NULL DEFAULT 0,
    last_failed_messages INTEGER NOT NULL DEFAULT 0,
    last_pending_mutations INTEGER NOT NULL DEFAULT 0,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (account_id, provider_type, scope)
);

CREATE TABLE IF NOT EXISTS label_mutation_queue (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    folder_id TEXT NOT NULL DEFAULT '',
    provider_type TEXT NOT NULL,
    operation TEXT NOT NULL,
    label_name TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    next_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_error TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    action_id TEXT NOT NULL DEFAULT '',
    action_kind TEXT NOT NULL DEFAULT '',
    action_source TEXT NOT NULL DEFAULT '',
    action_rule_id TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS gmail_message_fetch_queue (
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    provider_message_id TEXT NOT NULL,
    history_id TEXT NOT NULL DEFAULT '',
    attempts INTEGER NOT NULL DEFAULT 1,
    next_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_error TEXT NOT NULL DEFAULT '',
    first_seen_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (account_id, provider_message_id)
);

CREATE TABLE IF NOT EXISTS message_mutations (
    id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    folder_id TEXT NOT NULL DEFAULT '',
    provider_type TEXT NOT NULL CHECK (provider_type IN ('gmail', 'outlook', 'imap', 'jmap')),
    kind TEXT NOT NULL CHECK (kind IN ('read', 'starred', 'move', 'delete')),
    target_value INTEGER NOT NULL CHECK (target_value IN (0, 1)),
    destination_folder_id TEXT NOT NULL DEFAULT '',
    source_uid_validity INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processing', 'failed', 'applied')),
    attempt_count INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    locked_at DATETIME,
    next_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    action_id TEXT NOT NULL DEFAULT '',
    action_kind TEXT NOT NULL DEFAULT '',
    action_source TEXT NOT NULL DEFAULT '',
    action_rule_id TEXT NOT NULL DEFAULT '',
    target_flag_color INTEGER NOT NULL DEFAULT 0 CHECK (target_flag_color BETWEEN 0 AND 7),
    target_flag_copy TEXT NOT NULL DEFAULT '',
    UNIQUE(message_id, kind, folder_id)
);

CREATE TABLE IF NOT EXISTS label_aliases (
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    provider_type TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    display_name TEXT NOT NULL,
    color TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (account_id, provider_type, provider_id)
);

-- Keep legacy identities so saved rule or filter references can be identified.
CREATE TABLE IF NOT EXISTS retired_keyword_labels (
    id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    provider_id TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS gmail_poll_state (
    account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    profile_history_id TEXT NOT NULL DEFAULT '',
    last_checked_at DATETIME,
    last_changed_at DATETIME,
    last_error TEXT NOT NULL DEFAULT '',
    consecutive_errors INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Sync state per account+folder
CREATE TABLE IF NOT EXISTS sync_state (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    folder_id TEXT REFERENCES folders(id) ON DELETE CASCADE,
    cursor TEXT,
    last_success_at DATETIME,
    last_error TEXT,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Canonical maintained search index used by the mail list filters.
CREATE VIRTUAL TABLE IF NOT EXISTS message_search USING fts5(
    account_id UNINDEXED,
    thread_key UNINDEXED,
    subject,
    sender,
    recipients,
    snippet,
    body,
    attachment_names,
    tokenize='unicode61 remove_diacritics 2'
);

-- Indexes

CREATE INDEX IF NOT EXISTS idx_folders_account
ON folders(account_id, sort_order);

CREATE INDEX IF NOT EXISTS idx_folders_account_role
ON folders(account_id, role);

CREATE INDEX IF NOT EXISTS idx_folders_role_account
ON folders(role, account_id, id);

CREATE INDEX IF NOT EXISTS idx_messages_account_date
ON messages(account_id, date_received DESC);

CREATE INDEX IF NOT EXISTS idx_messages_account_date_id
ON messages(account_id, date_received DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_messages_thread
ON messages(account_id, thread_id);

CREATE INDEX IF NOT EXISTS idx_messages_thread_date
ON messages(account_id, thread_id, date_received);

CREATE INDEX IF NOT EXISTS idx_messages_msgid_norm
ON messages(account_id, message_id_normalized);

CREATE INDEX IF NOT EXISTS idx_messages_thread_parent
ON messages(thread_parent_id);

CREATE INDEX IF NOT EXISTS idx_threads_account_last
ON threads(account_id, last_message_at DESC);

CREATE INDEX IF NOT EXISTS idx_threads_subject
ON threads(account_id, normalized_subject, last_message_at DESC);

CREATE INDEX IF NOT EXISTS idx_threads_root_message
ON threads(root_message_id);

CREATE INDEX IF NOT EXISTS idx_message_references_ref
ON message_references(referenced_message_id);

CREATE INDEX IF NOT EXISTS idx_unresolved_references_ref
ON unresolved_references(account_id, referenced_message_id);

CREATE INDEX IF NOT EXISTS idx_unresolved_references_child
ON unresolved_references(child_message_id);

CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_account_internet_msg_id
ON messages(account_id, internet_message_id, graph_mailbox);

CREATE INDEX IF NOT EXISTS idx_folder_state_folder_date
ON message_folder_state(folder_id, synced_at DESC);

CREATE INDEX IF NOT EXISTS idx_folder_state_folder_deleted_msg
ON message_folder_state(folder_id, is_deleted, message_id);

CREATE INDEX IF NOT EXISTS idx_folder_state_starred_deleted_msg
ON message_folder_state(is_starred, is_deleted, message_id);

CREATE INDEX IF NOT EXISTS idx_folder_thread_state_folder_last
ON folder_thread_state(folder_id, last_message_at DESC, head_message_id DESC);

CREATE INDEX IF NOT EXISTS idx_folder_thread_state_account
ON folder_thread_state(account_id);

CREATE INDEX IF NOT EXISTS idx_folder_thread_state_head
ON folder_thread_state(head_message_id);

-- Incremental maintenance of folder_thread_state (see folder_thread_tracking.go).
CREATE TABLE IF NOT EXISTS folder_thread_dirty (
    folder_id TEXT NOT NULL,
    thread_key TEXT NOT NULL,
    PRIMARY KEY (folder_id, thread_key)
) WITHOUT ROWID;

-- Conversations whose set of messages changed. A summary counts its whole
-- conversation, so a flush refreshes such a conversation in every folder
-- that lists it, not only in the folder that changed.
CREATE TABLE IF NOT EXISTS folder_conversation_dirty (
    account_id TEXT NOT NULL,
    thread_id TEXT NOT NULL,
    PRIMARY KEY (account_id, thread_id)
) WITHOUT ROWID;

-- Covers the filters answered from summaries (unread, starred, attachments,
-- conversations, account), so their counts read only this index.
CREATE INDEX IF NOT EXISTS idx_folder_thread_state_flags
ON folder_thread_state(folder_id, thread_is_read, thread_is_starred, thread_has_attachments, thread_count, account_id);

CREATE TRIGGER IF NOT EXISTS folder_thread_track_state_insert
AFTER INSERT ON message_folder_state
BEGIN
    INSERT INTO folder_thread_dirty(folder_id, thread_key)
    SELECT NEW.folder_id, COALESCE(NULLIF(m.thread_id, ''), printf('msg:%d', m.id))
    FROM messages m WHERE m.id = NEW.message_id
      AND NOT EXISTS(SELECT 1 FROM folder_thread_dirty w WHERE w.folder_id = NEW.folder_id AND w.thread_key = '*')
    ON CONFLICT DO NOTHING;
    INSERT INTO folder_conversation_dirty(account_id, thread_id)
    SELECT m.account_id, m.thread_id FROM messages m
    WHERE m.id = NEW.message_id AND NEW.is_deleted = 0 AND COALESCE(m.thread_id, '') <> ''
    ON CONFLICT DO NOTHING;
END;

CREATE TRIGGER IF NOT EXISTS folder_thread_track_state_update
AFTER UPDATE ON message_folder_state
WHEN OLD.is_read IS NOT NEW.is_read OR OLD.is_starred IS NOT NEW.is_starred
  OR OLD.is_deleted IS NOT NEW.is_deleted OR OLD.folder_id IS NOT NEW.folder_id
  OR OLD.message_id IS NOT NEW.message_id
BEGIN
    INSERT INTO folder_thread_dirty(folder_id, thread_key)
    SELECT OLD.folder_id, COALESCE(NULLIF(m.thread_id, ''), printf('msg:%d', m.id))
    FROM messages m WHERE m.id = OLD.message_id
      AND NOT EXISTS(SELECT 1 FROM folder_thread_dirty w WHERE w.folder_id = OLD.folder_id AND w.thread_key = '*')
    ON CONFLICT DO NOTHING;
    INSERT INTO folder_thread_dirty(folder_id, thread_key)
    SELECT NEW.folder_id, COALESCE(NULLIF(m.thread_id, ''), printf('msg:%d', m.id))
    FROM messages m WHERE m.id = NEW.message_id
      AND NOT EXISTS(SELECT 1 FROM folder_thread_dirty w WHERE w.folder_id = NEW.folder_id AND w.thread_key = '*')
    ON CONFLICT DO NOTHING;
    INSERT INTO folder_conversation_dirty(account_id, thread_id)
    SELECT m.account_id, m.thread_id FROM messages m
    WHERE m.id IN (OLD.message_id, NEW.message_id) AND COALESCE(m.thread_id, '') <> ''
      AND (OLD.is_deleted IS NOT NEW.is_deleted OR OLD.message_id IS NOT NEW.message_id)
    ON CONFLICT DO NOTHING;
END;

CREATE TRIGGER IF NOT EXISTS folder_thread_track_state_delete
AFTER DELETE ON message_folder_state
BEGIN
    INSERT INTO folder_thread_dirty(folder_id, thread_key)
    SELECT OLD.folder_id, COALESCE(NULLIF(m.thread_id, ''), printf('msg:%d', m.id))
    FROM messages m WHERE m.id = OLD.message_id
      AND NOT EXISTS(SELECT 1 FROM folder_thread_dirty w WHERE w.folder_id = OLD.folder_id AND w.thread_key = '*')
    ON CONFLICT DO NOTHING;
    INSERT INTO folder_conversation_dirty(account_id, thread_id)
    SELECT m.account_id, m.thread_id FROM messages m
    WHERE m.id = OLD.message_id AND OLD.is_deleted = 0 AND COALESCE(m.thread_id, '') <> ''
    ON CONFLICT DO NOTHING;
END;

CREATE TRIGGER IF NOT EXISTS folder_thread_track_message_update
AFTER UPDATE OF thread_id, date_received, has_attachments ON messages
WHEN OLD.thread_id IS NOT NEW.thread_id OR OLD.date_received IS NOT NEW.date_received
  OR OLD.has_attachments IS NOT NEW.has_attachments
BEGIN
    INSERT INTO folder_thread_dirty(folder_id, thread_key)
    SELECT mfs.folder_id, COALESCE(NULLIF(OLD.thread_id, ''), printf('msg:%d', OLD.id))
    FROM message_folder_state mfs WHERE mfs.message_id = OLD.id
      AND NOT EXISTS(SELECT 1 FROM folder_thread_dirty w WHERE w.folder_id = mfs.folder_id AND w.thread_key = '*')
    ON CONFLICT DO NOTHING;
    INSERT INTO folder_thread_dirty(folder_id, thread_key)
    SELECT mfs.folder_id, COALESCE(NULLIF(NEW.thread_id, ''), printf('msg:%d', NEW.id))
    FROM message_folder_state mfs WHERE mfs.message_id = NEW.id
      AND NOT EXISTS(SELECT 1 FROM folder_thread_dirty w WHERE w.folder_id = mfs.folder_id AND w.thread_key = '*')
    ON CONFLICT DO NOTHING;
    INSERT INTO folder_conversation_dirty(account_id, thread_id)
    SELECT OLD.account_id, OLD.thread_id
    WHERE OLD.thread_id IS NOT NEW.thread_id AND COALESCE(OLD.thread_id, '') <> ''
    UNION ALL
    SELECT NEW.account_id, NEW.thread_id
    WHERE OLD.thread_id IS NOT NEW.thread_id AND COALESCE(NEW.thread_id, '') <> ''
    ON CONFLICT DO NOTHING;
END;

-- Runs before the cascade removes the message's folder states, while its
-- conversation is still known.
CREATE TRIGGER IF NOT EXISTS folder_thread_track_message_delete
BEFORE DELETE ON messages
BEGIN
    INSERT INTO folder_thread_dirty(folder_id, thread_key)
    SELECT mfs.folder_id, COALESCE(NULLIF(OLD.thread_id, ''), printf('msg:%d', OLD.id))
    FROM message_folder_state mfs WHERE mfs.message_id = OLD.id
      AND NOT EXISTS(SELECT 1 FROM folder_thread_dirty w WHERE w.folder_id = mfs.folder_id AND w.thread_key = '*')
    ON CONFLICT DO NOTHING;
    INSERT INTO folder_conversation_dirty(account_id, thread_id)
    SELECT OLD.account_id, OLD.thread_id WHERE COALESCE(OLD.thread_id, '') <> ''
    ON CONFLICT DO NOTHING;
END;

-- Message-by-message folder lists (see folder_message_list.go).
CREATE TRIGGER IF NOT EXISTS message_folder_state_copy_message_insert
AFTER INSERT ON message_folder_state
BEGIN
    UPDATE message_folder_state
    SET (message_date, message_has_attachments) =
        (SELECT m.date_received, COALESCE(m.has_attachments, 0) FROM messages m WHERE m.id = NEW.message_id)
    WHERE message_id = NEW.message_id AND folder_id = NEW.folder_id
      AND EXISTS(SELECT 1 FROM messages m WHERE m.id = NEW.message_id);
END;

CREATE TRIGGER IF NOT EXISTS message_folder_state_copy_message_update
AFTER UPDATE OF message_id ON message_folder_state
WHEN OLD.message_id IS NOT NEW.message_id
BEGIN
    UPDATE message_folder_state
    SET (message_date, message_has_attachments) =
        (SELECT m.date_received, COALESCE(m.has_attachments, 0) FROM messages m WHERE m.id = NEW.message_id)
    WHERE message_id = NEW.message_id AND folder_id = NEW.folder_id
      AND EXISTS(SELECT 1 FROM messages m WHERE m.id = NEW.message_id);
END;

CREATE TRIGGER IF NOT EXISTS message_folder_state_follow_message
AFTER UPDATE OF date_received, has_attachments ON messages
WHEN OLD.date_received IS NOT NEW.date_received OR OLD.has_attachments IS NOT NEW.has_attachments
BEGIN
    UPDATE message_folder_state
    SET message_date = NEW.date_received, message_has_attachments = COALESCE(NEW.has_attachments, 0)
    WHERE message_id = NEW.id;
END;

CREATE INDEX IF NOT EXISTS idx_message_folder_state_list
ON message_folder_state(folder_id, is_deleted, message_date DESC, message_id DESC);

-- When folder states were marked deleted (folder_state_deleted_at.go).
CREATE TRIGGER IF NOT EXISTS message_folder_state_deleted_at_insert
AFTER INSERT ON message_folder_state
WHEN NEW.is_deleted = 1 AND NEW.deleted_at IS NULL
BEGIN
    UPDATE message_folder_state SET deleted_at = CURRENT_TIMESTAMP
    WHERE message_id = NEW.message_id AND folder_id = NEW.folder_id;
END;

CREATE TRIGGER IF NOT EXISTS message_folder_state_deleted_at_update
AFTER UPDATE OF is_deleted ON message_folder_state
WHEN OLD.is_deleted IS NOT NEW.is_deleted
BEGIN
    UPDATE message_folder_state
    SET deleted_at = CASE WHEN NEW.is_deleted = 1 THEN CURRENT_TIMESTAMP END
    WHERE message_id = NEW.message_id AND folder_id = NEW.folder_id;
END;

CREATE INDEX IF NOT EXISTS idx_message_folder_state_deleted_at
ON message_folder_state(deleted_at) WHERE is_deleted = 1;

-- Covers the filters a message list answers from its folder states (unread,
-- starred, attachments), so their counts read only this index.
CREATE INDEX IF NOT EXISTS idx_message_folder_state_flags
ON message_folder_state(folder_id, is_deleted, is_read, is_starred, message_has_attachments);

CREATE UNIQUE INDEX IF NOT EXISTS idx_folder_uid
ON message_folder_state(folder_id, remote_uid);

CREATE INDEX IF NOT EXISTS idx_message_folder_state_remote_message
ON message_folder_state(remote_message_id) WHERE remote_message_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_imap_folder_copies_message
ON imap_folder_copies(message_id, folder_id);

CREATE INDEX IF NOT EXISTS idx_message_folder_copies_remote_message
ON message_folder_copies(remote_message_id);

CREATE INDEX IF NOT EXISTS idx_recipients_email
ON message_recipients(email);

CREATE INDEX IF NOT EXISTS idx_recipients_message
ON message_recipients(message_id);

-- Contacts' mail counts look up messages by normalized address.
CREATE INDEX IF NOT EXISTS idx_recipients_contact_email
ON message_recipients(lower(trim(email)), message_id);

CREATE INDEX IF NOT EXISTS idx_messages_contact_email
ON messages(lower(trim(from_email)), account_id);

CREATE INDEX IF NOT EXISTS idx_attachments_message
ON attachments(message_id);
CREATE INDEX IF NOT EXISTS idx_attachments_message_provider_remote
ON attachments(message_id, provider_remote_id);

CREATE INDEX IF NOT EXISTS idx_sync_state_account
ON sync_state(account_id, folder_id);

CREATE INDEX IF NOT EXISTS idx_message_labels_message
ON message_labels(message_id);

CREATE INDEX IF NOT EXISTS idx_message_labels_label
ON message_labels(label_id);

CREATE INDEX IF NOT EXISTS idx_labels_account_name
ON labels(account_id, name COLLATE NOCASE);

CREATE INDEX IF NOT EXISTS idx_labels_account_provider
ON labels(account_id, provider_type, provider_id);

CREATE INDEX IF NOT EXISTS idx_label_sync_state_account
ON label_sync_state(account_id, provider_type);

CREATE INDEX IF NOT EXISTS idx_label_mutation_queue_due
ON label_mutation_queue(account_id, provider_type, next_attempt_at);

CREATE UNIQUE INDEX IF NOT EXISTS idx_label_mutation_queue_unique
ON label_mutation_queue(message_id, provider_type, operation, label_name COLLATE NOCASE);

CREATE INDEX IF NOT EXISTS idx_gmail_message_fetch_queue_due
ON gmail_message_fetch_queue(account_id, next_attempt_at);

CREATE INDEX IF NOT EXISTS idx_message_mutations_due
ON message_mutations(status, next_attempt_at, created_at);

CREATE INDEX IF NOT EXISTS idx_message_mutations_account
ON message_mutations(account_id, status, next_attempt_at);

CREATE INDEX IF NOT EXISTS idx_message_mutations_action
ON message_mutations(action_id) WHERE action_id != '';

CREATE INDEX IF NOT EXISTS idx_label_mutation_queue_action
ON label_mutation_queue(action_id) WHERE action_id != '';

CREATE INDEX IF NOT EXISTS idx_label_aliases_display
ON label_aliases(account_id, provider_type, display_name COLLATE NOCASE);

CREATE INDEX IF NOT EXISTS idx_gmail_poll_state_checked
ON gmail_poll_state(last_checked_at);

-- Application settings
CREATE TABLE IF NOT EXISTS app_settings (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    key TEXT NOT NULL,
    value TEXT NOT NULL,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (user_id, key)
);

CREATE TABLE IF NOT EXISTS remote_content_senders (
    sender_email TEXT PRIMARY KEY,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS remote_content_messages (
    message_id INTEGER PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE
);

-- Users (application-level authentication)
CREATE TABLE IF NOT EXISTS users (
    id TEXT PRIMARY KEY,
    username TEXT NOT NULL,
    username_normalized TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    avatar_url TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('pending', 'active', 'disabled')),
    auth_version INTEGER NOT NULL DEFAULT 1 CHECK (auth_version > 0),
    mfa_required INTEGER NOT NULL DEFAULT 0 CHECK (mfa_required IN (0, 1)),
    passkey_totp_required INTEGER NOT NULL DEFAULT 1 CHECK (passkey_totp_required IN (0, 1)),
    mfa_passkey_counts INTEGER NOT NULL DEFAULT 0 CHECK (mfa_passkey_counts IN (0, 1)),
    last_login_at DATETIME,
    disabled_at DATETIME,
    disabled_by TEXT REFERENCES users(id) ON DELETE SET NULL,
    password_reset_requested_at DATETIME,
    deletion_pending INTEGER NOT NULL DEFAULT 0 CHECK (deletion_pending IN (0, 1)),
    deletion_started_at DATETIME,
    deletion_started_by TEXT REFERENCES users(id) ON DELETE SET NULL,
    user_type TEXT NOT NULL DEFAULT 'webmail' CHECK (user_type IN ('webmail', 'management')),
    is_admin INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CHECK (username = trim(username)),
    CHECK (length(username) BETWEEN 3 AND 32),
    CHECK (username NOT GLOB '*[^A-Za-z0-9._-]*'),
    CHECK (substr(username, 1, 1) GLOB '[A-Za-z0-9]'),
    CHECK (substr(username, -1, 1) GLOB '[A-Za-z0-9]'),
    CHECK (username_normalized = lower(username))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_users_username_normalized
    ON users(username_normalized);

CREATE INDEX IF NOT EXISTS idx_users_status ON users(status);

CREATE TRIGGER IF NOT EXISTS users_management_type_insert
BEFORE INSERT ON users
WHEN NEW.is_admin = 1 AND NEW.user_type != 'management'
BEGIN
    SELECT RAISE(ABORT, 'administrator must be a management user');
END;

CREATE TRIGGER IF NOT EXISTS users_management_type_update
BEFORE UPDATE OF is_admin, user_type ON users
WHEN NEW.is_admin = 1 AND NEW.user_type != 'management'
 AND (OLD.is_admin != NEW.is_admin OR OLD.user_type != NEW.user_type)
BEGIN
    SELECT RAISE(ABORT, 'administrator must be a management user');
END;

CREATE TRIGGER IF NOT EXISTS users_management_admin_insert
BEFORE INSERT ON users
WHEN NEW.user_type = 'management' AND NEW.is_admin != 1
BEGIN
    SELECT RAISE(ABORT, 'management user must be an administrator');
END;

CREATE TRIGGER IF NOT EXISTS users_management_admin_update
BEFORE UPDATE OF is_admin, user_type ON users
WHEN NEW.user_type = 'management' AND NEW.is_admin != 1
 AND (OLD.is_admin != NEW.is_admin OR OLD.user_type != NEW.user_type)
BEGIN
    SELECT RAISE(ABORT, 'management user must be an administrator');
END;

CREATE TRIGGER IF NOT EXISTS users_management_mailbox_update
BEFORE UPDATE OF user_type ON users
WHEN NEW.user_type = 'management'
 AND EXISTS (SELECT 1 FROM accounts WHERE user_id = NEW.id)
BEGIN
    SELECT RAISE(ABORT, 'management user cannot own a mailbox');
END;

CREATE TRIGGER IF NOT EXISTS users_deletion_state_update
BEFORE UPDATE OF status, user_type, is_admin, deletion_pending ON users
WHEN NEW.deletion_pending = 1
 AND (NEW.status != 'disabled' OR NEW.user_type != 'webmail' OR NEW.is_admin != 0)
BEGIN
    SELECT RAISE(ABORT, 'pending deletion requires a disabled webmail user');
END;

CREATE TRIGGER IF NOT EXISTS accounts_management_owner_insert
BEFORE INSERT ON accounts
WHEN NEW.user_id IS NOT NULL
 AND EXISTS (SELECT 1 FROM users WHERE id = NEW.user_id AND user_type != 'webmail')
BEGIN
    SELECT RAISE(ABORT, 'management user cannot own a mailbox');
END;

CREATE TRIGGER IF NOT EXISTS accounts_management_owner_update
BEFORE UPDATE OF user_id ON accounts
WHEN NEW.user_id IS NOT NULL
 AND EXISTS (SELECT 1 FROM users WHERE id = NEW.user_id AND user_type != 'webmail')
BEGIN
    SELECT RAISE(ABORT, 'management user cannot own a mailbox');
END;

-- OAuth credentials for one exact Gmail or Outlook mailbox account. The
-- plaintext token columns are retained empty for one compatibility release so
-- upgraded rows can be encrypted after the application secret is loaded.
CREATE TABLE IF NOT EXISTS oauth_accounts (
    id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL UNIQUE REFERENCES accounts(id) ON DELETE CASCADE,
    provider TEXT NOT NULL,
    provider_account_id TEXT NOT NULL CHECK (provider_account_id <> ''),
    access_token TEXT NOT NULL DEFAULT '',
    refresh_token TEXT NOT NULL DEFAULT '',
    access_token_ciphertext BLOB CHECK (access_token_ciphertext IS NULL OR length(access_token_ciphertext) > 0),
    refresh_token_ciphertext BLOB CHECK (refresh_token_ciphertext IS NULL OR length(refresh_token_ciphertext) > 0),
    key_version INTEGER CHECK (key_version IS NULL OR key_version > 0),
    token_type TEXT NOT NULL DEFAULT 'Bearer',
    expires_at DATETIME,
    scopes TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CHECK (
        (key_version IS NULL AND access_token_ciphertext IS NULL AND refresh_token_ciphertext IS NULL)
        OR
        (key_version IS NOT NULL AND access_token = '' AND refresh_token = '')
    )
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_oauth_provider_account
    ON oauth_accounts(provider, provider_account_id);

CREATE INDEX IF NOT EXISTS idx_oauth_accounts_account
    ON oauth_accounts(account_id);

-- Sessions
CREATE TABLE IF NOT EXISTS sessions (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE CHECK (length(token_hash) = 64 AND token_hash NOT GLOB '*[^0-9a-f]*'),
    auth_version INTEGER NOT NULL CHECK (auth_version > 0),
    authentication_method TEXT NOT NULL CHECK (authentication_method IN ('legacy', 'password', 'passkey', 'totp', 'recovery_code', 'federated_google', 'federated_microsoft', 'federated_oidc', 'mail_password')),
    assurance_level TEXT NOT NULL CHECK (assurance_level IN ('legacy', 'single_factor', 'multi_factor', 'phishing_resistant')),
    user_agent TEXT NOT NULL DEFAULT '',
    authenticated_at DATETIME NOT NULL,
    last_used_at DATETIME NOT NULL,
    idle_expires_at DATETIME NOT NULL,
    absolute_expires_at DATETIME NOT NULL,
    step_up_at DATETIME,
    step_up_method TEXT NOT NULL DEFAULT '' CHECK (step_up_method IN ('', 'password', 'passkey', 'totp', 'recovery_code', 'federated_google', 'federated_microsoft', 'federated_oidc', 'mail_password')),
    revoked_at DATETIME,
    revoked_by TEXT REFERENCES users(id) ON DELETE SET NULL,
    revocation_reason TEXT NOT NULL DEFAULT '' CHECK (revocation_reason IN ('', 'logout', 'user_disabled', 'user_status_changed', 'credential_reset', 'admin_action', 'expired', 'rotation', 'role_changed')),
    created_at DATETIME NOT NULL,
    CHECK (
        (revoked_at IS NULL AND revocation_reason = '')
        OR (revoked_at IS NOT NULL AND revocation_reason <> '')
    ),
    CHECK (
        (step_up_at IS NULL AND step_up_method = '')
        OR (step_up_at IS NOT NULL AND step_up_method <> '')
    ),
    CHECK (revoked_at IS NOT NULL OR revoked_by IS NULL)
);

CREATE INDEX IF NOT EXISTS idx_sessions_user
    ON sessions(user_id);

CREATE INDEX IF NOT EXISTS idx_sessions_active_user
    ON sessions(user_id, revoked_at, absolute_expires_at);

CREATE INDEX IF NOT EXISTS idx_sessions_cleanup
    ON sessions(revoked_at, idle_expires_at, absolute_expires_at);

-- Application-login provider identities. Mailbox OAuth credentials remain separate.
CREATE TABLE IF NOT EXISTS auth_identities (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider TEXT NOT NULL CHECK (provider IN ('google', 'microsoft', 'oidc')),
    issuer TEXT NOT NULL CHECK (issuer <> ''),
    subject TEXT NOT NULL CHECK (subject <> ''),
    email TEXT NOT NULL DEFAULT '',
    email_verified INTEGER NOT NULL DEFAULT 0 CHECK (email_verified IN (0, 1)),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    linked_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_used_at DATETIME,
    UNIQUE (issuer, subject)
);

CREATE INDEX IF NOT EXISTS idx_auth_identities_user
    ON auth_identities(user_id);

CREATE TRIGGER IF NOT EXISTS users_management_identity_update
BEFORE UPDATE OF user_type ON users
WHEN NEW.user_type = 'management'
 AND EXISTS (SELECT 1 FROM auth_identities WHERE user_id = NEW.id)
BEGIN
    SELECT RAISE(ABORT, 'management user cannot own an application sign-in identity');
END;

CREATE TRIGGER IF NOT EXISTS auth_identities_management_owner_insert
BEFORE INSERT ON auth_identities
WHEN EXISTS (SELECT 1 FROM users WHERE id = NEW.user_id AND user_type != 'webmail')
BEGIN
    SELECT RAISE(ABORT, 'management user cannot own an application sign-in identity');
END;

CREATE TRIGGER IF NOT EXISTS auth_identities_management_owner_update
BEFORE UPDATE OF user_id ON auth_identities
WHEN EXISTS (SELECT 1 FROM users WHERE id = NEW.user_id AND user_type != 'webmail')
BEGIN
    SELECT RAISE(ABORT, 'management user cannot own an application sign-in identity');
END;

-- The mail account whose address and password also sign someone in, with the
-- server and username it was turned on for (internal/storage/mail_logins.go).
CREATE TABLE IF NOT EXISTS mail_logins (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL UNIQUE CHECK (account_id <> ''),
    address TEXT NOT NULL CHECK (instr(address, '@') > 1),
    address_normalized TEXT NOT NULL UNIQUE CHECK (address_normalized = lower(trim(address_normalized)) AND instr(address_normalized, '@') > 1),
    provider TEXT NOT NULL CHECK (provider IN ('imap', 'jmap')),
    username TEXT NOT NULL CHECK (username <> ''),
    imap_host TEXT NOT NULL DEFAULT '',
    imap_port INTEGER NOT NULL DEFAULT 0,
    imap_tls_mode TEXT NOT NULL DEFAULT '',
    jmap_session_url TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_used_at DATETIME,
    CHECK (
        (provider = 'imap' AND imap_host <> '' AND imap_port > 0 AND imap_tls_mode <> '' AND jmap_session_url = '')
        OR (provider = 'jmap' AND jmap_session_url <> '' AND imap_host = '' AND imap_port = 0 AND imap_tls_mode = '')
    )
);

CREATE TRIGGER IF NOT EXISTS users_management_mail_login_update
BEFORE UPDATE OF user_type ON users
WHEN NEW.user_type = 'management'
 AND EXISTS (SELECT 1 FROM mail_logins WHERE user_id = NEW.id)
BEGIN
    SELECT RAISE(ABORT, 'management user cannot own a login account');
END;

CREATE TRIGGER IF NOT EXISTS mail_logins_management_owner_insert
BEFORE INSERT ON mail_logins
WHEN EXISTS (SELECT 1 FROM users WHERE id = NEW.user_id AND user_type != 'webmail')
BEGIN
    SELECT RAISE(ABORT, 'management user cannot own a login account');
END;

CREATE TRIGGER IF NOT EXISTS mail_logins_management_owner_update
BEFORE UPDATE OF user_id ON mail_logins
WHEN EXISTS (SELECT 1 FROM users WHERE id = NEW.user_id AND user_type != 'webmail')
BEGIN
    SELECT RAISE(ABORT, 'management user cannot own a login account');
END;

-- The mail server people sign in with for each address domain, and how its
-- usernames are made from the address (internal/storage/mail_login_servers.go).
CREATE TABLE IF NOT EXISTS mail_login_servers (
    domain TEXT PRIMARY KEY CHECK (domain <> '' AND domain = lower(trim(domain)) AND instr(domain, '@') = 0),
    provider TEXT NOT NULL CHECK (provider IN ('imap', 'jmap')),
    imap_host TEXT NOT NULL DEFAULT '',
    imap_port INTEGER NOT NULL DEFAULT 0,
    imap_tls_mode TEXT NOT NULL DEFAULT '',
    smtp_host TEXT NOT NULL DEFAULT '',
    smtp_port INTEGER NOT NULL DEFAULT 0,
    smtp_tls_mode TEXT NOT NULL DEFAULT '',
    jmap_session_url TEXT NOT NULL DEFAULT '',
    username_format TEXT NOT NULL CHECK (username_format IN ('address', 'local')),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    new_people INTEGER NOT NULL DEFAULT 0 CHECK (new_people IN (0, 1)),
    new_people_group_id TEXT REFERENCES directory_groups(id) ON DELETE RESTRICT,
    CHECK (
        (provider = 'imap' AND imap_host <> '' AND imap_port > 0 AND imap_tls_mode <> ''
            AND smtp_host <> '' AND smtp_port > 0 AND smtp_tls_mode <> '' AND jmap_session_url = '')
        OR (provider = 'jmap' AND jmap_session_url <> '' AND imap_host = '' AND imap_port = 0 AND imap_tls_mode = ''
            AND smtp_host = '' AND smtp_port = 0 AND smtp_tls_mode = '')
    )
);

-- The addresses that can't make a new person by signing in: those of deleted
-- people and withdrawn invitations (internal/storage/mail_login_new_people.go).
CREATE TABLE IF NOT EXISTS mail_login_kept_out (
    address_normalized TEXT PRIMARY KEY CHECK (address_normalized = lower(trim(address_normalized)) AND instr(address_normalized, '@') > 1),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- The people an administrator set up with their mail account who haven't signed
-- in with it yet (internal/storage/mail_login_setups.go).
CREATE TABLE IF NOT EXISTS mail_login_setups (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    address TEXT NOT NULL CHECK (instr(address, '@') > 1),
    address_normalized TEXT NOT NULL UNIQUE CHECK (address_normalized = lower(trim(address_normalized)) AND instr(address_normalized, '@') > 1),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TRIGGER IF NOT EXISTS users_management_mail_login_setup_update
BEFORE UPDATE OF user_type ON users
WHEN NEW.user_type = 'management'
 AND EXISTS (SELECT 1 FROM mail_login_setups WHERE user_id = NEW.id)
BEGIN
    SELECT RAISE(ABORT, 'management user cannot be set up with a mail account');
END;

CREATE TRIGGER IF NOT EXISTS mail_login_setups_management_owner_insert
BEFORE INSERT ON mail_login_setups
WHEN EXISTS (SELECT 1 FROM users WHERE id = NEW.user_id AND user_type != 'webmail')
BEGIN
    SELECT RAISE(ABORT, 'management user cannot be set up with a mail account');
END;

CREATE TRIGGER IF NOT EXISTS mail_login_setups_management_owner_update
BEFORE UPDATE OF user_id ON mail_login_setups
WHEN EXISTS (SELECT 1 FROM users WHERE id = NEW.user_id AND user_type != 'webmail')
BEGIN
    SELECT RAISE(ABORT, 'management user cannot be set up with a mail account');
END;

CREATE TABLE IF NOT EXISTS password_credentials (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    password_hash TEXT NOT NULL CHECK (password_hash <> ''),
    must_change INTEGER NOT NULL DEFAULT 0 CHECK (must_change IN (0, 1)),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    changed_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    reset_at DATETIME
);

CREATE TABLE IF NOT EXISTS webauthn_credentials (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    credential_id BLOB NOT NULL UNIQUE CHECK (length(credential_id) > 0),
    public_key BLOB NOT NULL CHECK (length(public_key) > 0),
    sign_count INTEGER NOT NULL DEFAULT 0 CHECK (sign_count >= 0),
    aaguid BLOB,
    transports TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(transports)),
    attachment TEXT NOT NULL DEFAULT '' CHECK (attachment IN ('', 'platform', 'cross-platform')),
    backup_eligible INTEGER NOT NULL DEFAULT 0 CHECK (backup_eligible IN (0, 1)),
    backup_state INTEGER NOT NULL DEFAULT 0 CHECK (backup_state IN (0, 1)),
    name TEXT NOT NULL CHECK (name <> ''),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_used_at DATETIME,
    revoked_at DATETIME,
    credential_ciphertext BLOB CHECK (credential_ciphertext IS NULL OR length(credential_ciphertext) > 0),
    key_version INTEGER CHECK (key_version IS NULL OR key_version > 0),
    rp_id TEXT CHECK (rp_id IS NULL OR rp_id <> ''),
    flags INTEGER NOT NULL DEFAULT 0 CHECK (flags BETWEEN 0 AND 255),
    clone_warning INTEGER NOT NULL DEFAULT 0 CHECK (clone_warning IN (0, 1)),
    CHECK (backup_state = 0 OR backup_eligible = 1)
);

CREATE INDEX IF NOT EXISTS idx_webauthn_credentials_user
    ON webauthn_credentials(user_id);

CREATE INDEX IF NOT EXISTS idx_webauthn_credentials_active
    ON webauthn_credentials(user_id, created_at)
    WHERE revoked_at IS NULL;

CREATE TABLE IF NOT EXISTS webauthn_users (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    rp_id TEXT NOT NULL CHECK (rp_id <> ''),
    user_handle BLOB NOT NULL CHECK (length(user_handle) BETWEEN 16 AND 64),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (rp_id, user_id),
    UNIQUE (rp_id, user_handle)
);

CREATE TABLE IF NOT EXISTS totp_credentials (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    encrypted_seed BLOB NOT NULL CHECK (length(encrypted_seed) > 0),
    key_version INTEGER NOT NULL CHECK (key_version > 0),
    algorithm TEXT NOT NULL DEFAULT 'SHA1' CHECK (algorithm IN ('SHA1', 'SHA256', 'SHA512')),
    digits INTEGER NOT NULL DEFAULT 6 CHECK (digits IN (6, 8)),
    period INTEGER NOT NULL DEFAULT 30 CHECK (period > 0),
    issuer TEXT NOT NULL DEFAULT 'Gofer' CHECK (issuer <> ''),
    last_accepted_step INTEGER CHECK (last_accepted_step IS NULL OR last_accepted_step >= 0),
    enabled INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_used_at DATETIME,
    revoked_at DATETIME,
    CHECK (revoked_at IS NULL OR enabled = 0)
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_totp_credentials_active
    ON totp_credentials(user_id)
    WHERE revoked_at IS NULL;

CREATE TABLE IF NOT EXISTS recovery_codes (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    batch_id TEXT NOT NULL CHECK (batch_id <> ''),
    code_hash TEXT NOT NULL CHECK (code_hash <> ''),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    used_at DATETIME,
    revoked_at DATETIME,
    UNIQUE (user_id, code_hash),
    CHECK (used_at IS NULL OR revoked_at IS NULL)
);

CREATE INDEX IF NOT EXISTS idx_recovery_codes_active
    ON recovery_codes(user_id, batch_id)
    WHERE used_at IS NULL AND revoked_at IS NULL;

CREATE TABLE IF NOT EXISTS auth_challenges (
    id TEXT PRIMARY KEY,
    user_id TEXT REFERENCES users(id) ON DELETE CASCADE,
    session_id TEXT REFERENCES sessions(id) ON DELETE CASCADE,
    challenge_hash TEXT NOT NULL UNIQUE CHECK (length(challenge_hash) = 64 AND challenge_hash NOT GLOB '*[^0-9a-f]*'),
    nonce_hash TEXT UNIQUE CHECK (nonce_hash IS NULL OR (length(nonce_hash) = 64 AND nonce_hash NOT GLOB '*[^0-9a-f]*')),
    purpose TEXT NOT NULL CHECK (purpose IN ('login', 'mfa', 'enrollment', 'recovery', 'step_up', 'federated_login', 'federated_link', 'federated_enrollment')),
    origin TEXT NOT NULL CHECK (length(origin) <= 2048),
    attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    max_attempts INTEGER NOT NULL DEFAULT 1 CHECK (max_attempts > 0),
    payload_ciphertext BLOB,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at DATETIME NOT NULL,
    consumed_at DATETIME,
    CHECK (attempts <= max_attempts),
    CHECK (trim(origin) <> '' OR consumed_at IS NOT NULL)
);

CREATE INDEX IF NOT EXISTS idx_auth_challenges_active
    ON auth_challenges(purpose, expires_at)
    WHERE consumed_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_auth_challenges_user
    ON auth_challenges(user_id, purpose);

CREATE INDEX IF NOT EXISTS idx_auth_challenges_cleanup
    ON auth_challenges(consumed_at, expires_at);

CREATE TABLE IF NOT EXISTS auth_throttle (
    bucket_hash TEXT PRIMARY KEY CHECK (bucket_hash <> ''),
    action TEXT NOT NULL CHECK (action <> ''),
    failure_count INTEGER NOT NULL DEFAULT 0 CHECK (failure_count >= 0),
    first_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    blocked_until DATETIME,
    expires_at DATETIME NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_auth_throttle_cleanup
    ON auth_throttle(expires_at);

CREATE TABLE IF NOT EXISTS auth_events (
    id TEXT PRIMARY KEY,
    occurred_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    actor_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
    subject_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
    session_id TEXT REFERENCES sessions(id) ON DELETE SET NULL,
    request_id TEXT NOT NULL DEFAULT '',
    event_type TEXT NOT NULL CHECK (event_type <> '' AND length(event_type) <= 64),
    success INTEGER NOT NULL CHECK (success IN (0, 1)),
    reason TEXT NOT NULL DEFAULT '' CHECK (length(reason) <= 64),
    user_agent TEXT NOT NULL DEFAULT '' CHECK (length(user_agent) <= 1024),
    source_hash TEXT NOT NULL DEFAULT '',
    metadata_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(metadata_json))
);

CREATE INDEX IF NOT EXISTS idx_auth_events_subject
    ON auth_events(subject_user_id, occurred_at DESC);

CREATE INDEX IF NOT EXISTS idx_auth_events_actor
    ON auth_events(actor_user_id, occurred_at DESC);

CREATE INDEX IF NOT EXISTS idx_auth_events_type
    ON auth_events(event_type, occurred_at DESC);

CREATE INDEX IF NOT EXISTS idx_auth_events_occurred
    ON auth_events(occurred_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS user_enrollment_tokens (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_by TEXT REFERENCES users(id) ON DELETE SET NULL,
    token_hash TEXT NOT NULL UNIQUE CHECK (token_hash <> ''),
    purpose TEXT NOT NULL CHECK (purpose IN ('enrollment', 'credential_reset')),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at DATETIME NOT NULL,
    used_at DATETIME,
    revoked_at DATETIME,
    CHECK (used_at IS NULL OR revoked_at IS NULL)
);

CREATE INDEX IF NOT EXISTS idx_user_enrollment_tokens_active
    ON user_enrollment_tokens(user_id, expires_at)
    WHERE used_at IS NULL AND revoked_at IS NULL;

CREATE TABLE IF NOT EXISTS auth_system_state (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    initialized INTEGER NOT NULL DEFAULT 0 CHECK (initialized IN (0, 1)),
    owner_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
    initialized_at DATETIME,
    setup_token_hash TEXT,
    setup_expires_at DATETIME,
    setup_attempts INTEGER NOT NULL DEFAULT 0 CHECK (setup_attempts >= 0),
    setup_rotated_at DATETIME,
    cutover_version INTEGER NOT NULL DEFAULT 0 CHECK (cutover_version >= 0),
    mfa_policy TEXT NOT NULL DEFAULT 'administrators' CHECK (mfa_policy IN ('administrators', 'all_users')),
    security_policy_updated_at DATETIME,
    security_policy_updated_by TEXT REFERENCES users(id) ON DELETE SET NULL,
    auth_event_retention_days INTEGER NOT NULL DEFAULT 180 CHECK (auth_event_retention_days BETWEEN 1 AND 365),
    auth_event_retention_updated_at DATETIME,
    auth_event_retention_updated_by TEXT REFERENCES users(id) ON DELETE SET NULL,
    admin_audit_retention_days INTEGER NOT NULL DEFAULT 730 CHECK (admin_audit_retention_days BETWEEN 90 AND 3650)
);

-- The administration audit log (internal/audit): one row per administrative
-- change, chained by an HMAC, and the checkpoints retention pruning leaves.
CREATE TABLE IF NOT EXISTS audit_events (
    seq INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT NOT NULL UNIQUE,
    occurred_at DATETIME NOT NULL,
    actor_kind TEXT NOT NULL,
    actor_id TEXT NOT NULL DEFAULT '',
    actor_label TEXT NOT NULL DEFAULT '',
    session_id TEXT NOT NULL DEFAULT '',
    token_id TEXT NOT NULL DEFAULT '',
    action TEXT NOT NULL,
    target_kind TEXT NOT NULL DEFAULT '',
    target_id TEXT NOT NULL DEFAULT '',
    target_label TEXT NOT NULL DEFAULT '',
    outcome TEXT NOT NULL DEFAULT 'success' CHECK (outcome IN ('success', 'denied')),
    changes_json TEXT NOT NULL DEFAULT '{}',
    metadata_json TEXT NOT NULL DEFAULT '{}',
    client_json TEXT NOT NULL DEFAULT '{}',
    correlation_id TEXT NOT NULL DEFAULT '',
    chain_mac TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS audit_events_time ON audit_events(occurred_at);
CREATE INDEX IF NOT EXISTS audit_events_target ON audit_events(target_kind, target_id, seq);
CREATE INDEX IF NOT EXISTS audit_events_actor ON audit_events(actor_id, seq);
CREATE INDEX IF NOT EXISTS audit_events_action ON audit_events(action, seq);
CREATE TABLE IF NOT EXISTS audit_checkpoints (
    seq INTEGER PRIMARY KEY,
    chain_mac TEXT NOT NULL,
    created_at DATETIME NOT NULL,
    reason TEXT NOT NULL
);

-- Groups of people (internal/directory), who is in each, and the revision
-- counters that tell what was worked out from them that it is out of date.
CREATE TABLE IF NOT EXISTS directory_groups (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    name_normalized TEXT NOT NULL UNIQUE,
    description TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT 'local' CHECK (source IN ('local', 'scim', 'oidc', 'ldap')),
    external_id TEXT,
    created_at DATETIME NOT NULL,
    created_by TEXT NOT NULL DEFAULT '',
    updated_at DATETIME NOT NULL,
    updated_by TEXT NOT NULL DEFAULT '',
    version INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1)
);
CREATE UNIQUE INDEX IF NOT EXISTS directory_groups_external
    ON directory_groups(source, external_id) WHERE external_id IS NOT NULL;
CREATE TABLE IF NOT EXISTS directory_group_members (
    group_id TEXT NOT NULL REFERENCES directory_groups(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source TEXT NOT NULL DEFAULT 'manual' CHECK (source IN ('manual', 'external', 'rule')),
    added_at DATETIME NOT NULL,
    added_by TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (group_id, user_id)
);
CREATE INDEX IF NOT EXISTS directory_group_members_user ON directory_group_members(user_id);
CREATE TABLE IF NOT EXISTS admin_revisions (
    name TEXT PRIMARY KEY,
    revision INTEGER NOT NULL DEFAULT 0 CHECK (revision >= 0)
);

-- Policies (internal/policy): each a named set of setting values, applied
-- in priority order to the groups and people it's assigned to, with the
-- Default policy last and to everyone.
CREATE TABLE IF NOT EXISTS policies (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    name_normalized TEXT NOT NULL UNIQUE,
    description TEXT NOT NULL DEFAULT '',
    is_default INTEGER NOT NULL DEFAULT 0 CHECK (is_default IN (0, 1)),
    priority INTEGER CHECK (priority IS NULL OR priority >= 1),
    created_at DATETIME NOT NULL,
    created_by TEXT NOT NULL DEFAULT '',
    updated_at DATETIME NOT NULL,
    updated_by TEXT NOT NULL DEFAULT '',
    version INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
    CHECK ((is_default = 1) = (priority IS NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS policies_one_default ON policies(is_default) WHERE is_default = 1;
CREATE UNIQUE INDEX IF NOT EXISTS policies_priority ON policies(priority) WHERE priority IS NOT NULL;
CREATE TABLE IF NOT EXISTS policy_values (
    policy_id TEXT NOT NULL REFERENCES policies(id) ON DELETE CASCADE,
    setting_key TEXT NOT NULL,
    value_json TEXT NOT NULL,
    locked INTEGER NOT NULL DEFAULT 0 CHECK (locked IN (0, 1)),
    enforced INTEGER NOT NULL DEFAULT 0 CHECK (enforced IN (0, 1)),
    updated_at DATETIME NOT NULL,
    updated_by TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (policy_id, setting_key)
);
CREATE TABLE IF NOT EXISTS policy_assignments (
    policy_id TEXT NOT NULL REFERENCES policies(id) ON DELETE CASCADE,
    target_kind TEXT NOT NULL CHECK (target_kind IN ('group', 'user')),
    target_id TEXT NOT NULL,
    created_at DATETIME NOT NULL,
    created_by TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (policy_id, target_kind, target_id)
);
CREATE INDEX IF NOT EXISTS policy_assignments_target ON policy_assignments(target_kind, target_id);

-- Health snapshots: one row per person, written by the health collector.
CREATE TABLE IF NOT EXISTS user_health (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    accounts INTEGER NOT NULL DEFAULT 0,
    accounts_failing INTEGER NOT NULL DEFAULT 0,
    last_sync_at DATETIME,
    refused_mailboxes INTEGER NOT NULL DEFAULT 0,
    outgoing_pending INTEGER NOT NULL DEFAULT 0,
    outgoing_failed INTEGER NOT NULL DEFAULT 0,
    mail_ops_pending INTEGER NOT NULL DEFAULT 0,
    mail_ops_failed INTEGER NOT NULL DEFAULT 0,
    contact_sync_errors INTEGER NOT NULL DEFAULT 0,
    calendar_sync_errors INTEGER NOT NULL DEFAULT 0,
    db_bytes INTEGER NOT NULL DEFAULT 0,
    file_bytes INTEGER NOT NULL DEFAULT 0,
    storage_at DATETIME,
    collected_at DATETIME,
    collect_failed_at DATETIME
);

-- Administrator roles: one role per administrator, for everyone or limited
-- to some groups. The roles themselves are defined in internal/authz.
CREATE TABLE IF NOT EXISTS admin_role_assignments (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    role TEXT NOT NULL,
    scope TEXT NOT NULL DEFAULT 'everyone' CHECK (scope IN ('everyone', 'groups')),
    updated_at DATETIME NOT NULL,
    updated_by TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS admin_role_scope_groups (
    user_id TEXT NOT NULL REFERENCES admin_role_assignments(user_id) ON DELETE CASCADE,
    group_id TEXT NOT NULL REFERENCES directory_groups(id) ON DELETE CASCADE,
    PRIMARY KEY (user_id, group_id)
);
CREATE INDEX IF NOT EXISTS admin_role_scope_groups_group ON admin_role_scope_groups(group_id);

-- Service accounts: administrators nobody signs in as, holding API tokens.
CREATE TABLE IF NOT EXISTS service_accounts (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    description TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL,
    created_by TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS api_tokens (
    id TEXT PRIMARY KEY,
    service_account_id TEXT NOT NULL REFERENCES service_accounts(user_id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    hint TEXT NOT NULL,
    created_at DATETIME NOT NULL,
    created_by TEXT NOT NULL DEFAULT '',
    expires_at DATETIME,
    last_used_at DATETIME,
    last_used_client TEXT NOT NULL DEFAULT '',
    revoked_at DATETIME,
    revoked_by TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS api_tokens_service_account ON api_tokens(service_account_id);

CREATE TABLE IF NOT EXISTS oauth_account_flows (
    state_hash TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    session_token_hash TEXT NOT NULL,
    provider TEXT NOT NULL,
    form_data TEXT NOT NULL,
    expires_at DATETIME NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_oauth_account_flows_expires
    ON oauth_account_flows(expires_at);

-- Shared compose signatures
CREATE TABLE IF NOT EXISTS signatures (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    html_body TEXT NOT NULL DEFAULT '',
    text_body TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_signatures_user
    ON signatures(user_id, name);

CREATE TABLE IF NOT EXISTS account_signature_settings (
    account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    new_signature_id TEXT REFERENCES signatures(id) ON DELETE SET NULL,
    reply_signature_id TEXT REFERENCES signatures(id) ON DELETE SET NULL,
    forward_signature_id TEXT REFERENCES signatures(id) ON DELETE SET NULL,
    new_enabled INTEGER NOT NULL DEFAULT 0,
    reply_enabled INTEGER NOT NULL DEFAULT 0,
    forward_enabled INTEGER NOT NULL DEFAULT 0,
    reply_placement TEXT NOT NULL DEFAULT 'before',
    forward_placement TEXT NOT NULL DEFAULT 'before',
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Further From addresses an account sends as. The account's own address is
-- not listed here. Provider identities are refreshed from the provider; manual
-- ones are only changed by the user.
CREATE TABLE IF NOT EXISTS account_identities (
    id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    name TEXT NOT NULL DEFAULT '',
    email TEXT NOT NULL CHECK (email != ''),
    reply_to TEXT NOT NULL DEFAULT '',
    signature_id TEXT REFERENCES signatures(id) ON DELETE SET NULL,
    source TEXT NOT NULL DEFAULT 'manual' CHECK (source IN ('manual', 'provider')),
    provider_identity_id TEXT NOT NULL DEFAULT '',
    sort_order INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    smtp_host TEXT NOT NULL DEFAULT '',
    smtp_port INTEGER NOT NULL DEFAULT 0,
    smtp_tls_mode TEXT NOT NULL DEFAULT '',
    smtp_username TEXT NOT NULL DEFAULT '',
    encrypted_smtp_password BLOB,
    CHECK ((source = 'provider') = (provider_identity_id != ''))
);

CREATE INDEX IF NOT EXISTS idx_account_identities_account
    ON account_identities(account_id, sort_order);

CREATE UNIQUE INDEX IF NOT EXISTS idx_account_identities_provider
    ON account_identities(account_id, provider_identity_id) WHERE source = 'provider';

CREATE TABLE IF NOT EXISTS sender_avatars (
    email_hash TEXT PRIMARY KEY,
    email TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT 'gravatar',
    gravatar_status TEXT NOT NULL DEFAULT 'unchecked',
    gravatar_checked_at DATETIME,
    bimi_status TEXT NOT NULL DEFAULT 'unchecked',
    bimi_checked_at DATETIME,
    status TEXT NOT NULL DEFAULT 'pending',
    content_type TEXT NOT NULL DEFAULT '',
    image_data BLOB,
    storage_path TEXT NOT NULL DEFAULT '',
    fetched_at DATETIME,
    expires_at DATETIME,
    next_retry_at DATETIME,
    error TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_sender_avatars_status_retry
ON sender_avatars(status, next_retry_at);

CREATE INDEX IF NOT EXISTS idx_sender_avatars_expires
ON sender_avatars(expires_at);

CREATE TABLE IF NOT EXISTS avatar_attempt_logs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    email_hash TEXT NOT NULL DEFAULT '',
    email TEXT NOT NULL DEFAULT '',
    provider TEXT NOT NULL,
    status TEXT NOT NULL,
    message TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_avatar_attempt_logs_created
ON avatar_attempt_logs(created_at DESC);

CREATE INDEX IF NOT EXISTS idx_avatar_attempt_logs_provider_status
ON avatar_attempt_logs(provider, status, created_at DESC);

CREATE TABLE IF NOT EXISTS avatar_provider_states (
    email_hash TEXT NOT NULL,
    email TEXT NOT NULL DEFAULT '',
    provider TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'unchecked',
    message TEXT NOT NULL DEFAULT '',
    checked_at DATETIME,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (email_hash, provider)
);

CREATE INDEX IF NOT EXISTS idx_avatar_provider_states_provider_status
ON avatar_provider_states(provider, status);

CREATE TABLE IF NOT EXISTS contact_activity_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    event_type TEXT NOT NULL,
    email TEXT NOT NULL DEFAULT '',
    message TEXT NOT NULL DEFAULT '',
    event_count INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_contact_activity_events_user_created
ON contact_activity_events(user_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_contact_activity_events_type_created
ON contact_activity_events(event_type, created_at DESC);

CREATE TABLE IF NOT EXISTS account_contact_sync_configs (
    account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider TEXT NOT NULL DEFAULT 'carddav',
    enabled INTEGER NOT NULL DEFAULT 0,
    base_url TEXT NOT NULL DEFAULT '',
    addressbook_url TEXT NOT NULL DEFAULT '',
    username TEXT NOT NULL DEFAULT '',
    encrypted_password BLOB,
    last_sync_token TEXT NOT NULL DEFAULT '',
    last_started_at DATETIME,
    last_success_at DATETIME,
    last_import_count INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_account_contact_sync_configs_user
ON account_contact_sync_configs(user_id, enabled, provider);

CREATE TABLE IF NOT EXISTS account_contact_address_books (
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    id TEXT NOT NULL,
    url TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    is_default INTEGER NOT NULL DEFAULT 0,
    last_sync_token TEXT NOT NULL DEFAULT '',
    last_success_at DATETIME,
    last_error TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (account_id, url)
);

CREATE INDEX IF NOT EXISTS idx_account_contact_address_books_user
ON account_contact_address_books(user_id, account_id);

CREATE UNIQUE INDEX IF NOT EXISTS idx_account_contact_address_books_id
ON account_contact_address_books(id);

CREATE TABLE IF NOT EXISTS contact_sync_operations (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    contact_id TEXT NOT NULL DEFAULT '',
    email TEXT NOT NULL DEFAULT '',
    payload_json TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'pending',
    attempt_count INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    locked_at DATETIME,
    next_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_contact_sync_operations_due
ON contact_sync_operations(status, next_attempt_at, locked_at);

CREATE INDEX IF NOT EXISTS idx_contact_sync_operations_contact
ON contact_sync_operations(user_id, contact_id, created_at DESC);

CREATE TABLE IF NOT EXISTS contact_profiles (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    display_name TEXT NOT NULL DEFAULT '',
    sort_name TEXT NOT NULL DEFAULT '',
    primary_email TEXT NOT NULL DEFAULT '',
    avatar_url TEXT NOT NULL DEFAULT '',
    notes TEXT NOT NULL DEFAULT '',
    origin TEXT NOT NULL DEFAULT 'manual',
    sync_enabled INTEGER NOT NULL DEFAULT 0,
    is_deleted INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    trashed_at DATETIME,
    home TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_contact_profiles_trash
ON contact_profiles(user_id, trashed_at) WHERE trashed_at IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_contact_profiles_user_name
ON contact_profiles(user_id, is_deleted, sort_name COLLATE NOCASE, display_name COLLATE NOCASE);

CREATE INDEX IF NOT EXISTS idx_contact_profiles_user_updated
ON contact_profiles(user_id, is_deleted, updated_at DESC, display_name COLLATE NOCASE);

CREATE INDEX IF NOT EXISTS idx_contact_profiles_user_origin
ON contact_profiles(user_id, origin, is_deleted);

CREATE TABLE IF NOT EXISTS contact_cards (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    profile_id TEXT NOT NULL REFERENCES contact_profiles(id) ON DELETE CASCADE,
    kind TEXT NOT NULL DEFAULT 'local',
    provider TEXT NOT NULL DEFAULT '',
    account_id TEXT NOT NULL DEFAULT '',
    address_book_id TEXT NOT NULL DEFAULT '',
    remote_id TEXT NOT NULL DEFAULT '',
    etag TEXT NOT NULL DEFAULT '',
    raw_payload TEXT NOT NULL DEFAULT '',
    raw_payload_type TEXT NOT NULL DEFAULT '',
    sync_status TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    is_deleted INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_contact_cards_profile
ON contact_cards(user_id, profile_id, is_deleted);

CREATE INDEX IF NOT EXISTS idx_contact_cards_remote
ON contact_cards(user_id, provider, account_id, address_book_id, remote_id);

CREATE INDEX IF NOT EXISTS idx_contact_cards_account
ON contact_cards(account_id);

CREATE TABLE IF NOT EXISTS contact_sync_memberships (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    profile_id TEXT NOT NULL REFERENCES contact_profiles(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL DEFAULT '',
    address_book_id TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 1,
    status TEXT NOT NULL DEFAULT 'active',
    last_error TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(user_id, profile_id, account_id, address_book_id)
);

CREATE INDEX IF NOT EXISTS idx_contact_sync_memberships_profile
ON contact_sync_memberships(user_id, profile_id, enabled);

-- The places that deleted a contact with Gofer Sync on, while it waits to
-- be resolved: deleted everywhere, or kept without those places.
CREATE TABLE IF NOT EXISTS contact_remote_deletions (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    profile_id TEXT NOT NULL REFERENCES contact_profiles(id) ON DELETE CASCADE,
    place TEXT NOT NULL,
    account_id TEXT NOT NULL DEFAULT '',
    detected_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (user_id, profile_id, place)
);

CREATE INDEX IF NOT EXISTS idx_contact_remote_deletions_account
ON contact_remote_deletions(account_id);

CREATE INDEX IF NOT EXISTS idx_contact_sync_memberships_account
ON contact_sync_memberships(account_id, enabled);

CREATE TABLE IF NOT EXISTS contact_fields (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    profile_id TEXT NOT NULL REFERENCES contact_profiles(id) ON DELETE CASCADE,
    card_id TEXT REFERENCES contact_cards(id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    label TEXT NOT NULL DEFAULT '',
    value TEXT NOT NULL DEFAULT '',
    normalized_value TEXT NOT NULL DEFAULT '',
    is_primary INTEGER NOT NULL DEFAULT 0,
    ordinal INTEGER NOT NULL DEFAULT 0,
    source TEXT NOT NULL DEFAULT '',
    confidence REAL NOT NULL DEFAULT 1.0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_contact_fields_profile
ON contact_fields(user_id, profile_id, kind, ordinal);

CREATE INDEX IF NOT EXISTS idx_contact_fields_lookup
ON contact_fields(user_id, kind, normalized_value);

CREATE TABLE IF NOT EXISTS contact_identities (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    profile_id TEXT NOT NULL REFERENCES contact_profiles(id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    normalized_value TEXT NOT NULL,
    confidence REAL NOT NULL DEFAULT 1.0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (user_id, kind, normalized_value, profile_id)
);

CREATE INDEX IF NOT EXISTS idx_contact_identities_profile
ON contact_identities(user_id, profile_id);

CREATE TABLE IF NOT EXISTS contact_observations (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    profile_id TEXT NOT NULL DEFAULT '',
    email TEXT NOT NULL DEFAULT '',
    normalized_email TEXT NOT NULL,
    observed_name TEXT NOT NULL DEFAULT '',
    message_count INTEGER NOT NULL DEFAULT 0,
    last_seen_at DATETIME,
    is_suppressed INTEGER NOT NULL DEFAULT 0,
    suppress_auto_create INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(user_id, normalized_email)
);

CREATE INDEX IF NOT EXISTS idx_contact_observations_profile
ON contact_observations(user_id, profile_id);

CREATE INDEX IF NOT EXISTS idx_contact_observations_profile_active
ON contact_observations(user_id, profile_id, is_suppressed, last_seen_at, message_count);

CREATE INDEX IF NOT EXISTS idx_contact_observations_suppressed
ON contact_observations(user_id, is_suppressed, updated_at DESC);

CREATE TABLE IF NOT EXISTS contact_groups (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider TEXT NOT NULL DEFAULT '',
    account_id TEXT NOT NULL DEFAULT '',
    remote_id TEXT NOT NULL DEFAULT '',
    name TEXT NOT NULL DEFAULT '',
    color TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_contact_groups_user_name
ON contact_groups(user_id, name COLLATE NOCASE);

CREATE UNIQUE INDEX IF NOT EXISTS idx_contact_groups_remote
ON contact_groups(user_id, provider, account_id, remote_id);

CREATE INDEX IF NOT EXISTS idx_contact_groups_account
ON contact_groups(account_id);

CREATE TABLE IF NOT EXISTS contact_card_groups (
    card_id TEXT NOT NULL REFERENCES contact_cards(id) ON DELETE CASCADE,
    group_id TEXT NOT NULL REFERENCES contact_groups(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (card_id, group_id)
);

CREATE INDEX IF NOT EXISTS idx_contact_card_groups_user
ON contact_card_groups(user_id, group_id);

CREATE TABLE IF NOT EXISTS contact_conflicts (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    profile_id TEXT NOT NULL REFERENCES contact_profiles(id) ON DELETE CASCADE,
    field_kind TEXT NOT NULL DEFAULT '',
    local_value TEXT NOT NULL DEFAULT '',
    remote_value TEXT NOT NULL DEFAULT '',
    provider TEXT NOT NULL DEFAULT '',
    account_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'open',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_contact_conflicts_profile
ON contact_conflicts(user_id, profile_id, status);

CREATE INDEX IF NOT EXISTS idx_contact_conflicts_account
ON contact_conflicts(account_id);

-- Calendar sources and locally cached provider events
CREATE TABLE IF NOT EXISTS calendar_sources (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    provider TEXT NOT NULL CHECK (provider IN ('gmail', 'outlook', 'caldav', 'jmap', 'ics')),
    remote_id TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    timezone TEXT NOT NULL DEFAULT '',
    color TEXT NOT NULL DEFAULT '',
    access_role TEXT NOT NULL DEFAULT '',
    is_primary INTEGER NOT NULL DEFAULT 0 CHECK (is_primary IN (0, 1)),
    is_selected INTEGER NOT NULL DEFAULT 1 CHECK (is_selected IN (0, 1)),
    is_hidden INTEGER NOT NULL DEFAULT 0 CHECK (is_hidden IN (0, 1)),
    is_deleted INTEGER NOT NULL DEFAULT 0 CHECK (is_deleted IN (0, 1)),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    created_in_gofer INTEGER NOT NULL DEFAULT 0,
    refresh_minutes INTEGER NOT NULL DEFAULT 0,
    -- The color picked in Gofer when the provider didn't take it, until
    -- the provider's color changes.
    chosen_color TEXT NOT NULL DEFAULT '',
    UNIQUE (account_id, remote_id)
);

CREATE INDEX IF NOT EXISTS idx_calendar_sources_user
ON calendar_sources(user_id, is_deleted, name COLLATE NOCASE);

CREATE INDEX IF NOT EXISTS idx_calendar_sources_account
ON calendar_sources(account_id, is_deleted, name COLLATE NOCASE);

CREATE TABLE IF NOT EXISTS calendar_events (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source_id TEXT NOT NULL REFERENCES calendar_sources(id) ON DELETE CASCADE,
    remote_id TEXT NOT NULL,
    ical_uid TEXT NOT NULL DEFAULT '',
    series_remote_id TEXT NOT NULL DEFAULT '',
    etag TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'confirmed' CHECK (status IN ('confirmed', 'tentative', 'cancelled')),
    summary TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    location TEXT NOT NULL DEFAULT '',
    organizer_name TEXT NOT NULL DEFAULT '',
    organizer_email TEXT NOT NULL DEFAULT '',
    all_day INTEGER NOT NULL DEFAULT 0 CHECK (all_day IN (0, 1)),
    start_date TEXT,
    end_date TEXT,
    start_at DATETIME,
    end_at DATETIME,
    start_timezone TEXT NOT NULL DEFAULT '',
    end_timezone TEXT NOT NULL DEFAULT '',
    recurrence_json TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(recurrence_json)),
    attendees_json TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(attendees_json)),
    response_status TEXT NOT NULL DEFAULT '',
    online_meeting_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(online_meeting_json)),
    reminder_minutes INTEGER NOT NULL DEFAULT -1 CHECK (reminder_minutes >= -1),
    show_as TEXT NOT NULL DEFAULT '' CHECK (show_as IN ('', 'busy', 'free', 'tentative', 'oof', 'working_elsewhere')),
    is_private INTEGER NOT NULL DEFAULT 0 CHECK (is_private IN (0, 1)),
    event_type TEXT NOT NULL DEFAULT '',
    html_link TEXT NOT NULL DEFAULT '',
    provider_created_at DATETIME,
    provider_updated_at DATETIME,
    is_deleted INTEGER NOT NULL DEFAULT 0 CHECK (is_deleted IN (0, 1)),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (source_id, remote_id),
    CHECK (
        is_deleted = 1
        OR (
            all_day = 1
            AND start_date IS NOT NULL
            AND end_date IS NOT NULL
            AND start_at IS NULL
            AND end_at IS NULL
        )
        OR (
            all_day = 0
            AND start_date IS NULL
            AND end_date IS NULL
            AND start_at IS NOT NULL
            AND end_at IS NOT NULL
        )
    )
);

CREATE INDEX IF NOT EXISTS idx_calendar_events_user_start
ON calendar_events(user_id, is_deleted, start_at, start_date, id);

CREATE INDEX IF NOT EXISTS idx_calendar_events_source_start
ON calendar_events(source_id, is_deleted, start_at, start_date, id);

CREATE INDEX IF NOT EXISTS idx_calendar_events_series
ON calendar_events(source_id, series_remote_id, is_deleted);

CREATE TABLE IF NOT EXISTS calendar_sync_state (
    source_id TEXT PRIMARY KEY REFERENCES calendar_sources(id) ON DELETE CASCADE,
    state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'syncing', 'ok', 'failed')),
    cursor_kind TEXT NOT NULL DEFAULT '',
    cursor_value TEXT NOT NULL DEFAULT '',
    window_start DATETIME,
    window_end DATETIME,
    full_sync_required INTEGER NOT NULL DEFAULT 1 CHECK (full_sync_required IN (0, 1)),
    attempt_count INTEGER NOT NULL DEFAULT 0,
    last_started_at DATETIME,
    last_success_at DATETIME,
    next_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_error TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_calendar_sync_state_due
ON calendar_sync_state(state, next_attempt_at, updated_at);

-- Durable idempotency keys for explicit single-event creation.
CREATE TABLE IF NOT EXISTS calendar_create_requests (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    request_id TEXT NOT NULL,
    source_id TEXT NOT NULL REFERENCES calendar_sources(id) ON DELETE CASCADE,
    request_hash TEXT NOT NULL,
    event_id TEXT NOT NULL DEFAULT '',
    remote_id TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (user_id, request_id)
);

-- Reserve a provider event version before sending an RSVP. An uncertain result
-- must never resend a response notification automatically.
CREATE TABLE IF NOT EXISTS calendar_response_requests (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source_id TEXT NOT NULL REFERENCES calendar_sources(id) ON DELETE CASCADE,
    remote_id TEXT NOT NULL,
    version TEXT NOT NULL,
    response TEXT NOT NULL CHECK (response IN ('accepted', 'tentative', 'declined')),
    claim_id TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (user_id, source_id, remote_id, version)
);

CREATE TABLE IF NOT EXISTS account_caldav_configs (
    account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    base_url TEXT NOT NULL CHECK (trim(base_url) <> ''),
    username TEXT NOT NULL DEFAULT '',
    encrypted_password BLOB,
    use_account_credentials INTEGER NOT NULL DEFAULT 1 CHECK (use_account_credentials IN (0, 1)),
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_account_caldav_configs_user
ON account_caldav_configs(user_id, account_id);

CREATE TABLE IF NOT EXISTS web_push_subscriptions (
    endpoint TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    p256dh TEXT NOT NULL,
    auth TEXT NOT NULL,
    user_agent TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    revision TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    session_id TEXT NOT NULL DEFAULT '',
    auth_version INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_web_push_subscriptions_user
ON web_push_subscriptions(user_id);

CREATE TABLE IF NOT EXISTS outgoing_sends (
    id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    message_id INTEGER REFERENCES messages(id) ON DELETE SET NULL,
    draft_id TEXT NOT NULL DEFAULT '',
    transport TEXT NOT NULL CHECK (transport IN ('smtp', 'gmail', 'outlook', 'jmap')),
    envelope_from TEXT NOT NULL,
    envelope_recipients TEXT NOT NULL DEFAULT '[]',
    mime_data BLOB,
    message_json TEXT NOT NULL DEFAULT '',
    send_after DATETIME NOT NULL,
    next_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    is_scheduled INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL DEFAULT 'pending',
    attempt_count INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    locked_at DATETIME,
    sent_message_id TEXT NOT NULL DEFAULT '',
    sent_copy_status TEXT NOT NULL DEFAULT 'not_required' CHECK (sent_copy_status IN ('not_required', 'pending', 'copying', 'complete', 'failed', 'ambiguous')),
    sent_copy_attempt_count INTEGER NOT NULL DEFAULT 0,
    sent_copy_last_error TEXT NOT NULL DEFAULT '',
    sent_copy_locked_at DATETIME,
    sent_copy_next_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    sent_copy_uid INTEGER NOT NULL DEFAULT 0,
    sent_copy_uid_validity INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(message_id)
);

CREATE INDEX IF NOT EXISTS idx_outgoing_sends_due
ON outgoing_sends(status, next_attempt_at, send_after);

CREATE INDEX IF NOT EXISTS idx_outgoing_sends_account
ON outgoing_sends(account_id, status, send_after);

CREATE INDEX IF NOT EXISTS idx_outgoing_sends_sent_copy
ON outgoing_sends(status, sent_copy_status, sent_copy_next_attempt_at);

CREATE TABLE IF NOT EXISTS imap_draft_states (
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    draft_key TEXT NOT NULL,
    local_message_id INTEGER REFERENCES messages(id) ON DELETE SET NULL,
    folder_id TEXT NOT NULL DEFAULT '',
    folder_remote_name TEXT NOT NULL,
    remote_uid INTEGER NOT NULL DEFAULT 0,
    uid_validity INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (account_id, draft_key)
);

CREATE TABLE IF NOT EXISTS imap_draft_operations (
    id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL,
    draft_key TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('upsert', 'delete')),
    revision_token TEXT NOT NULL DEFAULT '',
    mime_data BLOB,
    message_date DATETIME,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'syncing', 'failed', 'ambiguous')),
    attempt_count INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    locked_at DATETIME,
    next_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (account_id, draft_key) REFERENCES imap_draft_states(account_id, draft_key) ON DELETE CASCADE
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_imap_draft_operations_coalesced
ON imap_draft_operations(account_id, draft_key)
WHERE status IN ('pending', 'failed');

CREATE INDEX IF NOT EXISTS idx_imap_draft_operations_due
ON imap_draft_operations(status, next_attempt_at, created_at);

-- Server exceptions from before schema 160, when they moved into the
-- policies (mail.discovery_over_http, mail.unencrypted_servers,
-- mail.private_servers). Nothing reads it; a database split from an older
-- one copies it, and opening that database moves its rows.
CREATE TABLE IF NOT EXISTS mail_security_exceptions (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('http_discovery', 'plaintext_transport', 'private_target')),
    protocol TEXT NOT NULL DEFAULT '',
    host TEXT NOT NULL CHECK (host <> ''),
    port INTEGER NOT NULL DEFAULT 0,
    created_by TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CHECK (
        (kind = 'http_discovery' AND protocol = '' AND port = 0)
        OR
        (kind = 'plaintext_transport' AND protocol IN ('http', 'imap', 'smtp') AND port BETWEEN 1 AND 65535)
        OR
        (kind = 'private_target' AND protocol IN ('http', 'https', 'imap', 'smtp', 'proxy') AND port BETWEEN 1 AND 65535)
    ),
    UNIQUE(kind, protocol, host, port)
);

CREATE INDEX IF NOT EXISTS idx_mail_security_exceptions_lookup
ON mail_security_exceptions(kind, protocol, host, port);

-- Allowed mail servers and mailbox address domains. An empty list limits
-- nothing. A provider row lets Gmail or Outlook in while servers are limited.
CREATE TABLE IF NOT EXISTS mail_allowlist_entries (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('server', 'domain', 'provider')),
    value TEXT NOT NULL CHECK (value <> ''),
    created_by TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CHECK (kind != 'provider' OR value IN ('gmail', 'outlook')),
    UNIQUE(kind, value)
);

-- People the allowed mail lists don't apply to.
CREATE TABLE IF NOT EXISTS mail_allowlist_exempt_users (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    created_by TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS calendar_reply_jobs (
    id TEXT PRIMARY KEY REFERENCES outgoing_sends(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source_id TEXT NOT NULL REFERENCES calendar_sources(id) ON DELETE CASCADE,
    resource_id TEXT NOT NULL, remote_id TEXT NOT NULL, version TEXT NOT NULL,
    response TEXT NOT NULL CHECK(response IN ('accepted','tentative','declined')),
    payload TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','complete','conflict','canceled','dismissed')),
    attempted_at DATETIME,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_calendar_reply_pending ON calendar_reply_jobs(user_id,source_id,resource_id) WHERE state='pending';

CREATE TABLE IF NOT EXISTS calendar_incoming_messages (
    message_id INTEGER PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
    state TEXT NOT NULL CHECK(state IN ('complete','ignored','retry')),
    next_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    event_id TEXT NOT NULL DEFAULT '',
    ical_uid TEXT NOT NULL DEFAULT '',
    attendee TEXT NOT NULL DEFAULT '',
    reason_code TEXT NOT NULL DEFAULT '',
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_messages_calendar_sender ON messages(account_id,lower(from_email),id);
CREATE INDEX IF NOT EXISTS idx_calendar_incoming_event ON calendar_incoming_messages(event_id,attendee,message_id);
CREATE TABLE IF NOT EXISTS calendar_incoming_responses (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source_id TEXT NOT NULL REFERENCES calendar_sources(id) ON DELETE CASCADE,
    ical_uid TEXT NOT NULL, attendee TEXT NOT NULL,
    sequence INTEGER NOT NULL, stamp TEXT NOT NULL,
    response TEXT NOT NULL CHECK(response IN ('ACCEPTED','TENTATIVE','DECLINED')),
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY(source_id,ical_uid,attendee)
);

-- Prepared Meet conferences are private temporary provider resources, never cached appointments.
CREATE TABLE IF NOT EXISTS calendar_meet_drafts (
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 source_id TEXT NOT NULL REFERENCES calendar_sources(id) ON DELETE CASCADE,
 draft_id TEXT NOT NULL,
 remote_id TEXT NOT NULL,
 conference_json TEXT NOT NULL DEFAULT '',
 used_by TEXT NOT NULL DEFAULT '',
 cleanup_pending INTEGER NOT NULL DEFAULT 1,
 created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
 PRIMARY KEY(user_id,source_id,draft_id)
);

CREATE TABLE IF NOT EXISTS calendar_teams_drafts (
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 source_id TEXT NOT NULL REFERENCES calendar_sources(id) ON DELETE CASCADE,
 draft_id TEXT NOT NULL,
 remote_id TEXT NOT NULL DEFAULT '',
 meeting_json TEXT NOT NULL DEFAULT '',
 used_by TEXT NOT NULL DEFAULT '',
 state TEXT NOT NULL DEFAULT 'active' CHECK(state IN ('active','saving','saved','abandoned','cleaned')),
 updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
 PRIMARY KEY(user_id,source_id,draft_id)
);

CREATE TABLE IF NOT EXISTS calendar_invitation_messages (
 message_id INTEGER PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
 state TEXT NOT NULL CHECK(state IN ('complete','ignored','retry')),
 next_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
 attempts INTEGER NOT NULL DEFAULT 0,
 last_error TEXT NOT NULL DEFAULT '',
 updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Schema version marker for fresh installs
-- Mail rules, the arrivals waiting for them, and what they did.
CREATE TABLE IF NOT EXISTS mail_rules (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    account_id TEXT REFERENCES accounts(id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (name != ''),
    enabled INTEGER NOT NULL DEFAULT 1,
    match_all INTEGER NOT NULL DEFAULT 1,
    stop_processing INTEGER NOT NULL DEFAULT 0,
    conditions_json TEXT NOT NULL DEFAULT '[]',
    actions_json TEXT NOT NULL DEFAULT '[]',
    sort_order INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    -- 1 when the rule runs only on the accounts in mail_rule_accounts.
    accounts_chosen INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_mail_rules_user ON mail_rules(user_id, sort_order);
CREATE TABLE IF NOT EXISTS mail_rule_accounts (
    rule_id TEXT NOT NULL REFERENCES mail_rules(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    PRIMARY KEY (rule_id, account_id)
);
CREATE INDEX IF NOT EXISTS idx_mail_rule_accounts_account ON mail_rule_accounts(account_id);
-- A rule's tags say what it is for, to find and change rules together; they
-- don't change how it runs. Each of an owner's tags has one spelling.
CREATE TABLE IF NOT EXISTS mail_rule_tags (
    rule_id TEXT NOT NULL REFERENCES mail_rules(id) ON DELETE CASCADE,
    tag TEXT NOT NULL COLLATE NOCASE CHECK (tag != ''),
    PRIMARY KEY (rule_id, tag)
);
CREATE TABLE IF NOT EXISTS mail_rule_transfers (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    source_account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    source_folder_id TEXT NOT NULL,
    target_folder_id TEXT NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
    -- What happens to the original: 0 puts it in its account's Trash, 1
    -- deletes it for good, and 2 leaves it where it is, for a copy.
    for_good INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (message_id, target_folder_id)
);
CREATE INDEX IF NOT EXISTS idx_mail_rule_transfers_user ON mail_rule_transfers(user_id, id);

CREATE TABLE IF NOT EXISTS mail_rule_pending (
    message_id INTEGER PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    folder_id TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_mail_rule_pending_account ON mail_rule_pending(account_id, message_id);

CREATE TABLE IF NOT EXISTS mail_rule_runs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    rule_id TEXT NOT NULL DEFAULT '',
    rule_name TEXT NOT NULL DEFAULT '',
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    message_id INTEGER NOT NULL DEFAULT 0,
    subject TEXT NOT NULL DEFAULT '',
    from_email TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL CHECK (source IN ('arrival', 'manual', 'schedule')),
    status TEXT NOT NULL CHECK (status IN ('applied', 'skipped', 'failed')),
    detail TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_mail_rule_runs_user ON mail_rule_runs(user_id, id);

-- When Gofer last checked an account's mail against its owner's rules on how
-- old mail is, which it does once a day.
CREATE TABLE IF NOT EXISTS mail_rule_age_checks (
    account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    checked_at DATETIME NOT NULL
);

-- Outbound proxies accounts connect through: an administrator's, which
-- policies offer to people (mail.proxies, mail.default_proxy), or a
-- person's own (owner_user_id). Since schema 161 nothing reads is_default,
-- everyone or outbound_proxy_users, which said that before; they keep
-- their rows for one release.
CREATE TABLE IF NOT EXISTS outbound_proxies (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL CHECK (name <> ''),
    type TEXT NOT NULL CHECK (type IN ('http', 'socks5')),
    host TEXT NOT NULL CHECK (host <> ''),
    port INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    username TEXT NOT NULL DEFAULT '',
    encrypted_password BLOB,
    is_default INTEGER NOT NULL DEFAULT 0 CHECK (is_default IN (0, 1)),
    owner_user_id TEXT REFERENCES users(id) ON DELETE CASCADE,
    everyone INTEGER NOT NULL DEFAULT 1 CHECK (everyone IN (0, 1)),
    created_by TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CHECK (owner_user_id IS NULL OR is_default = 0)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_outbound_proxies_name
    ON outbound_proxies(COALESCE(owner_user_id, ''), name);
CREATE UNIQUE INDEX IF NOT EXISTS idx_outbound_proxies_default
    ON outbound_proxies(is_default) WHERE is_default = 1;

CREATE TABLE IF NOT EXISTS outbound_proxy_users (
    proxy_id TEXT NOT NULL REFERENCES outbound_proxies(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (proxy_id, user_id)
);

CREATE TABLE IF NOT EXISTS outbound_proxy_policy (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    people_add INTEGER NOT NULL DEFAULT 0 CHECK (people_add IN (0, 1))
);

-- What Gofer learned about how many folders each IMAP account's server lets
-- it watch in real time (IMAP IDLE), one connection each.
CREATE TABLE IF NOT EXISTS account_idle_limits (
    account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    connection_limit INTEGER NOT NULL CHECK (connection_limit >= 1),
    failed_at INTEGER NOT NULL DEFAULT 0,
    failed_time DATETIME,
    stable_at INTEGER NOT NULL DEFAULT 0,
    stable_since DATETIME,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- IMAP accounts whose server Gofer caught reporting a UIDNEXT that was
-- already in use, which hides new mail from STATUS for a while. Their
-- folders are checked for new mail on every poll.
CREATE TABLE IF NOT EXISTS account_stale_uidnext (
    account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    caught_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Domains where every address belongs to the account, chosen in Gofer.
-- A reply to a message sent to such an address is sent from it.
CREATE TABLE IF NOT EXISTS account_catch_all_domains (
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    domain TEXT NOT NULL,
    PRIMARY KEY (account_id, domain)
);

-- Messages Gofer could not download to keep on disk, tried again at retry_at.
CREATE TABLE IF NOT EXISTS kept_content_failures (
    message_id INTEGER PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    retry_at DATETIME NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_kept_content_failures_account
    ON kept_content_failures(account_id, retry_at);

-- Messages whose content Gofer downloaded on its own to keep them, and that
-- haven't been opened since; only their content is removed again.
CREATE TABLE IF NOT EXISTS kept_ahead_messages (
    message_id INTEGER PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_kept_ahead_messages_account
    ON kept_ahead_messages(account_id);

-- When the messages whose content is on disk for another reason were last
-- opened. With found set nobody opened the message as far as Gofer knows, and
-- opened_at is when Gofer first noticed its content.
CREATE TABLE IF NOT EXISTS opened_messages (
    message_id INTEGER PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    opened_at DATETIME NOT NULL,
    found INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_opened_messages_account
    ON opened_messages(account_id, opened_at);

-- Folders' choices about keeping their mail that a profile import brought,
-- waiting for the account's sync to find the folders, named as mail rules
-- name them.
CREATE TABLE IF NOT EXISTS folder_keep_content_presets (
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    folder TEXT NOT NULL,
    keep_content TEXT NOT NULL,
    PRIMARY KEY (account_id, folder)
);

CREATE INDEX IF NOT EXISTS idx_folders_shared_mailbox
    ON folders(account_id, shared_mailbox, shared_role) WHERE shared_mailbox != '';

-- The shared mailboxes an account can open, as its folder sync last found
-- them. A mailbox no longer listed is kept as 'removed', so what belongs to it
-- (its sender identity) is put aside, not deleted. One the user turned off
-- (enabled = 0) is neither synced nor shown. server_name is the name the
-- server gives it, custom_name the one the user gave it.
CREATE TABLE IF NOT EXISTS shared_mailboxes (
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    email TEXT NOT NULL CHECK (email != ''),
    state TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'removed')),
    enabled INTEGER NOT NULL DEFAULT 1,
    server_name TEXT NOT NULL DEFAULT '',
    custom_name TEXT NOT NULL DEFAULT '',
    discovered_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_seen_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    removed_at DATETIME,
    PRIMARY KEY (account_id, email)
);

-- The sender identity Gofer made for a shared mailbox. The identity itself is
-- an ordinary one in account_identities; this says it was made automatically,
-- whether the user renamed it, and whether the server accepted the address as
-- a sender. State is 'inactive' while the mailbox is no longer shared,
-- 'disabled' while the user has it off, and 'deleted' once the user deleted
-- the identity, so it is not made again.
CREATE TABLE IF NOT EXISTS shared_mailbox_identities (
    identity_id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    mailbox_email TEXT NOT NULL CHECK (mailbox_email != ''),
    generated_name TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'inactive', 'disabled', 'deleted')),
    sender_check TEXT NOT NULL DEFAULT '' CHECK (sender_check IN ('', 'accepted', 'rejected', 'unknown')),
    sender_check_message TEXT NOT NULL DEFAULT '',
    sender_checked_at DATETIME,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (account_id, mailbox_email)
);

-- The MCP server: tokens AI clients sign in with, and the OAuth clients,
-- codes and grants behind the ones that signed in through a browser.
CREATE TABLE IF NOT EXISTS mcp_tokens (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL DEFAULT '',
    token_hash TEXT NOT NULL UNIQUE,
    -- The token's last characters, to tell tokens apart.
    hint TEXT NOT NULL DEFAULT '',
    scopes TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL DEFAULT 'personal' CHECK (kind IN ('personal', 'oauth')),
    client_id TEXT NOT NULL DEFAULT '',
    -- The OAuth grant an access token was issued under; '' for a personal token.
    grant_id TEXT NOT NULL DEFAULT '',
    -- The mailboxes the token may reach, one key a line; '' for all.
    mailboxes TEXT NOT NULL DEFAULT '',
    -- The user's auth_version when the token was made: a password change
    -- or reset raises it and so ends the token, as it ends sessions.
    auth_version INTEGER NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at DATETIME,
    last_used_at DATETIME,
    revoked_at DATETIME
);
CREATE INDEX IF NOT EXISTS idx_mcp_tokens_user ON mcp_tokens(user_id, created_at);
CREATE INDEX IF NOT EXISTS idx_mcp_tokens_grant ON mcp_tokens(grant_id) WHERE grant_id != '';
CREATE TABLE IF NOT EXISTS mcp_oauth_clients (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL DEFAULT '',
    redirect_uris TEXT NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE IF NOT EXISTS mcp_oauth_codes (
    code_hash TEXT PRIMARY KEY,
    client_id TEXT NOT NULL REFERENCES mcp_oauth_clients(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    redirect_uri TEXT NOT NULL,
    scopes TEXT NOT NULL DEFAULT '',
    code_challenge TEXT NOT NULL,
    resource TEXT NOT NULL DEFAULT '',
    expires_at DATETIME NOT NULL,
    used_at DATETIME,
    -- The grant the code was traded for, revoked if the code comes again.
    grant_id TEXT NOT NULL DEFAULT '',
    mailboxes TEXT NOT NULL DEFAULT '',
    auth_version INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS mcp_oauth_grants (
    id TEXT PRIMARY KEY,
    client_id TEXT NOT NULL REFERENCES mcp_oauth_clients(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    scopes TEXT NOT NULL DEFAULT '',
    -- The mailboxes the user let it reach, one key a line; '' for all.
    mailboxes TEXT NOT NULL DEFAULT '',
    auth_version INTEGER NOT NULL,
    refresh_hash TEXT NOT NULL UNIQUE,
    refresh_expires_at DATETIME NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_used_at DATETIME,
    revoked_at DATETIME
);
CREATE INDEX IF NOT EXISTS idx_mcp_oauth_grants_user ON mcp_oauth_grants(user_id, created_at);
-- Refresh tokens a grant has replaced. One presented again was copied, so
-- the grant ends (RFC 9700 section 4.14.2).
CREATE TABLE IF NOT EXISTS mcp_oauth_spent_refresh (
    refresh_hash TEXT PRIMARY KEY,
    grant_id TEXT NOT NULL REFERENCES mcp_oauth_grants(id) ON DELETE CASCADE,
    spent_at DATETIME NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_mcp_oauth_spent_refresh_grant ON mcp_oauth_spent_refresh(grant_id);

INSERT OR REPLACE INTO schema_version (version) VALUES (180);
