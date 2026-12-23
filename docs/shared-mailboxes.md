# Shared mailboxes

Many mail servers let a person open mailboxes besides their own: a group's
mailbox, such as support@ or sales@, or a colleague's they were given access
to. Gofer shows each mailbox in the sidebar with its own folders and unread
counts. You can turn each one off separately.

For Microsoft 365, add the addresses you use as described below. Automatic
discovery works with any IMAP server that reports where
other people's mailboxes are in `NAMESPACE` (RFC 2342), and any JMAP server
that lists them as accounts of the login (RFC 8620, RFC 9670), which servers
with shared mailboxes do. Both have been checked against Stalwart.

## Microsoft 365 work or school accounts

Connect your own work or school account as **Outlook**, not as IMAP.
You do not need a password for the shared mailbox. Personal Microsoft
accounts cannot use this feature.

1. Open Settings → Accounts → ⋮ on your Outlook account and choose Shared
   mailboxes. Select **Allow shared mail** and sign in with the same account.
   This asks for the delegated Microsoft Graph permissions
   `Mail.ReadWrite.Shared` and `Mail.Send.Shared` for that account.
2. Open Shared mailboxes again. Enter the shared mailbox's address and select
   **Check and add**. Gofer checks access to its Inbox. Repeat for each
   address. Gofer does not search the directory.
3. To include these inboxes in Unified Inbox, turn on **Show shared mailboxes'
   mail in unified folders** under Settings → Advanced → Shared mailboxes.
   Each message shows its mailbox. Turning this off leaves the shared folders
   in the sidebar. The account's personal Inbox stays the same either way.

Your organization must give you access to the mailbox, typically **Full
Access**, and **Send As** to send from it. To create a From address
automatically, turn on **Add a From address for each shared mailbox** in
Settings → Advanced → Shared mailboxes. The default is off. If you turn it
on later, the next account sync adds missing addresses for enabled,
verified mailboxes. A mailbox with a sync warning waits for a successful
full check. You can also add an identity yourself. Gofer keeps existing
identities, your edits and your default From address. It remembers when
you delete an address for a shared mailbox and leaves it out on later syncs.
Checking access to the Inbox sends no mail. If Microsoft refuses a send,
Gofer shows an error and never retries it as you. Your personal
Outlook mailbox keeps its normal sending method. A shared mailbox always
sends through Outlook, even when you have allowed SMTP for your own mail.

An ordinary reconnect keeps your existing choice. Choose **Sign in again
for personal mail only** in Shared mailboxes to stop requesting shared
permissions, including when your organization has withdrawn them. In that
case an ordinary reconnect is refused, and Gofer points you to this option.
Completing that sign-in turns off shared access in Gofer. A new account
does not request shared mail access. Gofer uses your sign-in
and delegated permissions only. It cannot grant access to a mailbox or
change your organization's sending permissions. Microsoft grants these
permissions to the app for the signed-in user, not for just the address
you type. Turning off a mailbox in Gofer stops syncing it and hides it;
it does not revoke consent in Microsoft 365. **Remove from Gofer** also
takes the mailbox out of this list. It keeps a local record to prevent
queued mail from using your personal address. Neither action deletes
messages or folders at Microsoft. To restore it, check and add it again.

