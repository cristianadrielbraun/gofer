package storage

import (
	"github.com/google/uuid"

	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/keywords"
	mailmessage "github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/mailrules"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
)

// mailRuleArrivalBatch is how many arrivals one pass looks at; the rest wait
// for the next.
const mailRuleArrivalBatch = 500

// MailRuleOutcome is what rules did to the mail that just arrived, keyed by
// normalized Message-ID, so a sync can leave mail the rules moved away or
// marked read out of what it announces.
type MailRuleOutcome struct {
	Moved map[string]bool
	Read  map[string]bool
	// Folders are the folders whose contents changed.
	Folders map[string]bool
}

// Changed reports whether rules acted on any message.
func (o MailRuleOutcome) Changed() bool { return len(o.Folders) > 0 }

// MailRuleKey is how a MailRuleOutcome names a message synced from IMAP: its
// Message-ID, or the one made up for it when it has none.
func (m SyncMessage) MailRuleKey() string {
	if id := mailmessage.NormalizeMessageID(m.MessageID); id != "" {
		return id
	}
	return mailmessage.NormalizeMessageID(fmt.Sprintf("<%s-%d@sync.gofer>", m.FolderID, m.RemoteUID))
}

// MailRuleKey is how a MailRuleOutcome names a message synced from a
// provider API.
func (m ProviderSyncMessage) MailRuleKey() string {
	if id := mailmessage.NormalizeMessageID(m.InternetMessageID); id != "" {
		return id
	}
	return mailmessage.NormalizeMessageID(syntheticProviderMessageID(m.ProviderMessageID))
}

func newMailRuleOutcome() MailRuleOutcome {
	return MailRuleOutcome{Moved: map[string]bool{}, Read: map[string]bool{}, Folders: map[string]bool{}}
}

func (o MailRuleOutcome) add(other MailRuleOutcome) {
	for k := range other.Moved {
		o.Moved[k] = true
	}
	for k := range other.Read {
		o.Read[k] = true
	}
	for k := range other.Folders {
		o.Folders[k] = true
	}
}

