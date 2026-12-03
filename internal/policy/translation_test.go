package policy

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/translation"
)

func TestTranslationProvidersFollowEachPersonsPolicies(t *testing.T) {
	db := newStore(t)
	ctx := t.Context()
	if _, err := db.Write().Exec(`INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-field', 'u-ines', CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	every := []string{translation.ProviderGoogleWebBasic}
	if got, err := TranslationProvidersForUser(ctx, db, "u-ines"); err != nil || !slices.Equal(got, every) {
		t.Fatalf("with nothing set = %v, %v", got, err)
	}
	// The Default policy allows no service: nobody may translate.
	if _, err := inTx(t, db, func(ctx context.Context, tx *sql.Tx) (Policy, error) {
		return SetValues(ctx, tx, DefaultID, 0, []ValueChange{{Key: TranslationProviders.Key, JSON: json.RawMessage(`[]`)}}, "u-admin", monday)
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := TranslationProvidersForUser(ctx, db, "u-ines"); err != nil || len(got) != 0 {
		t.Fatalf("Ines from the Default policy = %v, %v", got, err)
	}
	// The field team's policy allows Google's again.
	field := create(t, db, "p-field", "Field")
	if _, err := inTx(t, db, func(ctx context.Context, tx *sql.Tx) (Policy, error) {
		if _, err := SetValues(ctx, tx, field.ID, field.Version, []ValueChange{{Key: TranslationProviders.Key, JSON: json.RawMessage(`["google_web_basic"]`)}}, "u-admin", monday); err != nil {
			return Policy{}, err
		}
		_, err := Assign(ctx, tx, field.ID, []Target{{Kind: TargetGroup, ID: "g-field"}}, "u-admin", monday)
		return Policy{}, err
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := TranslationProvidersForUser(ctx, db, "u-ines"); err != nil || !slices.Equal(got, every) {
		t.Fatalf("Ines through the field team = %v, %v", got, err)
	}
	if got, err := TranslationProvidersForUser(ctx, db, ""); err != nil || len(got) != 0 {
		t.Fatalf("nobody in particular = %v, %v", got, err)
	}
}
