package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func (h *Handler) runUserCalendarIncoming(ctx context.Context, owner, account string) error {
	candidates, err := h.userAccounts.ListCalendarIncomingMessages(ctx, owner, account, 12)
	if err != nil {
		return err
	}
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := h.processUserCalendarIncoming(ctx, candidate); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Printf("owned calendar incoming reply %d: %v", candidate.ID, err)
		}
	}
	return nil
}

func (h *Handler) processUserCalendarIncoming(ctx context.Context, candidate storage.CalendarIncomingMessage) error {
	// Capture before waiting for an account slot; never adopt edited mail/config.
	claim, err := h.userAccounts.SnapshotCalendarIncomingMessage(ctx, candidate)
	if err != nil {
		return err
	}
	return h.receiveUserCalendarReply(ctx, claim, "")
}

// applyUnverifiedUserCalendarReply applies a guest's reply that its owner
// asked for, although its sender could not be verified.
func (h *Handler) applyUnverifiedUserCalendarReply(ctx context.Context, owner, account string, messageID int64) error {
	var candidate storage.CalendarIncomingMessage
	var reason string
	if err := h.userAccounts.WithAccountForUser(ctx, owner, account, func(_ *config.AccountStore, db *storage.DB) error {
		var err error
		candidate, reason, err = db.UnverifiedCalendarIncomingMessage(ctx, owner, messageID)
		return err
	}); errors.Is(err, sql.ErrNoRows) {
		return errCalendarIncomingIgnored
	} else if err != nil {
		return err
	}
	claim, err := h.userAccounts.SnapshotUnverifiedCalendarIncomingMessage(ctx, candidate)
	if err != nil {
		return err
	}
	return h.receiveUserCalendarReply(ctx, claim, reason)
}

// receiveUserCalendarReply applies the reply in a claimed email to the meeting
// it is for. Its sender must be authenticated, unless the owner asked for this
// email to be applied: asked is then the reason code it was left out with.
func (h *Handler) receiveUserCalendarReply(ctx context.Context, claim *config.UserCalendarIncomingMessageSnapshot, asked string) error {
	candidate := claim.Candidate()
	// A reply to a series changes many cached dates; they are refreshed from
	// the server once the reply's own operation has released its locks.
	var series *config.UserCalendarEventSnapshot
	err := h.userIMAP.RunAccountService(ctx, candidate.UserID, candidate.AccountID, mail.AccountServiceCalendar, 30*time.Second, func(operation context.Context) error {
		if err := h.userAccounts.ValidateCalendarIncomingMessage(operation, claim); err != nil {
			return err
		}
		work := func() error {
			raw, err := h.userIMAP.ReadRawMessage(operation, candidate.UserID, candidate.ID)
			if err != nil {
				return err
			}
			next, err := h.userIMAP.RefreshCalendarIncomingRaw(operation, claim, raw)
			if err != nil {
				return err
			}
			claim = next
			bytes := raw.Bytes()
			reply, err := message.ExtractCalendarIncomingReply(bytes)
			if err != nil || reply == nil || reply.From != candidate.From {
				return fmt.Errorf("%w: no supported reply from the invited guest", errCalendarIncomingIgnored)
			}
			event, err := h.userAccounts.FindCalendarIncomingEvent(operation, claim, reply.UID, reply.RecurrenceID, reply.Attendee)
			if errors.Is(err, sql.ErrNoRows) {
				return errCalendarIncomingIgnored
			}
			if err != nil {
				return err
			}
			if !event.Event().OrganizerIsOwn() || !strings.EqualFold(event.Event().OrganizerEmail, reply.Organizer) {
				return errCalendarIncomingIgnored
			}
			next, err = h.userAccounts.BeginCalendarIncomingDelivery(operation, claim, event)
			if err != nil {
				return err
			}
			claim = next
			// A diagnostic association is never sender authentication. No native
			// request or response reservation precedes successful DKIM verification,
			// or the owner asking for this email.
			if asked == "" {
				if err := message.VerifyCalendarIncomingSender(operation, bytes, reply.From, h.calendarIncomingLookupTXT); err != nil {
					return err
				}
			}
			if err := h.userAccounts.ValidateCalendarIncomingMessage(operation, claim); err != nil {
				return err
			}
			unlock, err := h.lockCalendarCreate(operation, event.Source())
			if err != nil {
				return err
			}
			defer unlock()
			p := &userCalendarRequest{h: h, event: event, incoming: claim}
			action, err := p.actionContext(operation, true)
			if err != nil {
				return err
			}
			credentials, err := p.actionCredentials()
			if err != nil {
				return err
			}
			if event.Event().SeriesRemoteID != "" {
				defer func() { series = event }()
			}
			return applyCalendarIncomingCalDAV(action, event.Source(), event.Event(), *reply, credentials,
				func(ctx context.Context) (bool, error) {
					var err error
					p.incomingResponse, err = h.userAccounts.ReserveCalendarIncomingResponse(ctx, claim, event, reply.RecurrenceID, reply.Sequence, reply.Stamp, reply.Status)
					if errors.Is(err, storage.ErrCalendarIncomingChanged) {
						return false, nil
					}
					return err == nil, err
				}, func(ctx context.Context, updated storage.CalendarEvent) error {
					if err := h.userAccounts.PublishCalendarIncomingResponse(ctx, p.incomingResponse, updated); err != nil {
						return err
					}
					h.userIMAP.Events().Publish(mail.Event{Type: mail.EventCalendarChanged, UserID: candidate.UserID, Payload: map[string]any{"source_id": event.Source().ID, "event_id": event.Event().ID}})
					return nil
				})
		}
		err := work()
		state, note, reason := calendarIncomingOutcome(err)
		if asked != "" {
			state, note, reason = calendarIncomingAskedOutcome(err, asked)
		}
		// Finalization remains inside the joined operation and revalidates the
		// exact MIME/config/receipt after its own writer/cache wait.
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(operation), 5*time.Second)
		defer cancel()
		_, finishErr := h.userAccounts.FinishCalendarIncomingDelivery(finishCtx, claim, state, note, reason)
		if err != nil {
			series = nil
		}
		return errors.Join(err, finishErr)
	})
	if err == nil && series != nil {
		h.refreshUserCalendarEditedSeries(ctx, series.Source(), series.Event())
	}
	return err
}