If your organization requires approval, ask your administrator about
the two delegated permissions above. If **Check and add** fails, check
the address and your access to its Inbox. If you can read but not send,
check **Send As** separately. You do not need to enable SMTP AUTH for
shared mail. See Microsoft's guidance on [shared folders](https://learn.microsoft.com/en-us/graph/outlook-share-messages-folders)
and [sending from another mailbox](https://learn.microsoft.com/en-us/graph/outlook-send-mail-from-other-user).

After the first import, Gofer checks each enabled shared Inbox for changes
while you have Gofer open. With the default active checks, expect about
30 seconds between checks, plus scheduling and network time. A quiet
Inbox costs one request to Outlook per check, about two per minute. A change
also needs the Inbox details and sometimes more pages or message details.
The active checks follow the same server settings as personal Outlook
Inbox checks. Notifications for your personal mailbox cover only that mailbox.
Each Inbox gets its share of a check's time, so an Inbox with a lot of new
mail doesn't hold up the others: what doesn't fit waits for that mailbox's
next full sync.

Shared Inboxes aren't watched with IMAP IDLE and don't appear in the
account's real-time folder choices.

The full folder list and other folders are due every five minutes, at
the next account sync after that time. Personal notifications and quick
Inbox checks do not advance this deadline. When active checks are off,
mail waits for that sync. A request to wait longer applies only to the
affected mailbox. After a profile import, Gofer
verifies each enabled address and its Inbox before allowing it to send.
Disabled entries stay off.

Categories use the mailbox’s own colors when Microsoft makes them available
with the permissions already granted. Otherwise Gofer keeps its last known
colors or uses its usual label colors. No additional permission is requested.

If part of a sync fails, **Mail may be out of date** appears under the
affected mailbox in the sidebar and in **Shared mailboxes**. Check the
dialog if the first sync has not loaded any folders yet. Gofer keeps the
folders it already knows about when it cannot finish listing them. The
last synced mail stays available, including in unified folders if enabled.
Gofer retries automatically and clears the warning after a complete sync
of that mailbox. A temporary outage can delay the next attempt if Microsoft
asks Gofer to wait.

If the account loses shared mail consent, the last synced messages stay
visible with a warning. Gofer stops polling the shared mailboxes and
disables their senders. Choose **Allow shared mail** again for the same
account. A successful sync clears the warning and restores the sender.
Upgrading Gofer does not turn on shared mail, even if Microsoft previously
granted the app these permissions.

If a subfolder disappears or Microsoft denies access to an optional folder
such as Archive, Gofer checks the shared Inbox again. If it can confirm
that this is the same Inbox you already use, new mail and unread counts
keep updating there and in Unified Inbox if enabled. Other folders wait
until Gofer can finish listing them. The warning stays visible until the
whole mailbox syncs successfully.

A missing subfolder or an inaccessible Archive does not disable the sender.
It doesn't keep a new or imported mailbox from being confirmed either: once
its Inbox checks out, its address can send, and its mail follows at the
latest when Gofer can list all of its folders.
If Microsoft denies access to the mailbox itself or its Inbox, Gofer hides
that mailbox, disables its sender and continues checking the others.
Gofer checks again on the next poll. Access returns automatically if that
check succeeds. After a second denial, add the address again once access
has been restored.

Replies from Unified Inbox start with the original mailbox's address.
If its identity is unavailable, choose a From address before saving or
sending. Gofer never silently sends a shared reply as you. Outlook saves
the draft and sent copy in the chosen mailbox’s Drafts and Sent Items.
Choosing another From in the same Outlook account saves the draft and
its attachments in the chosen mailbox. A scheduled draft keeps its delivery
time. Opening **Custom From** leaves the scheduled sender unchanged until
you enter a valid address and save it. A temporary refusal leaves your
changes in the editor. Wait for Outlook to finish syncing, then try again.

A copy in a mailbox you have turned off stays there. With one database for
all users, Gofer only requests removal when it can verify the original
Outlook draft and its revision. It uses a strong HTTP entity tag to make
the request conditional. A missing or weak tag leaves the copy in Outlook.
Temporary failures can be retried for up to a week. Reply headers still
refer to the original message when you switch.

Messages and folders can move only within one Outlook mailbox. You can
import mail or transfer copies from another account into a shared folder.

### Checking updates on Microsoft 365

The following checks still need a work or school tenant. Try both storage
modes. Add a mailbox with automatic From addresses off, turn them on,
sync, and check that deleting that address keeps it gone after another
sync. Confirm the personal default stays the same.

Time delivery to two shared Inboxes with Gofer open. Check the unread counts
in each Inbox and Unified Inbox, including after marking a message read
elsewhere. Reconnect, turn off one mailbox and withdraw access to it.
Check that personal mail and the other shared Inbox keep updating.

### Upgrading and rolling back

Schema 173 adds one column, `messages.graph_mailbox`, and rebuilds the
unique index on the account and Internet Message-ID to include that column.
It is empty for all mail outside shared Outlook mailboxes. Copies in
separate mailboxes can now keep the same original Message-ID without
sharing read status, threads or attachments. Allow time and disk space
for SQLite to rebuild the index on large stores.

If you tried an earlier shared Outlook build with schema 171 or 172,
start this version before switching to per-user storage. It keeps mailbox
assignments and rule history, adds support for daily rule checks and
records when mail was opened if the earlier build did not track it.

Back up the complete data directory before upgrading, including the system
database, each user store and message files. Versions using schema 172 or
earlier cannot open an upgraded store. To roll back, restore a consistent
pre-upgrade backup with the older version. Lowering the schema number
cannot restore the old uniqueness rule. Local changes since the backup
will be lost, and restoring an old queue may bring back already delivered
messages. Check pending deliveries before resuming mail.

## How IMAP shared mailboxes are found

Each time an account's folders sync, Gofer reads the server's `NAMESPACE`
answer. The "other users" and "shared" namespaces it reports are where other
people's mailboxes are. Stalwart, for one, answers:

```
* NAMESPACE (("" "/")) (("Shared Folders" "/")) NIL
```

and lists a group's mailbox below it:

```
* LIST (\NoSelect) "/" "Shared Folders/support@example.com"
* LIST () "/" "Shared Folders/support@example.com/INBOX"
* LIST (\Sent) "/" "Shared Folders/support@example.com/Sent Items"
* LIST (\Drafts) "/" "Shared Folders/support@example.com/Drafts"
```

A folder is in a shared mailbox when its name starts with one of those
namespaces and the next level names the mailbox's owner:

- In the "other users" namespace the owner may be an address, as on Stalwart,
  or a user name, as on Cyrus (`Other Users.support`) and some Dovecot setups.
- In a "shared" namespace, where public folders also live, only an address
  names a mailbox.

Only the server's namespaces decide: a personal folder named after an address
is never taken for a shared mailbox, and no folder name is assumed. A
namespace prefix is matched exactly, as the server names it, so a personal
folder "Shared" is not Dovecot's "shared" namespace.

The owner's own folder (`Other Users.support`, `user.bob`) is the mailbox's
Inbox when the server lets it be opened, as Cyrus does, unless an `INBOX`
inside it is; otherwise, as on Stalwart, it only holds the mailbox's folders.

Within a shared mailbox, each folder's role (Inbox, Sent, Drafts, Junk, Trash,
Archive) comes from its `SPECIAL-USE` attribute (RFC 6154), or else from its
name; there "Deleted Items" and "Junk Mail" are also Trash and Spam, as group
mailboxes often name them. Those two names are not read as roles for the
account's own folders. The role is kept for that mailbox only: the account's own Sent, Drafts
and Trash are always its own folders, never a shared mailbox's.

