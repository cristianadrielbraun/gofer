package imap

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/emersion/go-imap/v2/imapclient"
)

// A watch with a password source connects with the password the source gives
// at that moment, so an OAuth token replaced since the watch started is used.
func TestIdleWatcherConnectsWithAFreshPassword(t *testing.T) {
	var used []string
	watcher := NewIdleWatcher(&models.AccountConfig{}, "expired-token", "INBOX", nil, nil)
	watcher.WithPasswordSource(func(context.Context) (string, error) { return "fresh-token", nil })
	watcher.connect = func(_ *models.AccountConfig, password string, _ *imapclient.Options) (*imapclient.Client, error) {
		used = append(used, password)
		return nil, errors.New("refused")
	}

	err := watcher.run(context.Background(), nil, nil, func() {})
	if runErr, ok := err.(*idleRunError); !ok || runErr.code != "connection_error" {
		t.Fatalf("run() error = %#v, want a connection error", err)
	}
	if len(used) != 1 || used[0] != "fresh-token" {
		t.Fatalf("connected with %q, want the fresh token", used)
	}
}

// An account that has to sign in again is reported as such, and the watch
// waits long before trying again, since only the person can fix it.
func TestIdleWatcherAsksToSignInAgain(t *testing.T) {
	watcher := NewIdleWatcher(&models.AccountConfig{}, "", "INBOX", nil, nil)
	watcher.WithPasswordSource(func(context.Context) (string, error) {
		return "", fmt.Errorf("%w: consent missing", ErrSignInRequired)
	})
	watcher.connect = func(*models.AccountConfig, string, *imapclient.Options) (*imapclient.Client, error) {
		t.Fatal("connected without a credential")
		return nil, nil
	}

	err := watcher.run(context.Background(), nil, nil, func() {})
	runErr, ok := err.(*idleRunError)
	if !ok || runErr.code != "sign_in_required" || !runErr.permanent || runErr.reason != IdleSignInRequiredReason {
		t.Fatalf("run() error = %#v, want a permanent sign-in error", err)
	}
}

// When the source can't give a credential, the watch reports a connection error
// without trying the server.
func TestIdleWatcherSkipsConnectWhenNoPasswordIsAvailable(t *testing.T) {
	watcher := NewIdleWatcher(&models.AccountConfig{}, "old", "INBOX", nil, nil)
	watcher.WithPasswordSource(func(context.Context) (string, error) { return "", errors.New("no token") })
	watcher.connect = func(*models.AccountConfig, string, *imapclient.Options) (*imapclient.Client, error) {
		t.Fatal("connected without a credential")
		return nil, nil
	}

	err := watcher.run(context.Background(), nil, nil, func() {})
	if runErr, ok := err.(*idleRunError); !ok || runErr.code != "connection_error" {
		t.Fatalf("run() error = %#v, want a connection error", err)
	}
}
