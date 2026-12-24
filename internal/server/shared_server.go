package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/handler"
	"github.com/cristianadrielbraun/gofer/internal/httpguard"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/notifications"
	"github.com/cristianadrielbraun/gofer/internal/runtimeguard"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
	"github.com/cristianadrielbraun/gofer/internal/views"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	webpush "github.com/SherClockHolmes/webpush-go"
)

// ConfiguredDatabasePath is GOFER_DB_PATH, or the default data/gofer.db.
func ConfiguredDatabasePath() string {
	if dbPath := os.Getenv("GOFER_DB_PATH"); dbPath != "" {
		return dbPath
	}
	return "data/gofer.db"
}

// RunShared runs the open and personal modes on the single shared database
// until rootCtx is canceled, then drains requests and closes storage.
func RunShared(rootCtx context.Context) error {
	log.Printf("boot: loading configuration")

	shutdownTimeout, err := configuredShutdownTimeout()
	if err != nil {
		log.Fatalf("invalid shutdown configuration: %v", err)
	}
	httpConfig, err := httpguard.LoadConfig()
	if err != nil {
		log.Fatalf("invalid HTTP configuration: %v", err)
	}
	authConfig := auth.LoadConfig(httpConfig.BaseURL)
	if err := authConfig.ValidateMode(); err != nil {
		log.Fatalf("invalid authentication configuration: %v", err)
	}
	authConfig.SecureCookies = httpConfig.SecureCookies()
	mailboxOAuthConfig := mailauth.LoadConfig(httpConfig.BaseURL, authConfig.Enabled)
	if err := httpConfig.ValidateExposure(authConfig.Enabled); err != nil {
		log.Fatalf("unsafe HTTP configuration: %v", err)
	}
	if httpConfig.WarnInsecureLAN(authConfig.Enabled) {
		log.Printf("WARNING: GOFER_ALLOW_INSECURE_LAN is enabled; sign-in cookies for %s travel unencrypted on the local network", httpConfig.BaseURL)
	}
	if httpConfig.WarnUnauthenticatedRemote(authConfig.Enabled) {
		log.Printf("WARNING: unauthenticated remote access is explicitly enabled; anyone who can reach %s can control Gofer", httpConfig.BaseURL)
	}

	if httpConfig.WarnOutlookWebhooksBehindAllowlist() {
		log.Printf("WARNING: GOFER_ALLOWED_CIDRS applies to %s, so Outlook notifications only arrive if it lists Microsoft's servers; set GOFER_OUTLOOK_WEBHOOKS_SKIP_ALLOWED_CIDRS=true to let them through", httpguard.OutlookWebhookPath)
	}

	if _, err := handler.AvatarProvidersFromEnv(); err != nil {
		log.Fatalf("invalid avatar configuration: %v", err)
	}
	diagnostics, err := loadDiagnosticsConfig()
	if err != nil {
		log.Fatalf("invalid diagnostics configuration: %v", err)
	}
	stopDiagnostics, err := startDiagnostics(diagnostics)
	if err != nil {
		log.Fatalf("failed to start diagnostics: %v", err)
	}
	defer stopDiagnostics()

	dbPath := ConfiguredDatabasePath()
	log.Printf("boot: database path resolved to %s", dbPath)

	dataDir := filepath.Dir(dbPath)
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		log.Fatalf("failed to create database directory: %v", err)
	}
	runtimeLock, err := runtimeguard.Acquire(dbPath)
	if err != nil {
		log.Fatalf("failed to acquire exclusive database lock: %v", err)
	}
	defer runtimeLock.Close()
	log.Printf("boot: exclusive database lock acquired")
	if err := storage.VerifySharedStorageRuntime(context.Background(), dbPath); err != nil {
		log.Fatalf("incompatible storage layout: %v", err)
	}
	closeDataToOtherUsers(dbPath, filepath.Join(dataDir, "accounts"))

	db, err := storage.New(dbPath)
	if err != nil {
		log.Fatalf("failed to open database: %v", err)
	}
	defer db.Close()
	log.Printf("boot: database opened")

	secretKey := loadOrGenerateSecretKey(filepath.Join(dataDir, "secret.key"))
	log.Printf("boot: encryption key loaded")

	accountStore, err := config.NewAccountStore(db, secretKey)
	if err != nil {
		log.Fatalf("failed to create account store: %v", err)
	}
	log.Printf("boot: account store initialized")

	blobStore := store.NewBlobStore(filepath.Join(dataDir, "accounts"))
	log.Printf("boot: blob store initialized")

	authManager := auth.NewManager(authConfig, db, auth.Dependencies{BucketHashKey: secretKey})
	if err := authManager.ValidateRuntimeMode(context.Background()); err != nil {
		log.Fatalf("incompatible authentication mode: %v", err)
	}
	log.Printf("boot: authentication mode=%s", authConfig.AuthenticationMode())
	var setupNotice bytes.Buffer
	if err := provisionInitialSetupToken(context.Background(), authManager, authConfig.SetupToken, &setupNotice); err != nil {
		log.Fatalf("failed to provision authentication setup token: %v", err)
	}
	mailCredentials := mailauth.New(mailboxOAuthConfig, db, secretKey)
	mailCredentials.SetAccountProxyResolver(accountStore.AccountProxy)
	if err := mailCredentials.SecureOAuthCredentials(context.Background()); err != nil {
		log.Fatalf("failed to secure mailbox OAuth credentials: %v", err)
	}
	log.Printf("boot: mailbox credential service initialized")

	if err := authManager.EnsureDefaultUser(); err != nil {
		log.Fatalf("failed to ensure default user: %v", err)
	}
	log.Printf("boot: default user ensured")
	if err := accountStore.SecurePasswords(context.Background()); err != nil {
		log.Fatalf("failed to secure stored mailbox passwords: %v", err)
	}

	ctx, cancel := context.WithCancel(rootCtx)
	defer cancel()

	if authManager.IsEnabled() {
		authManager.StartSessionCleanup(ctx)
		mailCredentials.StartCleanup(ctx)
		log.Printf("boot: session cleanup worker started")
	}

	syncer := mail.NewSyncOrchestrator(db, accountStore, blobStore, mailCredentials)
	syncer.EnableOutlookWebhooks(httpConfig.OutlookWebhookURL(), secretKey)
	log.Printf("boot: sync orchestrator initialized")
	vapidPublicKey, vapidPrivateKey := loadOrGenerateVAPIDKeys(filepath.Join(dataDir, "vapid_private.key"), filepath.Join(dataDir, "vapid_public.key"))
	vapidSubject := os.Getenv("GOFER_VAPID_SUBJECT")
	if vapidSubject == "" {
		vapidSubject = "mailto:gofer@gofer.email"
	}
	log.Printf("boot: web push VAPID keys loaded")
	notificationService := notifications.New(db, syncer.Events(), vapidPublicKey, vapidPrivateKey, vapidSubject)
	notificationService.Start(ctx)
	log.Printf("boot: notification worker started")

	mux := http.NewServeMux()
	h := handler.New(db, accountStore, syncer, blobStore, authManager, vapidPublicKey, mailCredentials)
	syncer.OnOutlookServiceChange(h.OutlookServiceChanged)
	syncer.OnJMAPContactsChange(h.JMAPContactsChanged)
	h.StartKeepMail(ctx)
	h.SetTestPushSender(notificationService.SendTestPush)
	h.SetNetworkConfig(httpConfig)
	avatarProviders, _ := handler.AvatarProvidersFromEnv()
	h.SetConfiguration(configurationSettings(configurationInputs{
		databasePath: db.Path(), shutdown: shutdownTimeout, http: httpConfig, auth: authConfig, mailbox: mailboxOAuthConfig,
		vapidPublicKey: vapidPublicKey, vapidSubject: vapidSubject, diagnostics: diagnostics, avatarProviders: avatarProviders,
	}))
	h.SetStorageLocation(handler.StorageLocation{SystemDatabase: db.Path(), MessageFiles: filepath.Join(dataDir, "accounts")})

	go func() {
		log.Printf("boot: background threading worker started")
		db.SetThreadingState(storage.ThreadingState{InProgress: true})
		if err := db.EnsureThreading(ctx); err != nil {
			log.Printf("boot: background threading worker failed: %v", err)
			db.SetThreadingState(storage.ThreadingState{InProgress: false})
		} else {
			log.Printf("boot: background threading worker finished")
		}
		log.Printf("boot: sync orchestrator startup launched")
		syncer.Start(ctx)

		// The search index no longer counts inline images as attachments;
		// older entries are corrected after sync has started, so it doesn't
		// wait for this.
		if err := db.EnsureSearchAttachmentNames(ctx); err != nil && ctx.Err() == nil {
			log.Printf("boot: %v", err)
		}
	}()

	h.StartAvatarBackfill(ctx)
	h.StartContactSync(ctx)
	h.StartCalendarSync(ctx)
	h.StartOutgoingSendWorker(ctx)
	h.StartMessageMutationWorker(ctx)
	h.StartMailRetentionWorker(ctx)
	h.StartAuthenticationEventRetentionWorker(ctx)
	h.StartMailExports(ctx)
	h.StartMailImports(ctx)
	h.StartMailTransfers(ctx)
	h.StartMailRuleAgeChecks(ctx)
	h.StartHealthCollector(ctx)
	var outlookWebhooks http.Handler
	if httpConfig.OutlookWebhooks {
		outlookWebhooks = mail.OutlookWebhookHandler(syncer)
	}
	registerSharedRoutes(mux, h, outlookWebhooks)
	log.Printf("boot: HTTP routes registered")
	h.StartAccountDeletionCleanup(ctx)

	compress := handler.CompressResponses
	var handler http.Handler = h.LocaleMiddleware(views.WithListViewCookie(mux))
	handler = authManager.Middleware(handler)
	handler = compress(handler)
	handler = httpConfig.Middleware(handler)
	handler = httpConfig.ClientNetworkMiddleware(authConfig.Enabled, handler)
	handler = withHealth(handler, func(ctx context.Context) error {
		return db.Read().PingContext(ctx)
	})

	fmt.Printf("Gofer running on %s\n", httpConfig.BaseURL)
	fmt.Printf("listening on %s\n", httpConfig.ListenAddr)
	fmt.Printf("database: %s\n", db.Path())
	if authConfig.Enabled {
		providers := []string{}
		if authManager.HasGoogleLogin() {
			providers = append(providers, "Google")
		}
		if authManager.HasMicrosoftLogin() {
			providers = append(providers, "Microsoft")
		}
		if authManager.HasOIDCLogin() {
			providers = append(providers, authManager.OIDCLoginName())
		}
		appLogin := "none"
		if len(providers) > 0 {
			appLogin = strings.Join(providers, ", ")
		}
		fmt.Printf("auth: %s (application login: %s)\n", authConfig.AuthenticationMode(), appLogin)
	} else {
		fmt.Printf("auth: disabled (local mode)\n")
	}
	// Emit the entire notice together after startup details, rather than burying
	// its one-time secret among initialization messages.
	if _, err := setupNotice.WriteTo(os.Stderr); err != nil {
		log.Fatalf("failed to display setup notice: %v", err)
	}
	defer startControlSocket(dbPath, db)()
	listener, err := net.Listen("tcp", httpConfig.ListenAddr)
	if err != nil {
		return err
	}
	openBrowserIfEnabled(httpConfig.BaseURL)
	server := newHTTPServer(endStreamsOnCancel(ctx, handler))
	finished := make(chan error, 1)
	go func() { finished <- server.Serve(listener) }()
	select {
	case err := <-finished:
		return err
	case <-rootCtx.Done():
	}
	// Stop workers and event streams first, then let in-flight requests finish.
	cancel()
	shutdownCtx, release := context.WithTimeout(context.Background(), shutdownTimeout)
	defer release()
	err = server.Shutdown(shutdownCtx)
	if err != nil {
		err = errors.Join(err, server.Close())
	}
	if serveErr := <-finished; !errors.Is(serveErr, http.ErrServerClosed) {
		err = errors.Join(err, serveErr)
	}
	return err
}

