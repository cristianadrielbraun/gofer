package handler

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// The MCP server sees and changes how much of an account's mail is kept on
// the server as the Keep mail dialog and the Folders dialog do.

type mcpKeepMailIn struct {
	AccountID string `json:"account_id"`
}

type mcpSetKeepMailIn struct {
	AccountID string `json:"account_id"`
	Level     string `json:"level,omitempty" jsonschema:"when_opened, days:30, days:90, days:365 or all; left out, it stays as it is"`
	Opened    string `json:"opened,omitempty" jsonschema:"how long mail stays after it was last opened: always, days:30, days:90 or days:365; left out, it stays as it is"`
}

type mcpSetFolderKeptIn struct {
	FolderID string `json:"folder_id"`
	Included bool   `json:"included" jsonschema:"true to keep the folder's mail on the server with the rest of the account's, false to leave it out"`
}

type mcpKeepMailLevel struct {
	Level  string `json:"level"`
	Emails int    `json:"emails"`
	Bytes  int64  `json:"bytes"`
}

type mcpKeepMailOut struct {
	AccountID string `json:"account_id"`
	Level     string `json:"level" jsonschema:"when_opened (only mail that is opened is kept), days:30, days:90, days:365 or all"`
	Opened    string `json:"opened" jsonschema:"how long mail stays after it was last opened: always, days:30, days:90 or days:365; mail the level keeps stays anyway"`
	Running   bool   `json:"running" jsonschema:"whether mail is being downloaded or removed now, or is about to be"`
	Kept      int    `json:"kept" jsonschema:"emails of the level's period kept so far"`
	Wanted    int    `json:"wanted" jsonschema:"emails the level keeps"`
	KeptBytes int64  `json:"kept_bytes"`
	// WantedBytes is the size of what the level keeps.
	WantedBytes     int64  `json:"wanted_bytes"`
	TooBig          int    `json:"too_big,omitempty" jsonschema:"emails that exceed the size limit, max_message_bytes: kept only when opened, or downloaded once with download_keep_mail_over_limit"`
	Failed          int    `json:"failed,omitempty" jsonschema:"emails that couldn't be downloaded; tried again later, or at once with retry_keep_mail_locally"`
	MaxMessageBytes int64  `json:"max_message_bytes" jsonschema:"the size limit: the largest email downloaded on its own"`
	MaxLevel        string `json:"max_level" jsonschema:"the most the administrator lets this person keep; set_keep_mail_locally refuses more"`
	OverLimit       bool   `json:"download_over_limit_allowed" jsonschema:"whether download_keep_mail_over_limit is allowed"`
	FolderSwitches  bool   `json:"folder_switches" jsonschema:"whether set_folder_kept_locally applies to this account's folders; Gmail's labels aren't folders"`
	// Levels is what each level would keep, as the Keep mail dialog shows.
	Levels []mcpKeepMailLevel `json:"levels" jsonschema:"what each level that keeps mail ahead would keep"`
}

type mcpFolderKept struct {
	Included bool `json:"included" jsonschema:"whether the folder's mail is kept with the rest of the account's"`
	Kept     int  `json:"kept"`
	Wanted   int  `json:"wanted"`
}

// mcpKeepLevel is a level as the tools name it.
func mcpKeepLevel(level models.KeepContent) string {
	if level == models.KeepContentWhenOpened {
		return views.KeepContentWhenOpenedValue
	}
	return string(level)
}

// mcpKeepsMail refuses accounts that have no mail kept on the server to
// choose: Local folders keep all of theirs, and contacts-and-calendar
// accounts have none.
func mcpKeepsMail(account models.Account) error {
	switch account.Provider {
	case providers.ProviderLocal:
		return errors.New("Local folders keep all their mail on this server already")
	case providers.ProviderDAV:
		return errors.New("this account has contacts and calendars only, no mail")
	}
	return nil
}

