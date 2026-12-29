# Signing in with a mail account

On a server with several users (managed mode), a person can sign in to Gofer
with the address and password of one of their mail accounts, besides their
Gofer username and password. An administrator chooses the account, or sets up
a new person with one, and people can choose their own when an administrator
has approved its mail server. It's off until then, and people keep all the
accounts they have.

## Turn it on

1. Open the person in the admin panel, then **Mailboxes**.
2. On the account, choose **Use to sign in**.
3. Check the server the password will be sent to, and confirm.

Gofer first tries the password it has saved for the account. If the mail
server refuses it, nothing changes.

Which administrators can do this depends on the account's mail server. When
it's the one approved for the address (see below), anyone who may reset how
people sign in can, such as help desk. For any other server they also have to
be allowed to change the security settings: whoever turns it on decides which
server gets the password of anyone who types that address.

The account has to be an IMAP or JMAP account with a username and a password.
Gmail and Outlook accounts, and JMAP accounts with an API token, can't be used.
Each person can have one such account, and an address can sign in only one
person.

To turn it off, choose **Stop using to sign in** in the same place. Devices
where the person signed in with it are signed out. If it was their only way to
sign in, give them a reset token.

The policy setting for sign-in methods has **Mail account** as one of the
ways, so you can also leave it out for a group.

### Let people turn it on themselves

Once the server of an address is approved (see below), a person with a mail
account there can choose it without an administrator:

1. In **Settings > Accounts**, open the account's three-dot menu.
2. Choose **Use to sign in**, check the server the password will be sent to,
   and confirm.

**Stop using to sign in** in the same menu turns it off again, unless it's
their only way to sign in. Both ask them to verify it's them if they haven't
in the last few minutes.

The menu doesn't offer it for an account on any other server, because an
address signs in only one person: without an approved server, anyone could
take someone else's address with a mail server of their own.

After an administrator turns it off, the person can turn it on again. To
prevent that, leave **Mail account** out of the sign-in methods in their
policy.

## Approve a mail server

**Security > Sign-in** has a card with the mail servers people sign in with,
one for each address domain. An administrator who can change the security
settings adds them there: the domain, the IMAP and SMTP servers or the JMAP
server, and whether the username is the whole address or the part before the @.
**Find settings** looks up what the domain publishes for mail programs. Check
what it finds before you save it.

A domain covers only itself, so `team.example.com` needs a server of its own
besides `example.com`.

Approving a server signs nobody in by itself, but lets people with a mail
account on it turn that on. With **Let new people join** it also lets in people
who don't have a Gofer yet (see below). It doesn't let anyone use a server their policy
refuses. Gofer doesn't save a server that no policy lets anyone use, and
says which setting is in the way.

An account counts as being on the approved server when the server, port and
encryption are the same, and its username is the one that belongs to the
address. Someone else's mailbox on the same server doesn't count.

### Set someone up with their mail account

Once a server is approved, you can invite people without sending them a link:

1. In **Users**, choose **Invite user**.
2. Set **How they join** to **Their mail account** and enter their address.
   The dialog shows which server will check the password.
3. Tell them where to sign in. They use the address and its password.

The first time they sign in, Gofer adds the mail account for them, with the
approved server's settings, and starts syncing it. Contacts and calendars
aren't added. They can add those, and more accounts, in their settings.

Until then the person shows as **Waiting for first sign-in**. That doesn't
expire. In their menu, **Change how they join** corrects the address or gives
them an invitation link instead, and **Revoke invitation** ends it.

Anyone who has the address's password can be the first to sign in, so check
the address before you send it. Their policies still count: when sign-in
methods leave out **Mail account**, or the allowed mail lists don't include the
address, the dialog says so. Administrators are always invited with a link,
since they have no mail in Gofer.

### Let new people join by themselves

With **Let new people join** on for an approved server, anyone with a mailbox
at its domain can use your Gofer without being invited. It's off by default,
because the mail server then decides who gets in.

The first time someone signs in with their address and mail password, Gofer
creates their profile and adds the mail account, as if you had set them up with
it. Their username is the part before the @, with a number when somebody has it
already, such as `alex2`. They don't need it to sign in. Mail goes out under
their address until they choose a name in their settings.

**Group for new people** puts everyone who joins this way in a group, so its
policies apply to them from the first connection on. A group that is chosen
here can't be deleted. Gofer doesn't save the server when the policies for new
people wouldn't let them sign in with it.

Some people are refused, with the same message as for a wrong password. The
activity in the admin panel says why:

- **Someone who already has the mailbox in Gofer**, also when they're disabled,
  doesn't get a second profile. Turn on **Use to sign in** for their account
  instead. Gofer looks through everyone's accounts for this, once for each new
  person. With 500 people that takes about a second on a fast disk. It gives up
  after 30 seconds, so with many thousands of people, or a slow disk, someone
  may not be able to join by themselves. You can still invite them with their
  mail account.
- **Addresses of people you deleted**, and of invitations you revoked, stay out.
  To let one back in, invite the person with **Their mail account**. People
  deleted before Gofer had this setting aren't covered: disable them instead of
  deleting them, or leave the switch off.
- **Addresses with a + in them**, such as `alex+news@example.com`, since they
  usually belong to a mailbox that has another address.

If your mail server takes the same password for another address of a mailbox (an
alias), someone could join twice with the same mail. Delete the extra person,
and that address stays out.

With the switch on, the mail server also hears the passwords of made-up
addresses at the domain. After several wrong ones Gofer stops asking about
addresses it doesn't know for a while, and people it knows can still sign in.
It makes allowing Gofer at the mail server (see the end of this page) more
important.

### Move to another mail server

1. Change the approved server of the domain. Nobody is signed out, and people
   keep signing in at the server their account is on.
2. Each person changes the server in their account's settings. They can go on
   signing in with it, also when it's their only way to sign in.

If you remove an approved server, people who already sign in with an account
on it still can. Anyone who moved their account to it but hasn't signed in
since needs it turned on again, and anyone still waiting for their first
sign-in can't sign in until the domain has an approved server again.

## What happens at sign-in

The person types the address and the mail password on the usual sign-in page.
Gofer asks the account's own mail server whether the password is right. It
uses only the server the account was turned on for, or the one approved for
the address. For an address it doesn't know it asks no server, unless new
people can join at that domain. When the account's server, port, encryption or username changes
to anything else, it no longer signs anyone in until an administrator turns it
on again, or the person does when that's the approved server for the address
the account has now.

- **A changed mail password** works right away. Gofer saves the new one for
  the account, so its mail keeps syncing. If sending uses a password of its
  own, that one stays.
- **Two-factor sign-in** still applies. With an authenticator app set up, the
  person types its code after the mail password.
- **While the mail server is down**, the mail password can't be checked. A
  passkey or a Gofer password still works.
- **Every refusal looks the same**, whether the address is unknown, the
  password is wrong or the server didn't answer. The person's activity in the
  admin panel says which it was.

Anyone who knows the mail password can open the person's whole Gofer profile,
with all of their accounts. Two-factor sign-in is a good idea here.

## Allow Gofer at the mail server

The mail server sees every attempt come from Gofer's address, whoever typed
the password. Gofer slows down repeated wrong passwords itself, but a tool
such as fail2ban on the mail server could still block Gofer, and with it the
mail of everyone who uses that server. Add Gofer's address to the ones it
ignores, for fail2ban with `ignoreip`.
