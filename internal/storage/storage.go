package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	mailmessage "github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/store"
	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaFS embed.FS

type DB struct {
	write             *sql.DB
	read              *sql.DB
	path              string
	threadingState    ThreadingState
	threadingMu       sync.RWMutex
	contactHookMu     sync.RWMutex
	contactHook       func(ContactActivityNotification)
	userMailDelivery  bool
	senderAvatarCache *DB // immutable installation cache reference on owned stores
	// contactHookSource is the system database on owned stores: its hook
	// sends their contact activity to the owner's pages.
	contactHookSource *DB
	// attached keeps what packages above storage hold with the database,
	// such as the policies' cache (Attached).
	attached sync.Map
	// contactChangeHook and contactWatch tell open pages whose contacts
	// changed (contact_changes.go).
	contactChangeHook func(userID string)
	contactWatch      *contactChangeWatch
	// mailOperationsChangeHook tells open pages whose background mail work
	// changed (mail_operation_changes.go).
	mailOperationsChangeHook func(userID string)
}

type ContactActivityNotification struct {
	UserID    string
	ContactID string
	EventType string
	Email     string
	Status    string
	Error     string
	Message   string
	Count     int
	CreatedAt string
}

type ThreadingState struct {
	InProgress bool `json:"in_progress"`
	Processed  int  `json:"processed"`
	Total      int  `json:"total"`
}

const CurrentSchemaVersion = 180

func New(dbPath string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
		return nil, fmt.Errorf("create db directory: %w", err)
	}
	// SQLite would make a new database readable by every user of the machine.
	// Its -wal and -shm files take their permissions from the database. One
	// that exists isn't opened here: closing it again would release the locks
	// SQLite holds on it in this process.
	file, err := os.OpenFile(dbPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err == nil {
		err = file.Close()
	}
	if err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("create database: %w", err)
	}

	watch := watchContactChanges(dbPath)
	write, err := openDB(dbPath, writePoolOption)
	if err != nil {
		unwatchContactChanges(dbPath, watch)
		return nil, fmt.Errorf("open write connection: %w", err)
	}
	write.SetMaxOpenConns(1)

	read, err := openDB(dbPath, readPoolOption)
	if err != nil {
		write.Close()
		unwatchContactChanges(dbPath, watch)
		return nil, fmt.Errorf("open read connection: %w", err)
	}
	read.SetMaxOpenConns(4)

	db := &DB{
		write:        write,
		read:         read,
		path:         dbPath,
		contactWatch: watch,
	}

	if err := db.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := repairFolderThreadTriggers(db.write); err != nil {
		db.Close()
		return nil, fmt.Errorf("repair conversation summary triggers: %w", err)
	}
	if err := repairContactHomes(db.write); err != nil {
		db.Close()
		return nil, fmt.Errorf("repair contact homes: %w", err)
	}
	if err := forgetStatusKeywordLabels(db.write); err != nil {
		db.Close()
		return nil, fmt.Errorf("forget status keyword labels: %w", err)
	}
	if err := moveCopiedMailLists(db.write); err != nil {
		db.Close()
		return nil, fmt.Errorf("move copied allowed mail lists: %w", err)
	}
	if err := moveCopiedServerExceptions(db.write); err != nil {
		db.Close()
		return nil, fmt.Errorf("move copied server exceptions: %w", err)
	}
	if err := moveCopiedProxyAccess(db.write); err != nil {
		db.Close()
		return nil, fmt.Errorf("move who copied proxies are for: %w", err)
	}
	db.watchContactTables()
	log.Printf("storage: schema migration check complete")
	log.Printf("storage: threading backfill deferred to background startup worker")

	return db, nil
}

