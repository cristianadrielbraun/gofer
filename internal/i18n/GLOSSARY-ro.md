# Romanian glossary

These are the words Gofer's Romanian catalog (`locales/ro.json`) uses for its core terms. Keep new messages consistent with them.

The Romanian text addresses the reader informally using **tu** ("Alege", "contul tău"). Prefer concise, natural Romanian UI wording over literal translations.

## Mail

| English | Romanian |
|---|---|
| Inbox | Primite |
| Sent | Trimise |
| Drafts / draft | Ciorne / ciornă |
| Spam | Spam |
| Trash | Coș de gunoi |
| Archive | Arhivă (to archive: Arhivează) |
| Starred | Cu stea |
| Flag color | Culoarea stegulețului (not "marcaj", which is Tag) |
| Scheduled | Programate |
| Folder | Dosar |
| Label | Etichetă |
| Tag | Marcaj |
| Unified folders | Dosare unificate |
| Unified tags | Marcaje unificate |
| Thread / conversation | Conversație |
| Compose | Compune |
| Reply / Reply all | Răspunde / Răspunde tuturor |
| Forward | Redirecționează |
| Attachment | Atașament |
| Mark as read / unread | Marchează ca citit / necitit |
| Move to | Mută în |
| Schedule send | Programează trimiterea |
| Sender / recipient | Expeditor / Destinatar |
| Subject | Subiect |
| Signature | Semnătură |
| Identity | Identitate |
| Plain text | Text simplu |

## Everything else

| English | Romanian |
|---|---|
| Settings | Setări |
| Account | Cont |
| Sign in | Autentifică-te |
| Sign out | Deconectează-te (ending one of the sessions in a list: Închide sesiunea) |
| Reconnect | Reconectează |
| Passkey | Cheie de acces |
| Two-factor authentication | Autentificare cu doi factori |
| Authenticator app | Aplicație de autentificare |
| Contacts / Address book | Contacte / Agendă de adrese |
| Calendar / Event | Calendar / Eveniment |
| Occurrence (one date of a series) | Apariție |
| Rule | Regulă |
| Sync | Sincronizare / Sincronizează |

## Style notes

- Use informal address (tu, tău, ta) consistently when addressing the user.
- Write counts as a label and the number, such as "Conturi: {count}". This wording reads correctly for any number, so `.one` and `.other` are enough. Where a sentence needs the number in front of the word, add a `.few` form as well: `.few` is for 0, 2 to 19 and numbers such as 101 to 119 ("5 mesaje"), and `.other` for the rest ("20 de mesaje").
- Write ș and ț with a comma below, never ş or ţ with a cedilla.
- Keep established technical terms such as *IMAP*, *SMTP*, *JMAP*, *CalDAV*, *CardDAV*, *IDLE*, *HTML* and *Markdown* unchanged.
