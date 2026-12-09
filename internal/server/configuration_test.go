package server

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/httpguard"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

// TestConfigurationListsEveryVariableGoferReads keeps System →
// Configuration complete: a variable Gofer's code reads that is neither on
// the page nor on the "not shown" list fails here.
func TestConfigurationListsEveryVariableGoferReads(t *testing.T) {
	shown := map[string]bool{}
	for _, setting := range configurationSettings(configurationInputs{http: &httpguard.Config{}}) {
		if shown[setting.Name] {
			t.Errorf("%s is listed twice", setting.Name)
		}
		shown[setting.Name] = true
		if !slices.Contains(models.ConfigGroups, setting.Group) {
			t.Errorf("%s is in unknown group %q", setting.Name, setting.Group)
		}
	}
	for _, name := range configurationNotShown {
		if shown[name] {
			t.Errorf("%s is both shown and on the not-shown list", name)
		}
		shown[name] = true
	}

	pattern := regexp.MustCompile(`"((?:GOFER|GOOGLE_OAUTH|MICROSOFT_OAUTH)_[A-Z0-9_]+|GO_ENV)"`)
	root := filepath.Join("..", "..")
	read := map[string]string{}
	scan := func(path string) {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range pattern.FindAllStringSubmatch(string(body), -1) {
			if _, seen := read[match[1]]; !seen {
				read[match[1]] = path
			}
		}
	}
	scan(filepath.Join(root, "main.go"))
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		scan(path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(read) < 40 {
		t.Fatalf("found only %d variables; the scan is looking in the wrong place", len(read))
	}
	for name, path := range read {
		if !shown[name] {
			t.Errorf("%s is read in %s but System → Configuration doesn't list it; add it to configurationSettings, or to configurationNotShown if only Gofer's own tests use it", name, path)
		}
	}
}

// TestConfigurationShowsValuesInEffectAndHidesSecrets checks values,
// defaults and sources, and that no secret's value reaches the page.
func TestConfigurationShowsValuesInEffectAndHidesSecrets(t *testing.T) {
	secrets := map[string]string{
		"GOFER_SECRET_KEY":                    strings.Repeat("ab", 32),
		"GOFER_SETUP_TOKEN":                   "setup-token-lunch-friday",
		"GOFER_GOOGLE_LOGIN_CLIENT_SECRET":    "google-login-secret-value",
		"GOFER_MICROSOFT_LOGIN_CLIENT_SECRET": "microsoft-login-secret-value",
		"GOFER_OIDC_LOGIN_CLIENT_SECRET":      "oidc-login-secret-value",
		"GOOGLE_OAUTH_CLIENT_SECRET":          "google-mailbox-secret-value",
		"MICROSOFT_OAUTH_CLIENT_SECRET":       "microsoft-mailbox-secret-value",
		"GOFER_VAPID_PRIVATE_KEY":             "vapid-private-key-value",
	}
	for name, value := range secrets {
		t.Setenv(name, value)
	}
	t.Setenv("GOFER_VAPID_PUBLIC_KEY", "vapid-public-key-value")
	t.Setenv("GOFER_ADDR", "127.0.0.1:9191")
	t.Setenv("GOFER_BASE_URL", "https://mail.example.com")
	t.Setenv("GOFER_AUTH_MODE", "managed")
	t.Setenv("GOFER_TRUSTED_PROXY_CIDRS", "10.0.0.0/8")
	t.Setenv("GOFER_GOOGLE_LOGIN_CLIENT_ID", "google-login-id")
	t.Setenv("GOFER_MICROSOFT_LOGIN_CLIENT_ID", "microsoft-login-id")
	t.Setenv("GOOGLE_OAUTH_CLIENT_ID", "google-mailbox-id")
	for _, name := range []string{"GOFER_ALLOWED_CIDRS", "GOFER_MICROSOFT_LOGIN_TENANT", "GOFER_OIDC_LOGIN_CLIENT_ID", "GOFER_OIDC_LOGIN_ISSUER", "GOFER_OIDC_LOGIN_NAME", "MICROSOFT_OAUTH_CLIENT_ID", "MICROSOFT_OAUTH_TENANT", "GOFER_OUTLOOK_WEBHOOKS", "GOFER_AUTH_ENABLED", "GOFER_GMAIL_ACTIVE_POLL_INTERVAL_SECONDS"} {
		t.Setenv(name, "")
	}

	httpConfig, err := httpguard.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	authConfig := auth.LoadConfig(httpConfig.BaseURL)
	list := configurationSettings(configurationInputs{
		managed: true, databasePath: "/srv/gofer/gofer.db", shutdown: 20 * time.Second,
		http: httpConfig, auth: authConfig, mailbox: mailauth.LoadConfig(httpConfig.BaseURL, true),
		capacity:      mail.UserIMAPCapacity{Workers: 16, PerServerLimit: 8, IdleLimit: 1024, IdlePerServerLimit: 256},
		maxOpenStores: 16, vapidPublicKey: "vapid-public-key-value", vapidSubject: "mailto:admin@example.com",
		avatarProviders: map[string]bool{"gravatar": true, "bimi": false, "libravatar": true},
		diagnostics:     diagnosticsConfig{slowQuery: 250 * time.Millisecond},
	})

	byName := map[string]models.ConfigSetting{}
	for _, setting := range list {
		byName[setting.Name] = setting
		for name, secret := range secrets {
			if strings.Contains(setting.Value, secret) {
				t.Errorf("%s shows the value of %s", setting.Name, name)
			}
		}
	}
	for name := range secrets {
		if got := byName[name]; got.Word != models.ConfigValueSet || got.Value != "" || !got.FromEnvironment {
			t.Errorf("%s = %+v, want only the word set, from the environment", name, got)
		}
	}

	for _, want := range []models.ConfigSetting{
		{Name: "GOFER_ADDR", Value: "127.0.0.1:9191", FromEnvironment: true},
		{Name: "GOFER_BASE_URL", Value: "https://mail.example.com", FromEnvironment: true},
		{Name: "GOFER_DB_PATH", Value: "/srv/gofer/gofer.db"},
		{Name: "GOFER_AUTH_MODE", Value: "managed", FromEnvironment: true},
		{Name: "GOFER_AUTH_ENABLED", Word: models.ConfigValueUnused},
		{Name: "GOFER_SHUTDOWN_TIMEOUT", Value: "20s"},
		{Name: "GOFER_ALLOWED_CIDRS", Word: models.ConfigValueAnyNetwork},
		{Name: "GOFER_TRUSTED_PROXY_CIDRS", Value: "10.0.0.0/8", FromEnvironment: true},
		{Name: "GOFER_SYNC_MAX_CONCURRENT", Value: "16"},
		{Name: "GOFER_USER_DB_MAX_OPEN", Value: "16"},
		{Name: "GOFER_GMAIL_ACTIVE_POLL_INTERVAL_SECONDS", Value: "30"},
		{Name: "GOFER_AVATAR_PROVIDERS", Value: "gravatar, libravatar"},
		{Name: "GOFER_OUTLOOK_WEBHOOKS", Word: models.ConfigValueOff},
		{Name: "GOFER_OUTLOOK_WEBHOOK_URL", Word: models.ConfigValueUnused},
		{Name: "GOFER_VAPID_PUBLIC_KEY", Value: "vapid-public-key-value", FromEnvironment: true},
		{Name: "GOFER_VAPID_SUBJECT", Value: "mailto:admin@example.com"},
		{Name: "GOFER_GOOGLE_LOGIN_CLIENT_ID", Value: "google-login-id", FromEnvironment: true},
		{Name: "GOFER_MICROSOFT_LOGIN_TENANT", Value: "common"},
		{Name: "GOFER_OIDC_LOGIN_CLIENT_ID", Word: models.ConfigValueNotSet},
		{Name: "GOOGLE_OAUTH_CLIENT_ID", Value: "google-mailbox-id", FromEnvironment: true},
		{Name: "MICROSOFT_OAUTH_CLIENT_ID", Word: models.ConfigValueBuiltIn},
		{Name: "MICROSOFT_OAUTH_TENANT", Value: "common"},
		{Name: "GOFER_PPROF_ADDR", Word: models.ConfigValueOff},
		{Name: "GOFER_SLOW_QUERY_MS", Value: "250"},
	} {
		got := byName[want.Name]
		want.Group = got.Group
		if got != want {
			t.Errorf("%s = %+v, want %+v", want.Name, got, want)
		}
	}

	// Without the environment, Gofer makes its own keys, and outside
	// managed mode the managed-only limits do nothing.
	for name := range secrets {
		t.Setenv(name, "")
	}
	personal := configurationSettings(configurationInputs{http: httpConfig, auth: authConfig})
	for _, setting := range personal {
		switch setting.Name {
		case "GOFER_SECRET_KEY", "GOFER_VAPID_PRIVATE_KEY":
			if setting.Word != models.ConfigValueGenerated || setting.FromEnvironment {
				t.Errorf("%s = %+v, want generated by Gofer", setting.Name, setting)
			}
		case "GOFER_SETUP_TOKEN":
			if setting.Word != models.ConfigValueNotSet {
				t.Errorf("%s = %+v, want not set", setting.Name, setting)
			}
		case "GOFER_SYNC_MAX_CONCURRENT", "GOFER_IDLE_MAX", "GOFER_USER_DB_MAX_OPEN":
			if setting.Word != models.ConfigValueUnused {
				t.Errorf("%s = %+v, want unused outside managed mode", setting.Name, setting)
			}
		}
	}
}

// TestConfigurationSettingsAreDescribed keeps the page from showing a bare
// key: every setting has a description, and every group and value word a
// name.
func TestConfigurationSettingsAreDescribed(t *testing.T) {
	ctx := context.Background()
	described := func(key string) {
		if got := i18n.T(ctx, key); got == key || got == "" {
			t.Errorf("%s has no English text", key)
		}
	}
	for _, setting := range configurationSettings(configurationInputs{http: &httpguard.Config{}}) {
		described("admin.configuration.setting." + setting.Name)
	}
	for _, group := range models.ConfigGroups {
		described("admin.configuration.group." + group)
	}
	for _, word := range []string{models.ConfigValueSet, models.ConfigValueNotSet, models.ConfigValueOn, models.ConfigValueOff, models.ConfigValueAnyNetwork, models.ConfigValueBuiltIn, models.ConfigValueGenerated, models.ConfigValueNone, models.ConfigValueUnused} {
		described("admin.configuration.value." + word)
	}
}