// ApplyPendingMailRules runs the owner's rules on the mail that arrived in
// an account since they last ran. Each message is looked at once: what the
// rules did, or failed to do, is recorded, and the message is not looked at
// again.
func (db *DB) ApplyPendingMailRules(ctx context.Context, accountID string) (MailRuleOutcome, error) {
	outcome := newMailRuleOutcome()
	type pendingArrival struct {
		messageID int64
		folderID  string
	}
	rows, err := db.Read().QueryContext(ctx, `
		SELECT message_id, folder_id FROM mail_rule_pending WHERE account_id = ? ORDER BY message_id LIMIT ?`, accountID, mailRuleArrivalBatch)
	if err != nil {
		return outcome, err
	}
	var pending []pendingArrival
	for rows.Next() {
		var arrival pendingArrival
		if err := rows.Scan(&arrival.messageID, &arrival.folderID); err != nil {
			rows.Close()
			return outcome, err
		}
		pending = append(pending, arrival)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(pending) == 0 {
		return outcome, err
	}

	runner, err := db.newMailRuleRunner(ctx, accountID, nil)
	if err != nil {
		return outcome, err
	}
	for _, arrival := range pending {
		if runner != nil {
			result, err := runner.run(ctx, arrival.messageID, arrival.folderID, models.MailRuleTriggerArrival)
			if err != nil {
				return outcome, err
			}
			outcome.add(result)
		}
		if _, err := db.Write().ExecContext(ctx, `DELETE FROM mail_rule_pending WHERE message_id = ?`, arrival.messageID); err != nil {
			return outcome, err
		}
	}
	if runner != nil && runner.transfers {
		announceMailRuleTransfers(runner.owner)
	}
	if runner != nil && runner.recorded {
		if err := pruneMailRuleRuns(ctx, db.Write(), runner.owner); err != nil {
			log.Printf("mail rules: prune activity of %s: %v", accountID, err)
		}
	}
	return outcome, nil
}

// mailRuleRunner applies a list of rules to messages of one account.
type mailRuleRunner struct {
	db                *DB
	owner             string
	accountID         string
	provider          string
	rules             []*mailrules.Rule
	folders           map[string]mailRuleFolder
	retiredFlagLabels map[string]bool
	recorded          bool
	// transfers is set once a rule queued a move or copy to another account.
	transfers bool
	// copyFolders are the folders of this account that the owner's rules
	// copy mail to, once takesCopies has looked them up.
	copyFolders map[string]bool
	// quiet records only what failed: a run by hand over many messages
	// records one summary instead.
	quiet  bool
	failed int
	// quietFailures keeps failures out of the activity too, while quiet.
	quietFailures bool
	// now is the time age conditions compare with. It is zero for mail that
	// just arrived, which they never hold for.
	now time.Time
	// aged makes this the daily check of rules on age, which looks for mail
	// that is old enough (mailrules.Rule.MatchAged).
	aged bool
	// applied counts what each rule changed, by ID, when it is set.
	applied map[string]int
	// actions are the actions this run queued changes under, one per rule
	// and kind of action, so a rule's changes in one run stay together.
	actions map[string]MailAction
}

// mailRuleActionKinds are the mail actions that rule actions queue changes
// as.
var mailRuleActionKinds = map[string]string{
	models.MailRuleActionMove:            MailActionMove,
	models.MailRuleActionArchive:         MailActionArchive,
	models.MailRuleActionTrash:           MailActionDelete,
	models.MailRuleActionSpam:            MailActionSpam,
	models.MailRuleActionMarkRead:        MailActionMarkRead,
	models.MailRuleActionStar:            MailActionStar,
	models.MailRuleActionLabel:           MailActionLabelAdd,
	models.MailRuleActionSetFlagColor:    MailActionLabelAdd,
	models.MailRuleActionRemoveFlagColor: MailActionLabelRemove,
}

// ruleAction is the action a rule's action queues changes under in this run.
func (r *mailRuleRunner) ruleAction(ruleID, kind string) MailAction {
	key := ruleID + "\x00" + kind
	if action, ok := r.actions[key]; ok {
		return action
	}
	if r.actions == nil {
		r.actions = map[string]MailAction{}
	}
	action := MailAction{ID: uuid.NewString(), Kind: mailRuleActionKinds[kind], Source: MailActionSourceRule, RuleID: ruleID}
	r.actions[key] = action
	return action
}

type mailRuleFolder struct {
	id, name, role, remoteID string
	// shared is set on a folder of a shared mailbox.
	shared bool
}

// newMailRuleRunner prepares the owner's enabled rules for an account, or
// only the rules given. It is nil when no rule applies to the account.
func (db *DB) newMailRuleRunner(ctx context.Context, accountID string, only []models.MailRule) (*mailRuleRunner, error) {
	runner := &mailRuleRunner{db: db, accountID: accountID, retiredFlagLabels: map[string]bool{}}
	var deleting bool
	err := db.Read().QueryRowContext(ctx, `SELECT COALESCE(user_id, ''), provider, COALESCE(is_deleting, 0) FROM accounts WHERE id = ?`, accountID).
		Scan(&runner.owner, &runner.provider, &deleting)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (deleting || runner.owner == "")) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rules := only
	if rules == nil {
		rules, err = queryMailRules(ctx, db.Read(), `
			SELECT `+mailRuleColumns+` FROM mail_rules
			WHERE user_id = ? AND enabled = 1 AND `+mailRuleWatchesSQL("mail_rules", "?")+`
			ORDER BY sort_order, created_at, id`, runner.owner, accountID)
		if err != nil {
			return nil, err
		}
	}
	if len(rules) == 0 {
		return nil, nil
	}
	if err := runner.loadFolders(ctx); err != nil {
		return nil, err
	}
	for _, rule := range rules {
		// An imported rule that names a folder the import didn't find waits
		// for another to be chosen; it is turned off, and the list says why.
		if rule.MissingFolders() {
			continue
		}
		// A folder named by ID may have a new ID since, after being renamed
		// outside Gofer; its name finds it.
		for i := range rule.Conditions {
			if target := rule.Conditions[i].Folder; target != nil && target.FolderID != "" {
				if folder, ok := runner.findFolder(*target); ok {
					target.FolderID = folder.id
				}
			}
		}
		compiled, err := mailrules.Compile(rule)
		if err != nil {
			log.Printf("mail rules: skip rule %s of %s: %v", rule.ID, runner.owner, err)
			continue
		}
		if SupportsFlagColors(runner.provider) {
			for _, action := range compiled.Actions {
				if action.Kind != models.MailRuleActionLabel {
					continue
				}
				name := strings.ToLower(action.Label)
				if _, known := runner.retiredFlagLabels[name]; known {
					continue
				}
				retired, err := db.RetiredFlagLabelReference(ctx, runner.owner, accountID, action.Label, "", "")
				if err != nil {
					return nil, err
				}
				runner.retiredFlagLabels[name] = retired
			}
		}
		runner.rules = append(runner.rules, compiled)
	}
	if len(runner.rules) == 0 {
		return nil, nil
	}
	return runner, nil
}

