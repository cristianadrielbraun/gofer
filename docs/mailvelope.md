# Reading encrypted mail with Mailvelope

Gofer shows each message in a locked-down frame, so nothing a sender writes can run with your session. [Mailvelope](https://mailvelope.com) can't decrypt inside that frame: its box stays blank. Instead, Gofer can hand an encrypted message to Mailvelope and show Mailvelope's box in place of the message.

This works for messages encrypted inline (the text holds a block that starts with `-----BEGIN PGP MESSAGE-----`) and for PGP/MIME messages, from every account type. Messages that are only signed, and encrypted messages sent as HTML only, are not handed to Mailvelope.

## Turning it on

1. Open Mailvelope's options and go to **Authorized Domains**.
2. Add your Gofer address, for example `mail.example.com`.
3. Turn on **API** for it and save.
4. Reload Gofer.

Open an encrypted message and Mailvelope asks for your key's password, then shows the message. Without the API turned on, Gofer doesn't involve Mailvelope.

While Mailvelope's box is shown, the body style and translation controls are hidden, since they only change Gofer's own view of the message. If Mailvelope can't open the message, Gofer shows it as text with a note saying so.

Gofer only reads the encrypted text out of the message. Decryption happens in Mailvelope, and the decrypted message stays in Mailvelope's box: Gofer never sees it, and it isn't searchable.