func calendarIncomingOutcome(err error) (state, note, reason string) {
	state, reason = "complete", "applied"
	if err == nil {
		return
	}
	note, state, reason = err.Error(), "retry", "retry"
	if errors.Is(err, errCalendarIncomingIgnored) || errors.Is(err, message.ErrCalendarReplyAuthentication) {
		state, reason = "ignored", "not_applied"
	}
	if errors.Is(err, message.ErrCalendarReplyAuthentication) {
		reason = storage.CalendarIncomingUnverified
		for _, refusal := range calendarIncomingRefusals {
			if errors.Is(err, refusal.err) {
				reason = refusal.reason
			}
		}
	}
	if errors.Is(err, message.ErrCalendarReplyAuthenticationTemporary) {
		reason = "verification_pending"
	}
	if errors.Is(err, errCalendarIncomingServerManaged) {
		reason = "server_managed"
	}
	return
}

// calendarIncomingRefusals are the reasons a reply's sender could not be
// verified, as the message's receipt records them, and the text for each.
var calendarIncomingRefusals = []struct {
	err         error
	reason, key string
}{
	{message.ErrCalendarReplyUnsigned, "unverified_unsigned", "server.msg.response_unverified_unsigned"},
	{message.ErrCalendarReplySignedByOther, "unverified_other_domain", "server.msg.response_unverified_other_domain"},
	{message.ErrCalendarReplySignatureInvalid, "unverified_invalid", "server.msg.response_unverified_invalid"},
	{message.ErrCalendarReplySignatureExpired, "unverified_expired", "server.msg.response_unverified_expired"},
	{message.ErrCalendarReplySignaturePartial, "unverified_partial", "server.msg.response_unverified_partial"},
}

// calendarIncomingUnverifiedText says why a reply's sender could not be
// verified. A receipt from before the reasons were told apart gets the general
// text.
func calendarIncomingUnverifiedText(ctx context.Context, reason string) string {
	for _, refusal := range calendarIncomingRefusals {
		if refusal.reason == reason {
			return i18n.T(ctx, refusal.key)
		}
	}
	return i18n.T(ctx, "server.msg.response_unverified")
}

// calendarIncomingAskedOutcome is calendarIncomingOutcome for a reply the user
// asked to apply. After a failure that may pass it stays left out for reason:
// trying again by itself would check the sender again, and only the user can
// ask to skip that.
func calendarIncomingAskedOutcome(err error, reason string) (string, string, string) {
	if err != nil && !errors.Is(err, errCalendarIncomingIgnored) {
		return "ignored", err.Error(), reason
	}
	return calendarIncomingOutcome(err)
}

// calendarIncomingFailure says why a reply the user asked for wasn't applied.
func calendarIncomingFailure(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, errCalendarIncomingServerManaged):
		return i18n.T(ctx, "server.msg.response_server_managed")
	case errors.Is(err, errCalendarIncomingIgnored):
		return i18n.T(ctx, "server.msg.the_reply_is_outdated_the_meeting_changed")
	}
	return mailCalendarInvitationFailure(err)
}
