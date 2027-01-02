package handler

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// The tools that delete take the name of what they delete beside its ID, as
// delete_messages_for_good takes each message's subject: whoever approves the
// call sees the name, and an ID tells them nothing. A name that isn't the
// object's own changes nothing. The refusal says which argument is wrong and
// where to look it up, never the real name: a token can be allowed to delete
// something without being allowed to read it.

// mcpFolderNameIn names a folder by its path, as several folders of one
// account can have the same name.
type mcpFolderNameIn struct {
	Folder  string `json:"folder" jsonschema:"the folder's path, as list_folders shows it; nothing changes if it isn't this folder's"`
	Account string `json:"account" jsonschema:"the address of the folder's account, or its name when it has no address, as list_accounts shows them"`
}

// mcpNameCheck is one name a call gives, compared with the real one.
type mcpNameCheck struct {
	// argument is the call's argument, what says what it has to hold, and
	// lister is the tool that shows it.
	argument, what, lister string
	right                  bool
}

// mcpCheckNames refuses the call unless every name in it is right.
func mcpCheckNames(checks ...mcpNameCheck) error {
	var wrong []string
	for _, c := range checks {
		if !c.right {
			wrong = append(wrong, fmt.Sprintf("%s isn't %s (see %s)", c.argument, c.what, c.lister))
		}
	}
	if len(wrong) == 0 {
		return nil
	}
	return fmt.Errorf("nothing was changed: %s", strings.Join(wrong, ", and "))
}

// mcpShownName is a name on one line, as clients show it, or none for what
// has no name.
func mcpShownName(name, none string) string {
	return cmp.Or(strings.Join(strings.Fields(name), " "), none)
}

// mcpSameName compares two names. Case and characters that don't show count;
// spacing doesn't.
func mcpSameName(given, own string) bool { return mcpShownName(given, "") == mcpShownName(own, "") }

// mcpAccountName checks the account a call names: by its address, or by its
// name when it has none, as Local folders do.
func mcpAccountName(given string, account models.Account) mcpNameCheck {
	check := mcpNameCheck{argument: "account", what: "the account's address, or its name when it has no address", lister: "list_accounts"}
	if account.Email == "" {
		check.right = mcpSameName(given, account.Name)
	} else {
		check.right = mcpBareAddress(given) == mcpBareAddress(account.Email)
	}
	return check
}

// mcpCheckFolderNames refuses in unless it names folderID and its account. It
// returns the paths list_folders shows for the account's folders, by their IDs.
func (h *Handler) mcpCheckFolderNames(ctx context.Context, userID, folderID string, in mcpFolderNameIn) (map[string]string, error) {
	accountID, err := h.mcpFolderAccount(ctx, userID, folderID)
	if err != nil {
		return nil, err
	}
	account, err := h.mcpOneAccount(ctx, userID, accountID)
	if err != nil {
		return nil, err
	}
	var folders []mcpFolder
	mcpFlattenFolders(account.ID, account.Folders, "", "", &folders)
	paths := make(map[string]string, len(folders))
	for _, f := range folders {
		paths[f.ID] = f.Path
	}
	path, ok := paths[strings.TrimSpace(folderID)]
	if !ok {
		return nil, errors.New("no folder with that ID (see list_folders)")
	}
	return paths, mcpCheckNames(
		mcpNameCheck{"folder", "the folder's path", "list_folders", mcpSameName(in.Folder, path)},
		mcpAccountName(in.Account, account))
}

// mcpCheckTagNames refuses in unless it names its tag and the tag's account.
func (h *Handler) mcpCheckTagNames(ctx context.Context, userID string, in mcpDeleteTagIn) error {
	var tag models.Label
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		var err error
		tag, err = db.ProviderLabelForUser(ctx, userID, in.TagID)
		return err
	})
	if errors.Is(err, storage.ErrFolderNotManaged) {
		return errors.New("no Gmail label with that ID (see list_tags): only Gmail's labels can be deleted here")
	}
	if err != nil {
		return fmt.Errorf("load tag: %w", err)
	}
	account, err := h.mcpOneAccount(ctx, userID, tag.AccountID)
	if err != nil {
		return err
	}
	return mcpCheckNames(
		mcpNameCheck{"name", "the tag's name", "list_tags", mcpSameName(in.Name, tag.Name)},
		mcpAccountName(in.Account, account))
}

// mcpCheckIdentityNames refuses in unless it names its From address and the
// account that has it.
func (h *Handler) mcpCheckIdentityNames(ctx context.Context, userID string, in mcpDeleteIdentityIn) error {
	account, err := h.mcpOneAccount(ctx, userID, in.AccountID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(account.Identities, func(identity models.Identity) bool { return identity.ID == in.IdentityID })
	if i < 0 {
		return errors.New("no From address with that ID in the account (see list_identities)")
	}
	return mcpCheckNames(
		mcpNameCheck{"email", "the From address", "list_identities", mcpBareAddress(in.Email) == mcpBareAddress(account.Identities[i].Email)},
		mcpAccountName(in.Account, account))
}

// mcpCheckSignatureName refuses in unless it names its signature.
func (h *Handler) mcpCheckSignatureName(ctx context.Context, userID string, in mcpDeleteSignatureIn) error {
	var signatures []models.Signature
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		var err error
		signatures, err = db.ListSignatures(ctx, userID)
		return err
	})
	if err != nil {
		return fmt.Errorf("load signatures: %w", err)
	}
	i := slices.IndexFunc(signatures, func(signature models.Signature) bool { return signature.ID == in.SignatureID })
	if i < 0 {
		return errors.New("no signature with that ID (see list_signatures)")
	}
	return mcpCheckNames(mcpNameCheck{"name", "the signature's name", "list_signatures", mcpSameName(in.Name, signatures[i].Name)})
}

