# Japanese glossary

These are the words Gofer's Japanese catalog (`locales/ja.json`) uses for its core terms. Keep new messages consistent with them. Prefer concise, natural Japanese UI wording over literal translations; omit unnecessary subjects when the context is clear.

## Mail

| English | Japanese |
|---|---|
| Inbox | 受信トレイ |
| Sent | 送信済み |
| Drafts / draft | 下書き |
| Spam | 迷惑メール |
| Trash | ゴミ箱 |
| Archive | アーカイブ |
| Starred / star | スター付き / スターを付ける |
| Flag color | フラグの色 |
| Scheduled / schedule send | 送信予約 |
| Folder | フォルダー |
| Label | ラベル |
| Tag | タグ |
| Unified folders / tags | 統合フォルダー / 統合タグ |
| Thread / conversation | スレッド |
| Compose | 新規メール作成 (作成 on a short button) |
| Reply / reply all | 返信 / 全員に返信 |
| Forward | 転送 |
| Attachment | 添付ファイル |
| Mark as read / unread | 既読にする / 未読にする |
| Move to | 移動 |
| From / To | 差出人 / 宛先 |
| Subject | 件名 |
| Signature | 署名 |
| Identity (sending identity) | 差出人情報 |
| Plain text | プレーンテキスト |
| Mailbox | メールボックス |
| Shared mailbox | 共有メールボックス |
| Rule / mail rule | ルール / メールルール |
| Mail operations | メールの処理 |
| Mail kept on this server (policy) | Goferへのメールの保存範囲 (事前保存 for mail kept in advance) |
| Mail server | メールサーバー |

## Contacts and calendar

| English | Japanese |
|---|---|
| Contacts (feature / service) / address book | アドレス帳 |
| Contact / contacts (individual records) | 連絡先 |
| Contact card | 連絡先カード |
| Contact activity | メール履歴 |
| Contact sync | アドレス帳の同期 (whole service) / 連絡先の同期 (individual records) |
| Calendar / event | カレンダー / 予定 |
| Guest / organizer | 参加者 / 主催者 |
| Attendee (when specifically attending) | 出席者 |
| Recurring event / series | 繰り返し予定 / 繰り返しの予定 |
| Occurrence | 繰り返しの中の個々の予定 |
| Invitation | 招待 |
| Calendar response / incoming guest response | 返答 / 回答 |
| Accept / decline / maybe (invitation) | 参加 / 欠席 / 未定 |
| Availability / free / busy | 空き状況 / 予定なし / 予定あり |

## Accounts, settings and administration

| English | Japanese |
|---|---|
| Settings | 設定 |
| Account (connected service) | アカウント |
| Account (Gofer user) | ユーザーアカウント |
| Accounts (settings page) | アカウント設定 |
| Profile (Gofer user account) | ユーザーアカウント |
| Gofer server (network endpoint) | Goferサーバー |
| Remote server (including DAV) | 接続先サーバー |
| Sync / synchronization | 同期 / 同期処理 |
| Sync interval | 同期間隔 |
| Reconnect | 再接続 |
| Sign in / sign out | サインイン / サインアウト |
| Passkey | パスキー |
| Two-step verification (2SV) | 2段階認証 |
| Two-factor authentication (2FA, distinct factors) | 2要素認証 |
| Authenticator app | 認証アプリ (2段階認証アプリ when specifying the second step) |
| Recovery code | リカバリーコード |
| Password reset / reset token | パスワード再設定 / 再設定トークン |
| Token / access token | トークン / アクセストークン |
| Administrator / admin panel | 管理者 / 管理画面 |
| User | ユーザー |
| Service account | サービスアカウント |
| Group / policy | グループ / ポリシー |
| Allowlist | 許可リスト |
| Job | ジョブ |
| AI access / AI client | AIアクセス / AIクライアント |
| Import / export | インポート / エクスポート |
| History (recorded activity) | 履歴 |
| Retry / Try again | 再試行 / 再試行してください。 |

## Style notes

- Use short action labels (保存, 適用, 閉じる), concise noun phrases for headings, and polite, natural Japanese (です・ます) for descriptions and messages. Avoid unnecessary commas and overly literal word order.
- Use 「」 for UI labels quoted in instructions and 『』 for literal text the user is asked to enter. Preserve placeholders such as `{count}` exactly, including their braces and repetitions. Keep the meaning of each dynamically inserted value.
- Japanese usually uses the same wording in singular and plural messages. Preserve both catalog keys and use appropriate counters (メール{count}通, {count}人, {count}件). Do not add a counter after an already formatted count phrase.
- Use ヶ月 for a numerical month duration. Unit selectors can use 日・週・ヶ月・年; durations use 30日間, 1週間, 3ヶ月, 10分間, 2時間. For time of day use 時 and 分; for relative time use 1日前 or 15分後. Use 5分間隔 for polling/sync and 2週間ごと for recurrence. Calendar view labels use 1日表示, 3日間表示, 週間表示, 平日表示 and 月間表示.
- Japanese dates are normally year–month–day. Use the locale-aware date and time formatters rather than composing date strings. Use the established 24-hour clock wording where a clock is specified.
- Distinguish Gofer itself from connected servers and accounts. For Gofer's own storage, use Goferに保存 / Goferから削除; keep deletion of original mail distinct from deletion of locally stored data.
- Translate the presence or absence of something as あり / なし, not はい / いいえ. An unset or missing contact field can be なし. General yes/no answers still use はい / いいえ.
- Keep product names (Gofer, Gmail, Outlook, iCloud), protocol names (IMAP, SMTP, JMAP, CalDAV, CardDAV, IDLE, OAuth, HTML, Markdown, TLS), API identifiers and literal configuration values unchanged.
- Distinguish retrying a failed action from resending, rerunning, resuming, or checking its result. Do not imply a successful operation when it is only queued or in progress.
