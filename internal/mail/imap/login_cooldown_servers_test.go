package imap

import (
	"reflect"
	"strings"
	"testing"
	"time"

	goimap "github.com/emersion/go-imap/v2"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// The System health page sees each server holding off logins, how many
// mailboxes wait and until when, but never which mailboxes; a cooldown
// that ended, or a login that worked, drops out.
func TestLoginCooldownServers(t *testing.T) {
	now := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	cooldowns := &loginCooldowns{now: func() time.Time { return now }, entries: make(map[string]loginCooldown)}
	limit := &goimap.Error{Type: goimap.StatusResponseTypeNo, Code: goimap.ResponseCodeUnavailable, Text: "Server busy."}
	mailbox := func(host, user string) *models.AccountConfig {
		return &models.AccountConfig{IMAPHost: host, IMAPPort: 993, Username: user}
	}
	_ = cooldowns.record(mailbox("imap.example.net", "alex@example.net"), limit)
	_ = cooldowns.record(mailbox("imap.example.net", "sam@example.net"), limit)
	_ = cooldowns.record(mailbox("imap.example.net", "sam@example.net"), limit) // 10 minutes now
	_ = cooldowns.record(mailbox("imap.example.org", "kim@example.org"), limit)
	_ = cooldowns.record(mailbox("imap.example.com", "lee@example.com"), limit)
	_ = cooldowns.record(mailbox("imap.example.com", "lee@example.com"), nil)

	want := []LoginCooldownServer{
		{Host: "imap.example.net", Mailboxes: 2, Until: now.Add(10 * time.Minute)},
		{Host: "imap.example.org", Mailboxes: 1, Until: now.Add(5 * time.Minute)},
	}
	got := cooldowns.servers()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("servers = %+v, want %+v", got, want)
	}
	for _, server := range got {
		if strings.Contains(server.Host, "@") {
			t.Fatalf("a server names a mailbox: %+v", server)
		}
	}
	now = now.Add(6 * time.Minute)
	if got := cooldowns.servers(); len(got) != 1 || got[0].Host != "imap.example.net" || got[0].Mailboxes != 1 {
		t.Fatalf("after the first cooldowns end = %+v", got)
	}
}
