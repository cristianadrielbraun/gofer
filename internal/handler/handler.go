package handler

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/a-h/templ"
	"github.com/cristianadrielbraun/gofer/internal/assetver"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	avatarresolver "github.com/cristianadrielbraun/gofer/internal/avatar"
	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/googlefonts"
	"github.com/cristianadrielbraun/gofer/internal/httpguard"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	mail "github.com/cristianadrielbraun/gofer/internal/mail"
	mailautodiscover "github.com/cristianadrielbraun/gofer/internal/mail/autodiscover"
	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/keywords"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	smtpclient "github.com/cristianadrielbraun/gofer/internal/mail/smtp"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/providerquota"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
	"github.com/cristianadrielbraun/gofer/internal/textweight"
	"github.com/cristianadrielbraun/gofer/internal/themebuilder"
	"github.com/cristianadrielbraun/gofer/internal/themecolors"
	"github.com/cristianadrielbraun/gofer/internal/translation"
	"github.com/cristianadrielbraun/gofer/internal/views"
	"golang.org/x/oauth2"
	"html"
	"html/template"
	"io"
	"log"
	"math/rand"
	"mime"
	"net/http"
	netmail "net/mail"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Handler struct {
	db                  *storage.DB
	userStorage         *storage.AccountRouting
	settingsRouting     *storage.AccountRouting // users' own settings stores, for the base handler (see withSettingsDB)
	ownedMailbox        *Handler
	mcpDispatch         http.Handler // the routes MCP tools run through (mcp_invoke.go)
	userIMAP            *mail.UserIMAP
	userCredentials     *mailauth.UserCredentials
	userMutationState   *userMessageMutationState
	userIdleStatuses    map[string]map[string]mail.IDLEFolderRuntimeStatus
	userAccounts        *config.UserAccountStore
	signatureGuard      func(*sql.Tx) error
	userAccountHooks    UserAccountHooks
	userStorageContext  context.Context
	userDeletions       map[string]*userAccountDeletionJob
	userBackfillQueue   chan userContactBackfillJob
	userBackfills       map[string]struct{}
	userBackfillDone    chan struct{}
	userBackfillContext context.Context
	userBackfillCancel  context.CancelFunc
	userThreadingMu     sync.Mutex
	regroupMu           sync.Mutex
	regroups            map[string]regroupProgress
	userThreadingWorker *userThreadingWorker
	accountStore        *config.AccountStore
	syncer              *mail.SyncOrchestrator
	blobStore           *store.BlobStore
	auth                *auth.Manager
	mailboxAuth         *mailauth.Service
	// network is how Gofer is reached, for the console's Network page.
	network *httpguard.Config
	// configuration is the environment as Gofer read it at start, for
	// System → Configuration.
	configuration []models.ConfigSetting
	// storageLocation is where Gofer keeps its data, for the System health
	// page.
	storageLocation            StorageLocation
	avatar                     *avatarresolver.Resolver
	avatarProviders            map[string]bool
	bodyClientMu               sync.Mutex
	bodyClients                map[string]*imap.Client
	bodyFetchMu                sync.Mutex
	bodyFetches                map[int64]chan struct{}
	bodySaves                  sync.Map // message ID -> chan struct{}, closed once a body shown before it was stored is
	accountDeleteMu            sync.Mutex
	userDeleteMu               sync.Mutex
	userRemovalMu              sync.Mutex
	userRemoval                *userRemovalWorker
	avatarWarmupQueue          chan avatarWarmupJob
	avatarWarmupOwner          *Handler
	avatarRouting              *storage.AccountRouting
	avatarWorkersOnce          sync.Once
	avatarSchedulerOnce        sync.Once
	avatarWorkers              sync.WaitGroup
	avatarWorkerContext        context.Context
	avatarWorkerCancel         context.CancelFunc
	avatarClosed               bool
	avatarWarmupMu             sync.Mutex
	avatarWarmupQueued         map[string]struct{}
	avatarWarmupForced         map[string]time.Time
	avatarBackfillMu           sync.RWMutex
	avatarBackfillState        models.AvatarBackfillState
	avatarBackfillCancel       context.CancelFunc
	avatarBackfillRunID        int64
	avatarBackfillJobID        string
	contactBackfillMu          sync.RWMutex
	contactBackfillState       models.ContactBackfillState
	contactBackfillJobID       string
	jobs                       *adminJobs // the Jobs page's list, shared with the handlers for people's own data
	contactSyncMu              sync.Mutex
	contactSyncRunning         map[string]struct{}
	contactPushSyncs           map[string]bool // accounts pulling after a push; true: pull again (contact_push.go)
	contactSyncQueue           chan struct{}
	userContactWorkers         *userContactWorkers
	calendarWorkerOnce         sync.Once
	calendarReminders          calendarReminderState
	calendarSyncMu             sync.Mutex
	calendarSyncRunning        map[string]*calendarSyncRun
	calendarUserSyncRunning    map[string]*calendarSyncRun
	userCalendarWorkers        *userCalendarWorkers
	calendarChanges            calendarChangeMarks
	calendarFetchEvents        func(context.Context, storage.CalendarSource, calendar.EventQuery) (calendar.EventPage, error)
	calendarCheckChanges       func(context.Context, storage.CalendarSource, calendarChangeMark) (bool, error)
	calendarIncomingLookupTXT  func(context.Context, string) ([]string, error)
	calendarCreateEvent        func(context.Context, storage.CalendarSource, calendar.EventDraft) (calendar.RemoteEvent, error)
	calendarMeetSupported      func(context.Context, storage.CalendarSource) (bool, error)
	calendarTeamsSupported     func(context.Context, storage.CalendarSource) (bool, error)
	calendarUpdateEvent        func(context.Context, storage.CalendarSource, storage.CalendarEvent, calendar.EventDraft) (calendar.RemoteEvent, error)
	calendarReadSeries         func(context.Context, storage.CalendarSource, string) (calendar.RemoteEvent, error)
	calendarDeleteEvent        func(context.Context, storage.CalendarSource, storage.CalendarEvent) error
	calendarReadResponse       func(context.Context, storage.CalendarSource, storage.CalendarEvent, string) (calendarResponseTarget, error)
	calendarSendResponse       func(context.Context, storage.CalendarSource, storage.CalendarEvent, calendarResponseTarget, string) (calendarResponseResult, error)
	googleTranslator           *translation.GoogleWebConnector
	vapidPublicKey             string
	testPush                   func(ctx context.Context, userID, endpoint string) error
	outgoingWake               chan struct{}
	outgoingNow                func() time.Time
	outgoingRandom             func() float64
	sentCopyIMAPFactory        sentCopyIMAPClientFactory
	messageMutationWake        chan struct{}
	mailRuleRuns               *mailRuleRuns
	mailRuleAges               *mailRuleAgeChecks
	messageMutationIMAPFactory messageMutationIMAPClientFactory
	remoteResourceDownloader   func(context.Context, string) ([]byte, error)
	// messageFileKey signs the image addresses in message pages; see
	// message_file_links.go.
	messageFileKey            []byte
	providerAvatarHTTPClient  *http.Client
	retentionMu               sync.RWMutex
	retentionState            models.MailRetentionDiagnostics
	userRetention             *userRetentionWorker
	mailExports               *mailJobManager[*mailExportJob]
	mailImports               *mailJobManager[*mailImportJob]
	mailTransfers             *mailJobManager[*mailTransferJob]
	authEventRetentionWake    chan struct{}
	authEventRetentionWorkers sync.WaitGroup
	// mailRefusals is the last check of which mailboxes the allowed mail
	// lists refuse, and mailRefusalWorkers the worker that repeats it.
	mailRefusals       mailRefusalState
	mailRefusalWorkers sync.WaitGroup
	smtpProfileMu      sync.RWMutex
	smtpProfile        smtpDeliveryProfileState

	// health is the health collector's state, and healthWorkers the
	// collector.
	health        healthState
	healthWorkers sync.WaitGroup
	// healthMark, on the handler of people's own stores, marks a person to
	// refresh on the handler whose collector keeps the rows.
	healthMark func(owner string)

	// sharedKeeper keeps mail on this server in the open and personal modes;
	// see contentKeeper.
	sharedKeeper *mail.ContentKeeper

	// calendarListRead is when each account's calendar list was last read
	// in the background.
	calendarListRead sync.Map
}

const (
	composeAttachmentMaxBytes     int64 = 25 << 20
	composeMessageMaxBytes        int64 = 35 << 20
	contactImportMaxBytes         int64 = 5 << 20
	contactAvatarMaxBytes         int64 = 2 << 20
	composeStagedAttachmentMaxAge       = 24 * time.Hour
	outgoingSendTimeout                 = 5 * time.Minute
)

func outgoingSendContext(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, outgoingSendTimeout)
}

func New(db *storage.DB, accountStore *config.AccountStore, syncer *mail.SyncOrchestrator, blobStore *store.BlobStore, authManager *auth.Manager, vapidPublicKey string, mailboxCredentials ...*mailauth.Service) *Handler {
	var credentials *mailauth.Service
	if len(mailboxCredentials) > 0 {
		credentials = mailboxCredentials[0]
	}
	// Startup has already refused an invalid GOFER_AVATAR_PROVIDERS.
	avatarProviders, _ := AvatarProvidersFromEnv()
	h := &Handler{
		db:                     db,
		accountStore:           accountStore,
		syncer:                 syncer,
		blobStore:              blobStore,
		auth:                   authManager,
		mailboxAuth:            credentials,
		avatar:                 avatarresolver.NewResolver(),
		avatarProviders:        avatarProviders,
		bodyClients:            make(map[string]*imap.Client),
		bodyFetches:            make(map[int64]chan struct{}),
		avatarWarmupQueue:      make(chan avatarWarmupJob, avatarWarmupQueueSize),
		avatarWarmupQueued:     make(map[string]struct{}),
		avatarWarmupForced:     make(map[string]time.Time),
		contactSyncRunning:     make(map[string]struct{}),
		contactSyncQueue:       make(chan struct{}, 1),
		googleTranslator:       translation.NewGoogleWebConnector(nil),
		vapidPublicKey:         vapidPublicKey,
		outgoingWake:           make(chan struct{}, 1),
		outgoingNow:            time.Now,
		outgoingRandom:         rand.Float64,
		messageMutationWake:    make(chan struct{}, 1),
		mailRuleRuns:           newMailRuleRuns(),
		mailRuleAges:           newMailRuleAgeChecks(),
		jobs:                   newAdminJobs(adminJobsPublisher(syncer)),
		authEventRetentionWake: make(chan struct{}, 1),
		sentCopyIMAPFactory: func(ctx context.Context, cfg *models.AccountConfig, password string) (sentCopyIMAPClient, error) {
			return imap.DefaultPool.Get(ctx, cfg, password)
		},
		messageMutationIMAPFactory: func(ctx context.Context, cfg *models.AccountConfig, password string) (messageMutationIMAPClient, error) {
			return imap.NewClient(ctx, cfg, password)
		},
		messageFileKey: newMessageFileKey(),
		// Provider avatar addresses come from provider responses, so they
		// reach a private address only when the person's policies approve it.
		providerAvatarHTTPClient: &http.Client{Timeout: 15 * time.Second, Transport: netguard.NewHTTPTransport(privateTargetAllowed(db))},
	}
	// Avatars, calendar subscriptions and remote images in mail belong to no
	// account, so they go through the default proxy.
	h.avatar.SetProxySource(h.sharedDefaultProxy)
	h.avatar.SetPrivatePolicy(sharedPrivateTargetAllowed(db))
	h.remoteResourceDownloader = newRemoteResourceDownloader(privateTargetAllowed(db), h.readerDefaultProxy)
	h.providerAvatarHTTPClient.Transport = netguard.ProxySourceTransport(h.providerAvatarHTTPClient.Transport, h.sharedDefaultProxy)
	setDAVPrivateTargetPolicy(privateTargetAllowed(db))
	setDAVServerPolicy(davServerAllowed(db))
	setDAVPlaintextPolicy(func(ctx context.Context, host string, port int) bool {
		allowed, err := policy.PlaintextTransportAllowed(ctx, db, mailAllowlistOwner(ctx), "http", host, port)
		if err != nil {
			log.Printf("check HTTP plaintext exception for %s:%d: %v", host, port, err)
		}
		return err == nil && allowed
	})
	if syncer != nil {
		syncer.SetMutationWake(h.signalMessageMutationWorker)
	}
	db.SetContactChangeHook(func(userID string) {
		if h.syncer == nil {
			return
		}
		h.syncer.Events().Publish(mail.Event{Type: mail.EventContactsChanged, UserID: userID})
	})
	db.SetMailOperationsChangeHook(func(userID string) {
		if h.syncer == nil {
			return
		}
		h.syncer.Events().Publish(mail.Event{Type: mail.EventMailOperationsChanged, UserID: userID})
	})
	db.SetContactActivityHook(func(event storage.ContactActivityNotification) {
		if h.syncer == nil {
			return
		}
		h.syncer.Events().Publish(mail.Event{Type: mail.EventContactActivity, UserID: event.UserID, Payload: map[string]any{
			"user_id":     event.UserID,
			"contact_id":  event.ContactID,
			"event_type":  event.EventType,
			"email":       event.Email,
			"status":      event.Status,
			"error":       event.Error,
			"message":     event.Message,
			"event_count": event.Count,
			"created_at":  event.CreatedAt,
		}})
		h.syncer.Events().Publish(mail.Event{
			Type:      mail.EventContactActivity,
			AdminOnly: true,
			Payload:   map[string]any{"event_type": event.EventType},
		})
	})
	h.useSavedRegionalForBackground()
	i18n.SetServerTextTranslator(serverText)
	return h
}

func (h *Handler) mailCredentials() *mailauth.Service {
	if h == nil {
		return nil
	}
	if h.mailboxAuth != nil {
		return h.mailboxAuth
	}
	return nil
}

// SetTestPushSender sets how a test notification is pushed to a user's browser. Call
// it before registering routes.
func (h *Handler) SetTestPushSender(send func(ctx context.Context, userID, endpoint string) error) {
	h.testPush = send
}

// SetNetworkConfig gives the console the address and network settings
// Gofer started with, for its Network page.
func (h *Handler) SetNetworkConfig(config *httpguard.Config) {
	h.network = config
}

// SetConfiguration gives the console every environment setting with the
// value Gofer started with, for System → Configuration.
func (h *Handler) SetConfiguration(settings []models.ConfigSetting) {
	h.configuration = settings
}

// StorageLocation is where Gofer keeps its data: the system database,
// the folder of people's own databases ("" when everyone shares the system
// database), and the folder of message files.
type StorageLocation struct {
	SystemDatabase  string
	PeopleDatabases string
	MessageFiles    string
}

// SetStorageLocation tells the console where Gofer keeps its data, for its
// System health page.
func (h *Handler) SetStorageLocation(location StorageLocation) {
	h.storageLocation = location
}

func (h *Handler) StartAccountDeletionCleanup(ctx context.Context) {
	if h.ownedMailbox != nil {
		if err := h.StartUserDeletionCleanup(ctx); err != nil {
			log.Printf("start owned deletion recovery: %v", err)
		}
		return
	}
	go func() {
		h.CleanupPendingAccountDeletions(ctx)
		h.CleanupPendingUserDeletions(ctx)
	}()
}

func (h *Handler) CleanupPendingAccountDeletions(ctx context.Context) {
	ids, err := h.accountStore.ListDeletingAccountIDs(ctx)
	if err != nil {
		log.Printf("delete account cleanup: list pending accounts failed: %v", err)
		return
	}
	if len(ids) == 0 {
		log.Printf("delete account cleanup: no pending accounts")
		return
	}
	log.Printf("delete account cleanup: found %d pending account(s)", len(ids))
	for _, accountID := range ids {
		if ctx.Err() != nil {
			return
		}
		log.Printf("delete account cleanup %s started", accountID)
		if h.syncer != nil {
			h.syncer.StopAccount(accountID)
		}
		cleanupCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
		requireBlobRemoval, policyErr := h.db.IsAccountOwnedByPendingUserDeletion(cleanupCtx, accountID)
		if policyErr != nil {
			cancel()
			log.Printf("delete account cleanup %s: load deletion policy failed: %v", accountID, policyErr)
			continue
		}
		err := h.cleanupDeletingAccountWithPolicy(cleanupCtx, accountID, requireBlobRemoval)
		cancel()
		if err != nil {
			log.Printf("delete account cleanup %s failed: %v", accountID, err)
			continue
		}
		log.Printf("delete account cleanup %s complete", accountID)
	}
}

func (h *Handler) CleanupPendingUserDeletions(ctx context.Context) {
	if h.ownedMailbox != nil {
		h.ownedMailbox.wakeUserDeletionRecovery()
		return
	}
	if h.auth == nil || !h.auth.IsEnabled() {
		return
	}
	ids, err := h.auth.ListPendingUserDeletionIDs(ctx)
	if err != nil {
		log.Printf("delete user cleanup: list pending users failed: %v", err)
		return
	}
	if len(ids) == 0 {
		log.Printf("delete user cleanup: no pending users")
		return
	}
	log.Printf("delete user cleanup: found %d pending user(s)", len(ids))
	for _, userID := range ids {
		if ctx.Err() != nil {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
		err := h.cleanupDeletingUser(cleanupCtx, userID, "")
		cancel()
		if err != nil {
			log.Printf("delete user cleanup %s failed: %v", userID, err)
			continue
		}
		log.Printf("delete user cleanup %s complete", userID)
	}
}

func (h *Handler) userID(ctx context.Context) string {
	u := auth.GetCurrentUser(ctx)
	if u == nil || strings.TrimSpace(u.ID) == "" {
		// Authentication middleware supplies an explicit identity in both local
		// and managed mode. Continuing without one could turn an ownership query
		// into an unscoped operation. Abort before calling any storage/service code.
		log.Print("private handler reached without a user identity")
		panic(http.ErrAbortHandler)
	}
	return u.ID
}

func (h *Handler) ownedAccount(ctx context.Context, accountID string) (*models.Account, error) {
	if h.userMutationState != nil {
		if err := h.checkUserMessageMutation(ctx, &storage.MessageMutationInfo{AccountID: accountID, AccountProvider: "imap"}); err != nil {
			return nil, err
		}
	}
	return h.accountStore.GetAccountByIDForUser(ctx, h.userID(ctx), accountID)
}

func (h *Handler) requireOwnedAccount(w http.ResponseWriter, r *http.Request, accountID string) bool {
	account, err := h.ownedAccount(r.Context(), accountID)
	if err != nil {
		log.Printf("account ownership check account=%s user=%s: %v", accountID, h.userID(r.Context()), err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_account"), http.StatusInternalServerError)
		return false
	}
	if account == nil {
		http.NotFound(w, r)
		return false
	}
	return true
}

func (h *Handler) adminOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := auth.GetCurrentUser(r.Context())
		authEnabled := h.auth != nil && h.auth.IsEnabled()
		allowed := user != nil && user.IsAdmin
		if !allowed || (authEnabled && !user.IsManagement()) {
			http.Error(w, i18n.T(r.Context(), "server.error.admin_access_required"), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) managementAccountOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := auth.GetCurrentUser(r.Context())
		if h.auth != nil && !h.auth.IsEnabled() && user != nil && user.ID == "default" {
			http.Redirect(w, r, "/settings/security", http.StatusFound)
			return
		}
		if user == nil || !user.IsManagement() || !user.IsAdmin {
			http.Error(w, i18n.T(r.Context(), "server.error.management_account_required"), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) resolvePassword(ctx context.Context, cfg *models.AccountConfig, accountID string) (string, error) {
	if strings.TrimSpace(cfg.Provider) == providers.ProviderOutlook {
		return "", fmt.Errorf("outlook mail uses Microsoft Graph; IMAP/SMTP credential resolution is disabled")
	}
	if cfg.AuthMethod == "oauth2" && h.mailCredentials() != nil {
		token, err := h.mailCredentials().GetOAuthTokenForAccount(ctx, accountID)
		if err != nil {
			return "", err
		}
		return token, nil
	}
	return h.accountStore.DecryptPassword(ctx, accountID)
}

func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	h.RegisterAuthenticationRoutes(mux)
	h.registerAdministrationRoutes(mux)
	h.registerOwnerDiagnosticsRoutes(mux)

	mux.HandleFunc("GET /auth/google/mailbox/callback", h.handleGoogleAccountCallback)
	mux.HandleFunc("GET /auth/microsoft/mailbox/callback", h.handleMicrosoftAccountCallback)
	mux.HandleFunc("GET "+microsoftDeviceSignInPath, h.handleMicrosoftDeviceSignInPage)
	mux.HandleFunc("POST "+microsoftDeviceSignInPath, h.handleMicrosoftDeviceSignInPoll)
	mux.HandleFunc("POST /api/accounts/oauth2/authorize", h.handleAccountOAuthAuthorize)

	mux.HandleFunc("GET /", h.handleIndex)
	mux.HandleFunc("GET /email/{id}", h.handleEmailPartial)
	mux.HandleFunc("GET /email/{id}/attachments", h.handleEmailAttachments)
	mux.HandleFunc("GET /email/{id}/move", h.handleMoveDialog)
	mux.HandleFunc("GET /email/{id}/source", h.handleMessageSourceDialog)
	mux.HandleFunc("POST /mail/labels-dialog", h.handleLabelsDialog)
	mux.HandleFunc("GET /api/mail/{id}/calendar", h.handleMailCalendarFooter)
	mux.HandleFunc("POST /api/mail/{id}/calendar/invitation", h.handleMailCalendarInvitation)
	mux.HandleFunc("POST /api/mail/{id}/calendar/response", h.handleMailCalendarResponse)
	mux.HandleFunc("GET /email/{id}/body", h.handleEmailBody)
	mux.HandleFunc("GET /email/{id}/body/translated", h.handleTranslatedEmailBody)
	mux.HandleFunc("GET /folder/{id}", h.handleFolderPartial)
	mux.HandleFunc("GET /folder/{id}/full", h.handleFolderFull)
	mux.HandleFunc("GET /folder/{id}/{email}", h.handleFolderWithEmail)
	mux.HandleFunc("GET /mail/folder/{id}/items", h.handleMailItems)
	mux.HandleFunc("GET /mail/folder/{id}/ids", h.handleMailItemIDs)
	mux.HandleFunc("GET /mail/search", h.handleMailSearch)
	mux.HandleFunc("GET /mail/search/items", h.handleMailSearchItems)
	mux.HandleFunc("GET /mail/search/ids", h.handleMailSearchIDs)
	mux.HandleFunc("GET /mail/search/thread/{id}/subitems", h.handleMailSearchThreadSubItems)
	mux.HandleFunc("GET /mail/thread/{threadId}/subitems", h.handleThreadSubItems)
	mux.HandleFunc("GET /contacts", h.handleContacts)
	mux.HandleFunc("GET /contacts/items", h.handleContactItems)
	mux.HandleFunc("GET /calendar", h.handleCalendar)
	mux.HandleFunc("POST /api/calendar/sync", h.handleCalendarSync)
	mux.HandleFunc("POST /api/calendar/sources/{id}/visibility", h.handleCalendarVisibility)
	mux.HandleFunc("POST /api/calendar/sources/{id}/color", h.handleCalendarSourceColor)
	mux.HandleFunc("POST /api/calendar/sources/{id}/sync", h.handleCalendarSourceSync)
	mux.HandleFunc("DELETE /api/calendar/sources/{id}/sync", h.handleCalendarSourceSync)
	mux.HandleFunc("PATCH /api/calendar/sources/{id}", h.handleCalendarSourceManage)
	mux.HandleFunc("DELETE /api/calendar/sources/{id}", h.handleCalendarSourceManage)
	mux.HandleFunc("POST /api/calendar/sources/{id}/import", h.handleCalendarSourceImport)
	mux.HandleFunc("POST /api/calendar/import", h.handleCalendarImport)
	mux.HandleFunc("GET /api/calendar/import/attachments/{id}", h.handleCalendarAttachmentImport)
	mux.HandleFunc("POST /api/calendar/import/attachments/{id}", h.handleCalendarAttachmentImport)
	mux.HandleFunc("GET /api/calendar/sources/{id}/export", h.handleCalendarSourceExport)
	mux.HandleFunc("POST /api/calendar/subscriptions", h.handleCalendarSubscriptionAdd)
	mux.HandleFunc("PATCH /api/calendar/subscriptions/{id}", h.handleCalendarSubscriptionChange)
	mux.HandleFunc("DELETE /api/calendar/subscriptions/{id}", h.handleCalendarSubscriptionChange)
	mux.HandleFunc("GET /api/calendar/events/{id}", h.handleCalendarEvent)
	mux.HandleFunc("GET /api/calendar/events/{id}/actions", h.handleCalendarEventActions)
	mux.HandleFunc("GET /api/calendar/events/{id}/delivery", h.handleCalendarDeliveryStatus)
	mux.HandleFunc("POST /api/calendar/events/{id}/delivery/{sendID}/retry", h.handleCalendarDeliveryRetry)
	mux.HandleFunc("GET /api/calendar/events/new", h.handleNewCalendarEvent)
	mux.HandleFunc("POST /api/calendar/google-meet/drafts", h.handleCalendarGoogleMeetDraft)
	mux.HandleFunc("POST /api/calendar/teams/drafts", h.handleCalendarTeamsDraft)
	mux.HandleFunc("POST /api/calendar/teams/drafts/discard", h.handleCalendarTeamsDraftDiscard)
	mux.HandleFunc("GET /api/calendar/meeting-options", h.handleCalendarTeamsOptions)
	mux.HandleFunc("GET /api/calendar/teams-options", h.handleCalendarTeamsOptions)
	mux.HandleFunc("GET /api/calendar/guest-suggestions", h.handleCalendarGuestSuggestions)
	mux.HandleFunc("POST /api/calendar/events", h.handleCreateCalendarEvent)
	mux.HandleFunc("GET /api/calendar/events/{id}/edit", h.handleEditCalendarEvent)
	mux.HandleFunc("PATCH /api/calendar/events/{id}", h.handleUpdateCalendarEvent)
	mux.HandleFunc("DELETE /api/calendar/events/{id}", h.handleDeleteCalendarEvent)
	mux.HandleFunc("GET /api/calendar/events/{id}/delete-series-confirmation", h.handleCalendarSeriesDeleteConfirmation)
	mux.HandleFunc("GET /api/calendar/events/{id}/delete-occurrence-confirmation", h.handleCalendarOccurrenceDeleteConfirmation)
	mux.HandleFunc("GET /api/calendar/events/{id}/response", h.handleCalendarResponseForm)
	mux.HandleFunc("POST /api/calendar/events/{id}/response", h.handleCalendarResponse)
	mux.HandleFunc("POST /api/calendar/events/{id}/forward", h.handleCalendarForward)
	mux.HandleFunc("GET /api/calendar/replies/{id}", h.handleCalendarReplyStatus)
	mux.HandleFunc("POST /api/calendar/replies/{id}", h.handleCalendarReplyAction)
	mux.HandleFunc("GET /search", h.handleSearch)
	mux.HandleFunc("GET /api/contacts/export", h.handleExportContacts)
	mux.HandleFunc("POST /api/contacts/export", h.handleExportSelectedContacts)
	mux.HandleFunc("POST /api/contacts/bulk-delete", h.handleTrashContacts)
	mux.HandleFunc("POST /api/contacts/trash/restore", h.handleRestoreContacts)
	mux.HandleFunc("POST /api/contacts/trash/places", h.handleContactTrashPlaces)
	mux.HandleFunc("GET /contacts/trash-count", h.handleContactTrashCount)
	mux.HandleFunc("GET /contacts/unresolved-count", h.handleUnresolvedContactCount)
	mux.HandleFunc("GET /contacts/resolver", h.handleContactResolver)
	mux.HandleFunc("POST /api/contacts/unresolved/keep", h.handleKeepContactsWithoutDeletedPlaces)
	mux.HandleFunc("POST /api/contacts/trash/delete", h.handleDeleteContactsForever)
	mux.HandleFunc("GET /api/contacts/ids", h.handleContactIDs)
	mux.HandleFunc("GET /api/contacts/{id}/export", h.handleExportContact)
	mux.HandleFunc("GET /api/contacts/search", h.handleContactSearch)
	mux.HandleFunc("POST /api/contacts", h.handleSaveContact)
	mux.HandleFunc("GET /api/contacts/{id}/sync-setup", h.handleContactSyncSetup)
	mux.HandleFunc("GET /api/contacts/{id}/sync-setup/findings", h.handleContactSyncSetupFindings)
	mux.HandleFunc("POST /api/contacts/{id}/sync-setup/preview", h.handlePreviewContactSyncSetup)
	mux.HandleFunc("POST /api/contacts/{id}/sync-setup/confirm", h.handleConfirmContactSyncSetup)
	mux.HandleFunc("POST /api/contacts/{id}/sync-now", h.handleSyncContactNow)
	mux.HandleFunc("POST /api/contacts/import", h.handleImportContacts)
	mux.HandleFunc("POST /api/contacts/{id}/unify", h.handleUnifyContact)
	mux.HandleFunc("POST /api/contacts/{id}/delete", h.handleDeleteContact)
	mux.HandleFunc("POST /api/contacts/{id}/delete-forever", h.handleDeleteContactForever)
	mux.HandleFunc("POST /api/contacts/{id}/move", h.handleMoveContact)
	mux.HandleFunc("POST /api/contacts/{id}/duplicate", h.handleDuplicateContact)
	mux.HandleFunc("POST /api/accounts/discover", h.handleDiscoverAccount)
	mux.HandleFunc("POST /api/accounts/order", h.handleAccountOrder)
	mux.HandleFunc("GET /api/accounts/server-check", h.handleAccountServerCheck)
	mux.HandleFunc("POST /api/accounts/test", h.handleTestNewAccount)
	mux.HandleFunc("POST /api/accounts/{id}/test-changes", h.handleTestAccountChanges)
	mux.HandleFunc("POST /api/accounts", h.handleCreateAccount)
	mux.HandleFunc("GET /api/accounts/{id}/edit", h.handleGetEditAccount)
	mux.HandleFunc("POST /api/accounts/{id}/edit", h.handleUpdateAccount)
	mux.HandleFunc("POST /api/accounts/{id}/services", h.handleUpdateAccountService)
	mux.HandleFunc("POST /api/accounts/{id}/sync-paused", h.handleAccountSyncPaused)
	mux.HandleFunc("POST /api/accounts/{id}/color", h.handleUpdateAccountColor)
	mux.HandleFunc("GET /api/accounts/proxy-choice", h.handleAccountProxyChoice)
	mux.HandleFunc("GET /api/accounts/proxy-dialog", h.handleAccountProxyAddDialog)
	mux.HandleFunc("GET /api/accounts/{id}/proxy/manage", h.handleManageAccountProxy)
	mux.HandleFunc("POST /api/accounts/{id}/proxy", h.handleSaveAccountProxy)
	mux.HandleFunc("POST /api/accounts/{id}/shown", h.handleLocalFoldersShown)
	mux.HandleFunc("POST /api/accounts/{id}/calendar/discover", h.handleDiscoverAccountCalendars)
	mux.HandleFunc("POST /api/accounts/{id}/calendar/sources", h.handleSaveAccountCalendarSources)
	mux.HandleFunc("POST /api/accounts/{id}/contacts/sync", h.handleSaveAccountContactSync)
	mux.HandleFunc("POST /api/accounts/{id}/contacts/sync/test", h.handleTestAccountContactSync)
	mux.HandleFunc("POST /api/accounts/{id}/contacts/sync/discover", h.handleDiscoverAccountContactSync)
	mux.HandleFunc("GET /api/accounts/{id}/contacts/books", h.handleContactAccountBooks)
	mux.HandleFunc("GET /api/contacts/books/{id}/usage", h.handleContactBookUsage)
	mux.HandleFunc("GET /api/contacts/books/{id}/movers", h.handleContactBookMovers)
	mux.HandleFunc("POST /api/contacts/books/{id}/release", h.handleReleaseContactBook)
	mux.HandleFunc("POST /api/accounts/dav/find", h.handleFindDAVItems)
	mux.HandleFunc("POST /api/accounts/dav", h.handleCreateDAVAccount)
	mux.HandleFunc("POST /api/accounts/{id}/dav/find", h.handleFindDAVItems)
	mux.HandleFunc("POST /api/accounts/{id}/dav", h.handleUpdateDAVAccount)
	mux.HandleFunc("POST /api/accounts/{id}/mail", h.handleAddAccountMail)
	mux.HandleFunc("GET /api/accounts/{id}/signatures", h.handleAccountSignatures)
	mux.HandleFunc("GET /api/accounts/{id}/signatures/manage", h.handleManageAccountSignatures)
	mux.HandleFunc("POST /api/accounts/{id}/signature-settings", h.handleSaveAccountSignatureSettings)
	mux.HandleFunc("GET /api/accounts/{id}/identities/manage", h.handleManageAccountIdentities)
	mux.HandleFunc("GET /api/accounts/{id}/identities/panel", h.handleAccountIdentitiesPanel)
	mux.HandleFunc("POST /api/accounts/{id}/identities", h.handleSaveAccountIdentity)
	mux.HandleFunc("DELETE /api/accounts/{id}/identities/{identity}", h.handleDeleteAccountIdentity)
	mux.HandleFunc("POST /api/accounts/{id}/identities/{identity}/move", h.handleMoveAccountIdentity)
	mux.HandleFunc("POST /api/accounts/{id}/identities/{identity}/shared", h.handleSetSharedIdentityActive)
	mux.HandleFunc("GET /api/accounts/{id}/shared-mailboxes", h.handleSharedMailboxesPanel)
	mux.HandleFunc("GET /api/accounts/{id}/shared-mailboxes/manage", h.handleManageSharedMailboxes)
	mux.HandleFunc("POST /api/accounts/{id}/shared-mailboxes/add", h.handleAddOutlookSharedMailbox)
	mux.HandleFunc("POST /api/accounts/{id}/shared-mailboxes/remove", h.handleRemoveOutlookSharedMailbox)
	mux.HandleFunc("POST /api/accounts/{id}/shared-mailboxes/discover", h.handleDiscoverSharedMailboxes)
	mux.HandleFunc("POST /api/accounts/{id}/shared-mailboxes/enabled", h.handleSetSharedMailboxEnabled)
	mux.HandleFunc("POST /api/accounts/{id}/shared-mailboxes/name", h.handleSetSharedMailboxName)
	h.registerMCPRoutes(mux)
	h.registerMCPSettingsRoutes(mux)
	h.registerMCPOAuthRoutes(mux)
	mux.HandleFunc("POST /api/accounts/{id}/identities/refresh", h.handleRefreshAccountIdentities)
	mux.HandleFunc("POST /api/accounts/{id}/identities/smtp-test", h.handleTestIdentitySMTP)
	mux.HandleFunc("POST /api/accounts/{id}/identities/sender-name", h.handleSaveAccountSenderName)
	mux.HandleFunc("POST /api/accounts/{id}/identities/catch-all", h.handleSaveAccountCatchAllDomains)
	mux.HandleFunc("POST /api/accounts/{id}/identities/default", h.handleSetAccountDefaultIdentity)
	mux.HandleFunc("GET /api/accounts/{id}/folder-roles/manage", h.handleManageFolderRoles)
	mux.HandleFunc("POST /api/accounts/{id}/folder-roles", h.handleSaveFolderRoles)
	mux.HandleFunc("POST /api/accounts/{id}/folder-roles/create", h.handleCreateFolderRoleFolder)
	mux.HandleFunc("POST /api/accounts/{id}/folders", h.handleCreateFolder)
	mux.HandleFunc("GET /api/accounts/{id}/folders/manage", h.handleManageFolders)
	mux.HandleFunc("POST /api/accounts/{id}/folders/{folder}/keep-content", h.handleSetFolderKeepContent)
	mux.HandleFunc("GET /api/accounts/{id}/keep-content/manage", h.handleManageKeepContent)
	mux.HandleFunc("GET /api/accounts/{id}/keep-content/progress", h.handleKeepContentProgress)
	mux.HandleFunc("POST /api/accounts/{id}/keep-content", h.handleSetKeepContent)
	mux.HandleFunc("POST /api/accounts/{id}/keep-content/retry", h.handleRetryKeepContent)
	mux.HandleFunc("POST /api/accounts/{id}/keep-content/over-limit", h.handleDownloadKeepContentOverLimit)
	mux.HandleFunc("POST /api/accounts/{id}/folders/order", h.handleFolderOrder)
	mux.HandleFunc("POST /api/accounts/{id}/tags/order", h.handleTagOrder)
	mux.HandleFunc("POST /api/unified-folders/order", h.handleUnifiedFolderOrder)
	mux.HandleFunc("POST /api/unified-tags/order", h.handleUnifiedTagOrder)
	mux.HandleFunc("GET /api/folders/{id}/manage", h.handleFolderInfo)
	mux.HandleFunc("GET /api/virtual-folders/{id}/appearance", h.handleVirtualFolderAppearance)
	mux.HandleFunc("GET /api/tags/{id}/appearance", h.handleTagAppearance)
	mux.HandleFunc("POST /api/tags/{id}/appearance", h.handleSaveTagAppearance)
	mux.HandleFunc("GET /api/unified-tags/{id}/appearance", h.handleUnifiedTagAppearance)
	mux.HandleFunc("POST /api/unified-tags/{id}/appearance", h.handleSaveUnifiedTagAppearance)
	mux.HandleFunc("POST /api/tags/{id}/visibility", h.handleSaveTagVisibility)
	mux.HandleFunc("POST /api/unified-tags/{id}/visibility", h.handleSaveUnifiedTagVisibility)
	mux.HandleFunc("POST /api/virtual-folders/{id}/appearance", h.handleSaveVirtualFolderAppearance)
	mux.HandleFunc("GET /api/folders/{id}/appearance", h.handleFolderAppearance)
	mux.HandleFunc("POST /api/folders/{id}/appearance", h.handleSaveFolderAppearance)
	mux.HandleFunc("POST /api/folders/{id}/visibility", h.handleSaveFolderVisibility)
	mux.HandleFunc("POST /api/folders/{id}/rename", h.handleRenameFolder)
	mux.HandleFunc("POST /api/folders/{id}/delete", h.handleDeleteFolder)
	mux.HandleFunc("POST /api/folders/{id}/restore", h.handleRestoreFolder)
	mux.HandleFunc("GET /api/folders/{id}/move", h.handleFolderMoveDialog)
	mux.HandleFunc("POST /api/folders/{id}/move", h.handleMoveFolderTo)
	mux.HandleFunc("POST /api/folders/{id}/trash-folders/delete", h.handleDeleteTrashFolders)
	mux.HandleFunc("POST /api/accounts/{id}/labels", h.handleCreateLabel)
	mux.HandleFunc("GET /api/labels/{id}/manage", h.handleLabelInfo)
	mux.HandleFunc("POST /api/labels/{id}/rename", h.handleRenameLabel)
	mux.HandleFunc("POST /api/labels/{id}/delete", h.handleDeleteLabel)
	mux.HandleFunc("POST /api/signatures", h.handleSaveSignature)
	mux.HandleFunc("DELETE /api/signatures/{id}", h.handleDeleteSignature)
	mux.HandleFunc("POST /api/accounts/{id}/test", h.handleTestAccount)
	mux.HandleFunc("DELETE /api/accounts/{id}", h.handleDeleteAccount)
	mux.HandleFunc("GET /api/accounts/{id}/deletion-status", h.handleAccountDeletionStatus)
	mux.HandleFunc("GET /api/accounts/{id}/mailbox-size", h.handleMailboxSize)
	mux.HandleFunc("GET /settings", h.handleSettings)
	mux.HandleFunc("GET /settings/{tab}", h.handleSettingsTab)
	mux.HandleFunc("GET "+views.SettingsSearchPath, h.handleSettingsSearch)
	mux.HandleFunc("POST /api/settings/about/update-check", h.handleAboutUpdateCheck)
	mux.HandleFunc("GET /settings/about/licenses", h.handleAboutLicenses)
	h.registerSecuritySettingsRoutes(func(pattern string, handler http.HandlerFunc) {
		mux.HandleFunc(pattern, handler)
	})
	mux.HandleFunc("GET /settings/operations/content", h.handleSettingsMailOperationsContent)
	mux.HandleFunc("GET /settings/operations/actions/{id}", h.handleSettingsMailActionChanges)
	mux.HandleFunc("POST /api/settings/sync", h.handleSaveSyncSettings)
	mux.HandleFunc("POST /api/settings/accounts/{id}/outlook-push", h.handleOutlookPushSetting)
	mux.HandleFunc("POST /api/settings/accounts/{id}/outlook-push/check", h.handleOutlookPushCheck)
	mux.HandleFunc("GET /api/settings/signatures/manage", h.handleManageSignaturesSettings)
	for _, route := range mailRuleLocalRoutes {
		mux.HandleFunc(route.pattern, route.handler(h))
	}
	for _, route := range mailRuleRunRoutes {
		mux.HandleFunc(route.pattern, route.handler(h))
	}
	mux.HandleFunc("GET /api/settings/ui", h.handleGetUISettings)
	h.registerProfileTransferRoutes(func(pattern string, handler http.HandlerFunc) {
		mux.HandleFunc(pattern, handler)
	})
	h.registerMailExportRoutes(func(pattern string, handler http.HandlerFunc) {
		mux.HandleFunc(pattern, handler)
	})
	h.registerMailImportRoutes(func(pattern string, handler http.HandlerFunc) {
		mux.HandleFunc(pattern, handler)
	})
	h.registerMailTransferRoutes(func(pattern string, handler http.HandlerFunc) {
		mux.HandleFunc(pattern, handler)
	})
	mux.HandleFunc("PATCH /api/settings/ui", h.handleSaveUISettings)
	h.registerMeetingServerRoutes(func(pattern string, handler http.HandlerFunc) { mux.HandleFunc(pattern, handler) })
	mux.HandleFunc("POST /api/settings/conversations/regroup", h.handleRegroupConversations)
	mux.HandleFunc("POST /api/settings/theme-colors.css", h.handleThemeColorsCSS)
	mux.HandleFunc("POST /api/settings/custom-theme.css", h.handleCustomThemeCSS)
	mux.HandleFunc("GET /api/push/vapid-public-key", h.handlePushVAPIDPublicKey)
	mux.HandleFunc("POST /api/push/subscription", h.handleSavePushSubscription)
	mux.HandleFunc("DELETE /api/push/subscription", h.handleDeletePushSubscription)
	mux.HandleFunc("POST /api/push/test", h.handleTestPush)
	mux.HandleFunc("GET /api/settings/contacts/suppressed", h.handleSuppressedContactsSettings)
	mux.HandleFunc("POST /api/settings/contacts/accounts/sync", h.handleSyncAccountContacts)
	mux.HandleFunc("POST /api/settings/contacts/providers/gmail/sync", h.handleSyncGmailContacts)
	mux.HandleFunc("POST /api/settings/contacts/suppressed/clear", h.handleClearSuppressedContacts)
	mux.HandleFunc("POST /api/settings/contacts/suppressed/{id}/clear", h.handleClearSuppressedContact)
	mux.HandleFunc("POST /api/settings/contacts/delete-observed", h.handleDeleteObservedContacts)
	mux.HandleFunc("GET /api/attachments/{id}/download", h.handleAttachmentDownload)
	mux.HandleFunc("GET /api/attachments/{id}/preview", h.handleAttachmentPreview)
	mux.HandleFunc("GET /api/inline-content/{messageID}/{contentID}", h.handleInlineContent)
	mux.HandleFunc("GET "+messageFileRoute+"{kind}/{messageID}/{name}", h.handleSignedMessageFile)
	mux.HandleFunc("POST /compose/attachments", h.handleComposeAttachmentUpload)
	mux.HandleFunc("GET /compose/attachments/{id}/preview", h.handleComposeAttachmentPreview)
	mux.HandleFunc("DELETE /compose/attachments/{id}", h.handleComposeAttachmentDelete)
	mux.HandleFunc("GET /api/events", h.handleSSE)
	mux.HandleFunc("GET /api/outgoing-sends/active", h.handleOutgoingSendList)
	mux.HandleFunc("GET /api/outgoing-sends/{id}", h.handleOutgoingSendGet)
	mux.HandleFunc("POST /api/outgoing-sends/{id}/retry", h.handleOutgoingSendRetry)
	mux.HandleFunc("POST /api/outgoing-sends/{id}/retry-now", h.handleOutgoingSendRetryNow)
	mux.HandleFunc("POST /api/outgoing-sends/{id}/cancel", h.handleOutgoingSendCancel)
	mux.HandleFunc("GET /api/mail-operations", h.handleMailOperations)
	mux.HandleFunc("GET /api/mail-operations/attention", h.handleMailOperationsAttention)
	mux.HandleFunc("POST /api/mail-operations/{id}/retry", h.handleRetryMailOperation)
	mux.HandleFunc("POST /api/mail-operations/{id}/undo", h.handleUndoMailOperation)
	mux.HandleFunc("POST /api/mail-operations/retry-failed", h.handleRetryFailedMailOperations)
	mux.HandleFunc("POST /api/mail-operations/actions/{id}/retry", h.handleRetryMailAction)
	mux.HandleFunc("POST /api/mail-operations/actions/{id}/undo", h.handleUndoMailAction)
	mux.HandleFunc("GET /api/sidebar/mail", h.handleMailSidebar)
	mux.HandleFunc("GET /api/sidebar/accounts/{id}", h.handleSidebarAccount)
	mux.HandleFunc("POST /api/mail/sync", h.handleSyncMail)
	mux.HandleFunc("POST /api/mail/sync/accounts/{id}", h.handleSyncMailAccount)
	mux.HandleFunc("POST /api/mail/sync/accounts/{id}/repair", h.handleRepairMailAccount)
	mux.HandleFunc("POST /api/mail/sync/cancel", h.handleCancelSyncMail)
	mux.HandleFunc("GET /api/folders/unread", h.handleFolderUnreadCounts)
	mux.HandleFunc("POST /api/messages/{id}/prefetch-body", h.handlePrefetchBody)
	mux.HandleFunc("POST /api/messages/{id}/download-full", h.handleDownloadFullBody)
	mux.HandleFunc("GET /api/messages/{id}/source", h.handleMessageSource)
	mux.HandleFunc("GET /api/messages/{id}/pgp", h.handleMessagePGP)
	mux.HandleFunc("GET /api/compose/source", h.handleComposeSource)
	mux.HandleFunc("GET /compose/pane", h.handleComposePane)
	mux.HandleFunc("POST /compose", h.handleCompose)
	mux.HandleFunc("POST /compose/schedule", h.handleComposeSchedule)
	mux.HandleFunc("POST /compose/draft", h.handleComposeDraft)
	mux.HandleFunc("POST /compose/draft/discard", h.handleDiscardComposeDraft)
	mux.HandleFunc("POST /compose/markdown", h.handleComposeMarkdown)
	mux.HandleFunc("GET /api/drafts/{id}", h.handleGetDraft)
	mux.HandleFunc("DELETE /api/drafts/{id}", h.handleDeleteDraft)
	mux.HandleFunc("POST /api/messages/read", h.handleMarkMessagesRead)
	mux.HandleFunc("POST /api/folders/{id}/mark-read", h.handleMarkFolderRead)
	mux.HandleFunc("POST /api/folders/{id}/empty", h.handleEmptyFolder)
	mux.HandleFunc("POST /api/messages/star", h.handleMarkMessagesStarred)
	mux.HandleFunc("POST /api/messages/archive", h.handleArchiveMessages)
	mux.HandleFunc("POST /api/messages/unarchive", h.handleUnarchiveMessages)
	mux.HandleFunc("POST /api/messages/delete", h.handleDeleteMessages)
	mux.HandleFunc("POST /api/messages/spam", h.handleMarkMessagesSpam)
	mux.HandleFunc("POST /api/messages/not-spam", h.handleMarkMessagesNotSpam)
	mux.HandleFunc("POST /api/messages/label", h.handleLabelMessages)
	mux.HandleFunc("POST /api/messages/unlabel", h.handleUnlabelMessages)
	mux.HandleFunc("POST /api/messages/move", h.handleMoveMessages)
	mux.HandleFunc("POST /api/messages/{id}/read", h.handleToggleRead)
	mux.HandleFunc("POST /api/messages/{id}/star", h.handleToggleStar)
	mux.HandleFunc("POST /api/messages/{id}/thread/read", h.handleToggleThreadRead)
	mux.HandleFunc("POST /api/messages/{id}/thread/star", h.handleToggleThreadStar)
	mux.HandleFunc("POST /api/messages/{id}/thread/archive", h.handleArchiveThread)
	mux.HandleFunc("DELETE /api/messages/{id}/thread", h.handleDeleteThread)
	mux.HandleFunc("DELETE /api/messages/{id}", h.handleDeleteMessage)
	mux.HandleFunc("POST /api/messages/{id}/label", h.handleLabelMessage)
	mux.HandleFunc("POST /api/messages/{id}/unlabel", h.handleUnlabelMessage)
	mux.HandleFunc("POST /api/messages/{id}/move", h.handleMoveMessage)
	mux.HandleFunc("POST /api/messages/{id}/refetch", h.handleRefetchBody)
	mux.HandleFunc("POST /api/messages/{id}/translate", h.handleTranslateMessage)
	mux.HandleFunc("POST /api/remote-content/{id}/allow", h.handleAllowRemoteContent)
	mux.HandleFunc("POST /api/remote-content/{id}/block-sender", h.handleBlockRemoteSender)
	mux.HandleFunc("GET /api/remote-assets/{messageID}/{filename}", h.handleRemoteAsset)
	mux.HandleFunc("GET /api/provider-avatar", h.handleProviderAvatarImage)
	mux.HandleFunc("GET /api/avatars/{hash}", h.handleAvatarImage)
	mux.HandleFunc("POST /api/avatars/warmup", h.handleAvatarWarmup)
}

func setupAssetsRoutes(mux *http.ServeMux) {
	isDevelopment := os.Getenv("GO_ENV") != "production"
	assetServer := http.FileServer(assetFileSystem())
	compressedAssets := newCompressedAssetCache(assetFileSystem())
	assetver.Use(assetFileSystem())

	assetHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".webmanifest") {
			w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
		}
		if strings.HasSuffix(r.URL.Path, ".woff2") {
			w.Header().Set("Content-Type", "font/woff2")
		}
		version, known := assetver.Version("/assets/" + strings.TrimPrefix(r.URL.Path, "/"))
		switch {
		case isDevelopment:
			w.Header().Set("Cache-Control", "no-store")
		case known && r.URL.Query().Get("v") == version:
			// Pages link this exact content; a new release links a new version.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		default:
			// Linked without its version, as fonts are from the stylesheet:
			// check every time, which costs a 304 while it is unchanged.
			w.Header().Set("Cache-Control", "public, no-cache")
		}
		if known {
			// Embedded files carry no modification time to revalidate with.
			w.Header().Set("ETag", `"`+version+`"`)
		}
		if compressedAssets.serve(w, r, r.URL.Path) {
			return
		}
		assetServer.ServeHTTP(w, r)
	})

	mux.Handle("GET /assets/", http.StripPrefix("/assets/", assetHandler))
	mux.HandleFunc("GET "+i18n.ScriptPrefix+"{file}", serveLocaleScript)
	mux.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		if isDevelopment {
			w.Header().Set("Cache-Control", "no-store")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=3600")
		}
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		serveServiceWorker(w, r)
	})
	setupGoogleFontsRoutes(mux)
}

func (h *Handler) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	h.renderMailboxView(w, r, &ctx, func(h *Handler) (templ.Component, error) {
		userID := h.userID(ctx)
		folderID, err := h.resolveFolderPage(ctx, userID, r.URL.Query().Get("folder"))
		if err != nil {
			return nil, err
		}
		accounts, err := h.db.GetAccounts(ctx, userID)
		if err != nil {
			return nil, err
		}
		settings := h.db.GetUISettings(ctx, userID)
		filters := applyEmailListSettings(parseEmailFilters(r), r, settings)
		if err := setRetiredFlagLabelWarning(ctx, h.db, userID, "", folderID, &filters); err != nil {
			return nil, err
		}
		emailID := r.URL.Query().Get("email")
		count := h.scheduledSidebarCount(ctx, userID)
		if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") == "mail-list" {
			ctx = storage.WithTimezone(ctx, settings["timezone"])
			window, err := h.loadMailWindow(ctx, userID, folderID, filters, emailID, 50, settings["mail_list_navigation"] == "pagination")
			if err != nil {
				return nil, err
			}
			ctx = h.withSidebarFlagColors(ctx, userID, settings)
			return views.MailAppPartial(accounts, folderID, window.emails, window.selectedEmail, window.totalCount, window.scrollCount, settings, nil, emailID, window.windowStart, count, filters), nil
		}
		if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") == "app-shell" {
			ctx = h.withSidebarFlagColors(ctx, userID, settings)
			return views.MailShell(accounts, folderID, nil, nil, -1, -1, settings, nil, emailID, count, filters), nil
		}
		ctx = h.withSidebarFlagColors(ctx, userID, settings)
		return views.Layout(accounts, folderID, nil, nil, -1, -1, 0, settings, nil, emailID, count, filters), nil
	})
}

func (h *Handler) handleFolderWithEmail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	h.renderMailboxView(w, r, &ctx, func(h *Handler) (templ.Component, error) {
		userID := h.userID(ctx)
		folderID, err := h.resolveFolderPage(ctx, userID, r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		accounts, err := h.db.GetAccounts(ctx, userID)
		if err != nil {
			return nil, err
		}
		settings := h.db.GetUISettings(ctx, userID)
		filters := applyEmailListSettings(parseEmailFilters(r), r, settings)
		if err := setRetiredFlagLabelWarning(ctx, h.db, userID, "", folderID, &filters); err != nil {
			return nil, err
		}
		ctx = h.withSidebarFlagColors(ctx, userID, settings)
		return views.Layout(accounts, folderID, nil, nil, -1, -1, 0, settings, nil, r.PathValue("email"), h.scheduledSidebarCount(ctx, userID), filters), nil
	})
}

func (h *Handler) handleEmailPartial(w http.ResponseWriter, r *http.Request) {
	emailID := r.PathValue("id")
	if emailID == "" {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	h.repairUserCalendarBodies(ctx, h.userID(ctx), emailID)
	h.renderMailboxView(w, r, &ctx, func(h *Handler) (templ.Component, error) {
		userID := h.userID(ctx)
		ctx = h.contextWithUserTimezone(ctx, userID)
		folderID := r.URL.Query().Get("folder_id")
		if folderID != "" {
			var err error
			folderID, err = h.resolveFolderID(ctx, userID, folderID)
			if err != nil {
				return nil, err
			}
		}
		email, err := h.db.GetEmailByIDForFolderForUser(ctx, emailID, folderID, userID)
		if err != nil {
			return nil, err
		}
		if email == nil {
			return nil, sql.ErrNoRows
		}
		if h.repairCachedCalendarBody(ctx, email.ID, email.AccountID, email.TextBody) {
			if repaired, err := h.db.GetEmailByIDForFolderForUser(ctx, emailID, folderID, userID); err == nil && repaired != nil {
				email = repaired
			}
		}
		var thread []models.ThreadItem
		settings := h.db.GetUISettings(ctx, userID)
		if r.URL.Query().Get("single") != "1" && views.GroupConversations(settings) {
			thread, err = h.db.GetSplitConversationForUser(ctx, email.AccountID, email.ThreadID, userID)
			if err != nil {
				return nil, err
			}
			// A message the conversation leaves out, as it is only in a shared
			// mailbox that is turned off, opens on its own.
			if email.ThreadCount <= 1 && !slices.ContainsFunc(thread, func(item models.ThreadItem) bool { return item.ID == email.ID }) {
				thread = nil
			}
			repaired := false
			for _, item := range thread {
				if h.repairCachedCalendarBody(ctx, item.ID, item.AccountID, item.TextBody) {
					repaired = true
				}
			}
			if repaired {
				thread, _ = h.db.GetSplitConversationForUser(ctx, email.AccountID, email.ThreadID, userID)
			}
			if slices.ContainsFunc(thread, func(item models.ThreadItem) bool { return item.OtherPart }) {
				accounts, err := h.db.GetAccountNames(ctx, userID)
				if err != nil {
					return nil, err
				}
				for i := range thread {
					if thread[i].OtherPart {
						thread[i].FolderName = otherPartPlace(ctx, accounts, thread[i])
					}
				}
			}
			if views.ThreadNewestFirst(settings) {
				slices.Reverse(thread)
			}
		}
		return views.MailViewContent(email, thread, settings), nil
	})
}

// handleEmailAttachments lists a message's files for a view drawn before its
// body, and with it the files, was fetched.
func (h *Handler) handleEmailAttachments(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// The body is shown while its files are still being stored.
	if saved, ok := h.bodySaves.Load(r.PathValue("id")); ok {
		select {
		case <-saved.(chan struct{}):
		case <-ctx.Done():
		}
	}
	h.renderMailboxView(w, r, &ctx, func(h *Handler) (templ.Component, error) {
		email, err := h.db.GetEmailByIDForUser(ctx, r.PathValue("id"), h.userID(ctx))
		if err != nil {
			return nil, err
		}
		if email == nil {
			return nil, sql.ErrNoRows
		}
		return views.MailViewAttachmentRefresh(email.ID, email.Attachments, r.URL.Query().Get("count") == "1"), nil
	})
}

// handleMoveDialog lists every account's folders for the Move to dialog.
func (h *Handler) handleMoveDialog(w http.ResponseWriter, r *http.Request) {
	emailID := r.PathValue("id")
	if emailID == "" {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	h.renderMailboxView(w, r, &ctx, func(h *Handler) (templ.Component, error) {
		userID := h.userID(ctx)
		folderID := r.URL.Query().Get("folder_id")
		if folderID != "" {
			var err error
			folderID, err = h.resolveFolderID(ctx, userID, folderID)
			if err != nil {
				return nil, err
			}
		}
		email, err := h.db.GetEmailByIDForFolderForUser(ctx, emailID, folderID, userID)
		if err != nil {
			return nil, err
		}
		if email == nil {
			return nil, sql.ErrNoRows
		}
		accounts, err := h.db.GetAccounts(ctx, userID)
		if err != nil {
			return nil, err
		}
		// The button that opened the dialog says whether it moves the
		// conversation: a thread message's own menu moves just that message.
		scope := views.MailThreadScope{Thread: email.ThreadCount > 1}
		if asked := r.URL.Query().Get("thread"); asked != "" {
			scope.Thread = scope.Thread && asked == "1"
		}
		if scope.Thread {
			scope, err = h.moveThreadScope(ctx, emailID, folderID)
			if err != nil {
				return nil, err
			}
		}
		return views.MailMoveDialog(email, accounts, scope), nil
	})
}

// moveThreadScope counts what moving an email's conversation out of folderID
// takes, as handleMoveMessages picks it: the conversation's emails in that
// folder, while the ones elsewhere, such as replies in Sent, stay.
func (h *Handler) moveThreadScope(ctx context.Context, emailID, folderID string) (views.MailThreadScope, error) {
	_, info, err := h.getMessageInfoForFolder(ctx, emailID, folderID)
	if err != nil {
		return views.MailThreadScope{Thread: true}, err
	}
	if strings.TrimSpace(info.ThreadID) == "" {
		return views.MailThreadScope{Thread: true}, nil
	}
	moving, err := h.db.GetThreadMutationInfosForFolderForUser(ctx, info.AccountID, info.ThreadID, info.FolderID, h.userID(ctx))
	if err != nil {
		return views.MailThreadScope{Thread: true}, fmt.Errorf("get moving thread emails: %w", err)
	}
	return h.threadScope(ctx, info.AccountID, info.ThreadID, moving)
}

// threadScope counts the emails of a conversation that a move or archive
// takes, moving, and the ones of it it leaves, by folder. Call it before the
// change, while the emails are still where they were.
func (h *Handler) threadScope(ctx context.Context, accountID, threadID string, moving []storage.ThreadMessageMutationInfo) (views.MailThreadScope, error) {
	scope := views.MailThreadScope{Thread: true}
	moved := map[int64]bool{}
	for _, m := range moving {
		if !moved[m.MessageID] {
			moved[m.MessageID] = true
			scope.Moving++
			if scope.FolderID == "" {
				scope.FolderID = m.FolderID
			}
		}
	}
	if strings.TrimSpace(threadID) == "" {
		return scope, nil
	}
	all, err := h.db.GetThreadMutationInfosForUser(ctx, accountID, threadID, h.userID(ctx))
	if err != nil {
		return scope, fmt.Errorf("get thread emails: %w", err)
	}
	// An email filed in several folders, like a Gmail message with labels,
	// counts once, in the first of them.
	counted := map[int64]bool{}
	index := map[string]int{}
	for _, m := range all {
		if moved[m.MessageID] || counted[m.MessageID] {
			continue
		}
		counted[m.MessageID] = true
		i, ok := index[m.FolderID]
		if !ok {
			i = len(scope.Staying)
			index[m.FolderID] = i
			scope.Staying = append(scope.Staying, views.MailThreadStay{FolderID: m.FolderID})
		}
		scope.Staying[i].Count++
	}
	return scope, nil
}

// handleLabelsDialog lists the labels of the emails' accounts for the Labels
// dialog, each marked as on all, some or none of the emails. The labels of the
// user's other accounts follow when these emails can have them too: choosing
// one creates it in the email's account.
func (h *Handler) handleLabelsDialog(w http.ResponseWriter, r *http.Request) {
	payload, err := decodeMessageBulkRequest(r)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_request_body"), http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	h.renderMailboxView(w, r, &ctx, func(h *Handler) (templ.Component, error) {
		targets, err := h.resolveMessageBulkTargets(ctx, payload, strings.TrimSpace(payload.FolderID), false)
		if errors.Is(err, errMessageTargetNotFound) || errors.Is(err, errInvalidMessageTarget) {
			return nil, sql.ErrNoRows
		}
		if err != nil {
			return nil, err
		}
		var messageIDs []int64
		accountIDs := make(map[string]bool)
		for _, target := range targets {
			for _, info := range target.Infos {
				messageIDs = append(messageIDs, info.MessageID)
				accountIDs[info.AccountID] = true
			}
		}
		colorOptions, mixedProviders := flagColorOptions(targets)
		labelsByMessage, err := h.db.GetMessageLabels(ctx, messageIDs)
		if err != nil {
			return nil, err
		}
		// An email has a label when any of its messages has it.
		emailsWithLabel := make(map[string]int)
		for _, target := range targets {
			names := make(map[string]bool)
			for _, info := range target.Infos {
				for _, label := range labelsByMessage[info.MessageID] {
					names[strings.ToLower(strings.TrimSpace(label.Name))] = true
				}
			}
			for name := range names {
				emailsWithLabel[name]++
			}
		}
		accounts, err := h.db.GetAccounts(ctx, h.userID(ctx))
		if err != nil {
			return nil, err
		}
		fits, err := labelFitsTargets(ctx, h.db, targets)
		if err != nil {
			return nil, err
		}
		// The emails' own accounts go first, so a label several accounts have
		// keeps the spelling it has there.
		slices.SortStableFunc(accounts, func(a, b models.Account) int {
			switch {
			case accountIDs[a.ID] == accountIDs[b.ID]:
				return 0
			case accountIDs[a.ID]:
				return -1
			}
			return 1
		})
		var options []views.MailLabelOption
		seen := make(map[string]bool)
		for _, account := range accounts {
			own := accountIDs[account.ID]
			if !own && (account.IsDeleting || !account.EmailSyncEnabled) {
				continue
			}
			for _, label := range account.Labels {
				name := strings.TrimSpace(label.Name)
				key := strings.ToLower(name)
				if name == "" || seen[key] || (!own && !fits(name)) {
					continue
				}
				seen[key] = true
				state := views.MailLabelOnNone
				switch count := emailsWithLabel[key]; {
				case count == len(targets):
					state = views.MailLabelOnAll
				case count > 0:
					state = views.MailLabelOnSome
				}
				options = append(options, views.MailLabelOption{Name: name, State: state})
			}
		}
		slices.SortFunc(options, func(a, b views.MailLabelOption) int {
			return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
		})
		// The same mail handleArchiveMessages leaves where it is.
		archivable := slices.ContainsFunc(targets, func(target ownedMessageTarget) bool {
			role := target.Infos[0].FolderRole
			return role != "archive" && role != "trash"
		})
		return views.MailLabelsDialog(options, colorOptions, mixedProviders, archivable), nil
	})
}

func (h *Handler) ensureContactsBackfilled(ctx context.Context) {
	if h.userStorage != nil {
		h.ensureUserContactsBackfilled(ctx)
		return
	}
	userID := h.userID(ctx)
	settings := h.db.GetContactSettings(ctx, userID)
	if !settings.AutoCreateObserved || (!settings.ObserveSenders && !settings.ObserveRecipients) {
		return
	}
	sourceKey := ""
	if settings.ObserveSenders {
		sourceKey = "senders"
	}
	if settings.ObserveRecipients {
		if sourceKey != "" {
			sourceKey += ","
		}
		sourceKey += "recipients"
	}
	if done, _ := h.db.GetSetting(ctx, userID, "contacts_observed_backfilled_v1"); done == sourceKey {
		return
	}
	h.startAutomaticContactBackfill(userID, sourceKey)
}

func (h *Handler) startAutomaticContactBackfill(userID, sourceKey string) {
	h.contactBackfillMu.Lock()
	if h.contactBackfillState.InProgress {
		h.contactBackfillMu.Unlock()
		return
	}
	state := models.ContactBackfillState{InProgress: true, StartedAt: time.Now().UTC()}
	h.contactBackfillState = state
	h.contactBackfillMu.Unlock()
	h.publishContactBackfill(userID, state)

	go func() {
		backfillCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		err := h.db.BackfillObservedContactsWithProgress(backfillCtx, userID, func(processed int) {
			h.contactBackfillMu.Lock()
			h.contactBackfillState.Processed = processed
			state := h.contactBackfillState
			h.contactBackfillMu.Unlock()
			h.publishContactBackfill(userID, state)
		})
		var setErr error
		if err == nil {
			setErr = h.db.SetSetting(context.Background(), userID, "contacts_observed_backfilled_v1", sourceKey)
		}
		h.contactBackfillMu.Lock()
		h.contactBackfillState.InProgress = false
		h.contactBackfillState.FinishedAt = time.Now().UTC()
		if err != nil {
			h.contactBackfillState.LastError = err.Error()
			log.Printf("contacts: observed backfill failed: %v", err)
		} else if setErr != nil {
			h.contactBackfillState.LastError = setErr.Error()
			log.Printf("contacts: mark observed backfill failed: %v", setErr)
		} else {
			h.contactBackfillState.LastError = ""
		}
		state := h.contactBackfillState
		h.contactBackfillMu.Unlock()
		h.publishContactBackfill(userID, state)
	}()
}

func (h *Handler) handleContacts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	h.ensureContactsBackfilled(ctx)
	h.renderMailboxView(w, r, &ctx, func(local *Handler) (templ.Component, error) {
		userID := local.userID(ctx)
		ctx = local.contextWithUserTimezone(ctx, userID)
		switch r.URL.Query().Get("partial") {
		case "activity":
			selected, err := local.db.GetContactIncludingTrash(ctx, userID, strings.TrimSpace(r.URL.Query().Get("contact")))
			if err != nil {
				return nil, err
			}
			if selected == nil {
				return nil, sql.ErrNoRows
			}
			return views.ContactRecentActivity(*selected, local.recentContactActivity(ctx, userID, selected)), nil
		case "new-contact":
			// A fresh dialog for the next new contact.
			accounts, _ := local.db.GetAccounts(ctx, userID)
			return views.ContactNewDialog(accounts, false), nil
		case "detail":
			var selected *models.Contact
			var profile *models.ContactProfile
			if id := strings.TrimSpace(r.URL.Query().Get("contact")); id != "" {
				var err error
				selected, profile, err = local.db.GetContactWithProfileIncludingTrash(ctx, userID, id)
				if err != nil {
					return nil, err
				}
			}
			accounts, _ := local.db.GetAccounts(ctx, userID)
			return views.ContactsDetail(selected, profile, false, selected != nil && r.URL.Query().Get("sync") == "queued", accounts), nil
		}
		settings := local.db.GetUISettings(ctx, userID)
		filters := applyContactSortDefaults(local.parseContactFilters(r), r, settings)
		if filters.View == "" {
			filters.View = contactViewMode(views.ListViewSetting(ctx, settings, "contacts_list_view"))
		}
		if filters.View == "" {
			filters.View = "cards"
		}
		contacts, err := local.db.ListContacts(ctx, userID, filters, 100, 0)
		if err != nil {
			return nil, err
		}
		total, err := local.db.CountContacts(ctx, userID, filters)
		if err != nil {
			return nil, err
		}
		var selected *models.Contact
		var profile *models.ContactProfile
		if id := strings.TrimSpace(r.URL.Query().Get("contact")); id != "" {
			selected, profile, _ = local.db.GetContactWithProfileIncludingTrash(ctx, userID, id)
		}
		showNew := selected == nil && r.URL.Query().Get("new") == "1"
		syncQueued := selected != nil && r.URL.Query().Get("sync") == "queued"
		accounts, _ := local.db.GetAccounts(ctx, userID)
		if r.Header.Get("HX-Request") == "true" {
			switch r.Header.Get("HX-Target") {
			case "mail-list":
				return views.ContactsAppPartial(accounts, contacts, selected, profile, showNew, syncQueued, filters, total, settings), nil
			case "app-shell":
				return views.ContactsShell(accounts, contacts, selected, profile, showNew, syncQueued, filters, total, settings), nil
			}
			return views.ContactsPage(contacts, selected, profile, showNew, syncQueued, filters, total, settings, accounts), nil
		}
		return views.ContactsLayout(accounts, contacts, selected, profile, showNew, syncQueued, filters, total, settings), nil
	})
}

func (h *Handler) recentContactActivity(ctx context.Context, userID string, contact *models.Contact) []models.Email {
	if contact == nil || strings.TrimSpace(contact.Email) == "" {
		return nil
	}
	recent, err := h.db.RecentContactEmails(ctx, userID, contact.Email, 10)
	if err != nil {
		log.Printf("contacts: recent activity failed: %v", err)
		return nil
	}
	return recent
}

func (h *Handler) handleContactItems(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	h.ensureContactsBackfilled(ctx)
	h.renderMailboxView(w, r, &ctx, func(local *Handler) (templ.Component, error) {
		userID := local.userID(ctx)
		ctx = local.contextWithUserTimezone(ctx, userID)
		filters := applyContactSortDefaults(local.parseContactFilters(r), r, local.db.GetUISettings(ctx, userID))
		if filters.View == "" {
			filters.View = "cards"
		}
		start := atoiDefault(r.URL.Query().Get("start"), 0)
		if start < 0 {
			start = 0
		}
		limit := atoiDefault(r.URL.Query().Get("limit"), 100)
		if limit <= 0 || limit > 200 {
			limit = 100
		}
		contacts, err := local.db.ListContacts(ctx, userID, filters, limit, start)
		if err != nil {
			return nil, err
		}
		total, err := local.db.CountContacts(ctx, userID, filters)
		if err != nil {
			return nil, err
		}
		var selected *models.Contact
		if id := strings.TrimSpace(r.URL.Query().Get("selected")); id != "" {
			selected, _ = local.db.GetContact(ctx, userID, id)
		}
		accounts, _ := local.db.GetAccounts(ctx, userID)
		return views.ContactsItemsFragment(contacts, selected, filters, total, start, accounts), nil
	})
}

func (h *Handler) parseContactFilters(r *http.Request) models.ContactFilters {
	q := r.URL.Query()
	filters := models.ContactFilters{
		Query:      strings.TrimSpace(q.Get("q")),
		Source:     contactFilterParam(q["source"], contactSourceFilterValid),
		SaveTarget: contactFilterParam(q["save_target"], contactPlaceFilterValid),
		StoredIn:   contactFilterParam(q["stored_in"], contactPlaceFilterValid),
		Activity:   contactFilterParam(q["activity"], func(value string) bool { return value == "seen" || value == "none" }),
		View:       contactViewMode(q.Get("view")),
		SortBy:     strings.TrimSpace(q.Get("sort_by")),
		SortOrder:  strings.TrimSpace(q.Get("sort_order")),
		Trash:      q.Get("trash") == "1",
	}
	filters.Unresolved = !filters.Trash && q.Get("unresolved") == "1"
	filters.SortBy = normalizeContactSortBy(filters.SortBy)
	filters.SortOrder = normalizeSortOrder(filters.SortOrder)
	return filters
}

// contactFilterParam keeps the valid values of a contacts filter, given
// once with commas between them or as the parameter repeated.
func contactFilterParam(raw []string, valid func(string) bool) string {
	var kept []string
	for _, value := range models.ContactFilterValues(strings.Join(raw, ",")) {
		if valid(value) {
			kept = append(kept, value)
		}
	}
	return strings.Join(kept, ",")
}

func contactSourceFilterValid(value string) bool {
	return value == "manual" || value == "observed" || value == models.ContactOriginImported || value == "synced" || strings.HasPrefix(value, "synced:") || strings.HasPrefix(value, "book:")
}

func contactPlaceFilterValid(value string) bool {
	return value == "local" || strings.HasPrefix(value, "account:") || strings.HasPrefix(value, "book:")
}

func applyContactSortDefaults(filters models.ContactFilters, r *http.Request, settings map[string]string) models.ContactFilters {
	query := r.URL.Query()
	if !query.Has("sort_by") {
		filters.SortBy = normalizeContactSortBy(settings["contacts_list_sort_by"])
	}
	if !query.Has("sort_order") {
		filters.SortOrder = normalizeSortOrder(settings["contacts_list_sort_order"])
	}
	return filters
}

func normalizeContactSortBy(value string) string {
	if value == "name" || value == "created" || value == "last_interaction" {
		return value
	}
	return "updated"
}

func normalizeSortOrder(value string) string {
	if value == "asc" {
		return "asc"
	}
	return "desc"
}

func contactViewMode(mode string) string {
	if mode == "table" {
		return "table"
	}
	if mode == "cards" {
		return "cards"
	}
	return ""
}

func (h *Handler) handleSaveContact(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.bad_request"), http.StatusBadRequest)
		return
	}
	userID := h.userID(ctx)
	// The places come one per field, or several in one separated by commas.
	contact, err := contactFromForm(r, h.contactSaveTargets(ctx, strings.Join(r.Form["save_targets"], ",")))
	if err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusBadRequest)
		return
	}
	// A new contact lives where it was asked to, when that is a place it can
	// be saved to; an existing one keeps its home.
	if contact.ID == "" {
		if targets := h.contactSaveTargets(ctx, contact.StoredIn); len(targets) != 1 || targets[0] != contact.StoredIn {
			contact.StoredIn = "local"
		}
	} else {
		contact.StoredIn = ""
	}
	if h.contactWaitsToResolve(ctx, userID, contact.ID) {
		http.Error(w, i18n.T(r.Context(), "server.error.resolve_contact_first"), http.StatusConflict)
		return
	}
	var previous *models.Contact
	if contact.ID != "" {
		if trashed, err := h.db.ContactInTrash(ctx, userID, contact.ID); err != nil {
			http.Error(w, i18n.T(r.Context(), "server.error.save_failed"), http.StatusInternalServerError)
			return
		} else if trashed {
			http.Error(w, i18n.T(r.Context(), "server.error.restore_this_contact_from_the_trash_to"), http.StatusConflict)
			return
		}
		previous, _ = h.db.GetContact(ctx, userID, contact.ID)
	}
	syncPlaces, err := h.contactSyncPlaces(ctx, userID, contact.ID)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.save_failed"), http.StatusInternalServerError)
		return
	}
	setupRequired := contactSyncSetupRequired(contact, previous)
	if setupRequired {
		contact.GoferSyncEnabled = false
	}
	if !setupRequired {
		if err := h.preflightNewContactSyncTargets(ctx, userID, contact, previous); err != nil {
			http.Error(w, serverText(r.Context(), err.Error()), http.StatusConflict)
			return
		}
	}
	saved, err := h.db.SaveContact(ctx, userID, contact)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusBadRequest)
		return
	}
	syncQueued := false
	if !setupRequired {
		syncQueued = h.scheduleContactAccountSync(ctx, userID, saved, previous)
	}
	// A contact living on an account is written there: a new one now, and an
	// edit to one whatever Gofer Sync says. With Gofer Sync on, its sync
	// writes it there with its other places.
	if saved.StoredIn != "" && saved.StoredIn != "local" && !saved.GoferSyncEnabled {
		if _, err := h.db.EnqueueContactStoreOperation(ctx, userID, saved, saved.StoredIn); err != nil {
			log.Printf("contacts: store new contact %s: %v", saved.ID, err)
		} else {
			syncQueued = true
			h.signalContactSyncOperationWorker()
		}
	}
	// A place taken out of Gofer Sync no longer holds the contact.
	removeFailed := ""
	if previous != nil {
		if err := h.removeDroppedSyncPlaces(ctx, userID, saved.ID, saved.StoredIn, syncPlaces); err != nil {
			log.Printf("contacts: remove %s from dropped sync places: %v", saved.ID, err)
			removeFailed = contactDeleteFailureMessage(saved.ID, err)
		}
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		w.Header().Set("Content-Type", "application/json")
		response := map[string]any{
			"ok":                  true,
			"contact_id":          saved.ID,
			"location":            "/contacts?contact=" + saved.ID,
			"contact_sync_queued": syncQueued,
			"refresh_detail":      previous != nil,
			"avatar_hash":         saved.AvatarHash,
			"avatar_url":          views.ContactAvatarRenderURL(saved.AvatarURL),
		}
		if setupRequired {
			response["contact_sync_setup_url"] = "/api/contacts/" + url.PathEscape(saved.ID) + "/sync-setup"
		}
		if removeFailed != "" {
			response["contact_place_remove_failed"] = serverText(r.Context(), removeFailed)
		}
		_ = json.NewEncoder(w).Encode(response)
		return
	}
	location := "/contacts?contact=" + saved.ID
	if setupRequired {
		location += "&sync_setup=1"
	}
	http.Redirect(w, r, location, http.StatusSeeOther)
}

func contactFromForm(r *http.Request, targets []string) (models.Contact, error) {
	additionalEmails, additionalEmailLabels := contactListFields(r.Form["additional_emails"], r.Form["additional_email_labels"])
	additionalPhones, additionalPhoneLabels := contactListFields(r.Form["additional_phones"], r.Form["additional_phone_labels"])
	avatarURL, removeAvatar, err := contactAvatarFromForm(r.FormValue("avatar_action"), r.FormValue("avatar_data_url"))
	if err != nil {
		return models.Contact{}, err
	}
	contact := models.Contact{
		ID:                    strings.TrimSpace(r.URL.Query().Get("id")),
		Name:                  strings.TrimSpace(r.FormValue("name")),
		Email:                 strings.TrimSpace(r.FormValue("email")),
		EmailLabel:            contactFieldLabel(r.FormValue("email_label"), "primary"),
		AdditionalEmails:      additionalEmails,
		AdditionalEmailLabels: additionalEmailLabels,
		Phone:                 strings.TrimSpace(r.FormValue("phone")),
		PhoneLabel:            contactFieldLabel(r.FormValue("phone_label"), "primary"),
		AdditionalPhones:      additionalPhones,
		AdditionalPhoneLabels: additionalPhoneLabels,
		Organization:          strings.TrimSpace(r.FormValue("organization")),
		Title:                 strings.TrimSpace(r.FormValue("title")),
		Notes:                 strings.TrimSpace(r.FormValue("notes")),
		GoferSyncEnabled:      r.FormValue("sync_enabled") == "on",
		SaveTargets:           targets,
		// Where a new contact goes to live; the handlers check it.
		StoredIn:     strings.TrimSpace(r.FormValue("stored_in")),
		AvatarURL:    avatarURL,
		RemoveAvatar: removeAvatar,
	}
	// The email address is optional. If only an additional one is filled in,
	// it becomes the main one.
	if contact.Email == "" && len(contact.AdditionalEmails) > 0 {
		contact.Email, contact.AdditionalEmails = contact.AdditionalEmails[0], contact.AdditionalEmails[1:]
		if len(contact.AdditionalEmailLabels) > 0 {
			contact.EmailLabel, contact.AdditionalEmailLabels = contact.AdditionalEmailLabels[0], contact.AdditionalEmailLabels[1:]
		}
	}
	return contact, nil
}

func contactAvatarFromForm(action, rawDataURL string) (string, bool, error) {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "", "preserve":
		return "", false, nil
	case "remove":
		return "", true, nil
	case "replace":
	default:
		return "", false, fmt.Errorf("invalid contact avatar action")
	}

	rawDataURL = strings.TrimSpace(rawDataURL)
	comma := strings.IndexByte(rawDataURL, ',')
	if comma <= len("data:") || comma == len(rawDataURL)-1 {
		return "", false, fmt.Errorf("invalid contact avatar")
	}
	mediaHeader := rawDataURL[len("data:"):comma]
	if !strings.HasSuffix(strings.ToLower(mediaHeader), ";base64") {
		return "", false, fmt.Errorf("invalid contact avatar")
	}
	mediaType, _, err := mime.ParseMediaType(mediaHeader[:len(mediaHeader)-len(";base64")])
	if err != nil {
		return "", false, fmt.Errorf("invalid contact avatar")
	}
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	switch mediaType {
	case "image/jpeg", "image/png", "image/webp":
	default:
		return "", false, fmt.Errorf("contact avatar must be a JPEG, PNG, or WebP image")
	}
	payload := rawDataURL[comma+1:]
	if int64(base64.StdEncoding.DecodedLen(len(payload))) > contactAvatarMaxBytes {
		return "", false, fmt.Errorf("contact avatar exceeds %d MB", contactAvatarMaxBytes>>20)
	}
	data, err := base64.StdEncoding.DecodeString(payload)
	if err != nil || len(data) == 0 {
		return "", false, fmt.Errorf("invalid contact avatar")
	}
	if int64(len(data)) > contactAvatarMaxBytes {
		return "", false, fmt.Errorf("contact avatar exceeds %d MB", contactAvatarMaxBytes>>20)
	}
	detected := strings.ToLower(strings.TrimSpace(strings.SplitN(http.DetectContentType(data), ";", 2)[0]))
	if detected != mediaType {
		return "", false, fmt.Errorf("contact avatar content does not match its image type")
	}
	return "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(data), false, nil
}

func contactListValues(rawValues ...string) []string {
	values := make([]string, 0, len(rawValues))
	seen := map[string]bool{}
	for _, raw := range rawValues {
		fields := strings.FieldsFunc(raw, func(r rune) bool {
			return r == '\n' || r == '\r' || r == ','
		})
		for _, field := range fields {
			value := strings.TrimSpace(field)
			if value == "" {
				continue
			}
			key := strings.ToLower(value)
			if seen[key] {
				continue
			}
			seen[key] = true
			values = append(values, value)
		}
	}
	return values
}

func contactFieldLabel(value, fallback string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return fallback
	}
	return value
}

func contactListFields(rawValues, rawLabels []string) ([]string, []string) {
	values := make([]string, 0, len(rawValues))
	labels := make([]string, 0, len(rawValues))
	seen := map[string]bool{}
	for i, raw := range rawValues {
		fields := strings.FieldsFunc(raw, func(r rune) bool {
			return r == '\n' || r == '\r' || r == ','
		})
		for _, field := range fields {
			value := strings.TrimSpace(field)
			if value == "" {
				continue
			}
			key := strings.ToLower(value)
			if seen[key] {
				continue
			}
			seen[key] = true
			label := ""
			if i < len(rawLabels) {
				label = rawLabels[i]
			}
			values = append(values, value)
			labels = append(labels, contactFieldLabel(label, "alternate"))
		}
	}
	return values, labels
}

func (h *Handler) contactSaveTargets(ctx context.Context, raw string) []string {
	allowed := map[string]bool{"local": true}
	if accounts, err := h.db.GetAccounts(ctx, h.userID(ctx)); err == nil {
		for _, account := range accounts {
			if account.ContactSyncEnabled {
				allowed["account:"+account.ID] = true
				for _, book := range account.ContactAddressBooks {
					if book.ID != "" {
						allowed["book:"+book.ID] = true
					}
				}
			}
		}
	}

	var targets []string
	for _, target := range strings.Split(raw, ",") {
		target = strings.TrimSpace(target)
		if allowed[target] {
			targets = append(targets, target)
		}
	}
	// Nothing chosen is nothing: a contact's home says where it lives.
	return targets
}

// handleExportContacts downloads every contact as one vCard file, or, with
// ?stored_in, the contacts whose main location is that place.
func (h *Handler) handleExportContacts(w http.ResponseWriter, r *http.Request) {
	userID := h.userID(r.Context())
	place := strings.TrimSpace(r.URL.Query().Get("stored_in"))
	var contacts []models.Contact
	err := h.withUserDB(r.Context(), userID, func(db *storage.DB) error {
		var err error
		contacts, err = db.ListContactsForExport(r.Context(), userID)
		if err != nil || place == "" {
			return err
		}
		there, _, err := db.ListContactsForSelection(r.Context(), userID, models.ContactFilters{StoredIn: place}, 1<<20)
		if err != nil {
			return err
		}
		keep := make(map[string]bool, len(there))
		for _, contact := range there {
			keep[contact.ID] = true
		}
		contacts = slices.DeleteFunc(contacts, func(contact models.Contact) bool { return !keep[contact.ID] })
		return nil
	})
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_export_contacts"), http.StatusInternalServerError)
		return
	}
	serveVCard(w, r, "gofer-contacts.vcf", contacts)
}

func (h *Handler) handleExportContact(w http.ResponseWriter, r *http.Request) {
	userID := h.userID(r.Context())
	var contact *models.Contact
	err := h.withUserDB(r.Context(), userID, func(db *storage.DB) error {
		var err error
		contact, err = db.GetContact(r.Context(), userID, r.PathValue("id"))
		return err
	})
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_export_contact"), http.StatusInternalServerError)
		return
	}
	if contact == nil {
		http.NotFound(w, r)
		return
	}
	serveVCard(w, r, contactVCardFilename(*contact), []models.Contact{*contact})
}

func serveVCard(w http.ResponseWriter, r *http.Request, filename string, contacts []models.Contact) {
	data, err := renderVCard4(contacts)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_render_vcard"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/vcard; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (h *Handler) handleImportContacts(w http.ResponseWriter, r *http.Request) {
	// Read the owner only once the form is in: an oversized upload is
	// refused before anything else.
	owner := func(ctx context.Context) string { return h.userID(ctx) }
	store := contactImportStore{
		accepted: func(ctx context.Context, place string) (bool, error) {
			targets := h.contactSaveTargets(ctx, place)
			return len(targets) == 1 && targets[0] == place, nil
		},
		storedIn: func(ctx context.Context, email, place string) (bool, error) {
			return h.db.ContactStoredIn(ctx, owner(ctx), email, place)
		},
		run: func(ctx context.Context, work func(context.Context) error) error { return work(ctx) },
		save: func(ctx context.Context, contact models.Contact, request contactImportRequest) (contactImportSaved, error) {
			var result contactImportSaved
			owner := owner(ctx)
			// Only a contact already in the store place is the same contact;
			// one with the address elsewhere is another, left alone.
			inPlace, err := h.db.ContactInPlace(ctx, owner, contact.Email, request.storeIn)
			if err != nil {
				return result, err
			}
			result.existed = inPlace != ""
			if result.existed && request.skipExisting {
				return result, nil
			}
			var previous *models.Contact
			if inPlace != "" {
				if previous, err = h.db.GetContact(ctx, owner, inPlace); err != nil {
					return result, err
				}
				contact.ID = inPlace
			}
			contact = importedContact(contact, previous, request)
			saved, err := h.db.SaveContact(ctx, owner, contact)
			if err != nil {
				return result, err
			}
			result.saved = true
			if contactImportNeedsStore(saved, request) {
				result.operation, err = h.db.EnqueueContactStoreOperation(ctx, owner, saved, request.storeIn)
			} else if h.contactNeedsAccountSync(ctx, owner, saved, previous) {
				result.operation, err = h.db.EnqueueContactSyncOperation(ctx, owner, saved, previous)
			}
			return result, err
		},
		deliver: func(ctx context.Context) bool {
			ops, err := h.db.ClaimContactSyncOperations(ctx, 1, 5*time.Minute)
			if err != nil || len(ops) == 0 {
				return false
			}
			h.processContactSyncOperation(ctx, ops[0])
			return true
		},
		progress: func(ctx context.Context, ids []string) (storage.ContactOperationProgress, error) {
			return h.db.ContactOperationProgress(ctx, owner(ctx), ids)
		},
		fail: func(w http.ResponseWriter, r *http.Request, _ error) {
			http.Error(w, i18n.T(r.Context(), "server.error.failed_to_import_contacts"), http.StatusInternalServerError)
		},
	}
	request, ok := readContactImport(w, r, store)
	if !ok {
		return
	}
	if request.preview {
		previewContactImport(w, r, request, store)
		return
	}
	runContactImport(w, r, request, store)
	// Writes that failed once are tried again by the worker.
	h.signalContactSyncOperationWorker()
}

func (h *Handler) handleUnifyContact(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID := h.userID(ctx)
	contactID := strings.TrimSpace(r.PathValue("id"))
	if contactID == "" {
		http.NotFound(w, r)
		return
	}
	previous, _ := h.db.GetContact(ctx, userID, contactID)
	if previous == nil {
		http.NotFound(w, r)
		return
	}
	contact := *previous
	contact.ID = contactID
	if len(contact.SaveTargets) == 0 {
		contact.SaveTargets = []string{"local"}
	}
	saved, err := h.db.SaveContact(ctx, userID, contact)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_unify_contact"), http.StatusBadRequest)
		return
	}
	syncQueued := h.scheduleContactAccountSync(ctx, userID, saved, previous)
	location := "/contacts?contact=" + url.QueryEscape(saved.ID)
	if syncQueued {
		location += "&sync=queued"
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                  true,
			"action":              "unify",
			"contact_id":          saved.ID,
			"location":            location,
			"contact_sync_queued": syncQueued,
			"refresh_detail":      true,
		})
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", location)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, location, http.StatusSeeOther)
}

// contactSyncDeleteError is a contact's address book refusing its deletion.
type contactSyncDeleteError struct{ err error }

func (e contactSyncDeleteError) Error() string { return e.err.Error() }
func (e contactSyncDeleteError) Unwrap() error { return e.err }

// deleteContact deletes a contact of the user for good, in the Trash or not:
// first from the address books it syncs with, then from Gofer. It gives
// sql.ErrNoRows for a contact the user doesn't have, and
// contactSyncDeleteError when an address book refuses.
func (h *Handler) deleteContact(ctx context.Context, userID, id string) error {
	contact, err := h.db.GetContactIncludingTrash(ctx, userID, id)
	if err != nil {
		return err
	}
	if contact == nil {
		return sql.ErrNoRows
	}
	if err := h.deleteContactFromAccounts(ctx, userID, *contact); err != nil {
		return contactSyncDeleteError{err}
	}
	settings := h.db.GetContactSettings(ctx, userID)
	return h.db.DeleteContact(ctx, userID, id, settings.PreventRecreateDeleted)
}

func (h *Handler) handleContactSearch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	h.ensureContactsBackfilled(ctx)
	userID := h.userID(ctx)
	var contacts []models.Contact
	err := h.withUserDB(ctx, userID, func(db *storage.DB) error {
		var err error
		contacts, err = db.SearchContacts(ctx, userID, r.URL.Query().Get("q"), 12)
		return err
	})
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"error": i18n.T(r.Context(), "server.msg.search_failed")})
		return
	}
	type result struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Email string `json:"email"`
		Value string `json:"value"`
	}
	items := make([]result, 0, len(contacts))
	for _, c := range contacts {
		items = append(items, result{ID: c.ID, Name: c.Name, Email: c.Email, Value: message.FormatAddress(c.Name, c.Email)})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"results": items})
}

// emailResizeScript reports the body's content height to the parent. It
// measures the content itself rather than the document, whose scroll height
// never drops below the iframe's current height: once a narrow layout made the
// frame tall, it could never shrink back and left a long blank gap. It measures
// again whenever the page or its content changes size, including when a
// collapsed thread message opens and its body is laid out for the first time.
// It sends its width too, so the page knows the width the height is for
// without measuring the frame, which laid the page out for every report.
// Readiness is sent separately, even when the layout has no usable size.
//
// Some emails size themselves to the frame, with height:100% on a table or
// min-height:100vh, so a taller frame makes their content taller too, and
// every report asked for 16px more without end. When the frame grows and the
// content's end keeps the same distance from the frame's bottom, the content
// is following the frame: the script goes back to the height before that step
// and asks for no more while the distance holds. Content that moves on its
// own, such as an image that loads, changes the distance and is measured as
// usual again. The hold lasts across width changes, so dragging the reader
// wider or narrower doesn't add a step for each width, and a reload starts
// with the frame's last height and settles on it, so switching the message's
// colors doesn't add one either.
func emailResizeScript(emailID string) []byte {
	return []byte(fmt.Sprintf(`<script>(function(){var id=%q,requestId=new URLSearchParams(window.location.search).get('body_request'),last=-1,sent=-1,pf=-1,pg=0,hold=null;parent.postMessage({type:'emailBodyReady',emailId:id,requestId:requestId},'*');function r(){var b=document.body;if(!b)return;var rg=document.createRange();rg.selectNodeContents(b);var cs=getComputedStyle(b);var end=Math.ceil(rg.getBoundingClientRect().bottom+(window.scrollY||0)+(parseFloat(cs.paddingBottom)||0)+(parseFloat(cs.borderBottomWidth)||0)+(parseFloat(cs.marginBottom)||0));var w=window.innerWidth,f=window.innerHeight;var viewport=document.compatMode==="BackCompat"?b:document.documentElement;var ch=viewport.clientHeight;var scrollbar=ch>0?Math.max(0,f-ch):0;var g=f-end,h=end+16+scrollbar;if(!isFinite(w)||w<=0||!isFinite(f)||f<=0||!isFinite(h)||h<=0)return;if(pf>0&&f-pf>1&&Math.abs(g-pg)<=1){hold=g;h=pf}else if(hold!==null&&Math.abs(g-hold)>1)hold=null;else if(hold!==null&&h>sent)h=sent;pf=f;pg=g;var k=h+'x'+w;if(k===last)return;last=k;sent=h;parent.postMessage({type:'emailBodyResize',emailId:id,requestId:requestId,height:h,width:w},'*')}requestAnimationFrame(function(){requestAnimationFrame(r)});window.addEventListener('load',r);window.addEventListener('resize',r);window.addEventListener('pageshow',function(e){if(e.persisted){last=-1;r()}});document.addEventListener('visibilitychange',function(){if(!document.hidden){last=-1;r()}});document.querySelectorAll('img').forEach(function(i){i.onload=r});if(document.fonts&&document.fonts.ready)document.fonts.ready.then(r);if(typeof MutationObserver!=='undefined'){new MutationObserver(function(){setTimeout(r,0)}).observe(document.body,{childList:true,subtree:true,attributes:true})}if(typeof ResizeObserver!=='undefined'){var ro=new ResizeObserver(function(){r()});ro.observe(document.documentElement);ro.observe(document.body)}setTimeout(r,300)})();</script>`, emailID))
}

func remoteImagesDetectScript(emailID string) []byte {
	return []byte(fmt.Sprintf(`<script>(function(){var id=%q;if(document.querySelector('[data-remote-src],[data-gofer-remote]')){parent.postMessage({type:'remoteContentBlocked',emailId:id},'*')}})();</script>`, emailID))
}

// remoteContentShownScript tells the page that the message shows its remote
// content without asking, so its menu offers to block the sender.
func remoteContentShownScript(emailID string) []byte {
	return []byte(fmt.Sprintf(`<script>parent.postMessage({type:'remoteContentShown',emailId:%q},'*')</script>`, emailID))
}

// bodyRemoteContent shows or hides the remote content of a message's body,
// and returns the script that tells the page about it, nil when there is
// nothing to tell. shown is whether the content shows now, and always whether
// it does so without asking.
func (h *Handler) bodyRemoteContent(ctx context.Context, body []byte, owner string, messageID int64, shown, always bool) ([]byte, []byte) {
	id := strconv.FormatInt(messageID, 10)
	if !shown {
		return message.HideSavedRemoteContent(body), remoteImagesDetectScript(id)
	}
	var script []byte
	if always && message.HasRemoteContent(body) {
		script = remoteContentShownScript(id)
	}
	return message.RestoreRemoteContent(body, h.remoteContentLinks(ctx, owner, messageID)), script
}

// emailExternalLinksScript opens links, and image map areas, in a new tab: a
// link opened in the message's frame would show the page it leads to there,
// inside Gofer. A link to one of the
// message's own files is handed to Gofer's page instead, which downloads it:
// browsers refuse downloads started inside the sandboxed frame, and a new tab
// would be left blank.
func emailExternalLinksScript() []byte {
	return []byte(`<script>(function(){function ownFile(link){try{var u=new URL(link.href);return u.host===location.host&&u.pathname.indexOf('/api/message-file/')===0}catch(e){return false}}function secureLink(link){if(!link)return;var href=(link.getAttribute('href')||'').trim();if(!href||href.charAt(0)==='#'||/^(?:javascript|data):/i.test(href))return;link.setAttribute('target','_blank');if(link.relList){link.relList.add('noopener','noreferrer')}else{link.setAttribute('rel','noopener noreferrer')}}document.querySelectorAll('a[href],area[href]').forEach(secureLink);document.addEventListener('click',function(event){var target=event.target;var link=target&&target.closest?target.closest('a[href],area[href]'):null;if(link&&ownFile(link)){event.preventDefault();parent.postMessage({type:'emailOpenFile',href:link.href},'*');return}secureLink(link)},true)})();</script>`)
}

func (h *Handler) handleEmailBody(w http.ResponseWriter, r *http.Request) {
	emailID := r.PathValue("id")
	if emailID == "" {
		http.NotFound(w, r)
		return
	}

	ctx := r.Context()

	msgID, err := strconv.ParseInt(emailID, 10, 64)
	if err != nil || msgID <= 0 {
		http.NotFound(w, r)
		return
	}
	userID := h.userID(ctx)
	storageInfo, err := h.db.GetMessageStorageInfoForUser(ctx, msgID, userID)
	if err != nil || storageInfo == nil {
		http.NotFound(w, r)
		return
	}

	theme := r.URL.Query().Get("theme")
	bg := r.URL.Query().Get("bg")
	fg := r.URL.Query().Get("fg")
	link := r.URL.Query().Get("link")
	mode := r.URL.Query().Get("mode")
	original := mode == "original"
	textOnly := mode == "text"
	loadRemote := !textOnly && r.URL.Query().Get("remote") == "true"
	var body []byte
	// A failed download is kept so that, when nothing is saved either, the
	// reading pane is told why. A bare 404 would leave it waiting for a body
	// that never reports its height.
	var fetchErr error
	var fetchAccountID string
	// Set once the message itself was obtained, so that text that can't be
	// read is not blamed on the download.
	var parsedNow bool
	if msgID > 0 && !h.db.IsBodyFetchedInternal(ctx, msgID) {
		info, err := h.db.GetMessageFetchInfoForUser(ctx, msgID, userID)
		if err == nil && info != nil {
			fetchAccountID = info.AccountID
			parsed, err := h.fetchParsedBody(message.WithDownloadLimit(ctx, message.AutoDownloadMaxBytes), msgID, info.AccountID)
			var tooLarge *message.TooLargeError
			if errors.As(err, &tooLarge) {
				h.writeEmailBodyError(w, ctx, userID, emailID, info.AccountID, err)
				return
			}
			if err != nil {
				fetchErr = err
			} else if parsed != nil {
				parsedNow = true
				if textOnly {
					body = message.TextForReading(parsed.TextBody, parsed.HTMLBody)
				} else if original {
					body = originalBodyFromParsedMessage(parsed.ParsedMessage, msgID)
				} else {
					body = bodyFromParsedMessage(parsed.ParsedMessage, msgID)
				}
				if body == nil && parsed.Unreadable() == nil {
					// A message without text, such as one that is only a file,
					// opens empty.
					body = []byte{}
				}
				h.persistParsedBodyAsync(msgID, info.AccountID, parsed)
			}
		}
	}

	if body == nil {
		var err error
		if original && msgID > 0 {
			body, err = h.originalBodyFromStoredMessage(ctx, emailID, msgID, userID)
		}
		if err == nil && body == nil {
			if textOnly {
				body, err = h.db.GetEmailTextViewForUser(ctx, emailID, userID)
			} else {
				body, err = h.db.GetEmailBodyForUser(ctx, emailID, userID)
			}
		}
		if err != nil || body == nil {
			switch {
			case fetchErr != nil:
				err = fetchErr
			case err == nil && parsedNow:
				err = errMessageBodyUnreadable
			case err == nil:
				err = errors.New("message body is not saved yet")
			}
			h.writeEmailBodyError(w, ctx, userID, emailID, fetchAccountID, err)
			return
		}
	}

	alwaysRemote := !textOnly && h.db.ShowsRemoteContentForUser(ctx, msgID, userID)

	h.messageOpened(ctx, userID, msgID)

	var remoteScript []byte
	if !textOnly {
		body, remoteScript = h.bodyRemoteContent(ctx, body, userID, msgID, loadRemote || alwaysRemote, alwaysRemote)
	}
	body = message.MarkThreadQuote(body, threadQuoteSources(ctx, h.db, emailID, userID))
	if !textOnly {
		body = h.signMessageFileLinks(r.Context(), body, userID, msgID)
	}

	nonce := setEmailBodyDocumentHeaders(w)
	doc := buildBodyDocument(r.Context(), body, emailResizeScript(emailID), theme, bg, fg, link, original, emailBodyTextSize(r), nonce)
	if !textOnly {
		doc = append(doc, scriptWithNonce(remoteScript, nonce)...)
	}
	if emailBodyPrinting(r) {
		doc = h.printBodyDocument(ctx, w, userID, emailID, doc, nonce)
	}
	w.Write(doc)
}

// emailCSSColorPattern matches the theme colors the reader sends: hex, or
// rgb()/rgba() with plain numbers. The value is written into the body
// document's <style> and <script>, so nothing else may pass.
var emailCSSColorPattern = regexp.MustCompile(`^(?:#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{6})|rgba?\(\s*\d{1,3}\s*,\s*\d{1,3}\s*,\s*\d{1,3}\s*(?:,\s*(?:\d*\.)?\d+\s*)?\))$`)

func safeEmailCSSColor(value, fallback string) string {
	value = strings.TrimSpace(value)
	if !emailCSSColorPattern.MatchString(value) {
		return fallback
	}
	return value
}

// emailBodyDocumentPolicy sandboxes a message body document the same way as
// the reader's iframe, also when it is opened directly in a tab, so neither
// the sender's HTML nor anything in the request runs with the reader's session.
// Only the reader's own scripts carry the response's nonce, so nothing the
// sender wrote runs at all. Content loads only from Gofer and embedded data:
// remote content the reader allows comes through Gofer too, so the page never
// contacts the sender's servers.
func emailBodyDocumentPolicy(nonce string) string {
	return "sandbox allow-scripts allow-popups allow-popups-to-escape-sandbox; default-src 'none'" +
		"; script-src 'nonce-" + nonce + "'" +
		"; style-src 'unsafe-inline'" +
		"; img-src 'self' data:" +
		"; font-src 'self' data:" +
		"; media-src 'self' data:" +
		"; form-action 'none'; base-uri 'none'; frame-ancestors 'self'"
}

// setEmailBodyDocumentHeaders starts a body document response and returns the
// nonce its own scripts must carry.
func setEmailBodyDocumentHeaders(w http.ResponseWriter) string {
	nonce := cryptorand.Text()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", emailBodyDocumentPolicy(nonce))
	return nonce
}

// scriptWithNonce lets one of the reader's own scripts run under the body
// document's policy. It is never applied to message content.
func scriptWithNonce(script []byte, nonce string) []byte {
	return bytes.ReplaceAll(script, []byte("<script>"), []byte(`<script nonce="`+nonce+`">`))
}

func buildDarkModeScript(bgColor, fgColor string) []byte {
	return []byte(fmt.Sprintf(`<script>(function(){
var db=%q,df=%q;
function p(s){if(!s)return null;s=String(s).trim().toLowerCase();if(s==="transparent")return null;var h=s.match(/^#([0-9a-f]{3}|[0-9a-f]{6})$/);if(h){var x=h[1];if(x.length===3)x=x[0]+x[0]+x[1]+x[1]+x[2]+x[2];return[parseInt(x.slice(0,2),16),parseInt(x.slice(2,4),16),parseInt(x.slice(4,6),16)]}var m=s.match(/rgba?\(([^)]+)\)/);if(!m)return null;var a=m[1].split(",");if(a.length<3)return null;if(a.length>3&&parseFloat(a[3])===0)return null;return[Math.round(parseFloat(a[0])),Math.round(parseFloat(a[1])),Math.round(parseFloat(a[2]))]}
function cl(s){var out=[],re=/#(?:[0-9a-f]{3}|[0-9a-f]{6})\b|rgba?\([^)]+\)/ig,m;while((m=re.exec(String(s||"")))!==null){var c=p(m[0]);if(c)out.push(c)}return out}
function av(a){if(!a.length)return null;var r=0,g=0,b=0;for(var i=0;i<a.length;i++){r+=a[i][0];g+=a[i][1];b+=a[i][2]}return[Math.round(r/a.length),Math.round(g/a.length),Math.round(b/a.length)]}
function lu(c){if(!c)return-1;var r=c[0]/255,g=c[1]/255,b=c[2]/255;
r=r<=.03928?r/12.92:Math.pow((r+.055)/1.055,2.4);
g=g<=.03928?g/12.92:Math.pow((g+.055)/1.055,2.4);
b=b<=.03928?b/12.92:Math.pow((b+.055)/1.055,2.4);
return .2126*r+.7152*g+.0722*b}
function sa(c){if(!c)return 0;var mx=Math.max(c[0],c[1],c[2]),mn=Math.min(c[0],c[1],c[2]);return mx===0?0:(mx-mn)/mx}
function cr(a,b){var la=lu(a),lb=lu(b),hi=Math.max(la,lb),lo=Math.min(la,lb);return(hi+.05)/(lo+.05)}
function eb(el){var cur=el;while(cur&&cur.nodeType===1){var c=p(getComputedStyle(cur).backgroundColor);if(c)return c;cur=cur.parentElement}return p(db)}
function ds(a,b){return a&&b?Math.max(Math.abs(a[0]-b[0]),Math.abs(a[1]-b[1]),Math.abs(a[2]-b[2])):999}
function mx(a,b,t){return[Math.round(a[0]*(1-t)+b[0]*t),Math.round(a[1]*(1-t)+b[1]*t),Math.round(a[2]*(1-t)+b[2]*t)]}
function rg(c){return"rgb("+c[0]+", "+c[1]+", "+c[2]+")"}
function ra(c,a){return"rgba("+c[0]+", "+c[1]+", "+c[2]+", "+a+")"}
function sb(s){var m=s&&String(s).match(/background(?:-color)?\s*:\s*([^;]+)/i);return m?m[1]:null}
function rb(){try{for(var i=0;i<document.styleSheets.length;i++){var rs=document.styleSheets[i].cssRules;if(!rs)continue;for(var j=0;j<rs.length;j++){var r=rs[j];if(!r.selectorText||!r.style)continue;var ss=String(r.selectorText).split(","),body=false;for(var k=0;k<ss.length;k++){if(ss[k].trim()==="body"){body=true;break}}if(!body)continue;var c=p(r.style.backgroundColor)||av(cl(r.style.background));if(c&&ds(c,base)>3)return c}}}catch(_){}return null}
function bw(v){var n=parseFloat(v);return isNaN(n)?0:n}
function hb(cs){return(bw(cs.borderTopWidth)>0&&cs.borderTopStyle!=="none"&&cs.borderTopStyle!=="hidden")||(bw(cs.borderRightWidth)>0&&cs.borderRightStyle!=="none"&&cs.borderRightStyle!=="hidden")||(bw(cs.borderBottomWidth)>0&&cs.borderBottomStyle!=="none"&&cs.borderBottomStyle!=="hidden")||(bw(cs.borderLeftWidth)>0&&cs.borderLeftStyle!=="none"&&cs.borderLeftStyle!=="hidden")}
var de=document.documentElement,bd=document.body,base=p(db)||[20,20,20],canvas=null;
function mb(c){if(!c)return db;if(canvas&&ds(c,canvas)<=3)return db;var shade=(255-Math.min(c[0],c[1],c[2]))/255,t=.045+Math.min(.16,shade*.85);if(sa(c)>.18)t=Math.max(t,.14);return rg(mx(base,c,t))}
function ml(c){if(c&&sa(c)>.16&&lu(c)>.35)return rg(mx(base,c,.30));return"rgba(255,255,255,0.22)"}
if(bd)canvas=p(bd.getAttribute("bgcolor"))||p(sb(bd.getAttribute("style")))||rb();
de.style.setProperty("background-color",db,"important");de.style.setProperty("color",df,"important");
if(bd){bd.style.setProperty("background-color",db,"important");bd.style.setProperty("color",df,"important")}
var bgEls=document.querySelectorAll("[bgcolor]");
for(var i=0;i<bgEls.length;i++){var ics=getComputedStyle(bgEls[i]),c=p(bgEls[i].getAttribute("bgcolor"))||p(ics.backgroundColor);if(c&&lu(c)>0.4){bgEls[i].removeAttribute("bgcolor");bgEls[i].style.setProperty("background-color",mb(c),"important")}}
var els=document.querySelectorAll("*");
for(var i=0;i<els.length;i++){
var el=els[i],t=el.tagName;
if(t==="IMG"||t==="VIDEO"||t==="SVG"||t==="CANVAS"||t==="STYLE"||t==="SCRIPT")continue;
var cs=getComputedStyle(el);
var gi=av(cl(cs.backgroundImage));
if(gi&&lu(gi)>0.4){el.style.setProperty("background-image","none","important");el.style.setProperty("background-color",mb(gi),"important")}
var bc=p(cs.backgroundColor);
if(bc&&lu(bc)>0.4)el.style.setProperty("background-color",mb(bc),"important");
var nbg=eb(el);
var fc=p(cs.color);
if(fc&&nbg&&cr(fc,nbg)<4.5){
el.style.setProperty("color",df,"important");
if(nbg&&cr(p(getComputedStyle(el).color),nbg)<4.5)el.style.setProperty("color","rgba(255,255,255,0.95)","important");
}
if(hb(cs)){var bdc=p(cs.borderTopColor)||p(cs.borderRightColor)||p(cs.borderBottomColor)||p(cs.borderLeftColor);if(bdc&&lu(bdc)>0.45&&sa(bdc)>.16){el.style.setProperty("border-color",ml(bdc),"important")}else if(!bdc||!nbg||cr(bdc,nbg)<2.2||lu(bdc)>0.55)el.style.setProperty("border-color","rgba(255,255,255,0.22)","important")}
var oc=p(cs.outlineColor);
if(oc&&bw(cs.outlineWidth)>0&&(!nbg||cr(oc,nbg)<2.2||lu(oc)>0.55))el.style.setProperty("outline-color","rgba(255,255,255,0.22)","important");
}
})();</script>`, bgColor, fgColor))
}

func buildLightModeScript(bgColor, fgColor, linkColor string) []byte {
	return []byte(fmt.Sprintf(`<script>(function(){
var pb=%q,pf=%q,pl=%q;
function p(s){if(!s)return null;s=String(s).trim().toLowerCase();if(s==="transparent")return null;var h=s.match(/^#([0-9a-f]{3}|[0-9a-f]{6})$/);if(h){var x=h[1];if(x.length===3)x=x[0]+x[0]+x[1]+x[1]+x[2]+x[2];return[parseInt(x.slice(0,2),16),parseInt(x.slice(2,4),16),parseInt(x.slice(4,6),16)]}var m=s.match(/rgba?\(([^)]+)\)/);if(!m)return null;var a=m[1].split(",");if(a.length<3)return null;if(a.length>3&&parseFloat(a[3])===0)return null;return[Math.round(parseFloat(a[0])),Math.round(parseFloat(a[1])),Math.round(parseFloat(a[2]))]}
function cl(s){var out=[],re=/#(?:[0-9a-f]{3}|[0-9a-f]{6})\b|rgba?\([^)]+\)/ig,m;while((m=re.exec(String(s||"")))!==null){var c=p(m[0]);if(c)out.push(c)}return out}
function av(a){if(!a.length)return null;var r=0,g=0,b=0;for(var i=0;i<a.length;i++){r+=a[i][0];g+=a[i][1];b+=a[i][2]}return[Math.round(r/a.length),Math.round(g/a.length),Math.round(b/a.length)]}
function lu(c){if(!c)return-1;var r=c[0]/255,g=c[1]/255,b=c[2]/255;r=r<=.03928?r/12.92:Math.pow((r+.055)/1.055,2.4);g=g<=.03928?g/12.92:Math.pow((g+.055)/1.055,2.4);b=b<=.03928?b/12.92:Math.pow((b+.055)/1.055,2.4);return .2126*r+.7152*g+.0722*b}
function sa(c){if(!c)return 0;var mx=Math.max(c[0],c[1],c[2]),mn=Math.min(c[0],c[1],c[2]);return mx===0?0:(mx-mn)/mx}
function cr(a,b){var la=lu(a),lb=lu(b),hi=Math.max(la,lb),lo=Math.min(la,lb);return(hi+.05)/(lo+.05)}
function ds(a,b){return a&&b?Math.max(Math.abs(a[0]-b[0]),Math.abs(a[1]-b[1]),Math.abs(a[2]-b[2])):999}
function mx(a,b,t){return[Math.round(a[0]*(1-t)+b[0]*t),Math.round(a[1]*(1-t)+b[1]*t),Math.round(a[2]*(1-t)+b[2]*t)]}
function rg(c){return"rgb("+c[0]+", "+c[1]+", "+c[2]+")"}
function ra(c,a){return"rgba("+c[0]+", "+c[1]+", "+c[2]+", "+a+")"}
function sb(s){var m=s&&String(s).match(/background(?:-color)?\s*:\s*([^;]+)/i);return m?m[1]:null}
function bw(v){var n=parseFloat(v);return isNaN(n)?0:n}
function hb(cs){return(bw(cs.borderTopWidth)>0&&cs.borderTopStyle!=="none"&&cs.borderTopStyle!=="hidden")||(bw(cs.borderRightWidth)>0&&cs.borderRightStyle!=="none"&&cs.borderRightStyle!=="hidden")||(bw(cs.borderBottomWidth)>0&&cs.borderBottomStyle!=="none"&&cs.borderBottomStyle!=="hidden")||(bw(cs.borderLeftWidth)>0&&cs.borderLeftStyle!=="none"&&cs.borderLeftStyle!=="hidden")}
function eb(el){var cur=el;while(cur&&cur.nodeType===1){var c=p(getComputedStyle(cur).backgroundColor);if(c)return c;cur=cur.parentElement}return p(pb)}
var de=document.documentElement,bd=document.body,base=p(pb)||[248,242,230],fg=p(pf)||[44,36,24],canvas=null;
function light(c){return c&&lu(c)>.82}
function dark(c){return c&&lu(c)<.28}
function cb(c){if(!c)return pb;if(ds(c,base)<=3||(canvas&&ds(c,canvas)<=3))return pb;if(sa(c)<.08){var nt=.07+Math.min(.14,Math.abs(lu(base)-lu(c))*.42);return rg(mx(base,fg,nt))}if(light(c)){return rg(mx(base,c,.22))}var t=.08+Math.min(.16,(sa(c)*.35)+Math.max(0,.50-lu(c))*.18);return rg(mx(base,c,t))}
function cf(c,bg){if(!c)return pf;if(sa(c)>.16)return rg(c);var l=lu(c),t=l<.22?.98:l<.38?.84:l<.55?.68:.52;var out=mx(base,fg,t);if(bg&&cr(out,bg)<4.5)out=fg;return rg(out)}
function bdcol(c,bg){if(c&&sa(c)>.16&&lu(c)<.42)return rg(mx(base,c,.24));return bg&&cr(c,bg)>=2.2?rg(c):ra(fg,.20)}
function rb(){try{for(var i=0;i<document.styleSheets.length;i++){var rs=document.styleSheets[i].cssRules;if(!rs)continue;for(var j=0;j<rs.length;j++){var r=rs[j];if(!r.selectorText||!r.style)continue;var ss=String(r.selectorText).split(","),body=false;for(var k=0;k<ss.length;k++){if(ss[k].trim()==="body"){body=true;break}}if(!body)continue;var c=p(r.style.backgroundColor)||av(cl(r.style.background));if(c&&ds(c,base)>3)return c}}}catch(_){}return null}
if(bd)canvas=p(bd.getAttribute("bgcolor"))||p(sb(bd.getAttribute("style")))||rb();
de.style.setProperty("background-color",pb,"important");de.style.setProperty("color",pf,"important");
if(bd){bd.style.setProperty("background-color",pb,"important");bd.style.setProperty("color",pf,"important")}
var bgEls=document.querySelectorAll("[bgcolor]");
for(var i=0;i<bgEls.length;i++){var c=p(bgEls[i].getAttribute("bgcolor"))||p(getComputedStyle(bgEls[i]).backgroundColor);if(c&&ds(c,base)>3){bgEls[i].removeAttribute("bgcolor");bgEls[i].style.setProperty("background-color",cb(c),"important")}}
var els=document.querySelectorAll("*");
for(var i=0;i<els.length;i++){
var el=els[i],t=el.tagName;
if(t==="IMG"||t==="VIDEO"||t==="SVG"||t==="CANVAS"||t==="STYLE"||t==="SCRIPT")continue;
var cs=getComputedStyle(el),gi=av(cl(cs.backgroundImage));
if(gi&&ds(gi,base)>3){el.style.setProperty("background-image","none","important");el.style.setProperty("background-color",cb(gi),"important")}
var bc=p(cs.backgroundColor);
if(bc&&ds(bc,base)>3)el.style.setProperty("background-color",cb(bc),"important");
var nbg=eb(el),fc=p(cs.color);
if(el.tagName==="A")el.style.setProperty("color",pl,"important");
else if(fc&&sa(fc)<.08)el.style.setProperty("color",cf(fc,nbg),"important");
else if(fc&&nbg&&cr(fc,nbg)<4.5){el.style.setProperty("color",pf,"important");if(cr(p(getComputedStyle(el).color),nbg)<4.5)el.style.setProperty("color",rg(fg),"important")}
if(hb(cs)){var bdc=p(cs.borderTopColor)||p(cs.borderRightColor)||p(cs.borderBottomColor)||p(cs.borderLeftColor);if(!bdc||!nbg||cr(bdc,nbg)<2.2||dark(bdc)||light(bdc))el.style.setProperty("border-color",bdcol(bdc,nbg),"important")}
var oc=p(cs.outlineColor);if(oc&&bw(cs.outlineWidth)>0&&(!nbg||cr(oc,nbg)<2.2||dark(oc)||light(oc)))el.style.setProperty("outline-color",ra(fg,.22),"important");
}
})();</script>`, bgColor, fgColor, linkColor))
}

const narrowEmailBodyTextSize = 16

// emailBodyTextSize returns the base text size, in pixels, for a message body document.
// Small screens ask for larger text with text=large; message HTML that sets its own
// sizes keeps them.
func emailBodyTextSize(r *http.Request) int {
	if r.URL.Query().Get("text") == "large" {
		return narrowEmailBodyTextSize
	}
	return 14
}

// emailBodyAlmostStandardsDoctype puts a full email without a doctype in
// almost standards mode rather than full standards mode. Both drop the quirks
// mode percentage heights, but full standards mode also leaves a gap under
// images in table cells, which splits the image slices of older newsletters,
// the kind of mail most likely to have no doctype.
const emailBodyAlmostStandardsDoctype = `<!DOCTYPE html PUBLIC "-//W3C//DTD HTML 4.01 Transitional//EN" "http://www.w3.org/TR/html4/loose.dtd">`

func buildBodyDocument(ctx context.Context, body []byte, resizeScript []byte, theme string, bgColor string, fgColor string, linkColor string, original bool, textSize int, nonce string) []byte {
	nonced := func(script []byte) string { return string(scriptWithNonce(script, nonce)) }
	s := string(body)
	// A message that only carries a calendar file has a saved English body.
	if strings.Contains(s, ">"+i18n.CalendarOnlyBody+"<") {
		s = strings.Replace(s, ">"+i18n.CalendarOnlyBody+"<", ">"+template.HTMLEscapeString(i18n.T(ctx, "mail.calendar_only_body"))+"<", 1)
	}
	lower := lowerASCII(s)
	if strings.Contains(lower, "<html") && !hasLeadingHTMLDoctype(s) {
		// Full email documents often omit a doctype. Without one, browsers use
		// quirks mode, where percentage heights on nested elements can resolve
		// against the viewport and make the iframe resize itself repeatedly.
		// Fragments already receive a standards doctype in the wrapper below.
		s = emailBodyAlmostStandardsDoctype + s
		lower = lowerASCII(s)
	}
	isDark := theme == "dark"
	// Mobile uses a bounded iframe. Desktop measures its content height.
	overflowY := "hidden"
	if textSize == narrowEmailBodyTextSize {
		overflowY = "auto"
	}
	layout := `html{overflow-x:auto!important;overflow-y:` + overflowY + `!important}body{overflow:visible!important}`
	if !original {
		// Tables and pictures wider than the pane shrink to it, less the 8px a
		// message has on each side. The limit is the pane, not the parent: a
		// percentage would also count toward column widths and squeeze a
		// picture beside long text, in panes with room for both. Whatever
		// can't shrink scrolls sideways.
		layout += `
:where(table[width]:not([width$="%"])){max-width:calc(100vw - 16px)}
:where(img[width]:not([height])){max-width:calc(100vw - 16px)}
:where(img[data-remote-src][alt]){max-width:100%;white-space:normal;overflow-wrap:anywhere}
`
	}
	injection := "<style>@media screen{" + layout + "}</style>" +
		nonced(emailExternalLinksScript()) + nonced(emailQuoteScript(ctx)) + nonced(resizeScript)

	if original {
		if strings.Contains(lower, "<html") {
			if idx := strings.LastIndex(lower, "</body>"); idx != -1 {
				return []byte(s[:idx] + injection + s[idx:])
			}
			return []byte(s + injection)
		}
		return []byte("<!DOCTYPE html><html><head><meta charset=\"utf-8\"></head><body>" + s + injection + "</body></html>")
	}

	fallbackBg := "#f8f2e6"
	fallbackFg := "#2c2418"
	fallbackLink := "#1a0dab"
	scheme := "light"
	if isDark {
		fallbackBg = "#2a2520"
		fallbackFg = "#d8ccb4"
		fallbackLink = "#d49040"
		scheme = "dark"
	}
	bgColor = safeEmailCSSColor(bgColor, fallbackBg)
	fgColor = safeEmailCSSColor(fgColor, fallbackFg)
	linkColor = safeEmailCSSColor(linkColor, fallbackLink)
	baseStyles := "<style>" +
		":root{color-scheme:" + scheme + ";background:" + bgColor + ";color:" + fgColor + "}" +
		"html{overflow:hidden;background:" + bgColor + " !important;color:" + fgColor + "}" +
		"body{overflow:hidden;background:" + bgColor + " !important;color:" + fgColor + "}" +
		"body[bgcolor]{background-color:" + bgColor + " !important}" +
		"a{color:" + linkColor + "}" +
		"</style>"

	if strings.Contains(lower, "<html") {
		if headIdx := strings.LastIndex(lower, "</head>"); headIdx != -1 {
			s = s[:headIdx] + baseStyles + s[headIdx:]
		} else if bodyIdx := strings.Index(lower, "<body"); bodyIdx != -1 {
			insertIdx := bodyIdx
			if closeIdx := strings.Index(lower[bodyIdx:], ">"); closeIdx != -1 {
				insertIdx = bodyIdx + closeIdx + 1
			}
			s = s[:insertIdx] + baseStyles + s[insertIdx:]
		} else {
			s = baseStyles + s
		}
		lowerAfter := lowerASCII(s)
		if idx := strings.LastIndex(lowerAfter, "</body>"); idx != -1 {
			if isDark {
				injection = nonced(buildDarkModeScript(bgColor, fgColor)) + injection
			} else {
				injection = nonced(buildLightModeScript(bgColor, fgColor, linkColor)) + injection
			}
			return []byte(s[:idx] + injection + s[idx:])
		}
		if isDark {
			injection = nonced(buildDarkModeScript(bgColor, fgColor)) + injection
		} else {
			injection = nonced(buildLightModeScript(bgColor, fgColor, linkColor)) + injection
		}
		return []byte(s + injection)
	}

	if isDark {
		injection = nonced(buildDarkModeScript(bgColor, fgColor)) + injection
	} else {
		injection = nonced(buildLightModeScript(bgColor, fgColor, linkColor)) + injection
	}
	doc := "<!DOCTYPE html><html><head><meta charset=\"utf-8\"><style>" +
		"html{margin:0;overflow:hidden;color-scheme:" + scheme + ";background:" + bgColor + ";color:" + fgColor + "}" +
		"body{margin:0;padding:8px;overflow:hidden;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;font-size:" + strconv.Itoa(textSize) + "px;line-height:1.5;background:" + bgColor + ";color:" + fgColor + ";word-wrap:break-word}" +
		"img{max-width:100%;height:auto}" +
		"a{color:" + linkColor + "}" +
		"</style></head><body>" +
		s +
		injection +
		"</body></html>"
	return []byte(doc)
}

func bodyFromParsedMessage(parsed *message.ParsedMessage, msgID int64) []byte {
	if parsed == nil {
		return nil
	}

	cidToURL := make(map[string]string)
	for _, a := range parsed.Attachments {
		if a.Inline && a.ContentID != "" {
			cidToURL[a.ContentID] = inlineContentURL(msgID, a.ContentID)
		}
	}

	if len(parsed.HTMLBody) > 0 {
		sanitized := message.SanitizeHTML(parsed.HTMLBody)
		return message.RewriteCIDReferences(sanitized, cidToURL)
	}
	if parsed.TextBody != "" {
		wrapped := "<pre style=\"white-space:pre-wrap;word-wrap:break-word;font-family:inherit;margin:0;padding:8px\">" +
			template.HTMLEscapeString(parsed.TextBody) + "</pre>"
		return []byte(wrapped)
	}
	return nil
}

func originalBodyFromParsedMessage(parsed *message.ParsedMessage, msgID int64) []byte {
	if parsed == nil || len(parsed.HTMLBody) == 0 {
		return bodyFromParsedMessage(parsed, msgID)
	}
	cidToURL := make(map[string]string)
	for _, a := range parsed.Attachments {
		if a.Inline && a.ContentID != "" {
			cidToURL[a.ContentID] = inlineContentURL(msgID, a.ContentID)
		}
	}
	sanitized := message.SanitizeOriginalHTML(parsed.HTMLBody)
	return message.RewriteCIDReferences(sanitized, cidToURL)
}

func (h *Handler) originalBodyFromStoredMessage(ctx context.Context, emailID string, msgID int64, userID string) ([]byte, error) {
	body, err := h.db.GetEmailOriginalHTMLBodyForUser(ctx, emailID, userID)
	if err != nil {
		return nil, err
	}
	if body == nil {
		storageInfo, err := h.db.GetMessageStorageInfoForUser(ctx, msgID, userID)
		if err != nil || storageInfo == nil {
			return nil, err
		}
		if storageInfo.RawPath != "" {
			if raw, readErr := store.ReadMessageFile(storageInfo.RawPath); readErr == nil {
				if extracted, extractErr := message.ExtractHTMLBody(bytes.NewReader(raw)); extractErr == nil && len(extracted) > 0 {
					body = extracted
					if p, storeErr := h.blobStore.StoreBodyOriginalHTML(ctx, storageInfo.AccountID, msgID, extracted); storeErr == nil {
						_ = h.db.UpdateMessageOriginalHTMLPathInternal(ctx, msgID, p)
					}
				}
			}
		}
		if body == nil {
			return nil, nil
		}
	}
	cidToURL := make(map[string]string)
	atts, err := h.db.GetAttachmentsInternal(ctx, msgID)
	if err == nil {
		for _, a := range atts {
			if a.Inline && a.ContentID != "" {
				cidToURL[a.ContentID] = inlineContentURL(msgID, a.ContentID)
			}
		}
	}
	body = message.SanitizeOriginalHTML(body)
	body = message.RewriteCIDReferences(body, cidToURL)
	return body, nil
}

func (h *Handler) storeParsedBody(ctx context.Context, parsed *fetchedBody, msgID int64, accountID string) {
	if len(parsed.Attachments) > 0 {
		var attRows []storage.AttachmentRow
		for _, a := range parsed.Attachments {
			attRows = append(attRows, storage.AttachmentRow{
				Filename:    a.Filename,
				ContentType: a.ContentType,
				SizeBytes:   a.Size,
				ContentID:   a.ContentID,
				Inline:      a.Inline,
				StoragePath: a.BlobPath,
			})
		}
		if err := h.storeBodyAttachments(ctx, msgID, accountID, parsed.outlookSource, attRows); err != nil {
			log.Printf("store body attachments account=%s message=%d: %v", accountID, msgID, err)
		}
	}

	cidToURL := make(map[string]string)
	for _, a := range parsed.Attachments {
		if a.Inline && a.ContentID != "" {
			cidToURL[a.ContentID] = inlineContentURL(msgID, a.ContentID)
		}
	}

	var textPath, htmlPath, originalHTMLPath string
	// A message without text is saved with an empty one, so that opening it
	// again doesn't download it again.
	if parsed.TextBody != "" || (len(parsed.HTMLBody) == 0 && parsed.Unreadable() == nil) {
		p, err := h.blobStore.StoreBodyText(ctx, accountID, msgID, []byte(parsed.TextBody))
		if err == nil {
			textPath = p
		}
	}

	if len(parsed.HTMLBody) > 0 {
		if p, err := h.blobStore.StoreBodyOriginalHTML(ctx, accountID, msgID, parsed.HTMLBody); err == nil {
			originalHTMLPath = p
		}
		sanitized := message.SanitizeHTML(parsed.HTMLBody)
		sanitized = message.RewriteCIDReferences(sanitized, cidToURL)
		p, err := h.blobStore.StoreBodyHTML(ctx, accountID, msgID, sanitized)
		if err == nil {
			htmlPath = p
		}
	}

	snippet := parsed.Snippet
	if snippet == "" {
		snippet = parsed.Subject
	}

	if err := h.db.UpdateMessageBodyInternal(ctx, msgID, textPath, htmlPath, parsed.RawPath, snippet, parsed.Size); err != nil {
		return
	}
	if originalHTMLPath != "" {
		_ = h.db.UpdateMessageOriginalHTMLPathInternal(ctx, msgID, originalHTMLPath)
	}

	var toRecs, ccRecs []storage.Recipient
	for _, r := range parsed.To {
		toRecs = append(toRecs, storage.Recipient{Name: r.Name, Email: r.Email})
	}
	for _, r := range parsed.CC {
		ccRecs = append(ccRecs, storage.Recipient{Name: r.Name, Email: r.Email})
	}
	h.db.UpsertRecipientsInternal(ctx, msgID, toRecs, ccRecs)

	h.db.UpdateMessageHeaders(ctx, msgID, parsed.Subject, parsed.FromName, parsed.FromEmail, snippet)
	h.db.UpdateMessageThreadHeadersInternal(ctx, msgID, accountID, parsed.InReplyTo, parsed.References, parsed.Subject)
}

// ensureBodyFetched downloads and saves a message's body unless it is
// saved already, for a person who opens the message. The error says why it
// couldn't be, such as a *message.TooLargeError; callers that show the body
// another way may ignore it.
func (h *Handler) ensureBodyFetched(ctx context.Context, msgID int64, accountID string) error {
	if !h.db.IsBodyFetchedInternal(ctx, msgID) {
		if err := h.fetchAndStoreBody(ctx, msgID, accountID); err != nil {
			return err
		}
	}
	h.messageOpened(ctx, h.userID(ctx), msgID)
	return nil
}

// errBodyNotFetched: another download of the same body, which this one
// waited for, didn't save it.
var errBodyNotFetched = errors.New("the message body could not be downloaded")

func (h *Handler) fetchAndStoreBody(ctx context.Context, msgID int64, accountID string) error {
	h.bodyFetchMu.Lock()
	if done, ok := h.bodyFetches[msgID]; ok {
		h.bodyFetchMu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
		if !h.db.IsBodyFetchedInternal(ctx, msgID) {
			return errBodyNotFetched
		}
		return nil
	}
	done := make(chan struct{})
	h.bodyFetches[msgID] = done
	h.bodyFetchMu.Unlock()

	defer func() {
		h.bodyFetchMu.Lock()
		delete(h.bodyFetches, msgID)
		close(done)
		h.bodyFetchMu.Unlock()
	}()

	if h.db.IsBodyFetchedInternal(ctx, msgID) {
		return nil
	}
	parsed, err := h.fetchParsedBody(ctx, msgID, accountID)
	if err != nil {
		return err
	}
	if parsed == nil {
		return errBodyNotFetched
	}
	h.storeParsedBody(ctx, parsed, msgID, accountID)
	return nil
}

func (h *Handler) persistParsedBodyAsync(msgID int64, accountID string, parsed *fetchedBody) {
	id, saved := strconv.FormatInt(msgID, 10), make(chan struct{})
	h.bodySaves.Store(id, saved)
	go func() {
		defer close(saved)
		defer h.bodySaves.CompareAndDelete(id, saved)
		h.persistParsedBody(context.Background(), msgID, accountID, parsed)
	}()
}

func (h *Handler) persistParsedBody(ctx context.Context, msgID int64, accountID string, parsed *fetchedBody) {
	if parsed == nil || h.db.IsBodyFetchedInternal(ctx, msgID) {
		return
	}

	h.bodyFetchMu.Lock()
	if done, ok := h.bodyFetches[msgID]; ok {
		h.bodyFetchMu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		if ctx.Err() == nil && !h.db.IsBodyFetchedInternal(ctx, msgID) {
			h.persistParsedBody(ctx, msgID, accountID, parsed)
		}
		return
	}
	done := make(chan struct{})
	h.bodyFetches[msgID] = done
	h.bodyFetchMu.Unlock()

	defer func() {
		h.bodyFetchMu.Lock()
		delete(h.bodyFetches, msgID)
		close(done)
		h.bodyFetchMu.Unlock()
	}()

	if !h.db.IsBodyFetchedInternal(ctx, msgID) {
		h.storeParsedBody(ctx, parsed, msgID, accountID)
	}
}

// A delta can remove a file while the MIME request or the asynchronous
// body save is in flight. Keep the original source until publication.
type fetchedBody struct {
	*message.ParsedMessage
	outlookSource *storage.BodyAttachmentSource
}

func (h *Handler) fetchParsedBody(ctx context.Context, msgID int64, accountID string) (*fetchedBody, error) {
	var body fetchedBody
	blobs := h.blobStore
	if h.mailCredentials() != nil {
		source, err := h.db.GetBodyAttachmentSource(ctx, msgID, accountID)
		if err != nil {
			return nil, fmt.Errorf("get attachment source: %w", err)
		}
		if source.Provider == providers.ProviderOutlook && source.RemoteID != "" {
			body.outlookSource = &source
			// A MIME part number can coincide with a previously cached Graph
			// attachment ID. Parsing must never overwrite that cache entry.
			blobs, err = blobs.NewMessageVersion()
			if err != nil {
				return nil, err
			}
		}
	}
	bodyData, err := h.fetchRawMessage(ctx, msgID)
	if err != nil || bodyData == nil {
		return nil, err
	}

	body.ParsedMessage, err = message.ParseMessage(ctx, bytes.NewReader(bodyData), blobs, accountID, msgID)
	if err != nil {
		return nil, err
	}
	return &body, nil
}

// fetchRawMessage returns the message as it was received: the saved copy when
// there is one, otherwise the copy on the mail server.
func (h *Handler) fetchRawMessage(ctx context.Context, msgID int64) ([]byte, error) {
	var bodyData []byte

	var rawPath string
	h.db.Read().QueryRowContext(ctx,
		`SELECT raw_path FROM messages WHERE id = ?`, msgID,
	).Scan(&rawPath)

	if rawPath != "" {
		data, err := message.ReadSavedMessage(ctx, rawPath)
		if err != nil {
			return nil, err
		}
		if len(data) > 0 {
			bodyData = data
		}
	}

	if bodyData == nil {
		info, err := h.db.GetMessageFetchInfoInternal(ctx, msgID)
		if err != nil || info == nil {
			return nil, err
		}

		bodyData, err = h.fetchBodyRemote(ctx, msgID, info)
		if err != nil {
			return nil, err
		}
	}
	return bodyData, nil
}

func (h *Handler) fetchBodyRemote(ctx context.Context, msgID int64, info *storage.MessageFetchInfo) ([]byte, error) {
	if info == nil {
		return nil, fmt.Errorf("message fetch info not found")
	}
	var graphErr error
	var gmailErr error
	var tooLarge *message.TooLargeError
	if bodyData, attempted, err := h.fetchJMAPMessageMIME(ctx, msgID); attempted {
		return bodyData, err
	}
	if bodyData, attempted, err := h.fetchOutlookGraphMessageMIME(ctx, msgID); attempted {
		if err == nil || errors.As(err, &tooLarge) {
			return bodyData, err
		}
		graphErr = err
		log.Printf("outlook fetch body account=%s message=%d: %v", info.AccountID, msgID, err)
	}
	if bodyData, attempted, err := h.fetchGmailAPIMessageMIME(ctx, msgID); attempted {
		if err == nil || errors.As(err, &tooLarge) {
			return bodyData, err
		}
		gmailErr = err
		log.Printf("gmail fetch body account=%s message=%d: %v", info.AccountID, msgID, err)
	}
	if strings.TrimSpace(info.FolderRemoteID) == "" || info.RemoteUID == 0 {
		if gmailErr != nil {
			return nil, gmailErr
		}
		if graphErr != nil {
			return nil, graphErr
		}
		return nil, fmt.Errorf("message has no remote IMAP body identity")
	}

	bodyData, err := h.fetchBodyRemoteWithCachedClient(ctx, info.AccountID, info.FolderRemoteID, info.RemoteUID)
	if err == nil {
		return bodyData, nil
	}
	h.closeBodyClient(info.AccountID)
	if errors.As(err, &tooLarge) {
		return nil, err
	}
	bodyData, err = h.fetchBodyRemoteWithCachedClient(ctx, info.AccountID, info.FolderRemoteID, info.RemoteUID)
	if err != nil {
		if gmailErr != nil {
			return nil, fmt.Errorf("gmail api body fetch failed: %v; imap body fetch failed: %w", gmailErr, err)
		}
		if graphErr != nil {
			return nil, fmt.Errorf("graph body fetch failed: %v; imap body fetch failed: %w", graphErr, err)
		}
	}
	return bodyData, err
}

func (h *Handler) fetchBodyRemoteWithCachedClient(ctx context.Context, accountID, folderRemoteID string, remoteUID uint32) ([]byte, error) {
	client, err := h.getBodyClient(ctx, accountID)
	if err != nil {
		return nil, err
	}
	return client.FetchBody(ctx, folderRemoteID, remoteUID)
}

func (h *Handler) getBodyClient(ctx context.Context, accountID string) (*imap.Client, error) {
	h.bodyClientMu.Lock()
	if client := h.bodyClients[accountID]; client != nil {
		h.bodyClientMu.Unlock()
		return client, nil
	}
	h.bodyClientMu.Unlock()

	cfg, err := h.accountStore.GetConfig(ctx, accountID)
	if err != nil {
		return nil, err
	}
	password, err := h.resolvePassword(ctx, cfg, accountID)
	if err != nil {
		return nil, err
	}
	client, err := imap.NewClient(ctx, cfg, password)
	if err != nil {
		return nil, err
	}

	h.bodyClientMu.Lock()
	if existing := h.bodyClients[accountID]; existing != nil {
		h.bodyClientMu.Unlock()
		client.Close()
		return existing, nil
	}
	h.bodyClients[accountID] = client
	h.bodyClientMu.Unlock()
	return client, nil
}

func (h *Handler) closeBodyClient(accountID string) {
	h.bodyClientMu.Lock()
	client := h.bodyClients[accountID]
	delete(h.bodyClients, accountID)
	h.bodyClientMu.Unlock()
	if client != nil {
		client.Close()
	}
}

func (h *Handler) handleFolderPartial(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	h.renderMailboxView(w, r, &ctx, func(h *Handler) (templ.Component, error) {
		userID := h.userID(ctx)
		folderID, err := h.resolveFolderPage(ctx, userID, r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		settings := h.db.GetUISettings(ctx, userID)
		ctx = storage.WithTimezone(ctx, settings["timezone"])
		accounts, err := h.db.GetAccounts(ctx, userID)
		if err != nil {
			return nil, err
		}
		filters := applyEmailListSettings(parseEmailFilters(r), r, settings)
		if err := setRetiredFlagLabelWarning(ctx, h.db, userID, "", folderID, &filters); err != nil {
			return nil, err
		}
		if r.Header.Get("HX-Request") != "true" {
			ctx = h.withSidebarFlagColors(ctx, userID, settings)
			return views.Layout(accounts, folderID, nil, nil, -1, -1, 0, settings, nil, "", h.scheduledSidebarCount(ctx, userID), filters), nil
		}
		page, err := h.db.GetEmailsRangeFilteredForUser(ctx, userID, folderID, 0, 50, filters)
		if err != nil {
			return nil, err
		}
		if page == nil {
			page = &models.EmailPage{}
		}
		return views.FolderPartial(accounts, page.Emails, folderID, nil, page.DisplayTotalCount, page.TotalCount, nil, settings, filters), nil
	})
}

func (h *Handler) handleFolderFull(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	h.renderMailboxView(w, r, &ctx, func(h *Handler) (templ.Component, error) {
		userID := h.userID(ctx)
		folderID, err := h.resolveFolderPage(ctx, userID, r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		settings := h.db.GetUISettings(ctx, userID)
		ctx = storage.WithTimezone(ctx, settings["timezone"])
		accounts, err := h.db.GetAccounts(ctx, userID)
		if err != nil {
			return nil, err
		}
		filters := applyEmailListSettings(parseEmailFilters(r), r, settings)
		if err := setRetiredFlagLabelWarning(ctx, h.db, userID, "", folderID, &filters); err != nil {
			return nil, err
		}
		selected := r.URL.Query().Get("selected")
		window, err := h.loadMailWindow(ctx, userID, folderID, filters, selected, 50, settings["mail_list_navigation"] == "pagination")
		if err != nil {
			return nil, err
		}
		return views.MailContentPartial(accounts, window.emails, folderID, window.selectedEmail, window.totalCount, window.scrollCount, nil, settings, selected, window.windowStart, filters), nil
	})
}

type mailWindow struct {
	emails        []models.Email
	selectedEmail *models.Email
	totalCount    int
	scrollCount   int
	windowStart   int
}

func (h *Handler) scheduledSidebarCount(ctx context.Context, userID string) int {
	count, err := h.db.GetFolderEmailCountFilteredForUser(ctx, userID, "scheduled", models.EmailFilters{})
	if err != nil {
		log.Printf("scheduled sidebar count: %v", err)
		return 0
	}
	return count
}

// loadMailWindow loads a list's first page, or the page around the selected
// message; paged lists start on that message's page.
func (h *Handler) loadMailWindow(ctx context.Context, userID, folderID string, filters models.EmailFilters, selectedEmailID string, limit int, paged bool) (mailWindow, error) {
	if limit <= 0 {
		limit = 50
	}

	totalCount, err := h.db.GetFolderEmailCountFilteredForUser(ctx, userID, folderID, filters)
	if err != nil {
		return mailWindow{}, err
	}

	var page *models.EmailPage
	if selectedEmailID != "" {
		page, err = h.db.GetEmailsAroundEmailForUser(ctx, userID, folderID, selectedEmailID, limit, filters, paged)
		if err != nil {
			return mailWindow{}, err
		}
	}
	if page == nil {
		page, err = h.db.GetEmailsRangeFilteredForUserWithTotal(ctx, userID, folderID, 0, limit, filters, totalCount)
		if err != nil {
			return mailWindow{}, err
		}
	}

	window := mailWindow{totalCount: totalCount, scrollCount: totalCount}
	if page != nil {
		window.emails = page.Emails
		window.windowStart = page.WindowStart
		if page.TotalCount >= 0 {
			window.scrollCount = page.TotalCount
		}
		if page.DisplayTotalCount >= 0 {
			window.totalCount = page.DisplayTotalCount
		}
	}
	if selectedEmailID != "" {
		window.selectedEmail = &models.Email{ID: selectedEmailID}
		if !filters.ByMessage {
			window.selectedEmail.ID = h.visibleMailListSelectionID(ctx, userID, window.emails, selectedEmailID)
		}
	}
	return window, nil
}

func (h *Handler) visibleMailListSelectionID(ctx context.Context, userID string, emails []models.Email, selectedEmailID string) string {
	if selectedEmailID == "" {
		return ""
	}
	for _, email := range emails {
		if email.ID == selectedEmailID {
			return selectedEmailID
		}
	}
	selectedEmail, err := h.db.GetEmailByIDForUser(ctx, selectedEmailID, userID)
	if err != nil || selectedEmail == nil || selectedEmail.ThreadID == "" {
		return selectedEmailID
	}
	for _, email := range emails {
		if email.ThreadID != "" && email.ThreadID == selectedEmail.ThreadID {
			return email.ID
		}
	}
	return selectedEmailID
}

func (h *Handler) handleMailItems(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 && n <= 200 {
		limit = n
	}
	knownTotal := -1
	if n, err := strconv.Atoi(r.URL.Query().Get("known_total")); err == nil && n >= 0 {
		knownTotal = n
	}
	ctx := r.Context()
	h.renderMailboxView(w, r, &ctx, func(h *Handler) (templ.Component, error) {
		userID := h.userID(ctx)
		folderID, err := h.resolveFolderID(ctx, userID, r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		settings := h.db.GetUISettings(ctx, userID)
		ctx = storage.WithTimezone(ctx, settings["timezone"])
		filters := applyEmailListSettings(parseEmailFilters(r), r, settings)
		if err := setRetiredFlagLabelWarning(ctx, h.db, userID, "", folderID, &filters); err != nil {
			return nil, err
		}
		var page *models.EmailPage
		if around := r.URL.Query().Get("around"); around != "" {
			page, err = h.db.GetEmailsAroundEmailForUser(ctx, userID, folderID, around, limit, filters, settings["mail_list_navigation"] == "pagination")
		} else if startStr := r.URL.Query().Get("start"); startStr != "" {
			start, parseErr := strconv.Atoi(startStr)
			if parseErr != nil || start < 0 {
				start = 0
			}
			page, err = h.db.GetEmailsRangeFilteredForUserWithTotal(ctx, userID, folderID, start, limit, filters, knownTotal)
		} else if cursor := r.URL.Query().Get("after"); cursor != "" && !emailFiltersActive(filters) {
			page, err = h.db.GetEmailsAfterCursorForUser(ctx, userID, folderID, cursor, limit, filters)
		} else {
			page, err = h.db.GetEmailsRangeFilteredForUser(ctx, userID, folderID, 0, limit, filters)
		}
		if err != nil {
			return nil, err
		}
		if page == nil {
			page = &models.EmailPage{}
		}
		accounts, err := h.db.GetAccountNames(ctx, userID)
		if err != nil {
			return nil, err
		}
		view := r.URL.Query().Get("view")
		if view == "" {
			view = views.ListViewSetting(ctx, settings, "mail_list_view")
		}
		return views.MailListItemsFragment(accounts, page.Emails, folderID, page.WindowStart, page.WindowEnd, page.TotalCount, page.DisplayTotalCount, page.NextCursor, page.HasMore, r.URL.Query().Get("selected"), settings["sender_display"], view), nil
	})
}

// mailItemIDsLimit caps how many messages "select all" can gather at once.
const mailItemIDsLimit = 10000

type mailItemID struct {
	ID       string `json:"id"`
	Thread   bool   `json:"thread"`
	Account  string `json:"account"`
	FolderID string `json:"folder_id,omitempty"`
}

type mailItemIDsResponse struct {
	IDs       []mailItemID `json:"ids"`
	Total     int          `json:"total"`
	Truncated bool         `json:"truncated"`
}

// handleMailItemIDs lists every row the folder shows under the given filters, in
// list order, so the list can select all of them and not just the loaded ones.
// A row standing for a thread is marked, as bulk actions treat it as the thread.
func (h *Handler) handleMailItemIDs(w http.ResponseWriter, r *http.Request) {
	const pageSize = 500
	ctx := r.Context()
	result := mailItemIDsResponse{IDs: []mailItemID{}}
	err := h.withUserDB(ctx, h.userID(ctx), func(db *storage.DB) error {
		local := h
		if h.userStorage != nil {
			local = &Handler{db: db, auth: h.auth}
		}
		userID := local.userID(ctx)
		folderID, err := local.resolveFolderID(ctx, userID, r.PathValue("id"))
		if err != nil {
			return err
		}
		settings := db.GetUISettings(ctx, userID)
		listCtx := storage.WithTimezone(ctx, settings["timezone"])
		filters := applyEmailListSettings(parseEmailFilters(r), r, settings)
		if err := setRetiredFlagLabelWarning(listCtx, db, userID, "", folderID, &filters); err != nil {
			return err
		}
		total := -1
		for start := 0; ; start += pageSize {
			page, err := db.GetEmailsRangeFilteredForUserWithTotal(listCtx, userID, folderID, start, pageSize, filters, total)
			if err != nil {
				return err
			}
			if page == nil {
				break
			}
			total = page.TotalCount
			for _, email := range page.Emails {
				if len(result.IDs) == mailItemIDsLimit {
					result.Truncated = true
					break
				}
				result.IDs = append(result.IDs, mailItemID{ID: email.ID, Thread: email.ThreadCount > 1, Account: email.AccountID, FolderID: email.FolderID})
			}
			if result.Truncated || len(page.Emails) < pageSize || start+len(page.Emails) >= total {
				break
			}
		}
		result.Total = max(total, len(result.IDs))
		return nil
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, storage.ErrAccountRoute) {
			http.NotFound(w, r)
			return
		}
		log.Printf("mail item ids unavailable: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.mailbox_unavailable"), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func parseEmailFilters(r *http.Request) models.EmailFilters {
	q := r.URL.Query()
	tag := strings.TrimSpace(q.Get("tag"))
	if tag == "" {
		tag = strings.TrimSpace(q.Get("tag_provider_id"))
	}
	tagAccountID := ""
	tagProviderID := ""
	tagProviderType := ""
	if tag != "" {
		tagAccountID = strings.TrimSpace(q.Get("tag_account_id"))
		tagProviderID = strings.TrimSpace(q.Get("tag_provider_id"))
		tagProviderType = strings.TrimSpace(q.Get("tag_provider_type"))
	}
	filters := models.EmailFilters{
		Unread:          q.Get("unread") == "1",
		Starred:         q.Get("starred") == "1",
		FlagColor:       keywords.ParseFlagColor(q.Get("flag_color")),
		Attachments:     q.Get("attachments") == "1",
		Read:            q.Get("read") == "1",
		NoAttach:        q.Get("no_attachments") == "1",
		HasTags:         q.Get("has_tags") == "1",
		NoTags:          q.Get("no_tags") == "1",
		ThreadsOnly:     q.Get("threads_only") == "1",
		NoThreads:       q.Get("no_threads") == "1",
		Participant:     strings.TrimSpace(q.Get("participant")),
		From:            strings.TrimSpace(q.Get("from")),
		To:              strings.TrimSpace(q.Get("to")),
		RecipientType:   normalizeRecipientType(q.Get("recipient_type")),
		RecipientDomain: strings.TrimSpace(q.Get("recipient_domain")),
		Subject:         strings.TrimSpace(q.Get("subject")),
		Body:            strings.TrimSpace(q.Get("body")),
		FromDomain:      strings.TrimSpace(q.Get("from_domain")),
		Attachment:      strings.TrimSpace(q.Get("attachment")),
		AttachmentType:  normalizeAttachmentType(q.Get("attachment_type")),
		AttachmentExt:   normalizeAttachmentExtension(q.Get("attachment_extension")),
		MinSizeBytes:    parseFilterSizeMB(q.Get("min_size_mb")),
		MaxSizeBytes:    parseFilterSizeMB(q.Get("max_size_mb")),
		Tag:             tag,
		AccountID:       strings.TrimSpace(q.Get("account_id")),
		TagAccountID:    tagAccountID,
		TagProviderID:   tagProviderID,
		TagProviderType: tagProviderType,
		Query:           strings.TrimSpace(q.Get("q")),
		After:           strings.TrimSpace(q.Get("after_date")),
		Before:          strings.TrimSpace(q.Get("before_date")),
		SortBy:          strings.TrimSpace(q.Get("sort_by")),
		SortOrder:       strings.TrimSpace(q.Get("sort_order")),
	}
	if filters.Unread {
		filters.Read = false
	}
	if filters.Attachments {
		filters.NoAttach = false
	}
	if filters.HasTags {
		filters.NoTags = false
	}
	if filters.ThreadsOnly {
		filters.NoThreads = false
	}
	if filters.AttachmentType != "custom" {
		filters.AttachmentExt = ""
	} else if filters.AttachmentExt == "" {
		filters.AttachmentType = ""
	}
	if filters.MinSizeBytes > 0 && filters.MaxSizeBytes > 0 && filters.MinSizeBytes > filters.MaxSizeBytes {
		filters.MinSizeBytes, filters.MaxSizeBytes = filters.MaxSizeBytes, filters.MinSizeBytes
	}
	filters.SortBy = normalizeEmailSortBy(filters.SortBy)
	filters.SortOrder = normalizeSortOrder(filters.SortOrder)
	if filters.Unread {
		filters.KeepRead = parseKeepRead(q.Get("keep"))
	}
	return filters
}

// maxKeepRead bounds the messages one list keeps once read; the page sends
// the latest ones.
const maxKeepRead = 200

// parseKeepRead reads the comma-separated message IDs of keep, leaving out
// anything that is not one.
func parseKeepRead(value string) []int64 {
	var ids []int64
	for _, part := range strings.Split(value, ",") {
		id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || id <= 0 {
			continue
		}
		ids = append(ids, id)
		if len(ids) == maxKeepRead {
			break
		}
	}
	return ids
}

func normalizeRecipientType(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "to" || value == "cc" || value == "bcc" {
		return value
	}
	return ""
}

func normalizeAttachmentType(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	switch value {
	case "pdf", "image", "document", "spreadsheet", "presentation", "archive", "audio", "video", "custom":
		return value
	default:
		return ""
	}
}

func normalizeAttachmentExtension(value string) string {
	value = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(value)), ".")
	if value == "" || len(value) > 16 {
		return ""
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return ""
		}
	}
	return value
}

func parseFilterSizeMB(value string) int64 {
	mb, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil || mb <= 0 {
		return 0
	}
	const maxFilterSizeMB = 1024 * 1024
	if mb > maxFilterSizeMB {
		mb = maxFilterSizeMB
	}
	return int64(mb * 1024 * 1024)
}

// applyEmailListSettings fills in how the user's settings show mail lists:
// the sort order the request leaves out, and whether rows are conversations
// or single messages.
func applyEmailListSettings(filters models.EmailFilters, r *http.Request, settings map[string]string) models.EmailFilters {
	query := r.URL.Query()
	if !query.Has("sort_by") {
		filters.SortBy = normalizeEmailSortBy(settings["mail_list_sort_by"])
	}
	if !query.Has("sort_order") {
		filters.SortOrder = normalizeSortOrder(settings["mail_list_sort_order"])
	}
	filters.ByMessage = !views.GroupConversations(settings)
	if filters.ByMessage {
		// Every row is a single message, so none is a conversation.
		filters.ThreadsOnly, filters.NoThreads = false, false
	}
	return filters
}

func normalizeEmailSortBy(value string) string {
	switch value {
	case "sender", "subject", "size", "unread", "starred", "attachments":
		return value
	}
	return "date"
}

func emailFiltersActive(filters models.EmailFilters) bool {
	return filters.Unread || filters.Starred || filters.FlagColor.Valid() || filters.Attachments || filters.Read || filters.NoAttach || filters.HasTags || filters.NoTags || filters.ThreadsOnly || filters.NoThreads || filters.Participant != "" || filters.From != "" || filters.To != "" || filters.RecipientType != "" || filters.RecipientDomain != "" || filters.Subject != "" || filters.Body != "" || filters.FromDomain != "" || filters.Attachment != "" || filters.AttachmentType != "" || filters.AttachmentExt != "" || filters.MinSizeBytes > 0 || filters.MaxSizeBytes > 0 || filters.Tag != "" || filters.AccountID != "" || filters.Query != "" || filters.After != "" || filters.Before != "" || (filters.SortBy != "" && filters.SortBy != "date") || (filters.SortOrder != "" && filters.SortOrder != "desc")
}

func (h *Handler) resolveFolderID(ctx context.Context, userID, requested string) (string, error) {
	if requested == "" {
		requested = h.defaultMailFolder(ctx, userID)
	}
	return h.db.ResolveFolderIDForUser(ctx, userID, requested)
}

// defaultMailFolder is the folder opened when none is asked for, the first
// one the sidebar shows (views.DefaultMailFolder).
func (h *Handler) defaultMailFolder(ctx context.Context, userID string) string {
	accounts, err := h.db.GetAccounts(ctx, userID)
	if err != nil {
		return "inbox"
	}
	return views.DefaultMailFolder(accounts, h.db.GetUISettings(ctx, userID))
}

func (h *Handler) handleThreadSubItems(w http.ResponseWriter, r *http.Request) {
	threadID := r.PathValue("threadId")
	if threadID == "" {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	h.renderMailboxView(w, r, &ctx, func(h *Handler) (templ.Component, error) {
		userID := h.userID(ctx)
		ctx = h.contextWithUserTimezone(ctx, userID)
		accountID, err := h.db.GetThreadAccountIDForUser(ctx, threadID, userID)
		if err != nil {
			return nil, err
		}
		if accountID == "" {
			return nil, sql.ErrNoRows
		}
		items, err := h.db.GetSplitConversationForUser(ctx, accountID, threadID, userID)
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			return nil, sql.ErrNoRows
		}
		return h.mailListThreadSubItems(ctx, userID, r.URL.Query().Get("folder"), items)
	})
}

// mailListThreadSubItems labels each expanded message by its own mailbox
// and folder, in the reading pane's order. Search supplies only the items
// and folders within its scope.
func (h *Handler) mailListThreadSubItems(ctx context.Context, userID, folderID string, items []models.ThreadItem) (templ.Component, error) {
	if err := h.nameThreadItemsElsewhere(ctx, userID, folderID, items); err != nil {
		return nil, err
	}
	accounts, err := h.db.GetAccountNames(ctx, userID)
	if err != nil {
		return nil, err
	}
	for i := range items {
		if items[i].OtherPart {
			items[i].ElsewhereFolder = otherPartPlace(ctx, accounts, items[i])
		}
	}
	settings := h.db.GetUISettings(ctx, userID)
	if views.ThreadNewestFirst(settings) {
		slices.Reverse(items)
	}
	return views.MailListThreadSubItems(accounts, items, settings["sender_display"]), nil
}

// otherPartPlace says where a message of a split conversation's other part
// is. Its folder alone would not do, since both accounts can have an Inbox.
func otherPartPlace(ctx context.Context, accounts []models.Account, item models.ThreadItem) string {
	place := views.AccountDisplayName(accounts, item.AccountID)
	if item.FolderName != "" {
		place += " · " + i18n.FolderName(ctx, item.FolderRole, item.FolderName)
	}
	return place
}

// nameThreadItemsElsewhere names, on each message of an expanded
// conversation, the folder it is filed in when the list's folder, here,
// doesn't hold it.
func (h *Handler) nameThreadItemsElsewhere(ctx context.Context, userID, here string, items []models.ThreadItem) error {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	folders, err := h.db.ThreadItemFoldersElsewhere(ctx, userID, here, ids)
	if err != nil {
		return err
	}
	for i := range items {
		if folder, ok := folders[items[i].ID]; ok {
			items[i].ElsewhereFolder = i18n.FolderName(ctx, folder.Role, folder.Name)
		}
	}
	return nil
}

func (h *Handler) handleSearch(w http.ResponseWriter, r *http.Request) {
	h.handleMailSearch(w, r)
}

func (h *Handler) handleDiscoverAccount(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		writeJSONError(w, r, http.StatusBadRequest, "Invalid discovery request.")
		return
	}
	email := strings.TrimSpace(firstNonEmptyString(r.FormValue("email_address"), r.FormValue("email")))
	if email == "" {
		writeJSONError(w, r, http.StatusBadRequest, "Enter an email address first.")
		return
	}
	// Discovery connects through the proxy the new account will use.
	proxyCtx, err := h.proxyChoiceContext(r.Context(), h.userID(r.Context()), r.FormValue("proxy"))
	if err != nil {
		writeJSONError(w, r, http.StatusBadRequest, i18n.T(r.Context(), "account_proxy.gone"))
		return
	}

	ctx, cancel := context.WithTimeout(proxyCtx, 18*time.Second)
	defer cancel()
	allowlist, err := h.mailAllowlist(ctx)
	if err != nil {
		log.Printf("mail autodiscovery: %v", err)
		writeJSONError(w, r, http.StatusServiceUnavailable, "Gofer could not check the allowed mail servers.")
		return
	}
	if err := allowlist.CheckAddress(email); err != nil {
		writeJSONError(w, r, http.StatusForbidden, err.Error())
		return
	}
	exceptions, err := h.serverExceptions(ctx)
	if err != nil {
		log.Printf("mail autodiscovery: %v", err)
		writeJSONError(w, r, http.StatusServiceUnavailable, "Gofer could not check the allowed mail servers.")
		return
	}
	var allowServer func(string) bool
	if allowlist.ServersLimited() {
		allowServer = allowlist.AllowsServer
	}
	candidates, err := mailautodiscover.Discover(ctx, email, mailautodiscover.Options{
		ProbeHeuristics:         true,
		AllowServer:             allowServer,
		AllowHTTPDiscovery:      exceptions.HTTPDiscovery,
		AllowPlaintextTransport: exceptions.PlaintextTransport,
		AllowPrivateTarget:      exceptions.PrivateTarget,
	})
	if err != nil {
		writeJSONError(w, r, http.StatusBadRequest, err.Error())
		return
	}

	// The notes say how each candidate was found, written in English by the
	// discovery package.
	for i := range candidates {
		for j, note := range candidates[i].Notes {
			candidates[i].Notes[j] = i18n.Stored(ctx, "discovery.note.", note)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"candidates": candidates,
	})
}

func (h *Handler) handleCreateAccount(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.Header().Set("Content-Type", "text/html")
		views.AccountFormError(serverText(r.Context(), "Invalid form data")).Render(r.Context(), w)
		return
	}

	req := accountRequestFromForm(r)
	proxyCtx, err := h.proxyChoiceContext(r.Context(), h.userID(r.Context()), req.ProxyID)
	if err != nil {
		w.Header().Set("Content-Type", "text/html")
		views.AccountFormError(i18n.T(r.Context(), "account_proxy.gone")).Render(r.Context(), w)
		return
	}
	r = r.WithContext(proxyCtx)
	if err := h.checkNewAccount(r.Context(), req.Provider); err != nil {
		w.Header().Set("Content-Type", "text/html")
		message := fmt.Sprintf("Failed to create account: %v", err)
		if storage.IsMailAllowlistError(err) || config.IsAccountLimitError(err) {
			message = err.Error()
		}
		views.AccountFormError(serverText(r.Context(), message)).Render(r.Context(), w)
		return
	}

	if req.Provider == providers.ProviderJMAP {
		if err := h.prepareJMAPAccount(r, &req); err != nil {
			w.Header().Set("Content-Type", "text/html")
			views.AccountFormError(serverText(r.Context(), err.Error())).Render(r.Context(), w)
			return
		}
	} else if req.EmailAddress == "" || req.IMAPHost == "" || req.SMTPHost == "" || req.Username == "" {
		w.Header().Set("Content-Type", "application/html")
		views.AccountFormError(serverText(r.Context(), "All required fields must be filled in")).Render(r.Context(), w)
		return
	}
	if req.AuthMethod != "oauth2" && req.Password == "" {
		w.Header().Set("Content-Type", "text/html")
		views.AccountFormError(serverText(r.Context(), "Password is required for PLAIN auth")).Render(r.Context(), w)
		return
	}

	if err := h.cleanupDeletingAccountForCreate(r.Context(), h.userID(r.Context()), req.EmailAddress); err != nil {
		w.Header().Set("Content-Type", "text/html")
		views.AccountFormError(serverText(r.Context(), fmt.Sprintf("Failed to clean up deleting account: %v", err))).Render(r.Context(), w)
		return
	}

	account, err := h.accountStore.CreateAccount(r.Context(), h.userID(r.Context()), &req)
	if err != nil {
		w.Header().Set("Content-Type", "text/html")
		message := fmt.Sprintf("Failed to create account: %v", err)
		if errors.Is(err, config.ErrMailboxExists) {
			message = "This mailbox is already connected to Gofer."
		} else if storage.IsMailAllowlistError(err) || config.IsAccountLimitError(err) {
			message = err.Error()
		}
		views.AccountFormError(serverText(r.Context(), message)).Render(r.Context(), w)
		return
	}

	h.syncer.StartAccount(r.Context(), account.ID)
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, err := h.SyncContactAccount(bg, account.ID); err != nil && !errors.Is(err, errContactSyncAlreadyRunning) {
			log.Printf("contacts sync %s after account create: %v", account.ID, err)
		}
	}()

	editData, err := h.accountStore.GetEditData(r.Context(), account.ID)
	if err != nil {
		log.Printf("load account %s for post-create wizard: %v", account.ID, err)
		http.Error(w, i18n.T(r.Context(), "server.error.account_created_but_setup_details_could_not"), http.StatusInternalServerError)
		return
	}
	h.markCalendarCreateAccess(r.Context(), editData)
	w.Header().Set("Content-Type", "text/html")
	views.AddAccountPostCreateStep(*editData).Render(r.Context(), w)
}

func (h *Handler) handleGetEditAccount(w http.ResponseWriter, r *http.Request) {
	accountID := r.PathValue("id")
	if accountID == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.account_id_required"), http.StatusBadRequest)
		return
	}
	if !h.requireOwnedAccount(w, r, accountID) {
		return
	}

	data, err := h.accountStore.GetEditData(r.Context(), accountID)
	if err != nil {
		http.Error(w, serverText(r.Context(), fmt.Sprintf("get account: %v", err)), http.StatusNotFound)
		return
	}
	h.markCalendarCreateAccess(r.Context(), data)

	w.Header().Set("Content-Type", "text/html")
	if data.Provider == providers.ProviderDAV {
		// Its "Add email" is there when the person may have IMAP or JMAP.
		adding := views.AccountAdding{}
		if list, err := h.mailAllowlist(r.Context()); err == nil {
			adding.Types = list.Types
		}
		_ = views.WithAccountAdding(views.DAVAccountDialog(davAccountDialogData(*data)), adding).Render(r.Context(), w)
		return
	}
	views.EditAccountDialog(*data).Render(r.Context(), w)
}

func (h *Handler) handleUpdateAccount(w http.ResponseWriter, r *http.Request) {
	accountID := r.PathValue("id")
	if accountID == "" {
		w.Header().Set("Content-Type", "text/html")
		views.AccountFormError(serverText(r.Context(), "Account ID is required")).Render(r.Context(), w)
		return
	}
	if !h.requireOwnedAccount(w, r, accountID) {
		return
	}

	if err := r.ParseForm(); err != nil {
		w.Header().Set("Content-Type", "text/html")
		views.AccountFormError(serverText(r.Context(), "Invalid form data")).Render(r.Context(), w)
		return
	}

	req := accountRequestFromForm(r)

	if strings.EqualFold(strings.TrimSpace(req.Provider), providers.ProviderGmail) ||
		strings.EqualFold(strings.TrimSpace(req.Provider), providers.ProviderOutlook) {
		if strings.TrimSpace(req.EmailAddress) == "" {
			w.Header().Set("Content-Type", "text/html")
			views.AccountFormError(serverText(r.Context(), "Email address is required")).Render(r.Context(), w)
			return
		}
	} else if req.Provider == providers.ProviderJMAP {
		if err := h.resolveJMAPAccountChanges(r, accountID, &req); err != nil {
			w.Header().Set("Content-Type", "text/html")
			views.AccountFormError(serverText(r.Context(), err.Error())).Render(r.Context(), w)
			return
		}
	} else if req.EmailAddress == "" || req.IMAPHost == "" || req.SMTPHost == "" || req.Username == "" {
		w.Header().Set("Content-Type", "text/html")
		views.AccountFormError(serverText(r.Context(), "All required fields must be filled in")).Render(r.Context(), w)
		return
	}

	if err := h.accountStore.UpdateAccount(r.Context(), accountID, &req); err != nil {
		w.Header().Set("Content-Type", "text/html")
		views.AccountFormError(serverText(r.Context(), fmt.Sprintf("Failed to update account: %v", err))).Render(r.Context(), w)
		return
	}
	if err := h.resolveImportedMailLogin(w, r.Context(), h.userID(r.Context()), accountID, &req); err != nil {
		log.Printf("account %s: turn on imported services: %v", accountID, err)
	}
	h.closeBodyClient(accountID)
	h.syncer.RestartAccount(accountID)

	w.Header().Set("Content-Type", "text/html")
	views.AccountChangesSaved().Render(r.Context(), w)
}

func (h *Handler) handleUpdateAccountService(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID := h.userID(ctx)
	accountID := r.PathValue("id")
	if accountID == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.account_id_required"), http.StatusBadRequest)
		return
	}
	if !h.requireOwnedAccount(w, r, accountID) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.bad_request"), http.StatusBadRequest)
		return
	}

	enabled := r.FormValue("enabled") == "true"
	switch r.FormValue("service") {
	case "email":
		if enabled {
			if account, err := h.ownedAccount(ctx, accountID); err == nil && account != nil && account.Provider == providers.ProviderDAV {
				http.Error(w, i18n.T(r.Context(), "server.error.add_email_to_this_account_before_turning"), http.StatusConflict)
				return
			}
		}
		if err := h.accountStore.SetEmailSyncEnabled(ctx, userID, accountID, enabled); err != nil {
			http.Error(w, i18n.T(r.Context(), "server.error.could_not_update_email_sync"), http.StatusInternalServerError)
			return
		}
		if enabled {
			h.syncer.StartAccount(context.Background(), accountID)
		} else {
			h.closeBodyClient(accountID)
			h.syncer.StopAccount(accountID)
		}
	case "contacts":
		if err := h.accountStore.SetContactSyncEnabled(ctx, userID, accountID, enabled); err != nil {
			http.Error(w, i18n.T(r.Context(), "server.error.could_not_update_contact_sync"), http.StatusInternalServerError)
			return
		}
		if enabled && !h.accountSyncPaused(ctx, accountID) {
			h.syncContactsInBackground(accountID)
		}
	case "calendar":
		if enabled {
			calendarConfig, configErr := h.accountStore.GetCalendarSyncConfig(ctx, userID, accountID)
			if configErr != nil {
				http.Error(w, i18n.T(r.Context(), "server.error.could_not_check_calendar_configuration"), http.StatusInternalServerError)
				return
			}
			if calendarConfig.SourceCount == 0 {
				http.Error(w, i18n.T(r.Context(), "server.error.discover_at_least_one_calendar_before_enabling"), http.StatusConflict)
				return
			}
		}
		if err := h.accountStore.SetCalendarSyncEnabled(ctx, userID, accountID, enabled); err != nil {
			http.Error(w, i18n.T(r.Context(), "server.error.could_not_update_calendar_sync"), http.StatusInternalServerError)
			return
		}
	default:
		http.Error(w, i18n.T(r.Context(), "server.error.unknown_service"), http.StatusBadRequest)
		return
	}

	account, err := h.ownedAccount(ctx, accountID)
	if err != nil || account == nil {
		http.Error(w, i18n.T(r.Context(), "server.error.account_not_found"), http.StatusNotFound)
		return
	}
	accounts := []models.Account{*account}
	h.markOutlookMailAccess(ctx, h.userID(ctx), accounts)
	w.Header().Set("Content-Type", "text/html")
	views.SettingsAccountCard(accounts[0]).Render(ctx, w)
}

func (h *Handler) handleUpdateAccountColor(w http.ResponseWriter, r *http.Request) {
	accountID := r.PathValue("id")
	if accountID == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "account id required"})
		return
	}

	if err := r.ParseForm(); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid form data"})
		return
	}

	color, ok := normalizeAccountColor(r.FormValue("color"))
	if !ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "choose a valid hex color"})
		return
	}

	if err := h.accountStore.UpdateAccountColor(r.Context(), h.userID(r.Context()), accountID, color); err != nil {
		w.Header().Set("Content-Type", "application/json")
		if err == sql.ErrNoRows {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": "account not found"})
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"error": i18n.T(r.Context(), "server.msg.failed_to_update_account_color")})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"color": color})
}

func (h *Handler) handleAccountSignatures(w http.ResponseWriter, r *http.Request) {
	accountID := r.PathValue("id")
	if accountID == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.account_id_required"), http.StatusBadRequest)
		return
	}
	if !h.requireOwnedAccount(w, r, accountID) {
		return
	}
	ctx := r.Context()
	userID := h.userID(ctx)
	settings, err := h.db.GetAccountSignatureSettings(ctx, userID, accountID)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.account_not_found"), http.StatusNotFound)
		return
	}
	signatures, err := h.db.ListSignatures(ctx, userID)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_signatures"), http.StatusInternalServerError)
		return
	}
	withSignatureFormats(signatures)
	mode := r.URL.Query().Get("mode")
	var defaultSignature *models.Signature
	if sig, ok, err := h.db.GetComposeSignature(ctx, userID, accountID, mode); err == nil && ok {
		defaultSignature = sig
	}
	// An identity with a signature of its own uses it in place of the
	// account's, whatever the account would insert.
	if identityID := strings.TrimSpace(r.URL.Query().Get("identity")); identityID != "" {
		identity, err := h.db.GetAccountIdentity(ctx, userID, accountID, identityID)
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, i18n.T(r.Context(), "server.error.identity_not_found"), http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_identity"), http.StatusInternalServerError)
			return
		}
		if identity.SignatureID != "" {
			if sig, err := h.db.GetSignature(ctx, userID, identity.SignatureID); err == nil {
				defaultSignature = &sig
			}
		}
	}
	if defaultSignature != nil {
		defaultSignature.Format = signatureFormat(*defaultSignature)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"signatures":        signatures,
		"settings":          settings,
		"default_signature": defaultSignature,
	})
}

func (h *Handler) handleManageAccountSignatures(w http.ResponseWriter, r *http.Request) {
	accountID := r.PathValue("id")
	if accountID == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.account_id_required"), http.StatusBadRequest)
		return
	}
	if !h.requireOwnedAccount(w, r, accountID) {
		return
	}
	ctx := r.Context()
	userID := h.userID(ctx)
	settings, err := h.db.GetAccountSignatureSettings(ctx, userID, accountID)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.account_not_found"), http.StatusNotFound)
		return
	}
	account, err := h.ownedAccount(ctx, accountID)
	if err != nil || account == nil {
		http.Error(w, i18n.T(r.Context(), "server.error.account_not_found"), http.StatusNotFound)
		return
	}
	signatures, err := h.db.ListSignatures(ctx, userID)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_signatures"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html")
	views.AccountSignaturesDialog(models.AccountSignatureData{Account: *account, Signatures: withSignatureFormats(signatures), Settings: settings}).Render(ctx, w)
}

func (h *Handler) handleManageSignaturesSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accounts, _ := h.db.GetAccounts(ctx, h.userID(ctx))
	w.Header().Set("Content-Type", "text/html")
	// The dialog refreshes itself after a signature is added or renamed; it
	// names the account it was showing so the Accounts tab stays on it.
	views.ComposeSignaturesManager(h.buildAccountSignatureData(ctx, accounts), r.URL.Query().Get("account")).Render(ctx, w)
}

func (h *Handler) handleSaveSignature(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid form data"})
		return
	}
	htmlBody := strings.TrimSpace(r.FormValue("html_body"))
	textBody := strings.TrimSpace(r.FormValue("text_body"))
	if r.FormValue("format") == "markdown" {
		// Written in Markdown: the text is the Markdown, and the HTML the
		// one it makes, so the signature works in every format.
		var err error
		if htmlBody, err = signatureMarkdownHTML(textBody); err != nil {
			log.Printf("signature: %v", err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": i18n.T(r.Context(), "compose.markdown.render_failed")})
			return
		}
	} else {
		if htmlBody == "" && textBody != "" {
			htmlBody = plainTextToSignatureHTML(textBody)
		}
		if htmlBody != "" {
			htmlBody = string(message.SanitizeHTML([]byte(htmlBody)))
		}
		if textBody == "" {
			textBody = signatureHTMLToText(htmlBody)
		}
	}
	sig, err := h.db.SaveSignatureGuarded(r.Context(), h.userID(r.Context()), models.Signature{
		ID:       strings.TrimSpace(r.FormValue("id")),
		Name:     r.FormValue("name"),
		HTMLBody: htmlBody,
		TextBody: textBody,
	}, h.signatureGuard)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": serverText(r.Context(), err.Error())})
		return
	}
	sig.Format = signatureFormat(sig)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(sig)
}

// signatureMarkdownHTML is the HTML a signature written in Markdown is
// saved with: the HTML a message's Markdown makes, cleaned as any
// signature's HTML is.
func signatureMarkdownHTML(text string) (string, error) {
	html, err := composeMarkdownHTML(text)
	if err != nil || html == "" {
		return "", err
	}
	return string(message.SanitizeHTML([]byte(html))), nil
}

// signatureFormat is "markdown" for a signature written in Markdown, whose
// HTML is the one its text makes, and "" for any other.
func signatureFormat(sig models.Signature) string {
	if strings.TrimSpace(sig.HTMLBody) == "" || strings.TrimSpace(sig.TextBody) == "" {
		return ""
	}
	if want, err := signatureMarkdownHTML(sig.TextBody); err != nil || strings.TrimSpace(want) != strings.TrimSpace(sig.HTMLBody) {
		return ""
	}
	return "markdown"
}

// withSignatureFormats says of each signature whether it was written in
// Markdown, for the signature editor and compose.
func withSignatureFormats(signatures []models.Signature) []models.Signature {
	for i := range signatures {
		signatures[i].Format = signatureFormat(signatures[i])
	}
	return signatures
}

func (h *Handler) handleDeleteSignature(w http.ResponseWriter, r *http.Request) {
	signatureID := r.PathValue("id")
	if signatureID == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.signature_id_required"), http.StatusBadRequest)
		return
	}
	if err := h.db.DeleteSignatureGuarded(r.Context(), h.userID(r.Context()), signatureID, h.signatureGuard); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_delete_signature"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "deleted"})
}

func (h *Handler) handleSaveAccountSignatureSettings(w http.ResponseWriter, r *http.Request) {
	if !h.requireOwnedAccount(w, r, r.PathValue("id")) {
		return
	}
	if err := r.ParseForm(); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid form data"})
		return
	}
	// Picking a signature turns it on and "No signature" turns it off, so
	// whether one is used follows the choice.
	settings := models.AccountSignatureSettings{
		AccountID:          r.PathValue("id"),
		NewSignatureID:     r.FormValue("new_signature_id"),
		ReplySignatureID:   r.FormValue("reply_signature_id"),
		ForwardSignatureID: r.FormValue("forward_signature_id"),
		NewEnabled:         strings.TrimSpace(r.FormValue("new_signature_id")) != "",
		ReplyEnabled:       strings.TrimSpace(r.FormValue("reply_signature_id")) != "",
		ForwardEnabled:     strings.TrimSpace(r.FormValue("forward_signature_id")) != "",
		ReplyPlacement:     r.FormValue("reply_placement"),
		ForwardPlacement:   r.FormValue("forward_placement"),
	}
	if err := h.db.SaveAccountSignatureSettingsGuarded(r.Context(), h.userID(r.Context()), settings, h.signatureGuard); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": i18n.T(r.Context(), "server.msg.failed_to_save_signature_settings")})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "saved"})
}

func plainTextToSignatureHTML(text string) string {
	lines := strings.Split(template.HTMLEscapeString(text), "\n")
	return "<p>" + strings.Join(lines, "<br>") + "</p>"
}

func signatureHTMLToText(raw string) string {
	replacer := strings.NewReplacer("<br>", "\n", "<br/>", "\n", "<br />", "\n", "</p>", "\n", "</div>", "\n")
	raw = replacer.Replace(raw)
	var b strings.Builder
	inTag := false
	for _, r := range raw {
		switch r {
		case '<':
			inTag = true
		case '>':
			inTag = false
		default:
			if !inTag {
				b.WriteRune(r)
			}
		}
	}
	return strings.TrimSpace(html.UnescapeString(b.String()))
}

func (h *Handler) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	accountID := r.PathValue("id")
	if accountID == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.account_id_required"), http.StatusBadRequest)
		return
	}
	if !h.requireOwnedAccount(w, r, accountID) {
		return
	}
	if provider, err := h.db.GetAccountProvider(r.Context(), accountID); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.account_unavailable"), http.StatusInternalServerError)
		return
	} else if provider == providers.ProviderLocal {
		http.Error(w, serverText(r.Context(), localFoldersNoDelete), http.StatusConflict)
		return
	}

	h.closeBodyClient(accountID)
	h.syncer.StopAccount(accountID)
	if err := h.accountStore.MarkAccountDeleting(r.Context(), accountID); err != nil {
		http.Error(w, serverText(r.Context(), fmt.Sprintf("mark account deleting: %v", err)), http.StatusInternalServerError)
		return
	}

	go func(id string) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()

		if err := h.cleanupDeletingAccount(ctx, id); err != nil {
			log.Printf("delete account %s failed: %v", id, err)
			return
		}

		log.Printf("delete account %s complete", id)
	}(accountID)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{"status": "accepted", "account_id": accountID})
}

func (h *Handler) handleAccountDeletionStatus(w http.ResponseWriter, r *http.Request) {
	accountID := strings.TrimSpace(r.PathValue("id"))
	if accountID == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.account_id_required"), http.StatusBadRequest)
		return
	}
	status, err := h.accountStore.AccountDeletionStatus(r.Context(), h.userID(r.Context()), accountID)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.check_account_deletion_status"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": status})
}

func (h *Handler) handleTestAccount(w http.ResponseWriter, r *http.Request) {
	accountID := r.PathValue("id")
	if accountID == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.account_id_required"), http.StatusBadRequest)
		return
	}
	if !h.requireOwnedAccount(w, r, accountID) {
		return
	}

	cfg, err := h.accountStore.GetConfig(r.Context(), accountID)
	if err != nil {
		http.Error(w, serverText(r.Context(), fmt.Sprintf("get config: %v", err)), http.StatusNotFound)
		return
	}

	switch strings.ToLower(strings.TrimSpace(cfg.Provider)) {
	case providers.ProviderGmail:
		h.writeConnectionTestResults(w, r, h.testGmailAPIMail(r.Context(), accountID), accountID)
		return
	case providers.ProviderOutlook:
		h.writeConnectionTestResults(w, r, h.testOutlookGraphMail(r.Context(), accountID), accountID)
		return
	case providers.ProviderJMAP:
		password, err := h.accountStore.DecryptPassword(r.Context(), accountID)
		if err != nil {
			http.Error(w, serverText(r.Context(), fmt.Sprintf("get credentials: %v", err)), http.StatusInternalServerError)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		h.writeConnectionTestResults(w, r, []models.ConnectionTestResult{mail.JMAPConnectionTestResult(ctx, cfg, password)}, accountID)
		return
	}

	password, err := h.resolvePassword(r.Context(), cfg, accountID)
	if err != nil {
		http.Error(w, serverText(r.Context(), fmt.Sprintf("get credentials: %v", err)), http.StatusInternalServerError)
		return
	}

	results := []models.ConnectionTestResult{}

	imapErr := runAccountConnectionTest(r.Context(), accountConnectionTestRetryDelay, func() error {
		return imap.TestConnection(r.Context(), cfg, password)
	})
	imapResult := models.ConnectionTestResult{
		Service: "imap",
		Message: fmt.Sprintf("%s:%d (%s)", cfg.IMAPHost, cfg.IMAPPort, cfg.IMAPTLSMode),
	}
	if imapErr != nil {
		imapResult.Error = serverText(r.Context(), imapErr.Error())
	} else {
		imapResult.Success = true
		imapResult.Message = i18n.T(r.Context(), "server.msg.connection_successful")
	}
	results = append(results, imapResult)

	smtpPassword := password
	if cfg.SmtpUsername != "" {
		smtpPw, err := h.accountStore.DecryptSmtpPassword(r.Context(), accountID)
		if err != nil {
			http.Error(w, serverText(r.Context(), fmt.Sprintf("decrypt smtp password: %v", err)), http.StatusInternalServerError)
			return
		}
		smtpPassword = smtpPw
	}

	smtpErr := runAccountConnectionTest(r.Context(), accountConnectionTestRetryDelay, func() error {
		return smtpclient.TestConnection(r.Context(), cfg, smtpPassword)
	})
	smtpResult := models.ConnectionTestResult{
		Service: "smtp",
		Message: fmt.Sprintf("%s:%d (%s)", cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPTLSMode),
	}
	if smtpErr != nil {
		smtpResult.Error = serverText(r.Context(), smtpErr.Error())
	} else {
		smtpResult.Success = true
		smtpResult.Message = i18n.T(r.Context(), "server.msg.connection_successful")
	}
	results = append(results, smtpResult)

	h.writeConnectionTestResults(w, r, results, accountID)
}

func (h *Handler) writeConnectionTestResults(w http.ResponseWriter, r *http.Request, results []models.ConnectionTestResult, accountID string) {
	w.Header().Set("Content-Type", "text/html")
	wizardType := r.URL.Query().Get("wizard")
	if wizardType == "check" {
		// The edit wizard's test step for accounts whose mail settings can't be
		// typed in, such as Gmail or Outlook: it tests the saved connection.
		writeAccountTestResults(w, r, results)
		return
	}
	if wizardType != "" {
		views.ConnectionTestResults(results, accountID, wizardType).Render(r.Context(), w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"results": results,
	})
}

func (h *Handler) handleSettings(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/settings" {
		http.Redirect(w, r, "/settings/accounts", http.StatusMovedPermanently)
		return
	}
	ctx := r.Context()
	accounts, _ := h.db.GetAccounts(ctx, h.userID(ctx))
	displayAccounts, err := h.db.GetAccountsIncludingDeleting(ctx, h.userID(ctx))
	if err != nil {
		displayAccounts = accounts
	}
	syncSettings := h.buildSyncSettings(ctx, accounts)
	h.applySyncMinimum(ctx, h.userID(ctx), &syncSettings)
	uiSettings := h.db.GetUISettings(ctx, h.userID(ctx))
	signatureData := h.buildAccountSignatureData(ctx, accounts)
	ctx = views.ContextWithAccountAdding(ctx, h.accountAdding(ctx, h.userID(ctx), displayAccounts))

	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("Content-Type", "text/html")
		if r.Header.Get("HX-Target") == "settings-content" {
			views.SettingsPage(displayAccounts, syncSettings, "accounts", uiSettings, signatureData).Render(ctx, w)
			return
		}
		views.SettingsPartial(displayAccounts, syncSettings, "accounts", uiSettings, signatureData).Render(ctx, w)
		return
	}

	views.SettingsLayout(displayAccounts, syncSettings, "accounts", uiSettings, signatureData).Render(ctx, w)
}

// handleSettingsSearch sends the settings the person has, for the search
// field in the Settings sidebar.
func (h *Handler) handleSettingsSearch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope := views.SettingsSearchScope{
		SignIn:            h.auth != nil && h.auth.IsEnabled(),
		OwnerMailSecurity: h.ownerManagesMailSecurity(),
	}
	if store := h.proxyStore(); store != nil && !scope.OwnerMailSecurity {
		allowed, err := store.PeopleMayAddOutboundProxiesFor(ctx, h.userID(ctx))
		if err != nil {
			log.Printf("read the proxy policy for settings search: %v", err)
			http.Error(w, i18n.T(ctx, "server.error.failed_to_load_security_settings"), http.StatusInternalServerError)
			return
		}
		scope.OwnProxies = allowed
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.SettingsSearchResults(scope).Render(ctx, w)
}

func (h *Handler) handleSettingsTab(w http.ResponseWriter, r *http.Request) {
	tab := r.PathValue("tab")
	if tab != "accounts" && tab != "sync" && tab != "rules" && tab != "operations" && tab != "contacts" && tab != "appearance" && tab != "regional" && tab != "compose-display" && tab != "security" && tab != "advanced" && tab != "export-import" && tab != "about" {
		http.NotFound(w, r)
		return
	}
	if tab == "security" {
		if h.auth == nil || !h.auth.IsEnabled() {
			h.renderOpenSecurityTab(w, r)
			return
		}
		h.renderPasswordSecurityTab(w, r, http.StatusOK, nil)
		return
	}
	if h.userStorage != nil {
		h.handleUserSyncSettingsView(w, r, tab)
		return
	}
	ctx := r.Context()
	accounts, _ := h.db.GetAccounts(ctx, h.userID(ctx))
	displayAccounts := accounts
	if tab == "accounts" {
		if includingDeleting, err := h.db.GetAccountsIncludingDeleting(ctx, h.userID(ctx)); err == nil {
			displayAccounts = includingDeleting
		}
		h.markOutlookMailAccess(ctx, h.userID(ctx), displayAccounts)
	}
	syncSettings := h.buildSyncSettings(ctx, accounts)
	h.applySyncMinimum(ctx, h.userID(ctx), &syncSettings)
	uiSettings := h.db.GetUISettings(ctx, h.userID(ctx))
	signatureData := h.buildAccountSignatureData(ctx, accounts)
	switch tab {
	case "accounts":
		ctx = views.ContextWithAccountAdding(ctx, h.accountAdding(ctx, h.userID(ctx), displayAccounts))
	case "export-import":
		ctx = views.ContextWithDataTransfersOff(ctx, h.dataTransfersOff(ctx, h.userID(ctx)))
	}

	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("Content-Type", "text/html")
		if r.Header.Get("HX-Target") == "settings-content" {
			views.SettingsPage(displayAccounts, syncSettings, tab, uiSettings, signatureData).Render(ctx, w)
			return
		}
		views.SettingsPartial(displayAccounts, syncSettings, tab, uiSettings, signatureData).Render(ctx, w)
		return
	}

	views.SettingsLayout(displayAccounts, syncSettings, tab, uiSettings, signatureData).Render(ctx, w)
}

func (h *Handler) renderPasswordSecurityTab(w http.ResponseWriter, r *http.Request, status int, override *views.PasswordSecurityData) {
	ctx := r.Context()
	user := auth.GetCurrentUser(ctx)
	if user == nil {
		http.Error(w, i18n.T(r.Context(), "server.error.authentication_required"), http.StatusUnauthorized)
		return
	}
	managementSurface := r.URL.Path == auth.ManagementAccountPath && user.IsManagement()
	loginPath := "/login"
	if managementSurface {
		loginPath = "/admin/login"
	}
	access, err := h.auth.GetSecuritySettingsAccess(ctx, auth.GetSessionToken(r))
	if errors.Is(err, auth.ErrSecuritySessionInvalid) {
		auth.ClearSessionCookie(w, h.auth.Config().SecureCookies)
		http.Redirect(w, r, loginPath, http.StatusSeeOther)
		return
	}
	if err != nil {
		log.Printf("authorize security settings access: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_security_settings"), http.StatusInternalServerError)
		return
	}
	// Verifying here may lead back to the page that sent the user to do it.
	returnTo := ""
	if !managementSurface {
		returnTo = securityVerificationReturnTo(r.FormValue("return_to"))
	}
	if access.StepUpFresh && returnTo != "" && r.Method == http.MethodGet {
		http.Redirect(w, r, returnTo, http.StatusSeeOther)
		return
	}
	if !access.StepUpFresh {
		data := views.PasswordSecurityVerificationData{
			HasTOTP:    access.HasTOTP,
			HasPasskey: access.HasPasskey,
			ReturnTo:   returnTo,
			CSRFTokens: map[string]string{},
		}
		if access.HasTOTP {
			data.CSRFTokens[securityStepUpPath] = auth.CSRFToken(ctx, http.MethodPost, securityStepUpPath)
		}
		if access.HasPasskey {
			data.CSRFTokens[securityPasskeyStepUpStartPath] = auth.CSRFToken(ctx, http.MethodPost, securityPasskeyStepUpStartPath)
			data.CSRFTokens[securityPasskeyStepUpFinishPath] = auth.CSRFToken(ctx, http.MethodPost, securityPasskeyStepUpFinishPath)
		}
		if !access.HasTOTP && !access.HasPasskey {
			data.CSRFTokens["/auth/logout"] = auth.CSRFToken(ctx, http.MethodPost, "/auth/logout")
		}
		if override != nil {
			data.Message = serverText(r.Context(), override.Message)
			data.MessageIsError = override.MessageIsError
		} else if r.URL.Query().Get("challenge_expired") == "1" {
			data.Message = i18n.T(r.Context(), "server.msg.that_security_change_expired_or_was_replaced_alt")
			data.MessageIsError = true
		}

		uiSettings, err := h.securityUISettings(ctx, h.userID(ctx))
		if err != nil {
			log.Printf("load security display preferences: %v", err)
			http.Error(w, i18n.T(r.Context(), "server.error.user_settings_unavailable"), http.StatusServiceUnavailable)
			return
		}
		if !managementSurface {
			data.RemoteImages = views.RemoteImagesSetting(uiSettings)
		}
		var page bytes.Buffer
		if managementSurface {
			err = views.AdminAccountShell(uiSettings, views.PasswordSecurityVerification(data)).Render(ctx, &page)
		} else if r.Header.Get("HX-Request") == "true" {
			if err := views.PasswordSecurityVerificationPartial(data).Render(ctx, &page); err != nil {
				log.Printf("render security verification partial: %v", err)
				http.Error(w, i18n.T(r.Context(), "server.error.failed_to_render_security_settings"), http.StatusInternalServerError)
				return
			}
		} else {
			err = views.PasswordSecurityVerificationLayout(uiSettings, data).Render(ctx, &page)
		}
		if err != nil {
			log.Printf("render security verification layout: %v", err)
			http.Error(w, i18n.T(r.Context(), "server.error.failed_to_render_security_settings"), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_, _ = page.WriteTo(w)
		return
	}
	hasPassword, err := h.auth.HasPasswordCredential(ctx, user.ID)
	if err != nil {
		log.Printf("load password security settings: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_security_settings"), http.StatusInternalServerError)
		return
	}
	summary, err := h.auth.GetSecurityFactorSummary(ctx, auth.GetSessionToken(r))
	if err != nil {
		log.Printf("load authentication-factor security settings: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_security_settings"), http.StatusInternalServerError)
		return
	}
	var identities []auth.FederatedIdentitySummary
	if !managementSurface {
		identities, err = h.auth.ListFederatedIdentities(ctx, user.ID)
		if err != nil {
			log.Printf("load federated identity security settings: %v", err)
			http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_security_settings"), http.StatusInternalServerError)
			return
		}
	}
	sessions, err := h.auth.ListSecuritySessionPage(ctx, auth.GetSessionToken(r), 1)
	if errors.Is(err, auth.ErrRecentStepUpRequired) {
		http.Redirect(w, r, "/settings/security?verification_required=1", http.StatusSeeOther)
		return
	}
	if errors.Is(err, auth.ErrSecuritySessionInvalid) {
		auth.ClearSessionCookie(w, h.auth.Config().SecureCookies)
		http.Redirect(w, r, loginPath, http.StatusSeeOther)
		return
	}
	if err != nil {
		log.Printf("load security session history: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_security_settings"), http.StatusInternalServerError)
		return
	}
	securityEventOverview, err := h.auth.GetSecurityEventOverview(ctx, auth.GetSessionToken(r))
	if errors.Is(err, auth.ErrRecentStepUpRequired) {
		http.Redirect(w, r, "/settings/security?verification_required=1", http.StatusSeeOther)
		return
	}
	if errors.Is(err, auth.ErrSecuritySessionInvalid) {
		auth.ClearSessionCookie(w, h.auth.Config().SecureCookies)
		http.Redirect(w, r, loginPath, http.StatusSeeOther)
		return
	}
	if err != nil {
		log.Printf("load security event history: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_security_settings"), http.StatusInternalServerError)
		return
	}
	data := views.PasswordSecurityData{
		LoginUsername: user.Username,
		HasPassword:   hasPassword,
		HasTOTP:       summary.HasTOTP, HasPasskey: summary.HasPasskey,
		RequiresMFA:                 summary.RequiresMFA,
		PasskeyTOTPRequired:         summary.PasskeyTOTPRequired,
		PasskeyTOTPLocked:           summary.PasskeyTOTPLocked,
		PasskeyOnlySession:          summary.PasskeyOnlySession,
		PasskeyCountsAsSecondFactor: summary.PasskeyCountsAsSecondFactor,
		RecoveryCodesRemaining:      summary.RecoveryCodesRemaining,
		StepUpFresh:                 summary.StepUpFresh, CanDisableTOTP: summary.CanDisableTOTP,
		DisableTOTPReason:       authText(ctx, summary.DisableTOTPReason),
		CSRFTokens:              map[string]string{},
		GoogleLoginAvailable:    !managementSurface && h.auth.HasGoogleLogin(),
		MicrosoftLoginAvailable: !managementSurface && h.auth.HasMicrosoftLogin(),
		OIDCLoginAvailable:      !managementSurface && h.auth.HasOIDCLogin(),
		OIDCLoginName:           h.auth.OIDCLoginName(),
	}
	if !managementSurface {
		if login := h.ownMailLogin(ctx, user.ID); !login.Changed {
			data.LoginMailAddress = login.Address
		}
	}
	if data.PasswordMinimum, err = h.auth.PasswordMinimumLength(ctx, user.ID); err != nil {
		log.Printf("read the password minimum for security settings: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_security_settings"), http.StatusInternalServerError)
		return
	}
	data.MailSecurity, err = h.ownerMailSecurityData(r)
	if err != nil {
		log.Printf("load personal mail security exceptions: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_security_settings"), http.StatusInternalServerError)
		return
	}
	if data.OwnProxies, data.UnusedOwnProxies, err = h.ownProxiesData(r); err != nil {
		log.Printf("load own proxies: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_security_settings"), http.StatusInternalServerError)
		return
	}
	data.Passkeys = passkeySecurityViewData(ctx, summary.Passkeys)
	data.FederatedIdentities = federatedIdentityViewData(ctx, identities)
	data.Sessions, data.SessionsTruncated = securitySessionViewData(ctx, sessions, data.OIDCLoginName)
	data.SecurityEventCount = securityEventOverview.TotalEvents
	for _, session := range data.Sessions {
		if session.RevokePath != "" {
			data.CanRevokeOtherSessions = true
			break
		}
	}
	if current := auth.GetCurrentSession(ctx); current != nil && !data.CanRevokeOtherSessions {
		// A device keeps its notifications when its session runs out of time.
		if data.CanRevokeOtherSessions, err = h.db.OtherWebPushDevices(ctx, user.ID, current.ID); err != nil {
			log.Printf("load notification devices for security settings: %v", err)
			http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_security_settings"), http.StatusInternalServerError)
			return
		}
	}
	data.SignOutEndsAIAccess = h.mcpEnabled()
	for _, path := range []string{
		passwordChangePath, securityStepUpPath, securityTOTPStartPath, securityTOTPConfirmPath,
		securityTOTPDisablePath, securityPasskeyTOTPPath, securityRecoveryStartPath, securityRecoveryCompletePath,
		securityRecoveryRevokePath, securityManagementCancelPath, securityPasskeyStartPath,
		securityPasskeyFinishPath, securityPasskeyStepUpStartPath, securityPasskeyStepUpFinishPath,
		securityGoogleIdentityLinkPath, securityMicrosoftIdentityLinkPath, securityOIDCIdentityLinkPath,
	} {
		data.CSRFTokens[path] = auth.CSRFToken(ctx, http.MethodPost, path)
	}
	for _, passkey := range data.Passkeys {
		path := "/settings/security/passkeys/" + passkey.ID + "/remove"
		data.CSRFTokens[path] = auth.CSRFToken(ctx, http.MethodPost, path)
	}
	for _, identity := range data.FederatedIdentities {
		if identity.UnlinkPath != "" {
			data.CSRFTokens[identity.UnlinkPath] = auth.CSRFToken(ctx, http.MethodPost, identity.UnlinkPath)
		}
	}
	if data.CanRevokeOtherSessions {
		data.CSRFTokens[securitySessionRevokeOthersPath] = auth.CSRFToken(ctx, http.MethodPost, securitySessionRevokeOthersPath)
	}
	for _, session := range data.Sessions {
		if session.RevokePath != "" {
			data.CSRFTokens[session.RevokePath] = auth.CSRFToken(ctx, http.MethodPost, session.RevokePath)
		}
	}
	data.CSRFToken = data.CSRFTokens[passwordChangePath]
	challengeToken := auth.GetSecurityChallengeToken(r)
	if challengeToken != "" {
		if state, stateErr := h.auth.GetTOTPManagement(
			ctx, challengeToken, auth.GetSessionToken(r), h.auth.Config().BaseURL,
		); stateErr == nil {
			data.TOTPManagement = totpManagementViewData(state)
		} else if state, recoveryErr := h.auth.GetRecoveryCodeReplacement(
			ctx, challengeToken, auth.GetSessionToken(r), h.auth.Config().BaseURL,
		); recoveryErr == nil {
			data.RecoveryReplacementPending = true
			data.RecoveryBatchID = state.BatchID
		} else if !errors.Is(stateErr, auth.ErrRecentStepUpRequired) && !errors.Is(recoveryErr, auth.ErrRecentStepUpRequired) {
			auth.ClearSecurityChallengeCookie(w, h.auth.Config().SecureCookies)
		}
	}
	if override != nil {
		data.Message = serverText(r.Context(), override.Message)
		data.MessageIsError = override.MessageIsError
		if override.TOTPManagement != nil {
			data.TOTPManagement = override.TOTPManagement
		}
		if override.RecoveryReplacementPending {
			data.RecoveryReplacementPending = true
			data.RecoveryBatchID = override.RecoveryBatchID
			data.RecoveryCodes = append([]string(nil), override.RecoveryCodes...)
		}
	} else {
		switch {
		case r.URL.Query().Get("password_changed") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.password_changed_other_signed_in_devices_were")
		case r.URL.Query().Get("verification_required") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.verify_this_session_before_changing_the_password")
			data.MessageIsError = true
		case r.URL.Query().Get("verified") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.security_verification_complete_sensitive_actions_are_available")
		case r.URL.Query().Get("totp_replaced") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.authenticator_replaced_other_signed_in_devices_were")
		case r.URL.Query().Get("totp_enrolled") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.authenticator_enabled_generate_and_save_recovery_codes")
		case r.URL.Query().Get("totp_disabled") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.authenticator_disabled_and_recovery_codes_revoked_other")
		case r.URL.Query().Get("recovery_replaced") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.recovery_codes_replaced_the_previous_unused_codes")
		case r.URL.Query().Get("recovery_revoked") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.all_unused_recovery_codes_were_revoked")
		case r.URL.Query().Get("passkey_added") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.passkey_added_you_can_register_another_device")
		case r.URL.Query().Get("passkey_removed") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.passkey_removed_other_signed_in_devices_were")
		case r.URL.Query().Get("session_revoked") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.session_signed_out")
		case r.URL.Query().Get("other_sessions_revoked") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.other_active_sessions_signed_out")
		case r.URL.Query().Get("other_sessions_unchanged") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.no_other_active_sessions_needed_signing_out")
		case r.URL.Query().Get("session_unavailable") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.that_session_is_no_longer_active")
		case r.URL.Query().Get("google_linked") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.google_sign_in_connected_you_can_now")
		case r.URL.Query().Get("google_unlinked") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.google_sign_in_disconnected_that_identity_can")
		case r.URL.Query().Get("google_link_failed") == "1":
			data.Message = serverText(r.Context(), "Google sign-in could not be connected. Disconnect your current Google identity before choosing another. The selected identity must not belong to another Gofer account, and the request must still be valid.")
			data.MessageIsError = true
		case r.URL.Query().Get("microsoft_linked") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.microsoft_sign_in_connected_you_can_now")
		case r.URL.Query().Get("microsoft_unlinked") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.microsoft_sign_in_disconnected_that_identity_can")
		case r.URL.Query().Get("microsoft_link_failed") == "1":
			data.Message = serverText(r.Context(), "Microsoft sign-in could not be connected. Disconnect your current Microsoft identity before choosing another. The selected identity must not belong to another Gofer account, and the request must still be valid.")
			data.MessageIsError = true
		case r.URL.Query().Get("oidc_linked") == "1":
			data.Message = data.OIDCLoginName + " sign-in connected. You can now use that identity to sign in to this Gofer account."
		case r.URL.Query().Get("oidc_unlinked") == "1":
			data.Message = data.OIDCLoginName + " sign-in disconnected. That identity can no longer sign in to this Gofer account."
		case r.URL.Query().Get("oidc_link_failed") == "1":
			data.Message = data.OIDCLoginName + " sign-in could not be connected. It may already belong to another Gofer account, or the request may have expired."
			data.MessageIsError = true
		case r.URL.Query().Get("challenge_expired") == "1":
			data.Message = i18n.T(r.Context(), "server.msg.that_security_change_expired_or_was_replaced")
			data.MessageIsError = true
		case r.URL.Query().Get("method_not_allowed") == "1":
			data.Message = i18n.T(r.Context(), "auth.setup.method_not_allowed")
			data.MessageIsError = true
		}
	}

	uiSettings, err := h.securityUISettings(ctx, h.userID(ctx))
	if err != nil {
		log.Printf("load security display preferences: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.user_settings_unavailable"), http.StatusServiceUnavailable)
		return
	}
	if !managementSurface {
		data.RemoteImages = views.RemoteImagesSetting(uiSettings)
	}
	var page bytes.Buffer
	if managementSurface {
		err = views.AdminAccountShell(uiSettings, views.PasswordSecuritySettings(data)).Render(ctx, &page)
	} else if r.Header.Get("HX-Request") == "true" {
		if err := views.PasswordSecurityPartial(data).Render(ctx, &page); err != nil {
			log.Printf("render password security partial: %v", err)
			http.Error(w, i18n.T(r.Context(), "server.error.failed_to_render_security_settings"), http.StatusInternalServerError)
			return
		}
	} else {
		err = views.PasswordSecurityLayout(uiSettings, data).Render(ctx, &page)
	}
	if err != nil {
		log.Printf("render password security layout: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_render_security_settings"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = page.WriteTo(w)
}

func (h *Handler) buildAccountSignatureData(ctx context.Context, accounts []models.Account) []models.AccountSignatureData {
	userID := h.userID(ctx)
	signatures, _ := h.db.ListSignatures(ctx, userID)
	withSignatureFormats(signatures)
	data := make([]models.AccountSignatureData, 0, len(accounts))
	for _, account := range accounts {
		if account.Provider == providers.ProviderLocal {
			// Mail isn't sent from Local folders.
			continue
		}
		settings, _ := h.db.GetAccountSignatureSettings(ctx, userID, account.ID)
		data = append(data, models.AccountSignatureData{Account: account, Signatures: signatures, Settings: settings})
	}
	return data
}

func (h *Handler) buildSyncSettings(ctx context.Context, accounts []models.Account) models.SyncSettings {
	syncInterval := h.db.GetSyncInterval(ctx, h.userID(ctx))

	var accountStatuses, unifiedAccounts []models.AccountSyncStatus
	for _, account := range accounts {
		if account.EmailSyncEnabled && !account.IsDeleting && !account.Hidden {
			unifiedAccounts = append(unifiedAccounts, models.AccountSyncStatus{
				AccountID: account.ID, AccountName: account.Name, AccountEmail: account.Email,
				Provider: account.Provider, Color: account.Color, Initials: account.Initials,
			})
		}
		if !account.EmailSyncEnabled || account.Provider == providers.ProviderLocal {
			continue
		}
		folders, err := h.db.GetFoldersForAccount(ctx, account.ID)
		if err != nil {
			continue
		}

		idleFolderIDs := h.db.GetIdleFolderIDsForAccount(ctx, h.userID(ctx), account.ID)
		var idleRuntime map[string]mail.IDLEFolderRuntimeStatus
		if h.userIdleStatuses != nil {
			idleRuntime = h.userIdleStatuses[account.ID]
		} else if h.syncer != nil {
			idleRuntime = h.syncer.IDLEFolderStatuses(account.ID)
		}

		var status models.AccountSyncStatus
		status.AccountID = account.ID
		status.AccountName = account.Name
		status.AccountEmail = account.Email
		status.Provider = account.Provider
		status.Color = account.Color
		status.Initials = account.Initials
		status.Paused = account.SyncPaused

		var ranks map[string]int
		// Outlook's IMAP IDLE folders are watched over IMAP too, with the same
		// limit on how many the server allows.
		if account.Provider == providers.ProviderIMAP || account.Provider == providers.ProviderOutlook {
			ranks, _ = h.db.IdleFolderRanks(ctx, h.userID(ctx), account.ID)
			limit := &models.IdleLimitStatus{IdleConnectionLimit: models.IdleConnectionLimit{Limit: imap.IdleMailboxStart()}}
			if learned, found, err := h.db.GetIdleConnectionLimit(ctx, account.ID); err == nil && found {
				limit.IdleConnectionLimit, limit.Learned = learned, true
			}
			status.IdleLimit = limit
		}

		folderStatuses := make([]models.FolderSyncStatus, 0, len(folders))
		for _, f := range folders {
			// A shared Outlook mailbox is checked on its own schedule and
			// can't be watched with IDLE, so it has no place in these zones.
			if f.GraphMailbox != "" {
				continue
			}
			lastSynced := ""
			if f.LastIncrementalAt.Valid {
				lastSynced = formatSyncTime(ctx, f.LastIncrementalAt.Time)
			} else if f.LastFullSyncAt.Valid {
				lastSynced = formatSyncTime(ctx, f.LastFullSyncAt.Time)
			}

			name := f.Role
			if strings.TrimSpace(f.RemoteID) != "" {
				name = f.RemoteID
			}

			configuredIDLE := idleFolderIDs[f.ID]
			runtime, hasRuntime := idleRuntime[f.ID]
			// A paused account watches no folder, and nothing is wrong with it.
			if h.userIdleStatuses != nil && configuredIDLE && !hasRuntime && !account.SyncPaused {
				runtime.Reason = i18n.T(ctx, "server.msg.real_time_notifications_are_unavailable_periodic_polling")
				hasRuntime = true
			}
			effectiveIDLE, fallbackReason, retryAt := effectiveIDLEFolderStatus(configuredIDLE, runtime, hasRuntime)

			folderStatuses = append(folderStatuses, models.FolderSyncStatus{
				ID:                 f.ID,
				Name:               name,
				FolderName:         f.Name,
				RemoteID:           f.RemoteID,
				Icon:               folderIconFromRole(f.Role),
				Role:               f.Role,
				LastSyncedAt:       lastSynced,
				MessageCount:       f.TotalCount,
				IsIDLE:             configuredIDLE,
				EffectiveIDLE:      effectiveIDLE,
				IDLEFallbackReason: fallbackReason,
				IDLERetryAt:        retryAt,
				IdleRank:           idleFolderRank(ranks, f.ID),
			})
		}
		status.Folders = folderStatuses
		if account.Provider == providers.ProviderOutlook {
			status.OutlookPush = h.outlookPushSettings(ctx, account.ID)
			for _, runtime := range idleRuntime {
				if runtime.ReasonCode == "sign_in_required" {
					status.OutlookPush.SignInRequired = true
				}
			}
		}

		accountStatuses = append(accountStatuses, status)
	}

	return models.SyncSettings{
		SyncIntervalMinutes: syncInterval,
		Accounts:            accountStatuses,
		UnifiedAccounts:     unifiedAccounts,
	}
}

func effectiveIDLEFolderStatus(configured bool, runtime mail.IDLEFolderRuntimeStatus, hasRuntime bool) (effective bool, reason, retryAt string) {
	if !configured {
		return false, "", ""
	}
	if !hasRuntime || runtime.Healthy || runtime.Reason == "" {
		return true, "", ""
	}
	if !runtime.RetryAt.IsZero() {
		retryAt = runtime.RetryAt.UTC().Format(time.RFC3339)
	}
	return false, runtime.Reason, retryAt
}

// idleFolderRank is the folder's place in line for real-time watching;
// folders the ranks don't know come last.
func idleFolderRank(ranks map[string]int, folderID string) int {
	if rank, ok := ranks[folderID]; ok {
		return rank
	}
	return 1 << 30
}

func formatSyncTime(ctx context.Context, t time.Time) string {
	if t.IsZero() {
		return ""
	}
	diff := time.Since(t)
	switch {
	case diff < time.Minute:
		return i18n.T(ctx, "sync.time.just_now")
	case diff < time.Hour:
		return i18n.N(ctx, "sync.time.minutes_ago", int(diff.Minutes()))
	case diff < 24*time.Hour:
		return i18n.N(ctx, "sync.time.hours_ago", int(diff.Hours()))
	default:
		return i18n.Dates(ctx).ShortDate(t)
	}
}

func folderIconFromRole(role string) string {
	switch role {
	case "inbox":
		return "inbox"
	case "sent":
		return "send"
	case "drafts":
		return "file-pen"
	case "trash":
		return "trash-2"
	case "junk":
		return "shield-alert"
	case "archive":
		return "archive"
	case "starred":
		return "star"
	default:
		return "folder"
	}
}

func (h *Handler) handleSaveSyncSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.bad_request"), http.StatusBadRequest)
		return
	}

	val := r.FormValue("sync_interval_minutes")
	n, err := strconv.Atoi(val)
	if err != nil || n < 1 {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_interval"), http.StatusBadRequest)
		return
	}
	if h.syncIntervalRefused(w, r, n) {
		return
	}

	if err := h.db.SetSetting(ctx, h.userID(ctx), "sync_interval_minutes", strconv.Itoa(n)); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.save_failed"), http.StatusInternalServerError)
		return
	}

	perAccount := make(map[string][]string)
	for _, entry := range r.Form["idle_folders"] {
		parts := strings.SplitN(entry, ":", 2)
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
			perAccount[parts[0]] = append(perAccount[parts[0]], parts[1])
		}
	}

	allAccountIDs := r.Form["account_ids"]
	for _, aid := range allAccountIDs {
		if _, exists := perAccount[aid]; !exists {
			perAccount[aid] = []string{"none"}
		}
	}

	if err := h.db.SetIdleFoldersAll(ctx, h.userID(ctx), perAccount); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.save_idle_folders_failed"), http.StatusInternalServerError)
		return
	}

	h.syncer.UpdateInterval(n)
	accountIDs, err := h.db.GetEmailSyncAccountIDs(ctx, h.userID(ctx))
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.restart_idle_watchers_failed"), http.StatusInternalServerError)
		return
	}
	h.syncer.RestartIDLEWatchers(accountIDs)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}

func (h *Handler) handleGetUISettings(w http.ResponseWriter, r *http.Request) {
	userID := h.userID(r.Context())
	var settings map[string]string
	if err := h.withUserDB(r.Context(), userID, func(db *storage.DB) error {
		settings = db.GetUISettings(r.Context(), userID)
		return nil
	}); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.settings_unavailable"), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(settings)
}

func (h *Handler) handleSaveUISettings(w http.ResponseWriter, r *http.Request) {
	var updates map[string]string
	// The page sends all of someone's settings each time, so a request may be
	// as large as what is stored.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, storage.MaxUISettingsBytes)).Decode(&updates); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, i18n.T(r.Context(), "server.error.settings_too_large"), http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_json"), http.StatusBadRequest)
		return
	}
	normalizeThemeColorSettings(updates)
	normalizeCustomThemeSetting(updates)
	normalizeCustomThemesSetting(updates)
	normalizeFontSettings(updates)
	normalizeTextWeightSettings(updates)
	normalizeSubjectThreadingSettings(updates)
	// The page sends the meeting servers as it loaded them. Only their
	// dialogs change them, so an older page never brings back a removed one.
	delete(updates, calendar.MeetingServersSetting)

	userID := h.userID(r.Context())
	if err := h.withUserDB(r.Context(), userID, func(db *storage.DB) error {
		return db.MergeUISettings(r.Context(), userID, updates)
	}); errors.Is(err, storage.ErrUISettingsTooLarge) {
		http.Error(w, i18n.T(r.Context(), "server.error.settings_too_large"), http.StatusRequestEntityTooLarge)
		return
	} else if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.save_failed"), http.StatusInternalServerError)
		return
	}
	rememberSavedRegional(userID, updates)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}

// normalizeThemeColorSettings stores each style's changed colors in their
// canonical form and drops changes that do not parse, so a bad value never
// reaches the page.
func normalizeThemeColorSettings(updates map[string]string) {
	for key, raw := range updates {
		if !strings.HasPrefix(key, themecolors.SettingPrefix) {
			continue
		}
		overrides, ok := themecolors.Parse(raw)
		if !ok || !themecolors.IsStyle(strings.TrimPrefix(key, themecolors.SettingPrefix)) {
			delete(updates, key)
			continue
		}
		updates[key] = overrides.Encode()
	}
}

// normalizeCustomThemeSetting stores the Custom theme's builder choices in
// their canonical form and drops ones that do not parse. An empty value is
// kept: it deletes the theme.
func normalizeCustomThemeSetting(updates map[string]string) {
	raw, ok := updates[themebuilder.SettingKey]
	if !ok || strings.TrimSpace(raw) == "" {
		return
	}
	if theme, valid := themebuilder.Parse(raw); valid {
		updates[themebuilder.SettingKey] = theme.Encode()
		return
	}
	delete(updates, themebuilder.SettingKey)
}

// normalizeCustomThemesSetting stores the saved Custom themes in their
// canonical form, and drops a list or active ID that does not parse. Writing
// the list retires the settings that held the one theme and its hand edits
// before themes had names, so a deleted theme cannot come back from them;
// each theme in the list keeps its own.
func normalizeCustomThemesSetting(updates map[string]string) {
	if raw, ok := updates[themebuilder.ListKey]; ok {
		if themes, valid := themebuilder.ParseList(raw); valid {
			updates[themebuilder.ListKey] = themebuilder.EncodeList(themes)
			updates[themebuilder.SettingKey] = ""
			updates[themecolors.SettingKey(themebuilder.StyleName)] = ""
		} else {
			delete(updates, themebuilder.ListKey)
		}
	}
	if id, ok := updates[themebuilder.ActiveKey]; ok && id != "" && !themebuilder.ValidID(id) {
		delete(updates, themebuilder.ActiveKey)
	}
}

// normalizeFontSettings trims the chosen font families and drops a name
// googlefonts refuses. An empty value is kept: it goes back to the built-in
// font.
func normalizeFontSettings(updates map[string]string) {
	for _, key := range []string{googlefonts.BodySetting, googlefonts.HeadingSetting} {
		raw, ok := updates[key]
		if !ok {
			continue
		}
		name := strings.TrimSpace(raw)
		if name != "" && !googlefonts.ValidName(name) {
			delete(updates, key)
			continue
		}
		updates[key] = name
	}
}

// normalizeTextWeightSettings saves each text weight as its step, "" for the
// default, and drops a value that isn't one of the steps.
func normalizeTextWeightSettings(updates map[string]string) {
	for _, role := range textweight.Roles {
		raw, ok := updates[role.Setting()]
		if !ok {
			continue
		}
		if !textweight.Valid(raw) {
			delete(updates, role.Setting())
			continue
		}
		updates[role.Setting()] = textweight.Normalize(raw)
	}
}

// handleCustomThemeCSS is the stylesheet for a Custom theme being built, so
// Settings can preview it before it is saved.
func (h *Handler) handleCustomThemeCSS(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<10))
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_theme"), http.StatusBadRequest)
		return
	}
	theme, ok := themebuilder.Parse(string(raw))
	if !ok {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_theme"), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	io.WriteString(w, theme.CSS())
}

type themeColorsPreview struct {
	Style     string          `json:"style"`
	Overrides json.RawMessage `json:"overrides"`
}

// handleThemeColorsCSS is the stylesheet for colors being edited, so Settings
// can preview them before they are saved.
func (h *Handler) handleThemeColorsCSS(w http.ResponseWriter, r *http.Request) {
	var preview themeColorsPreview
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&preview); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_json"), http.StatusBadRequest)
		return
	}
	overrides, ok := themecolors.Parse(string(preview.Overrides))
	if !ok || !themecolors.IsStyle(preview.Style) {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_colors"), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	io.WriteString(w, overrides.CSS(preview.Style))
}

func (h *Handler) contextWithUserTimezone(ctx context.Context, userID string) context.Context {
	settings := h.db.GetUISettings(ctx, userID)
	return storage.WithTimezone(ctx, settings["timezone"])
}

type pushSubscriptionRequest struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256DH string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

type pushSubscriptionDeleteRequest struct {
	Endpoint string `json:"endpoint"`
}

func (h *Handler) handlePushVAPIDPublicKey(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	// Someone whose policies don't allow Web Push gets no key, so their
	// browser doesn't sign up with its push service at all.
	if allowed, err := policy.WebPushForUser(r.Context(), h.mailAllowlistDB(), h.userID(r.Context())); err != nil || !allowed {
		if err != nil {
			log.Printf("check Web Push: %v", err)
		}
		json.NewEncoder(w).Encode(map[string]any{"public_key": "", "not_allowed": err == nil})
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"public_key": h.vapidPublicKey})
}

// webPushRefused answers a request to set up or test Web Push when the
// person's policies don't allow it, or can't be read, and reports whether
// it answered.
func (h *Handler) webPushRefused(w http.ResponseWriter, r *http.Request) bool {
	ctx := r.Context()
	allowed, err := policy.WebPushForUser(ctx, h.mailAllowlistDB(), h.userID(ctx))
	switch {
	case err != nil:
		log.Printf("check Web Push: %v", err)
		http.Error(w, i18n.T(ctx, "server.error.settings_unavailable"), http.StatusServiceUnavailable)
	case !allowed:
		http.Error(w, i18n.T(ctx, "server.error.web_push_not_allowed"), http.StatusForbidden)
	default:
		return false
	}
	return true
}

func (h *Handler) handleSavePushSubscription(w http.ResponseWriter, r *http.Request) {
	if h.webPushRefused(w, r) {
		return
	}
	var req pushSubscriptionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_json"), http.StatusBadRequest)
		return
	}
	req.Endpoint = strings.TrimSpace(req.Endpoint)
	req.Keys.P256DH = strings.TrimSpace(req.Keys.P256DH)
	req.Keys.Auth = strings.TrimSpace(req.Keys.Auth)
	if req.Endpoint == "" || req.Keys.P256DH == "" || req.Keys.Auth == "" || !validPushEndpoint(req.Endpoint) {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_subscription"), http.StatusBadRequest)
		return
	}

	// The device gets notifications for as long as this sign-in stands.
	sessionID := ""
	if session := auth.GetCurrentSession(r.Context()); session != nil {
		sessionID = session.ID
	}
	if err := h.db.SaveWebPushSubscription(r.Context(), storage.WebPushSubscription{
		Endpoint:  req.Endpoint,
		UserID:    h.userID(r.Context()),
		SessionID: sessionID,
		P256DH:    req.Keys.P256DH,
		Auth:      req.Keys.Auth,
		UserAgent: r.UserAgent(),
	}); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, i18n.T(r.Context(), "server.error.save_subscription_failed"), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}

func (h *Handler) handleDeletePushSubscription(w http.ResponseWriter, r *http.Request) {
	var req pushSubscriptionDeleteRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	req.Endpoint = strings.TrimSpace(req.Endpoint)
	if req.Endpoint != "" {
		if err := h.db.DeleteWebPushSubscription(r.Context(), h.userID(r.Context()), req.Endpoint); err != nil {
			http.Error(w, i18n.T(r.Context(), "server.error.delete_subscription_failed"), http.StatusInternalServerError)
			return
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}

func (h *Handler) handleTestPush(w http.ResponseWriter, r *http.Request) {
	var req pushSubscriptionDeleteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_json"), http.StatusBadRequest)
		return
	}
	if h.testPush == nil {
		http.Error(w, i18n.T(r.Context(), "server.error.web_push_is_not_set_up_for"), http.StatusConflict)
		return
	}
	if h.webPushRefused(w, r) {
		return
	}
	if err := h.testPush(r.Context(), h.userID(r.Context()), req.Endpoint); err != nil {
		if errors.Is(err, storage.ErrNoWebPushSubscription) {
			http.Error(w, i18n.T(r.Context(), "server.error.web_push_is_not_set_up_for_alt"), http.StatusConflict)
			return
		}
		http.Error(w, serverText(r.Context(), "Could not send the test notification: "+err.Error()), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}

func (h *Handler) handleDeleteObservedContacts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	settings := h.db.GetContactSettings(ctx, h.userID(ctx))
	if _, err := h.db.DeleteObservedContacts(ctx, h.userID(ctx), settings.PreventRecreateDeleted); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.delete_observed_contacts_failed"), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/settings/contacts", http.StatusSeeOther)
}

func (h *Handler) handleSuppressedContactsSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	suppressed, err := h.db.ListSuppressedContacts(ctx, h.userID(ctx), 200)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_suppressed_contacts"), http.StatusInternalServerError)
		return
	}
	total, err := h.db.CountSuppressedContacts(ctx, h.userID(ctx))
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_count_suppressed_contacts"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html")
	views.SettingsSuppressedContacts(suppressed, total).Render(ctx, w)
}

func (h *Handler) handleClearSuppressedContacts(w http.ResponseWriter, r *http.Request) {
	if _, err := h.db.ClearSuppressedContacts(r.Context(), h.userID(r.Context())); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_clear_suppressed_contacts"), http.StatusInternalServerError)
		return
	}
	h.handleSuppressedContactsSettings(w, r)
}

func (h *Handler) handleClearSuppressedContact(w http.ResponseWriter, r *http.Request) {
	if err := h.db.ClearSuppressedContact(r.Context(), h.userID(r.Context()), r.PathValue("id")); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_clear_suppressed_contact"), http.StatusInternalServerError)
		return
	}
	h.handleSuppressedContactsSettings(w, r)
}

func atoiDefault(s string, def int) int {
	if v, err := strconv.Atoi(s); err == nil && v > 0 {
		return v
	}
	return def
}

func normalizeAccountColor(color string) (string, bool) {
	color = strings.TrimSpace(color)
	if len(color) == 6 {
		color = "#" + color
	}
	if len(color) != 7 || color[0] != '#' {
		return "", false
	}
	for _, r := range color[1:] {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return "", false
		}
	}
	return strings.ToLower(color), true
}

func (h *Handler) handleAttachmentDownload(w http.ResponseWriter, r *http.Request) {
	attIDStr := r.PathValue("id")
	attID, err := strconv.ParseInt(attIDStr, 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	ctx := r.Context()

	info, err := h.db.GetAttachmentFetchInfoForUser(ctx, attID, h.userID(ctx))
	if err != nil || info == nil {
		http.NotFound(w, r)
		return
	}

	storagePath, err := h.ensureAttachmentStorage(ctx, info)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(storagePath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	serveMailFile(w, r, f, info.Filename, info.ContentType, false)
}

func (h *Handler) handleAttachmentPreview(w http.ResponseWriter, r *http.Request) {
	attID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	info, err := h.db.GetAttachmentFetchInfoForUser(r.Context(), attID, h.userID(r.Context()))
	if err != nil || info == nil || !isPreviewableImage(info.ContentType, info.Filename) {
		http.NotFound(w, r)
		return
	}
	storagePath, err := h.ensureAttachmentStorage(r.Context(), info)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	serveAttachmentPreview(w, r, info.Filename, info.ContentType, storagePath)
}

func (h *Handler) handleComposeAttachmentUpload(w http.ResponseWriter, r *http.Request) {
	if h.userMutationState == nil {
		h.cleanupUnreferencedComposeAttachments(r.Context())
	}
	// ParseMultipartForm only caps what it keeps in memory; the rest of an
	// unbounded body would go to temporary files.
	r.Body = http.MaxBytesReader(w, r.Body, composeAttachmentMaxBytes+(1<<20))
	if err := r.ParseMultipartForm(composeAttachmentMaxBytes); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": i18n.T(r.Context(), "server.msg.invalid_attachment_upload")})
		return
	}
	file, header, err := r.FormFile("attachment")
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": i18n.T(r.Context(), "server.msg.missing_attachment")})
		return
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, composeAttachmentMaxBytes+1))
	if err != nil || int64(len(data)) > composeAttachmentMaxBytes {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": i18n.T(r.Context(), "server.msg.attachment_is_too_large")})
		return
	}
	contentType := header.Header.Get("Content-Type")
	if contentType == "" {
		contentType = http.DetectContentType(data)
	}
	if h.userStorage != nil {
		// Reading a multipart body may outlive owner access. The file pin
		// prevents removal, but does not authorize publishing new bytes.
		if err := h.userStorage.ValidateUser(r.Context(), h.userID(r.Context())); err != nil {
			http.Error(w, i18n.T(r.Context(), "server.error.user_storage_unavailable"), http.StatusForbidden)
			return
		}
	}
	id, path, err := h.blobStore.StoreComposeAttachment(r.Context(), h.userID(r.Context()), header.Filename, bytes.NewReader(data))
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"error": i18n.T(r.Context(), "server.msg.failed_to_store_attachment")})
		return
	}
	_ = path
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"id":           id,
		"filename":     header.Filename,
		"content_type": contentType,
		"size":         len(data),
		"preview_url":  composeAttachmentPreviewURL(id, contentType, header.Filename),
		"content_id":   composeInlineContentID(id),
	})
}

func (h *Handler) handleComposeAttachmentPreview(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	path, err := h.blobStore.ComposeAttachmentPath(h.userID(r.Context()), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	filename := strings.TrimPrefix(filepath.Base(path), id+"-")
	f, err := os.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	buf := make([]byte, 512)
	n, _ := f.Read(buf)
	f.Close()
	contentType := http.DetectContentType(buf[:n])
	if !isPreviewableImage(contentType, filename) {
		http.NotFound(w, r)
		return
	}
	serveAttachmentPreview(w, r, filename, contentType, path)
}

func (h *Handler) handleComposeAttachmentDelete(w http.ResponseWriter, r *http.Request) {
	if _, err := h.blobStore.ComposeAttachmentPath(h.userID(r.Context()), r.PathValue("id")); err != nil {
		http.NotFound(w, r)
		return
	}
	_ = h.blobStore.DeleteComposeAttachment(h.userID(r.Context()), r.PathValue("id"))
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "deleted"})
}

func (h *Handler) cleanupUnreferencedComposeAttachments(ctx context.Context) {
	rows, err := h.db.Read().QueryContext(ctx, `SELECT storage_path FROM attachments WHERE storage_path LIKE ?`, "%/_compose/%")
	if err != nil {
		return
	}
	defer rows.Close()
	keep := make(map[string]bool)
	for rows.Next() {
		var path string
		if rows.Scan(&path) == nil && path != "" {
			keep[filepath.Clean(path)] = true
		}
	}
	_, _ = h.blobStore.CleanupComposeAttachments(composeStagedAttachmentMaxAge, keep)
}

func composeAttachmentPreviewURL(id, contentType, filename string) string {
	if !isPreviewableImage(contentType, filename) {
		return ""
	}
	return "/compose/attachments/" + id + "/preview"
}

func composeInlineContentID(id string) string {
	id = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' {
			return r
		}
		return -1
	}, id)
	if id == "" {
		id = strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return "inline-" + id + "@gofer"
}

func cleanContentID(cid string) string {
	cid = strings.TrimSpace(strings.Trim(cid, "<>"))
	return strings.Map(func(r rune) rune {
		if r > 32 && r != '<' && r != '>' && r != '"' && r != '\'' && r != '\\' {
			return r
		}
		return -1
	}, cid)
}

func inlineContentURL(msgID int64, contentID string) string {
	return "/api/inline-content/" + strconv.FormatInt(msgID, 10) + "/" + url.PathEscape(contentID)
}

func attachmentPreviewURL(id int64, contentType, filename string) string {
	if !isPreviewableImage(contentType, filename) {
		return ""
	}
	return "/api/attachments/" + strconv.FormatInt(id, 10) + "/preview"
}

func isPreviewableImage(contentType, filename string) bool {
	contentType = strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	switch contentType {
	case "image/png", "image/jpeg", "image/jpg", "image/gif", "image/webp", "image/svg+xml", "image/bmp", "image/x-icon", "image/vnd.microsoft.icon":
		return true
	}
	lower := strings.ToLower(filename)
	for _, ext := range []string{".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".bmp", ".ico"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

func serveAttachmentPreview(w http.ResponseWriter, r *http.Request, filename, contentType, storagePath string) {
	f, err := os.Open(storagePath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	w.Header().Set("Cache-Control", "private, max-age=300")
	serveMailFile(w, r, f, filename, contentType, true)
}

func (h *Handler) handleInlineContent(w http.ResponseWriter, r *http.Request) {
	messageID := r.PathValue("messageID")
	contentID := cleanContentID(r.PathValue("contentID"))
	if messageID == "" || contentID == "" {
		http.NotFound(w, r)
		return
	}

	msgID, err := strconv.ParseInt(messageID, 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	ctx := r.Context()
	info, err := h.db.GetAttachmentFetchInfoByContentIDForUser(ctx, msgID, contentID, h.userID(ctx))
	if err != nil || info == nil {
		http.NotFound(w, r)
		return
	}

	storagePath, err := h.ensureAttachmentStorage(ctx, info)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(storagePath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	w.Header().Set("Cache-Control", "private, max-age=31536000")
	serveMailFile(w, r, f, info.Filename, info.ContentType, true)
}

func (h *Handler) handleAllowRemoteContent(w http.ResponseWriter, r *http.Request) {
	emailID := r.PathValue("id")
	if emailID == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.missing_id"), http.StatusBadRequest)
		return
	}

	msgID, err := strconv.ParseInt(emailID, 10, 64)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_id"), http.StatusBadRequest)
		return
	}

	var req struct {
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_body"), http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	userID := h.userID(ctx)
	info, err := h.db.GetMessageFetchInfoForUser(ctx, msgID, userID)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_message"), http.StatusInternalServerError)
		return
	}
	if info == nil {
		http.NotFound(w, r)
		return
	}

	if req.Mode == "once" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		return
	}
	if req.Mode != "email" && req.Mode != "sender" {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_mode"), http.StatusBadRequest)
		return
	}

	accountID := info.AccountID

	body, err := h.db.GetEmailBodyForUser(ctx, emailID, userID)
	if err != nil || body == nil {
		http.NotFound(w, r)
		return
	}

	remoteURLs := message.ExtractRemoteURLs(string(body))
	urlToLocal := make(map[string]string)
	for _, remoteURL := range remoteURLs {
		download := h.remoteResourceDownloader
		if download == nil {
			download = newRemoteResourceDownloader(privateTargetAllowed(h.db), h.readerDefaultProxy)
		}
		data, err := download(ctx, remoteURL)
		if err == nil && len(data) == 0 {
			err = errEmptyRemoteResource
		}
		if err != nil {
			logUnsavedRemoteImage(msgID, remoteURL, err)
			continue
		}
		localPath, err := h.blobStore.StoreRemoteAsset(accountID, msgID, remoteURL, data)
		if err != nil {
			logUnsavedRemoteImage(msgID, remoteURL, err)
			continue
		}
		urlToLocal[remoteURL] = "/api/remote-assets/" + emailID + "/" + filepath.Base(localPath)
	}

	rewritten := message.RewriteToLocalAssets(body, urlToLocal)
	localBodyPath, err := h.blobStore.StoreRemoteBodyHTML(accountID, msgID, rewritten)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.store_failed"), http.StatusInternalServerError)
		return
	}

	if err := h.db.UpdateMessageBodyHTMLPathForUser(ctx, msgID, localBodyPath, userID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, i18n.T(r.Context(), "server.error.update_failed"), http.StatusInternalServerError)
		return
	}

	if req.Mode == "email" {
		if err := h.db.AllowRemoteContentForMessageForUser(ctx, msgID, userID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				http.NotFound(w, r)
				return
			}
			http.Error(w, i18n.T(r.Context(), "server.error.update_failed"), http.StatusInternalServerError)
			return
		}
	} else if req.Mode == "sender" {
		if err := h.db.AllowRemoteContentForSenderFromMessageForUser(ctx, msgID, userID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				http.NotFound(w, r)
				return
			}
			http.Error(w, i18n.T(r.Context(), "server.error.update_failed"), http.StatusInternalServerError)
			return
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// newRemoteResourceDownloader fetches the remote images a reader chose to
// load. Their addresses come from the sender, so every connection goes
// through netguard: private addresses only when an administrator approved
// them, no proxy from the environment, and each redirect is checked again
// when it connects. They are loaded for whoever reads the message rather than
// for one account, so they go through the proxy pick returns, the default
// proxy, or directly when pick is nil.
func newRemoteResourceDownloader(allowPrivate netguard.PrivatePolicy, pick ...func(context.Context) (*netguard.Proxy, error)) func(context.Context, string) ([]byte, error) {
	transport := netguard.NewHTTPTransport(allowPrivate)
	if len(pick) > 0 && pick[0] != nil {
		transport = netguard.ProxySourceTransport(transport, pick[0])
	}
	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("remote resource redirected too many times")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("remote resource redirected to unsupported scheme %q", req.URL.Scheme)
			}
			return nil
		},
	}
	return func(ctx context.Context, url string) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return nil, fmt.Errorf("remote resource has unsupported scheme %q", req.URL.Scheme)
		}
		req.URL.RawQuery = encodeQueryLikeBrowser(req.URL.RawQuery)
		// Some image servers refuse the Go library's own name, and stricter
		// ones want the usual form for programs that aren't browsers, together
		// with the types and languages the request takes. Any will do, so
		// these say nothing about the reader.
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Gofer)")
		req.Header.Set("Accept", "*/*")
		req.Header.Set("Accept-Language", "*")
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 5*1024*1024+1))
		if err == nil && len(data) > 5*1024*1024 {
			return nil, errors.New("remote resource is too large")
		}
		return data, err
	}
}

// encodeQueryLikeBrowser percent-encodes the characters of a query that a
// browser encodes before sending it: spaces, quotes, angle brackets and
// anything outside ASCII. Mail often has image addresses with a space in
// them, which browsers load fine, but Go sends a query as written and servers
// refuse the request. What is already percent-encoded, and "+", stay as they
// are.
func encodeQueryLikeBrowser(query string) string {
	const hexDigits = "0123456789ABCDEF"
	var encoded strings.Builder
	for i := 0; i < len(query); i++ {
		c := query[i]
		switch {
		case c <= ' ', c >= 0x7f, c == '"', c == '\'', c == '<', c == '>':
			encoded.WriteByte('%')
			encoded.WriteByte(hexDigits[c>>4])
			encoded.WriteByte(hexDigits[c&0x0f])
		default:
			encoded.WriteByte(c)
		}
	}
	return encoded.String()
}

// errEmptyRemoteResource is a remote resource that came back empty.
var errEmptyRemoteResource = errors.New("remote resource is empty")

// logUnsavedRemoteImage says why a remote image of a message was not saved
// with its remote content. The image stays marked as remote, and the reader
// loads it through Gofer instead. Only the image's server is named: the full
// address often identifies the reader to the sender.
func logUnsavedRemoteImage(messageID int64, remoteURL string, err error) {
	server := "an unnamed server"
	if parsed, parseErr := url.Parse(remoteURL); parseErr == nil && parsed.Host != "" {
		server = parsed.Host
	}
	// A failed request names the whole address, so only its cause is kept.
	var requestErr *url.Error
	if errors.As(err, &requestErr) {
		err = requestErr.Err
	}
	log.Printf("remote content: message %d: image from %s not saved: %v", messageID, server, err)
}

// privateTargetAllowed reads the private-server exceptions of the person a
// connection is for (mailAllowlistOwner), or the Default policy's for work
// that belongs to nobody.
func privateTargetAllowed(db *storage.DB) netguard.PrivatePolicy {
	return func(ctx context.Context, protocol, host string, port int) bool {
		allowed, err := policy.PrivateTargetAllowed(ctx, db, mailAllowlistOwner(ctx), protocol, host, port)
		if err != nil {
			log.Printf("check private target exception for %s %s:%d: %v", protocol, host, port, err)
			return false
		}
		return allowed
	}
}

// sharedPrivateTargetAllowed reads the Default policy's private-server
// exceptions, for work done once for everyone, such as sender pictures: a
// picture is looked up once and shown to everyone whose mail has it, so one
// person's policies can't decide where it comes from.
func sharedPrivateTargetAllowed(db *storage.DB) netguard.PrivatePolicy {
	return func(ctx context.Context, protocol, host string, port int) bool {
		allowed, err := policy.PrivateTargetAllowed(ctx, db, "", protocol, host, port)
		if err != nil {
			log.Printf("check private target exception for %s %s:%d: %v", protocol, host, port, err)
			return false
		}
		return allowed
	}
}

func validRemoteAssetFilename(filename string) bool {
	filename = strings.TrimSpace(filename)
	if filename == "" || filepath.Base(filename) != filename || strings.ContainsAny(filename, `/\`) {
		return false
	}
	stem := filename
	if dot := strings.IndexByte(filename, '.'); dot >= 0 {
		stem = filename[:dot]
		switch filename[dot:] {
		case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".ico", ".bmp":
		default:
			return false
		}
	}
	if len(stem) != 16 {
		return false
	}
	for _, r := range stem {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

func (h *Handler) handleRemoteAsset(w http.ResponseWriter, r *http.Request) {
	messageID := r.PathValue("messageID")
	filename := r.PathValue("filename")
	if messageID == "" || !validRemoteAssetFilename(filename) {
		http.NotFound(w, r)
		return
	}

	msgID, err := strconv.ParseInt(messageID, 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	ctx := r.Context()
	storageInfo, err := h.db.GetMessageStorageInfoForUser(ctx, msgID, h.userID(ctx))
	if err != nil || storageInfo == nil {
		http.NotFound(w, r)
		return
	}

	assetPath := filepath.Join(h.blobStore.RemoteAssetsDir(storageInfo.AccountID, msgID), filename)
	f, err := os.Open(assetPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	w.Header().Set("Cache-Control", "private, max-age=31536000")
	serveMailFile(w, r, f, filename, remoteAssetContentType(filename), true)
}

func (h *Handler) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, i18n.T(r.Context(), "server.error.streaming_not_supported"), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	userID := h.userID(r.Context())
	currentUser := auth.GetCurrentUser(r.Context())
	isAdmin := currentUser != nil && currentUser.IsAdmin
	// The owner of an open or personal instance follows its diagnostics in
	// Settings, so they see what the console's administrators see.
	if h.auth != nil && h.ownerInstance() && currentUser != nil && currentUser.ID == "default" {
		isAdmin = true
	}
	if h.syncer != nil {
		endActiveSession := h.syncer.BeginActiveUserSession(userID)
		defer endActiveSession()
	}

	userAccounts, _ := h.db.GetAccountIDs(r.Context(), userID)
	accountSet := make(map[string]bool, len(userAccounts))
	for _, id := range userAccounts {
		accountSet[id] = true
	}

	// A stream whose session ends, by signing out or otherwise, stops.
	signedIn := h.sseSessionAlive(r)
	stopped := false
	writeEvent := func(event mail.Event) bool {
		if stopped || !sseEventVisible(event, userID, accountSet, isAdmin) {
			return false
		}
		if !signedIn() {
			stopped = true
			return false
		}
		writeSSEEvent(r.Context(), w, flusher, event)
		return true
	}

	events := h.syncer.Events().SubscribeFor(mail.SubscribeOptions{UserID: userID, Admin: isAdmin, AccountIDs: userAccounts})
	defer events.Close()
	ticker := time.NewTicker(1200 * time.Millisecond)
	defer ticker.Stop()
	keepalive := time.NewTicker(sseKeepaliveInterval)
	defer keepalive.Stop()
	lastProcessingActive := false

	fmt.Fprintf(w, "event: connected\ndata: {}\n\n")
	flusher.Flush()
	for _, event := range h.syncer.ActiveManualSyncSnapshot(r.Context(), userID) {
		writeEvent(event)
	}
	for _, event := range h.syncer.IDLEFolderStatusSnapshot(userAccounts) {
		writeEvent(event)
	}
	// Reconnecting browsers receive durable Calendar state, not invented success.
	if sources, err := h.db.ListSelectedCalendarSources(r.Context(), userID); err == nil {
		for _, source := range sources {
			writeEvent(mail.Event{Type: mail.EventCalendarSync, UserID: userID, Payload: calendarSyncPayload(source, false, true)})
		}
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			// Comment lines keep idle proxies from closing the stream.
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case <-ticker.C:
			if !signedIn() {
				return
			}
			if !isAdmin {
				continue
			}
			state := h.db.GetThreadingState()
			active := state.InProgress || (state.Total > 0 && state.Processed < state.Total)
			if active || lastProcessingActive != active {
				m := map[string]any{
					"type":        string(mail.EventProcessingStatus),
					"in_progress": state.InProgress,
					"processed":   state.Processed,
					"total":       state.Total,
				}
				data, _ := json.Marshal(m)
				fmt.Fprintf(w, "event: %s\ndata: %s\n\n", mail.EventProcessingStatus, data)
				flusher.Flush()
			}
			lastProcessingActive = active
		case <-events.Ready():
			for _, event := range events.Take() {
				writeEvent(event)
			}
			if stopped {
				return
			}
		}
	}
}

func sseEventVisible(event mail.Event, userID string, accountSet map[string]bool, isAdmin bool) bool {
	scoped := false
	if event.AdminOnly {
		scoped = true
		if !isAdmin {
			return false
		}
	}
	if event.AccountID != "" {
		scoped = true
		if !accountSet[event.AccountID] {
			return false
		}
	}
	if event.UserID != "" {
		scoped = true
		if event.UserID != userID {
			return false
		}
	}
	if len(event.UserIDs) > 0 {
		scoped = true
		visible := false
		for _, eventUserID := range event.UserIDs {
			if eventUserID == userID {
				visible = true
				break
			}
		}
		if !visible {
			return false
		}
	}
	if eventUserID, _ := event.Payload["user_id"].(string); eventUserID != "" {
		scoped = true
		if eventUserID != userID {
			return false
		}
	}
	return scoped
}

func (h *Handler) handleFolderUnreadCounts(w http.ResponseWriter, r *http.Request) {
	var counts map[string]int
	err := h.withUserDB(r.Context(), h.userID(r.Context()), func(db *storage.DB) error {
		var err error
		userID := h.userID(r.Context())
		counts, err = db.GetAllFolderUnreadCounts(r.Context(), userID)
		if err != nil {
			return err
		}
		// The tab title can count every folder rather than the inboxes,
		// which the folder counts can't give without counting a message
		// once per label. Its key isn't "all", which is the All folder's.
		if db.GetUISettings(r.Context(), userID)["title_unread_count"] == "all" {
			counts["title_all"], err = db.CountUnreadOutsideSkippedFolders(r.Context(), userID)
		}
		return err
	})
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_get_unread_counts"), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(counts)
}

func (h *Handler) handleMailSidebar(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	h.renderMailboxView(w, r, &ctx, func(h *Handler) (templ.Component, error) {
		userID := h.userID(ctx)
		accounts, err := h.db.GetAccounts(ctx, userID)
		if err != nil {
			return nil, err
		}
		settings := h.db.GetUISettings(ctx, userID)
		ctx = h.withSidebarFlagColors(ctx, userID, settings)
		return views.MailSidebarBody(accounts, strings.TrimSpace(r.URL.Query().Get("active_folder")), settings, h.scheduledSidebarCount(ctx, userID), applyEmailListSettings(parseEmailFilters(r), r, settings)), nil
	})
}

func (h *Handler) handleSidebarAccount(w http.ResponseWriter, r *http.Request) {
	accountID := strings.TrimSpace(r.PathValue("id"))
	if accountID == "" {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	h.renderMailboxView(w, r, &ctx, func(h *Handler) (templ.Component, error) {
		userID := h.userID(ctx)
		accounts, err := h.db.GetAccounts(ctx, userID)
		if err != nil {
			return nil, err
		}
		for _, account := range accounts {
			if account.ID != accountID || account.IsDeleting || !account.EmailSyncEnabled {
				continue
			}
			settings := h.db.GetUISettings(ctx, userID)
			return views.SidebarAccountSection(account, strings.TrimSpace(r.URL.Query().Get("active_folder")), settings, applyEmailListSettings(parseEmailFilters(r), r, settings)), nil
		}
		return nil, sql.ErrNoRows
	})
}

func (h *Handler) handleSyncMail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID := h.userID(ctx)
	accountIDs, err := h.db.GetEmailSyncAccountIDs(ctx, userID)
	if err != nil {
		htmlStatus(w, r, http.StatusInternalServerError, "Could not find email-sync accounts.")
		return
	}
	if len(accountIDs) == 0 {
		htmlStatus(w, r, http.StatusBadRequest, "Connect an email account before syncing mail.")
		return
	}
	if accountIDs, err = accountsNotPaused(ctx, h.db, userID, accountIDs); err != nil {
		htmlStatus(w, r, http.StatusInternalServerError, "Could not find email-sync accounts.")
		return
	}
	if len(accountIDs) == 0 {
		nothingSyncedPaused(w, r)
		return
	}

	runID, started := h.syncer.SyncAccounts(context.Background(), userID, accountIDs)
	if !started {
		w.Header().Set("X-Gofer-Mail-Sync-Running", "true")
		htmlStatus(w, r, http.StatusOK, "Mail sync is already running.")
		return
	}

	w.Header().Set("X-Gofer-Mail-Sync-Run-ID", runID)
	w.Header().Set("X-Gofer-Mail-Sync-Accounts", strconv.Itoa(len(accountIDs)))
	w.Header().Set("X-Gofer-Mail-Sync-Mode", "sync")
	if len(accountIDs) == 1 {
		htmlStatus(w, r, http.StatusOK, "Mail sync started for 1 account.")
		return
	}
	htmlStatus(w, r, http.StatusOK, fmt.Sprintf("Mail sync started for %d accounts.", len(accountIDs)))
}

func (h *Handler) handleSyncMailAccount(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID := h.userID(ctx)
	accountID := strings.TrimSpace(r.PathValue("id"))
	if accountID == "" {
		htmlStatus(w, r, http.StatusBadRequest, "Choose an account before syncing mail.")
		return
	}

	accountIDs, err := h.db.GetEmailSyncAccountIDs(ctx, userID)
	if err != nil {
		htmlStatus(w, r, http.StatusInternalServerError, "Could not find email-sync accounts.")
		return
	}
	found := false
	for _, id := range accountIDs {
		if id == accountID {
			found = true
			break
		}
	}
	if !found {
		htmlStatus(w, r, http.StatusNotFound, "That account is not available for mail sync.")
		return
	}

	runID, started := h.syncer.SyncAccounts(context.Background(), userID, []string{accountID})
	if !started {
		w.Header().Set("X-Gofer-Mail-Sync-Running", "true")
		htmlStatus(w, r, http.StatusOK, "Mail sync is already running.")
		return
	}

	w.Header().Set("X-Gofer-Mail-Sync-Run-ID", runID)
	w.Header().Set("X-Gofer-Mail-Sync-Accounts", "1")
	w.Header().Set("X-Gofer-Mail-Sync-Mode", "sync")
	htmlStatus(w, r, http.StatusOK, "Mail sync started for 1 account.")
}

func (h *Handler) handleRepairMailAccount(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID := h.userID(ctx)
	accountID := strings.TrimSpace(r.PathValue("id"))
	if accountID == "" {
		htmlStatus(w, r, http.StatusBadRequest, "Choose an account before repairing mail.")
		return
	}
	if h.syncer == nil {
		htmlStatus(w, r, http.StatusInternalServerError, "Mail sync is not available.")
		return
	}

	accountIDs, err := h.db.GetEmailSyncAccountIDs(ctx, userID)
	if err != nil {
		htmlStatus(w, r, http.StatusInternalServerError, "Could not find email-sync accounts.")
		return
	}
	found := false
	for _, id := range accountIDs {
		if id == accountID {
			found = true
			break
		}
	}
	if !found {
		htmlStatus(w, r, http.StatusNotFound, "That account is not available for mail repair.")
		return
	}
	account, err := h.accountStore.GetAccountByID(ctx, accountID)
	if err != nil {
		htmlStatus(w, r, http.StatusInternalServerError, "Could not load account.")
		return
	}
	if account == nil || strings.TrimSpace(account.Provider) != providers.ProviderGmail {
		htmlStatus(w, r, http.StatusBadRequest, "Full mail repair is only available for Gmail accounts.")
		return
	}

	runID, started := h.syncer.RepairGmailAPIAccount(context.Background(), userID, accountID)
	if !started {
		w.Header().Set("X-Gofer-Mail-Sync-Running", "true")
		htmlStatus(w, r, http.StatusOK, "Mail sync is already running.")
		return
	}

	w.Header().Set("X-Gofer-Mail-Sync-Run-ID", runID)
	w.Header().Set("X-Gofer-Mail-Sync-Accounts", "1")
	w.Header().Set("X-Gofer-Mail-Sync-Mode", "repair")
	htmlStatus(w, r, http.StatusOK, "Gmail repair and full resync started for 1 account.")
}

func (h *Handler) handleCancelSyncMail(w http.ResponseWriter, r *http.Request) {
	if h.syncer.CancelManualSync(h.userID(r.Context())) {
		htmlStatus(w, r, http.StatusOK, "Mail sync cancellation requested.")
		return
	}
	htmlStatus(w, r, http.StatusOK, "No mail sync is running.")
}

func (h *Handler) handleProcessingStatus(w http.ResponseWriter, r *http.Request) {
	if h.ownedMailbox != nil {
		ctx, cancel := h.ownedAdminDiagnosticContext(r.Context())
		defer cancel()
		user := auth.GetCurrentUser(ctx)
		if user == nil {
			http.Error(w, i18n.T(r.Context(), "server.error.admin_access_required"), http.StatusForbidden)
			return
		}
		actor := storage.DiagnosticsActor{ID: user.ID, AuthVersion: user.AuthVersion}
		validate := func() bool {
			if err := h.ownedMailbox.userStorage.ValidateDiagnosticsAdministrator(ctx, actor); err != nil {
				status := http.StatusServiceUnavailable
				if errors.Is(err, storage.ErrUserDiagnosticsAccess) {
					status = http.StatusForbidden
				}
				http.Error(w, i18n.T(r.Context(), "server.error.processing_status_unavailable"), status)
				return false
			}
			return true
		}
		if !validate() {
			return
		}
		state := h.ownedMailbox.getUserThreadingStatus()
		if !validate() {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(state)
		return
	}
	state := h.db.GetThreadingState()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(state)
}

func (h *Handler) handleComposePane(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accounts, _ := h.db.GetAccounts(ctx, h.userID(ctx))
	views.ComposePane(accounts).Render(ctx, w)
}

func (h *Handler) handleComposeDraft(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeComposeJSONError(w, r, http.StatusBadRequest, "invalid form data")
		return
	}

	ctx := r.Context()
	saved, composeErr := h.saveComposeDraftFromForm(ctx, r)
	if composeErr != nil {
		writeComposeRequestError(w, r, composeErr)
		return
	}
	if err := h.refreshPendingOutgoingSend(ctx, saved); err != nil {
		writeComposeJSONError(w, r, http.StatusInternalServerError, "failed to update queued message")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "saved", "draft_id": saved.DraftID, "draft_version": saved.Version})
}

type composeRequestError struct {
	status  int
	message string
	// noDraftsAccount is the account whose missing Drafts folder refused
	// the draft, which the page offers to choose; noSharedDrafts is set when
	// the folder missing is a shared mailbox's.
	noDraftsAccount string
	noSharedDrafts  *storage.SharedFolderMissingError
}

// noDraftsFolderError refuses a draft of an account without a Drafts folder.
func noDraftsFolderError(accountID string) *composeRequestError {
	return &composeRequestError{status: http.StatusBadRequest, message: "This account has no Drafts folder.", noDraftsAccount: accountID}
}

// draftsFolderError refuses a draft whose Drafts folder lookup failed: for
// want of a Drafts folder in the shared mailbox it is from, or else for a
// reason the page can't help with.
func draftsFolderError(accountID string, err error) *composeRequestError {
	var shared *storage.SharedFolderMissingError
	if errors.As(err, &shared) {
		return &composeRequestError{status: http.StatusBadRequest, message: "This shared mailbox has no Drafts folder.", noDraftsAccount: accountID, noSharedDrafts: shared}
	}
	return &composeRequestError{status: http.StatusInternalServerError, message: "failed to load drafts folder"}
}

func writeComposeRequestError(w http.ResponseWriter, r *http.Request, err *composeRequestError) {
	if err.noSharedDrafts != nil {
		missingFolder(w, err.noDraftsAccount, "drafts", "", err.noSharedDrafts)
	} else if err.noDraftsAccount != "" {
		noteMissingFolder(w, err.noDraftsAccount, "drafts")
	}
	writeComposeJSONError(w, r, err.status, err.message)
}

type composeDraftSaveResult struct {
	Version       string
	AccountID     string
	DraftID       string
	MessageID     int64
	DraftFolderID string
	// Published means the save already updated any waiting send atomically.
	Published bool
	// Sender is who the form sends the draft as, by the way it chose.
	Sender *composeSender
}

func writeComposeJSONError(w http.ResponseWriter, r *http.Request, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": serverText(r.Context(), message)})
}

func (h *Handler) saveComposeDraftFromForm(ctx context.Context, r *http.Request) (composeDraftSaveResult, *composeRequestError) {
	if h.userMutationState != nil {
		return h.saveUserComposeDraft(ctx, r)
	}
	accountID := r.FormValue("account_id")
	if accountID == "" {
		accountID = h.accountStore.GetFirstAccountID(ctx, h.userID(ctx))
	}
	if accountID == "" {
		return composeDraftSaveResult{}, &composeRequestError{status: http.StatusBadRequest, message: "no account configured"}
	}

	account, err := h.ownedAccount(ctx, accountID)
	if err != nil || account == nil {
		return composeDraftSaveResult{}, &composeRequestError{status: http.StatusNotFound, message: "account not found"}
	}

	sender, err := h.composeSenderFor(ctx, account, r, false)
	if err != nil {
		status, text := composeSenderError(ctx, err)
		return composeDraftSaveResult{}, &composeRequestError{status: status, message: text}
	}

	// A draft from a shared mailbox's address is kept in that mailbox's
	// Drafts, where its other members see it.
	draftFolderID, draftFolderRemoteName, err := h.db.DraftsFolderFor(ctx, accountID, sender.Email)
	if err == nil && draftFolderID == "" {
		return composeDraftSaveResult{}, noDraftsFolderError(accountID)
	}
	if err != nil {
		return composeDraftSaveResult{}, draftsFolderError(accountID, err)
	}

	draftID := strings.TrimSpace(r.FormValue("draft_id"))
	if draftID == "" {
		draftID = message.NewMessageID()
	}
	body := r.FormValue("body")
	htmlBody, err := composeDraftHTML(r, body)
	if err != nil {
		log.Printf("compose: %v", err)
		return composeDraftSaveResult{}, &composeRequestError{status: http.StatusInternalServerError, message: i18n.T(ctx, "compose.markdown.render_failed")}
	}
	macros, err := composeMacrosFromForm(r)
	if err != nil {
		log.Printf("compose: %v", err)
		return composeDraftSaveResult{}, &composeRequestError{status: http.StatusBadRequest, message: "invalid form data"}
	}
	subject := r.FormValue("subject")
	snippet := sentSnippet(body, subject)
	outgoingAttachments, attachmentRows, err := h.collectComposeAttachments(r)
	if err != nil {
		return composeDraftSaveResult{}, &composeRequestError{status: http.StatusNotFound, message: err.Error()}
	}
	if err := validateComposeMessageSize(outgoingAttachments, body, htmlBody); err != nil {
		return composeDraftSaveResult{}, &composeRequestError{status: http.StatusBadRequest, message: err.Error()}
	}

	toAddrs := message.ParseDraftAddressList(r.FormValue("to"))
	ccAddrs := message.ParseDraftAddressList(r.FormValue("cc"))
	bccAddrs := message.ParseDraftAddressList(r.FormValue("bcc"))
	previousDraft, lookupErr := h.db.GetDraftProviderInfoInternal(ctx, accountID, draftID)
	if account.Provider == providers.ProviderOutlook {
		if lookupErr != nil {
			return composeDraftSaveResult{}, &composeRequestError{status: 409, message: i18n.T(ctx, "compose.outlook.draft")}
		}
		if previousDraft != nil && (previousDraft.FolderID != draftFolderID || composeFromChanged(r) || len(r.Form["existing_attachment_id"])+len(r.Form["existing_inline_attachment_id"]) > 0) {
			return h.saveUserComposeDraft(ctx, r)
		}
	}
	savedAt := time.Now().UTC()
	msgID, err := h.db.SaveDraftMessage(ctx, storage.DraftMessageInput{
		AccountID:         accountID,
		FolderID:          draftFolderID,
		InternetMessageID: draftID,
		InReplyTo:         r.FormValue("in_reply_to"),
		References:        r.FormValue("references"),
		Subject:           subject,
		FromName:          sender.Name,
		FromEmail:         sender.Email,
		Snippet:           snippet,
		ToRecipients:      draftRecipients(toAddrs),
		CCRecipients:      draftRecipients(ccAddrs),
		BCCRecipients:     draftRecipients(bccAddrs),
		Date:              savedAt,
		RefuseWaitingSend: mcpDraftSave(ctx),
	})
	if refused := composeDraftWaitingError(err); refused != nil {
		return composeDraftSaveResult{}, refused
	}
	if err != nil {
		return composeDraftSaveResult{}, &composeRequestError{status: http.StatusInternalServerError, message: "failed to save draft"}
	}
	draftMoved := h.moveDraftOutOfOldFolder(ctx, account, draftID, msgID, previousDraft, draftFolderID)

	var textPath, htmlPath string
	if body != "" {
		if p, err := h.blobStore.StoreBodyText(ctx, accountID, msgID, []byte(body)); err == nil {
			textPath = p
		}
	}
	if htmlBody != "" {
		if p, err := h.blobStore.StoreBodyHTML(ctx, accountID, msgID, []byte(htmlBody)); err == nil {
			htmlPath = p
		}
	}
	if err := h.blobStore.StoreComposeMacros(ctx, accountID, msgID, macros); err != nil {
		log.Printf("save draft message=%d: macros: %v", msgID, err)
	}
	_ = h.db.UpdateMessageBodyInternal(ctx, msgID, textPath, htmlPath, "", snippet, 0)
	_ = h.db.ReplaceAttachmentsInternal(ctx, msgID, attachmentRows)
	providerDraft := &message.OutgoingMessage{
		To:          toAddrs,
		CC:          ccAddrs,
		Bcc:         bccAddrs,
		Subject:     subject,
		TextBody:    body,
		HTMLBody:    htmlBody,
		InReplyTo:   r.FormValue("in_reply_to"),
		References:  r.FormValue("references"),
		MessageID:   draftID,
		Date:        time.Now().UTC(),
		Attachments: outgoingAttachments,
	}
	sender.apply(providerDraft)
	var copyID string
	switch strings.TrimSpace(account.Provider) {
	case providers.ProviderOutlook:
		if copyID, err = h.saveOutlookGraphDraft(ctx, accountID, msgID, providerDraft); err != nil {
			log.Printf("outlook draft save account=%s message=%d: %v", accountID, msgID, err)
			return composeDraftSaveResult{}, &composeRequestError{status: http.StatusInternalServerError, message: "failed to save Outlook draft"}
		}
	case providers.ProviderJMAP:
		if copyID, err = h.saveJMAPDraft(ctx, accountID, msgID, providerDraft); err != nil {
			log.Printf("jmap draft save account=%s message=%d: %v", accountID, msgID, err)
			return composeDraftSaveResult{}, &composeRequestError{status: http.StatusInternalServerError, message: "failed to save JMAP draft"}
		}
	case providers.ProviderGmail:
		if gmailAPIMailRuntimeEnabled() {
			if copyID, err = h.saveGmailAPIDraft(ctx, accountID, msgID, providerDraft); err != nil {
				log.Printf("gmail draft save account=%s message=%d: %v", accountID, msgID, err)
				return composeDraftSaveResult{}, &composeRequestError{status: http.StatusInternalServerError, message: "failed to save Gmail draft"}
			}
		}
	default:
		draftInfo, _ := h.db.GetDraftProviderInfoInternal(ctx, accountID, draftID)
		var remoteUID, uidValidity uint32
		if draftInfo != nil && !draftMoved {
			remoteUID, uidValidity = draftInfo.RemoteUID, draftInfo.UIDValidity
		}
		if err := h.queueIMAPDraftUpsert(ctx, accountID, msgID, draftID, draftFolderID, draftFolderRemoteName, remoteUID, uidValidity, providerDraft); err != nil {
			log.Printf("imap draft queue account=%s message=%d: %v", accountID, msgID, err)
			return composeDraftSaveResult{}, &composeRequestError{status: http.StatusInternalServerError, message: "failed to queue IMAP draft sync"}
		}
	}
	h.publishMutation(accountID, draftFolderID)

	return composeDraftSaveResult{Version: storage.ProviderDraftVersion(msgID, savedAt, copyID), AccountID: accountID, DraftID: draftID, MessageID: msgID, DraftFolderID: draftFolderID, Sender: &sender}, nil
}

func (h *Handler) handleDiscardComposeDraft(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid form data"})
		return
	}
	ctx := r.Context()
	accountID := r.FormValue("account_id")
	if !h.requireOwnedAccount(w, r, accountID) {
		return
	}
	draftID := r.FormValue("draft_id")
	draftProvider, err := h.db.GetDraftProviderInfoInternal(ctx, accountID, draftID)
	if err != nil {
		writeComposeJSONError(w, r, http.StatusConflict, i18n.T(ctx, "server.msg.failed_to_discard_draft"))
		return
	}
	draftPaths := h.composeDraftAttachmentPaths(ctx, accountID, draftID)
	if err := h.queueIMAPDraftDelete(ctx, accountID, draftID, draftProvider); err != nil {
		writeComposeJSONError(w, r, http.StatusInternalServerError, "failed to queue remote draft deletion")
		return
	}
	if draftID != "" {
		// The message is looked up on its own: a draft that another mail
		// program removed is in no folder, but its send still waits here.
		messageID, err := h.db.GetMessageLocalIDByInternetIDInternal(ctx, accountID, draftID)
		if err == nil {
			err = h.db.CancelOutgoingSendForMessage(ctx, messageID)
		}
		if err != nil {
			writeComposeJSONError(w, r, http.StatusInternalServerError, i18n.T(ctx, "server.msg.failed_to_discard_draft"))
			return
		}
	}
	folderID, err := h.db.DeleteDraftMessage(ctx, accountID, draftID)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"error": i18n.T(r.Context(), "server.msg.failed_to_discard_draft")})
		return
	}
	if folderID != "" {
		h.publishMutation(accountID, folderID)
	}
	if draftProvider != nil && strings.TrimSpace(draftProvider.AccountProvider) == providers.ProviderOutlook {
		h.retireOutlookDraft(ctx, accountID, draftProvider.ProviderMessageID)
	}
	if draftProvider != nil && strings.TrimSpace(draftProvider.AccountProvider) == providers.ProviderGmail {
		if err := h.deleteGmailAPIDraft(ctx, accountID, draftProvider.ProviderMessageID); err != nil {
			log.Printf("gmail draft discard account=%s draft=%s: %v", accountID, draftID, err)
		}
	}
	if draftProvider != nil && strings.TrimSpace(draftProvider.AccountProvider) == providers.ProviderJMAP {
		if err := h.deleteJMAPDraft(ctx, accountID, draftID, draftProvider.ProviderMessageID); err != nil {
			log.Printf("jmap draft discard account=%s draft=%s: %v", accountID, draftID, err)
		}
	}
	h.deleteComposeAttachmentPaths(draftPaths)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "discarded"})
}

func draftRecipients(addrs []*netmail.Address) []storage.Recipient {
	recipients := make([]storage.Recipient, 0, len(addrs))
	for _, addr := range addrs {
		recipients = append(recipients, storage.Recipient{Name: addr.Name, Email: addr.Address})
	}
	return recipients
}

// composeMarkdownMaxBytes bounds the text the Markdown preview takes: far
// more than any message, so it only turns away what isn't one.
const composeMarkdownMaxBytes = 4 << 20

// handleComposeMarkdown gives the HTML that Markdown in the form's "body"
// makes when sent, for compose's preview and for switching a message to rich
// text. It reads and keeps nothing, so it works the same for every account.
func (h *Handler) handleComposeMarkdown(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, composeMarkdownMaxBytes)
	if err := r.ParseForm(); err != nil {
		writeComposeJSONError(w, r, http.StatusBadRequest, "invalid form data")
		return
	}
	rendered, err := message.RenderMarkdown(r.PostFormValue("body"))
	if err != nil {
		log.Printf("compose preview: %v", err)
		writeComposeJSONError(w, r, http.StatusInternalServerError, i18n.T(r.Context(), "compose.markdown.render_failed"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"html": rendered})
}

// composeTextOnly says whether the message was written as text, in plain
// text or Markdown mode. Plain text is sent and saved as the text alone;
// Markdown together with the HTML it makes (composeMarkdown).
func composeTextOnly(r *http.Request) bool {
	format := r.FormValue("compose_format")
	return format == "plain" || format == "markdown"
}

// composeMarkdown says whether the message was written in Markdown mode,
// whose text is sent together with the HTML it makes.
func composeMarkdown(r *http.Request) bool {
	return r.FormValue("compose_format") == "markdown"
}

// composeMarkdownHTML is the HTML Markdown text is sent with, cleaned as
// the rich editor's is; "" for empty text.
func composeMarkdownHTML(text string) (string, error) {
	rendered, err := message.RenderMarkdown(text)
	if err != nil || rendered == "" {
		return "", err
	}
	return string(message.SanitizeOutgoingHTML([]byte(rendered))), nil
}

// composeDraftHTML is the HTML part a draft keeps: the editor's in HTML
// mode, none in plain text, and in Markdown the HTML its text makes. A
// Markdown draft is so the whole message wherever it is sent or read from:
// a scheduled send, the check that a sent draft is unchanged, another mail
// program. composeDraftFormat tells it apart when it is opened again.
func composeDraftHTML(r *http.Request, body string) (string, error) {
	if composeMarkdown(r) {
		return composeMarkdownHTML(body)
	}
	html := strings.TrimSpace(r.FormValue("html_body"))
	if composeTextOnly(r) || html == "" {
		return "", nil
	}
	return string(message.SanitizeOutgoingHTML([]byte(html))), nil
}

// composeDraftFormat is "markdown" for a draft whose HTML part is the one
// its text makes as Markdown, which was written in Markdown, and "" for any
// other, which compose opens in HTML or plain text by whether it has HTML.
// The <html><body> a message is sent in doesn't count. A draft whose HTML a
// mail server changed opens in HTML, with nothing lost.
func composeDraftFormat(text, html string) string {
	html = strings.TrimSpace(html)
	html = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(html, "<html><body>"), "</body></html>"))
	if html == "" || strings.TrimSpace(text) == "" {
		return ""
	}
	if want, err := composeMarkdownHTML(text); err != nil || strings.TrimSpace(want) != html {
		return ""
	}
	return "markdown"
}

func validateComposeMessageSize(attachments []message.OutgoingAttachment, body, htmlBody string) error {
	total := int64(len(body) + len(htmlBody) + 4096)
	for _, att := range attachments {
		size := att.Size
		if size <= 0 && att.Path != "" {
			if info, err := os.Stat(att.Path); err == nil {
				size = info.Size()
			}
		}
		// Base64 expands by 4/3, plus CRLF every 76 bytes and MIME headers.
		encoded := ((size + 2) / 3) * 4
		encoded += encoded/76*2 + 1024
		total += encoded
	}
	if total > composeMessageMaxBytes {
		return fmt.Errorf("message is too large: estimated %s after encoding. The send limit is %s total, including attachments", formatByteSize(total), formatByteSize(composeMessageMaxBytes))
	}
	return nil
}

func formatByteSize(size int64) string {
	if size >= 1024*1024 {
		return fmt.Sprintf("%.1f MB", float64(size)/(1024*1024))
	}
	if size >= 1024 {
		return fmt.Sprintf("%d KB", size/1024)
	}
	return fmt.Sprintf("%d B", size)
}

func (h *Handler) collectComposeAttachments(r *http.Request) ([]message.OutgoingAttachment, []storage.AttachmentRow, error) {
	ctx := r.Context()
	userID := h.userID(ctx)
	var outgoing []message.OutgoingAttachment
	var rows []storage.AttachmentRow

	ids := r.Form["attachment_id"]
	filenames := r.Form["attachment_filename"]
	contentTypes := r.Form["attachment_content_type"]
	sizes := r.Form["attachment_size"]
	for i, id := range ids {
		path, err := h.blobStore.ComposeAttachmentPath(userID, id)
		if err != nil {
			return nil, nil, fmt.Errorf("attachment not found")
		}
		filename := formValueAt(filenames, i, filepath.Base(path))
		contentType := formValueAt(contentTypes, i, "application/octet-stream")
		size, _ := strconv.ParseInt(formValueAt(sizes, i, "0"), 10, 64)
		outgoing = append(outgoing, message.OutgoingAttachment{Filename: filename, ContentType: contentType, Path: path, Size: size})
		rows = append(rows, storage.AttachmentRow{Filename: filename, ContentType: contentType, SizeBytes: size, StoragePath: path})
	}

	inlineIDs := r.Form["inline_attachment_id"]
	inlineCIDs := r.Form["inline_attachment_cid"]
	inlineFilenames := r.Form["inline_attachment_filename"]
	inlineContentTypes := r.Form["inline_attachment_content_type"]
	inlineSizes := r.Form["inline_attachment_size"]
	for i, id := range inlineIDs {
		path, err := h.blobStore.ComposeAttachmentPath(userID, id)
		if err != nil {
			return nil, nil, fmt.Errorf("attachment not found")
		}
		contentID := cleanContentID(formValueAt(inlineCIDs, i, composeInlineContentID(id)))
		if contentID == "" {
			contentID = composeInlineContentID(id)
		}
		filename := formValueAt(inlineFilenames, i, filepath.Base(path))
		contentType := formValueAt(inlineContentTypes, i, "application/octet-stream")
		size, _ := strconv.ParseInt(formValueAt(inlineSizes, i, "0"), 10, 64)
		outgoing = append(outgoing, message.OutgoingAttachment{Filename: filename, ContentType: contentType, Path: path, Size: size, ContentID: contentID, Inline: true})
		rows = append(rows, storage.AttachmentRow{Filename: filename, ContentType: contentType, SizeBytes: size, ContentID: contentID, Inline: true, StoragePath: path})
	}

	// A stored attachment is sent again only from the message this one
	// answers or forwards, or from its own draft: a quoted message's HTML
	// can name any attachment id, and would get it sent back to its sender.
	sourceID, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("source_email_id")), 10, 64)
	draftID := strings.TrimSpace(r.FormValue("draft_id"))
	for _, existingID := range r.Form["existing_attachment_id"] {
		attID, err := strconv.ParseInt(existingID, 10, 64)
		if err != nil {
			return nil, nil, fmt.Errorf("attachment not found")
		}
		info, err := h.db.GetComposeAttachmentForUser(ctx, attID, userID, sourceID, draftID)
		if err != nil || info == nil {
			return nil, nil, fmt.Errorf("attachment not found")
		}
		storagePath, err := h.ensureAttachmentStorage(ctx, info)
		if err != nil || strings.TrimSpace(storagePath) == "" {
			return nil, nil, fmt.Errorf("attachment not available")
		}
		outgoing = append(outgoing, message.OutgoingAttachment{Filename: info.Filename, ContentType: info.ContentType, Path: storagePath, Size: info.SizeBytes})
		rows = append(rows, storage.AttachmentRow{Filename: info.Filename, ContentType: info.ContentType, SizeBytes: info.SizeBytes, StoragePath: storagePath})
	}

	existingInlineCIDs := r.Form["existing_inline_attachment_cid"]
	for i, existingID := range r.Form["existing_inline_attachment_id"] {
		attID, err := strconv.ParseInt(existingID, 10, 64)
		if err != nil {
			return nil, nil, fmt.Errorf("attachment not found")
		}
		info, err := h.db.GetComposeAttachmentForUser(ctx, attID, userID, sourceID, draftID)
		if err != nil || info == nil {
			return nil, nil, fmt.Errorf("attachment not found")
		}
		storagePath, err := h.ensureAttachmentStorage(ctx, info)
		if err != nil || strings.TrimSpace(storagePath) == "" {
			return nil, nil, fmt.Errorf("attachment not available")
		}
		contentID := info.ContentID
		if cid := cleanContentID(formValueAt(existingInlineCIDs, i, "")); cid != "" {
			contentID = cid
		}
		if contentID == "" {
			contentID = composeInlineContentID(existingID)
		}
		outgoing = append(outgoing, message.OutgoingAttachment{Filename: info.Filename, ContentType: info.ContentType, Path: storagePath, Size: info.SizeBytes, ContentID: contentID, Inline: true})
		rows = append(rows, storage.AttachmentRow{Filename: info.Filename, ContentType: info.ContentType, SizeBytes: info.SizeBytes, ContentID: contentID, Inline: true, StoragePath: storagePath})
	}

	return outgoing, rows, nil
}

func formValueAt(values []string, idx int, fallback string) string {
	if idx >= 0 && idx < len(values) && values[idx] != "" {
		return values[idx]
	}
	return fallback
}

type composeSourceAttachment struct {
	ID          int64  `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	Existing    bool   `json:"existing"`
	PreviewURL  string `json:"preview_url"`
	ContentID   string `json:"content_id,omitempty"`
}

func (h *Handler) handleComposeSource(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	// A local ID identifies a particular mailbox copy. Older reply bars
	// only supply the account and Message-ID, which must be unambiguous.
	var localID int64
	if emailID := q.Get("email_id"); emailID != "" {
		id, err := strconv.ParseInt(emailID, 10, 64)
		if err != nil || id <= 0 {
			http.NotFound(w, r)
			return
		}
		localID = id
	} else {
		accountID := q.Get("account_id")
		messageID := q.Get("message_id")
		if accountID == "" || messageID == "" {
			http.Error(w, i18n.T(r.Context(), "server.error.missing_message"), http.StatusBadRequest)
			return
		}
		if !h.requireOwnedAccount(w, r, accountID) {
			return
		}
		id, err := h.db.GetMessageLocalIDByInternetIDInternal(r.Context(), accountID, messageID)
		if err != nil || id == 0 {
			http.NotFound(w, r)
			return
		}
		localID = id
	}
	userID := h.userID(r.Context())
	email, err := h.db.GetEmailByIDForUser(r.Context(), strconv.FormatInt(localID, 10), userID)
	if err != nil || email == nil {
		http.NotFound(w, r)
		return
	}
	// A message answered from the list may never have been opened, so its
	// body may not be downloaded yet; the reply quotes it.
	if !h.db.IsBodyFetchedInternal(r.Context(), localID) {
		h.ensureBodyFetched(r.Context(), localID, email.AccountID)
		if fetched, err := h.db.GetEmailByIDForUser(r.Context(), email.ID, userID); err == nil && fetched != nil {
			email = fetched
		}
	}
	attachments := make([]composeSourceAttachment, 0, len(email.Attachments))
	inlineImages := make([]composeSourceAttachment, 0)
	for _, att := range email.Attachments {
		if att.Inline {
			// The quoted body names these parts by cid:, and compose
			// sends them along again as the message's own inline parts.
			if att.ContentID != "" {
				inlineImages = append(inlineImages, composeSourceAttachment{
					ID:          att.ID,
					Filename:    att.Filename,
					ContentType: att.ContentType,
					Size:        att.SizeBytes,
					Existing:    true,
					PreviewURL:  attachmentPreviewURL(att.ID, att.ContentType, att.Filename),
					ContentID:   att.ContentID,
				})
			}
			continue
		}
		attachments = append(attachments, composeSourceAttachment{
			ID:          att.ID,
			Filename:    att.Filename,
			ContentType: att.ContentType,
			Size:        att.SizeBytes,
			Existing:    true,
			PreviewURL:  attachmentPreviewURL(att.ID, att.ContentType, att.Filename),
		})
	}
	htmlBody := ""
	if originalBody, err := h.originalBodyFromStoredMessage(r.Context(), email.ID, localID, userID); err == nil && len(originalBody) > 0 {
		htmlBody = string(originalBody)
	}
	if htmlBody == "" {
		htmlBody = email.HTMLBody
	}
	htmlBody = composeSourceCIDReferences(htmlBody, localID, inlineImages)
	// Remote images in the quoted message are sent only when the reader
	// already chose to load the message's remote content, as they do it in
	// the reading pane.
	remoteAllowed := h.db.IsRemoteContentAllowedForMessageForUser(r.Context(), localID, userID)
	if !remoteAllowed && email.From.Email != "" {
		remoteAllowed = h.db.IsRemoteContentAllowedForSenderForUser(r.Context(), email.From.Email, userID)
	}
	identityID := ""
	sharedFrom := ""
	ownEmails := []string{}
	// A message sent to an address at one of the account's catch-all
	// domains is answered from that address, typed as a one-time From.
	var oneTimeFrom map[string]string
	catchAllDomains := func(accountID string) []string {
		domains, err := h.db.ReplyCatchAllDomains(r.Context(), userID, accountID)
		if err != nil {
			log.Printf("compose source %s: catch-all domains: %v", email.ID, err)
			return nil
		}
		return domains
	}
	account, err := h.ownedAccount(r.Context(), email.AccountID)
	if err == nil && account != nil && account.Provider == providers.ProviderLocal {
		accounts, err := h.db.GetAccounts(r.Context(), userID)
		if err != nil {
			log.Printf("compose source %s: accounts to answer from: %v", email.ID, err)
		} else if from := accountForReply(accounts, email, catchAllDomains); from != nil {
			account = from
		}
	}
	accountID := email.AccountID
	if err == nil && account != nil {
		accountID = account.ID
		identities, err := h.db.ListAccountIdentities(r.Context(), userID, accountID)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		folderMailbox, lookupErr := h.db.FolderSharedMailbox(r.Context(), email.FolderID)
		from := replyFrom(account, identities, email, folderMailbox, catchAllDomains(accountID))
		identityID = from.Identity.ID
		if from.Address != "" {
			oneTimeFrom = map[string]string{"name": account.FromName(), "email": from.Address}
		}
		if account.Provider == providers.ProviderOutlook {
			if lookupErr != nil || email.FolderID == "" {
				http.NotFound(w, r)
				return
			}
			if folderMailbox != "" {
				active, accessErr := h.db.OutlookSenderMailbox(r.Context(), email.AccountID, folderMailbox)
				if accessErr != nil || active != folderMailbox {
					if accessErr == nil {
						accessErr = storage.ErrOutlookUnavailable
					}
					status, text := composeSenderError(r.Context(), accessErr)
					writeComposeJSONError(w, r, status, text)
					return
				}
				sharedFrom = folderMailbox
			}
		}
		ownEmails = append(ownAddresses(account, identities), from.CatchAll...)
		if sharedFrom != "" {
			ownEmails = append(ownEmails, sharedFrom)
		}
	} else {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"account_id":     accountID,
		"identity_id":    identityID,
		"one_time_from":  oneTimeFrom,
		"shared_from":    sharedFrom,
		"own_emails":     ownEmails,
		"message_id":     email.InternetMessageID,
		"references":     email.References,
		"subject":        email.Subject,
		"from_name":      email.From.Name,
		"from_email":     email.From.Email,
		"date":           email.DateFull,
		"to":             contactsToAddressList(email.To),
		"cc":             contactsToAddressList(email.CC),
		"body":           email.TextBody,
		"html_body":      htmlBody,
		"attachments":    attachments,
		"email_id":       email.ID,
		"inline_images":  inlineImages,
		"remote_allowed": remoteAllowed,
	})
}

// composeSourceCIDReferences turns the quoted message's inline parts back
// from their Gofer addresses to cid: references, which compose attaches
// again. A Gofer address would reach the recipient as a broken link. The
// sender chooses the Content-IDs, so each is cleaned, in inlineImages too, as
// it is when the reply is sent, and written as text: one with quotes or tags
// in it could otherwise add to the HTML, which was already sanitized.
func composeSourceCIDReferences(body string, messageID int64, inlineImages []composeSourceAttachment) string {
	for i := range inlineImages {
		local := inlineContentURL(messageID, inlineImages[i].ContentID)
		inlineImages[i].ContentID = cleanContentID(inlineImages[i].ContentID)
		reference := "cid:" + html.EscapeString(inlineImages[i].ContentID)
		body = strings.ReplaceAll(body, local, reference)
		body = strings.ReplaceAll(body, html.EscapeString(local), reference)
	}
	return body
}

// copyDraftAttachment copies an attachment of a saved draft for the compose
// window that opens the draft, and returns the copy's ID and size. The window
// then has the file as if it had been uploaded there. The draft's own
// attachments get new IDs with every save and every sync, so the window can't
// keep naming those.
func (h *Handler) copyDraftAttachment(ctx context.Context, attachmentID int64) (string, int64, error) {
	userID := h.userID(ctx)
	info, err := h.db.GetAttachmentFetchInfoForUser(ctx, attachmentID, userID)
	if err != nil {
		return "", 0, fmt.Errorf("load attachment: %w", err)
	}
	path, err := h.ensureAttachmentStorage(ctx, info)
	if err != nil {
		return "", 0, fmt.Errorf("get file: %w", err)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", 0, fmt.Errorf("open file: %w", err)
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return "", 0, fmt.Errorf("read file size: %w", err)
	}
	id, _, err := h.blobStore.StoreComposeAttachment(ctx, userID, info.Filename, file)
	if err != nil {
		return "", 0, fmt.Errorf("copy file: %w", err)
	}
	return id, stat.Size(), nil
}

func (h *Handler) handleGetDraft(w http.ResponseWriter, r *http.Request) {
	email, err := h.db.GetEmailByIDForUser(r.Context(), r.PathValue("id"), h.userID(r.Context()))
	if err != nil || email == nil || !email.IsDraft {
		http.NotFound(w, r)
		return
	}
	// A draft picked up from a thread may not have been opened yet, so its
	// body may not be downloaded. Without it the editor would open with only
	// the preview text.
	// Per-user storage fetched it before this handler ran (userComposeHandler).
	if msgID, err := strconv.ParseInt(email.ID, 10, 64); err == nil && h.userMutationState == nil && !h.db.IsBodyFetchedInternal(r.Context(), msgID) {
		h.ensureBodyFetched(r.Context(), msgID, email.AccountID)
		if fetched, err := h.db.GetEmailByIDForUser(r.Context(), email.ID, h.userID(r.Context())); err == nil && fetched != nil && fetched.IsDraft {
			email = fetched
		}
	}
	type draftAttachment struct {
		ID          string `json:"id"`
		Filename    string `json:"filename"`
		ContentType string `json:"content_type"`
		Size        int64  `json:"size"`
		Existing    bool   `json:"existing"`
		PreviewURL  string `json:"preview_url"`
		ContentID   string `json:"content_id,omitempty"`
	}
	attachments := make([]draftAttachment, 0, len(email.Attachments))
	inlineImages := make([]draftAttachment, 0)
	if len(email.Attachments) > 0 && h.userMutationState == nil {
		h.cleanupUnreferencedComposeAttachments(r.Context())
	}
	for _, att := range email.Attachments {
		file := draftAttachment{ID: strconv.FormatInt(att.ID, 10), Filename: att.Filename, ContentType: att.ContentType, Size: att.SizeBytes, Existing: true, PreviewURL: attachmentPreviewURL(att.ID, att.ContentType, att.Filename)}
		if id, size, err := h.copyDraftAttachment(r.Context(), att.ID); err != nil {
			// The draft still opens. Its first save tries to get the file again,
			// and says so if it can't.
			log.Printf("open draft message=%s: copy attachment %d: %v", email.ID, att.ID, err)
		} else {
			file.ID, file.Size, file.Existing = id, size, false
			file.PreviewURL = composeAttachmentPreviewURL(id, att.ContentType, att.Filename)
		}
		if att.Inline {
			file.ContentID = att.ContentID
			inlineImages = append(inlineImages, file)
			continue
		}
		attachments = append(attachments, file)
	}
	// A one-time From comes back with its way of sending: the one a waiting
	// send has, or else the one draftSender picks.
	identityID := ""
	var oneTime map[string]string
	sharedFrom := ""
	if account, err := h.ownedAccount(r.Context(), email.AccountID); err == nil && account != nil {
		if identities, err := h.db.ListAccountIdentities(r.Context(), h.userID(r.Context()), email.AccountID); err == nil {
			sender, isOneTime := draftSender(account, identities, email.From.Name, email.From.Email)
			if account.Provider == providers.ProviderOutlook {
				box, lookupErr := h.db.FolderSharedMailbox(r.Context(), email.FolderID)
				if lookupErr != nil || email.FolderID == "" {
					http.NotFound(w, r)
					return
				}
				if box != "" {
					identity := replyFrom(account, identities, email, box, nil).Identity
					active, accessErr := h.db.OutlookSenderMailbox(r.Context(), email.AccountID, box)
					if accessErr != nil || active != box || (email.From.Email != "" && !strings.EqualFold(box, email.From.Email)) {
						if accessErr == nil {
							accessErr = storage.ErrOutlookUnavailable
						}
						status, text := composeSenderError(r.Context(), accessErr)
						writeComposeJSONError(w, r, status, text)
						return
					}
					sender, isOneTime, sharedFrom = identityComposeSender(identity), false, box
				}
			}
			if isOneTime {
				if localID, err := strconv.ParseInt(email.ID, 10, 64); err == nil {
					if pending, err := h.db.OutgoingSendForMessageInternal(r.Context(), localID); err == nil && pending != nil {
						var snapshot outgoingMessageSnapshot
						if json.Unmarshal(pending.MessageJSON, &snapshot) == nil && strings.EqualFold(snapshot.FromEmail, sender.Email) {
							sender.IdentityID = ""
							if snapshot.IdentitySMTP {
								sender.IdentityID = snapshot.IdentityID
							}
						}
					}
				}
				oneTime = map[string]string{"name": sender.Name, "email": sender.Email, "send_via": sender.IdentityID}
			} else {
				identityID = sender.IdentityID
			}
		} else {
			http.NotFound(w, r)
			return
		}
	} else {
		http.NotFound(w, r)
		return
	}
	localID, err := strconv.ParseInt(email.ID, 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// A save between loading the message and reading its version must not
	// give this editor a version it never saw.
	version := storage.LocalDraftVersion(localID, email.ReceivedAt)
	current, err := h.db.DraftVersion(r.Context(), email.AccountID, email.InternetMessageID, localID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if current.SavedAt.Equal(email.ReceivedAt) {
		version = current.Token
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"draft_version": version,
		"account_id":    email.AccountID,
		"identity_id":   identityID,
		"shared_from":   sharedFrom,
		"one_time_from": oneTime,
		"draft_id":      email.InternetMessageID,
		"to":            contactsToAddressList(email.To),
		"cc":            contactsToAddressList(email.CC),
		"bcc":           contactsToAddressList(email.BCC),
		"subject":       email.Subject,
		"body":          email.TextBody,
		"html_body":     email.HTMLBody,
		// A draft written in Markdown opens in Markdown again.
		"compose_format": composeDraftFormat(email.TextBody, email.HTMLBody),
		"compose_macros": h.draftMacros(r.Context(), localID),
		"scheduled_for":  h.draftScheduledFor(r.Context(), localID),
		"in_reply_to":    email.InReplyTo,
		"references":     email.References,
		"attachments":    attachments,
		"inline_images":  inlineImages,
	})
}

func (h *Handler) handleDeleteDraft(w http.ResponseWriter, r *http.Request) {
	email, err := h.db.GetEmailByIDForUser(r.Context(), r.PathValue("id"), h.userID(r.Context()))
	if err != nil || email == nil || !email.IsDraft {
		http.NotFound(w, r)
		return
	}
	draftPaths := attachmentStoragePaths(email.Attachments)
	draftProvider, _ := h.db.GetDraftProviderInfoInternal(r.Context(), email.AccountID, email.InternetMessageID)
	if err := h.queueIMAPDraftDelete(r.Context(), email.AccountID, email.InternetMessageID, draftProvider); err != nil {
		writeComposeJSONError(w, r, http.StatusInternalServerError, "failed to queue remote draft deletion")
		return
	}
	if messageID, err := strconv.ParseInt(email.ID, 10, 64); err == nil {
		_ = h.db.CancelOutgoingSendForMessage(r.Context(), messageID)
	}
	folderID, err := h.db.DeleteDraftMessage(r.Context(), email.AccountID, email.InternetMessageID)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"error": i18n.T(r.Context(), "server.msg.failed_to_discard_draft")})
		return
	}
	if folderID != "" {
		h.publishMutation(email.AccountID, folderID)
	}
	if draftProvider != nil && strings.TrimSpace(draftProvider.AccountProvider) == providers.ProviderOutlook {
		h.retireOutlookDraft(r.Context(), email.AccountID, draftProvider.ProviderMessageID)
	}
	if draftProvider != nil && strings.TrimSpace(draftProvider.AccountProvider) == providers.ProviderGmail {
		if err := h.deleteGmailAPIDraft(r.Context(), email.AccountID, draftProvider.ProviderMessageID); err != nil {
			log.Printf("gmail draft delete account=%s draft=%s: %v", email.AccountID, email.InternetMessageID, err)
		}
	}
	if draftProvider != nil && strings.TrimSpace(draftProvider.AccountProvider) == providers.ProviderJMAP {
		if err := h.deleteJMAPDraft(r.Context(), email.AccountID, email.InternetMessageID, draftProvider.ProviderMessageID); err != nil {
			log.Printf("jmap draft delete account=%s draft=%s: %v", email.AccountID, email.InternetMessageID, err)
		}
	}
	h.deleteComposeAttachmentPaths(draftPaths)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "discarded"})
}

func contactsToAddressList(contacts []models.Contact) string {
	parts := make([]string, 0, len(contacts))
	for _, c := range contacts {
		if c.Email == "" {
			continue
		}
		parts = append(parts, message.FormatAddress(c.Name, c.Email))
	}
	return strings.Join(parts, ", ")
}

// contactAddresses reads each contact as one address to send to. Those
// without an address are left out, as contactsToAddressList leaves them out,
// and one whose address isn't a single address is an error.
func contactAddresses(contacts []models.Contact) ([]*netmail.Address, error) {
	var addresses []*netmail.Address
	for _, c := range contacts {
		if c.Email == "" {
			continue
		}
		parsed, err := message.ParseAddressList(message.FormatAddress(c.Name, c.Email))
		if err != nil {
			return nil, err
		}
		if len(parsed) != 1 {
			return nil, fmt.Errorf("%q is not one address", c.Email)
		}
		addresses = append(addresses, parsed[0])
	}
	return addresses, nil
}

// composeRecipients reads who the message in the compose form goes to. One
// recipient is enough, in To, Cc or Bcc. A list with an entry that isn't an
// address is refused, rather than sending the message without that list. The
// error is text for the person sending.
func composeRecipients(r *http.Request) (to, cc, bcc []*netmail.Address, err error) {
	to, toErr := message.ParseAddressList(r.FormValue("to"))
	cc, ccErr := message.ParseAddressList(r.FormValue("cc"))
	bcc, bccErr := message.ParseAddressList(r.FormValue("bcc"))
	if errors.Join(toErr, ccErr, bccErr) != nil {
		return nil, nil, nil, errors.New(i18n.T(r.Context(), "js.compose.send.invalid_recipients"))
	}
	if len(to)+len(cc)+len(bcc) == 0 {
		return nil, nil, nil, errors.New("Please enter at least one recipient.")
	}
	return to, cc, bcc, nil
}

func (h *Handler) handleCompose(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeComposeJSONError(w, r, http.StatusBadRequest, "invalid form data")
		return
	}

	ctx := r.Context()
	accountID := r.FormValue("account_id")
	if accountID == "" {
		accountID = h.accountStore.GetFirstAccountID(ctx, h.userID(ctx))
	}
	if accountID == "" {
		writeComposeJSONError(w, r, http.StatusBadRequest, "no account configured")
		return
	}

	account, err := h.ownedAccount(ctx, accountID)
	if err != nil || account == nil {
		writeComposeJSONError(w, r, http.StatusNotFound, "account not found")
		return
	}

	toAddrs, ccAddrs, bccAddrs, err := composeRecipients(r)
	if err != nil {
		writeComposeJSONError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	attachments, _, err := h.collectComposeAttachments(r)
	if err != nil {
		writeComposeJSONError(w, r, http.StatusNotFound, err.Error())
		return
	}
	body := r.FormValue("body")
	htmlBody := strings.TrimSpace(r.FormValue("html_body"))
	if composeMarkdown(r) {
		// Markdown mode sends the text as written, with the HTML it makes.
		htmlBody, err = message.RenderMarkdown(body)
		if err != nil {
			log.Printf("compose: %v", err)
			writeComposeJSONError(w, r, http.StatusInternalServerError, i18n.T(ctx, "compose.markdown.render_failed"))
			return
		}
	}
	if err := validateComposeMessageSize(attachments, body, htmlBody); err != nil {
		writeComposeJSONError(w, r, http.StatusBadRequest, err.Error())
		return
	}

	if composeTextOnly(r) && !composeMarkdown(r) {
		// Plain text mode sends the text alone, with no HTML part.
		htmlBody = ""
	} else if htmlBody != "" {
		htmlBody = string(message.SanitizeOutgoingHTML([]byte(htmlBody)))
		if !strings.Contains(strings.ToLower(htmlBody), "<html") {
			htmlBody = "<html><body>" + htmlBody + "</body></html>"
		}
	} else if body != "" {
		htmlBody = "<html><body><pre style=\"white-space:pre-wrap;font-family:sans-serif\">" + template.HTMLEscapeString(body) + "</pre></body></html>"
	}
	sender, err := h.composeSenderFor(ctx, account, r, true)
	if err != nil {
		status, text := composeSenderError(ctx, err)
		writeComposeJSONError(w, r, status, text)
		return
	}

	inReplyTo, references := h.validComposeThreadHeaders(ctx, accountID, sender.Email, r.FormValue("subject"), r.FormValue("in_reply_to"), r.FormValue("references"))
	msg := &message.OutgoingMessage{
		To:          toAddrs,
		CC:          ccAddrs,
		Bcc:         bccAddrs,
		Subject:     r.FormValue("subject"),
		TextBody:    body,
		HTMLBody:    htmlBody,
		InReplyTo:   inReplyTo,
		References:  references,
		MessageID:   message.NewMessageID(),
		Date:        time.Now().UTC(),
		Attachments: attachments,
	}
	sender.apply(msg)
	draftID := strings.TrimSpace(r.FormValue("draft_id"))
	draftVersion := r.FormValue("draft_version")

	var localDraftMessageID int64
	if draftID != "" {
		localDraftMessageID, err = h.db.GetMessageLocalIDByInternetIDInternal(ctx, accountID, draftID)
		if err != nil {
			writeComposeJSONError(w, r, 409, i18n.T(ctx, "compose.outlook.draft"))
			return
		}
		// A draft Gofer no longer has, deleted from another device say, leaves
		// no copy in another mailbox to mix up, so it is sent as it is.
		if account.Provider == providers.ProviderOutlook && localDraftMessageID != 0 {
			previous, err := h.db.GetDraftProviderInfoInternal(ctx, accountID, draftID)
			if err != nil || previous == nil || previous.MessageID != localDraftMessageID {
				writeComposeJSONError(w, r, 409, i18n.T(ctx, "compose.outlook.draft"))
				return
			}
			box, err := h.db.FolderSharedMailbox(ctx, previous.FolderID)
			if err != nil {
				writeComposeJSONError(w, r, 500, i18n.T(ctx, "compose.outlook.lookup"))
				return
			}
			if box != sender.GraphMailbox {
				if !composeFromChanged(r) {
					writeComposeJSONError(w, r, 409, i18n.T(ctx, "compose.outlook.draft"))
					return
				}
				saved, failure := h.saveComposeDraftFromForm(ctx, r)
				if failure != nil {
					writeComposeRequestError(w, r, failure)
					return
				}
				if saved.MessageID != localDraftMessageID || saved.Sender == nil || saved.Sender.GraphMailbox != sender.GraphMailbox {
					writeComposeJSONError(w, r, 409, i18n.T(ctx, "compose.outlook.draft"))
					return
				}
				// What goes out is the version just saved, not the one the
				// form came with.
				draftVersion = saved.Version
			}
		}
	}
	queued, err := h.queueComposeMessage(ctx, composeDraftSaveResult{AccountID: accountID, MessageID: localDraftMessageID, DraftID: draftID, Version: draftVersion}, msg, time.Now().UTC(), false)
	if err != nil {
		log.Printf("compose: queue account=%s: %v", accountID, err)
		writeComposeJSONError(w, r, http.StatusInternalServerError, "failed to queue message")
		return
	}
	h.signalOutgoingWorker()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]string{"status": "sending", "send_id": queued.ID})
}

func (h *Handler) handleComposeSchedule(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeComposeJSONError(w, r, http.StatusBadRequest, "invalid form data")
		return
	}

	userID := h.userID(r.Context())
	scheduledFor, err := h.scheduledSendTime(r, userID)
	if err != nil {
		writeComposeJSONError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if !scheduledFor.After(time.Now().Add(30 * time.Second)) {
		writeComposeJSONError(w, r, http.StatusBadRequest, "Choose a time at least 1 minute in the future.")
		return
	}

	if _, _, _, err := composeRecipients(r); err != nil {
		writeComposeJSONError(w, r, http.StatusBadRequest, err.Error())
		return
	}

	// It is sent as it would be now, so a From its way of sending refuses is
	// refused before the draft is saved.
	if account, err := h.ownedAccount(r.Context(), r.FormValue("account_id")); err == nil && account != nil {
		if _, err := h.composeSenderFor(r.Context(), account, r, true); err != nil {
			status, text := composeSenderError(r.Context(), err)
			writeComposeJSONError(w, r, status, text)
			return
		}
	}
	saved, composeErr := h.saveComposeDraftFromForm(r.Context(), r)
	if composeErr != nil {
		writeComposeRequestError(w, r, composeErr)
		return
	}

	msg, err := h.outgoingMessageFromDraft(r.Context(), saved.MessageID)
	if err != nil {
		writeComposeJSONError(w, r, http.StatusInternalServerError, "failed to prepare scheduled message")
		return
	}
	if saved.Sender != nil {
		// The form says how to send it, which the draft alone can't.
		saved.Sender.apply(msg)
	}
	// Dated when it goes out, as Gmail and Outlook date a scheduled message:
	// the MIME is built now and sent unchanged, Date header included.
	msg.Date = scheduledFor.UTC()
	scheduled, err := h.queueComposeMessage(r.Context(), saved, msg, scheduledFor, true)
	if err != nil {
		writeComposeJSONError(w, r, http.StatusInternalServerError, "failed to schedule message")
		return
	}
	h.publishMutation(saved.AccountID, "scheduled")

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"status":        "scheduled",
		"send_id":       scheduled.ID,
		"draft_id":      saved.DraftID,
		"scheduled_for": scheduled.SendAfter.Format(time.RFC3339),
	})
}

func (h *Handler) scheduleLocation(ctx context.Context, userID, submittedTimezone string) (*time.Location, error) {
	settings := h.db.GetUISettings(ctx, userID)
	timezone := strings.TrimSpace(settings["timezone"])
	if timezone == "" || timezone == "local" {
		timezone = strings.TrimSpace(submittedTimezone)
	}
	if timezone == "" || timezone == "local" {
		return time.Local, nil
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return nil, fmt.Errorf("Use a valid timezone.")
	}
	return loc, nil
}

// scheduledSendTime is when a scheduled send goes out: schedule_at, an
// RFC 3339 instant that needs no zone, or the form's date, hour and minute
// read in the user's zone.
func (h *Handler) scheduledSendTime(r *http.Request, userID string) (time.Time, error) {
	if value := strings.TrimSpace(r.FormValue("schedule_at")); value != "" {
		at, err := time.Parse(time.RFC3339, value)
		if err != nil || at.Second() != 0 || at.Nanosecond() != 0 || at.Minute()%5 != 0 {
			return time.Time{}, fmt.Errorf("Use a valid schedule time.")
		}
		return at.UTC(), nil
	}
	loc, err := h.scheduleLocation(r.Context(), userID, r.FormValue("schedule_timezone"))
	if err != nil {
		return time.Time{}, err
	}
	return parseScheduledSendWallTime(r.FormValue("schedule_date"), r.FormValue("schedule_hour"), r.FormValue("schedule_minute"), loc)
}

func parseScheduledSendWallTime(dateValue, hourValue, minuteValue string, loc *time.Location) (time.Time, error) {
	dateValue = strings.TrimSpace(dateValue)
	hourValue = strings.TrimSpace(hourValue)
	minuteValue = strings.TrimSpace(minuteValue)
	if dateValue == "" || hourValue == "" || minuteValue == "" {
		return time.Time{}, fmt.Errorf("Choose when to send this message.")
	}
	dateParts := strings.Split(dateValue, "-")
	if len(dateParts) != 3 {
		return time.Time{}, fmt.Errorf("Use a valid schedule date.")
	}
	year, errYear := strconv.Atoi(dateParts[0])
	month, errMonth := strconv.Atoi(dateParts[1])
	day, errDay := strconv.Atoi(dateParts[2])
	hour, errHour := strconv.Atoi(hourValue)
	minute, errMinute := strconv.Atoi(minuteValue)
	if errYear != nil || errMonth != nil || errDay != nil || errHour != nil || errMinute != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 || minute%5 != 0 {
		return time.Time{}, fmt.Errorf("Use a valid schedule time.")
	}
	if loc == nil {
		loc = time.Local
	}
	scheduled := time.Date(year, time.Month(month), day, hour, minute, 0, 0, loc)
	local := scheduled.In(loc)
	if local.Year() != year || local.Month() != time.Month(month) || local.Day() != day || local.Hour() != hour || local.Minute() != minute {
		return time.Time{}, fmt.Errorf("Use a valid schedule time.")
	}
	return scheduled.UTC(), nil
}

func outgoingAttachmentsFromStored(atts []models.Attachment) []message.OutgoingAttachment {
	out := make([]message.OutgoingAttachment, 0, len(atts))
	for _, att := range atts {
		out = append(out, message.OutgoingAttachment{
			Filename:    att.Filename,
			ContentType: att.ContentType,
			Path:        att.StoragePath,
			Size:        att.SizeBytes,
			ContentID:   att.ContentID,
			Inline:      att.Inline,
		})
	}
	return out
}

func (h *Handler) saveSentMessage(ctx context.Context, accountID string, msg *message.OutgoingMessage) {
	raw, err := message.BuildMIMEMessage(msg)
	if err != nil {
		return
	}
	h.saveSentMessageSnapshot(ctx, accountID, msg, raw)
}

// saveSentMessageRecordIn records a sent message in sentFolderID.
func (h *Handler) saveSentMessageRecordIn(ctx context.Context, accountID, sentFolderID string, msg *message.OutgoingMessage) {
	snippet := sentSnippet(msg.TextBody, msg.Subject)
	if err := h.db.UpsertSyncMessages(ctx, []storage.SyncMessage{{
		AccountID:     accountID,
		FolderID:      sentFolderID,
		MessageID:     msg.MessageID,
		InReplyTo:     msg.InReplyTo,
		References:    msg.References,
		Subject:       msg.Subject,
		FromName:      msg.FromName,
		FromEmail:     msg.FromEmail,
		DateSent:      msg.Date,
		Snippet:       snippet,
		IsRead:        true,
		ToRecipients:  draftRecipients(msg.To),
		CCRecipients:  draftRecipients(msg.CC),
		BCCRecipients: draftRecipients(msg.Bcc),
	}}); err != nil {
		return
	}
}

func outgoingAttachmentPaths(atts []message.OutgoingAttachment) []string {
	paths := make([]string, 0, len(atts))
	for _, att := range atts {
		if att.Path != "" {
			paths = append(paths, att.Path)
		}
	}
	return paths
}

func attachmentStoragePaths(atts []models.Attachment) []string {
	paths := make([]string, 0, len(atts))
	for _, att := range atts {
		if att.StoragePath != "" {
			paths = append(paths, att.StoragePath)
		}
	}
	return paths
}

func (h *Handler) composeDraftAttachmentPaths(ctx context.Context, accountID, internetMessageID string) []string {
	if accountID == "" || internetMessageID == "" {
		return nil
	}
	rows, err := h.db.Read().QueryContext(ctx, `
		SELECT att.storage_path
		FROM attachments att
		JOIN messages m ON m.id = att.message_id
		JOIN message_folder_state mfs ON m.id = mfs.message_id
		WHERE m.account_id = ? AND m.internet_message_id = ? AND mfs.is_draft = 1`, accountID, internetMessageID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var path string
		if rows.Scan(&path) == nil && path != "" {
			paths = append(paths, path)
		}
	}
	return paths
}

func (h *Handler) deleteComposeAttachmentPaths(paths []string) {
	for _, path := range paths {
		clean := filepath.Clean(path)
		if strings.Contains(clean, string(filepath.Separator)+"_compose"+string(filepath.Separator)) {
			_ = os.Remove(clean)
		}
	}
}

// validComposeThreadHeaders returns the In-Reply-To and References a message
// sent from accountID gets, or none when it isn't a reply to mail its owner
// has with the same subject. That mail can be in another of their accounts:
// Local folders send nothing, and From can be changed while replying. When
// several mailboxes have it, the copy in the mailbox of from is used.
func (h *Handler) validComposeThreadHeaders(ctx context.Context, accountID, from, subject, inReplyToRaw, referencesRaw string) (string, string) {
	if !message.IsReplyOrForwardSubject(subject) {
		return "", ""
	}
	ids := message.ParseMessageIDs(inReplyToRaw)
	if len(ids) == 0 {
		return "", ""
	}
	parentID := ids[0]
	accountIDs, err := h.replyParentAccounts(ctx, accountID)
	if err != nil {
		log.Printf("list the accounts of account %s's owner for a reply: %v", accountID, err)
		accountIDs = []string{accountID}
	}
	for _, id := range accountIDs {
		if sentID, ok := h.replyParent(ctx, id, parentID, from, subject); ok {
			if sentID != "" && sentID != parentID {
				referencesRaw = strings.ReplaceAll(referencesRaw, "<"+parentID+">", "<"+sentID+">")
				parentID = sentID
			}
			inReplyTo := "<" + parentID + ">"
			return inReplyTo, message.FormatReferences(referencesRaw, inReplyTo)
		}
	}
	return "", ""
}

// replyParentAccounts lists the accounts of accountID's owner, that one first.
func (h *Handler) replyParentAccounts(ctx context.Context, accountID string) ([]string, error) {
	rows, err := h.db.Read().QueryContext(ctx, `SELECT id FROM accounts
		WHERE COALESCE(user_id, '') = (SELECT COALESCE(user_id, '') FROM accounts WHERE id = ?)
		ORDER BY id != ?, id`, accountID, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// replyParent looks in one account for the message with parentID that a
// message with subject answers, and returns the ID its recipients have. from
// is the address the answer goes out from.
func (h *Handler) replyParent(ctx context.Context, accountID, parentID, from, subject string) (sentID string, ok bool) {
	parents, err := h.db.ComposeParents(ctx, accountID, parentID, from)
	if err != nil {
		log.Printf("find the message a reply answers in account %s: %v", accountID, err)
		return "", false
	}
	// The parent's own subject, not its stored normalized_subject: mail
	// saved before Gofer knew a prefix, such as 答复:, still has it there.
	want := message.BaseSubject(subject)
	for _, parent := range parents {
		if want != "" && message.BaseSubject(parent.Subject) == want {
			return parent.MessageID, true
		}
	}
	return "", false
}

func sentSnippet(body, subject string) string {
	snippet := strings.TrimSpace(body)
	if snippet == "" {
		return subject
	}
	snippet = strings.Join(strings.Fields(snippet), " ")
	runes := []rune(snippet)
	if len(runes) > 180 {
		return string(runes[:180])
	}
	return snippet
}

var (
	errInvalidMessageTarget  = errors.New("invalid message id")
	errMessageTargetNotFound = errors.New("message not found")
)

func (h *Handler) getMessageInfo(ctx context.Context, idStr string) (int64, *storage.MessageMutationInfo, error) {
	msgID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || msgID <= 0 {
		return 0, nil, errInvalidMessageTarget
	}
	info, err := h.db.GetMessageMutationInfoForUser(ctx, msgID, h.userID(ctx))
	if err != nil {
		return 0, nil, fmt.Errorf("get message info: %w", err)
	}
	if info == nil {
		return 0, nil, errMessageTargetNotFound
	}
	if err := h.checkUserMessageMutation(ctx, info); err != nil {
		return 0, nil, err
	}
	return msgID, info, nil
}

func (h *Handler) getMessageInfoForFolder(ctx context.Context, idStr, folderID string) (int64, *storage.MessageMutationInfo, error) {
	msgID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || msgID <= 0 {
		return 0, nil, errInvalidMessageTarget
	}
	if strings.TrimSpace(folderID) != "" {
		folderID, err = h.resolveFolderID(ctx, h.userID(ctx), folderID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return 0, nil, errMessageTargetNotFound
			}
			return 0, nil, fmt.Errorf("resolve folder: %w", err)
		}
	}
	info, err := h.db.GetMessageMutationInfoForFolderForUser(ctx, msgID, folderID, h.userID(ctx))
	if err != nil {
		return 0, nil, fmt.Errorf("get message info: %w", err)
	}
	if info == nil {
		return 0, nil, errMessageTargetNotFound
	}
	if err := h.checkUserMessageMutation(ctx, info); err != nil {
		return 0, nil, err
	}
	return msgID, info, nil
}

func writeMessageTargetError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errInvalidMessageTarget):
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_message_id"), http.StatusBadRequest)
	case errors.Is(err, errMessageTargetNotFound), errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
	case errors.Is(err, errUserMessageMutationUnsupported):
		http.Error(w, i18n.T(r.Context(), "server.error.mail_changes_for_this_account_are_not"), http.StatusNotImplemented)
	default:
		log.Printf("message target lookup failed: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_message"), http.StatusInternalServerError)
	}
}

func (h *Handler) connectIMAP(ctx context.Context, accountID string) (*imap.Client, error) {
	cfg, err := h.accountStore.GetConfig(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("get config: %w", err)
	}
	password, err := h.resolvePassword(ctx, cfg, accountID)
	if err != nil {
		return nil, fmt.Errorf("get credentials: %w", err)
	}
	return imap.NewClient(ctx, cfg, password)
}

func (h *Handler) publishMutation(accountID, folderID string) {
	if h.userMutationState != nil {
		h.userMutationState.events = append(h.userMutationState.events, mail.Event{
			Type: mail.EventMutation, UserID: h.userMutationState.owner, AccountID: accountID, FolderID: folderID,
		})
		return
	}
	h.syncer.Events().Publish(mail.Event{
		Type:      mail.EventMutation,
		AccountID: accountID,
		FolderID:  folderID,
	})
}

func (h *Handler) publishThreadMutation(infos []storage.ThreadMessageMutationInfo) {
	seen := make(map[string]bool)
	for _, info := range infos {
		if info.FolderID == "" || seen[info.FolderID] {
			continue
		}
		seen[info.FolderID] = true
		h.publishMutation(info.AccountID, info.FolderID)
	}
}

func threadUIDsByFolder(infos []storage.ThreadMessageMutationInfo) map[string][]uint32 {
	groups := make(map[string][]uint32)
	for _, info := range infos {
		if info.FolderRemoteID == "" || info.RemoteUID == 0 {
			continue
		}
		groups[info.FolderRemoteID] = append(groups[info.FolderRemoteID], info.RemoteUID)
	}
	return groups
}

type messageBulkTarget struct {
	ID       string `json:"id"`
	Thread   bool   `json:"thread"`
	FolderID string `json:"folder_id,omitempty"`
}

type messageBulkRequest struct {
	Permanent bool `json:"permanent,omitempty"`
	// ForGood deletes the messages for good from whatever folder they are
	// in, without passing through Trash, as a move that deletes them does.
	ForGood bool `json:"for_good,omitempty"`
	// AllOrNone is for a caller that has looked up which folder each target
	// is in and names it: a delete then moves every message from there to
	// Trash, or with ForGood deletes every one for good, or changes none when
	// one has left its folder since. Without ForGood it deletes nothing.
	AllOrNone   bool                    `json:"all_or_none,omitempty"`
	SearchScope *models.MailSearchScope `json:"search_scope,omitempty"`
	Targets     []messageBulkTarget     `json:"targets"`
	State       string                  `json:"state"`
	FolderID    string                  `json:"folder_id"`
	Label       string                  `json:"label"`
	FlagColor   string                  `json:"flag_color"`
	// SourceFolderID is the folder a move takes messages from. FolderID is the
	// destination for moves, so the source travels separately.
	SourceFolderID string `json:"source_folder_id"`
}

type ownedMessageTarget struct {
	Target messageBulkTarget
	Infos  []storage.ThreadMessageMutationInfo
}

func (h *Handler) resolveOwnedMessageTargets(ctx context.Context, targets []messageBulkTarget, sourceFolderID string, wholeThread bool) ([]ownedMessageTarget, error) {
	if len(targets) == 0 {
		return nil, errInvalidMessageTarget
	}
	if h.userMutationState != nil && len(targets) > 256 {
		return nil, errInvalidMessageTarget
	}

	userID := h.userID(ctx)
	resolved := make([]ownedMessageTarget, 0, len(targets))
	for _, target := range targets {
		folderID := sourceFolderID
		if strings.TrimSpace(target.FolderID) != "" {
			var err error
			folderID, err = h.resolveFolderID(ctx, userID, strings.TrimSpace(target.FolderID))
			if err != nil {
				return nil, errMessageTargetNotFound
			}
		}
		msgID, info, err := h.getMessageInfoForFolder(ctx, target.ID, folderID)
		if err != nil {
			return nil, err
		}
		if target.FolderID != "" && info.FolderID != folderID {
			return nil, errMessageTargetNotFound
		}

		infos := []storage.ThreadMessageMutationInfo{{
			MessageID:           msgID,
			MessageMutationInfo: *info,
			IsRead:              info.IsRead,
			IsStarred:           info.IsStarred,
		}}
		// A new draft belongs to no conversation until its account has synced
		// it, so until then the draft alone is the conversation.
		if target.Thread && strings.TrimSpace(info.ThreadID) != "" {
			if wholeThread {
				infos, err = h.db.GetThreadMutationInfosForUser(ctx, info.AccountID, info.ThreadID, userID)
			} else {
				infos, err = h.db.GetThreadMutationInfosForFolderForUser(ctx, info.AccountID, info.ThreadID, info.FolderID, userID)
			}
			if err != nil {
				return nil, fmt.Errorf("get thread mutation targets: %w", err)
			}
			if len(infos) == 0 {
				return nil, errMessageTargetNotFound
			}
		}
		resolved = append(resolved, ownedMessageTarget{Target: target, Infos: infos})
	}
	return resolved, nil
}

func decodeMessageBulkRequest(r *http.Request) (messageBulkRequest, error) {
	var payload messageBulkRequest
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		return payload, err
	}
	if len(payload.Targets) == 0 {
		return payload, errors.New("no messages selected")
	}
	return payload, nil
}

func messageBulkTargets(payload messageBulkRequest) []messageBulkTarget {
	seenMessages := map[string]bool{}
	seenThreads := map[string]bool{}
	targets := make([]messageBulkTarget, 0, len(payload.Targets))
	for _, target := range payload.Targets {
		id := strings.TrimSpace(target.ID)
		if id == "" {
			continue
		}
		key := id
		if target.Thread {
			key = "thread:" + id
			if seenThreads[key] {
				continue
			}
			seenThreads[key] = true
		} else {
			if seenMessages[key] {
				continue
			}
			seenMessages[key] = true
		}
		targets = append(targets, messageBulkTarget{ID: id, Thread: target.Thread, FolderID: strings.TrimSpace(target.FolderID)})
	}
	return targets
}

func (h *Handler) handleToggleRead(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	ctx := r.Context()

	msgID, info, err := h.getMessageInfo(ctx, idStr)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}

	targetRead := !info.IsRead
	switch r.URL.Query().Get("state") {
	case "read":
		targetRead = true
	case "unread":
		targetRead = false
	}

	ctx = storage.WithUserMailAction(ctx, readMailAction(targetRead))
	if err := h.db.SetMessageReadAndQueueForUser(ctx, msgID, targetRead, h.userID(ctx)); err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
		return
	}
	h.signalMessageMutationWorker()

	h.publishMutation(info.AccountID, info.FolderID)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]bool{"is_read": targetRead})
}

func (h *Handler) handleMarkMessagesRead(w http.ResponseWriter, r *http.Request) {
	payload, err := decodeMessageBulkRequest(r)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_request_body"), http.StatusBadRequest)
		return
	}

	targetRead := payload.State != "unread" && payload.State != "false"
	ctx := h.messageMutationContext(r.Context())
	targets, err := h.resolveMessageBulkTargets(ctx, payload, strings.TrimSpace(payload.FolderID), true)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}
	updated := 0
	for _, target := range targets {
		messageIDs := make([]int64, 0, len(target.Infos))
		for _, info := range target.Infos {
			messageIDs = append(messageIDs, info.MessageID)
		}
		ctx = storage.WithUserMailAction(ctx, readMailAction(targetRead))
		if err := h.db.SetMessagesReadAndQueueForUser(ctx, messageIDs, targetRead, h.userID(ctx)); err != nil {
			http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
			return
		}
		updated++
		h.signalMessageMutationWorker()
		if target.Target.Thread {
			h.publishThreadMutation(target.Infos)
		} else {
			h.publishMutation(target.Infos[0].AccountID, target.Infos[0].FolderID)
		}
	}

	if payload.SearchScope != nil {
		writeMailSearchFlagResult(w, updated, targets)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]int{"updated": updated})
}

func (h *Handler) handleMarkMessagesStarred(w http.ResponseWriter, r *http.Request) {
	payload, err := decodeMessageBulkRequest(r)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_request_body"), http.StatusBadRequest)
		return
	}
	targetStarred := payload.State != "unstarred" && payload.State != "false"
	ctx := h.messageMutationContext(r.Context())
	targets, err := h.resolveMessageBulkTargets(ctx, payload, strings.TrimSpace(payload.FolderID), true)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}
	updated := 0

	for _, target := range targets {
		messageIDs := make([]int64, 0, len(target.Infos))
		for _, info := range target.Infos {
			messageIDs = append(messageIDs, info.MessageID)
		}
		ctx = storage.WithUserMailAction(ctx, starMailAction(targetStarred))
		if err := h.db.SetMessagesStarredAndQueueForUser(ctx, messageIDs, targetStarred, h.userID(ctx)); err != nil {
			http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
			return
		}
		updated++
		h.signalMessageMutationWorker()
		if target.Target.Thread {
			h.publishThreadMutation(target.Infos)
		} else {
			h.publishMutation(target.Infos[0].AccountID, target.Infos[0].FolderID)
		}
	}

	if payload.SearchScope != nil {
		writeMailSearchFlagResult(w, updated, targets)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]int{"updated": updated})
}

func (h *Handler) handleArchiveMessages(w http.ResponseWriter, r *http.Request) {
	payload, err := decodeMessageBulkRequest(r)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_request_body"), http.StatusBadRequest)
		return
	}
	ctx := h.messageMutationContext(r.Context())
	targets, err := h.resolveMessageBulkTargets(ctx, payload, strings.TrimSpace(payload.FolderID), false)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}
	updated := 0
	noArchive := 0

	for _, target := range targets {
		currentInfo := target.Infos[0].MessageMutationInfo
		if currentInfo.FolderRole == "archive" || currentInfo.FolderRole == "trash" {
			continue
		}
		archiveFolderID, _, err := h.db.FolderIDByRoleNear(ctx, currentInfo.AccountID, currentInfo.FolderID, "archive")
		if missingFolder(w, currentInfo.AccountID, "archive", archiveFolderID, err) {
			noArchive++
			continue
		}
		if err != nil || archiveFolderID == currentInfo.FolderID {
			continue
		}
		ctx = storage.WithUserMailAction(ctx, storage.MailActionArchive)
		if _, err := h.queueMessageMoves(ctx, target.Infos, archiveFolderID); err != nil {
			http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
			return
		}
		updated++
		h.publishThreadMutation(target.Infos)
		h.publishMutation(currentInfo.AccountID, archiveFolderID)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]int{"updated": updated, "no_archive": noArchive})
}

// handleUnarchiveMessages moves archived messages back to their account's Inbox.
// Messages of a thread that sit in other folders, such as Sent, stay put. In
// Local folders with no Inbox chosen they stay in Archive, and the answer
// names the missing folder so the page offers to choose one.
func (h *Handler) handleUnarchiveMessages(w http.ResponseWriter, r *http.Request) {
	payload, err := decodeMessageBulkRequest(r)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_request_body"), http.StatusBadRequest)
		return
	}
	ctx := h.messageMutationContext(r.Context())
	targets, err := h.resolveMessageBulkTargets(ctx, payload, strings.TrimSpace(payload.FolderID), false)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}
	updated := 0

	for _, target := range targets {
		var archived []storage.ThreadMessageMutationInfo
		for _, info := range target.Infos {
			if info.FolderRole == "archive" {
				archived = append(archived, info)
			}
		}
		if len(archived) == 0 {
			continue
		}
		accountID := archived[0].AccountID
		inboxFolderID, _, err := h.db.FolderIDByRoleNear(ctx, accountID, archived[0].FolderID, "inbox")
		if err == nil && inboxFolderID == "" && archived[0].AccountProvider == providers.ProviderLocal {
			noteMissingFolder(w, accountID, "inbox")
		}
		if err != nil || inboxFolderID == "" {
			continue
		}
		ctx = storage.WithUserMailAction(ctx, storage.MailActionUnarchive)
		if _, err := h.queueMessageMoves(ctx, archived, inboxFolderID); err != nil {
			http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
			return
		}
		updated++
		h.publishThreadMutation(archived)
		h.publishMutation(accountID, inboxFolderID)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]int{"updated": updated})
}

func (h *Handler) handleDeleteMessages(w http.ResponseWriter, r *http.Request) {
	payload, err := decodeMessageBulkRequest(r)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_request_body"), http.StatusBadRequest)
		return
	}
	if payload.AllOrNone {
		h.deleteAllOrNone(w, r, payload)
		return
	}
	ctx := h.messageMutationContext(r.Context())
	sourceFolderID := strings.TrimSpace(payload.FolderID)
	targets, err := h.resolveMessageBulkTargets(ctx, payload, sourceFolderID, false)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}
	updated := 0
	noTrash := 0
	var sends storage.DeletedSendOutcome
	// Search results can hold mail already in Trash. Deleting it again is for
	// good, so it is kept and named back until the reader confirms.
	keptTrash := []messageBulkTarget{}

	for _, target := range targets {
		currentInfo := target.Infos[0].MessageMutationInfo
		if payload.ForGood && currentInfo.FolderRole != "trash" {
			ctx = storage.WithUserMailAction(ctx, storage.MailActionDelete)
			deleted, err := h.queuePermanentDeletes(ctx, target.Infos)
			if err != nil {
				http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
				return
			}
			sends.Add(deleted)
		} else if currentInfo.FolderRole == "trash" {
			if payload.SearchScope != nil && !payload.Permanent {
				keptTrash = append(keptTrash, target.Target)
				continue
			}
			ctx = storage.WithUserMailAction(ctx, storage.MailActionDelete)
			deleted, err := h.queuePermanentDeletes(ctx, target.Infos)
			if err != nil {
				http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
				return
			}
			sends.Add(deleted)
		} else {
			trashFolderID, _, err := h.db.FolderIDByRoleNear(ctx, currentInfo.AccountID, currentInfo.FolderID, "trash")
			if err != nil || trashFolderID == "" {
				missingFolder(w, currentInfo.AccountID, "trash", trashFolderID, err)
				noTrash++
				continue
			}
			ctx = storage.WithUserMailAction(ctx, storage.MailActionDelete)
			moved, err := h.queueMessageMoves(ctx, target.Infos, trashFolderID)
			if err != nil {
				http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
				return
			}
			sends.Add(moved)
			h.publishMutation(currentInfo.AccountID, trashFolderID)
		}
		updated++
		h.publishThreadMutation(target.Infos)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	result := withSendOutcome(map[string]any{"updated": updated, "no_trash": noTrash}, sends)
	if payload.SearchScope != nil {
		result["kept_trash"] = keptTrash
	}
	json.NewEncoder(w).Encode(result)
}

// deleteAllOrNone is handleDeleteMessages for a request with AllOrNone. The
// folder a message was found in is checked again by the transaction that
// changes it, so a message that reaches or leaves Trash meanwhile is a
// conflict, and is never deleted in place of being moved.
func (h *Handler) deleteAllOrNone(w http.ResponseWriter, r *http.Request, payload messageBulkRequest) {
	ctx := storage.WithUserMailAction(h.messageMutationContext(r.Context()), storage.MailActionDelete)
	targets, err := h.resolveOwnedMessageTargets(ctx, messageBulkTargets(payload), "", false)
	if err != nil {
		writeDeleteAllOrNoneError(w, r, err)
		return
	}
	for _, target := range targets {
		if target.Target.FolderID == "" {
			http.Error(w, i18n.T(r.Context(), "server.error.invalid_request_body"), http.StatusBadRequest)
			return
		}
	}
	// Two messages of one conversation, both named, bring each other along.
	var infos []storage.ThreadMessageMutationInfo
	var places []storage.MessageInFolder
	for _, target := range targets {
		for _, info := range target.Infos {
			place := storage.MessageInFolder{MessageID: info.MessageID, FolderID: info.FolderID}
			if !slices.Contains(places, place) {
				infos, places = append(infos, info), append(places, place)
			}
		}
	}
	var sends storage.DeletedSendOutcome
	if payload.ForGood {
		sends, err = h.db.PermanentlyDeleteFromFoldersAndQueueForUser(ctx, places, h.userID(ctx))
	} else {
		sends, err = h.moveAllToTrash(ctx, w, infos)
	}
	if err != nil {
		writeDeleteAllOrNoneError(w, r, err)
		return
	}
	h.signalMessageMutationWorker()
	h.publishThreadMutation(infos)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(withSendOutcome(map[string]any{"updated": len(targets)}, sends))
}

// moveAllToTrash moves every message to its mailbox's Trash, or none. One in
// Trash, or without a Trash to go to, is errMessageTargetNotFound.
func (h *Handler) moveAllToTrash(ctx context.Context, w http.ResponseWriter, infos []storage.ThreadMessageMutationInfo) (storage.DeletedSendOutcome, error) {
	var moves []storage.MessageMove
	accounts := map[string]string{} // by the Trash folder
	for _, info := range infos {
		if i := slices.IndexFunc(moves, func(m storage.MessageMove) bool { return m.SourceFolderID == info.FolderID }); i >= 0 {
			moves[i].MessageIDs = append(moves[i].MessageIDs, info.MessageID)
			continue
		}
		trashFolderID, _, err := h.db.FolderIDByRoleNear(ctx, info.AccountID, info.FolderID, "trash")
		if info.FolderRole == "trash" || missingFolder(w, info.AccountID, "trash", trashFolderID, err) {
			return storage.DeletedSendOutcome{}, errMessageTargetNotFound
		}
		if err != nil {
			return storage.DeletedSendOutcome{}, err
		}
		accounts[trashFolderID] = info.AccountID
		moves = append(moves, storage.MessageMove{MessageIDs: []int64{info.MessageID}, SourceFolderID: info.FolderID, DestinationFolderID: trashFolderID})
	}
	sends, err := h.db.MoveMessageGroupsAndQueueForUser(ctx, moves, h.userID(ctx))
	if err != nil {
		return sends, err
	}
	for trashFolderID, accountID := range accounts {
		h.publishMutation(accountID, trashFolderID)
	}
	return sends, nil
}

// writeDeleteAllOrNoneError says that nothing was changed. Only MCP clients
// read it.
func writeDeleteAllOrNoneError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errMessageTargetNotFound), errors.Is(err, sql.ErrNoRows):
		http.Error(w, "nothing was changed: a message was moved or deleted meanwhile, so look the messages up again", http.StatusConflict)
	case errors.Is(err, errInvalidMessageTarget), errors.Is(err, errUserMessageMutationUnsupported):
		writeMessageTargetError(w, r, err)
	default:
		log.Printf("delete messages, all or none: %v", err)
		http.Error(w, "nothing was changed: Gofer could not save the change", http.StatusInternalServerError)
	}
}

// handleMoveMessages moves messages to a folder. The destination is either one
// account's folder, which every message must belong to, or a combined folder
// such as "inbox", which sends each message to that folder of its own account.
// Nothing is moved unless every message can go where it was sent.
func (h *Handler) handleMoveMessages(w http.ResponseWriter, r *http.Request) {
	payload, err := decodeMessageBulkRequest(r)
	if err != nil {
		moveRefused(w, r, "invalid request body", http.StatusBadRequest)
		return
	}
	destFolderID := strings.TrimSpace(payload.FolderID)
	if destFolderID == "" {
		moveRefused(w, r, "folder_id required", http.StatusBadRequest)
		return
	}
	ctx := h.messageMutationContext(r.Context())
	combinedRole := ""
	switch destFolderID {
	case "inbox", "archive", "spam", "trash":
		combinedRole = destFolderID
	case "starred", "sent", "drafts", "scheduled", "all":
		moveRefused(w, r, "messages cannot be moved to this folder", http.StatusBadRequest)
		return
	}
	destAccountID := ""
	if combinedRole == "" {
		destFolderID, err = h.resolveFolderID(ctx, h.userID(ctx), destFolderID)
		if err != nil {
			moveRefused(w, r, "destination folder not found", http.StatusBadRequest)
			return
		}
		if remoteID, err := h.db.GetFolderRemoteID(ctx, destFolderID); err != nil || remoteID == "" {
			moveRefused(w, r, "destination folder not found", http.StatusBadRequest)
			return
		}
		destAccountID, err = h.db.GetFolderAccountID(ctx, destFolderID)
		if err != nil || destAccountID == "" {
			moveRefused(w, r, "destination folder not found", http.StatusBadRequest)
			return
		}
	}
	targets, err := h.resolveMessageBulkTargets(ctx, payload, strings.TrimSpace(payload.SourceFolderID), false)
	if err != nil {
		log.Printf("message move refused: %v", err)
		writeMessageTargetError(w, r, err)
		return
	}

	destinations := make([]string, len(targets))
	for i, target := range targets {
		info := target.Infos[0].MessageMutationInfo
		if combinedRole == "" {
			if info.AccountID != destAccountID {
				moveRefused(w, r, "messages from another account cannot be moved to this folder", http.StatusBadRequest)
				return
			}
			destinations[i] = destFolderID
			continue
		}
		folderID, err := h.combinedFolderIDForAccount(ctx, info.AccountID, combinedRole)
		if err != nil || folderID == "" {
			moveRefused(w, r, "an account has no folder of this kind", http.StatusBadRequest)
			return
		}
		destinations[i] = folderID
	}

	// Validate the full selection before queuing any of its moves.
	for i, target := range targets {
		for _, info := range target.Infos {
			if info.AccountProvider != providers.ProviderOutlook {
				continue
			}
			box, err := h.db.FolderSharedMailbox(ctx, destinations[i])
			if err != nil || box != info.GraphMailbox {
				moveRefused(w, r, i18n.T(ctx, "mail.move.outlook_mailbox"), 400)
				return
			}
		}
	}
	updated := 0
	var sends storage.DeletedSendOutcome
	for i, target := range targets {
		var moving []storage.ThreadMessageMutationInfo
		for _, info := range target.Infos {
			if info.FolderID != destinations[i] {
				moving = append(moving, info)
			}
		}
		if len(moving) == 0 {
			continue
		}
		ctx = storage.WithUserMailAction(ctx, storage.MailActionMove)
		moved, err := h.queueMessageMoves(ctx, moving, destinations[i])
		if err != nil {
			moveRefused(w, r, err.Error(), http.StatusInternalServerError)
			return
		}
		sends.Add(moved)
		updated++
		h.publishThreadMutation(moving)
		h.publishMutation(moving[0].AccountID, destinations[i])
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(withSendOutcome(map[string]any{"updated": updated}, sends))
}

// moveRefused answers a refused move and logs why, since the browser only
// shows the reason to the user.
func moveRefused(w http.ResponseWriter, r *http.Request, reason string, status int) {
	log.Printf("message move refused (%d): %s", status, reason)
	http.Error(w, serverText(r.Context(), reason), status)
}

// combinedFolderIDForAccount is an account's folder behind a combined folder.
// Some servers call their spam folder junk.
func (h *Handler) combinedFolderIDForAccount(ctx context.Context, accountID, role string) (string, error) {
	folderID, _, err := h.db.GetFolderIDByRole(ctx, accountID, role)
	if err != nil || folderID != "" || role != "spam" {
		return folderID, err
	}
	folderID, _, err = h.db.GetFolderIDByRole(ctx, accountID, "junk")
	return folderID, err
}

func (h *Handler) handleToggleStar(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	ctx := r.Context()

	msgID, info, err := h.getMessageInfoForFolder(ctx, idStr, r.URL.Query().Get("folder_id"))
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}

	targetStarred := !info.IsStarred
	ctx = storage.WithUserMailAction(ctx, starMailAction(targetStarred))
	if err := h.db.SetMessageStarredAndQueueForUser(ctx, msgID, targetStarred, h.userID(ctx)); err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
		return
	}

	h.signalMessageMutationWorker()

	h.publishMutation(info.AccountID, info.FolderID)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]bool{"is_starred": targetStarred})
}

func (h *Handler) handleToggleThreadRead(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	ctx := r.Context()

	targets, err := h.resolveOwnedMessageTargets(ctx, []messageBulkTarget{{ID: idStr, Thread: true}}, "", true)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}
	infos := targets[0].Infos

	hasUnread := false
	for _, info := range infos {
		if !info.IsRead {
			hasUnread = true
			break
		}
	}
	targetRead := hasUnread
	switch r.URL.Query().Get("state") {
	case "read":
		targetRead = true
	case "unread":
		targetRead = false
	}
	messageIDs := make([]int64, 0, len(infos))
	for _, info := range infos {
		messageIDs = append(messageIDs, info.MessageID)
	}
	ctx = storage.WithUserMailAction(ctx, readMailAction(targetRead))
	if err := h.db.SetMessagesReadAndQueueForUser(ctx, messageIDs, targetRead, h.userID(ctx)); err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
		return
	}

	h.signalMessageMutationWorker()

	h.publishThreadMutation(infos)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]bool{"is_read": targetRead})
}

// handleToggleThreadStar unstars every message in the thread when any of them is starred,
// and otherwise stars them all.
func (h *Handler) handleToggleThreadStar(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	ctx := r.Context()

	targets, err := h.resolveOwnedMessageTargets(ctx, []messageBulkTarget{{ID: idStr, Thread: true}}, "", true)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}
	infos := targets[0].Infos

	targetStarred := true
	for _, info := range infos {
		if info.IsStarred {
			targetStarred = false
			break
		}
	}
	messageIDs := make([]int64, 0, len(infos))
	for _, info := range infos {
		messageIDs = append(messageIDs, info.MessageID)
	}
	ctx = storage.WithUserMailAction(ctx, starMailAction(targetStarred))
	if err := h.db.SetMessagesStarredAndQueueForUser(ctx, messageIDs, targetStarred, h.userID(ctx)); err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
		return
	}

	h.signalMessageMutationWorker()

	h.publishThreadMutation(infos)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]bool{"is_starred": targetStarred})
}

func (h *Handler) handleArchiveThread(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	ctx := r.Context()

	targets, err := h.resolveOwnedMessageTargets(ctx, []messageBulkTarget{{ID: idStr, Thread: true}}, "", false)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}
	infos := targets[0].Infos
	info := infos[0].MessageMutationInfo
	if info.FolderRole == "archive" || info.FolderRole == "trash" {
		http.Error(w, i18n.T(r.Context(), "server.error.thread_cannot_be_archived_from_this_folder"), http.StatusBadRequest)
		return
	}

	archiveFolderID, _, err := h.db.FolderIDByRoleNear(ctx, info.AccountID, info.FolderID, "archive")
	if err != nil || archiveFolderID == "" {
		missingFolder(w, info.AccountID, "archive", archiveFolderID, err)
		http.Error(w, missingFolderText(r.Context(), err, "server.error.this_account_has_no_archive_folder"), http.StatusBadRequest)
		return
	}
	if archiveFolderID == info.FolderID {
		http.Error(w, i18n.T(r.Context(), "server.error.thread_is_already_archived"), http.StatusBadRequest)
		return
	}

	// The page says how many emails went and which of the conversation's
	// stayed, such as replies in Sent; counted before they move.
	scope, err := h.threadScope(ctx, info.AccountID, info.ThreadID, infos)
	if err != nil {
		log.Printf("archive thread: %v", err)
	}
	staying := ""
	if len(scope.Staying) > 0 {
		if accounts, err := h.db.GetAccounts(ctx, h.userID(ctx)); err != nil {
			log.Printf("archive thread: name folders: %v", err)
		} else {
			staying = views.MailThreadStayingText(r.Context(), scope, accounts)
		}
	}

	ctx = storage.WithUserMailAction(ctx, storage.MailActionArchive)
	if _, err := h.queueMessageMoves(ctx, infos, archiveFolderID); err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
		return
	}
	h.publishThreadMutation(infos)
	h.publishMutation(info.AccountID, archiveFolderID)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]any{"status": "archived", "count": scope.Moving, "staying": staying})
}

func (h *Handler) handleDeleteThread(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	ctx := r.Context()
	targets, err := h.resolveOwnedMessageTargets(ctx, []messageBulkTarget{{ID: idStr, Thread: true}}, r.URL.Query().Get("folder_id"), false)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}
	infos := targets[0].Infos
	currentInfo := infos[0].MessageMutationInfo
	var sends storage.DeletedSendOutcome

	// permanent=1 deletes for good without a Trash folder, as the page offers
	// when the account has none.
	if currentInfo.FolderRole == "trash" || r.URL.Query().Get("permanent") == "1" {
		ctx = storage.WithUserMailAction(ctx, storage.MailActionDelete)
		sends, err = h.queuePermanentDeletes(ctx, infos)
		if err != nil {
			http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
			return
		}
	} else {
		trashFolderID, _, err := h.db.FolderIDByRoleNear(ctx, currentInfo.AccountID, currentInfo.FolderID, "trash")
		if err != nil || trashFolderID == "" {
			missingFolder(w, currentInfo.AccountID, "trash", trashFolderID, err)
			http.Error(w, missingFolderText(r.Context(), err, "server.error.this_account_has_no_trash_folder"), http.StatusBadRequest)
			return
		}
		ctx = storage.WithUserMailAction(ctx, storage.MailActionDelete)
		sends, err = h.queueMessageMoves(ctx, infos, trashFolderID)
		if err != nil {
			http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
			return
		}
		h.publishMutation(currentInfo.AccountID, trashFolderID)
	}
	h.publishThreadMutation(infos)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(withSendOutcome(map[string]any{"status": "deleted"}, sends))
}

func (h *Handler) handleDeleteMessage(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	ctx := r.Context()

	msgID, info, err := h.getMessageInfoForFolder(ctx, idStr, r.URL.Query().Get("folder_id"))
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}
	var sends storage.DeletedSendOutcome

	// permanent=1 deletes for good without a Trash folder, as the page offers
	// when the account has none.
	if info.FolderRole == "trash" || r.URL.Query().Get("permanent") == "1" {
		ctx = storage.WithUserMailAction(ctx, storage.MailActionDelete)
		sends, err = h.db.PermanentlyDeleteMessageAndQueueForUserOutcome(ctx, msgID, info.FolderID, h.userID(ctx))
		if err != nil {
			http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
			return
		}
		h.signalMessageMutationWorker()
	} else {
		trashFolderID, _, err := h.db.FolderIDByRoleNear(ctx, info.AccountID, info.FolderID, "trash")
		if err != nil || trashFolderID == "" {
			missingFolder(w, info.AccountID, "trash", trashFolderID, err)
			http.Error(w, missingFolderText(r.Context(), err, "server.error.this_account_has_no_trash_folder"), http.StatusBadRequest)
			return
		}

		ctx = storage.WithUserMailAction(ctx, storage.MailActionDelete)
		sends, err = h.db.MoveMessageAndQueueForUserOutcome(ctx, msgID, info.FolderID, trashFolderID, h.userID(ctx))
		if err != nil {
			http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
			return
		}
		h.signalMessageMutationWorker()
		h.publishMutation(info.AccountID, trashFolderID)
	}

	h.publishMutation(info.AccountID, info.FolderID)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(withSendOutcome(map[string]any{"status": "deleted"}, sends))
}

func (h *Handler) handleMoveMessage(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	ctx := r.Context()

	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_form_data"), http.StatusBadRequest)
		return
	}

	destFolderID := r.FormValue("folder_id")
	if destFolderID == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.folder_id_required"), http.StatusBadRequest)
		return
	}
	var err error
	destFolderID, err = h.resolveFolderID(ctx, h.userID(ctx), destFolderID)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.destination_folder_not_found"), http.StatusBadRequest)
		return
	}

	msgID, info, err := h.getMessageInfo(ctx, idStr)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}

	destRemoteID, err := h.db.GetFolderRemoteID(ctx, destFolderID)
	if err != nil || destRemoteID == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.destination_folder_not_found"), http.StatusBadRequest)
		return
	}

	if info.AccountProvider == providers.ProviderOutlook {
		box, err := h.db.FolderSharedMailbox(ctx, destFolderID)
		if err != nil || box != info.GraphMailbox {
			http.Error(w, i18n.T(ctx, "mail.move.outlook_mailbox"), 400)
			return
		}
	}
	ctx = storage.WithUserMailAction(ctx, storage.MailActionMove)
	sends, err := h.db.MoveMessageAndQueueForUserOutcome(ctx, msgID, info.FolderID, destFolderID, h.userID(ctx))
	if err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
		return
	}
	h.signalMessageMutationWorker()

	h.publishMutation(info.AccountID, info.FolderID)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(withSendOutcome(map[string]any{"status": "moved"}, sends))
}

func (h *Handler) handleRefetchBody(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	ctx := r.Context()

	msgID, info, err := h.getMessageInfo(ctx, idStr)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}

	if err := h.db.ClearEmailDataForUser(ctx, msgID, h.userID(ctx)); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_clear_message_data"), http.StatusInternalServerError)
		return
	}

	h.ensureBodyFetched(ctx, msgID, info.AccountID)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]string{"status": "refetched"})
}

func (h *Handler) handlePrefetchBody(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	ctx := providerquota.Background(r.Context())

	msgID, info, err := h.getMessageInfo(ctx, idStr)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}

	// Downloading a message ahead of the reader doesn't count as opening it.
	if !h.db.IsBodyFetchedInternal(ctx, msgID) {
		err := h.fetchAndStoreBody(message.WithDownloadLimit(ctx, message.AutoDownloadMaxBytes), msgID, info.AccountID)
		if err == nil && h.sharedKeeper != nil {
			if err := h.sharedKeeper.Prefetched(ctx, h.userID(ctx), info.AccountID, msgID); err != nil && ctx.Err() == nil {
				log.Printf("keep mail: message %d was downloaded early: %v", msgID, err)
			}
		}
	}

	w.WriteHeader(http.StatusNoContent)
}

// handleDownloadFullBody downloads a message the reader asked to see although
// it is larger than Gofer downloads on its own.
func (h *Handler) handleDownloadFullBody(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	msgID, info, err := h.getMessageInfo(ctx, r.PathValue("id"))
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}
	if !h.db.IsBodyFetchedInternal(ctx, msgID) {
		parsed, err := h.fetchParsedBody(ctx, msgID, info.AccountID)
		if err != nil {
			if !writeMessageTooLarge(w, r, err) {
				log.Printf("download full message %d: %v", msgID, err)
				http.Error(w, i18n.T(r.Context(), "server.error.this_message_couldn_t_be_downloaded_from"), http.StatusServiceUnavailable)
			}
			return
		}
		h.storeParsedBody(ctx, parsed, msgID, info.AccountID)
	}
	h.messageOpened(ctx, h.userID(ctx), msgID)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleGoogleRedirect(w http.ResponseWriter, r *http.Request) {
	if !h.auth.IsEnabled() || !h.auth.HasGoogleLogin() {
		http.Error(w, i18n.T(r.Context(), "server.error.auth_not_enabled"), http.StatusNotFound)
		return
	}
	clearLegacyOAuthStateCookie(w, h.auth.Config().SecureCookies)
	if previousToken := auth.GetPreAuthToken(r); previousToken != "" {
		err := h.auth.TerminateGoogleAuthorizationChallenge(r.Context(), previousToken)
		auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
		if err != nil && !errors.Is(err, auth.ErrPreAuthChallengeInvalid) {
			http.Error(w, i18n.T(r.Context(), "server.error.failed_to_initialize_authentication"), http.StatusInternalServerError)
			return
		}
	}

	start, err := h.auth.BeginGoogleLogin(r.Context())
	if err != nil {
		log.Printf("Google application login could not start: reason=challenge_initialization_failed")
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_initialize_authentication"), http.StatusInternalServerError)
		return
	}
	challenge := start.Challenge
	auth.SetPreAuthCookie(w, challenge.Token, h.auth.Config().SecureCookies, challenge.ExpiresAt.Sub(challenge.CreatedAt))

	http.Redirect(w, r, start.AuthorizationURL, http.StatusTemporaryRedirect)
}

func (h *Handler) handleGoogleCallback(w http.ResponseWriter, r *http.Request) {
	if !h.auth.IsEnabled() || !h.auth.HasGoogleLogin() {
		http.Error(w, i18n.T(r.Context(), "server.error.auth_not_enabled"), http.StatusNotFound)
		return
	}
	clearLegacyOAuthStateCookie(w, h.auth.Config().SecureCookies)

	preAuthToken := auth.GetPreAuthToken(r)
	purpose := auth.ChallengePurposeFederatedLogin
	if preAuthToken != "" {
		callbackPurpose, err := h.auth.GetGoogleCallbackPurpose(r.Context(), preAuthToken)
		if err == nil {
			purpose = callbackPurpose
		} else if !errors.Is(err, auth.ErrPreAuthChallengeInvalid) {
			log.Printf("Google authorization callback purpose lookup failed")
			h.rejectGoogleCallback(w, r, purpose, preAuthToken, "challenge_lookup_failed", false)
			return
		}
	}
	if !h.auth.IsCanonicalGoogleCallbackRequest(r) {
		h.rejectGoogleCallback(w, r, purpose, preAuthToken, "callback_origin_invalid", true)
		return
	}
	if preAuthToken == "" {
		h.rejectGoogleCallback(w, r, purpose, "", "challenge_missing", false)
		return
	}

	stateParam := r.URL.Query().Get("state")
	if !auth.PreAuthTokensMatch(stateParam, preAuthToken) {
		h.rejectGoogleCallback(w, r, purpose, preAuthToken, "state_mismatch", true)
		return
	}

	code := r.URL.Query().Get("code")
	if code == "" {
		reason := "authorization_code_missing"
		if strings.TrimSpace(r.URL.Query().Get("error")) != "" {
			reason = "provider_denied"
		}
		h.rejectGoogleCallback(w, r, purpose, preAuthToken, reason, true)
		return
	}
	if purpose == auth.ChallengePurposeFederatedLink {
		_, err := h.auth.CompleteGoogleIdentityLink(
			r.Context(), preAuthToken, auth.GetSessionToken(r), code, r.UserAgent(),
		)
		auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
		if err != nil {
			reason := auth.FederatedLoginReason(err)
			if errors.Is(err, auth.ErrFederatedIdentityConflict) {
				reason = auth.FederatedLoginFailureIdentityConflict
			}
			if errors.Is(err, auth.ErrSignInMethodNotAllowed) {
				reason = auth.FederatedLoginFailureMethodNotAllowed
			}
			log.Printf("Google identity link rejected: reason=%s", reason)
			if errors.Is(err, auth.ErrSignInMethodNotAllowed) {
				http.Redirect(w, r, securityMethodNotAllowedPath, http.StatusSeeOther)
				return
			}
			http.Redirect(w, r, "/settings/security?google_link_failed=1", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/settings/security?google_linked=1", http.StatusSeeOther)
		return
	}
	if purpose == auth.ChallengePurposeFederatedEnrollment && h.auth.EnrollmentChallengeIsReset(r.Context(), preAuthToken) {
		h.completeProviderCredentialReset(w, r, googleResetProvider, preAuthToken, code)
		return
	}
	if purpose == auth.ChallengePurposeFederatedEnrollment {
		result, err := h.auth.CompleteGoogleEnrollment(
			r.Context(), preAuthToken, code, r.UserAgent(),
		)
		auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
		if err != nil {
			reason := auth.FederatedLoginReason(err)
			if errors.Is(err, auth.ErrFederatedIdentityConflict) {
				reason = auth.FederatedLoginFailureIdentityConflict
			}
			log.Printf("Google invitation enrollment rejected: reason=%s", reason)
			if reason == auth.FederatedLoginFailureMethodNotAllowed {
				http.Redirect(w, r, invitationEnrollmentPath+"?error="+loginErrorMethodNotAllowed, http.StatusSeeOther)
				return
			}
			http.Redirect(w, r, invitationEnrollmentPath+"?google_failed=1", http.StatusSeeOther)
			return
		}
		if result == nil || (result.Session == nil) == (result.PreAuthChallenge == nil) {
			http.Redirect(w, r, invitationEnrollmentPath+"?google_failed=1", http.StatusSeeOther)
			return
		}
		if result.PreAuthChallenge != nil {
			mfaChallenge := result.PreAuthChallenge
			auth.ClearSessionCookie(w, h.auth.Config().SecureCookies)
			auth.ClearPasskeyLoginChallengeCookie(w, h.auth.Config().SecureCookies)
			auth.SetPreAuthCookie(
				w, mfaChallenge.Token, h.auth.Config().SecureCookies,
				mfaChallenge.ExpiresAt.Sub(mfaChallenge.CreatedAt),
			)
			http.Redirect(w, r, primaryAuthenticationContinuationPath(result), http.StatusSeeOther)
			return
		}
		auth.ClearPasskeyLoginChallengeCookie(w, h.auth.Config().SecureCookies)
		auth.SetSessionCookie(w, result.Session.Token, h.auth.Config().SecureCookies)
		auth.ClearReturnToCookie(w, h.auth.Config().SecureCookies)
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if purpose != auth.ChallengePurposeFederatedLogin {
		h.rejectGoogleCallback(w, r, purpose, preAuthToken, "challenge_purpose_invalid", true)
		return
	}

	user, result, err := h.auth.HandleGoogleCallback(r.Context(), preAuthToken, code, r.UserAgent())
	auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
	if err != nil {
		log.Printf("Google application login rejected: reason=%s", auth.FederatedLoginReason(err))
		http.Redirect(w, r, federatedLoginFailedPath(err), http.StatusSeeOther)
		return
	}

	_ = user
	if result == nil || (result.Session == nil) == (result.PreAuthChallenge == nil) {
		http.Redirect(w, r, "/login?error=auth_failed", http.StatusSeeOther)
		return
	}
	if result.PreAuthChallenge != nil {
		challenge := result.PreAuthChallenge
		auth.ClearSessionCookie(w, h.auth.Config().SecureCookies)
		auth.ClearPasskeyLoginChallengeCookie(w, h.auth.Config().SecureCookies)
		auth.SetPreAuthCookie(
			w, challenge.Token, h.auth.Config().SecureCookies,
			challenge.ExpiresAt.Sub(challenge.CreatedAt),
		)
		http.Redirect(w, r, primaryAuthenticationContinuationPath(result), http.StatusSeeOther)
		return
	}
	auth.ClearPasskeyLoginChallengeCookie(w, h.auth.Config().SecureCookies)
	auth.SetSessionCookie(w, result.Session.Token, h.auth.Config().SecureCookies)
	returnTo := auth.GetReturnTo(r)
	auth.ClearReturnToCookie(w, h.auth.Config().SecureCookies)
	if returnTo == "" {
		returnTo = "/"
	}
	http.Redirect(w, r, returnTo, http.StatusSeeOther)
}

func (h *Handler) rejectGoogleCallback(
	w http.ResponseWriter,
	r *http.Request,
	purpose auth.ChallengePurpose,
	token, reason string,
	terminate bool,
) {
	resetting := purpose == auth.ChallengePurposeFederatedEnrollment && h.auth.EnrollmentChallengeIsReset(r.Context(), token)
	if terminate && token != "" {
		if err := h.auth.TerminateGoogleAuthorizationChallenge(r.Context(), token); err != nil && !errors.Is(err, auth.ErrPreAuthChallengeInvalid) {
			reason = "challenge_termination_failed"
		}
	}
	auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
	if resetting {
		rejectProviderCredentialReset(w, r, googleResetProvider, reason)
		return
	}
	if purpose == auth.ChallengePurposeFederatedLink {
		log.Printf("Google identity link rejected: reason=%s", reason)
		http.Redirect(w, r, "/settings/security?google_link_failed=1", http.StatusSeeOther)
		return
	}
	if purpose == auth.ChallengePurposeFederatedEnrollment {
		log.Printf("Google invitation enrollment rejected: reason=%s", reason)
		http.Redirect(w, r, invitationEnrollmentPath+"?google_failed=1", http.StatusSeeOther)
		return
	}
	log.Printf("Google application login rejected: reason=%s", reason)
	http.Redirect(w, r, "/login?error=auth_failed", http.StatusSeeOther)
}

func clearLegacyOAuthStateCookie(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     "oauth_state",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (h *Handler) handleLogout(w http.ResponseWriter, r *http.Request) {
	loginPath := "/login"
	if auth.GetCurrentUser(r.Context()).IsManagement() {
		loginPath = "/admin/login"
	}
	token := auth.GetSessionToken(r)
	if token != "" {
		actorID := ""
		if user := auth.GetCurrentUser(r.Context()); user != nil {
			actorID = user.ID
		}
		if _, err := h.auth.RevokeSessionByToken(r.Context(), token, actorID, auth.SessionRevocationLogout); err != nil {
			http.Error(w, i18n.T(r.Context(), "server.error.unable_to_sign_out_please_try_again"), http.StatusInternalServerError)
			return
		}
	}
	auth.ClearSessionCookie(w, h.auth.Config().SecureCookies)
	auth.ClearReturnToCookie(w, h.auth.Config().SecureCookies)
	http.Redirect(w, r, loginPath, http.StatusSeeOther)
}

func (h *Handler) handleAccountOAuthAuthorize(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_form_data"), http.StatusBadRequest)
		return
	}

	provider := strings.TrimSpace(r.FormValue("provider"))
	var authorizeURL string
	switch provider {
	case providers.ProviderGmail:
		if h.mailCredentials() == nil || !h.mailCredentials().HasGoogleOAuth() {
			http.Error(w, i18n.T(r.Context(), "server.error.google_oauth_not_configured"), http.StatusBadRequest)
			return
		}
	case providers.ProviderOutlook:
		if h.mailCredentials() == nil || !h.mailCredentials().HasMicrosoftOAuth() {
			http.Error(w, i18n.T(r.Context(), "server.error.microsoft_oauth_not_configured"), http.StatusBadRequest)
			return
		}
	default:
		http.Error(w, i18n.T(r.Context(), "server.error.unsupported_oauth_provider"), http.StatusBadRequest)
		return
	}

	formData := map[string]string{
		"provider":      provider,
		"email_address": r.FormValue("email_address"),
		"display_name":  r.FormValue("display_name"),
		"sender_name":   accountSenderNameFromForm(r),
		"flow_action":   accountOAuthFlowAction(r.FormValue("flow_action")),
		"return_to":     accountOAuthReturnPath(r.FormValue("return_to")),
	}
	if formData["flow_action"] == "reconnect" {
		formData["account_id"] = strings.TrimSpace(r.FormValue("account_id"))
	}
	addProxyChoiceToFlow(r, formData)

	user := auth.GetCurrentUser(r.Context())
	if user == nil || strings.TrimSpace(user.ID) == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.authenticated_user_required"), http.StatusUnauthorized)
		return
	}
	shared := false
	if id := formData["account_id"]; provider == providers.ProviderOutlook && id != "" {
		owner, err := h.db.GetAccountUserID(r.Context(), id)
		if err != nil || owner != user.ID {
			http.NotFound(w, r)
			return
		}
		enabled := h.mailCredentials().MicrosoftSharedEnabled(r.Context(), id)
		shared = outlookSharedReconnect(r, enabled)
		if enabled {
			formData["shared_mail_enabled"] = "true"
		}
		if shared {
			formData["shared_mail"] = "true"
		}
	}
	// Signing in goes through the proxy the account will use.
	proxyCtx, err := h.oauthFlowProxyContext(r.Context(), user.ID, formData)
	if err != nil {
		http.Redirect(w, r, "/settings/accounts?error=proxy_unavailable", http.StatusSeeOther)
		return
	}
	state, err := h.mailCredentials().CreateAccountOAuthFlow(r.Context(), user.ID, auth.GetSessionToken(r), provider, formData)
	if err != nil {
		log.Printf("account oauth authorize: create flow failed: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.could_not_start_account_authorization"), http.StatusInternalServerError)
		return
	}

	switch provider {
	case providers.ProviderGmail:
		authorizeURL = h.mailCredentials().GoogleAccountOAuthURL(state, r.FormValue("calendar_access") == "full")
	case providers.ProviderOutlook:
		if h.mailCredentials().UsesMicrosoftDeviceCode() {
			sendOverSMTP, err := h.microsoftReconnectAsksSMTP(r.Context(), user.ID, formData["account_id"], r.FormValue("mail_access") == "1")
			if err != nil {
				log.Printf("account oauth authorize: %v", err)
				http.Redirect(w, r, "/settings/accounts?error=oauth_device_failed", http.StatusSeeOther)
				return
			}
			if _, err := h.mailCredentials().StartMicrosoftDeviceSignIn(proxyCtx, state, user.ID, auth.GetSessionToken(r), mailauth.MicrosoftMailAccess{SMTP: sendOverSMTP, Shared: shared}); err != nil {
				log.Printf("account oauth authorize: %v", err)
				http.Redirect(w, r, "/settings/accounts?error=oauth_device_failed", http.StatusSeeOther)
				return
			}
			authorizeURL = microsoftDeviceSignInLocation(state)
			break
		}
		authorizeURL = h.mailCredentials().MicrosoftAccountOAuthURL(state, shared)
	}
	redirectFormOutside(w, r, authorizeURL, http.StatusSeeOther)
}

func (h *Handler) handleGoogleAccountCallback(w http.ResponseWriter, r *http.Request) {
	if h.auth == nil || h.mailCredentials() == nil || !h.mailCredentials().HasGoogleOAuth() {
		log.Printf("gmail callback: google oauth not configured")
		http.Error(w, i18n.T(r.Context(), "server.error.google_oauth_not_configured"), http.StatusNotFound)
		return
	}

	flow, code, ok := h.readAccountOAuthCallback(w, r, "gmail callback", providers.ProviderGmail)
	if !ok {
		return
	}
	formData := flow.FormData
	ctx, err := h.oauthFlowProxyContext(r.Context(), flow.UserID, formData)
	if err != nil {
		http.Redirect(w, r, "/settings/accounts?error=proxy_unavailable", http.StatusSeeOther)
		return
	}

	token, err := h.mailCredentials().ExchangeAccountCode(ctx, code)
	if err != nil {
		log.Printf("gmail callback: token exchange failed: %v", err)
		http.Redirect(w, r, "/settings/accounts?error=oauth_exchange_failed", http.StatusSeeOther)
		return
	}

	info, err := h.mailCredentials().GetGoogleAccountInfo(ctx, token)
	if err != nil {
		log.Printf("gmail callback: userinfo failed: %v", err)
		http.Redirect(w, r, "/settings/accounts?error=oauth_userinfo_failed", http.StatusSeeOther)
		return
	}

	if code, err := h.oauthSignInMismatch(r.Context(), flow.UserID, formData, providers.ProviderGmail, info.Sub, info.Email); err != nil {
		log.Printf("gmail callback: check account sign-in: %v", err)
		http.Redirect(w, r, "/settings/accounts?error=create_failed", http.StatusSeeOther)
		return
	} else if code != "" {
		log.Printf("gmail callback: %s: requested %q, authorized google account %q", code, formData["email_address"], info.Email)
		http.Redirect(w, r, "/settings/accounts?error="+code, http.StatusSeeOther)
		return
	}
	displayName := strings.TrimSpace(formData["display_name"])
	if displayName == "" {
		displayName = info.Name
	}

	req := providers.GmailAccountRequest(info.Email, displayName, info.Sub)
	req.Password = "_oauth2_"
	req.ProxyID = formData["proxy"]
	// Only a new account takes it: updating one leaves its sender name.
	req.SenderName = formData["sender_name"]

	userID := flow.UserID
	accountID, err := h.createOrUpdateOAuthMailAccount(r.Context(), userID, req)
	if err != nil {
		log.Printf("gmail callback: create account failed: %v", err)
		http.Redirect(w, r, "/settings/accounts?error=create_failed", http.StatusSeeOther)
		return
	}

	var expiresAt *time.Time
	if !token.Expiry.IsZero() {
		t := token.Expiry
		expiresAt = &t
	}

	scopes, _ := token.Extra("scope").(string)
	err = h.mailCredentials().UpsertOAuthAccount(r.Context(), accountID, providers.OAuthGoogle, info.Sub, token.AccessToken, token.RefreshToken, token.TokenType, expiresAt, scopes)
	if err != nil {
		log.Printf("warning: failed to store oauth tokens for account %s: %v", accountID, err)
	} else if _, _, err := h.resolveImportedLogin(r.Context(), userID, accountID, storage.ImportedLoginSignIn); err != nil {
		log.Printf("gmail callback: turn on imported services for %s: %v", accountID, err)
	}

	h.closeBodyClient(accountID)
	h.syncer.RestartAccount(accountID)
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, err := h.SyncContactAccount(bg, accountID); err != nil && !errors.Is(err, errContactSyncAlreadyRunning) {
			log.Printf("contacts sync %s after gmail connect: %v", accountID, err)
		}
	}()
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, err := h.discoverGoogleCalendarSources(bg, userID, accountID, token.AccessToken, nil); err != nil {
			log.Printf("calendar discovery %s after gmail connect: %v", accountID, err)
		}
	}()

	http.Redirect(w, r, accountOAuthSuccessRedirect(formData), http.StatusSeeOther)
}

func (h *Handler) handleMicrosoftAccountCallback(w http.ResponseWriter, r *http.Request) {
	if h.auth == nil || h.mailCredentials() == nil || !h.mailCredentials().HasMicrosoftOAuth() {
		log.Printf("microsoft callback: microsoft oauth not configured")
		http.Error(w, i18n.T(r.Context(), "server.error.microsoft_oauth_not_configured"), http.StatusNotFound)
		return
	}

	flow, code, ok := h.readAccountOAuthCallback(w, r, "microsoft callback", providers.ProviderOutlook)
	if !ok {
		return
	}

	ctx, err := h.oauthFlowProxyContext(r.Context(), flow.UserID, flow.FormData)
	if err != nil {
		http.Redirect(w, r, "/settings/accounts?error=proxy_unavailable", http.StatusSeeOther)
		return
	}
	token, err := h.mailCredentials().ExchangeMicrosoftAccountCode(ctx, code, flow.FormData["shared_mail"] == "true")
	if err != nil {
		log.Printf("microsoft callback: token exchange failed: %v", err)
		http.Redirect(w, r, "/settings/accounts?error=oauth_exchange_failed", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, h.finishMicrosoftAccount(ctx, flow, token), http.StatusSeeOther)
}

// finishMicrosoftAccount saves the Outlook mailbox a consumed flow authorized
// and returns where to send the browser.
func (h *Handler) finishMicrosoftAccount(ctx context.Context, flow *mailauth.AccountOAuthFlow, token *oauth2.Token) string {
	formData := flow.FormData
	info, err := h.mailCredentials().GetMicrosoftAccountInfo(ctx, token)
	if err != nil {
		log.Printf("microsoft callback: userinfo failed: %v", err)
		return "/settings/accounts?error=oauth_userinfo_failed"
	}

	shared := formData["shared_mail"] == "true"
	if shared && !info.SharedMailGranted(token) {
		return "/settings/accounts?error=oauth_exchange_failed"
	}
	outlookEmail := info.EmailAddress()
	if code, err := h.oauthSignInMismatch(ctx, flow.UserID, formData, providers.ProviderOutlook, info.ProviderAccountID(), outlookEmail); err != nil {
		log.Printf("microsoft callback: check account sign-in: %v", err)
		return "/settings/accounts?error=create_failed"
	} else if code != "" {
		log.Printf("microsoft callback: %s: requested %q, authorized microsoft account %q", code, formData["email_address"], outlookEmail)
		return "/settings/accounts?error=" + code
	}
	displayName := strings.TrimSpace(formData["display_name"])
	if displayName == "" {
		displayName = info.Name
	}
	if displayName == "" {
		displayName = outlookEmail
	}

	providerAccountID := info.ProviderAccountID()
	req := providers.OutlookAccountRequest(outlookEmail, displayName, providerAccountID)
	req.Password = "_oauth2_"
	req.ProxyID = formData["proxy"]
	// Only a new account takes it: updating one leaves its sender name.
	req.SenderName = formData["sender_name"]

	userID := flow.UserID
	accountID, err := h.createOrUpdateOAuthMailAccount(ctx, userID, req)
	if err != nil {
		log.Printf("microsoft callback: create account failed: %v", err)
		return "/settings/accounts?error=create_failed"
	}

	var expiresAt *time.Time
	if !token.Expiry.IsZero() {
		t := token.Expiry
		expiresAt = &t
	}

	scopes, _ := token.Extra("scope").(string)
	scopes = mailauth.MicrosoftGrantScopes(scopes, shared)
	err = h.mailCredentials().UpsertOAuthAccount(ctx, accountID, providers.OAuthMicrosoft, providerAccountID, token.AccessToken, token.RefreshToken, token.TokenType, expiresAt, scopes)
	if err != nil {
		log.Printf("warning: failed to store microsoft oauth tokens for account %s: %v", accountID, err)
	} else {
		if !shared && formData["account_id"] != "" {
			if _, err := h.db.MarkOutlookConsentMissing(ctx, accountID); err != nil {
				log.Printf("microsoft callback: disable shared senders: %v", err)
			}
		}
		if _, _, err := h.resolveImportedLogin(ctx, userID, accountID, storage.ImportedLoginSignIn); err != nil {
			log.Printf("microsoft callback: turn on imported services for %s: %v", accountID, err)
		}
	}

	h.closeBodyClient(accountID)
	h.syncer.RestartAccount(accountID)
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, err := h.SyncContactAccount(bg, accountID); err != nil && !errors.Is(err, errContactSyncAlreadyRunning) {
			log.Printf("contacts sync %s after outlook connect: %v", accountID, err)
		}
	}()
	return accountOAuthSuccessRedirect(formData)
}

// accountOAuthReturnPath is where a reconnect started from a page, such as
// Calendar, goes back to: a path in Gofer, never another site.
func accountOAuthReturnPath(path string) string {
	path = strings.TrimSpace(path)
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.ContainsAny(path, "\\\r\n\t") || len(path) > 512 {
		return ""
	}
	return path
}

// oauthSignInMismatch checks a finished Google or Microsoft sign-in against
// what the flow asked for and returns the error code to show, or "" when it
// may go on. Signing an account in again is bound to that account: the
// sign-in must be to its Google or Microsoft account, and then a new address
// is that account's new address, as after its primary address changed. A
// flow that adds an account, or one for an account saved before Gofer kept
// that account ID, must sign in to the address asked for.
func (h *Handler) oauthSignInMismatch(ctx context.Context, userID string, formData map[string]string, provider, subject, email string) (string, error) {
	if id := strings.TrimSpace(formData["account_id"]); id != "" && accountOAuthFlowAction(formData["flow_action"]) == "reconnect" {
		stored, found, err := h.accountStore.OAuthAccountSubject(ctx, userID, id, provider)
		if err != nil {
			return "", err
		}
		if !found {
			return "oauth_identity_mismatch", nil
		}
		if stored != "" {
			if stored != strings.TrimSpace(subject) {
				return "oauth_identity_mismatch", nil
			}
			return "", nil
		}
	}
	requested := strings.TrimSpace(strings.ToLower(formData["email_address"]))
	authorized := strings.TrimSpace(strings.ToLower(email))
	if requested != "" && authorized != "" && requested != authorized {
		return "oauth_email_mismatch", nil
	}
	return "", nil
}

func accountOAuthFlowAction(action string) string {
	if strings.EqualFold(strings.TrimSpace(action), "reconnect") {
		return "reconnect"
	}
	return "add"
}

func accountOAuthSuccessRedirect(formData map[string]string) string {
	if accountOAuthFlowAction(formData["flow_action"]) == "reconnect" {
		if back := accountOAuthReturnPath(formData["return_to"]); back != "" {
			return back
		}
		return "/settings/accounts?account_reconnected=1"
	}
	return "/settings/accounts?account_added=1"
}

func (h *Handler) readAccountOAuthCallback(w http.ResponseWriter, r *http.Request, logPrefix, provider string) (*mailauth.AccountOAuthFlow, string, bool) {
	user := auth.GetCurrentUser(r.Context())
	if user == nil || strings.TrimSpace(user.ID) == "" {
		log.Printf("%s: missing authenticated user", logPrefix)
		http.Redirect(w, r, "/settings/accounts?error=oauth_session_mismatch", http.StatusSeeOther)
		return nil, "", false
	}
	flow, err := h.mailCredentials().ConsumeAccountOAuthFlow(
		r.Context(),
		r.URL.Query().Get("state"),
		user.ID,
		auth.GetSessionToken(r),
		provider,
	)
	if err != nil {
		log.Printf("%s: consume account oauth flow: %v", logPrefix, err)
		code := "oauth_invalid_state"
		switch {
		case errors.Is(err, mailauth.ErrAccountOAuthFlowExpired):
			code = "oauth_expired_state"
		case errors.Is(err, mailauth.ErrAccountOAuthFlowUserMismatch),
			errors.Is(err, mailauth.ErrAccountOAuthFlowSessionMismatch),
			errors.Is(err, mailauth.ErrAccountOAuthFlowProviderMismatch):
			code = "oauth_session_mismatch"
		}
		http.Redirect(w, r, "/settings/accounts?error="+code, http.StatusSeeOther)
		return nil, "", false
	}
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		log.Printf("%s: no code in URL", logPrefix)
		failure := "oauth_no_code"
		if strings.TrimSpace(r.URL.Query().Get("error")) != "" {
			failure = outlookSignInRefused(provider, flow)
		}
		http.Redirect(w, r, "/settings/accounts?error="+failure, http.StatusSeeOther)
		return nil, "", false
	}
	return flow, code, true
}

func (h *Handler) createOrUpdateOAuthMailAccount(ctx context.Context, userID string, req *models.CreateAccountRequest) (string, error) {
	existingAccountID, err := h.accountStore.FindProviderAccountID(ctx, userID, req.Provider, req.ProviderAccountID, req.EmailAddress)
	if err != nil {
		return "", err
	}
	if existingAccountID != "" {
		if err := h.accountStore.UpdateAccount(ctx, existingAccountID, req); err != nil {
			return "", err
		}
		return existingAccountID, nil
	}
	if err := h.cleanupDeletingAccountForCreate(ctx, userID, req.EmailAddress); err != nil {
		return "", err
	}
	account, err := h.accountStore.CreateAccount(ctx, userID, req)
	if err != nil {
		return "", err
	}
	return account.ID, nil
}

func (h *Handler) cleanupDeletingAccountForCreate(ctx context.Context, userID, email string) error {
	accountID, err := h.accountStore.FindDeletingAccountIDByEmail(ctx, userID, email)
	if err != nil {
		return err
	}
	if accountID == "" {
		return nil
	}
	h.closeBodyClient(accountID)
	if h.syncer != nil {
		h.syncer.StopAccount(accountID)
	}
	return h.cleanupDeletingAccount(ctx, accountID)
}

func (h *Handler) cleanupDeletingAccount(ctx context.Context, accountID string) error {
	return h.cleanupDeletingAccountWithPolicy(ctx, accountID, false)
}

func (h *Handler) cleanupDeletingAccountWithPolicy(ctx context.Context, accountID string, requireBlobRemoval bool) error {
	h.accountDeleteMu.Lock()
	defer h.accountDeleteMu.Unlock()

	deleting, err := h.accountStore.IsAccountDeleting(ctx, accountID)
	if err != nil {
		return fmt.Errorf("check deleting account: %w", err)
	}
	if !deleting {
		return nil
	}

	if h.blobStore != nil {
		log.Printf("delete account cleanup %s: deleting blobs", accountID)
		if err := h.blobStore.DeleteAccount(accountID); err != nil {
			if requireBlobRemoval {
				return fmt.Errorf("delete account blobs: %w", err)
			}
			log.Printf("warning: failed to clean up blob storage for account %s: %v", accountID, err)
		}
	} else if requireBlobRemoval {
		return fmt.Errorf("delete account blobs: blob store is unavailable")
	}

	log.Printf("delete account cleanup %s: deleting database rows", accountID)
	if err := h.accountStore.DeleteAccountWithProgress(ctx, accountID, func(progress config.AccountDeletionProgress) {
		log.Printf("delete account cleanup %s: %s deleted=%d total=%d", accountID, progress.Step, progress.RowsAffected, progress.TotalStepRowsAffected)
	}); err != nil {
		return fmt.Errorf("delete account row: %w", err)
	}
	return nil
}

func (h *Handler) cleanupDeletingUser(ctx context.Context, userID, actorSessionID string) error {
	if h.ownedMailbox != nil {
		return h.ownedMailbox.cleanupOwnedDeletingUser(ctx, userID, actorSessionID)
	}
	h.userDeleteMu.Lock()
	defer h.userDeleteMu.Unlock()
	if h.auth == nil || !h.auth.IsEnabled() {
		return fmt.Errorf("authentication manager is unavailable")
	}
	if h.blobStore == nil {
		return fmt.Errorf("blob store is unavailable")
	}
	if h.accountStore == nil {
		return fmt.Errorf("account store is unavailable")
	}

	accountIDs, err := h.db.GetAccountIDsIncludingDeleting(ctx, userID)
	if err != nil {
		return fmt.Errorf("list user mailboxes: %w", err)
	}
	for _, accountID := range accountIDs {
		h.closeBodyClient(accountID)
		if h.syncer != nil {
			h.syncer.StopAccount(accountID)
		}
		if err := h.cleanupDeletingAccountWithPolicy(ctx, accountID, true); err != nil {
			return fmt.Errorf("clean mailbox %s: %w", accountID, err)
		}
	}
	if err := h.blobStore.DeleteComposeAttachments(userID); err != nil {
		return fmt.Errorf("delete compose attachments: %w", err)
	}
	if _, err := h.auth.CompleteAdministratorUserDeletion(ctx, userID, actorSessionID); err != nil {
		return fmt.Errorf("complete user deletion: %w", err)
	}
	return nil
}

// requireAdminPermission lets a console request through when the
// administrator's role includes permission, with the role in its context
// for the pages to offer only what it allows. Anyone else gets a refusal,
// noted for the audit log. Without accounts there are no roles to check.
func (h *Handler) requireAdminPermission(permission authz.Permission, next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if h.auth == nil || !h.auth.IsEnabled() {
			next(w, r)
			return
		}
		user, session := auth.GetCurrentUser(ctx), auth.GetCurrentSession(ctx)
		if user == nil {
			http.Error(w, i18n.T(ctx, "server.error.admin_access_required"), http.StatusForbidden)
			return
		}
		sessionID := ""
		if session != nil {
			sessionID = session.ID
		}
		grant, err := h.auth.CheckAdministratorPermission(ctx, user.ID, sessionID, permission)
		switch {
		case errors.Is(err, authz.ErrForbidden):
			http.Error(w, i18n.T(ctx, "admin.error.permission_required"), http.StatusForbidden)
			return
		case err != nil:
			log.Printf("admin permission %s: %v", permission, err)
			http.Error(w, i18n.T(ctx, "admin.error.permission_check_failed"), http.StatusInternalServerError)
			return
		}
		next(w, r.WithContext(views.WithAdminGrant(ctx, grant)))
	})
}