// mcpCheckDraftNames refuses in unless it names its draft and the account the
// draft is in.
func (h *Handler) mcpCheckDraftNames(ctx context.Context, userID string, in mcpDiscardDraftIn) error {
	if err := h.mcpCheckDraft(ctx, in.AccountID, in.DraftID); err != nil {
		return err
	}
	account, err := h.mcpOneAccount(ctx, userID, in.AccountID)
	if err != nil {
		return err
	}
	var copies []storage.MessageCopy
	err = h.withMCPStore(ctx, func(db *storage.DB) error {
		draft, err := db.GetDraftProviderInfoInternal(ctx, account.ID, in.DraftID)
		if err != nil || draft == nil {
			return err
		}
		copies, err = mcpReachableCopies(ctx, db, userID, draft.MessageID)
		return err
	})
	if err != nil {
		return fmt.Errorf("load draft: %w", err)
	}
	if len(copies) == 0 {
		return errors.New("no draft with that ID in the account: draft_id is the one save_draft gave")
	}
	return mcpCheckNames(
		mcpNameCheck{"subject", "the draft's subject", "read_message", mcpShownSubject(in.Subject) == mcpShownSubject(copies[0].Subject)},
		mcpAccountName(in.Account, account))
}

// mcpCheckContactName refuses given unless it names the contact: by the first
// it has of its name, main address, main number and company.
func mcpCheckContactName(given string, contact models.Contact) error {
	const none = "(no name)"
	own := none
	for _, name := range []string{contact.Name, contact.Email, contact.Phone, contact.Organization} {
		if name = mcpShownName(name, ""); name != "" {
			own = name
			break
		}
	}
	return mcpCheckNames(mcpNameCheck{"name", "the contact's name, or what stands for it", "search_contacts", mcpShownName(given, none) == own})
}

// mcpCheckEventTitle refuses given unless it is the event's title. A date of a
// series goes by its own title, also when the call is for the whole series.
func mcpCheckEventTitle(given string, event storage.CalendarEvent) error {
	const none = "(no title)"
	return mcpCheckNames(mcpNameCheck{"summary", "the event's title", "list_events", mcpShownName(given, none) == mcpShownName(event.Summary, none)})
}

// Deleting a folder or a Gmail label takes the ones inside it, which its name
// doesn't say, so the call names those too. The route that deletes makes the
// comparison, on the list it is about to delete, so one made a moment ago
// doesn't go unnamed.

// mcpInsideKey marks the context of such a call's request, for a route that
// deletes Ts.
type mcpInsideKey[T any] struct{}

func withMCPInside[T any](ctx context.Context, check func(inside []T) error) context.Context {
	return context.WithValue(ctx, mcpInsideKey[T]{}, check)
}

// checkMCPInside refuses a tool's deletion that doesn't name inside, which
// goes with it. The web app asks about them before it calls the route.
func checkMCPInside[T any](ctx context.Context, inside []T) error {
	if check, ok := ctx.Value(mcpInsideKey[T]{}).(func([]T) error); ok {
		return check(inside)
	}
	return nil
}

// mcpCheckSubfolders refuses given unless it has the path of each folder in
// inside. A folder that can't hold mail isn't in paths, as list_folders leaves
// it out, and isn't asked for; any other missing there is new.
func mcpCheckSubfolders(given []string, inside []storage.ManagedFolder, paths map[string]string) error {
	var own []string
	known := true
	for _, f := range inside {
		if path, listed := paths[f.ID]; listed {
			own = append(own, path)
		} else if f.Selectable {
			known = false
		}
	}
	return mcpCheckInside(mcpNameCheck{"subfolders", "the path of every folder inside this one", "list_folders", known && mcpSameNames(given, own)})
}

// mcpCheckNestedTags refuses given unless it has the name of each label in
// nested.
func mcpCheckNestedTags(given []string, nested []models.Label) error {
	own := make([]string, 0, len(nested))
	for _, label := range nested {
		own = append(own, label.Name)
	}
	return mcpCheckInside(mcpNameCheck{"nested_tags", "the name of every tag nested in this one", "list_tags", mcpSameNames(given, own)})
}

func mcpCheckInside(c mcpNameCheck) error {
	if c.right {
		return nil
	}
	return fmt.Errorf("nothing was deleted: %s has to give %s, once each and nothing else, as they are deleted with it (see %s)", c.argument, c.what, c.lister)
}

// mcpSameNames is mcpSameName for two lists, in any order.
func mcpSameNames(given, own []string) bool {
	sorted := func(names []string) []string {
		out := make([]string, len(names))
		for i, name := range names {
			out[i] = mcpShownName(name, "")
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(sorted(given), sorted(own))
}