func (h *Handler) mcpKeepMailStatus(ctx context.Context, userID string, account models.Account) (mcpKeepMailOut, error) {
	status, err := h.contentKeeper().KeptContentStatus(ctx, userID, account.ID)
	if err != nil {
		return mcpKeepMailOut{}, err
	}
	p := status.Progress
	out := mcpKeepMailOut{AccountID: account.ID, Level: mcpKeepLevel(status.Level), Opened: views.KeepOpenedValue(status.Opened), Running: status.Running,
		Kept: p.Kept, Wanted: p.Wanted, KeptBytes: p.KeptBytes, WantedBytes: p.WantedBytes, TooBig: p.TooBig, Failed: p.Failed,
		MaxMessageBytes: status.MaxBytes, MaxLevel: mcpKeepLevel(status.Limits.MaxLevel), OverLimit: status.Limits.OverLimit, FolderSwitches: account.Provider != providers.ProviderGmail, Levels: []mcpKeepMailLevel{}}
	for _, estimate := range status.Estimates {
		out.Levels = append(out.Levels, mcpKeepMailLevel{Level: mcpKeepLevel(estimate.Level), Emails: estimate.Messages, Bytes: estimate.Bytes})
	}
	return out, nil
}

// mcpAccountKeepLevel is how much of an account's mail is kept on the
// server, for list_accounts; "" for accounts without a choice.
func (h *Handler) mcpAccountKeepLevel(ctx context.Context, userID string, a models.Account) string {
	if h.contentKeeper() == nil || mcpKeepsMail(a) != nil {
		return ""
	}
	level, _, err := h.contentKeeper().KeepLevel(ctx, userID, a.ID)
	if err != nil {
		return ""
	}
	return mcpKeepLevel(level)
}

// mcpAddFolderKept adds to an account's folders how much of their mail is
// kept, when the account keeps mail ahead and has folders to choose, as the
// Folders dialog shows it.
func (h *Handler) mcpAddFolderKept(ctx context.Context, userID string, account models.Account, folders []mcpFolder) error {
	if h.contentKeeper() == nil || mcpKeepsMail(account) != nil || account.Provider == providers.ProviderGmail {
		return nil
	}
	level, limits, err := h.contentKeeper().KeepLevel(ctx, userID, account.ID)
	if err != nil || !level.KeepsAhead() {
		return err
	}
	var kept map[string]models.FolderKept
	err = h.withMCPStore(ctx, func(db *storage.DB) error {
		var err error
		kept, err = db.FolderKeptContent(ctx, account.ID, level.Since(time.Now()), limits.MaxMessageBytes)
		return err
	})
	if err != nil {
		return err
	}
	for i := range folders {
		k, ok := kept[folders[i].ID]
		if !ok || folders[i].AccountID != account.ID || folders[i].Role == "starred" || folders[i].Role == "scheduled" {
			continue
		}
		// A shared mailbox's folder carries its role in the shared mailbox.
		folders[i].KeptLocally = &mcpFolderKept{Included: models.FolderKeepsContent(folders[i].Role, "", k.Choice), Kept: k.Kept, Wanted: k.Wanted}
	}
	return nil
}

