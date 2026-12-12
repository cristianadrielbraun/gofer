package handler

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// dataTransferRefusals are what a refusal says for each export or import
// a policy can turn off.
var dataTransferRefusals = map[*policy.Setting]string{
	policy.MailExport:      "server.data.mail_export_off",
	policy.MailImport:      "server.data.mail_import_off",
	policy.ProfileTransfer: "server.data.profile_transfer_off",
}

// dataTransferOffError refuses an export or import the person's policies
// don't allow.
type dataTransferOffError struct{ setting *policy.Setting }

func (e *dataTransferOffError) Error() string {
	return i18n.Translate(i18n.English, dataTransferRefusals[e.setting])
}

// message is the refusal in the reader's language.
func (e *dataTransferOffError) message(ctx context.Context) string {
	return i18n.T(ctx, dataTransferRefusals[e.setting])
}

func dataTransferAllowed(allowed policy.DataTransfers, setting *policy.Setting) bool {
	switch setting {
	case policy.MailExport:
		return allowed.MailExport
	case policy.MailImport:
		return allowed.MailImport
	case policy.ProfileTransfer:
		return allowed.ProfileTransfer
	}
	return false
}

// checkDataTransfer refuses, with a *dataTransferOffError, an export or
// import that owner's policies don't allow. An error reading the policies
// is returned as it is, so nothing goes ahead unchecked.
func (h *Handler) checkDataTransfer(ctx context.Context, owner string, setting *policy.Setting) error {
	allowed, err := policy.DataTransfersForUser(ctx, h.mailAllowlistDB(), owner)
	if err != nil {
		return err
	}
	if !dataTransferAllowed(allowed, setting) {
		return &dataTransferOffError{setting: setting}
	}
	return nil
}

// dataTransferRefused checks an export or import for the person making
// the request. When it isn't allowed, or can't be checked, it answers:
// with refuse, which gets why, or with an error when the policies can't be
// read. It reports whether it answered.
func (h *Handler) dataTransferRefused(w http.ResponseWriter, r *http.Request, setting *policy.Setting, refuse func(message string)) bool {
	ctx := r.Context()
	err := h.checkDataTransfer(ctx, h.userID(ctx), setting)
	if err == nil {
		return false
	}
	var off *dataTransferOffError
	if errors.As(err, &off) {
		refuse(off.message(ctx))
		return true
	}
	log.Printf("check %s: %v", setting.Key, err)
	http.Error(w, i18n.T(ctx, "server.data.check_failed"), http.StatusInternalServerError)
	return true
}

// refuseDataTransferRequest refuses a request outside a dialog, such as a
// download, with 403 and why.
func refuseDataTransferRequest(w http.ResponseWriter) func(string) {
	return func(message string) { http.Error(w, message, http.StatusForbidden) }
}

// refuseDataTransferDialog refuses in an export or import dialog, showing
// why in place of its form. Dialogs show only what the server sends with
// success, so it's sent as one, marked data-data-transfer-off.
func refuseDataTransferDialog(w http.ResponseWriter, r *http.Request) func(string) {
	return func(message string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.DataTransferOff(message).Render(r.Context(), w)
	}
}

// dataTransferNotAllowed reports whether owner's policies don't allow an
// export or import, for a list of jobs to leave out what would continue
// one. If the policies can't be read, it says it's allowed: the server
// still refuses.
func (h *Handler) dataTransferNotAllowed(ctx context.Context, owner string, setting *policy.Setting) bool {
	var off *dataTransferOffError
	return errors.As(h.checkDataTransfer(ctx, owner, setting), &off)
}

// dataTransfersOff is what the Export and import tab turns off for owner.
// If the policies can't be read, it turns nothing off: the server still
// refuses what isn't allowed.
func (h *Handler) dataTransfersOff(ctx context.Context, owner string) views.DataTransfersOff {
	allowed, err := policy.DataTransfersForUser(ctx, h.mailAllowlistDB(), owner)
	if err != nil {
		log.Printf("work out what someone may export and import: %v", err)
		return views.DataTransfersOff{}
	}
	return views.DataTransfersOff{MailExport: !allowed.MailExport, MailImport: !allowed.MailImport, Profile: !allowed.ProfileTransfer}
}
