package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type BlobStore struct {
	basePath       string
	messageVersion string
	activity       *userFileActivities
}

func NewBlobStore(basePath string) *BlobStore {
	return &BlobStore{basePath: basePath, activity: &userFileActivities{owners: make(map[string]*userFileActivity)}}
}

// AccountDir is the folder that holds the files of the account with
// accountID, or "" for an ID that can't name one.
func (s *BlobStore) AccountDir(accountID string) string {
	if accountID == "" || accountID == "." || accountID == ".." || strings.ContainsAny(accountID, `/\`) {
		return ""
	}
	return filepath.Join(s.basePath, accountID)
}

func (s *BlobStore) msgDir(accountID string, localID int64) string {
	return filepath.Join(s.basePath, accountID, "messages", fmt.Sprintf("%d", localID), s.messageVersion)
}

// NewMessageVersion keeps candidate body files separate from published paths.
// Discard the version with DeleteMessage if database publication fails.
func (s *BlobStore) NewMessageVersion() (*BlobStore, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	return &BlobStore{basePath: s.basePath, messageVersion: hex.EncodeToString(nonce[:]), activity: s.activity}, nil
}

func (s *BlobStore) ensureDir(dir string) error {
	return os.MkdirAll(dir, 0700)
}

func (s *BlobStore) StoreRaw(ctx context.Context, accountID string, localID int64, data []byte) (string, error) {
	dir := s.msgDir(accountID, localID)
	if err := s.ensureDir(dir); err != nil {
		return "", fmt.Errorf("create message dir: %w", err)
	}
	p := filepath.Join(dir, "raw.eml")
	return p, writeMessageFile(p, data)
}

func (s *BlobStore) StoreBodyText(ctx context.Context, accountID string, localID int64, data []byte) (string, error) {
	dir := s.msgDir(accountID, localID)
	if err := s.ensureDir(dir); err != nil {
		return "", fmt.Errorf("create message dir: %w", err)
	}
	p := filepath.Join(dir, "body.txt")
	return p, writeMessageFile(p, data)
}

func (s *BlobStore) StoreBodyHTML(ctx context.Context, accountID string, localID int64, data []byte) (string, error) {
	dir := s.msgDir(accountID, localID)
	if err := s.ensureDir(dir); err != nil {
		return "", fmt.Errorf("create message dir: %w", err)
	}
	p := filepath.Join(dir, "body.html")
	return p, writeMessageFile(p, data)
}

// composeMacrosFile holds which pieces of a draft's text are macros, beside
// the body files they are about.
const composeMacrosFile = "compose_macros.json"

// StoreComposeMacros saves what a draft keeps about its macros beside its
// body files. Without data it removes what an earlier save left there.
func (s *BlobStore) StoreComposeMacros(ctx context.Context, accountID string, localID int64, data []byte) error {
	dir := s.msgDir(accountID, localID)
	p := filepath.Join(dir, composeMacrosFile)
	if len(data) == 0 {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove draft macros: %w", err)
		}
		return nil
	}
	if err := s.ensureDir(dir); err != nil {
		return fmt.Errorf("create message dir: %w", err)
	}
	return os.WriteFile(p, data, 0600)
}

// ReadComposeMacros returns what StoreComposeMacros saved beside the body
// file at bodyPath, or nil when it saved nothing.
func ReadComposeMacros(bodyPath string) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(filepath.Dir(bodyPath), composeMacrosFile))
	if os.IsNotExist(err) {
		return nil, nil
	}
	return data, err
}

func (s *BlobStore) StoreBodyOriginalHTML(ctx context.Context, accountID string, localID int64, data []byte) (string, error) {
	dir := s.msgDir(accountID, localID)
	if err := s.ensureDir(dir); err != nil {
		return "", fmt.Errorf("create message dir: %w", err)
	}
	p := filepath.Join(dir, "body_original.html")
	return p, writeMessageFile(p, data)
}

func (s *BlobStore) StoreAttachment(ctx context.Context, accountID string, localID int64, attID int64, filename string, r io.Reader) (string, error) {
	dir := filepath.Join(s.msgDir(accountID, localID), "attachments")
	if err := s.ensureDir(dir); err != nil {
		return "", fmt.Errorf("create attachments dir: %w", err)
	}
	sanitized := sanitizeFilename(filename)
	if sanitized == "" {
		sanitized = fmt.Sprintf("attachment-%d", attID)
	}
	p := filepath.Join(dir, fmt.Sprintf("%d-%s", attID, sanitized))

	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return "", fmt.Errorf("create attachment file: %w", err)
	}
	defer f.Close()

	if _, err := io.Copy(f, r); err != nil {
		os.Remove(p)
		return "", fmt.Errorf("write attachment: %w", err)
	}
	return p, nil
}

func composeOwnerKey(userID string) (string, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return "", fmt.Errorf("missing compose attachment owner")
	}
	hash := sha256.Sum256([]byte(userID))
	return hex.EncodeToString(hash[:16]), nil
}

func (s *BlobStore) StoreComposeAttachment(ctx context.Context, userID, filename string, r io.Reader) (id, path string, err error) {
	ownerKey, err := composeOwnerKey(userID)
	if err != nil {
		return "", "", err
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", err
	}
	id = hex.EncodeToString(b[:])
	dir := filepath.Join(s.basePath, "_compose", ownerKey)
	if err := s.ensureDir(dir); err != nil {
		return "", "", fmt.Errorf("create compose attachments dir: %w", err)
	}
	sanitized := sanitizeFilename(filename)
	if sanitized == "" {
		sanitized = "attachment"
	}
	path = filepath.Join(dir, id+"-"+sanitized)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	if _, err := io.Copy(f, r); err != nil {
		os.Remove(path)
		return "", "", err
	}
	return id, path, nil
}

func (s *BlobStore) ComposeAttachmentPath(userID, id string) (string, error) {
	if id == "" || strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") {
		return "", fmt.Errorf("invalid compose attachment id")
	}
	ownerKey, err := composeOwnerKey(userID)
	if err != nil {
		return "", err
	}
	matches, err := filepath.Glob(filepath.Join(s.basePath, "_compose", ownerKey, id+"-*"))
	if err != nil || len(matches) == 0 {
		return "", os.ErrNotExist
	}
	return matches[0], nil
}

func (s *BlobStore) DeleteComposeAttachment(userID, id string) error {
	path, err := s.ComposeAttachmentPath(userID, id)
	if err != nil {
		return nil
	}
	return os.Remove(path)
}

func (s *BlobStore) DeleteComposeAttachments(userID string) error {
	ownerKey, err := composeOwnerKey(userID)
	if err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(s.basePath, "_compose", ownerKey))
}

func (s *BlobStore) CleanupComposeAttachments(olderThan time.Duration, keep map[string]bool) (int, error) {
	if olderThan <= 0 {
		return 0, nil
	}
	dir := filepath.Join(s.basePath, "_compose")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	cutoff := time.Now().Add(-olderThan)
	removed := 0
	for _, entry := range entries {
		paths := []string{filepath.Join(dir, entry.Name())}
		if entry.IsDir() {
			ownerEntries, readErr := os.ReadDir(paths[0])
			if readErr != nil {
				continue
			}
			paths = paths[:0]
			for _, ownerEntry := range ownerEntries {
				if !ownerEntry.IsDir() {
					paths = append(paths, filepath.Join(dir, entry.Name(), ownerEntry.Name()))
				}
			}
		}
		for _, path := range paths {
			if keep != nil && keep[filepath.Clean(path)] {
				continue
			}
			info, statErr := os.Stat(path)
			if statErr != nil || info.ModTime().After(cutoff) {
				continue
			}
			if err := os.Remove(path); err == nil {
				removed++
			}
		}
	}
	return removed, nil
}

func (s *BlobStore) Open(path string) (io.ReadCloser, error) {
	absPath := filepath.Join(s.basePath, path)
	return os.Open(absPath)
}

func (s *BlobStore) ReadFile(path string) ([]byte, error) {
	absPath := filepath.Join(s.basePath, path)
	return os.ReadFile(absPath)
}

func (s *BlobStore) ReadBodyText(path string) (io.ReadCloser, error) {
	return OpenMessageFile(path)
}

func (s *BlobStore) ReadBodyHTML(path string) (io.ReadCloser, error) {
	return OpenMessageFile(path)
}

func (s *BlobStore) ReadAttachment(path string) (io.ReadCloser, error) {
	return os.Open(path)
}

func (s *BlobStore) DeleteMessage(accountID string, localID int64) error {
	return os.RemoveAll(s.msgDir(accountID, localID))
}

func (s *BlobStore) RemoteAssetsDir(accountID string, localID int64) string {
	return filepath.Join(s.msgDir(accountID, localID), "remote_assets")
}

func (s *BlobStore) StoreRemoteAsset(accountID string, localID int64, url string, data []byte) (string, error) {
	dir := s.RemoteAssetsDir(accountID, localID)
	if err := s.ensureDir(dir); err != nil {
		return "", fmt.Errorf("create remote assets dir: %w", err)
	}
	h := sha256.Sum256([]byte(url))
	filename := fmt.Sprintf("%x", h[:8])
	ext := assetExtension(url, data)
	if ext != "" {
		filename += ext
	}
	p := filepath.Join(dir, filename)
	return p, os.WriteFile(p, data, 0600)
}

func (s *BlobStore) StoreRemoteBodyHTML(accountID string, localID int64, data []byte) (string, error) {
	dir := s.msgDir(accountID, localID)
	if err := s.ensureDir(dir); err != nil {
		return "", fmt.Errorf("create message dir: %w", err)
	}
	p := filepath.Join(dir, "body_remote.html")
	return p, writeMessageFile(p, data)
}

func (s *BlobStore) ReadRemoteBodyHTML(path string) (io.ReadCloser, error) {
	return OpenMessageFile(path)
}

func (s *BlobStore) StoreAvatar(hash, contentType string, data []byte) (string, error) {
	hash = strings.ToLower(strings.TrimSpace(hash))
	if len(hash) < 4 || strings.ContainsAny(hash, `/\`) || strings.Contains(hash, "..") {
		return "", fmt.Errorf("invalid avatar hash")
	}
	dir := filepath.Join(s.basePath, "avatars", hash[:2], hash[2:4])
	if err := s.ensureDir(dir); err != nil {
		return "", fmt.Errorf("create avatar dir: %w", err)
	}
	relPath := filepath.Join("avatars", hash[:2], hash[2:4], hash+avatarExtension(contentType, data))
	absPath := filepath.Join(s.basePath, relPath)
	tmp, err := os.CreateTemp(dir, hash+"-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, absPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return relPath, nil
}

func (s *BlobStore) ReadAvatar(relPath string) ([]byte, error) {
	if relPath == "" || filepath.IsAbs(relPath) || strings.Contains(relPath, "..") {
		return nil, fmt.Errorf("invalid avatar path")
	}
	clean := filepath.Clean(relPath)
	if !strings.HasPrefix(clean, "avatars"+string(os.PathSeparator)) {
		return nil, fmt.Errorf("invalid avatar path")
	}
	return os.ReadFile(filepath.Join(s.basePath, clean))
}

func assetExtension(url string, data []byte) string {
	lower := strings.ToLower(url)
	for _, ext := range []string{".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".ico", ".bmp"} {
		if strings.Contains(lower, ext) {
			return ext
		}
	}
	if len(data) > 4 {
		switch {
		case data[0] == 0x89 && data[1] == 0x50:
			return ".png"
		case data[0] == 0xFF && data[1] == 0xD8:
			return ".jpg"
		case data[0] == 0x47 && data[1] == 0x49:
			return ".gif"
		case data[0] == 0x52 && data[1] == 0x49 && data[2] == 0x46 && data[3] == 0x46:
			return ".webp"
		}
	}
	return ""
}

func avatarExtension(contentType string, data []byte) string {
	contentType = strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	switch contentType {
	case "image/png":
		return ".png"
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/svg+xml", "application/svg+xml":
		return ".svg"
	case "image/x-icon", "image/vnd.microsoft.icon":
		return ".ico"
	}
	return assetExtension("", data)
}

func (s *BlobStore) DeleteAccount(accountID string) error {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" || accountID == "." || accountID == ".." || strings.ContainsAny(accountID, `/\`) {
		return fmt.Errorf("invalid account blob owner")
	}
	return os.RemoveAll(filepath.Join(s.basePath, accountID))
}

func sanitizeFilename(name string) string {
	clean := filepath.Base(name)
	if clean == "." || clean == ".." {
		return ""
	}
	return clean
}

// MessageFileSizes adds up the files kept for each of an account's messages,
// by local message ID: bodies, the raw message, attachments and saved remote
// images, in every version. An account without files gives an empty map.
func (s *BlobStore) MessageFileSizes(accountID string) (map[int64]int64, error) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" || accountID == "." || accountID == ".." || strings.ContainsAny(accountID, `/\`) {
		return nil, fmt.Errorf("invalid account blob owner")
	}
	root := filepath.Join(s.basePath, accountID, "messages")
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return map[int64]int64{}, nil
	}
	if err != nil {
		return nil, err
	}
	sizes := make(map[int64]int64, len(entries))
	for _, entry := range entries {
		id, err := strconv.ParseInt(entry.Name(), 10, 64)
		if err != nil || !entry.IsDir() {
			continue
		}
		var total int64
		err = filepath.WalkDir(filepath.Join(root, entry.Name()), func(_ string, d fs.DirEntry, err error) error {
			// A message removed meanwhile just counts what was left.
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			info, err := d.Info()
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			total += info.Size()
			return nil
		})
		if err != nil {
			return nil, err
		}
		sizes[id] = total
	}
	return sizes, nil
}