func (h *Handler) addMCPKeepMailTools(server *mcp.Server) {
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(false)}
	changes := &mcp.ToolAnnotations{OpenWorldHint: boolPtr(false), DestructiveHint: boolPtr(false)}
	unavailable := errors.New("keeping mail on this server isn't available here")

	mcp.AddTool(server, &mcp.Tool{Name: "get_keep_mail_locally", Title: "How much mail is kept on this server", Annotations: readOnly,
		Description: "How much of an account's mail Gofer keeps on its own server, so it opens without the mail server: the level, how far downloading it has come, emails too big or that failed, what each level would keep, and how long mail stays after it was last opened. With when_opened, only mail that is opened is kept."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpKeepMailIn) (*mcp.CallToolResult, mcpKeepMailOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailRead)
			if err != nil {
				return nil, mcpKeepMailOut{}, err
			}
			if h.contentKeeper() == nil {
				return nil, mcpKeepMailOut{}, unavailable
			}
			account, err := h.mcpOneAccount(ctx, userID, in.AccountID)
			if err != nil {
				return nil, mcpKeepMailOut{}, err
			}
			// The numbers are the whole account's.
			if !mcpPolicy(ctx).AllowsWholeAccount(account) {
				return nil, mcpKeepMailOut{}, errors.New("this token is limited to some of the account's mailboxes, and how much mail is kept is counted for all of them: list_folders shows it for each folder the token may reach")
			}
			if err := mcpKeepsMail(account); err != nil {
				return nil, mcpKeepMailOut{}, err
			}
			out, err := h.mcpKeepMailStatus(ctx, userID, account)
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "set_keep_mail_locally", Title: "Choose how much mail is kept on this server", Annotations: changes,
		Description: "Choose how much of an account's mail Gofer keeps on its own server: when_opened (only mail that is opened, the default), the last days:30, days:90 or days:365, or all. Keeping more downloads it in the background, emails up to max_message_bytes; keeping less removes what Gofer downloaded on its own. opened says how long mail that was opened stays: always, the default, or until days:30, days:90 or days:365 after it was last opened; starred mail, drafts and mail the level keeps stay. Give level, opened or both. Mail stays in its folders and on the mail server either way, and removed mail downloads again when it is opened. get_keep_mail_locally shows what each level would keep; spam and trash aren't kept unless set_folder_kept_locally includes them."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpSetKeepMailIn) (*mcp.CallToolResult, mcpKeepMailOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeAccounts)
			if err != nil {
				return nil, mcpKeepMailOut{}, err
			}
			if h.contentKeeper() == nil {
				return nil, mcpKeepMailOut{}, unavailable
			}
			account, err := h.mcpOneAccount(ctx, userID, in.AccountID)
			if err != nil {
				return nil, mcpKeepMailOut{}, err
			}
			if err := mcpKeepsMail(account); err != nil {
				return nil, mcpKeepMailOut{}, err
			}
			if in.Level == "" && in.Opened == "" {
				return nil, mcpKeepMailOut{}, errors.New("give level (when_opened, days:30, days:90, days:365 or all), opened (always, days:30, days:90 or days:365) or both")
			}
			var change storage.KeepMailChange
			if in.Level != "" {
				level, ok := views.ParseKeepContentValue(in.Level)
				if !ok {
					return nil, mcpKeepMailOut{}, errors.New("level must be when_opened, days:30, days:90, days:365 or all")
				}
				change.Level = &level
			}
			if in.Opened != "" {
				opened, ok := views.ParseKeepOpenedValue(in.Opened)
				if !ok {
					return nil, mcpKeepMailOut{}, errors.New("opened must be always, days:30, days:90 or days:365")
				}
				change.Opened = &opened
			}
			if err := h.contentKeeper().SetKeepMail(ctx, userID, account.ID, change); err != nil {
				if errors.Is(err, mail.ErrKeepContentNotAllowed) {
					limits, _ := h.contentKeeper().KeepContentLimits(ctx, userID)
					return nil, mcpKeepMailOut{}, errors.New("the administrator doesn't allow keeping this much mail: the most allowed is " + mcpKeepLevel(limits.MaxLevel))
				}
				return nil, mcpKeepMailOut{}, err
			}
			out, err := h.mcpKeepMailStatus(ctx, userID, account)
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "set_folder_kept_locally", Title: "Include a folder in the mail kept on this server", Annotations: changes,
		Description: "Include a folder's mail in what its account keeps on this server (set_keep_mail_locally), or leave it out. Every folder is included but spam and trash. Only for accounts that keep more than the mail that is opened, and not for Gmail, whose labels aren't folders. Returns the folder as list_folders shows it."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpSetFolderKeptIn) (*mcp.CallToolResult, mcpFolder, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeAccounts)
			if err != nil {
				return nil, mcpFolder{}, err
			}
			if h.contentKeeper() == nil {
				return nil, mcpFolder{}, unavailable
			}
			accountID, err := h.mcpFolderAccount(ctx, userID, in.FolderID)
			if err != nil {
				return nil, mcpFolder{}, err
			}
			if err := h.mcpCheckFolder(ctx, userID, in.FolderID); err != nil {
				return nil, mcpFolder{}, err
			}
			account, err := h.mcpOneAccount(ctx, userID, accountID)
			if err != nil {
				return nil, mcpFolder{}, err
			}
			if err := mcpKeepsMail(account); err != nil {
				return nil, mcpFolder{}, err
			}
			if account.Provider == providers.ProviderGmail {
				return nil, mcpFolder{}, errors.New("Gmail's labels aren't folders: Gmail keeps the level's mail except spam and trash")
			}
			level, _, err := h.contentKeeper().KeepLevel(ctx, userID, accountID)
			if err != nil {
				return nil, mcpFolder{}, err
			}
			if !level.KeepsAhead() {
				return nil, mcpFolder{}, errors.New("this account keeps only mail that is opened, so its folders have nothing to include: choose a level with set_keep_mail_locally first")
			}
			form := url.Values{}
			if in.Included {
				form.Set("keep", "on")
			}
			resp, err := h.mcpInvoke(ctx, mcpRequest{Path: "/api/accounts/{id}/folders/{folder}/keep-content", PathValues: map[string]string{"id": accountID, "folder": in.FolderID}, Form: form})
			if err == nil {
				err = resp.Err()
			}
			if err != nil {
				return nil, mcpFolder{}, err
			}
			accounts, err := h.mcpAccounts(ctx, userID, accountID)
			if err != nil {
				return nil, mcpFolder{}, err
			}
			var folders []mcpFolder
			mcpFlattenFolders(accountID, accounts[0].Folders, "", "", &folders)
			if err := h.mcpAddFolderKept(ctx, userID, accounts[0], folders); err != nil {
				return nil, mcpFolder{}, err
			}
			for _, folder := range folders {
				if folder.ID == in.FolderID {
					return nil, folder, nil
				}
			}
			return nil, mcpFolder{}, sql.ErrNoRows
		})

	mcp.AddTool(server, &mcp.Tool{Name: "retry_keep_mail_locally", Title: "Try failed downloads again", Annotations: changes,
		Description: "Try again now the emails of an account that couldn't be downloaded to keep them on this server (get_keep_mail_locally counts them as failed), instead of later."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpKeepMailIn) (*mcp.CallToolResult, mcpKeepMailOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeAccounts)
			if err != nil {
				return nil, mcpKeepMailOut{}, err
			}
			if h.contentKeeper() == nil {
				return nil, mcpKeepMailOut{}, unavailable
			}
			account, err := h.mcpOneAccount(ctx, userID, in.AccountID)
			if err != nil {
				return nil, mcpKeepMailOut{}, err
			}
			if err := mcpKeepsMail(account); err != nil {
				return nil, mcpKeepMailOut{}, err
			}
			if err := h.contentKeeper().RetryKeptContent(ctx, userID, account.ID); err != nil {
				return nil, mcpKeepMailOut{}, err
			}
			out, err := h.mcpKeepMailStatus(ctx, userID, account)
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "download_keep_mail_over_limit", Title: "Download mail over the size limit", Annotations: changes,
		Description: "Download, once, an account's emails that its level keeps but that exceed the size limit (get_keep_mail_locally counts them as too_big), as if each were opened. Emails over the limit that arrive later wait to be asked for again. Only for accounts that keep more than the mail that is opened."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpKeepMailIn) (*mcp.CallToolResult, mcpKeepMailOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeAccounts)
			if err != nil {
				return nil, mcpKeepMailOut{}, err
			}
			if h.contentKeeper() == nil {
				return nil, mcpKeepMailOut{}, unavailable
			}
			account, err := h.mcpOneAccount(ctx, userID, in.AccountID)
			if err != nil {
				return nil, mcpKeepMailOut{}, err
			}
			if err := mcpKeepsMail(account); err != nil {
				return nil, mcpKeepMailOut{}, err
			}
			err = h.contentKeeper().DownloadKeptContentOverLimit(ctx, userID, account.ID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, mcpKeepMailOut{}, errors.New("this account keeps only mail that is opened: choose a level with set_keep_mail_locally first")
			}
			if errors.Is(err, mail.ErrKeepContentOverLimitOff) {
				return nil, mcpKeepMailOut{}, errors.New("the administrator doesn't allow downloading mail over the size limit")
			}
			if err != nil {
				return nil, mcpKeepMailOut{}, err
			}
			out, err := h.mcpKeepMailStatus(ctx, userID, account)
			return nil, out, err
		})
}