// OpenReadOnly opens an existing, current-schema database without creating
// directories, applying migrations, changing journal settings, or permitting
// writes. It is intended for local inspection commands that must not start the
// application runtime or mutate its state.
func OpenReadOnly(dbPath string) (*DB, error) {
	if err := requireExistingDatabase(dbPath); err != nil {
		return nil, err
	}

	read, err := openReadOnlyDB(dbPath)
	if err != nil {
		return nil, fmt.Errorf("open read-only connection: %w", err)
	}
	read.SetMaxOpenConns(4)
	write, err := openReadOnlyDB(dbPath)
	if err != nil {
		read.Close()
		return nil, fmt.Errorf("open read-only compatibility connection: %w", err)
	}
	write.SetMaxOpenConns(1)

	db := &DB{write: write, read: read, path: dbPath}
	if err := db.requireCurrentSchema(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// OpenExisting opens an existing, current-schema database for an operator
// mutation without creating directories or applying migrations. The caller is
// responsible for holding Gofer's exclusive runtime lock for the full lifetime
// of the returned database.
func OpenExisting(dbPath string) (*DB, error) {
	if err := requireExistingDatabase(dbPath); err != nil {
		return nil, err
	}
	watch := watchContactChanges(dbPath)
	write, err := openDB(dbPath, writePoolOption)
	if err != nil {
		unwatchContactChanges(dbPath, watch)
		return nil, fmt.Errorf("open write connection: %w", err)
	}
	write.SetMaxOpenConns(1)
	read, err := openDB(dbPath, readPoolOption)
	if err != nil {
		write.Close()
		unwatchContactChanges(dbPath, watch)
		return nil, fmt.Errorf("open read connection: %w", err)
	}
	read.SetMaxOpenConns(4)
	db := &DB{write: write, read: read, path: dbPath, contactWatch: watch}
	if err := db.requireCurrentSchema(); err != nil {
		db.Close()
		return nil, err
	}
	if err := repairFolderThreadTriggers(db.write); err != nil {
		db.Close()
		return nil, fmt.Errorf("repair conversation summary triggers: %w", err)
	}
	if err := forgetStatusKeywordLabels(db.write); err != nil {
		db.Close()
		return nil, fmt.Errorf("forget status keyword labels: %w", err)
	}
	db.watchContactTables()
	return db, nil
}

func requireExistingDatabase(dbPath string) error {
	if dbPath == "" {
		return fmt.Errorf("database path is required")
	}
	info, err := os.Stat(dbPath)
	if err != nil {
		return fmt.Errorf("stat database: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("database path is not a regular file")
	}
	return nil
}

func (db *DB) requireCurrentSchema() error {
	var version int
	if err := db.read.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version != CurrentSchemaVersion {
		return fmt.Errorf("database schema version %d is not supported; expected %d", version, CurrentSchemaVersion)
	}
	return nil
}

func (db *DB) SetThreadingState(state ThreadingState) {
	db.threadingMu.Lock()
	db.threadingState = state
	db.threadingMu.Unlock()
}

func (db *DB) GetThreadingState() ThreadingState {
	db.threadingMu.RLock()
	defer db.threadingMu.RUnlock()
	return db.threadingState
}

func (db *DB) SetContactActivityHook(hook func(ContactActivityNotification)) {
	db.contactHookMu.Lock()
	db.contactHook = hook
	db.contactHookMu.Unlock()
}

func (db *DB) notifyContactActivity(event ContactActivityNotification) {
	db.contactHookMu.RLock()
	hook := db.contactHook
	db.contactHookMu.RUnlock()
	if hook == nil && db.contactHookSource != nil {
		db.contactHookSource.contactHookMu.RLock()
		hook = db.contactHookSource.contactHook
		db.contactHookSource.contactHookMu.RUnlock()
	}
	if hook != nil {
		hook(event)
	}
}

// readPoolOption lets the reading connections read the database file through
// a memory map of up to 256 MB instead of copying each page: searches over a
// large mailbox run up to 40% faster. The writing connection does not map the
// file, which made every write slower.
const readPoolOption = "_pragma=mmap_size(268435456)"

// writePoolOption starts every transaction on the writing connection with
// BEGIN IMMEDIATE, taking the write lock up front. A transaction that began
// with a read and wrote after another connection had changed the database
// failed at once with "database is locked", without waiting out busy_timeout.
const writePoolOption = "_txlock=immediate"

// openDB opens a pool of connections to path with the given extra DSN
// options. journal_size_limit shrinks the write-ahead log back to 64 MB after
// a large sync instead of leaving it at its largest size.
func openDB(path string, options ...string) (*sql.DB, error) {
	dsn := path + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=temp_store(MEMORY)&_pragma=journal_size_limit(67108864)"
	for _, option := range options {
		dsn += "&" + option
	}
	db, err := sql.Open(sqliteDriverName, dsn)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// sqliteFileURL is the file: URI SQLite opens an absolute path by. A Windows
// path such as C:/data/gofer.db needs a leading slash, or the URI reads
// file://C:/... and SQLite takes the drive for a host.
func sqliteFileURL(absolutePath string) url.URL {
	path := filepath.ToSlash(absolutePath)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return url.URL{Scheme: "file", Path: path}
}

func openReadOnlyDB(path string, pragmas ...string) (*sql.DB, error) {
	return openReadOnlyFile(path, false, pragmas)
}

// openUnchangingDB is openReadOnlyDB for a file nobody writes to while it's
// open, and whose log is empty. SQLite then needs no files of its own beside
// it.
func openUnchangingDB(path string) (*sql.DB, error) {
	return openReadOnlyFile(path, true, nil)
}

func openReadOnlyFile(path string, unchanging bool, pragmas []string) (*sql.DB, error) {
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	databaseURL := sqliteFileURL(absolutePath)
	query := databaseURL.Query()
	query.Set("mode", "ro")
	if unchanging {
		query.Set("immutable", "1")
	}
	query.Add("_pragma", "foreign_keys(1)")
	query.Add("_pragma", "busy_timeout(5000)")
	query.Add("_pragma", "query_only(1)")
	query.Add("_pragma", "temp_store(MEMORY)")
	for _, pragma := range pragmas {
		query.Add("_pragma", pragma)
	}
	databaseURL.RawQuery = query.Encode()
	db, err := sql.Open(sqliteDriverName, databaseURL.String())
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func (db *DB) migrate() error {
	schema, err := schemaFS.ReadFile("schema.sql")
	if err != nil {
		return fmt.Errorf("read embedded schema: %w", err)
	}

	tx, err := db.write.Begin()
	if err != nil {
		return fmt.Errorf("begin migration tx: %w", err)
	}
	defer tx.Rollback()

	var currentVersion int
	row := tx.QueryRow("SELECT COALESCE(MAX(version), 0) FROM schema_version")
	if err := row.Scan(&currentVersion); err != nil {
		if _, err := tx.Exec("CREATE TABLE IF NOT EXISTS schema_version (version INTEGER PRIMARY KEY, applied_at DATETIME DEFAULT CURRENT_TIMESTAMP)"); err != nil {
			return fmt.Errorf("create schema_version table: %w", err)
		}
		currentVersion = 0
	}

	const targetSchemaVersion = CurrentSchemaVersion

	if currentVersion >= targetSchemaVersion {
		log.Printf("schema at version %d, no migration needed", currentVersion)
		return nil
	}

	if currentVersion == 0 {
		if _, err := tx.Exec(string(schema)); err != nil {
			return fmt.Errorf("apply schema: %w", err)
		}
		log.Printf("schema initialized at version %d", targetSchemaVersion)
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration: %w", err)
		}
		return nil
	}

	if currentVersion >= 1 && currentVersion <= 1 {
		if err := migrateV1ToV2(tx); err != nil {
			return fmt.Errorf("migrate v1 to v2: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 2 {
		if err := migrateV2ToV3(tx); err != nil {
			return fmt.Errorf("migrate v2 to v3: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 3 {
		if err := migrateV3ToV4(tx); err != nil {
			return fmt.Errorf("migrate v3 to v4: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 4 {
		if err := migrateV4ToV5(tx); err != nil {
			return fmt.Errorf("migrate v4 to v5: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 5 {
		if err := migrateV5ToV6(tx); err != nil {
			return fmt.Errorf("migrate v5 to v6: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 6 {
		if err := migrateV6ToV7(tx); err != nil {
			return fmt.Errorf("migrate v6 to v7: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 7 {
		if err := migrateV7ToV8(tx); err != nil {
			return fmt.Errorf("migrate v7 to v8: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 8 {
		if err := migrateV8ToV9(tx); err != nil {
			return fmt.Errorf("migrate v8 to v9: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 9 {
		if err := migrateV9ToV10(tx); err != nil {
			return fmt.Errorf("migrate v9 to v10: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 10 {
		if err := migrateV10ToV11(tx); err != nil {
			return fmt.Errorf("migrate v10 to v11: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 11 {
		if err := migrateV11ToV12(tx); err != nil {
			return fmt.Errorf("migrate v11 to v12: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 12 {
		if err := migrateV12ToV13(tx); err != nil {
			return fmt.Errorf("migrate v12 to v13: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 13 {
		if err := migrateV13ToV14(tx); err != nil {
			return fmt.Errorf("migrate v13 to v14: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 14 {
		if err := migrateV14ToV15(tx); err != nil {
			return fmt.Errorf("migrate v14 to v15: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 15 {
		if err := migrateV15ToV16(tx); err != nil {
			return fmt.Errorf("migrate v15 to v16: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 16 {
		if err := migrateV16ToV17(tx); err != nil {
			return fmt.Errorf("migrate v16 to v17: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 17 {
		if err := migrateV17ToV18(tx); err != nil {
			return fmt.Errorf("migrate v17 to v18: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 18 {
		if err := migrateV18ToV19(tx); err != nil {
			return fmt.Errorf("migrate v18 to v19: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 19 {
		if err := migrateV19ToV20(tx); err != nil {
			return fmt.Errorf("migrate v19 to v20: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 20 {
		if err := migrateV20ToV21(tx); err != nil {
			return fmt.Errorf("migrate v20 to v21: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 21 {
		if err := migrateV21ToV22(tx); err != nil {
			return fmt.Errorf("migrate v21 to v22: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 22 {
		if err := migrateV22ToV23(tx); err != nil {
			return fmt.Errorf("migrate v22 to v23: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 23 {
		if err := migrateV23ToV24(tx); err != nil {
			return fmt.Errorf("migrate v23 to v24: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 24 {
		if err := migrateV24ToV25(tx); err != nil {
			return fmt.Errorf("migrate v24 to v25: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 25 {
		if err := migrateV25ToV26(tx); err != nil {
			return fmt.Errorf("migrate v25 to v26: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 26 {
		if err := migrateV26ToV27(tx); err != nil {
			return fmt.Errorf("migrate v26 to v27: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 27 {
		if err := migrateV27ToV28(tx); err != nil {
			return fmt.Errorf("migrate v27 to v28: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 28 {
		if err := migrateV28ToV29(tx); err != nil {
			return fmt.Errorf("migrate v28 to v29: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 29 {
		if err := migrateV29ToV30(tx); err != nil {
			return fmt.Errorf("migrate v29 to v30: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 30 {
		if err := migrateV30ToV31(tx); err != nil {
			return fmt.Errorf("migrate v30 to v31: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 31 {
		if err := migrateV31ToV32(tx); err != nil {
			return fmt.Errorf("migrate v31 to v32: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 32 {
		if err := migrateV32ToV33(tx); err != nil {
			return fmt.Errorf("migrate v32 to v33: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 33 {
		if err := migrateV33ToV34(tx); err != nil {
			return fmt.Errorf("migrate v33 to v34: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 34 {
		if err := migrateV34ToV35(tx); err != nil {
			return fmt.Errorf("migrate v34 to v35: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 35 {
		if err := migrateV35ToV36(tx); err != nil {
			return fmt.Errorf("migrate v35 to v36: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 36 {
		if err := migrateV36ToV37(tx); err != nil {
			return fmt.Errorf("migrate v36 to v37: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 37 {
		if err := migrateV37ToV38(tx); err != nil {
			return fmt.Errorf("migrate v37 to v38: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 38 {
		if err := migrateV38ToV39(tx); err != nil {
			return fmt.Errorf("migrate v38 to v39: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 39 {
		if err := migrateV39ToV40(tx); err != nil {
			return fmt.Errorf("migrate v39 to v40: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 40 {
		if err := migrateV40ToV41(tx); err != nil {
			return fmt.Errorf("migrate v40 to v41: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 41 {
		if err := migrateV41ToV42(tx); err != nil {
			return fmt.Errorf("migrate v41 to v42: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 42 {
		if err := migrateV42ToV43(tx); err != nil {
			return fmt.Errorf("migrate v42 to v43: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 43 {
		if err := migrateV43ToV44(tx); err != nil {
			return fmt.Errorf("migrate v43 to v44: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 44 {
		if err := migrateV44ToV45(tx); err != nil {
			return fmt.Errorf("migrate v44 to v45: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 45 {
		if err := migrateV45ToV46(tx); err != nil {
			return fmt.Errorf("migrate v45 to v46: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 46 {
		if err := migrateV46ToV47(tx); err != nil {
			return fmt.Errorf("migrate v46 to v47: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 47 {
		if err := migrateV47ToV48(tx); err != nil {
			return fmt.Errorf("migrate v47 to v48: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 48 {
		if err := migrateV48ToV49(tx); err != nil {
			return fmt.Errorf("migrate v48 to v49: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 49 {
		if err := migrateV49ToV50(tx); err != nil {
			return fmt.Errorf("migrate v49 to v50: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 50 {
		if err := migrateV50ToV51(tx); err != nil {
			return fmt.Errorf("migrate v50 to v51: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 51 {
		if err := migrateV51ToV52(tx); err != nil {
			return fmt.Errorf("migrate v51 to v52: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 52 {
		if err := migrateV52ToV53(tx); err != nil {
			return fmt.Errorf("migrate v52 to v53: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 53 {
		if err := migrateV53ToV54(tx); err != nil {
			return fmt.Errorf("migrate v53 to v54: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 54 {
		if err := migrateV54ToV55(tx); err != nil {
			return fmt.Errorf("migrate v54 to v55: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 55 {
		if err := migrateV55ToV56(tx); err != nil {
			return fmt.Errorf("migrate v55 to v56: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 56 {
		if err := migrateV56ToV57(tx); err != nil {
			return fmt.Errorf("migrate v56 to v57: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 57 {
		if err := migrateV57ToV58(tx); err != nil {
			return fmt.Errorf("migrate v57 to v58: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 58 {
		if err := migrateV58ToV59(tx); err != nil {
			return fmt.Errorf("migrate v58 to v59: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 59 {
		if err := migrateV59ToV60(tx); err != nil {
			return fmt.Errorf("migrate v59 to v60: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 60 {
		if err := migrateV60ToV61(tx); err != nil {
			return fmt.Errorf("migrate v60 to v61: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 61 {
		if err := migrateV61ToV62(tx); err != nil {
			return fmt.Errorf("migrate v61 to v62: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 62 {
		if err := migrateV62ToV63(tx); err != nil {
			return fmt.Errorf("migrate v62 to v63: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 63 {
		if err := migrateV63ToV64(tx); err != nil {
			return fmt.Errorf("migrate v63 to v64: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 64 {
		if err := migrateV64ToV65(tx); err != nil {
			return fmt.Errorf("migrate v64 to v65: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 65 {
		if err := migrateV65ToV66(tx); err != nil {
			return fmt.Errorf("migrate v65 to v66: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 66 {
		if err := migrateV66ToV67(tx); err != nil {
			return fmt.Errorf("migrate v66 to v67: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 67 {
		if err := migrateV67ToV68(tx); err != nil {
			return fmt.Errorf("migrate v67 to v68: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 68 {
		if err := migrateV68ToV69(tx); err != nil {
			return fmt.Errorf("migrate v68 to v69: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 69 {
		if err := migrateV69ToV70(tx); err != nil {
			return fmt.Errorf("migrate v69 to v70: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 70 {
		if err := migrateV70ToV71(tx); err != nil {
			return fmt.Errorf("migrate v70 to v71: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 71 {
		if err := migrateV71ToV72(tx); err != nil {
			return fmt.Errorf("migrate v71 to v72: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 72 {
		if err := migrateV72ToV73(tx); err != nil {
			return fmt.Errorf("migrate v72 to v73: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 73 {
		if err := migrateV73ToV74(tx); err != nil {
			return fmt.Errorf("migrate v73 to v74: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 74 {
		if err := migrateV74ToV75(tx); err != nil {
			return fmt.Errorf("migrate v74 to v75: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 75 {
		if err := migrateV75ToV76(tx); err != nil {
			return fmt.Errorf("migrate v75 to v76: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 76 {
		if err := migrateV76ToV77(tx); err != nil {
			return fmt.Errorf("migrate v76 to v77: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 77 {
		if err := migrateV77ToV78(tx); err != nil {
			return fmt.Errorf("migrate v77 to v78: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 78 {
		if err := migrateV78ToV79(tx); err != nil {
			return fmt.Errorf("migrate v78 to v79: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 79 {
		if err := migrateV79ToV80(tx); err != nil {
			return fmt.Errorf("migrate v79 to v80: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 80 {
		if err := migrateV80ToV81(tx); err != nil {
			return fmt.Errorf("migrate v80 to v81: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 81 {
		if err := migrateV81ToV82(tx); err != nil {
			return fmt.Errorf("migrate v81 to v82: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 82 {
		if err := migrateV82ToV83(tx); err != nil {
			return fmt.Errorf("migrate v82 to v83: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 83 {
		if err := migrateV83ToV84(tx); err != nil {
			return fmt.Errorf("migrate v83 to v84: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 84 {
		if err := migrateV84ToV85(tx); err != nil {
			return fmt.Errorf("migrate v84 to v85: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 85 {
		if err := migrateV85ToV86(tx); err != nil {
			return fmt.Errorf("migrate v85 to v86: %w", err)
		}
	}

	if currentVersion >= 1 && currentVersion <= 86 {
		if err := migrateV86ToV87(tx); err != nil {
			return fmt.Errorf("migrate v86 to v87: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration: %w", err)
	}
	if currentVersion <= 87 {
		if err := migrateV87ToV88(db.write); err != nil {
			return fmt.Errorf("migrate v87 to v88: %w", err)
		}
	}
	if currentVersion <= 88 {
		retirementTx, err := db.write.Begin()
		if err != nil {
			return fmt.Errorf("begin v88 to v89 migration: %w", err)
		}
		if err := migrateV88ToV89(retirementTx); err != nil {
			_ = retirementTx.Rollback()
			return fmt.Errorf("migrate v88 to v89: %w", err)
		}
		if err := retirementTx.Commit(); err != nil {
			return fmt.Errorf("commit v88 to v89 migration: %w", err)
		}
	}
	if currentVersion <= 89 {
		resetRequestTx, err := db.write.Begin()
		if err != nil {
			return fmt.Errorf("begin v89 to v90 migration: %w", err)
		}
		if err := migrateV89ToV90(resetRequestTx); err != nil {
			_ = resetRequestTx.Rollback()
			return fmt.Errorf("migrate v89 to v90: %w", err)
		}
		if err := resetRequestTx.Commit(); err != nil {
			return fmt.Errorf("commit v89 to v90 migration: %w", err)
		}
	}
	if currentVersion <= 90 {
		userDeletionTx, err := db.write.Begin()
		if err != nil {
			return fmt.Errorf("begin v90 to v91 migration: %w", err)
		}
		if err := migrateV90ToV91(userDeletionTx); err != nil {
			_ = userDeletionTx.Rollback()
			return fmt.Errorf("migrate v90 to v91: %w", err)
		}
		if err := userDeletionTx.Commit(); err != nil {
			return fmt.Errorf("commit v90 to v91 migration: %w", err)
		}
	}
	if currentVersion <= 91 {
		contactRetirementTx, err := db.write.Begin()
		if err != nil {
			return fmt.Errorf("begin v91 to v92 migration: %w", err)
		}
		if err := migrateV91ToV92(contactRetirementTx); err != nil {
			_ = contactRetirementTx.Rollback()
			return fmt.Errorf("migrate v91 to v92: %w", err)
		}
		if err := contactRetirementTx.Commit(); err != nil {
			return fmt.Errorf("commit v91 to v92 migration: %w", err)
		}
	}
	if currentVersion <= 92 {
		authRetentionTx, err := db.write.Begin()
		if err != nil {
			return fmt.Errorf("begin v92 to v93 migration: %w", err)
		}
		if err := migrateV92ToV93(authRetentionTx); err != nil {
			_ = authRetentionTx.Rollback()
			return fmt.Errorf("migrate v92 to v93: %w", err)
		}
		if err := authRetentionTx.Commit(); err != nil {
			return fmt.Errorf("commit v92 to v93 migration: %w", err)
		}
	}
	if currentVersion <= 93 {
		calendarTx, err := db.write.Begin()
		if err != nil {
			return fmt.Errorf("begin v93 to v94 migration: %w", err)
		}
		if err := migrateV93ToV94(calendarTx); err != nil {
			_ = calendarTx.Rollback()
			return fmt.Errorf("migrate v93 to v94: %w", err)
		}
		if err := calendarTx.Commit(); err != nil {
			return fmt.Errorf("commit v93 to v94 migration: %w", err)
		}
	}
	if currentVersion <= 94 {
		if err := migrateV94ToV95(db.write); err != nil {
			return fmt.Errorf("migrate v94 to v95: %w", err)
		}
	}
	if currentVersion <= 95 {
		if err := migrateV95ToV96(db.write); err != nil {
			return fmt.Errorf("migrate v95 to v96: %w", err)
		}
	}
	if currentVersion <= 96 {
		if err := migrateV96ToV97(db.write); err != nil {
			return fmt.Errorf("migrate v96 to v97: %w", err)
		}
	}
	if currentVersion <= 97 {
		if err := migrateV97ToV98(db.write); err != nil {
			return fmt.Errorf("migrate v97 to v98: %w", err)
		}
	}
	if currentVersion <= 98 {
		if err := migrateV98ToV99(db.write); err != nil {
			return fmt.Errorf("migrate v98 to v99: %w", err)
		}
	}
	if currentVersion <= 99 {
		if err := migrateV99ToV100(db.write); err != nil {
			return fmt.Errorf("migrate v99 to v100: %w", err)
		}
	}
	if currentVersion <= 100 {
		if err := migrateV100ToV101(db.write); err != nil {
			return fmt.Errorf("migrate v100 to v101: %w", err)
		}
	}
	if currentVersion <= 101 {
		if err := migrateV101ToV102(db.write); err != nil {
			return fmt.Errorf("migrate v101 to v102: %w", err)
		}
	}
	if currentVersion <= 102 {
		if err := migrateV102ToV103(db.write); err != nil {
			return fmt.Errorf("migrate v102 to v103: %w", err)
		}
	}

	if currentVersion <= 103 {
		if err := migrateV103ToV104(db.write); err != nil {
			return fmt.Errorf("migrate v103 to v104: %w", err)
		}
	}
	if currentVersion <= 104 {
		if err := migrateV104ToV105(db.write); err != nil {
			return fmt.Errorf("migrate v104 to v105: %w", err)
		}
	}
	if currentVersion <= 105 {
		if err := migrateV105ToV106(db.write); err != nil {
			return fmt.Errorf("migrate v105 to v106: %w", err)
		}
	}

	if currentVersion <= 106 {
		if err := migrateV106ToV107(db.write); err != nil {
			return fmt.Errorf("migrate v106 to v107: %w", err)
		}
	}

	if currentVersion <= 107 {
		if err := migrateV107ToV108(db.write); err != nil {
			return fmt.Errorf("migrate v107 to v108: %w", err)
		}
	}
	if currentVersion <= 108 {
		if err := migrateV108ToV109(db.write); err != nil {
			return fmt.Errorf("migrate v108 to v109: %w", err)
		}
	}
	if currentVersion <= 109 {
		if err := migrateV109ToV110(db.write); err != nil {
			return fmt.Errorf("migrate v109 to v110: %w", err)
		}
	}
	if currentVersion <= 110 {
		if err := migrateV110ToV111(db.write); err != nil {
			return fmt.Errorf("migrate v110 to v111: %w", err)
		}
	}
	if currentVersion <= 111 {
		if err := migrateV111ToV112(db.write); err != nil {
			return fmt.Errorf("migrate v111 to v112: %w", err)
		}
	}
	if currentVersion <= 112 {
		if err := migrateV112ToV113(db.write); err != nil {
			return fmt.Errorf("migrate v112 to v113: %w", err)
		}
	}
	if currentVersion <= 113 {
		if err := migrateV113ToV114(db.write); err != nil {
			return fmt.Errorf("migrate v113 to v114: %w", err)
		}
	}
	if currentVersion <= 114 {
		if err := migrateV114ToV115(db.write); err != nil {
			return fmt.Errorf("migrate v114 to v115: %w", err)
		}
	}
	if currentVersion <= 115 {
		if err := migrateV115ToV116(db.write); err != nil {
			return fmt.Errorf("migrate v115 to v116: %w", err)
		}
	}
	if currentVersion <= 116 {
		if err := migrateV116ToV117(db.write); err != nil {
			return fmt.Errorf("migrate v116 to v117: %w", err)
		}
	}
	if currentVersion <= 117 {
		if err := migrateV117ToV118(db.write); err != nil {
			return fmt.Errorf("migrate v117 to v118: %w", err)
		}
	}
	if currentVersion <= 118 {
		if err := migrateV118ToV119(db.write); err != nil {
			return fmt.Errorf("migrate v118 to v119: %w", err)
		}
	}
	if currentVersion <= 119 {
		if err := migrateV119ToV120(db.write); err != nil {
			return fmt.Errorf("migrate v119 to v120: %w", err)
		}
	}
	if currentVersion <= 120 {
		if err := migrateV120ToV121(db.write); err != nil {
			return fmt.Errorf("migrate v120 to v121: %w", err)
		}
	}
	if currentVersion <= 121 {
		if err := migrateV121ToV122(db.write); err != nil {
			return fmt.Errorf("migrate v121 to v122: %w", err)
		}
	}
	if currentVersion <= 122 {
		if err := migrateV122ToV123(db.write); err != nil {
			return fmt.Errorf("migrate v122 to v123: %w", err)
		}
	}
	if currentVersion <= 123 {
		if err := migrateV123ToV124(db.write); err != nil {
			return fmt.Errorf("migrate v123 to v124: %w", err)
		}
	}
	if currentVersion <= 124 {
		if err := migrateV124ToV125(db.write); err != nil {
			return fmt.Errorf("migrate v124 to v125: %w", err)
		}
	}
	if currentVersion <= 125 {
		if err := migrateV125ToV126(db.write); err != nil {
			return fmt.Errorf("migrate v125 to v126: %w", err)
		}
	}
	if currentVersion <= 126 {
		if err := migrateV126ToV127(db.write); err != nil {
			return fmt.Errorf("migrate v126 to v127: %w", err)
		}
	}
	if currentVersion <= 127 {
		if err := migrateV127ToV128(db.write); err != nil {
			return fmt.Errorf("migrate v127 to v128: %w", err)
		}
	}
	if currentVersion <= 128 {
		if err := migrateV128ToV129(db.write); err != nil {
			return fmt.Errorf("migrate v128 to v129: %w", err)
		}
	}
	if currentVersion <= 129 {
		if err := migrateV129ToV130(db.write); err != nil {
			return fmt.Errorf("migrate v129 to v130: %w", err)
		}
	}
	if currentVersion <= 130 {
		if err := migrateV130ToV131(db.write); err != nil {
			return fmt.Errorf("migrate v130 to v131: %w", err)
		}
	}
	if currentVersion <= 131 {
		if err := migrateV131ToV132(db.write); err != nil {
			return fmt.Errorf("migrate v131 to v132: %w", err)
		}
	}
	if currentVersion <= 132 {
		if err := migrateV132ToV133(db.write); err != nil {
			return fmt.Errorf("migrate v132 to v133: %w", err)
		}
	}
	if currentVersion <= 133 {
		if err := migrateV133ToV134(db.write); err != nil {
			return fmt.Errorf("migrate v133 to v134: %w", err)
		}
	}
	if currentVersion <= 134 {
		if err := migrateV134ToV135(db.write); err != nil {
			return fmt.Errorf("migrate v134 to v135: %w", err)
		}
	}
	if currentVersion <= 135 {
		if err := migrateV135ToV136(db.write); err != nil {
			return fmt.Errorf("migrate v135 to v136: %w", err)
		}
	}
	if currentVersion <= 136 {
		if err := migrateV136ToV137(db.write); err != nil {
			return fmt.Errorf("migrate v136 to v137: %w", err)
		}
	}
	if currentVersion <= 137 {
		if err := migrateV137ToV138(db.write); err != nil {
			return fmt.Errorf("migrate v137 to v138: %w", err)
		}
	}
	if currentVersion <= 138 {
		if err := migrateV138ToV139(db.write); err != nil {
			return fmt.Errorf("migrate v138 to v139: %w", err)
		}
	}
	if currentVersion <= 139 {
		if err := migrateV139ToV140(db.write); err != nil {
			return fmt.Errorf("migrate v139 to v140: %w", err)
		}
	}
	if currentVersion <= 140 {
		if err := migrateV140ToV141(db.write); err != nil {
			return fmt.Errorf("migrate v140 to v141: %w", err)
		}
	}
	if currentVersion <= 141 {
		if err := migrateV141ToV142(db.write); err != nil {
			return fmt.Errorf("migrate v141 to v142: %w", err)
		}
	}
	if currentVersion <= 142 {
		if err := migrateV142ToV143(db.write); err != nil {
			return fmt.Errorf("migrate v142 to v143: %w", err)
		}
	}
	if currentVersion <= 143 {
		if err := migrateV143ToV144(db.write); err != nil {
			return fmt.Errorf("migrate v143 to v144: %w", err)
		}
	}
	if currentVersion <= 144 {
		if err := migrateV144ToV145(db.write); err != nil {
			return fmt.Errorf("migrate v144 to v145: %w", err)
		}
	}
	if currentVersion <= 145 {
		if err := migrateV145ToV146(db.write); err != nil {
			return fmt.Errorf("migrate v145 to v146: %w", err)
		}
	}

	if currentVersion <= 146 {
		if err := migrateV146ToV147(db.write); err != nil {
			return fmt.Errorf("migrate v146 to v147: %w", err)
		}
	}

	if currentVersion <= 147 {
		if err := migrateV147ToV148(db.write); err != nil {
			return fmt.Errorf("migrate v147 to v148: %w", err)
		}
	}

	if currentVersion <= 148 {
		if err := migrateV148ToV149(db.write); err != nil {
			return fmt.Errorf("migrate v148 to v149: %w", err)
		}
	}

	if currentVersion <= 149 {
		if err := migrateV149ToV150(db.write); err != nil {
			return fmt.Errorf("migrate v149 to v150: %w", err)
		}
	}
	if currentVersion <= 150 {
		if err := migrateV150ToV151(db.write); err != nil {
			return fmt.Errorf("migrate v150 to v151: %w", err)
		}
	}
	if currentVersion <= 151 {
		if err := migrateV151ToV152(db.write); err != nil {
			return fmt.Errorf("migrate v151 to v152: %w", err)
		}
	}

	if currentVersion <= 152 {
		if err := migrateV152ToV153(db.write); err != nil {
			return fmt.Errorf("migrate v152 to v153: %w", err)
		}
	}

	if currentVersion <= 153 {
		if err := migrateV153ToV154(db.write); err != nil {
			return fmt.Errorf("migrate v153 to v154: %w", err)
		}
	}
	if currentVersion <= 154 {
		if err := migrateV154ToV155(db.write); err != nil {
			return fmt.Errorf("migrate v154 to v155: %w", err)
		}
	}

	if currentVersion <= 155 {
		if err := migrateV155ToV156(db.write); err != nil {
			return fmt.Errorf("migrate v155 to v156: %w", err)
		}
	}

	if currentVersion <= 156 {
		if err := migrateV156ToV157(db.write); err != nil {
			return fmt.Errorf("migrate v156 to v157: %w", err)
		}
	}

	if currentVersion <= 157 {
		if err := migrateV157ToV158(db.write); err != nil {
			return fmt.Errorf("migrate v157 to v158: %w", err)
		}
	}

	if currentVersion <= 158 {
		if err := migrateV158ToV159(db.write); err != nil {
			return fmt.Errorf("migrate v158 to v159: %w", err)
		}
	}

	if currentVersion <= 159 {
		if err := migrateV159ToV160(db.write); err != nil {
			return fmt.Errorf("migrate v159 to v160: %w", err)
		}
	}

	if currentVersion <= 160 {
		if err := migrateV160ToV161(db.write); err != nil {
			return fmt.Errorf("migrate v160 to v161: %w", err)
		}
	}

	if currentVersion <= 161 {
		if err := migrateV161ToV162(db.write); err != nil {
			return fmt.Errorf("migrate v161 to v162: %w", err)
		}
	}

	if currentVersion <= 162 {
		if err := migrateV162ToV163(db.write); err != nil {
			return fmt.Errorf("migrate v162 to v163: %w", err)
		}
	}

	if currentVersion <= 163 {
		if err := migrateV163ToV164(db.write); err != nil {
			return fmt.Errorf("migrate v163 to v164: %w", err)
		}
	}

	if currentVersion <= 164 {
		if err := migrateV164ToV165(db.write); err != nil {
			return fmt.Errorf("migrate v164 to v165: %w", err)
		}
	}
	if currentVersion <= 165 {
		if err := migrateV165ToV166(db.write); err != nil {
			return fmt.Errorf("migrate v165 to v166: %w", err)
		}
	}
	if currentVersion <= 166 {
		if err := migrateV166ToV167(db.write); err != nil {
			return fmt.Errorf("migrate v166 to v167: %w", err)
		}
	}
	if currentVersion <= 167 {
		if err := migrateV167ToV168(db.write); err != nil {
			return fmt.Errorf("migrate v167 to v168: %w", err)
		}
	}
	if currentVersion <= 168 {
		if err := migrateV168ToV169(db.write); err != nil {
			return fmt.Errorf("migrate v168 to v169: %w", err)
		}
	}
	if currentVersion <= 169 {
		if err := migrateV169ToV170(db.write); err != nil {
			return fmt.Errorf("migrate v169 to v170: %w", err)
		}
	}
	if currentVersion <= 170 {
		if err := migrateV170ToV171(db.write); err != nil {
			return fmt.Errorf("migrate v170 to v171: %w", err)
		}
	}
	if currentVersion <= 171 {
		if err := migrateV171ToV172(db.write); err != nil {
			return fmt.Errorf("migrate v171 to v172: %w", err)
		}
	}
	if currentVersion <= 172 {
		if err := migrateV172ToV173(db.write); err != nil {
			return fmt.Errorf("migrate v172 to v173: %w", err)
		}
	}
	if currentVersion <= 173 {
		if err := migrateV173ToV174(db.write); err != nil {
			return fmt.Errorf("migrate v173 to v174: %w", err)
		}
	}
	if currentVersion <= 174 {
		if err := migrateV174ToV175(db.write); err != nil {
			return fmt.Errorf("migrate v174 to v175: %w", err)
		}
	}
	if currentVersion <= 175 {
		if err := migrateV175ToV176(db.write); err != nil {
			return fmt.Errorf("migrate v175 to v176: %w", err)
		}
	}
	if currentVersion <= 176 {
		if err := migrateV176ToV177(db.write); err != nil {
			return fmt.Errorf("migrate v176 to v177: %w", err)
		}
	}
	if currentVersion <= 177 {
		if err := migrateV177ToV178(db.write); err != nil {
			return fmt.Errorf("migrate v177 to v178: %w", err)
		}
	}
	if currentVersion <= 178 {
		if err := migrateV178ToV179(db.write); err != nil {
			return fmt.Errorf("migrate v178 to v179: %w", err)
		}
	}
	if currentVersion <= 179 {
		if err := migrateV179ToV180(db.write); err != nil {
			return fmt.Errorf("migrate v179 to v180: %w", err)
		}
	}

	if _, err := db.write.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		log.Printf("wal checkpoint: %v", err)
	}
	return nil
}

func migrateV87ToV88(db *sql.DB) (returnErr error) {
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration connection: %w", err)
	}
	defer conn.Close()

	var currentVersion int
	if err := conn.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&currentVersion); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if currentVersion != 87 {
		return fmt.Errorf("expected schema version 87, found %d", currentVersion)
	}
	var userTableCount int
	if err := conn.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'users'`,
	).Scan(&userTableCount); err != nil {
		return fmt.Errorf("inspect legacy users table: %w", err)
	}
	if userTableCount == 0 {
		if _, err := conn.ExecContext(ctx, `INSERT OR REPLACE INTO schema_version (version) VALUES (88)`); err != nil {
			return fmt.Errorf("mark schema version 88 without users table: %w", err)
		}
		return nil
	}
	if err := validateLegacyUsernames(ctx, conn); err != nil {
		return err
	}

	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return fmt.Errorf("disable foreign keys: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA legacy_alter_table = ON`); err != nil {
		_, _ = conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`)
		return fmt.Errorf("enable legacy alter table mode: %w", err)
	}
	defer func() {
		if _, err := conn.ExecContext(ctx, `PRAGMA legacy_alter_table = OFF`); returnErr == nil && err != nil {
			returnErr = fmt.Errorf("disable legacy alter table mode: %w", err)
		}
		if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`); returnErr == nil && err != nil {
			returnErr = fmt.Errorf("restore foreign keys: %w", err)
		}
	}()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin username-only user migration: %w", err)
	}
	defer tx.Rollback()

	statements := []string{
		`ALTER TABLE users RENAME TO users_v87`,
		`CREATE TABLE users (
			id TEXT PRIMARY KEY,
			username TEXT NOT NULL,
			username_normalized TEXT NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			avatar_url TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('pending', 'active', 'disabled')),
			auth_version INTEGER NOT NULL DEFAULT 1 CHECK (auth_version > 0),
			mfa_required INTEGER NOT NULL DEFAULT 0 CHECK (mfa_required IN (0, 1)),
			last_login_at DATETIME,
			disabled_at DATETIME,
			disabled_by TEXT REFERENCES users(id) ON DELETE SET NULL,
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
		)`,
		`INSERT INTO users (
			id, username, username_normalized, name, avatar_url, status, auth_version,
			mfa_required, last_login_at, disabled_at, disabled_by, user_type, is_admin,
			created_at, updated_at
		)
		SELECT id, trim(username), lower(trim(username)), name, avatar_url, status,
			auth_version, mfa_required, last_login_at, disabled_at, disabled_by,
			user_type, is_admin, created_at, updated_at
		FROM users_v87`,
		`DROP TABLE users_v87`,
		`CREATE UNIQUE INDEX idx_users_username_normalized ON users(username_normalized)`,
		`CREATE INDEX idx_users_status ON users(status)`,
		`CREATE TRIGGER users_management_type_insert
		BEFORE INSERT ON users
		WHEN NEW.is_admin = 1 AND NEW.user_type != 'management'
		BEGIN
			SELECT RAISE(ABORT, 'administrator must be a management user');
		END`,
		`CREATE TRIGGER users_management_type_update
		BEFORE UPDATE OF is_admin, user_type ON users
		WHEN NEW.is_admin = 1 AND NEW.user_type != 'management'
		 AND (OLD.is_admin != NEW.is_admin OR OLD.user_type != NEW.user_type)
		BEGIN
			SELECT RAISE(ABORT, 'administrator must be a management user');
		END`,
		`CREATE TRIGGER users_management_mailbox_update
		BEFORE UPDATE OF user_type ON users
		WHEN NEW.user_type = 'management'
		 AND EXISTS (SELECT 1 FROM accounts WHERE user_id = NEW.id)
		BEGIN
			SELECT RAISE(ABORT, 'management user cannot own a mailbox');
		END`,
		`CREATE TRIGGER users_management_identity_update
		BEFORE UPDATE OF user_type ON users
		WHEN NEW.user_type = 'management'
		 AND EXISTS (SELECT 1 FROM auth_identities WHERE user_id = NEW.id)
		BEGIN
			SELECT RAISE(ABORT, 'management user cannot own an application sign-in identity');
		END`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rebuild users table: %w", err)
		}
	}
	if err := foreignKeyCheckTx(tx); err != nil {
		return err
	}
	if err := markSchemaVersion(tx, 88); err != nil {
		return fmt.Errorf("mark schema version 88: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit username-only user migration: %w", err)
	}
	return nil
}

func validateLegacyUsernames(ctx context.Context, conn *sql.Conn) error {
	rows, err := conn.QueryContext(ctx, `SELECT id, COALESCE(username, '') FROM users ORDER BY id`)
	if err != nil {
		return fmt.Errorf("read legacy usernames: %w", err)
	}
	defer rows.Close()

	owners := make(map[string]string)
	for rows.Next() {
		var userID, username string
		if err := rows.Scan(&userID, &username); err != nil {
			return fmt.Errorf("scan legacy username: %w", err)
		}
		normalized, err := validateStorageUsername(username)
		if err != nil {
			return fmt.Errorf("user %q requires a valid username before upgrading: %w", userID, err)
		}
		if ownerID, exists := owners[normalized]; exists {
			return fmt.Errorf("users %q and %q have conflicting usernames before upgrading", ownerID, userID)
		}
		owners[normalized] = userID
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read legacy usernames: %w", err)
	}
	return nil
}

func validateStorageUsername(value string) (string, error) {
	display := strings.TrimSpace(value)
	if len(display) < 3 || len(display) > 32 {
		return "", fmt.Errorf("username must contain 3 to 32 characters")
	}
	normalized := strings.ToLower(display)
	for index := 0; index < len(normalized); index++ {
		character := normalized[index]
		if (character >= 'a' && character <= 'z') || (character >= '0' && character <= '9') ||
			character == '.' || character == '_' || character == '-' {
			continue
		}
		return "", fmt.Errorf("username contains an unsupported character")
	}
	isAlphanumeric := func(character byte) bool {
		return (character >= 'a' && character <= 'z') || (character >= '0' && character <= '9')
	}
	if !isAlphanumeric(normalized[0]) || !isAlphanumeric(normalized[len(normalized)-1]) {
		return "", fmt.Errorf("username must start and end with a letter or number")
	}
	return normalized, nil
}

func migrateV1ToV2(tx *sql.Tx) error {
	migrations := []string{
		`DROP TABLE IF EXISTS message_fts`,
		`CREATE VIRTUAL TABLE message_fts USING fts5(subject, sender, recipients, body)`,
		`CREATE TRIGGER IF NOT EXISTS trg_messages_after_insert
		 AFTER INSERT ON messages
		 BEGIN
		     INSERT INTO message_fts(rowid, subject, sender, recipients, body)
		     VALUES (NEW.id, NEW.subject, NEW.from_name || ' <' || NEW.from_email || '>', '', COALESCE(NEW.preview_text, ''));
		 END`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (2)`,
	}

	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV2ToV3(tx *sql.Tx) error {
	migrations := []string{
		`ALTER TABLE accounts ADD COLUMN imap_host TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE accounts ADD COLUMN imap_port INTEGER NOT NULL DEFAULT 993`,
		`ALTER TABLE accounts ADD COLUMN imap_tls_mode TEXT NOT NULL DEFAULT 'tls'`,
		`ALTER TABLE accounts ADD COLUMN smtp_host TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE accounts ADD COLUMN smtp_port INTEGER NOT NULL DEFAULT 465`,
		`ALTER TABLE accounts ADD COLUMN smtp_tls_mode TEXT NOT NULL DEFAULT 'tls'`,
		`ALTER TABLE accounts ADD COLUMN username TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE accounts ADD COLUMN encrypted_password BLOB`,
		`ALTER TABLE accounts ADD COLUMN auth_method TEXT NOT NULL DEFAULT 'plain'`,
		`ALTER TABLE folders ADD COLUMN highest_seen_uid INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE folders ADD COLUMN highest_modseq INTEGER`,
		`ALTER TABLE folders ADD COLUMN last_full_sync_at DATETIME`,
		`ALTER TABLE folders ADD COLUMN last_incremental_sync_at DATETIME`,
		`ALTER TABLE folders ADD COLUMN sync_error TEXT`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (3)`,
	}

	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV3ToV4(tx *sql.Tx) error {
	migrations := []string{
		`ALTER TABLE accounts ADD COLUMN smtp_username TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE accounts ADD COLUMN encrypted_smtp_password BLOB`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (4)`,
	}

	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV4ToV5(tx *sql.Tx) error {
	migrations := []string{
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_account_internet_msg_id
		 ON messages(account_id, internet_message_id)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (5)`,
	}

	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV5ToV6(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS app_settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (6)`,
	}

	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV6ToV7(tx *sql.Tx) error {
	migrations := []string{
		`ALTER TABLE messages ADD COLUMN in_reply_to TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE messages ADD COLUMN "references" TEXT NOT NULL DEFAULT ''`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (7)`,
	}

	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV7ToV8(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS threads (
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
		)`,
		`ALTER TABLE messages ADD COLUMN message_id_normalized TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE messages ADD COLUMN normalized_subject TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE messages ADD COLUMN thread_parent_id INTEGER REFERENCES messages(id) ON DELETE SET NULL`,
		`ALTER TABLE messages ADD COLUMN provider_thread_id TEXT`,
		`CREATE TABLE IF NOT EXISTS message_references (
			message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
			referenced_message_id TEXT NOT NULL,
			ordinal INTEGER NOT NULL,
			PRIMARY KEY (message_id, ordinal)
		)`,
		`CREATE TABLE IF NOT EXISTS unresolved_references (
			account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			referenced_message_id TEXT NOT NULL,
			child_message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
			ordinal INTEGER NOT NULL,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (account_id, referenced_message_id, child_message_id, ordinal)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_threads_account_last ON threads(account_id, last_message_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_threads_subject ON threads(account_id, normalized_subject, last_message_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_msgid_norm ON messages(account_id, message_id_normalized)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_thread_date ON messages(account_id, thread_id, date_received)`,
		`CREATE INDEX IF NOT EXISTS idx_message_references_ref ON message_references(referenced_message_id)`,
		`CREATE INDEX IF NOT EXISTS idx_unresolved_references_ref ON unresolved_references(account_id, referenced_message_id)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (8)`,
	}

	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV8ToV9(tx *sql.Tx) error {
	migrations := []string{
		`DELETE FROM message_references`,
		`DELETE FROM unresolved_references`,
		`DELETE FROM threads`,
		`UPDATE messages SET thread_id = NULL, thread_parent_id = NULL, message_id_normalized = '', normalized_subject = ''`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (9)`,
	}

	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV9ToV10(tx *sql.Tx) error {
	migrations := []string{
		`DELETE FROM message_references`,
		`DELETE FROM unresolved_references`,
		`DELETE FROM threads`,
		`UPDATE messages SET thread_id = NULL, thread_parent_id = NULL, message_id_normalized = '', normalized_subject = ''`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (10)`,
	}

	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV10ToV11(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS remote_content_senders (
			sender_email TEXT PRIMARY KEY,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS remote_content_messages (
			message_id INTEGER PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE
		)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (11)`,
	}

	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV11ToV12(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS users (
			id TEXT PRIMARY KEY,
			email TEXT NOT NULL UNIQUE,
			name TEXT NOT NULL DEFAULT '',
			avatar_url TEXT NOT NULL DEFAULT '',
			is_admin INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS oauth_accounts (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			provider TEXT NOT NULL,
			provider_account_id TEXT NOT NULL,
			access_token TEXT NOT NULL DEFAULT '',
			refresh_token TEXT NOT NULL DEFAULT '',
			token_type TEXT NOT NULL DEFAULT 'Bearer',
			expires_at DATETIME,
			scopes TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_oauth_provider_account
			ON oauth_accounts(provider, provider_account_id)`,
		`CREATE INDEX IF NOT EXISTS idx_oauth_accounts_user
			ON oauth_accounts(user_id)`,
		`CREATE TABLE IF NOT EXISTS sessions (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			token TEXT NOT NULL UNIQUE,
			user_agent TEXT NOT NULL DEFAULT '',
			expires_at DATETIME NOT NULL,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_token ON sessions(token)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_expires ON sessions(expires_at)`,
		`ALTER TABLE accounts ADD COLUMN user_id TEXT REFERENCES users(id) ON DELETE CASCADE`,
		`CREATE INDEX IF NOT EXISTS idx_accounts_user ON accounts(user_id)`,
		`ALTER TABLE app_settings ADD COLUMN user_id TEXT REFERENCES users(id) ON DELETE CASCADE`,
		`CREATE INDEX IF NOT EXISTS idx_app_settings_user ON app_settings(user_id)`,
		`UPDATE accounts SET user_id = 'default' WHERE user_id IS NULL`,
		`UPDATE app_settings SET user_id = 'default' WHERE user_id IS NULL`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (12)`,
	}

	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV12ToV13(tx *sql.Tx) error {
	migrations := []string{
		`ALTER TABLE accounts ADD COLUMN is_deleting INTEGER NOT NULL DEFAULT 0`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (13)`,
	}

	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV13ToV14(tx *sql.Tx) error {
	migrations := []string{
		`ALTER TABLE messages ADD COLUMN body_html_original_path TEXT`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (14)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV14ToV15(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS signatures (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			html_body TEXT NOT NULL DEFAULT '',
			text_body TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_signatures_user ON signatures(user_id, name)`,
		`CREATE TABLE IF NOT EXISTS account_signature_settings (
			account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
			new_signature_id TEXT REFERENCES signatures(id) ON DELETE SET NULL,
			reply_signature_id TEXT REFERENCES signatures(id) ON DELETE SET NULL,
			forward_signature_id TEXT REFERENCES signatures(id) ON DELETE SET NULL,
			new_enabled INTEGER NOT NULL DEFAULT 0,
			reply_enabled INTEGER NOT NULL DEFAULT 0,
			forward_enabled INTEGER NOT NULL DEFAULT 0,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (15)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV15ToV16(tx *sql.Tx) error {
	migrations := []string{
		`ALTER TABLE account_signature_settings ADD COLUMN reply_placement TEXT NOT NULL DEFAULT 'before'`,
		`ALTER TABLE account_signature_settings ADD COLUMN forward_placement TEXT NOT NULL DEFAULT 'before'`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (16)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV16ToV17(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS sender_avatars (
			email_hash TEXT PRIMARY KEY,
			email TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT 'gravatar',
			status TEXT NOT NULL DEFAULT 'pending',
			content_type TEXT NOT NULL DEFAULT '',
			image_data BLOB,
			fetched_at DATETIME,
			expires_at DATETIME,
			next_retry_at DATETIME,
			error TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sender_avatars_status_retry ON sender_avatars(status, next_retry_at)`,
		`CREATE INDEX IF NOT EXISTS idx_sender_avatars_expires ON sender_avatars(expires_at)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (17)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV17ToV18(tx *sql.Tx) error {
	migrations := []string{
		`ALTER TABLE sender_avatars ADD COLUMN gravatar_status TEXT NOT NULL DEFAULT 'unchecked'`,
		`ALTER TABLE sender_avatars ADD COLUMN gravatar_checked_at DATETIME`,
		`ALTER TABLE sender_avatars ADD COLUMN bimi_status TEXT NOT NULL DEFAULT 'unchecked'`,
		`ALTER TABLE sender_avatars ADD COLUMN bimi_checked_at DATETIME`,
		`UPDATE sender_avatars
		 SET gravatar_status = CASE
		 	WHEN source = 'gravatar' AND status = 'found' THEN 'found'
		 	WHEN source = 'gravatar' AND status = 'error' THEN 'error'
		 	WHEN status IN ('found', 'missing') THEN 'missing'
		 	ELSE gravatar_status
		 END`,
		`UPDATE sender_avatars
		 SET bimi_status = CASE
		 	WHEN source = 'bimi' AND status = 'found' THEN 'found'
		 	WHEN source = 'bimi' AND status = 'error' THEN 'error'
		 	WHEN source = 'none' AND status = 'missing' THEN 'missing'
		 	ELSE bimi_status
		 END`,
		`UPDATE sender_avatars SET gravatar_checked_at = fetched_at WHERE gravatar_status != 'unchecked' AND fetched_at IS NOT NULL`,
		`UPDATE sender_avatars SET bimi_checked_at = fetched_at WHERE bimi_status NOT IN ('unchecked', 'skipped') AND fetched_at IS NOT NULL`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (18)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV18ToV19(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS avatar_attempt_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			email_hash TEXT NOT NULL DEFAULT '',
			email TEXT NOT NULL DEFAULT '',
			provider TEXT NOT NULL,
			status TEXT NOT NULL,
			message TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_avatar_attempt_logs_created ON avatar_attempt_logs(created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_avatar_attempt_logs_provider_status ON avatar_attempt_logs(provider, status, created_at DESC)`,
		`INSERT INTO avatar_attempt_logs (email_hash, email, provider, status, message, created_at)
		 SELECT email_hash, email, 'gravatar', gravatar_status,
		 	CASE WHEN gravatar_status = 'error' THEN error ELSE '' END,
		 	COALESCE(gravatar_checked_at, fetched_at, updated_at, CURRENT_TIMESTAMP)
		 FROM sender_avatars
		 WHERE gravatar_status IN ('found', 'missing', 'error')`,
		`INSERT INTO avatar_attempt_logs (email_hash, email, provider, status, message, created_at)
		 SELECT email_hash, email, 'bimi', bimi_status,
		 	CASE WHEN bimi_status = 'error' THEN error ELSE '' END,
		 	COALESCE(bimi_checked_at, fetched_at, updated_at, CURRENT_TIMESTAMP)
		 FROM sender_avatars
		 WHERE bimi_status IN ('found', 'missing', 'skipped', 'error')`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (19)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV19ToV20(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS avatar_provider_states (
			email_hash TEXT NOT NULL,
			email TEXT NOT NULL DEFAULT '',
			provider TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'unchecked',
			message TEXT NOT NULL DEFAULT '',
			checked_at DATETIME,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (email_hash, provider)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_avatar_provider_states_provider_status ON avatar_provider_states(provider, status)`,
		`INSERT OR REPLACE INTO avatar_provider_states (email_hash, email, provider, status, message, checked_at)
		 SELECT email_hash, email, 'gravatar', gravatar_status,
		 	CASE WHEN gravatar_status = 'error' THEN error ELSE '' END,
		 	gravatar_checked_at
		 FROM sender_avatars
		 WHERE gravatar_status != 'unchecked'`,
		`INSERT OR REPLACE INTO avatar_provider_states (email_hash, email, provider, status, message, checked_at)
		 SELECT email_hash, email, 'bimi', bimi_status,
		 	CASE WHEN bimi_status = 'error' THEN error ELSE '' END,
		 	bimi_checked_at
		 FROM sender_avatars
		 WHERE bimi_status != 'unchecked'`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (20)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV20ToV21(tx *sql.Tx) error {
	migrations := []string{
		`ALTER TABLE sender_avatars ADD COLUMN storage_path TEXT NOT NULL DEFAULT ''`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (21)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV21ToV22(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS contacts (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			display_name TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT 'observed',
			is_manual INTEGER NOT NULL DEFAULT 0,
			is_deleted INTEGER NOT NULL DEFAULT 0,
			suppress_auto_create INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS contact_emails (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			contact_id TEXT NOT NULL REFERENCES contacts(id) ON DELETE CASCADE,
			email TEXT NOT NULL,
			normalized_email TEXT NOT NULL,
			label TEXT NOT NULL DEFAULT '',
			is_primary INTEGER NOT NULL DEFAULT 0,
			observed_name TEXT NOT NULL DEFAULT '',
			message_count INTEGER NOT NULL DEFAULT 0,
			last_seen_at DATETIME,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(user_id, normalized_email),
			UNIQUE(contact_id, normalized_email)
		)`,
		`CREATE TABLE IF NOT EXISTS contact_sources (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			contact_id TEXT NOT NULL REFERENCES contacts(id) ON DELETE CASCADE,
			provider TEXT NOT NULL,
			account_id TEXT NOT NULL DEFAULT '',
			remote_id TEXT NOT NULL DEFAULT '',
			etag TEXT NOT NULL DEFAULT '',
			sync_token TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_contacts_user_name ON contacts(user_id, is_deleted, display_name COLLATE NOCASE)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_emails_contact ON contact_emails(contact_id)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_emails_search ON contact_emails(user_id, normalized_email)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_sources_contact ON contact_sources(contact_id)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (22)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV22ToV23(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS contact_save_targets (
			contact_id TEXT NOT NULL REFERENCES contacts(id) ON DELETE CASCADE,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			target TEXT NOT NULL,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (contact_id, target)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_save_targets_user ON contact_save_targets(user_id, target)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (23)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV23ToV24(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS contact_activity_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			event_type TEXT NOT NULL,
			email TEXT NOT NULL DEFAULT '',
			message TEXT NOT NULL DEFAULT '',
			event_count INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_activity_events_user_created ON contact_activity_events(user_id, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_activity_events_type_created ON contact_activity_events(event_type, created_at DESC)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (24)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV24ToV25(tx *sql.Tx) error {
	if ok, err := columnExistsTx(tx, "accounts", "provider"); err != nil {
		return err
	} else if !ok {
		if _, err := tx.Exec(`ALTER TABLE accounts ADD COLUMN provider TEXT NOT NULL DEFAULT 'imap'`); err != nil {
			return err
		}
	}

	if ok, err := columnExistsTx(tx, "accounts", "provider_account_id"); err != nil {
		return err
	} else if !ok {
		if _, err := tx.Exec(`ALTER TABLE accounts ADD COLUMN provider_account_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}

	migrations := []string{
		`UPDATE accounts SET provider = 'gmail' WHERE provider = 'imap' AND imap_host = 'imap.gmail.com' AND auth_method = 'oauth2'`,
		`CREATE INDEX IF NOT EXISTS idx_accounts_provider_identity ON accounts(provider, provider_account_id)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (25)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV25ToV26(tx *sql.Tx) error {
	migrations := []string{
		`UPDATE contacts
		 SET source = 'synced:' || (
		   SELECT a.id FROM accounts a
		   WHERE a.user_id = contacts.user_id AND a.provider = 'gmail'
		   LIMIT 1
		 )
		 WHERE source = 'provider:gmail'
		   AND 1 = (SELECT COUNT(*) FROM accounts a WHERE a.user_id = contacts.user_id AND a.provider = 'gmail')`,
		`INSERT OR IGNORE INTO contact_save_targets (contact_id, user_id, target, created_at, updated_at)
		 SELECT cst.contact_id, cst.user_id, 'account:' || a.id, cst.created_at, CURRENT_TIMESTAMP
		 FROM contact_save_targets cst
		 JOIN accounts a ON a.user_id = cst.user_id AND a.provider = 'gmail'
		 WHERE cst.target = 'gmail'
		   AND 1 = (SELECT COUNT(*) FROM accounts ga WHERE ga.user_id = cst.user_id AND ga.provider = 'gmail')`,
		`DELETE FROM contact_save_targets
		 WHERE target = 'gmail'
		   AND 1 = (SELECT COUNT(*) FROM accounts a WHERE a.user_id = contact_save_targets.user_id AND a.provider = 'gmail')`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (26)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV26ToV27(tx *sql.Tx) error {
	migrations := []string{
		`DELETE FROM contact_sources
		 WHERE rowid NOT IN (
		   SELECT MIN(rowid)
		   FROM contact_sources
		   GROUP BY user_id, contact_id, provider, account_id
		 )`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_contact_sources_contact_provider_account
		 ON contact_sources(user_id, contact_id, provider, account_id)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_sources_remote
		 ON contact_sources(user_id, provider, account_id, remote_id)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (27)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV27ToV28(tx *sql.Tx) error {
	migrations := []string{
		`CREATE INDEX IF NOT EXISTS idx_folders_role_account
		 ON folders(role, account_id, id)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_account_date_id
		 ON messages(account_id, date_received DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_folder_state_folder_deleted_msg
		 ON message_folder_state(folder_id, is_deleted, message_id)`,
		`CREATE INDEX IF NOT EXISTS idx_folder_state_starred_deleted_msg
		 ON message_folder_state(is_starred, is_deleted, message_id)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (28)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV28ToV29(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS folder_thread_state (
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
		)`,
		`CREATE INDEX IF NOT EXISTS idx_folder_thread_state_folder_last
		 ON folder_thread_state(folder_id, last_message_at DESC, head_message_id DESC)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (29)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV29ToV30(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS account_contact_sync_configs (
			account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			provider TEXT NOT NULL DEFAULT 'carddav',
			enabled INTEGER NOT NULL DEFAULT 0,
			base_url TEXT NOT NULL DEFAULT '',
			addressbook_url TEXT NOT NULL DEFAULT '',
			username TEXT NOT NULL DEFAULT '',
			encrypted_password BLOB,
			last_sync_token TEXT NOT NULL DEFAULT '',
			last_success_at DATETIME,
			last_error TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_account_contact_sync_configs_user
		 ON account_contact_sync_configs(user_id, enabled, provider)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (30)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV30ToV31(tx *sql.Tx) error {
	migrations := []string{
		`ALTER TABLE account_contact_sync_configs ADD COLUMN last_started_at DATETIME`,
		`ALTER TABLE account_contact_sync_configs ADD COLUMN last_import_count INTEGER NOT NULL DEFAULT 0`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (31)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV31ToV32(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS account_contact_address_books (
			account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			url TEXT NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			is_default INTEGER NOT NULL DEFAULT 0,
			last_sync_token TEXT NOT NULL DEFAULT '',
			last_success_at DATETIME,
			last_error TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (account_id, url)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_account_contact_address_books_user
		 ON account_contact_address_books(user_id, account_id)`,
		`INSERT OR IGNORE INTO account_contact_address_books (account_id, user_id, url, name, is_default, last_sync_token, last_success_at, last_error)
		 SELECT account_id, user_id, addressbook_url, '', 1, last_sync_token, last_success_at, last_error
		 FROM account_contact_sync_configs
		 WHERE TRIM(addressbook_url) != ''`,
		`DROP INDEX IF EXISTS idx_contact_sources_contact_provider_account`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_contact_sources_contact_provider_account_remote
		 ON contact_sources(user_id, contact_id, provider, account_id, remote_id)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (32)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV32ToV33(tx *sql.Tx) error {
	migrations := []string{
		`ALTER TABLE account_contact_address_books ADD COLUMN id TEXT NOT NULL DEFAULT ''`,
		`UPDATE account_contact_address_books SET id = lower(hex(randomblob(16))) WHERE id = ''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_account_contact_address_books_id
		 ON account_contact_address_books(id)`,
		`ALTER TABLE contact_sources ADD COLUMN address_book_id TEXT NOT NULL DEFAULT ''`,
		`UPDATE contact_sources
		 SET address_book_id = COALESCE((
			SELECT ab.id
			FROM account_contact_address_books ab
			WHERE ab.account_id = contact_sources.account_id
			  AND contact_sources.remote_id LIKE ab.url || '%'
			ORDER BY length(ab.url) DESC
			LIMIT 1
		 ), '')
		 WHERE provider = 'carddav' AND remote_id != ''`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (33)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV33ToV34(tx *sql.Tx) error {
	migrations := []string{
		`ALTER TABLE accounts ADD COLUMN email_sync_enabled INTEGER NOT NULL DEFAULT 1`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (34)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV34ToV35(tx *sql.Tx) error {
	migrations := []string{
		`ALTER TABLE folders ADD COLUMN selectable INTEGER NOT NULL DEFAULT 1`,
		`UPDATE folders
		 SET selectable = 0
		 WHERE lower(COALESCE(remote_id, '')) IN ('[gmail]', '[google mail]')
		   AND account_id IN (
			SELECT id FROM accounts WHERE lower(COALESCE(imap_host, '')) IN ('imap.gmail.com', 'imap.googlemail.com')
		   )`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (35)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV35ToV36(tx *sql.Tx) error {
	migrations := []string{
		`DROP TRIGGER IF EXISTS trg_messages_after_insert`,
		`DROP TABLE IF EXISTS message_search_docs`,
		`DROP TABLE IF EXISTS message_fts`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS message_search USING fts5(
			account_id UNINDEXED,
			thread_key UNINDEXED,
			subject,
			sender,
			recipients,
			snippet,
			body,
			attachment_names,
			tokenize='unicode61 remove_diacritics 2'
		)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	if ok, err := tableExistsTx(tx, "messages"); err != nil {
		return err
	} else if ok {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO message_search(rowid, account_id, thread_key, subject, sender, recipients, snippet, body, attachment_names)
			SELECT m.id,
			       m.account_id,
			       COALESCE(NULLIF(m.thread_id, ''), printf('msg:%d', m.id)),
			       COALESCE(m.subject, ''),
			       trim(COALESCE(m.from_name, '') || ' ' || COALESCE(m.from_email, '')),
			       COALESCE((SELECT group_concat(trim(COALESCE(mr.name, '') || ' ' || COALESCE(mr.email, '')), ' ') FROM message_recipients mr WHERE mr.message_id = m.id), ''),
			       COALESCE(m.snippet, ''),
			       COALESCE(m.preview_text, m.snippet, ''),
			       COALESCE((SELECT group_concat(att.filename, ' ') FROM attachments att WHERE att.message_id = m.id), '')
			FROM messages m`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO schema_version (version) VALUES (36)`); err != nil {
		return err
	}
	return nil
}

func migrateV36ToV37(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS web_push_subscriptions (
			endpoint TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			p256dh TEXT NOT NULL,
			auth TEXT NOT NULL,
			user_agent TEXT NOT NULL DEFAULT '',
			last_error TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_web_push_subscriptions_user
		 ON web_push_subscriptions(user_id)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (37)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV37ToV38(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS scheduled_sends (
			id TEXT PRIMARY KEY,
			account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
			scheduled_for DATETIME NOT NULL,
			status TEXT NOT NULL DEFAULT 'pending',
			attempt_count INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			locked_at DATETIME,
			sent_message_id TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(message_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_scheduled_sends_due
		 ON scheduled_sends(status, scheduled_for)`,
		`CREATE INDEX IF NOT EXISTS idx_scheduled_sends_account
		 ON scheduled_sends(account_id, status, scheduled_for)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (38)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV38ToV39(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS contact_sync_operations (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			contact_id TEXT NOT NULL REFERENCES contacts(id) ON DELETE CASCADE,
			email TEXT NOT NULL DEFAULT '',
			payload_json TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			attempt_count INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			locked_at DATETIME,
			next_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_sync_operations_due
		 ON contact_sync_operations(status, next_attempt_at, locked_at)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_sync_operations_contact
		 ON contact_sync_operations(user_id, contact_id, created_at DESC)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (39)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV39ToV40(tx *sql.Tx) error {
	if _, err := tx.Exec(`DROP TABLE IF EXISTS contact_sync_operations`); err != nil {
		return err
	}
	for _, table := range []string{"contact_sources", "contact_save_targets", "contact_emails", "contacts"} {
		ok, err := tableExistsTx(tx, table)
		if err != nil {
			return err
		}
		if ok {
			if _, err := tx.Exec(`DELETE FROM ` + table); err != nil {
				return err
			}
		}
	}
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS contact_sync_operations (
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
		)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_sync_operations_due
		 ON contact_sync_operations(status, next_attempt_at, locked_at)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_sync_operations_contact
		 ON contact_sync_operations(user_id, contact_id, created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS contact_profiles (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			display_name TEXT NOT NULL DEFAULT '',
			sort_name TEXT NOT NULL DEFAULT '',
			primary_email TEXT NOT NULL DEFAULT '',
			avatar_url TEXT NOT NULL DEFAULT '',
			notes TEXT NOT NULL DEFAULT '',
			is_deleted INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_profiles_user_name
		 ON contact_profiles(user_id, is_deleted, sort_name COLLATE NOCASE, display_name COLLATE NOCASE)`,
		`CREATE TABLE IF NOT EXISTS contact_cards (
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
		)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_cards_profile
		 ON contact_cards(user_id, profile_id, is_deleted)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_cards_remote
		 ON contact_cards(user_id, provider, account_id, address_book_id, remote_id)`,
		`CREATE TABLE IF NOT EXISTS contact_fields (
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
		)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_fields_profile
		 ON contact_fields(user_id, profile_id, kind, ordinal)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_fields_lookup
		 ON contact_fields(user_id, kind, normalized_value)`,
		`CREATE TABLE IF NOT EXISTS contact_identities (
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			profile_id TEXT NOT NULL REFERENCES contact_profiles(id) ON DELETE CASCADE,
			kind TEXT NOT NULL,
			normalized_value TEXT NOT NULL,
			confidence REAL NOT NULL DEFAULT 1.0,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (user_id, kind, normalized_value)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_identities_profile
		 ON contact_identities(user_id, profile_id)`,
		`CREATE TABLE IF NOT EXISTS contact_observations (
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
		)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_observations_profile
		 ON contact_observations(user_id, profile_id)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_observations_suppressed
		 ON contact_observations(user_id, is_suppressed, updated_at DESC)`,
		`CREATE TABLE IF NOT EXISTS contact_groups (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			provider TEXT NOT NULL DEFAULT '',
			account_id TEXT NOT NULL DEFAULT '',
			remote_id TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL DEFAULT '',
			color TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_groups_user_name
		 ON contact_groups(user_id, name COLLATE NOCASE)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_contact_groups_remote
		 ON contact_groups(user_id, provider, account_id, remote_id)`,
		`CREATE TABLE IF NOT EXISTS contact_card_groups (
			card_id TEXT NOT NULL REFERENCES contact_cards(id) ON DELETE CASCADE,
			group_id TEXT NOT NULL REFERENCES contact_groups(id) ON DELETE CASCADE,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (card_id, group_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_card_groups_user
		 ON contact_card_groups(user_id, group_id)`,
		`CREATE TABLE IF NOT EXISTS contact_conflicts (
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
		)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_conflicts_profile
		 ON contact_conflicts(user_id, profile_id, status)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (40)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV40ToV41(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS contact_observations (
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
		)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_observations_profile
		 ON contact_observations(user_id, profile_id)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_observations_suppressed
		 ON contact_observations(user_id, is_suppressed, updated_at DESC)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (41)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV41ToV42(tx *sql.Tx) error {
	if ok, err := columnExistsTx(tx, "accounts", "email_sync_error"); err != nil {
		return err
	} else if !ok {
		if _, err := tx.Exec(`ALTER TABLE accounts ADD COLUMN email_sync_error TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}

	if ok, err := columnExistsTx(tx, "accounts", "email_sync_error_at"); err != nil {
		return err
	} else if !ok {
		if _, err := tx.Exec(`ALTER TABLE accounts ADD COLUMN email_sync_error_at DATETIME`); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(`INSERT OR REPLACE INTO schema_version (version) VALUES (42)`); err != nil {
		return err
	}
	return nil
}

func migrateV42ToV43(tx *sql.Tx) error {
	createTables := []string{
		`CREATE TABLE IF NOT EXISTS labels (
			id TEXT PRIMARY KEY,
			account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			color TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS message_labels (
			message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
			label_id TEXT NOT NULL REFERENCES labels(id) ON DELETE CASCADE,
			PRIMARY KEY (message_id, label_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_message_labels_message
		 ON message_labels(message_id)`,
		`CREATE INDEX IF NOT EXISTS idx_message_labels_label
		 ON message_labels(label_id)`,
	}
	for _, m := range createTables {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}

	for _, column := range []struct {
		name string
		sql  string
	}{
		{name: "provider_id", sql: `ALTER TABLE labels ADD COLUMN provider_id TEXT NOT NULL DEFAULT ''`},
		{name: "provider_type", sql: `ALTER TABLE labels ADD COLUMN provider_type TEXT NOT NULL DEFAULT ''`},
		{name: "is_system", sql: `ALTER TABLE labels ADD COLUMN is_system INTEGER NOT NULL DEFAULT 0`},
		{name: "updated_at", sql: `ALTER TABLE labels ADD COLUMN updated_at DATETIME NOT NULL DEFAULT ''`},
	} {
		if ok, err := columnExistsTx(tx, "labels", column.name); err != nil {
			return err
		} else if !ok {
			if _, err := tx.Exec(column.sql); err != nil {
				return err
			}
		}
	}

	migrations := []string{
		`CREATE INDEX IF NOT EXISTS idx_labels_account_name
		 ON labels(account_id, name COLLATE NOCASE)`,
		`CREATE INDEX IF NOT EXISTS idx_labels_account_provider
		 ON labels(account_id, provider_type, provider_id)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (43)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV43ToV44(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS label_sync_state (
			account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			provider_type TEXT NOT NULL,
			scope TEXT NOT NULL DEFAULT '',
			cursor TEXT NOT NULL DEFAULT '',
			last_full_sync_at DATETIME,
			last_success_at DATETIME,
			last_error TEXT NOT NULL DEFAULT '',
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (account_id, provider_type, scope)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_label_sync_state_account
		 ON label_sync_state(account_id, provider_type)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (44)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV44ToV45(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS label_mutation_queue (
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
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_label_mutation_queue_due
		 ON label_mutation_queue(account_id, provider_type, next_attempt_at)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_label_mutation_queue_unique
		 ON label_mutation_queue(message_id, provider_type, operation, label_name COLLATE NOCASE)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (45)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV45ToV46(tx *sql.Tx) error {
	if ok, err := columnExistsTx(tx, "label_mutation_queue", "folder_id"); err != nil {
		return err
	} else if !ok {
		if _, err := tx.Exec(`ALTER TABLE label_mutation_queue ADD COLUMN folder_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO schema_version (version) VALUES (46)`); err != nil {
		return err
	}
	return nil
}

func migrateV46ToV47(tx *sql.Tx) error {
	if ok, err := tableExistsTx(tx, "label_sync_state"); err != nil {
		return err
	} else if !ok {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS label_sync_state (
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
		)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_label_sync_state_account
		 ON label_sync_state(account_id, provider_type)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO schema_version (version) VALUES (47)`); err != nil {
			return err
		}
		return nil
	}
	columns := []struct {
		name string
		sql  string
	}{
		{name: "last_run_started_at", sql: `ALTER TABLE label_sync_state ADD COLUMN last_run_started_at DATETIME`},
		{name: "last_run_finished_at", sql: `ALTER TABLE label_sync_state ADD COLUMN last_run_finished_at DATETIME`},
		{name: "last_total_messages", sql: `ALTER TABLE label_sync_state ADD COLUMN last_total_messages INTEGER NOT NULL DEFAULT 0`},
		{name: "last_synced_messages", sql: `ALTER TABLE label_sync_state ADD COLUMN last_synced_messages INTEGER NOT NULL DEFAULT 0`},
		{name: "last_with_labels", sql: `ALTER TABLE label_sync_state ADD COLUMN last_with_labels INTEGER NOT NULL DEFAULT 0`},
		{name: "last_without_labels", sql: `ALTER TABLE label_sync_state ADD COLUMN last_without_labels INTEGER NOT NULL DEFAULT 0`},
		{name: "last_missing_provider_messages", sql: `ALTER TABLE label_sync_state ADD COLUMN last_missing_provider_messages INTEGER NOT NULL DEFAULT 0`},
		{name: "last_skipped_messages", sql: `ALTER TABLE label_sync_state ADD COLUMN last_skipped_messages INTEGER NOT NULL DEFAULT 0`},
		{name: "last_failed_messages", sql: `ALTER TABLE label_sync_state ADD COLUMN last_failed_messages INTEGER NOT NULL DEFAULT 0`},
		{name: "last_pending_mutations", sql: `ALTER TABLE label_sync_state ADD COLUMN last_pending_mutations INTEGER NOT NULL DEFAULT 0`},
	}
	for _, column := range columns {
		if ok, err := columnExistsTx(tx, "label_sync_state", column.name); err != nil {
			return err
		} else if !ok {
			if _, err := tx.Exec(column.sql); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO schema_version (version) VALUES (47)`); err != nil {
		return err
	}
	return nil
}

func migrateV47ToV48(tx *sql.Tx) error {
	hasFolders := false
	if ok, err := tableExistsTx(tx, "folders"); err != nil {
		return err
	} else if ok {
		hasFolders = true
		if exists, err := columnExistsTx(tx, "folders", "provider_remote_id"); err != nil {
			return err
		} else if !exists {
			if _, err := tx.Exec(`ALTER TABLE folders ADD COLUMN provider_remote_id TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
	}
	if hasFolders {
		if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_folders_account_provider_remote
		 ON folders(account_id, provider_remote_id)`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO schema_version (version) VALUES (48)`); err != nil {
		return err
	}
	return nil
}

func migrateV48ToV49(tx *sql.Tx) error {
	hasAttachments := false
	if ok, err := tableExistsTx(tx, "attachments"); err != nil {
		return err
	} else if ok {
		hasAttachments = true
		if exists, err := columnExistsTx(tx, "attachments", "provider_remote_id"); err != nil {
			return err
		} else if !exists {
			if _, err := tx.Exec(`ALTER TABLE attachments ADD COLUMN provider_remote_id TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
	}
	if hasAttachments {
		if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_attachments_message_provider_remote
		 ON attachments(message_id, provider_remote_id)`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO schema_version (version) VALUES (49)`); err != nil {
		return err
	}
	return nil
}

func migrateV49ToV50(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS gmail_poll_state (
			account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
			profile_history_id TEXT NOT NULL DEFAULT '',
			last_checked_at DATETIME,
			last_changed_at DATETIME,
			last_error TEXT NOT NULL DEFAULT '',
			consecutive_errors INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_gmail_poll_state_checked
		 ON gmail_poll_state(last_checked_at)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (50)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV50ToV51(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS gmail_poll_state (
			account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
			profile_history_id TEXT NOT NULL DEFAULT '',
			last_checked_at DATETIME,
			last_changed_at DATETIME,
			last_error TEXT NOT NULL DEFAULT '',
			consecutive_errors INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_gmail_poll_state_checked
		 ON gmail_poll_state(last_checked_at)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	tableIndexes := []struct {
		table string
		sql   string
	}{
		{"messages", `CREATE INDEX IF NOT EXISTS idx_messages_thread_parent ON messages(thread_parent_id)`},
		{"threads", `CREATE INDEX IF NOT EXISTS idx_threads_root_message ON threads(root_message_id)`},
		{"folder_thread_state", `CREATE INDEX IF NOT EXISTS idx_folder_thread_state_account ON folder_thread_state(account_id)`},
		{"folder_thread_state", `CREATE INDEX IF NOT EXISTS idx_folder_thread_state_head ON folder_thread_state(head_message_id)`},
		{"unresolved_references", `CREATE INDEX IF NOT EXISTS idx_unresolved_references_child ON unresolved_references(child_message_id)`},
		{"contact_cards", `CREATE INDEX IF NOT EXISTS idx_contact_cards_account ON contact_cards(account_id)`},
		{"contact_groups", `CREATE INDEX IF NOT EXISTS idx_contact_groups_account ON contact_groups(account_id)`},
		{"contact_conflicts", `CREATE INDEX IF NOT EXISTS idx_contact_conflicts_account ON contact_conflicts(account_id)`},
	}
	for _, idx := range tableIndexes {
		exists, err := tableExistsTx(tx, idx.table)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if _, err := tx.Exec(idx.sql); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO schema_version (version) VALUES (51)`); err != nil {
		return err
	}
	return nil
}

func migrateV51ToV52(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS label_aliases (
			account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			provider_type TEXT NOT NULL,
			provider_id TEXT NOT NULL,
			display_name TEXT NOT NULL,
			color TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (account_id, provider_type, provider_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_label_aliases_display
		 ON label_aliases(account_id, provider_type, display_name COLLATE NOCASE)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (52)`,
	}
	for _, m := range migrations {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	return nil
}

func migrateV52ToV53(tx *sql.Tx) error {
	if ok, err := tableExistsTx(tx, "contact_observations"); err != nil {
		return err
	} else if ok {
		if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_contact_observations_profile_active
		 ON contact_observations(user_id, profile_id, is_suppressed, last_seen_at, message_count)`); err != nil {
			return err
		}
	}
	if ok, err := tableExistsTx(tx, "contact_profiles"); err != nil {
		return err
	} else if ok {
		if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_contact_profiles_user_updated
		 ON contact_profiles(user_id, is_deleted, updated_at DESC, display_name COLLATE NOCASE)`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO schema_version (version) VALUES (53)`); err != nil {
		return err
	}
	return nil
}

func migrateV53ToV54(tx *sql.Tx) error {
	columns := []struct {
		name string
		sql  string
	}{
		{"provider_count_drift_first_seen_at", `ALTER TABLE folders ADD COLUMN provider_count_drift_first_seen_at DATETIME`},
		{"provider_count_drift_last_seen_at", `ALTER TABLE folders ADD COLUMN provider_count_drift_last_seen_at DATETIME`},
		{"provider_count_drift_local_count", `ALTER TABLE folders ADD COLUMN provider_count_drift_local_count INTEGER NOT NULL DEFAULT 0`},
		{"provider_count_drift_remote_count", `ALTER TABLE folders ADD COLUMN provider_count_drift_remote_count INTEGER NOT NULL DEFAULT 0`},
		{"provider_count_drift_cursor", `ALTER TABLE folders ADD COLUMN provider_count_drift_cursor TEXT NOT NULL DEFAULT ''`},
		{"provider_count_drift_confirmations", `ALTER TABLE folders ADD COLUMN provider_count_drift_confirmations INTEGER NOT NULL DEFAULT 0`},
	}
	if ok, err := tableExistsTx(tx, "folders"); err != nil {
		return err
	} else if ok {
		for _, column := range columns {
			exists, err := columnExistsTx(tx, "folders", column.name)
			if err != nil {
				return err
			}
			if exists {
				continue
			}
			if _, err := tx.Exec(column.sql); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO schema_version (version) VALUES (54)`); err != nil {
		return err
	}
	return nil
}

func migrateV54ToV55(tx *sql.Tx) error {
	if ok, err := tableExistsTx(tx, "message_folder_state"); err != nil {
		return err
	} else if ok {
		if _, err := tx.Exec(`UPDATE message_folder_state SET remote_uid = NULL WHERE remote_uid = 0`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO schema_version (version) VALUES (55)`); err != nil {
		return err
	}
	return nil
}

func migrateV55ToV56(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS mail_security_exceptions (
			id TEXT PRIMARY KEY,
			kind TEXT NOT NULL CHECK (kind IN ('http_discovery', 'plaintext_transport')),
			protocol TEXT NOT NULL DEFAULT '',
			host TEXT NOT NULL CHECK (host <> ''),
			port INTEGER NOT NULL DEFAULT 0,
			created_by TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			CHECK (
				(kind = 'http_discovery' AND protocol = '' AND port = 0)
				OR
				(kind = 'plaintext_transport' AND protocol IN ('imap', 'smtp') AND port BETWEEN 1 AND 65535)
			),
			UNIQUE(kind, protocol, host, port)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_mail_security_exceptions_lookup
		 ON mail_security_exceptions(kind, protocol, host, port)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (56)`,
	}
	for _, migration := range migrations {
		if _, err := tx.Exec(migration); err != nil {
			return err
		}
	}
	return nil
}

func migrateV56ToV57(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS oauth_account_flows (
			state_hash TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			session_token_hash TEXT NOT NULL,
			provider TEXT NOT NULL,
			form_data TEXT NOT NULL,
			expires_at DATETIME NOT NULL,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_oauth_account_flows_expires
		 ON oauth_account_flows(expires_at)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (57)`,
	}
	for _, migration := range migrations {
		if _, err := tx.Exec(migration); err != nil {
			return err
		}
	}
	return nil
}

func migrateV57ToV58(tx *sql.Tx) error {
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS outgoing_sends (
			id TEXT PRIMARY KEY,
			account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			message_id INTEGER REFERENCES messages(id) ON DELETE SET NULL,
			draft_id TEXT NOT NULL DEFAULT '',
			transport TEXT NOT NULL CHECK (transport IN ('smtp', 'gmail', 'outlook')),
			envelope_from TEXT NOT NULL,
			envelope_recipients TEXT NOT NULL DEFAULT '[]',
			mime_data BLOB,
			message_json TEXT NOT NULL DEFAULT '',
			send_after DATETIME NOT NULL,
			is_scheduled INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'pending',
			attempt_count INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			locked_at DATETIME,
			sent_message_id TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(message_id)
		)`); err != nil {
		return err
	}
	hasScheduledSends, err := tableExistsTx(tx, "scheduled_sends")
	if err != nil {
		return err
	}
	hasMessages, err := tableExistsTx(tx, "messages")
	if err != nil {
		return err
	}
	hasProvider, err := columnExistsTx(tx, "accounts", "provider")
	if err != nil {
		return err
	}
	hasEmailAddress, err := columnExistsTx(tx, "accounts", "email_address")
	if err != nil {
		return err
	}
	if hasScheduledSends && hasMessages && hasProvider && hasEmailAddress {
		if _, err := tx.Exec(`INSERT INTO outgoing_sends (
			id, account_id, message_id, draft_id, transport, envelope_from,
			envelope_recipients, mime_data, message_json, send_after, is_scheduled,
			status, attempt_count, last_error, locked_at, sent_message_id, created_at, updated_at
		)
		SELECT ss.id, ss.account_id, ss.message_id, COALESCE(m.internet_message_id, ''),
			CASE lower(COALESCE(a.provider, ''))
				WHEN 'gmail' THEN 'gmail'
				WHEN 'outlook' THEN 'outlook'
				ELSE 'smtp'
			END,
			COALESCE(a.email_address, ''), '[]', NULL, '', ss.scheduled_for, 1,
			ss.status, ss.attempt_count, ss.last_error, ss.locked_at, ss.sent_message_id,
			ss.created_at, ss.updated_at
		FROM scheduled_sends ss
		JOIN accounts a ON a.id = ss.account_id
		LEFT JOIN messages m ON m.id = ss.message_id`); err != nil {
			return err
		}
	}
	if hasScheduledSends {
		if _, err := tx.Exec(`DROP TABLE scheduled_sends`); err != nil {
			return err
		}
	}
	for _, migration := range []string{
		`CREATE INDEX IF NOT EXISTS idx_outgoing_sends_due ON outgoing_sends(status, send_after)`,
		`CREATE INDEX IF NOT EXISTS idx_outgoing_sends_account ON outgoing_sends(account_id, status, send_after)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (58)`,
	} {
		if _, err := tx.Exec(migration); err != nil {
			return err
		}
	}
	return nil
}

func migrateV58ToV59(tx *sql.Tx) error {
	columns := []struct {
		name string
		sql  string
	}{
		{"sent_copy_status", `ALTER TABLE outgoing_sends ADD COLUMN sent_copy_status TEXT NOT NULL DEFAULT 'not_required' CHECK (sent_copy_status IN ('not_required', 'pending', 'copying', 'complete', 'failed', 'ambiguous'))`},
		{"sent_copy_attempt_count", `ALTER TABLE outgoing_sends ADD COLUMN sent_copy_attempt_count INTEGER NOT NULL DEFAULT 0`},
		{"sent_copy_last_error", `ALTER TABLE outgoing_sends ADD COLUMN sent_copy_last_error TEXT NOT NULL DEFAULT ''`},
		{"sent_copy_locked_at", `ALTER TABLE outgoing_sends ADD COLUMN sent_copy_locked_at DATETIME`},
		{"sent_copy_next_attempt_at", `ALTER TABLE outgoing_sends ADD COLUMN sent_copy_next_attempt_at DATETIME`},
		{"sent_copy_uid", `ALTER TABLE outgoing_sends ADD COLUMN sent_copy_uid INTEGER NOT NULL DEFAULT 0`},
		{"sent_copy_uid_validity", `ALTER TABLE outgoing_sends ADD COLUMN sent_copy_uid_validity INTEGER NOT NULL DEFAULT 0`},
	}
	for _, column := range columns {
		exists, err := columnExistsTx(tx, "outgoing_sends", column.name)
		if err != nil {
			return err
		}
		if !exists {
			if _, err := tx.Exec(column.sql); err != nil {
				return err
			}
		}
	}
	for _, migration := range []string{
		`CREATE INDEX IF NOT EXISTS idx_outgoing_sends_sent_copy ON outgoing_sends(status, sent_copy_status, sent_copy_next_attempt_at)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (59)`,
	} {
		if _, err := tx.Exec(migration); err != nil {
			return err
		}
	}
	return nil
}

func migrateV59ToV60(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS imap_draft_states (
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
		)`,
		`CREATE TABLE IF NOT EXISTS imap_draft_operations (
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
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_imap_draft_operations_coalesced
		 ON imap_draft_operations(account_id, draft_key)
		 WHERE status IN ('pending', 'failed')`,
		`CREATE INDEX IF NOT EXISTS idx_imap_draft_operations_due
		 ON imap_draft_operations(status, next_attempt_at, created_at)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (60)`,
	}
	for _, migration := range migrations {
		if _, err := tx.Exec(migration); err != nil {
			return err
		}
	}
	return nil
}

func migrateV60ToV61(tx *sql.Tx) error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS message_mutations (
			id TEXT PRIMARY KEY,
			account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
			folder_id TEXT NOT NULL DEFAULT '',
			provider_type TEXT NOT NULL CHECK (provider_type IN ('gmail', 'outlook', 'imap')),
			kind TEXT NOT NULL CHECK (kind IN ('read', 'starred')),
			target_value INTEGER NOT NULL CHECK (target_value IN (0, 1)),
			status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processing', 'failed', 'applied')),
			attempt_count INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			locked_at DATETIME,
			next_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(message_id, kind, folder_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_message_mutations_due
		 ON message_mutations(status, next_attempt_at, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_message_mutations_account
		 ON message_mutations(account_id, status, next_attempt_at)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (61)`,
	}
	for _, migration := range migrations {
		if _, err := tx.Exec(migration); err != nil {
			return err
		}
	}
	return nil
}

func migrateV61ToV62(tx *sql.Tx) error {
	messagesExist, err := tableExistsTx(tx, "messages")
	if err != nil {
		return err
	}
	if !messagesExist {
		if _, err := tx.Exec(`ALTER TABLE message_mutations ADD COLUMN destination_folder_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT OR REPLACE INTO schema_version (version) VALUES (62)`)
		return err
	}
	migrations := []string{
		`CREATE TABLE message_mutations_v62 (
			id TEXT PRIMARY KEY,
			account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
			folder_id TEXT NOT NULL DEFAULT '',
			provider_type TEXT NOT NULL CHECK (provider_type IN ('gmail', 'outlook', 'imap')),
			kind TEXT NOT NULL CHECK (kind IN ('read', 'starred', 'move')),
			target_value INTEGER NOT NULL CHECK (target_value IN (0, 1)),
			destination_folder_id TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processing', 'failed', 'applied')),
			attempt_count INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			locked_at DATETIME,
			next_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(message_id, kind, folder_id)
		)`,
		`INSERT INTO message_mutations_v62 (
			id, account_id, message_id, folder_id, provider_type, kind, target_value,
			status, attempt_count, last_error, locked_at, next_attempt_at, created_at, updated_at
		) SELECT
			id, account_id, message_id, folder_id, provider_type, kind, target_value,
			status, attempt_count, last_error, locked_at, next_attempt_at, created_at, updated_at
		  FROM message_mutations`,
		`DROP TABLE message_mutations`,
		`ALTER TABLE message_mutations_v62 RENAME TO message_mutations`,
		`CREATE INDEX idx_message_mutations_due
		 ON message_mutations(status, next_attempt_at, created_at)`,
		`CREATE INDEX idx_message_mutations_account
		 ON message_mutations(account_id, status, next_attempt_at)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (62)`,
	}
	for _, migration := range migrations {
		if _, err := tx.Exec(migration); err != nil {
			return err
		}
	}
	return nil
}

func migrateV62ToV63(tx *sql.Tx) error {
	messagesExist, err := tableExistsTx(tx, "messages")
	if err != nil {
		return err
	}
	if !messagesExist {
		if _, err := tx.Exec(`ALTER TABLE message_mutations ADD COLUMN source_uid_validity INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT OR REPLACE INTO schema_version (version) VALUES (63)`)
		return err
	}
	migrations := []string{
		`CREATE TABLE message_mutations_v63 (
			id TEXT PRIMARY KEY,
			account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
			folder_id TEXT NOT NULL DEFAULT '',
			provider_type TEXT NOT NULL CHECK (provider_type IN ('gmail', 'outlook', 'imap')),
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
			UNIQUE(message_id, kind, folder_id)
		)`,
		`INSERT INTO message_mutations_v63 (
			id, account_id, message_id, folder_id, provider_type, kind, target_value,
			destination_folder_id, status, attempt_count, last_error, locked_at,
			next_attempt_at, created_at, updated_at
		) SELECT
			id, account_id, message_id, folder_id, provider_type, kind, target_value,
			destination_folder_id, status, attempt_count, last_error, locked_at,
			next_attempt_at, created_at, updated_at
		  FROM message_mutations`,
		`DROP TABLE message_mutations`,
		`ALTER TABLE message_mutations_v63 RENAME TO message_mutations`,
		`CREATE INDEX idx_message_mutations_due
		 ON message_mutations(status, next_attempt_at, created_at)`,
		`CREATE INDEX idx_message_mutations_account
		 ON message_mutations(account_id, status, next_attempt_at)`,
		`INSERT OR REPLACE INTO schema_version (version) VALUES (63)`,
	}
	for _, migration := range migrations {
		if _, err := tx.Exec(migration); err != nil {
			return err
		}
	}
	return nil
}

func migrateV63ToV64(tx *sql.Tx) error {
	columns := []struct {
		name string
		sql  string
	}{
		{"sync_progress_current", `ALTER TABLE folders ADD COLUMN sync_progress_current INTEGER NOT NULL DEFAULT 0`},
		{"sync_progress_started_at", `ALTER TABLE folders ADD COLUMN sync_progress_started_at DATETIME`},
	}
	if ok, err := tableExistsTx(tx, "folders"); err != nil {
		return err
	} else if ok {
		for _, column := range columns {
			exists, err := columnExistsTx(tx, "folders", column.name)
			if err != nil {
				return err
			}
			if exists {
				continue
			}
			if _, err := tx.Exec(column.sql); err != nil {
				return err
			}
		}
	}
	_, err := tx.Exec(`INSERT OR REPLACE INTO schema_version (version) VALUES (64)`)
	return err
}

func migrateV64ToV65(tx *sql.Tx) error {
	if ok, err := tableExistsTx(tx, "outgoing_sends"); err != nil {
		return err
	} else if ok {
		exists, err := columnExistsTx(tx, "outgoing_sends", "next_attempt_at")
		if err != nil {
			return err
		}
		if !exists {
			if _, err := tx.Exec(`ALTER TABLE outgoing_sends ADD COLUMN next_attempt_at DATETIME`); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE outgoing_sends SET next_attempt_at = COALESCE(next_attempt_at, send_after, CURRENT_TIMESTAMP)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`DROP INDEX IF EXISTS idx_outgoing_sends_due`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE INDEX idx_outgoing_sends_due ON outgoing_sends(status, next_attempt_at, send_after)`); err != nil {
			return err
		}
	}
	_, err := tx.Exec(`INSERT OR REPLACE INTO schema_version (version) VALUES (65)`)
	return err
}

type folderIdentityMigration struct {
	OldID            string
	NewID            string
	AccountID        string
	Provider         string
	ProviderKind     string
	ProviderIdentity string
	RemoteID         string
	ProviderRemoteID string
	ParentID         string
}

func migrateV65ToV66(tx *sql.Tx) error {
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS folder_id_aliases (
		old_id TEXT PRIMARY KEY,
		new_id TEXT NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`); err != nil {
		return err
	}

	// Some historical migration tests intentionally use skeletal folders
	// tables. They contain no real remote identity to migrate, so keep them
	// usable and let the test-specific migrations finish.
	for _, column := range []string{"account_id", "remote_id", "provider_remote_id", "parent_id"} {
		exists, err := columnExistsTx(tx, "folders", column)
		if err != nil {
			return err
		}
		if !exists {
			return markSchemaVersion(tx, 66)
		}
	}

	rows, err := tx.Query(`
		SELECT f.id, f.account_id, COALESCE(a.provider, ''),
		       COALESCE(f.remote_id, ''), COALESCE(f.provider_remote_id, ''),
		       COALESCE(f.parent_id, '')
		FROM folders f
		LEFT JOIN accounts a ON a.id = f.account_id
		ORDER BY f.id`)
	if err != nil {
		return err
	}
	defer rows.Close()

	entries := make([]folderIdentityMigration, 0)
	byNewID := make(map[string]string)
	byIdentity := make(map[string]string)
	byOldID := make(map[string]folderIdentityMigration)
	for rows.Next() {
		var entry folderIdentityMigration
		if err := rows.Scan(&entry.OldID, &entry.AccountID, &entry.Provider, &entry.RemoteID, &entry.ProviderRemoteID, &entry.ParentID); err != nil {
			return err
		}
		providerKind := "imap"
		identity := entry.RemoteID
		switch strings.ToLower(strings.TrimSpace(entry.Provider)) {
		case "gmail":
			providerKind = "gmail"
			identity = entry.ProviderRemoteID
		case "outlook":
			providerKind = "outlook"
			identity = entry.ProviderRemoteID
		default:
			if entry.ProviderRemoteID != "" && entry.Provider != "" && entry.Provider != "imap" {
				providerKind = strings.ToLower(strings.TrimSpace(entry.Provider))
				identity = entry.ProviderRemoteID
			}
		}
		if identity == "" {
			return fmt.Errorf("folder %q has no stable provider identity", entry.OldID)
		}
		entry.ProviderKind = providerKind
		entry.ProviderIdentity = identity
		identityKey := entry.AccountID + "\x00" + providerKind + "\x00" + identity
		if previous, exists := byIdentity[identityKey]; exists && previous != entry.OldID {
			return fmt.Errorf("folders %q and %q have the same provider identity %q for account %q", previous, entry.OldID, identity, entry.AccountID)
		}
		byIdentity[identityKey] = entry.OldID
		entry.NewID = FolderIDForIdentity(entry.AccountID, providerKind, identity)
		if entry.NewID == "" {
			return fmt.Errorf("folder %q produced an empty stable ID", entry.OldID)
		}
		if previous, exists := byNewID[entry.NewID]; exists && previous != entry.OldID {
			return fmt.Errorf("folders %q and %q map to the same stable ID %q", previous, entry.OldID, entry.NewID)
		}
		byNewID[entry.NewID] = entry.OldID
		byOldID[entry.OldID] = entry
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.ParentID == "" {
			continue
		}
		if _, ok := byOldID[entry.ParentID]; !ok {
			return fmt.Errorf("folder %q references missing parent %q", entry.OldID, entry.ParentID)
		}
	}

	for _, entry := range entries {
		if entry.NewID == entry.OldID {
			continue
		}
		var existing string
		err := tx.QueryRow(`SELECT id FROM folders WHERE id = ?`, entry.NewID).Scan(&existing)
		if err == nil {
			return fmt.Errorf("stable folder ID %q already exists while migrating %q", entry.NewID, entry.OldID)
		}
		if err != sql.ErrNoRows {
			return err
		}
	}

	for _, entry := range entries {
		if entry.NewID == entry.OldID {
			continue
		}
		if _, err := tx.Exec(`
			INSERT INTO folders (
				id, account_id, parent_id, remote_id, provider_remote_id, name, icon, role,
				selectable, sort_order, uid_validity, uid_next, sync_cursor,
				sync_progress_current, sync_progress_started_at, highest_seen_uid,
				highest_modseq, last_full_sync_at, last_incremental_sync_at, sync_error,
				total_count, unread_count, provider_count_drift_first_seen_at,
				provider_count_drift_last_seen_at, provider_count_drift_local_count,
				provider_count_drift_remote_count, provider_count_drift_cursor,
				provider_count_drift_confirmations, created_at, updated_at
			)
			SELECT ?, account_id, NULL, remote_id, provider_remote_id, name, icon, role,
				   selectable, sort_order, uid_validity, uid_next, sync_cursor,
				   sync_progress_current, sync_progress_started_at, highest_seen_uid,
				   highest_modseq, last_full_sync_at, last_incremental_sync_at, sync_error,
				   total_count, unread_count, provider_count_drift_first_seen_at,
				   provider_count_drift_last_seen_at, provider_count_drift_local_count,
				   provider_count_drift_remote_count, provider_count_drift_cursor,
				   provider_count_drift_confirmations, created_at, updated_at
			FROM folders WHERE id = ?`, entry.NewID, entry.OldID); err != nil {
			return fmt.Errorf("copy folder %q to %q: %w", entry.OldID, entry.NewID, err)
		}
	}

	if err := migrateFolderReferences(tx, entries); err != nil {
		return err
	}
	if err := rewriteFolderSettings(tx, byOldID); err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.NewID == entry.OldID {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO folder_id_aliases (old_id, new_id) VALUES (?, ?)`, entry.OldID, entry.NewID); err != nil {
			return fmt.Errorf("save folder alias %q: %w", entry.OldID, err)
		}
	}
	for _, entry := range entries {
		if entry.NewID == entry.OldID {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM folders WHERE id = ?`, entry.OldID); err != nil {
			return fmt.Errorf("remove old folder %q: %w", entry.OldID, err)
		}
	}
	// v65 already had a non-unique index with this name. Drop it explicitly;
	// CREATE INDEX IF NOT EXISTS would otherwise leave the old constraint in
	// place and silently skip the unique replacement.
	if _, err := tx.Exec(`DROP INDEX IF EXISTS idx_folders_account_provider_remote`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_folders_account_provider_remote
		ON folders(account_id, provider_remote_id)
		WHERE provider_remote_id != ''`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_folders_account_remote
		ON folders(account_id, remote_id)
		WHERE provider_remote_id = '' AND COALESCE(remote_id, '') != ''`); err != nil {
		return err
	}
	if err := foreignKeyCheckTx(tx); err != nil {
		return err
	}
	return markSchemaVersion(tx, 66)
}

func migrateV66ToV67(tx *sql.Tx) error {
	exists, err := tableExistsTx(tx, "folders")
	if err != nil {
		return err
	}
	if !exists {
		return markSchemaVersion(tx, 67)
	}
	for _, column := range []string{
		"last_seen_at",
		"missing_since",
		"discovery_state",
	} {
		exists, err := columnExistsTx(tx, "folders", column)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		definition := map[string]string{
			"last_seen_at":    "DATETIME",
			"missing_since":   "DATETIME",
			"discovery_state": "TEXT NOT NULL DEFAULT 'active'",
		}[column]
		if _, err := tx.Exec(`ALTER TABLE folders ADD COLUMN ` + column + ` ` + definition); err != nil {
			return fmt.Errorf("add folders.%s: %w", column, err)
		}
	}
	if _, err := tx.Exec(`UPDATE folders SET discovery_state = 'active' WHERE discovery_state IS NULL OR discovery_state = ''`); err != nil {
		return err
	}
	return markSchemaVersion(tx, 67)
}

func migrateV67ToV68(tx *sql.Tx) error {
	exists, err := tableExistsTx(tx, "mail_security_exceptions")
	if err != nil {
		return err
	}
	if !exists {
		return markSchemaVersion(tx, 68)
	}
	if _, err := tx.Exec(`ALTER TABLE mail_security_exceptions RENAME TO mail_security_exceptions_v67`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DROP INDEX IF EXISTS idx_mail_security_exceptions_lookup`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE TABLE mail_security_exceptions (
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
			(kind = 'plaintext_transport' AND protocol IN ('imap', 'smtp') AND port BETWEEN 1 AND 65535)
			OR
			(kind = 'private_target' AND protocol IN ('http', 'https', 'imap', 'smtp') AND port BETWEEN 1 AND 65535)
		),
		UNIQUE(kind, protocol, host, port)
	)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO mail_security_exceptions (id, kind, protocol, host, port, created_by, created_at)
		SELECT id, kind, protocol, host, port, created_by, created_at FROM mail_security_exceptions_v67`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DROP TABLE mail_security_exceptions_v67`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_mail_security_exceptions_lookup
		ON mail_security_exceptions(kind, protocol, host, port)`); err != nil {
		return err
	}
	return markSchemaVersion(tx, 68)
}

func migrateV68ToV69(tx *sql.Tx) error {
	searchExists, err := tableExistsTx(tx, "message_search")
	if err != nil {
		return err
	}
	messagesExist, err := tableExistsTx(tx, "messages")
	if err != nil {
		return err
	}
	if !searchExists || !messagesExist {
		return markSchemaVersion(tx, 69)
	}

	rows, err := tx.Query(`
		SELECT id, body_html_path
		FROM messages
		WHERE COALESCE(body_text_path, '') = ''
		  AND COALESCE(body_html_path, '') != ''`)
	if err != nil {
		return err
	}
	type htmlBody struct {
		messageID int64
		path      string
	}
	var bodies []htmlBody
	for rows.Next() {
		var body htmlBody
		if err := rows.Scan(&body.messageID, &body.path); err != nil {
			rows.Close()
			return err
		}
		bodies = append(bodies, body)
	}
	if err := rows.Close(); err != nil {
		return err
	}

	for _, body := range bodies {
		raw, err := store.ReadMessageFile(body.path)
		if err != nil {
			continue
		}
		if _, err := tx.Exec(`UPDATE message_search SET body = ? WHERE rowid = ?`, mailmessage.TextFromHTML(raw), body.messageID); err != nil {
			return err
		}
	}
	return markSchemaVersion(tx, 69)
}

func migrateV69ToV70(tx *sql.Tx) error {
	for _, table := range []string{"messages", "message_folder_state", "folder_thread_state"} {
		exists, err := tableExistsTx(tx, table)
		if err != nil {
			return err
		}
		if !exists {
			return markSchemaVersion(tx, 70)
		}
	}
	if _, err := tx.Exec(`CREATE TEMP TABLE temp_stale_folder_threads (
		folder_id TEXT NOT NULL,
		thread_key TEXT NOT NULL,
		PRIMARY KEY (folder_id, thread_key)
	)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO temp_stale_folder_threads (folder_id, thread_key)
		SELECT fts.folder_id, fts.thread_key
		FROM folder_thread_state fts
		LEFT JOIN message_folder_state head
		  ON head.message_id = fts.head_message_id AND head.folder_id = fts.folder_id
		WHERE head.message_id IS NULL OR head.is_deleted = 1`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM folder_thread_state
		WHERE EXISTS (
			SELECT 1 FROM temp_stale_folder_threads stale
			WHERE stale.folder_id = folder_thread_state.folder_id
			  AND stale.thread_key = folder_thread_state.thread_key
		)`); err != nil {
		return err
	}
	_, err := tx.Exec(`WITH base AS (
			SELECT m.id, m.account_id, m.date_received, m.has_attachments,
			       mfs.folder_id, mfs.is_read, mfs.is_starred,
			       COALESCE(NULLIF(m.thread_id, ''), printf('msg:%d', m.id)) AS thread_key,
			       COALESCE(m.date_received, '') || ':' || printf('%020d', m.id) AS row_key
			FROM message_folder_state mfs
			JOIN messages m ON mfs.message_id = m.id
			JOIN temp_stale_folder_threads stale
			  ON stale.folder_id = mfs.folder_id
			 AND stale.thread_key = COALESCE(NULLIF(m.thread_id, ''), printf('msg:%d', m.id))
			WHERE mfs.is_deleted = 0
		), grouped AS (
			SELECT folder_id, thread_key, MAX(row_key) AS row_key, COUNT(*) AS thread_count,
			       MIN(is_read) AS thread_is_read, MAX(is_starred) AS thread_is_starred,
			       MAX(has_attachments) AS thread_has_attachments
			FROM base
			GROUP BY folder_id, thread_key
		)
		INSERT INTO folder_thread_state (
			folder_id, thread_key, head_message_id, account_id, last_message_at,
			thread_count, thread_is_read, thread_is_starred, thread_has_attachments, updated_at
		)
		SELECT b.folder_id, b.thread_key, b.id, b.account_id, b.date_received,
		       g.thread_count, g.thread_is_read, g.thread_is_starred, g.thread_has_attachments, CURRENT_TIMESTAMP
		FROM grouped g
		JOIN base b ON b.folder_id = g.folder_id AND b.thread_key = g.thread_key AND b.row_key = g.row_key`)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DROP TABLE temp_stale_folder_threads`); err != nil {
		return err
	}
	return markSchemaVersion(tx, 70)
}

func migrateV70ToV71(tx *sql.Tx) error {
	hasUsers, err := tableExistsTx(tx, "users")
	if err != nil {
		return err
	}
	if !hasUsers {
		return markSchemaVersion(tx, 71)
	}
	statements := []string{
		`CREATE TABLE IF NOT EXISTS contact_sync_memberships (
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
		)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_sync_memberships_profile
		 ON contact_sync_memberships(user_id, profile_id, enabled)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_sync_memberships_account
		 ON contact_sync_memberships(account_id, enabled)`,
		`CREATE TABLE IF NOT EXISTS contact_field_preferences (
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			profile_id TEXT NOT NULL REFERENCES contact_profiles(id) ON DELETE CASCADE,
			field_kind TEXT NOT NULL,
			preferred_normalized_value TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (user_id, profile_id, field_kind)
		)`,
	}
	for _, statement := range statements {
		if _, err := tx.Exec(statement); err != nil {
			return err
		}
	}
	hasCards, err := tableExistsTx(tx, "contact_cards")
	if err != nil {
		return err
	}
	if hasCards {
		migrationSQL := `INSERT OR IGNORE INTO contact_sync_memberships
			(id, user_id, profile_id, account_id, address_book_id, enabled, status)
		 SELECT id, user_id, profile_id, account_id, address_book_id, 1, 'active'
		 FROM contact_cards
		 WHERE kind = 'target' AND is_deleted = 0 AND (account_id != '' OR address_book_id != '')`
		hasBooks, err := tableExistsTx(tx, "account_contact_address_books")
		if err != nil {
			return err
		}
		if hasBooks {
			migrationSQL = `INSERT OR IGNORE INTO contact_sync_memberships
				(id, user_id, profile_id, account_id, address_book_id, enabled, status)
			 SELECT cc.id, cc.user_id, cc.profile_id,
			        COALESCE(NULLIF(cc.account_id, ''), (SELECT ab.account_id FROM account_contact_address_books ab WHERE ab.user_id = cc.user_id AND ab.id = cc.address_book_id), ''),
			        cc.address_book_id, 1, 'active'
			 FROM contact_cards cc
			 WHERE cc.kind = 'target' AND cc.is_deleted = 0 AND (cc.account_id != '' OR cc.address_book_id != '')`
		}
		if _, err := tx.Exec(migrationSQL); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM contact_cards WHERE kind = 'target'`); err != nil {
			return err
		}
	}
	return markSchemaVersion(tx, 71)
}

func migrateV71ToV72(tx *sql.Tx) error {
	hasUsers, err := tableExistsTx(tx, "users")
	if err != nil {
		return err
	}
	if !hasUsers {
		return markSchemaVersion(tx, 72)
	}
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS contact_field_preferences (
		user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		profile_id TEXT NOT NULL REFERENCES contact_profiles(id) ON DELETE CASCADE,
		field_kind TEXT NOT NULL,
		preferred_normalized_value TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (user_id, profile_id, field_kind)
	)`); err != nil {
		return err
	}
	return markSchemaVersion(tx, 72)
}

func migrateV72ToV73(tx *sql.Tx) error {
	hasProfiles, err := tableExistsTx(tx, "contact_profiles")
	if err != nil {
		return err
	}
	if !hasProfiles {
		return markSchemaVersion(tx, 73)
	}
	hasOrigin, err := columnExistsTx(tx, "contact_profiles", "origin")
	if err != nil {
		return err
	}
	if !hasOrigin {
		if _, err := tx.Exec(`ALTER TABLE contact_profiles ADD COLUMN origin TEXT NOT NULL DEFAULT 'manual'`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`
		UPDATE contact_profiles
		SET origin = CASE
			WHEN EXISTS (
				SELECT 1 FROM contact_observations co
				WHERE co.user_id = contact_profiles.user_id AND co.profile_id = contact_profiles.id
			) OR EXISTS (
				SELECT 1 FROM contact_cards cc
				WHERE cc.user_id = contact_profiles.user_id AND cc.profile_id = contact_profiles.id AND cc.kind = 'observed'
			) THEN 'observed'
			ELSE COALESCE((
				SELECT cf.source FROM contact_fields cf
				WHERE cf.user_id = contact_profiles.user_id
				  AND cf.profile_id = contact_profiles.id
				  AND cf.source LIKE 'synced:%'
				ORDER BY cf.created_at, cf.id
				LIMIT 1
			), 'manual')
		END`); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE contact_cards SET kind = 'local', updated_at = CURRENT_TIMESTAMP WHERE kind = 'observed'`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_contact_profiles_user_origin ON contact_profiles(user_id, origin, is_deleted)`); err != nil {
		return err
	}
	return markSchemaVersion(tx, 73)
}

func migrateV73ToV74(tx *sql.Tx) error {
	hasProfiles, err := tableExistsTx(tx, "contact_profiles")
	if err != nil {
		return err
	}
	if !hasProfiles {
		return markSchemaVersion(tx, 74)
	}
	hasSyncEnabled, err := columnExistsTx(tx, "contact_profiles", "sync_enabled")
	if err != nil {
		return err
	}
	if !hasSyncEnabled {
		if _, err := tx.Exec(`ALTER TABLE contact_profiles ADD COLUMN sync_enabled INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	hasMemberships, err := tableExistsTx(tx, "contact_sync_memberships")
	if err != nil {
		return err
	}
	if hasMemberships {
		if _, err := tx.Exec(`
			UPDATE contact_profiles
			SET sync_enabled = CASE WHEN EXISTS (
				SELECT 1 FROM contact_sync_memberships csm
				WHERE csm.user_id = contact_profiles.user_id
				  AND csm.profile_id = contact_profiles.id
				  AND csm.enabled = 1
			) THEN 1 ELSE 0 END`); err != nil {
			return err
		}
	}
	return markSchemaVersion(tx, 74)
}

func migrateV74ToV75(tx *sql.Tx) error {
	hasUsers, err := tableExistsTx(tx, "users")
	if err != nil {
		return err
	}
	hasProfiles, err := tableExistsTx(tx, "contact_profiles")
	if err != nil {
		return err
	}
	hasFields, err := tableExistsTx(tx, "contact_fields")
	if err != nil {
		return err
	}
	if hasUsers && hasProfiles && hasFields {
		// Some development databases reached v74 without this table. Recreate it
		// only long enough to preserve any persisted bootstrap choices below.
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS contact_field_preferences (
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			profile_id TEXT NOT NULL REFERENCES contact_profiles(id) ON DELETE CASCADE,
			field_kind TEXT NOT NULL,
			preferred_normalized_value TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (user_id, profile_id, field_kind)
		)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM contact_fields WHERE source = 'canonical'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`
			WITH candidates AS (
				SELECT f.*,
					CASE WHEN p.preferred_normalized_value != ''
						AND p.preferred_normalized_value = f.normalized_value THEN 0 ELSE 1 END AS preference_rank,
					CASE WHEN f.source = 'manual' THEN 0 ELSE 1 END AS manual_rank,
					CASE WHEN f.is_primary = 1 THEN 0 ELSE 1 END AS primary_rank
				FROM contact_fields f
				JOIN contact_profiles cp ON cp.user_id = f.user_id AND cp.id = f.profile_id
				LEFT JOIN contact_field_preferences p
					ON p.user_id = f.user_id AND p.profile_id = f.profile_id AND p.field_kind = f.kind
				WHERE cp.sync_enabled = 1
				  AND f.source != 'canonical'
				  AND f.kind IN ('name', 'email', 'phone', 'organization', 'title', 'notes')
				  AND TRIM(f.value) != ''
			), deduped AS (
				SELECT candidates.*,
					ROW_NUMBER() OVER (
						PARTITION BY user_id, profile_id, kind, normalized_value
						ORDER BY preference_rank, manual_rank, primary_rank, ordinal, id
					) AS duplicate_rank
				FROM candidates
			), unique_fields AS (
				SELECT * FROM deduped WHERE duplicate_rank = 1
			), ranked AS (
				SELECT unique_fields.*,
					ROW_NUMBER() OVER (
						PARTITION BY user_id, profile_id, kind
						ORDER BY preference_rank, manual_rank, primary_rank, ordinal, id
					) AS value_rank
				FROM unique_fields
			)
			INSERT INTO contact_fields (
				id, user_id, profile_id, kind, label, value, normalized_value,
				is_primary, ordinal, source, confidence
			)
			SELECT lower(hex(randomblob(16))), user_id, profile_id, kind, label, value, normalized_value,
				CASE WHEN value_rank = 1 THEN 1 ELSE 0 END, value_rank, 'canonical', 1.0
			FROM ranked
			WHERE kind IN ('email', 'phone') OR value_rank = 1`); err != nil {
			return err
		}
		if _, err := tx.Exec(`
			UPDATE contact_profiles
			SET display_name = COALESCE(NULLIF((
					SELECT value FROM contact_fields f
					WHERE f.user_id = contact_profiles.user_id AND f.profile_id = contact_profiles.id
					  AND f.source = 'canonical' AND f.kind = 'name' AND f.is_primary = 1
					LIMIT 1
				), ''), display_name),
				sort_name = COALESCE(NULLIF((
					SELECT value FROM contact_fields f
					WHERE f.user_id = contact_profiles.user_id AND f.profile_id = contact_profiles.id
					  AND f.source = 'canonical' AND f.kind = 'name' AND f.is_primary = 1
					LIMIT 1
				), ''), sort_name),
				primary_email = COALESCE(NULLIF((
					SELECT value FROM contact_fields f
					WHERE f.user_id = contact_profiles.user_id AND f.profile_id = contact_profiles.id
					  AND f.source = 'canonical' AND f.kind = 'email' AND f.is_primary = 1
					LIMIT 1
				), ''), primary_email),
				notes = COALESCE((
					SELECT value FROM contact_fields f
					WHERE f.user_id = contact_profiles.user_id AND f.profile_id = contact_profiles.id
					  AND f.source = 'canonical' AND f.kind = 'notes' AND f.is_primary = 1
					LIMIT 1
				), notes)
			WHERE sync_enabled = 1`); err != nil {
			return err
		}
		if _, err := tx.Exec(`DROP TABLE IF EXISTS contact_field_preferences`); err != nil {
			return err
		}
	}
	return markSchemaVersion(tx, 75)
}

func migrateV75ToV76(tx *sql.Tx) error {
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS gmail_message_fetch_queue (
		account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		provider_message_id TEXT NOT NULL,
		history_id TEXT NOT NULL DEFAULT '',
		attempts INTEGER NOT NULL DEFAULT 1,
		next_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		last_error TEXT NOT NULL DEFAULT '',
		first_seen_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (account_id, provider_message_id)
	)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_gmail_message_fetch_queue_due
		ON gmail_message_fetch_queue(account_id, next_attempt_at)`); err != nil {
		return err
	}
	return markSchemaVersion(tx, 76)
}

func migrateV76ToV77(tx *sql.Tx) error {
	hasUsers, err := tableExistsTx(tx, "users")
	if err != nil {
		return err
	}
	if !hasUsers {
		return markSchemaVersion(tx, 77)
	}

	type existingUser struct {
		id              string
		emailNormalized string
	}

	var users []existingUser
	hasEmail, err := columnExistsTx(tx, "users", "email")
	if err != nil {
		return err
	}
	if hasEmail {
		rows, err := tx.Query(`SELECT id, email FROM users ORDER BY id`)
		if err != nil {
			return err
		}
		seenEmails := make(map[string]string)
		for rows.Next() {
			var id, email string
			if err := rows.Scan(&id, &email); err != nil {
				rows.Close()
				return err
			}
			normalized := strings.ToLower(strings.TrimSpace(email))
			if normalized == "" {
				rows.Close()
				return fmt.Errorf("user %q has an empty normalized email", id)
			}
			if existingID, exists := seenEmails[normalized]; exists {
				rows.Close()
				return fmt.Errorf("normalized email collision between users %q and %q", existingID, id)
			}
			seenEmails[normalized] = id
			users = append(users, existingUser{id: id, emailNormalized: normalized})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}

	columns := []struct {
		name       string
		definition string
	}{
		{name: "email_normalized", definition: `TEXT`},
		{name: "username", definition: `TEXT`},
		{name: "username_normalized", definition: `TEXT`},
		{name: "status", definition: `TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('pending', 'active', 'disabled'))`},
		{name: "auth_version", definition: `INTEGER NOT NULL DEFAULT 1 CHECK (auth_version > 0)`},
		{name: "mfa_required", definition: `INTEGER NOT NULL DEFAULT 0 CHECK (mfa_required IN (0, 1))`},
		{name: "last_login_at", definition: `DATETIME`},
		{name: "disabled_at", definition: `DATETIME`},
		{name: "disabled_by", definition: `TEXT REFERENCES users(id) ON DELETE SET NULL`},
	}
	for _, column := range columns {
		exists, err := columnExistsTx(tx, "users", column.name)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		if _, err := tx.Exec(`ALTER TABLE users ADD COLUMN ` + column.name + ` ` + column.definition); err != nil {
			return err
		}
	}
	for _, user := range users {
		if _, err := tx.Exec(`UPDATE users SET email_normalized = ? WHERE id = ?`, user.emailNormalized, user.id); err != nil {
			return err
		}
	}
	indexes := []string{
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_users_email_normalized ON users(email_normalized)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_users_username_normalized ON users(username_normalized) WHERE username_normalized IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_users_status ON users(status)`,
	}
	for _, statement := range indexes {
		if _, err := tx.Exec(statement); err != nil {
			return err
		}
	}
	if err := foreignKeyCheckTx(tx); err != nil {
		return err
	}
	return markSchemaVersion(tx, 77)
}

const sessionsV78Table = `CREATE TABLE %s (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	token TEXT NOT NULL UNIQUE,
	token_hash TEXT,
	auth_version INTEGER NOT NULL DEFAULT 1 CHECK (auth_version > 0),
	authentication_method TEXT NOT NULL DEFAULT 'legacy' CHECK (authentication_method IN ('legacy', 'password', 'passkey', 'totp', 'recovery_code', 'federated_google', 'federated_microsoft', 'federated_oidc')),
	assurance_level TEXT NOT NULL DEFAULT 'legacy' CHECK (assurance_level IN ('legacy', 'single_factor', 'multi_factor', 'phishing_resistant')),
	user_agent TEXT NOT NULL DEFAULT '',
	expires_at DATETIME NOT NULL,
	authenticated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	last_used_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	idle_expires_at DATETIME,
	absolute_expires_at DATETIME,
	step_up_at DATETIME,
	step_up_method TEXT NOT NULL DEFAULT '' CHECK (step_up_method IN ('', 'password', 'passkey', 'totp', 'recovery_code', 'federated_google', 'federated_microsoft', 'federated_oidc')),
	revoked_at DATETIME,
	revoked_by TEXT REFERENCES users(id) ON DELETE SET NULL,
	revocation_reason TEXT NOT NULL DEFAULT '' CHECK (revocation_reason IN ('', 'logout', 'user_disabled', 'credential_reset', 'admin_action', 'expired', 'rotation', 'role_changed')),
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	CHECK (revoked_at IS NOT NULL OR revocation_reason = '')
)`

func migrateV77ToV78(tx *sql.Tx) error {
	hasUsers, err := tableExistsTx(tx, "users")
	if err != nil {
		return err
	}
	if !hasUsers {
		return markSchemaVersion(tx, 78)
	}

	if err := migrateSessionsToV78(tx); err != nil {
		return err
	}

	statements := []string{
		`CREATE TABLE IF NOT EXISTS auth_identities (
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
		)`,
		`CREATE INDEX IF NOT EXISTS idx_auth_identities_user ON auth_identities(user_id)`,
		`CREATE TABLE IF NOT EXISTS password_credentials (
			user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
			password_hash TEXT NOT NULL CHECK (password_hash <> ''),
			must_change INTEGER NOT NULL DEFAULT 0 CHECK (must_change IN (0, 1)),
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			changed_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			reset_at DATETIME
		)`,
		`CREATE TABLE IF NOT EXISTS webauthn_credentials (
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
			CHECK (backup_state = 0 OR backup_eligible = 1)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_webauthn_credentials_user ON webauthn_credentials(user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_webauthn_credentials_active ON webauthn_credentials(user_id, created_at) WHERE revoked_at IS NULL`,
		`CREATE TABLE IF NOT EXISTS totp_credentials (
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
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_totp_credentials_active ON totp_credentials(user_id) WHERE revoked_at IS NULL`,
		`CREATE TABLE IF NOT EXISTS recovery_codes (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			batch_id TEXT NOT NULL CHECK (batch_id <> ''),
			code_hash TEXT NOT NULL CHECK (code_hash <> ''),
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			used_at DATETIME,
			revoked_at DATETIME,
			UNIQUE (user_id, code_hash),
			CHECK (used_at IS NULL OR revoked_at IS NULL)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_recovery_codes_active ON recovery_codes(user_id, batch_id) WHERE used_at IS NULL AND revoked_at IS NULL`,
		`CREATE TABLE IF NOT EXISTS auth_challenges (
			id TEXT PRIMARY KEY,
			user_id TEXT REFERENCES users(id) ON DELETE CASCADE,
			session_id TEXT REFERENCES sessions(id) ON DELETE CASCADE,
			challenge_hash TEXT NOT NULL UNIQUE CHECK (challenge_hash <> ''),
			purpose TEXT NOT NULL CHECK (purpose IN ('login', 'mfa', 'enrollment', 'recovery', 'step_up', 'federated_login')),
			attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
			max_attempts INTEGER NOT NULL DEFAULT 1 CHECK (max_attempts > 0),
			payload_ciphertext BLOB,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			expires_at DATETIME NOT NULL,
			consumed_at DATETIME,
			CHECK (attempts <= max_attempts)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_auth_challenges_active ON auth_challenges(purpose, expires_at) WHERE consumed_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_auth_challenges_user ON auth_challenges(user_id, purpose)`,
		`CREATE TABLE IF NOT EXISTS auth_throttle (
			bucket_hash TEXT PRIMARY KEY CHECK (bucket_hash <> ''),
			action TEXT NOT NULL CHECK (action <> ''),
			failure_count INTEGER NOT NULL DEFAULT 0 CHECK (failure_count >= 0),
			first_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			last_attempt_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			blocked_until DATETIME,
			expires_at DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_auth_throttle_cleanup ON auth_throttle(expires_at)`,
		`CREATE TABLE IF NOT EXISTS auth_events (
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
		)`,
		`CREATE INDEX IF NOT EXISTS idx_auth_events_subject ON auth_events(subject_user_id, occurred_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_auth_events_actor ON auth_events(actor_user_id, occurred_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_auth_events_type ON auth_events(event_type, occurred_at DESC)`,
		`CREATE TABLE IF NOT EXISTS user_enrollment_tokens (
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
		)`,
		`CREATE INDEX IF NOT EXISTS idx_user_enrollment_tokens_active ON user_enrollment_tokens(user_id, expires_at) WHERE used_at IS NULL AND revoked_at IS NULL`,
		`CREATE TABLE IF NOT EXISTS auth_system_state (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			initialized INTEGER NOT NULL DEFAULT 0 CHECK (initialized IN (0, 1)),
			owner_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
			initialized_at DATETIME,
			setup_token_hash TEXT,
			setup_expires_at DATETIME,
			setup_attempts INTEGER NOT NULL DEFAULT 0 CHECK (setup_attempts >= 0),
			setup_rotated_at DATETIME,
			cutover_version INTEGER NOT NULL DEFAULT 0 CHECK (cutover_version >= 0)
		)`,
	}
	for _, statement := range statements {
		if _, err := tx.Exec(statement); err != nil {
			return err
		}
	}
	if err := foreignKeyCheckTx(tx); err != nil {
		return err
	}
	return markSchemaVersion(tx, 78)
}

func migrateSessionsToV78(tx *sql.Tx) error {
	hasSessions, err := tableExistsTx(tx, "sessions")
	if err != nil {
		return err
	}
	if !hasSessions {
		if _, err := tx.Exec(fmt.Sprintf(sessionsV78Table, "sessions")); err != nil {
			return err
		}
		return createSessionV78Indexes(tx)
	}
	hasLegacyToken, err := columnExistsTx(tx, "sessions", "token")
	if err != nil {
		return err
	}
	if !hasLegacyToken {
		hasTokenHash, err := columnExistsTx(tx, "sessions", "token_hash")
		if err != nil {
			return err
		}
		if !hasTokenHash {
			return fmt.Errorf("sessions table has neither legacy token nor token hash storage")
		}
		return createSessionV79Indexes(tx)
	}

	type legacySession struct {
		id          string
		userID      string
		token       string
		userAgent   string
		expiresAt   any
		createdAt   any
		authVersion int64
		tokenHash   string
	}
	authVersionExpression := "1"
	if hasAuthVersion, err := columnExistsTx(tx, "users", "auth_version"); err != nil {
		return err
	} else if hasAuthVersion {
		authVersionExpression = "COALESCE(u.auth_version, 1)"
	}
	rows, err := tx.Query(`
		SELECT s.id, s.user_id, s.token, s.user_agent, s.expires_at, s.created_at, ` + authVersionExpression + `
		FROM sessions s
		LEFT JOIN users u ON u.id = s.user_id
		ORDER BY s.id`)
	if err != nil {
		return fmt.Errorf("read legacy sessions: %w", err)
	}
	var sessions []legacySession
	seenHashes := make(map[string]string)
	for rows.Next() {
		var session legacySession
		if err := rows.Scan(&session.id, &session.userID, &session.token, &session.userAgent, &session.expiresAt, &session.createdAt, &session.authVersion); err != nil {
			rows.Close()
			return fmt.Errorf("scan legacy session: %w", err)
		}
		if strings.TrimSpace(session.token) == "" {
			rows.Close()
			return fmt.Errorf("session %q has an empty bearer token", session.id)
		}
		hash := sha256.Sum256([]byte(session.token))
		session.tokenHash = hex.EncodeToString(hash[:])
		if existingID, exists := seenHashes[session.tokenHash]; exists {
			rows.Close()
			return fmt.Errorf("session token hash collision between sessions %q and %q", existingID, session.id)
		}
		seenHashes[session.tokenHash] = session.id
		sessions = append(sessions, session)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("read legacy sessions: %w", err)
	}
	if err := rows.Close(); err != nil {
		return err
	}

	const legacyTable = "sessions_auth_v77_old"
	if exists, err := tableExistsTx(tx, legacyTable); err != nil {
		return err
	} else if exists {
		return fmt.Errorf("temporary session migration table %q already exists", legacyTable)
	}
	if _, err := tx.Exec(`ALTER TABLE sessions RENAME TO sessions_auth_v77_old`); err != nil {
		return fmt.Errorf("rename legacy sessions table: %w", err)
	}
	if _, err := tx.Exec(fmt.Sprintf(sessionsV78Table, "sessions")); err != nil {
		return fmt.Errorf("create replacement sessions table: %w", err)
	}
	for _, session := range sessions {
		if _, err := tx.Exec(`
			INSERT INTO sessions (
				id, user_id, token, token_hash, auth_version, authentication_method, assurance_level,
				user_agent, expires_at, authenticated_at, last_used_at, absolute_expires_at, created_at
			) VALUES (?, ?, ?, ?, ?, 'legacy', 'legacy', ?, ?, ?, ?, ?, ?)`,
			session.id, session.userID, session.token, session.tokenHash, session.authVersion,
			session.userAgent, session.expiresAt, session.createdAt, session.createdAt, session.expiresAt, session.createdAt,
		); err != nil {
			return fmt.Errorf("migrate session %q: %w", session.id, err)
		}
	}
	if _, err := tx.Exec(`DROP TABLE sessions_auth_v77_old`); err != nil {
		return fmt.Errorf("replace legacy sessions table: %w", err)
	}
	return createSessionV78Indexes(tx)
}

func createSessionV78Indexes(tx *sql.Tx) error {
	for _, statement := range []string{
		`CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_token ON sessions(token)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_sessions_token_hash ON sessions(token_hash) WHERE token_hash IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_expires ON sessions(expires_at)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_active_user ON sessions(user_id, revoked_at, absolute_expires_at)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_cleanup ON sessions(revoked_at, idle_expires_at, absolute_expires_at, expires_at)`,
	} {
		if _, err := tx.Exec(statement); err != nil {
			return err
		}
	}
	return nil
}

func migrateFolderReferences(tx *sql.Tx, entries []folderIdentityMigration) error {
	for _, entry := range entries {
		if entry.NewID == entry.OldID {
			continue
		}
		for table, columns := range map[string][]string{
			"message_folder_state": {"folder_id"},
			"folder_thread_state":  {"folder_id"},
			"sync_state":           {"folder_id"},
			"label_mutation_queue": {"folder_id"},
			"message_mutations":    {"folder_id", "destination_folder_id"},
			"imap_draft_states":    {"folder_id"},
		} {
			exists, err := tableExistsTx(tx, table)
			if err != nil {
				return err
			}
			if !exists {
				continue
			}
			for _, column := range columns {
				query := fmt.Sprintf(`UPDATE %s SET %s = ? WHERE %s = ?`, table, column, column)
				if _, err := tx.Exec(query, entry.NewID, entry.OldID); err != nil {
					return fmt.Errorf("migrate %s.%s %q: %w", table, column, entry.OldID, err)
				}
			}
		}
		if entry.ParentID != "" {
			parent := entry.ParentID
			for _, parentEntry := range entries {
				if parentEntry.OldID == parent {
					parent = parentEntry.NewID
					break
				}
			}
			if _, err := tx.Exec(`UPDATE folders SET parent_id = ? WHERE id = ?`, parent, entry.NewID); err != nil {
				return fmt.Errorf("migrate parent for folder %q: %w", entry.OldID, err)
			}
		}
	}
	// Folders that already had their final ID still need parent references
	// rewritten when their parent was re-keyed.
	for _, entry := range entries {
		if entry.ParentID == "" {
			continue
		}
		parent := entry.ParentID
		for _, parentEntry := range entries {
			if parentEntry.OldID == parent {
				parent = parentEntry.NewID
				break
			}
		}
		if _, err := tx.Exec(`UPDATE folders SET parent_id = ? WHERE id = ?`, parent, entry.NewID); err != nil {
			return fmt.Errorf("migrate parent for folder %q: %w", entry.OldID, err)
		}
	}
	return nil
}

func markSchemaVersion(tx *sql.Tx, version int) error {
	_, err := tx.Exec(`INSERT OR REPLACE INTO schema_version (version) VALUES (?)`, version)
	return err
}

func rewriteFolderSettings(tx *sql.Tx, entries map[string]folderIdentityMigration) error {
	if len(entries) == 0 {
		return nil
	}
	exists, err := tableExistsTx(tx, "app_settings")
	if err != nil || !exists {
		return err
	}
	for _, key := range []string{"idle_folders", "sidebar_folder_collapsed"} {
		rows, err := tx.Query(`SELECT user_id, value FROM app_settings WHERE key = ?`, key)
		if err != nil {
			return err
		}
		var updates [][2]string
		for rows.Next() {
			var userID, raw string
			if err := rows.Scan(&userID, &raw); err != nil {
				rows.Close()
				return err
			}
			updated, changed, err := rewriteFolderSettingJSON(key, raw, entries)
			if err != nil {
				rows.Close()
				return err
			}
			if changed {
				updates = append(updates, [2]string{userID, updated})
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, update := range updates {
			if _, err := tx.Exec(`UPDATE app_settings SET value = ?, updated_at = CURRENT_TIMESTAMP WHERE user_id = ? AND key = ?`, update[1], update[0], key); err != nil {
				return err
			}
		}
	}
	return nil
}

func rewriteFolderSettingJSON(key, raw string, entries map[string]folderIdentityMigration) (string, bool, error) {
	if key == "idle_folders" {
		var perAccount map[string][]string
		if err := json.Unmarshal([]byte(raw), &perAccount); err != nil {
			return raw, false, nil
		}
		changed := false
		for accountID, values := range perAccount {
			for i, value := range values {
				if entry, ok := entries[value]; ok && entry.AccountID == accountID {
					values[i] = entry.NewID
					changed = true
				}
			}
			perAccount[accountID] = values
		}
		if !changed {
			return raw, false, nil
		}
		data, err := json.Marshal(perAccount)
		return string(data), true, err
	}

	var state map[string]bool
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return raw, false, nil
	}
	changed := false
	for oldKey, enabled := range state {
		parts := strings.SplitN(oldKey, ":", 2)
		if len(parts) != 2 {
			continue
		}
		if entry, ok := entries[parts[1]]; ok && entry.AccountID == parts[0] {
			delete(state, oldKey)
			state[parts[0]+":"+entry.NewID] = enabled
			changed = true
		}
	}
	if !changed {
		return raw, false, nil
	}
	data, err := json.Marshal(state)
	return string(data), true, err
}

func foreignKeyCheckTx(tx *sql.Tx) error {
	rows, err := tx.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		var table, rowID, parent, foreignKey string
		if err := rows.Scan(&table, &rowID, &parent, &foreignKey); err != nil {
			return err
		}
		return fmt.Errorf("foreign key check failed: table=%s row=%s parent=%s fk=%s", table, rowID, parent, foreignKey)
	}
	return rows.Err()
}

func tableExistsTx(tx *sql.Tx, table string) (bool, error) {
	var name string
	err := tx.QueryRow(`SELECT name FROM sqlite_master WHERE type IN ('table', 'view') AND name = ?`, table).Scan(&name)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

func columnExistsTx(tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()

	for rows.Next() {
		var cid int
		var name, typ string
		var notNull int
		var defaultValue any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (db *DB) Read() *sql.DB {
	return db.read
}

func (db *DB) Write() *sql.DB {
	return db.write
}

func (db *DB) Close() error {
	unwatchContactChanges(db.path, db.contactWatch)
	err1 := db.write.Close()
	err2 := db.read.Close()
	if err1 != nil {
		return err1
	}
	return err2
}

func (db *DB) Path() string {
	return db.path
}

// Attached returns what a package above storage keeps with this database
// under key, such as a cache, making it with create the first time.
func (db *DB) Attached(key any, create func() any) any {
	if value, ok := db.attached.Load(key); ok {
		return value
	}
	value, _ := db.attached.LoadOrStore(key, create())
	return value
}
