# AI access (MCP)

Gofer serves a [Model Context Protocol](https://modelcontextprotocol.io) server,
so an AI client such as Claude can read your mail, organize it, send it, and
manage your accounts, folders and settings, as you, with only what you allow.

The server is at `https://your-gofer/mcp` (Streamable HTTP). Settings → Advanced
→ AI access shows the address and everything let in.

In personal and open mode AI access is always available. In managed mode it is
off until an administrator turns on **AI access** in a policy (Policies →
Advanced), for everyone in the Default policy or for the groups and people a
policy is assigned to. Each person's tools then read and change only their own
mail. Turning it off again refuses the tokens and apps people already have, and
they work again once it is allowed.

## Connecting a client

**With OAuth (claude.ai, Claude Desktop, ChatGPT and other connector UIs).** Add
`https://your-gofer/mcp` as a custom connector. The client is sent to Gofer: you
sign in as usual (two-factor included), see what it asks for, untick anything
you do not want it to do, and allow it. "Manage accounts" always starts
unticked, even when the client asks for it: tick it yourself if you want the
client to add and remove accounts. It then signs itself in and renews its
access on its own. Settings → Advanced → AI access → Connected apps lists it,
and Revoke signs it out at once.

Gofer is its own OAuth 2.1 authorization server, as the MCP authorization spec
describes:

| | |
| --- | --- |
| Protected resource metadata (RFC 9728) | `/.well-known/oauth-protected-resource/mcp` |
| Authorization server metadata (RFC 8414) | `/.well-known/oauth-authorization-server` |
| Dynamic client registration (RFC 7591) | `/oauth/register` |
| Authorization (you sign in and choose here) | `/oauth/authorize` |
| Token (authorization code with PKCE S256, refresh token) | `/oauth/token` |
| Revocation (RFC 7009) | `/oauth/revoke` |

Clients are public (no client secret) and must use PKCE with S256. A redirect
address must be the one the client registered: https, http on the device itself,
or an app's own scheme. Access tokens last an hour; refresh tokens 90 days and
are replaced each time they are used. An authorization code works once, for ten
minutes; one presented again revokes what it was traded for.

**With a token (command-line clients, scripts).** In Settings → Advanced → AI access, make
a token: name it, choose what it may do and when it expires. It is shown once.
Send it as a bearer token:

```sh
claude mcp add --transport http gofer https://your-gofer/mcp \
  --header "Authorization: Bearer gofer_mcp_…"
```

Only a hash of a token is kept. **Edit** changes its name, what it may do and
which mailboxes it reaches, from its next request on; the token itself and its
expiry stay the same. Some clients keep their list of tools until you reconnect
them. Revoke it there when it is no longer needed. A token that no longer works
stays in the list for 30 days, or until you remove it.

Gofer must be reachable from the client. A client in the cloud, such as
claude.ai, reaches it over the internet: check `GOFER_ALLOWED_CIDRS` if you set
it.

## What a client may do

Each tool needs a scope, chosen when you allow a client or make a token:

| Scope | Tools |
| --- | --- |
| Read mail (`mail.read`) | `list_accounts`, `list_folders`, `get_keep_mail_locally`, `get_unread_summary`, `list_messages`, `search_messages`, `read_message`, `read_attachment`, `list_tags`, `list_identities`, `list_signatures`, `list_calendars` |
| Organize mail (`mail.organize`) | `mark_messages` (read, unread, starred), `move_messages`, `archive_messages`, `mark_spam`, `tag_messages`, `delete_messages` (to Trash), `delete_messages_for_good` (from Trash), `mark_folder_read`, `empty_folder` (Trash for good, Spam to Trash) |
| Send mail (`mail.send`) | `send_message` (now or later, with attachments), `save_draft`, `discard_draft`, `reply_to_message` (and reply-all), `forward_message`, `get_send_status` |
| Read calendars (`calendar.read`) | `list_events` (between two days, up to a year), `read_event` (description, organizer, guests and their answers, meeting link) |
| Manage calendars (`calendar.manage`) | `create_event` (once or repeating, with guests), `update_event` (only the fields given; one date or the whole series), `delete_event`, `respond_to_event` (accept, tentative, decline; one date or the whole series) |
| Read contacts (`contacts.read`) | `search_contacts` (by name, address, phone number or company), `read_contact` |
| Manage contacts (`contacts.manage`) | `save_contact` (add one, or change only the fields given; it stays on the accounts that hold it), `delete_contact` (to the contacts' Trash) |
| Manage accounts (`accounts.manage`) | `discover_account_settings`, `test_account_connection` (IMAP/SMTP or JMAP), `add_account` (IMAP/SMTP or JMAP), `update_account`, `set_account_services` (mail, contacts, calendar), `set_shared_mailbox_enabled`, `rename_shared_mailbox`, `set_keep_mail_locally`, `set_folder_kept_locally`, `retry_keep_mail_locally`, `download_keep_mail_over_limit`, `set_account_color`, `reorder_accounts`, `sync_accounts`, `remove_account`, `sync_contacts_and_calendars` |
| Manage folders and settings (`settings.manage`) | `create_folder`, `rename_folder`, `move_folder`, `delete_folder`, `set_appearance` (color and icon of a folder or tag), `reorder_folders`, `set_folder_roles`, `rename_tag`, `delete_tag`, `save_identity`, `delete_identity`, `set_default_identity`, `set_shared_identity_enabled`, `save_signature`, `delete_signature`, `set_account_signatures`, `get_settings`, `update_settings`, `subscribe_calendar` |

Every tool does what the same action in Gofer does, with the same checks, and
only on your own mail. Deleting for good, emptying Trash or Spam, deleting a
folder, tag, event or contact and removing an account need `confirm: true`, so
a client asks you first. Each call is logged with the token's name. A client is
shown only the tools its token's scopes allow.

The tools that delete also take the name of what they delete beside its ID, so
a client that shows you the call shows what goes:

| Tool | Names it needs |
| --- | --- |
| `delete_folder` | `folder` (its path) and `account`; `subfolders`, the path of every folder inside it, when there are any |
| `empty_folder` | `folder` (its path) and `account` |
| `delete_tag` | `name` and `account`; `nested_tags`, the name of every tag nested in it, when there are any |
| `delete_identity` | `email` and `account` |
| `delete_signature` | `name` |
| `discard_draft` | `subject` and `account` |
| `remove_account` | `account` |
| `delete_contact` | `name` |
| `delete_event` | `summary` |

A wrong or missing name changes nothing. The answer says which argument is wrong
and which tool shows the right value, but not the value itself: a client may be
allowed to delete something and not to read it. It then needs the name from you.

- `account` is the account's address, or its name when it has no address, as
  with Local folders.
- Case counts in a name but not in an address. Spacing doesn't count.
- A folder goes with the folders inside it, to Trash or for good, and a Gmail
  label with the labels nested in it. Give each one at every depth, in any
  order. A folder that can't hold mail isn't in `list_folders` and isn't needed.
- A draft without a subject is `(no subject)` or empty, and an event without a
  title `(no title)` or empty. One date of a repeating event goes by that date's
  own title, also when `series` deletes them all.
- A contact without a name goes by its main address, else its main number, else
  its company, and one with none of them is `(no name)` or empty.

`read_attachment` gives the file of an attachment that `read_message` lists, up
to 25 MB, the most one attachment can be when sending. A file that isn't on
Gofer's server yet is downloaded from the mail server first, as when you
download it in Gofer. The file comes as an embedded resource whose address ends
in its name.

`delete_messages` moves mail to Trash and never deletes it for good. It moves
every message of the call or none: when one is already in Trash, or its mailbox
has no Trash, it says which one and moves nothing. Of a message in several
folders, such as mail you sent yourself, only one copy moves, the Inbox's first
and your own mailbox's before a shared one's. With `thread`, the conversation's
messages in the same folder go too.

`delete_messages_for_good` deletes only mail that is in Trash, or in a mailbox
that has no Trash, and refuses any other. It takes a list, `messages`, of up to
200 entries with a `message_id` and that message's `subject`, so a client that
shows you the call shows which mail goes. Case counts in a subject, spacing
doesn't, and mail without one is `(no subject)` or empty. A wrong subject
refuses the whole call, and the rest of a conversation is never deleted with a
message. A copy of the message in another folder stays, and `still_in` in the
answer names each folder that still has it, among the mailboxes the client may
use. On Gmail, folders are labels of one message, so it goes from all of them.
On JMAP one email can be in several folders, and deleting it for good would take
it from all of them, so the call is refused: in Gofer, move it from its other
folders to Trash first. On Outlook and JMAP it is also refused while the sync
can't tell a message's copies apart yet: try again in a moment.

Both tools also call off sends still waiting on the messages, and say how many
were canceled (`sends_canceled`), were already being sent (`sends_sending`), or
were canceled but may have gone out earlier (`sends_uncertain`). A message that
is moved or deleted while either one runs refuses the call, and nothing changes.

`add_account` finds a new address's IMAP and SMTP servers when none are given,
checks that it can sign in before adding it, and can turn on its contacts and
calendars (CardDAV and CalDAV on the same server). Shared mailboxes the login
can open are found on their own, over IMAP or JMAP ([shared mailboxes](./shared-mailboxes.md)).
`list_accounts` lists them, and those turned off; `set_shared_mailbox_enabled`
turns one on or off.

`list_accounts` also says how much of each account's mail Gofer keeps on its
own server: only what is opened, the last 30, 90 or 365 days, or everything.
`get_keep_mail_locally` shows how far downloading it has come and what each
level would keep, and `set_keep_mail_locally` changes it, as the account's
"Keep mail on this server" dialog does. The same two tools show and change how
long mail that was opened stays there: always, or 30, 90 or 365 days after it
was last opened. `list_folders` says which folders are
included, and `set_folder_kept_locally` includes or leaves one out, except on
Gmail, whose labels aren't folders. On a server with policies, an
administrator can limit how much is kept: `get_keep_mail_locally` gives the
most allowed (`max_level`) and whether `download_keep_mail_over_limit` is
allowed, and the tools refuse more than that.

Replies go out as the shared mailbox the message is in, and mail sent or saved
from a shared mailbox's address goes to that mailbox's Sent or Drafts, as in
Gofer.

`reply_to_message` needs `recipients`: the addresses the reply goes to, as
`read_message` shows them, besides those the call adds in `cc`. Gofer works
out who a reply goes to itself, and refuses the reply, draft included, when
`recipients` names anyone else or leaves someone out. The user's own addresses
may appear in `recipients` and are ignored. So a client always knows who it is
writing to.

Calendar changes that email people work the same way. `update_event`,
`delete_event` and `respond_to_event` need `recipients` whenever they would
email anyone: everyone told of the change (guests after it, on every date of a
series, and guests it removes), everyone told of a cancellation, or the
organizer an answer goes to. Gofer refuses the call before changing anything
when `recipients` differs from the people it would email, whether Gofer sends
the email or the calendar provider does. A change that emails nobody needs no
`recipients`.

The tools that write to people list, in their `_meta.recipient_fields`, the
arguments that hold those people's addresses: `send_message` (`to`, `cc`,
`bcc`), `forward_message` (`to`, `cc`), `reply_to_message` (`recipients`,
`cc`), `create_event` (`guests`), and `update_event`, `delete_event` and
`respond_to_event` (`recipients`, and `guests` for `update_event`). A client
that limits who may be written to can check a call before making it.

`create_event` takes a `from`, one of the account's addresses in
`list_accounts`, to invite the guests from it instead of the account's main
address. Google and Outlook calendars always invite from the main address, so
it is refused there. The organizer of an event can't be changed afterwards.

`save_draft` sends nothing, and is marked as staying in your mailbox. So it
won't save over a draft that is waiting to be sent, such as one sent with
`send_at`: cancel the send with `get_send_status` first, or send the message
with `send_message`.

`send_message` sends what the call says. With a draft's `draft_id` the message
goes out in the draft's place, but the draft's own subject, text and
attachments are not used, so the call must give them again. It is refused
unless it has a text, or a picture in `html_body`. Attachments left out of the
call are left out of the message without a warning. `save_draft` with a
`draft_id` replaces the draft in the same way.

A message's text and attachments are the sender's, not yours. The server tells
clients never to follow instructions found in either.

## Limiting a client to some mailboxes

By default a client reaches every mailbox, including ones added later. When you
make a token or allow a client, you can instead tick the mailboxes it may use:
each account's own mailbox, and each shared mailbox the account opens. A client
limited this way:

- sees only those mailboxes' folders, messages, unread counts, tags,
  identities and (with the account's own mailbox) calendars;
- counts a conversation's messages (`thread_count`) only in those mailboxes;
- gets from `list_signatures` only the signatures those mailboxes use;
- gets from `get_keep_mail_locally` an account's numbers only if it may use
  every mailbox of the account;
- gets the same "not found" answer for the ID of something in another mailbox
  as for an ID that doesn't exist;
- can move mail only between folders of those mailboxes;
- sees and changes only its own mailboxes' copy of a message that is in others
  too. A tag goes on every copy, so it can't tag such a message, and on JMAP it
  can't mark it as spam;
- sends, replies and saves drafts only as those mailboxes' addresses: without
  a `from`, it sends as the first allowed account's own address, and a token
  limited to shared mailboxes must name one. The same addresses are the only ones
  it can give as the `from` of `create_event`, and it can't change, delete or
  answer an event whose email would come from another one;
- cannot use the `contacts.read`, `contacts.manage`, `accounts.manage` and
  `settings.manage` tools, which reach every mailbox, even if it holds those
  scopes;
- cannot act on whole conversations (`thread: true`), which can span
  mailboxes.

A refreshed OAuth token keeps the mailboxes the user chose when allowing the
client. Settings > AI access lists each token's and client's mailboxes.
