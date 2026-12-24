package mail

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// KeepMessage saves one of owner's messages with its original, for the open
// and personal modes' shared database. It downloads the message unless its
// original is saved already; ctx sets the size limit
// (message.WithDownloadLimit). A message that isn't theirs, or is gone, is
// sql.ErrNoRows. The files are written apart from any saved before and
// published in one step, so a failure leaves the message as it was.
func (o *SyncOrchestrator) KeepMessage(ctx context.Context, owner string, msgID int64) error {
	stored, err := o.db.GetMessageStorageInfoForUser(ctx, msgID, owner)
	if err != nil {
		return err
	}
	if stored == nil {
		return sql.ErrNoRows
	}
	if stored.RawPath != "" {
		return nil
	}
	accountID := stored.AccountID
	cfg, err := o.accountStore.GetConfig(ctx, accountID)
	if err != nil {
		return err
	}
	scope := &userIMAPScope{owner: owner, id: accountID, config: cfg, tokens: o.tokenProvider}
	if cfg.Provider == providers.ProviderGmail || cfg.Provider == providers.ProviderOutlook {
		if o.tokenProvider == nil {
			return errors.New("mail credentials unavailable")
		}
	} else if scope.password, err = o.resolvePassword(ctx, cfg, accountID); err != nil {
		return err
	}

	// What names the message on the server, checked again when it is saved.
	var providerID string
	var info *storage.MessageFetchInfo
	var validity uint32
	if userIMAPProviderBody(cfg.Provider) {
		identity, err := o.db.GetMessageMutationInfoForUser(ctx, msgID, owner)
		if err != nil {
			return err
		}
		if identity == nil {
			return sql.ErrNoRows
		}
		if providerID = identity.RemoteMessageID; providerID == "" {
			return errors.New("provider message identity is unavailable")
		}
	} else {
		if info, err = o.db.GetMessageFetchInfoForUser(ctx, msgID, owner); err != nil {
			return err
		}
		if info == nil {
			return sql.ErrNoRows
		}
		if err := o.db.Read().QueryRowContext(ctx, `SELECT COALESCE(uid_validity,0) FROM folders WHERE account_id=? AND remote_id=?`, accountID, info.FolderRemoteID).Scan(&validity); err != nil {
			return err
		}
	}
	raw, err := fetchOriginal(ctx, scope, providerID, info, validity)
	if err != nil {
		return err
	}

	candidate, err := o.blobStore.NewMessageVersion()
	if err != nil {
		return err
	}
	published := false
	defer func() {
		if !published {
			if err := candidate.DeleteMessage(accountID, msgID); err != nil {
				log.Printf("discard downloaded message: %v", err)
			}
		}
	}()
	parsed, err := message.ParseMessage(ctx, bytes.NewReader(raw), candidate, accountID, msgID)
	if err != nil {
		return err
	}
	cache, err := prepareUserIMAPBody(ctx, candidate, accountID, msgID, parsed)
	if err != nil {
		return err
	}
	cache.FetchInfo, cache.UIDValidity = info, validity
	if providerID != "" {
		cache.ProviderMessageID, cache.ProviderAccountID, cache.ProviderType = providerID, cfg.ProviderAccountID, cfg.Provider
		cache.ProviderAccountUnknown = cfg.ProviderAccountID == ""
	}
	if err := o.db.SaveMessageBodyCache(ctx, msgID, accountID, cache); err != nil {
		return err
	}
	published = true
	return nil
}