func (r *mailRuleRunner) loadFolders(ctx context.Context) error {
	rows, err := r.db.Read().QueryContext(ctx, `
		SELECT id, name, role, COALESCE(remote_id, ''), shared_mailbox != '' FROM folders
		WHERE account_id = ? AND COALESCE(discovery_state, 'active') = 'active'`, r.accountID)
	if err != nil {
		return err
	}
	defer rows.Close()
	r.folders = map[string]mailRuleFolder{}
	for rows.Next() {
		var folder mailRuleFolder
		if err := rows.Scan(&folder.id, &folder.name, &folder.role, &folder.remoteID, &folder.shared); err != nil {
			return err
		}
		r.folders[folder.id] = folder
	}
	return rows.Err()
}

// findFolder finds the account's folder a target names: by role, by ID, or
// by the name the folder had when the rule was saved.
func (r *mailRuleRunner) findFolder(target models.MailRuleFolderTarget) (mailRuleFolder, bool) {
	if target.Role != "" {
		roles := []string{target.Role}
		if target.Role == "junk" {
			roles = append(roles, "spam")
		}
		for _, role := range roles {
			var found mailRuleFolder
			for _, folder := range r.folders {
				// Several folders can share a role; take the same one each time.
				if folder.role == role && (found.id == "" || folder.id < found.id) {
					found = folder
				}
			}
			if found.id != "" {
				return found, true
			}
		}
		return mailRuleFolder{}, false
	}
	if folder, ok := r.folders[target.FolderID]; ok {
		return folder, true
	}
	// The name only finds again a folder whose ID changed. A folder an
	// import didn't find has no ID, and its name is only shown: a folder of
	// the same name in this account is not the one the rule was written for.
	if target.FolderID != "" && target.Path != "" {
		for _, folder := range r.folders {
			if folder.remoteID == target.Path {
				return folder, true
			}
		}
	}
	return mailRuleFolder{}, false
}

// mailRuleMessage is a message as the rules see it, and what acting on it
// needs.
type mailRuleMessage struct {
	id           int64
	subject      string
	fromEmail    string
	normalizedID string
	// hasMessageID is false for a message Gofer had to make an ID up for,
	// which has another one in every account.
	hasMessageID bool
	dateSent     sqliteNullTime
	// date is when the message came, and thread its conversation.
	date       sqliteNullTime
	thread     string
	draft      bool
	isRead     bool
	isStarred  bool
	flagColors map[string]keywords.FlagColor
	// labels are the names of the message's labels, in lower case.
	labels map[string]bool
	facts  mailrules.Message
}

// loadMessage loads one message; it is nil when the account has no such
// message.
func (r *mailRuleRunner) loadMessage(ctx context.Context, messageID int64) (*mailRuleMessage, error) {
	messages, err := r.loadMessages(ctx, []int64{messageID})
	return messages[messageID], err
}

