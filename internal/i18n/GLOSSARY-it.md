# Italian glossary

These are the words Gofer's Italian catalog (`locales/it.json`) uses for its core terms. Keep new messages consistent with them.

The Italian text addresses the reader informally using **tu** ("Scegli", "il tuo account"). Prefer concise, natural Italian UI wording over literal translations, in the style of the Italian interfaces of common mail clients.

## Mail

| English | Italian |
|---|---|
| Inbox | Posta in arrivo |
| Sent | Inviata |
| Drafts / draft | Bozze / bozza |
| Spam | Spam |
| Trash | Cestino |
| Archive | Archivio (to archive: Archivia) |
| Starred | Speciali (to star: Aggiungi a Speciali) |
| Flag color | Colore del contrassegno |
| Scheduled | Programmati |
| Folder | Cartella |
| Label | Etichetta |
| Tag | Tag |
| Unified folders | Cartelle unificate |
| Unified tags | Tag unificati |
| Thread / conversation | Conversazione |
| Compose | Scrivi |
| Reply / Reply all | Rispondi / Rispondi a tutti |
| Forward | Inoltra |
| Attachment | Allegato |
| Mark as read / unread | Segna come letto / non letto |
| Move to | Sposta in |
| Schedule send | Programma l'invio |
| Sender / recipient | Mittente / Destinatario |
| Subject | Oggetto |
| Signature | Firma |
| Identity | Identità |
| Plain text | Testo semplice |
| Mailbox | Casella di posta |
| Shared mailbox | Casella condivisa |
| From address | Indirizzo del mittente |

## Everything else

| English | Italian |
|---|---|
| Settings | Impostazioni |
| Account | Account |
| Sign in | Accedi |
| Sign out | Esci (ending one of the sessions in a list: Termina la sessione) |
| Reconnect | Ricollega |
| Passkey | Passkey |
| Two-factor authentication | Autenticazione a due fattori |
| Authenticator app | App di autenticazione |
| Recovery code | Codice di recupero |
| Contacts / Address book | Contatti / Rubrica |
| Calendar / Event | Calendario / Evento |
| Occurrence (one date of a series) | Occorrenza |
| Rule | Regola |
| Sync | Sincronizzazione / Sincronizza |
| Administrator | Amministratore |
| User | Utente |
| Invitation | Invito |
| Service account | Account di servizio |
| Token | Token (il token) |
| Job (long-running work in the admin console) | Processo (Jobs: Processi) |
| AI access / AI client | Accesso IA / Client IA |
| Get help | Assistenza |

## Style notes

- Use informal address (tu, tuo, tua) consistently when addressing the user, and the imperative for buttons and actions ("Salva", "Elimina", "Riprova").
- Gofer chooses only between a singular (`_one`) and a plural (`_other`) message; Italian needs no more forms. Keep `{count}` where the English has it.
- Use typographic apostrophes consistently with the existing catalogs only where they already appear; otherwise the plain apostrophe (').
- Keep established technical terms such as *IMAP*, *SMTP*, *JMAP*, *CalDAV*, *CardDAV*, *IDLE*, *OAuth*, *HTML*, *Markdown* and *TLS* unchanged, as well as product names (Gofer, Gmail, Outlook, iCloud).
- Dates use day–month–year order and a 24-hour clock.