Gofer asks the server nothing more for this; it uses the folder listing the
sync already reads. A shared mailbox no longer listed is marked removed only
after a listing the server fully answered, so a dropped connection never puts
one aside.

## Over JMAP

A JMAP server lists, in the session of a login, each mailbox shared with it as
one more account, not personal to the login. Stalwart lists a group's mailbox
by its address:

```json
"accounts": {
  "y": {"name": "person@example.com", "isPersonal": true, ...},
  "z": {"name": "support@example.com", "isPersonal": false,
        "accountCapabilities": {"urn:ietf:params:jmap:mail": {}, "urn:ietf:params:jmap:submission": {}, ...}}
}
```

Each such account with mail, named by an address, is a shared mailbox of the
Gofer account. Its mailboxes become its folders, each with its role (`inbox`,
`sent`, `drafts`, `junk`, `trash`, `archive`), synced from cursors of their
own, so one shared mailbox failing leaves the others and the login's own mail
alone. JMAP ids are unique only within an account, so what Gofer stores of a
shared one carries its account in front (`z:a1`).

Everything follows the account the mail is in: marking, moving and deleting
mail, its download, drafts, and folders made inside the shared mailbox. A
message sent from a shared mailbox's address is submitted in that mailbox's
own account, so the server stores it in that mailbox's Sent. Mail moved
between the login's own mailbox and a shared one is copied across
(`Email/copy`) and the original removed, or only taken out of the folder it
left when it is in others too, as a message the shared mailbox both sent and
received is. Push notifications for any of the accounts wake the sync.

The shared mailbox's calendars and address books are listed with the login's
own in the account's Calendar and Contacts settings; events and contacts saved
in them go to its account.

A JMAP server may also list the shared mailboxes' addresses among the login's
own identities. Gofer's From address for a shared mailbox takes their place,
so mail from that address is sent, and filed, as the shared mailbox.

## Choosing which to use

In Settings → Accounts, open the menu (⋮) of an IMAP, JMAP or Outlook
account and choose Shared mailboxes. You can rename each mailbox and turn
it on or off. IMAP and JMAP accounts also offer a new search. These choices
are available in personal, open and managed mode.