// registerSharedRoutes mounts the open and personal modes' routes, with
// Outlook's notifications when outlookWebhooks is set, and runs MCP tools
// through them.
func registerSharedRoutes(mux *http.ServeMux, h *handler.Handler, outlookWebhooks http.Handler) {
	h.RegisterRoutes(mux)
	if outlookWebhooks != nil {
		mux.Handle("POST "+httpguard.OutlookWebhookPath, outlookWebhooks)
	}
	h.SetMCPDispatch(mux)
}

func loadOrGenerateVAPIDKeys(privatePath, publicPath string) (string, string) {
	public, private, err := loadVAPIDKeys(privatePath, publicPath)
	if err != nil {
		log.Fatalf("web push keys: %v", err)
	}
	return public, private
}

func loadVAPIDKeys(privatePath, publicPath string) (string, string, error) {
	if envPrivate, envPublic := os.Getenv("GOFER_VAPID_PRIVATE_KEY"), os.Getenv("GOFER_VAPID_PUBLIC_KEY"); envPrivate != "" && envPublic != "" {
		return envPublic, envPrivate, nil
	}

	privateBytes, privateErr := os.ReadFile(privatePath)
	publicBytes, publicErr := os.ReadFile(publicPath)
	if privateErr == nil && publicErr == nil && len(privateBytes) > 0 && len(publicBytes) > 0 {
		return string(publicBytes), string(privateBytes), nil
	}

	privateKey, publicKey, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		return "", "", fmt.Errorf("generate VAPID keys: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(privatePath), 0700); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(privatePath, []byte(privateKey), 0600); err != nil {
		return "", "", fmt.Errorf("write VAPID private key: %w", err)
	}
	if err := os.WriteFile(publicPath, []byte(publicKey), 0644); err != nil {
		return "", "", fmt.Errorf("write VAPID public key: %w", err)
	}
	log.Printf("generated new VAPID key pair in %s", filepath.Dir(privatePath))
	return publicKey, privateKey, nil
}

