package policy

import (
	"context"
	"fmt"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// KeepContentLimits are how much of their mail someone may keep on this
// server.
type KeepContentLimits struct {
	// MaxLevel is the most of an account's mail kept.
	MaxLevel models.KeepContent
	// MaxMessageBytes is the largest message kept on its own.
	MaxMessageBytes int64
	// OverLimit lets them download mail over MaxMessageBytes when they ask.
	OverLimit bool
}

// NoKeepContentLimits are the limits without policies: any level, Gofer's
// own size limit, and downloads over it allowed.
func NoKeepContentLimits(maxMessageBytes int64) KeepContentLimits {
	return KeepContentLimits{MaxLevel: models.KeepContentAll, MaxMessageBytes: maxMessageBytes, OverLimit: true}
}

// Allows reports whether level is within the limits.
func (limits KeepContentLimits) Allows(level models.KeepContent) bool {
	return level.Rank() <= limits.MaxLevel.Rank()
}

// Level is how much a person who chose level keeps: level, or MaxLevel when
// level is more than that.
func (limits KeepContentLimits) Level(level models.KeepContent) models.KeepContent {
	if limits.Allows(level) {
		return level
	}
	return limits.MaxLevel
}

// KeepContentLevel reads a MaxKeepContent value as a level; anything else
// is everything.
func KeepContentLevel(value string) models.KeepContent {
	if value == KeepContentWhenOpened {
		return models.KeepContentWhenOpened
	}
	if level, ok := models.ParseKeepContent(value); ok {
		return level
	}
	return models.KeepContentAll
}

// KeepContentForUser works out how much of their mail the person with
// userID may keep on this server, from the policies in db, the central
// database. With no userID it's the Default policy's.
func KeepContentForUser(ctx context.Context, db *storage.DB, userID string) (KeepContentLimits, error) {
	cache := mailCache(db)
	var effective *Effective
	var err error
	if userID = strings.TrimSpace(userID); userID == "" {
		effective, err = cache.ForInstance(ctx)
	} else {
		effective, err = cache.ForUser(ctx, userID)
	}
	if err != nil {
		return KeepContentLimits{}, fmt.Errorf("work out how much mail someone may keep: %w", err)
	}
	return KeepContentLimits{
		MaxLevel:        KeepContentLevel(effective.String(MaxKeepContent)),
		MaxMessageBytes: int64(effective.Int(KeepContentMaxMessageSize)) << 20,
		OverLimit:       effective.Bool(KeepContentOverLimit),
	}, nil
}