// loadMessages loads messages of the account by ID, leaving out those it
// doesn't have.
func (r *mailRuleRunner) loadMessages(ctx context.Context, messageIDs []int64) (map[int64]*mailRuleMessage, error) {
	messages := make(map[int64]*mailRuleMessage, len(messageIDs))
	if len(messageIDs) == 0 {
		return messages, nil
	}
	ids := make([]any, len(messageIDs))
	for i, id := range messageIDs {
		ids[i] = id
	}
	in := sqlPlaceholders(len(ids))
	// each runs a query and calls scan for its rows.
	each := func(query string, args []any, scan func(*sql.Rows) error) error {
		rows, err := r.db.Read().QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}

	err := each(`
		SELECT id, subject, from_name, from_email, list_id, message_id_normalized, date_sent,
			COALESCE(NULLIF(date_received, ''), NULLIF(date_sent, ''), created_at), COALESCE(thread_id, '')
		FROM messages WHERE account_id = ? AND id IN (`+in+`)`, append([]any{r.accountID}, ids...), func(rows *sql.Rows) error {
		m := &mailRuleMessage{labels: map[string]bool{}, flagColors: map[string]keywords.FlagColor{}}
		m.facts.SupportsFlagColor = SupportsFlagColors(r.provider)
		if err := rows.Scan(&m.id, &m.subject, &m.facts.FromName, &m.fromEmail, &m.facts.ListID, &m.normalizedID, &m.dateSent, &m.date, &m.thread); err != nil {
			return err
		}
		m.facts.FromEmail, m.facts.Subject = m.fromEmail, m.subject
		m.hasMessageID = m.normalizedID != "" && !strings.HasSuffix(m.normalizedID, "@sync.gofer")
		messages[m.id] = m
		return nil
	})
	if err != nil {
		return nil, err
	}

	err = each(`
		SELECT mfs.message_id, mfs.folder_id, mfs.is_read, mfs.is_starred, mfs.is_draft, `+flagColorSQL("mfs", "a.provider")+`
		FROM message_folder_state mfs JOIN accounts a ON a.id = ?
		WHERE mfs.message_id IN (`+in+`) AND mfs.is_deleted = 0
		ORDER BY mfs.message_id, mfs.folder_id`, append([]any{r.accountID}, ids...), func(rows *sql.Rows) error {
		var messageID int64
		var folderID string
		var read, starred, draft bool
		var color keywords.FlagColor
		if err := rows.Scan(&messageID, &folderID, &read, &starred, &draft, &color); err != nil {
			return err
		}
		m := messages[messageID]
		if m == nil {
			return nil
		}
		m.flagColors[folderID] = color
		m.isRead = m.isRead || read
		m.isStarred = m.isStarred || starred
		m.draft = m.draft || draft
		if folder, ok := r.folders[folderID]; ok {
			m.facts.Folders = append(m.facts.Folders, mailrules.Folder{ID: folder.id, Role: folder.role})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	err = each(`
		SELECT ml.message_id, lower(l.name) FROM message_labels ml JOIN labels l ON l.id = ml.label_id
		WHERE ml.message_id IN (`+in+`)`, ids, func(rows *sql.Rows) error {
		var messageID int64
		var name string
		if err := rows.Scan(&messageID, &name); err != nil {
			return err
		}
		if m := messages[messageID]; m != nil {
			m.labels[strings.TrimSpace(name)] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	err = each(`
		SELECT message_id, kind, name, email FROM message_recipients WHERE message_id IN (`+in+`) ORDER BY id`, ids, func(rows *sql.Rows) error {
		var messageID int64
		var kind string
		var address mailrules.Address
		if err := rows.Scan(&messageID, &kind, &address.Name, &address.Email); err != nil {
			return err
		}
		m := messages[messageID]
		switch {
		case m == nil:
		case kind == "to":
			m.facts.To = append(m.facts.To, address)
		case kind == "cc":
			m.facts.CC = append(m.facts.CC, address)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if !r.now.IsZero() && slices.ContainsFunc(r.rules, func(rule *mailrules.Rule) bool { return rule.HasAge() }) {
		if err := r.loadNewest(ctx, messages); err != nil {
			return nil, err
		}
	}
	return messages, nil
}

// matches reports whether a rule matches the message, as if it had arrived in
// arrival.
func (r *mailRuleRunner) matches(rule *mailrules.Rule, m *mailRuleMessage, arrival string) bool {
	m.facts.FlagColor = m.flagColors[r.flagColorFolder(m, arrival)]
	if r.aged {
		return rule.MatchAged(m.facts)
	}
	return rule.Match(m.facts)
}

// source is the folder a rule moves a message out of: its inbox copy, else
// the folder it arrived in, else any folder it shows in.
func (r *mailRuleRunner) source(m *mailRuleMessage, arrival string) string {
	for _, folder := range m.facts.Folders {
		if folder.Role == "inbox" {
			return folder.ID
		}
	}
	for _, folder := range m.facts.Folders {
		if folder.ID == arrival {
			return folder.ID
		}
	}
	if len(m.facts.Folders) > 0 {
		return m.facts.Folders[0].ID
	}
	return ""
}

// run applies the rules to one message and records what each one that
// matched did. Only a failure to read or record stops it; a failed action
// is recorded and the rest go on.
func (r *mailRuleRunner) run(ctx context.Context, messageID int64, arrival, trigger string) (MailRuleOutcome, error) {
	outcome := newMailRuleOutcome()
	m, err := r.loadMessage(ctx, messageID)
	if err != nil || m == nil || m.draft || len(m.facts.Folders) == 0 {
		return outcome, err
	}
	moved := ""
	for _, rule := range r.rules {
		if r.aged {
			arrival = r.agedArrival(rule, m)
		}
		if !r.matches(rule, m, arrival) {
			continue
		}
		// The daily check finds the same mail again every day; what needs
		// nothing isn't recorded.
		if r.aged && !r.wouldChange(rule, m, arrival) {
			if rule.StopProcessing {
				break
			}
			continue
		}
		done, skipped, failures := []mailrules.Note{}, []mailrules.Note{}, []mailrules.Note{}
		// Flags, labels and copies go first, while the message is still
		// where it arrived; a move carries flags and labels along.
		for _, action := range orderedMailRuleActions(rule.Actions) {
			if mailrules.MovesMessage(action.Kind) && moved != "" {
				skipped = append(skipped, mailrules.NewNote("already_moved_by", "rule", moved))
				continue
			}
			note, err := r.apply(withMailAction(ctx, r.ruleAction(rule.ID, action.Kind)), m, arrival, action, outcome)
			if ctx.Err() != nil {
				return outcome, ctx.Err()
			}
			switch {
			case errors.Is(err, errMailRuleSkip):
				skipped = append(skipped, note)
			case err != nil:
				failures = append(failures, mailrules.Failed(note, err))
			default:
				if note.Key != "" {
					done = append(done, note)
				}
				if mailrules.MovesMessage(action.Kind) {
					moved = rule.Name
				}
			}
		}
		status := models.MailRuleRunApplied
		if len(failures) > 0 {
			status = models.MailRuleRunFailed
		} else if len(done) == 0 {
			status = models.MailRuleRunSkipped
		}
		detail := mailrules.EncodeNotes(append(append(failures, done...), skipped...)...)
		if status == models.MailRuleRunFailed {
			r.failed++
		}
		if status == models.MailRuleRunApplied && r.applied != nil {
			r.applied[rule.ID]++
		}
		if !r.quiet || (status == models.MailRuleRunFailed && !r.quietFailures) {
			if err := recordMailRuleRun(ctx, r.db.Write(), r.owner, models.MailRuleRun{
				RuleID: rule.ID, RuleName: rule.Name, AccountID: r.accountID, MessageID: m.id,
				Subject: m.subject, FromEmail: m.fromEmail, Trigger: trigger, Status: status, Detail: detail,
			}); err != nil {
				return outcome, err
			}
			r.recorded = true
		}
		if rule.StopProcessing {
			break
		}
		// Later rules see the message where this one left it.
		if refreshed, err := r.loadMessage(ctx, messageID); err != nil {
			return outcome, err
		} else if refreshed == nil || len(refreshed.facts.Folders) == 0 {
			break
		} else {
			m = refreshed
		}
	}
	return outcome, nil
}

func (r *mailRuleRunner) flagColorFolder(m *mailRuleMessage, arrival string) string {
	if _, ok := m.flagColors[arrival]; ok {
		return arrival
	}
	return r.source(m, arrival)
}

func orderedMailRuleActions(actions []models.MailRuleAction) []models.MailRuleAction {
	ordered := make([]models.MailRuleAction, 0, len(actions))
	for _, action := range actions {
		if !mailrules.MovesMessage(action.Kind) {
			ordered = append(ordered, action)
		}
	}
	for _, action := range actions {
		if mailrules.MovesMessage(action.Kind) {
			ordered = append(ordered, action)
		}
	}
	return ordered
}

// errMailRuleSkip means an action had nothing to do, or nowhere to do it.
var errMailRuleSkip = errors.New("skipped")

// apply does one action and says what it did, in words for the activity.
func (r *mailRuleRunner) apply(ctx context.Context, m *mailRuleMessage, arrival string, action models.MailRuleAction, outcome MailRuleOutcome) (mailrules.Note, error) {
	if note, needless := r.needless(m, arrival, action); needless {
		return note, errMailRuleSkip
	}
	switch action.Kind {
	case models.MailRuleActionMarkRead:
		if err := r.db.SetMessagesReadAndQueueForUser(ctx, []int64{m.id}, true, r.owner); err != nil {
			return mailrules.NewNote("mark_read"), err
		}
		m.isRead = true
		outcome.Read[m.normalizedID] = true
		r.touch(m, outcome)
		return mailrules.NewNote("marked_read"), nil
	case models.MailRuleActionStar:
		if err := r.db.SetMessagesStarredAndQueueForUser(ctx, []int64{m.id}, true, r.owner); err != nil {
			return mailrules.NewNote("star"), err
		}
		m.isStarred = true
		r.touch(m, outcome)
		return mailrules.NewNote("starred"), nil
	case models.MailRuleActionLabel:
		info, err := r.mutationInfo(ctx, m, r.source(m, arrival))
		if err != nil {
			return mailrules.NewNote("add_label", "label", action.Label), err
		}
		if err := r.db.QueueUserLabels(ctx, r.owner, []ThreadMessageMutationInfo{info}, action.Label, LabelMutationAdd); err != nil {
			return mailrules.NewNote("add_label", "label", action.Label), err
		}
		m.labels[strings.ToLower(strings.TrimSpace(action.Label))] = true
		r.touch(m, outcome)
		return mailrules.NewNote("labeled", "label", action.Label), nil
	case models.MailRuleActionSetFlagColor, models.MailRuleActionRemoveFlagColor:
		folder := r.flagColorFolder(m, arrival)
		color := keywords.ParseFlagColor(action.FlagColor)
		info, err := r.mutationInfo(ctx, m, folder)
		note := mailrules.NewNote("flag_color_set")
		add := action.Kind == models.MailRuleActionSetFlagColor
		if !add {
			note = mailrules.NewNote("flag_color_removed")
		}
		if err != nil {
			return note, err
		}
		if err := r.db.SetMessageFlagColorForUser(ctx, r.owner, []ThreadMessageMutationInfo{info}, color, add); err != nil {
			return note, err
		}
		refreshed, err := r.loadMessage(ctx, m.id)
		if err != nil {
			return note, err
		}
		if refreshed != nil {
			m.flagColors, m.isStarred = refreshed.flagColors, refreshed.isStarred
		}
		r.touch(m, outcome)
		return note, nil
	}

	if target := moveTarget(action); r.otherAccount(target) {
		return r.queueTransfer(ctx, m, arrival, action, target)
	}
	verb := mailrules.NewNote(map[string]string{
		models.MailRuleActionMove:    "move",
		models.MailRuleActionArchive: "archive",
		models.MailRuleActionTrash:   "trash",
		models.MailRuleActionSpam:    "spam",
	}[action.Kind])
	destination, _ := r.findFolder(moveTarget(action))
	source := r.source(m, arrival)
	if action.Kind == models.MailRuleActionSpam && (r.provider == "imap" || r.provider == providers.ProviderJMAP) {
		// Spam on IMAP and JMAP also teaches the server's filter, as when
		// the owner marks mail as spam.
		info, err := r.mutationInfo(ctx, m, source)
		if err != nil {
			return verb, err
		}
		if err := r.db.QueueUserIMAPSpam(ctx, r.owner, []ThreadMessageMutationInfo{info}, destination.id, true); err != nil {
			return verb, err
		}
	} else if err := r.db.MoveMessagesAndQueueForUser(ctx, []int64{m.id}, source, destination.id, r.owner); err != nil {
		return verb, err
	}
	outcome.Moved[m.normalizedID] = true
	outcome.Folders[destination.id] = true
	r.touch(m, outcome)
	switch action.Kind {
	case models.MailRuleActionTrash:
		return mailrules.NewNote("moved_trash"), nil
	case models.MailRuleActionSpam:
		return mailrules.NewNote("marked_spam"), nil
	case models.MailRuleActionArchive:
		return mailrules.NewNote("archived"), nil
	}
	return mailrules.NewNote("moved_to", "folder", destination.name, "role", destination.role), nil
}

// moveTarget is the folder an action moves or copies mail to.
func moveTarget(action models.MailRuleAction) models.MailRuleFolderTarget {
	switch action.Kind {
	case models.MailRuleActionMove, models.MailRuleActionCopy:
		if action.Folder != nil {
			return *action.Folder
		}
	case models.MailRuleActionArchive:
		return models.MailRuleFolderTarget{Role: "archive"}
	case models.MailRuleActionTrash:
		return models.MailRuleFolderTarget{Role: "trash"}
	case models.MailRuleActionSpam:
		return models.MailRuleFolderTarget{Role: "junk"}
	}
	return models.MailRuleFolderTarget{}
}

// MailRuleDestinations returns the folders each of a user's rules moves or
// copies mail into, by rule ID, so the rules list can show those of one
// folder. They are the folders a rule finds when it runs on each account it
// is for: Archive, Trash, Spam and a move to a folder every account has are
// that folder of each of those accounts, and a move to one folder is that
// folder, found by its saved name if its ID changed, in another account too.
// A copy counts for accounts other than its folder's, whose own mail it
// doesn't copy. Rules turned off count as well. A rule that puts mail in no
// folder, or whose folders are gone, has none.
func (db *DB) MailRuleDestinations(ctx context.Context, userID string, rules []models.MailRule) (map[string][]string, error) {
	destinations := map[string][]string{}
	var moving []models.MailRule
	for _, rule := range rules {
		if slices.ContainsFunc(rule.Actions, func(action models.MailRuleAction) bool { return mailrules.PutsMessage(action.Kind) }) {
			moving = append(moving, rule)
		}
	}
	if len(moving) == 0 {
		return destinations, nil
	}
	// Rules run on the accounts mail arrives in: not Local folders, nor
	// accounts with only contacts and calendars.
	rows, err := db.Read().QueryContext(ctx, `
		SELECT id, provider FROM accounts
		WHERE user_id = ? AND COALESCE(is_deleting, 0) = 0 AND provider NOT IN (?, ?)
		ORDER BY id`, userID, providers.ProviderLocal, providers.ProviderDAV)
	if err != nil {
		return nil, fmt.Errorf("accounts: %w", err)
	}
	var runners []*mailRuleRunner
	for rows.Next() {
		runner := &mailRuleRunner{db: db, owner: userID}
		if err := rows.Scan(&runner.accountID, &runner.provider); err != nil {
			rows.Close()
			return nil, fmt.Errorf("accounts: %w", err)
		}
		runners = append(runners, runner)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("accounts: %w", err)
	}
	// Another account's folder is the same whichever account the mail
	// comes from, so each is looked up once.
	others := map[models.MailRuleFolderTarget]string{}
	for _, runner := range runners {
		if err := runner.loadFolders(ctx); err != nil {
			return nil, fmt.Errorf("folders of %s: %w", runner.accountID, err)
		}
		for _, rule := range moving {
			if !rule.WatchesAccount(runner.accountID) {
				continue
			}
			for _, action := range rule.Actions {
				if !mailrules.PutsMessage(action.Kind) {
					continue
				}
				target := moveTarget(action)
				id := ""
				if action.Kind == models.MailRuleActionCopy && !runner.otherAccount(target) {
					continue
				}
				if runner.otherAccount(target) {
					found, seen := others[target]
					if !seen {
						folder, _, err := runner.otherFolder(ctx, target)
						if err != nil && !errors.Is(err, sql.ErrNoRows) {
							return nil, fmt.Errorf("folder of rule %s: %w", rule.ID, err)
						}
						found = folder.id
						others[target] = found
					}
					id = found
				} else if folder, ok := runner.findFolder(target); ok {
					id = folder.id
				}
				if id != "" && !slices.Contains(destinations[rule.ID], id) {
					destinations[rule.ID] = append(destinations[rule.ID], id)
				}
			}
		}
	}
	return destinations, nil
}

// needless reports whether an action would leave the message as it is, and
// says why.
func (r *mailRuleRunner) needless(m *mailRuleMessage, arrival string, action models.MailRuleAction) (mailrules.Note, bool) {
	switch action.Kind {
	case models.MailRuleActionMarkRead:
		return mailrules.NewNote("already_read"), m.isRead
	case models.MailRuleActionStar:
		return mailrules.NewNote("already_starred"), m.isStarred
	case models.MailRuleActionLabel:
		name := strings.ToLower(strings.TrimSpace(action.Label))
		if r.retiredFlagLabels[name] {
			return mailrules.NewNote("retired_flag_label", "label", action.Label), true
		}
		return mailrules.NewNote("already_labeled", "label", action.Label), m.labels[name]
	case models.MailRuleActionSetFlagColor, models.MailRuleActionRemoveFlagColor:
		if !SupportsFlagColors(r.provider) {
			return mailrules.NewNote("flag_color_unsupported"), true
		}
		same := m.flagColors[r.flagColorFolder(m, arrival)] == keywords.ParseFlagColor(action.FlagColor)
		return mailrules.NewNote("flag_color_unchanged"), same == (action.Kind == models.MailRuleActionSetFlagColor)
	case models.MailRuleActionMove, models.MailRuleActionArchive, models.MailRuleActionTrash, models.MailRuleActionSpam, models.MailRuleActionCopy:
	default:
		return mailrules.NewNote("unknown_action", "action", action.Kind), true
	}
	target := moveTarget(action)
	if r.otherAccount(target) {
		return r.transferNeedless(m, arrival, action.Kind, target)
	}
	if action.Kind == models.MailRuleActionCopy {
		return mailrules.NewNote("copy_own_account"), true
	}
	destination, ok := r.findFolder(target)
	if !ok {
		if target.Path == "" {
			switch target.Role {
			case "archive", "trash", "junk", "inbox":
				return mailrules.NewNote("no_folder_" + target.Role), true
			}
			return mailrules.NewNote("no_folder"), true
		}
		return mailrules.NewNote("folder_gone", "folder", target.Path), true
	}
	source := r.source(m, arrival)
	for _, folder := range m.facts.Folders {
		if folder.ID == destination.id && (source == destination.id || len(m.facts.Folders) == 1) {
			return mailrules.NewNote("already_in", "folder", destination.name, "role", destination.role), true
		}
	}
	return mailrules.NewNote("in_no_folder"), source == ""
}

func (r *mailRuleRunner) touch(m *mailRuleMessage, outcome MailRuleOutcome) {
	for _, folder := range m.facts.Folders {
		outcome.Folders[folder.ID] = true
	}
}

func (r *mailRuleRunner) mutationInfo(ctx context.Context, m *mailRuleMessage, folderID string) (ThreadMessageMutationInfo, error) {
	info, err := r.db.GetMessageMutationInfoForFolderForUser(ctx, m.id, folderID, r.owner)
	if err != nil {
		return ThreadMessageMutationInfo{}, err
	}
	if info == nil {
		return ThreadMessageMutationInfo{}, sql.ErrNoRows
	}
	return ThreadMessageMutationInfo{MessageID: m.id, MessageMutationInfo: *info, IsRead: m.isRead, IsStarred: m.isStarred}, nil
}