A shared mailbox turned off is not synced, its folders are hidden and its From
address is not offered. Mail is not sent from it, even from a draft written
while it was on. Its folders and identity are kept, so turning it back
on brings them back as they were. Nothing changes on the server.

## In the sidebar

Below the account's own folders, a "Shared mailboxes" entry holds one entry per
shared mailbox, with its name, its address and its unread mail (Sent, Drafts,
Spam and Trash are not counted). Each folder inside shows by its role, such as
Sent for a server folder called "Sent Items"; the server's folder names are
never changed. Both levels fold, and remember whether they were folded.

## Sending as a shared mailbox

When "Add a From address for each shared mailbox" is on, Gofer adds a From
address (identity) to the account for each shared mailbox named by an address. It is named after the mailbox: `support@example.com`
becomes "Example Support" by default, or "Support", or your own text and
"Support" (Settings → Advanced → Shared mailboxes).

- IMAP accounts use the account's own SMTP sign-in. The server decides
  whether the account may send as the shared mailbox. Gofer stores no
  separate password for it.
- Gofer makes one identity per mailbox, however often the folders sync.
- An identity you made yourself for the same address is left alone, and none
  is added beside it. A name you changed is kept. One you delete is not made
  again. One you turn off stays off.
- When a mailbox is no longer shared with the account, its identity is put
  aside (not offered when writing) and comes back if the mailbox is shared
  again. It is never deleted.

For IMAP, when "Ask the server about a new From address" is on and an
identity is made, Gofer asks the SMTP server whether it accepts the
address as a sender, giving `MAIL FROM` and `RCPT TO` and then `RSET`, so
nothing is sent. The account's identities show the answer, including the
server's own message when it refuses. It signs in with the account's SMTP
credentials and runs within the sync. Only a permanent refusal (a 5xx reply)
counts as refused; a temporary one (4xx), or a server that can't be reached,
leaves the answer unknown. A real message the server refuses at
`MAIL FROM` updates it too. A refused identity is kept, so you can fix the
server's permissions and send again. Some servers only refuse once the message
itself is sent; for those, the first send tells.

## Replies, sent mail and drafts

- A reply, or reply-all, to a message in a shared mailbox's folder is sent
  from that mailbox by default. You can still choose another From.
- A message sent from a shared mailbox's address is filed in that mailbox's
  Sent folder, where its other members can see it.
- A draft from a shared mailbox's address is kept in that mailbox's Drafts.
  Changing its From can move it to another Drafts folder.

Gofer finds Sent and Drafts by their role. If the shared mailbox lacks the
required folder, Gofer cannot save a local copy there.

## Deleting, archiving and spam

Mail deleted, archived or marked as spam in a shared mailbox goes to that
mailbox's own Trash, Archive or Spam folder, found by its role. A shared
mailbox without that folder keeps the mail where it is and says so; the
account's own folder is never used instead, since that would take the mail
out of the shared mailbox. Deleting for good is still offered where there is
no Trash.

## Settings

Settings → Advanced → Shared mailboxes:

| Setting | Default |
| --- | --- |
| Add a From address for each shared mailbox | off |
| Name of a new From address | the server's name, or else one starting with the domain's name |
| Ask the server about a new From address | off |
| Put aside the From address of a mailbox no longer shared | on |
| Show each shared mailbox's address in the sidebar | on |
| Show shared mailboxes' mail in unified folders | off |

## Names

A shared mailbox is shown under the name the user gave it in the Shared
mailboxes dialog, or else the server's name for it, or else its address's local part
("Support"). A JMAP server's name is the shared account's own sender name,
which Stalwart takes from a group's description. Mail cards in unified
folders and the Folders dialog mark a shared mailbox's mail and folders with
that name.

A new From address takes the server's name too by default; it follows the
naming setting until the user renames it, and then keeps the user's name.

## Checking a server

`internal/mail/shared_mailboxes_live_test.go` checks the IMAP side against a
real server. It only reads over IMAP and never sends over SMTP. It runs only when
asked for:

```sh
GOFER_LIVE_IMAP_HOST=mail.example.com \
GOFER_LIVE_USER=person@example.com \
GOFER_LIVE_PASSWORD=... \
GOFER_LIVE_EXPECT_SHARED=support@example.com,sales@example.com \
go test -tags livemail -run Live -v ./internal/mail/
```

The file lists the other variables (ports, `starttls`, and an address the
account must not send as). The JMAP side is covered by tests against fake
servers only.
