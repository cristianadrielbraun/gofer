package policy

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
)

func TestDataTransfersFollowEachPersonsPolicies(t *testing.T) {
	db := newStore(t)
	ctx := t.Context()
	if _, err := db.Write().Exec(`INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-field', 'u-ines', CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	all := DataTransfers{MailExport: true, MailImport: true, ProfileTransfer: true}
	if got, err := DataTransfersForUser(ctx, db, "u-ines"); err != nil || got != all {
		t.Fatalf("with nothing set = %+v, %v", got, err)
	}
	// The Default policy turns off importing mail for everyone.
	if _, err := inTx(t, db, func(ctx context.Context, tx *sql.Tx) (Policy, error) {
		return SetValues(ctx, tx, DefaultID, 0, []ValueChange{{Key: MailImport.Key, JSON: json.RawMessage(`false`)}}, "u-admin", monday)
	}); err != nil {
		t.Fatal(err)
	}
	want := DataTransfers{MailExport: true, ProfileTransfer: true}
	if got, err := DataTransfersForUser(ctx, db, "u-ines"); err != nil || got != want {
		t.Fatalf("Ines from the Default policy = %+v, %v", got, err)
	}
	// The field team's policy turns off exporting mail and profiles, and
	// allows importing mail again.
	field := create(t, db, "p-field", "Field")
	if _, err := inTx(t, db, func(ctx context.Context, tx *sql.Tx) (Policy, error) {
		if _, err := SetValues(ctx, tx, field.ID, field.Version, []ValueChange{
			{Key: MailExport.Key, JSON: json.RawMessage(`false`)},
			{Key: MailImport.Key, JSON: json.RawMessage(`true`)},
			{Key: ProfileTransfer.Key, JSON: json.RawMessage(`false`)},
		}, "u-admin", monday); err != nil {
			return Policy{}, err
		}
		_, err := Assign(ctx, tx, field.ID, []Target{{Kind: TargetGroup, ID: "g-field"}}, "u-admin", monday)
		return Policy{}, err
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := DataTransfersForUser(ctx, db, "u-ines"); err != nil || got != (DataTransfers{MailImport: true}) {
		t.Fatalf("Ines through the field team = %+v, %v", got, err)
	}
	if got, err := DataTransfersForUser(ctx, db, ""); err != nil || got != want {
		t.Fatalf("nobody in particular = %+v, %v", got, err)
	}
}
