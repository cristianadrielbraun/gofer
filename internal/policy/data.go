package policy

import (
	"context"
	"fmt"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// DataTransfers are what a person may move in and out of Gofer from
// Settings: their mail and their profile.
type DataTransfers struct {
	MailExport      bool
	MailImport      bool
	ProfileTransfer bool
}

// DataTransfersForUser works out what the person with userID may export
// and import, from the policies in db, the central database. With no
// userID it's the Default policy's.
func DataTransfersForUser(ctx context.Context, db *storage.DB, userID string) (DataTransfers, error) {
	cache := mailCache(db)
	var effective *Effective
	var err error
	if userID = strings.TrimSpace(userID); userID == "" {
		effective, err = cache.ForInstance(ctx)
	} else {
		effective, err = cache.ForUser(ctx, userID)
	}
	if err != nil {
		return DataTransfers{}, fmt.Errorf("work out what someone may export and import: %w", err)
	}
	return DataTransfers{
		MailExport:      effective.Bool(MailExport),
		MailImport:      effective.Bool(MailImport),
		ProfileTransfer: effective.Bool(ProfileTransfer),
	}, nil
}
