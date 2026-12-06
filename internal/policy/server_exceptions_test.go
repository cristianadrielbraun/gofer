package policy

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// A group policy's server exceptions replace the Default policy's for the
// people in it; everyone else, and work that belongs to nobody, keeps the
// Default's. Entries match exactly, protocol and port included.
func TestServerExceptionsFollowEachPersonsPolicies(t *testing.T) {
	db := newStore(t)
	ctx := t.Context()
	if _, err := db.Write().Exec(`INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-field', 'u-ines', CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	if allowed, err := PlaintextTransportAllowed(ctx, db, "u-ines", "imap", "mail.example.test", 143); err != nil || allowed {
		t.Fatalf("allowed with nothing set = %v, %v", allowed, err)
	}
	if err := db.AddPlaintextTransportException(ctx, "imap", "mail.example.test", 143, "u-admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddHTTPDiscoveryException(ctx, "example.test", "u-admin"); err != nil {
		t.Fatal(err)
	}
	field := create(t, db, "p-field", "Field")
	if _, err := inTx(t, db, func(ctx context.Context, tx *sql.Tx) (Policy, error) {
		if _, err := SetValues(ctx, tx, field.ID, field.Version, []ValueChange{{Key: MailUnencryptedServers.Key, JSON: json.RawMessage(`["smtp://mail.field.test:25"]`)}}, "u-admin", monday); err != nil {
			return Policy{}, err
		}
		_, err := Assign(ctx, tx, field.ID, []Target{{Kind: TargetGroup, ID: "g-field"}}, "u-admin", monday)
		return Policy{}, err
	}); err != nil {
		t.Fatal(err)
	}

	for _, check := range []struct {
		who, protocol, host string
		port                int
		want                bool
	}{
		{"u-ines", "smtp", "mail.field.test", 25, true},
		{"u-ines", "imap", "mail.example.test", 143, false},
		{"u-ines", "smtp", "mail.field.test", 587, false},
		{"u-otto", "imap", "mail.example.test", 143, true},
		{"u-otto", "imap", "mail.example.test", 993, false},
		{"u-otto", "smtp", "mail.field.test", 25, false},
		{"", "imap", "mail.example.test", 143, true},
		{"", "smtp", "mail.field.test", 25, false},
	} {
		if allowed, err := PlaintextTransportAllowed(ctx, db, check.who, check.protocol, check.host, check.port); err != nil || allowed != check.want {
			t.Errorf("%q unencrypted %s://%s:%d = %v, %v; want %v", check.who, check.protocol, check.host, check.port, allowed, err, check.want)
		}
	}
	// The field policy sets only unencrypted servers, so discovery still
	// comes from the Default policy for Ines.
	if allowed, err := HTTPDiscoveryAllowed(ctx, db, "u-ines", "Example.Test"); err != nil || !allowed {
		t.Fatalf("Ines's discovery over HTTP = %v, %v", allowed, err)
	}

	entries, err := ServerExceptionEntries(ctx, db.Read())
	if err != nil {
		t.Fatal(err)
	}
	if got := entries[models.MailSecurityExceptionPlaintextTransport]; !reflect.DeepEqual(got, []string{"imap://mail.example.test:143", "smtp://mail.field.test:25"}) {
		t.Errorf("unencrypted servers across policies = %v", got)
	}
}
