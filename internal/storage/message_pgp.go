package storage

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/cristianadrielbraun/gofer/internal/store"
)

// MayCarryPGPMessage reports whether a message may carry an encrypted
// OpenPGP message, from what Gofer already keeps of it: the version part of
// a PGP/MIME message among its attachments, or an armored block in its text
// body. Only such a message is worth fetching whole to find the encrypted
// message in it; the rest, nearly all mail, are not downloaded again for
// nothing. An unknown message is false. A text body that can't be read is
// true, so the message is still looked at.
func (db *DB) MayCarryPGPMessage(ctx context.Context, messageID int64) (bool, error) {
	var textPath string
	var pgpMIME bool
	err := db.Read().QueryRowContext(ctx, `SELECT COALESCE(m.body_text_path, ''),
		EXISTS(SELECT 1 FROM attachments x WHERE x.message_id = m.id
			AND (LOWER(x.content_type) = 'application/pgp-encrypted' OR LOWER(x.filename) = 'encrypted.asc'))
		FROM messages m WHERE m.id = ?`, messageID).Scan(&textPath, &pgpMIME)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look for an encrypted message: %w", err)
	}
	if pgpMIME {
		return true, nil
	}
	if textPath == "" {
		return false, nil
	}
	text, err := store.ReadMessageFile(textPath)
	if err != nil {
		return true, nil
	}
	return bytes.Contains(text, []byte("-----BEGIN PGP MESSAGE-----")), nil
}
