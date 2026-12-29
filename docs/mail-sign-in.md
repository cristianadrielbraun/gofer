# Signing in with a mail account

On a server with several users (managed mode), a person can sign in to Gofer
with the address and password of one of their mail accounts, besides their
Gofer username and password. An administrator chooses the account. It's off
until then, and people keep all the accounts they have.

## Turn it on

1. Open the person in the admin panel, then **Mailboxes**.
2. On the account, choose **Use to sign in**.
3. Check the server the password will be sent to, and confirm.

Gofer first tries the password it has saved for the account. If the mail
server refuses it, nothing changes.

It needs an administrator who may both reset how people sign in and change
the security settings. Whoever turns it on decides which server gets the
password of anyone who types that address, so it takes more than the right to
hand out reset tokens.

The account has to be an IMAP or JMAP account with a username and a password.
Gmail and Outlook accounts, and JMAP accounts with an API token, can't be used.
Each person can have one such account, and an address can sign in only one
person.

To turn it off, choose **Stop using to sign in** in the same place. Devices
where the person signed in with it are signed out. If it was their only way to
sign in, give them a reset token.

The policy setting for sign-in methods has **Mail account** as one of the
ways, so you can also leave it out for a group.

## What happens at sign-in

The person types the address and the mail password on the usual sign-in page.
Gofer asks the account's own mail server whether the password is right. It
uses only the server the account was turned on for: when the account's server,
port, encryption or username changes, it no longer signs anyone in until an
administrator turns it on again.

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
