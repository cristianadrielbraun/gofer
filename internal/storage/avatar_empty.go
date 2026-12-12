package storage

import "context"

// StoredSenderAvatarPaths returns the files of the avatars that are on file
// only. Senders of one domain may share a file.
func (db *DB) StoredSenderAvatarPaths(ctx context.Context) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT DISTINCT storage_path FROM sender_avatars
		WHERE status = 'found' AND storage_path != '' AND COALESCE(length(image_data), 0) = 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, rows.Err()
}

// ForgetSenderAvatarFile makes the senders whose avatar is this file due for a
// new lookup, and leaves them without one until then.
func (db *DB) ForgetSenderAvatarFile(ctx context.Context, path string) error {
	_, err := db.Write().ExecContext(ctx, `
		UPDATE sender_avatars
		SET status = 'pending', content_type = '', image_data = NULL, storage_path = '', expires_at = NULL, updated_at = CURRENT_TIMESTAMP
		WHERE status = 'found' AND storage_path = ?`, path)
	return err
}