func loadOrGenerateSecretKey(path string) []byte {
	if envKey := os.Getenv("GOFER_SECRET_KEY"); envKey != "" {
		key, err := hex.DecodeString(envKey)
		if err != nil || len(key) != 32 {
			log.Fatalf("invalid GOFER_SECRET_KEY: must be 64 hex characters (32 bytes)")
		}
		return key
	}

	key, err := secretKeyAt(path)
	if err != nil {
		log.Fatalf("%v", err)
	}
	return key
}

// secretKeyAt reads the 32-byte key at path, or makes one when there is no
// file there yet. Saved mailbox passwords can be read only with the key they
// were saved with, so a file that is there but can't be read, or isn't 32
// bytes, is an error: replacing it would lose them all.
func secretKeyAt(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		if len(data) != 32 {
			return nil, fmt.Errorf("secret key %s is %d bytes, not 32. Gofer needs the original file to read saved passwords: restore it from a backup, or set GOFER_SECRET_KEY to the key in hex", path, len(data))
		}
		return data, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read secret key: %w", err)
	}

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate secret key: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("create the folder for the secret key: %w", err)
	}
	// O_EXCL: a key that appeared meanwhile is kept, never overwritten.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, fmt.Errorf("write secret key: %w", err)
	}
	if _, err := file.Write(key); err != nil {
		file.Close()
		return nil, fmt.Errorf("write secret key: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("write secret key: %w", err)
	}
	log.Printf("generated new secret key at %s", path)
	return key, nil
}
