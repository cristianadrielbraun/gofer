package policy

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
)

// AI access is off until a policy turns it on, and then only for the
// people that policy applies to.
func TestAIAccessIsOffUntilAPolicyAllowsIt(t *testing.T) {
	db := newStore(t)
	ctx := t.Context()
	if _, err := db.Write().Exec(`INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-field', 'u-ines', CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	if allowed, err := AIAccessForUser(ctx, db, "u-ines"); err != nil || allowed {
		t.Fatalf("with nothing set = %v, %v", allowed, err)
	}
	field := create(t, db, "p-field", "Field")
	if _, err := inTx(t, db, func(ctx context.Context, tx *sql.Tx) (Policy, error) {
		if _, err := SetValues(ctx, tx, field.ID, field.Version, []ValueChange{{Key: AIAccess.Key, JSON: json.RawMessage(`true`)}}, "u-admin", monday); err != nil {
			return Policy{}, err
		}
		_, err := Assign(ctx, tx, field.ID, []Target{{Kind: TargetGroup, ID: "g-field"}}, "u-admin", monday)
		return Policy{}, err
	}); err != nil {
		t.Fatal(err)
	}
	if allowed, err := AIAccessForUser(ctx, db, "u-ines"); err != nil || !allowed {
		t.Fatalf("Ines through the field team = %v, %v", allowed, err)
	}
	if allowed, err := AIAccessForUser(ctx, db, "u-omar"); err != nil || allowed {
		t.Fatalf("someone outside the field team = %v, %v", allowed, err)
	}
}
