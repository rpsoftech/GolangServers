# whatsapp-server knowledge base

Reference for `servers/whatsapp-server` and the shared WhatsApp code in `functions/whatsapp`, which `servers/soham/whatsapp-client` also uses. Keep design decisions and lessons here; see [soham-whatsapp.md](soham-whatsapp.md) for the soham relay.

## What it is

A Fiber HTTP server that holds one whatsmeow session per API token and sends WhatsApp messages for callers.

- `POST /v1/start` connects a token's number in the background (QR scan for a new device).
- `GET /v1/qr_code` and `GET /scan/:id` show the QR code to scan.
- `POST /v1/send_message`, `/v1/send_media` (multipart), `/v1/send_media_64`, `/v1/send_media_url`, `/v1/send_media_url_multiple` send messages. They need a logged-in session.
- Every `/v1` call needs the `X-Api-Token` header. Header `Headless: true` makes media sends return at once and run in the background.
- `POST /v2/send_message`, `/v2/send_media`, `/v2/send_media_64`, `/v2/send_media_url` take the same requests as `/v1`. They differ in the answer and in the thumbnail of media (see [Thumbnails on `/v2`](#thumbnails-on-v2-247)). Connecting and the QR code stay under `/v1`.
- **`to` takes phone numbers, LIDs and groups**, also mixed, on every send route. See [Recipients](#recipients).
- A send answers a JSON object from recipient to result. `/v1`: `true` when it was sent, `false` when not. `/v2`: the WhatsApp message id as a string when it was sent, `false` when not, and `{"id": "...", "status": "unconfirmed"}` when WhatsApp did not answer in time. Headless sends and `/v1/send_media_url_multiple` answer before anything is sent, so they carry no result per number; the second has no `/v2` form for that reason.
- Every send, `/v1` and `/v2`, takes an optional `reference` (a JSON field, or a form field in multipart). It comes back in the status webhook, see [Caller reference](#caller-reference-257), and never changes the answer. At most 128 bytes of UTF-8 without control characters; anything else is a 400 and nothing is sent.
- Every `/v2` call needs the same `X-Api-Token` header.
- Tokens and their numbers live in `server.config.json` (`tokens`, `jid`), next to the executable. Env keys: `APP_ENV`, `PORT`, `ALLOW_LOCAL_NO_AUTH`, `AUTO_CONNECT_TO_WHATSAPP`, `OPEN_BROWSER_FOR_SCAN` (see `env_template`).

## Code map

| Path | Role |
|------|------|
| `servers/whatsapp-server/main.go` | startup, auto-connect, shutdown |
| `servers/whatsapp-server/server.go` | `setupFiberServer`: logger, routes, 404 |
| `servers/whatsapp-server/src/apis/index.go` | send handlers |
| `servers/whatsapp-server/src/apis/v2.go` | `/v2` send routes, answer per version |
| `servers/whatsapp-server/src/apis/thumbnail.go` | reads the thumbnail of a `/v2` media send |
| `servers/whatsapp-server/src/apis/reference.go` | checks the caller reference |
| `servers/whatsapp-server/src/apis/helpers.go` | `to`/`msg` parsing, recipient checks, timeouts, uploads, `isHeadless` |
| `servers/whatsapp-server/src/apis/start.number.go` | `/v1/start` |
| `servers/whatsapp-server/src/apis/qr-browser.api.go` | QR page for `/scan/:id` |
| `functions/whatsapp/core/interfaces.go` | `WhatsappConnection`: sends, uploads, log file |
| `functions/whatsapp/core/send_results.go` | `SendResults`: result per number, its JSON form |
| `functions/whatsapp/core/thumbnail.go` | thumbnail of the caller or a generated one, `CheckThumbnail` |
| `functions/whatsapp/core/lifecycle.go` | `Reserve`, `ConnectEach`, `ConnectReserved`, `DisconnectAll` |
| `functions/whatsapp/core/index.go` | SQLite session store (`WhatsappSuperSecrete.db`) |
| `functions/whatsapp/core/history_sync.go` | skips the message history of a number, see [History sync](#history-sync) |
| `functions/whatsapp/core/events.go` | `EventTap` (every WhatsApp event, for the webhooks), phone number and LID behind an address |
| `functions/whatsapp/core/recipient.go` | LID and group recipients, refuses groups that are off |
| `functions/whatsapp/core/reference.go` | `WithReference`: caller reference in the context of a send |
| `functions/whatsapp/webhook/messages.go` | which messages are reported, and as what |
| `functions/whatsapp/webhook/status.go` | sent, delivered and read status |
| `functions/whatsapp/webhook/reference.go` | message id to caller reference, per token |
| `functions/whatsapp/webhook/target.go` | checks the webhook settings |
| `functions/whatsapp/webhook/dispatcher.go` | delivery queue: order per chat, retry, shutdown |
| `functions/whatsapp/middleware/token-validator.go` | `X-Api-Token` auth and logged-in check |
| `functions/whatsapp/logging/logger.go` | request logger that redacts tokens |
| `functions/whatsapp/core/client_log.go` | log lines of whatsmeow, with their level |
| `utility/ops/levellog/levellog.go` | log levels, errors to stderr and the rest to stdout |
| `functions/whatsapp/config/index.go` | env and `server.config.json` loading |
| `interfaces/whatsapp` | config types, thread-safe token store |

## Feature history (PRs on `rpsoftech/GolangServers`)

| PR | Change |
|----|--------|
| #56 | core: daily log rotation, a result for every recipient, upload failure fails fast, audio caption sent as text, masked token logs |
| #57 | API: unique temp uploads, multipart `to`/`msg` formats, 400 on bad input, no `200 null`, scaled timeouts, every recipient checked |
| #58 | lifecycle: `/v1/start` returns at once, one client per token (`Reserve`), failed connects release the token, auto-connect per token, `DisconnectAll` on shutdown |
| #60 | token-safe request logs, duplicate middleware removed, tests for #56-#58, root `CLAUDE.md` |
| #66 | logger moved to shared `functions/whatsapp/logging`, error handler uses `errors.As` |

## Recipients

| Entry of `to` | Goes to |
|---------------|---------|
| `919876543210`, `+919876543210` | the person with this phone number |
| `123456789012345@lid` | the person with this hidden id, as in `lid` of a webhook |
| `120363012345678901@g.us` | the group, as in `group_id` of a webhook |

```json
{ "to": ["919876543210", "123456789012345@lid", "120363012345678901@g.us"], "msg": "Hi" }
```

- The answer, and `to` in the status webhook, name a LID or a group with its ending, as the caller gave it.
- **Always keep `@lid`.** Digits alone are a phone number, so a LID without its ending could reach a stranger.
- **Groups work only with `"groupMessages": true`** for the token, see [Settings](#settings). Otherwise the whole request is a 400 `ERROR_INVALID_INPUT` with the message `Group Messages Are Off For This Number`, and nothing is sent to anybody. The core checks it again for each send, so a caller that does not come through these routes (the soham client) needs the setting too.
- The number must be a member of the group, and may need to be an admin to write there. If WhatsApp refuses, the result is `false`.
- A phone number is looked up on WhatsApp first, and gives `false` when it is not there. A LID is not looked up: take it from a webhook and do not make one up.
- Any other address, such as `...@s.whatsapp.net`, a channel or a broadcast list, is a 400.
- A person given both by number and by LID gets the message twice.

## Thumbnails on `/v2` (#247)

`/v2/send_media`, `/v2/send_media_64` and `/v2/send_media_url` take an optional `thumbnail` for pictures, videos and documents of any type.

| Body | `thumbnail` |
|------|-------------|
| JSON or urlencoded form | base64 of the JPEG (standard alphabet with padding, no `data:` prefix) |
| multipart | a file part, or a text field with the same base64 |

```json
{ "to": ["919876543210"], "url": "https://example.com/a.pdf", "msg": "Invoice", "thumbnail": "/9j/4AAQ..." }
```

- **`/v2` never makes a thumbnail itself.** Without one, or with an empty string or `null`, the media goes out without a thumbnail. No `/v2` path may reach `ImageThumbnail`, `GenerateVideoThumbnail` or `ExtractFirstPage`, headless or not.
- The thumbnail must be a JPEG of at most 512 KB, 1 to 2048 pixels wide and high. The size limit is the same as for a generated thumbnail, because it travels inside every message. The pixels are limited because the phone decodes the picture, and a small file can hold a huge one.
- Anything else is a 400 `ERROR_INVALID_INPUT` with the message `Invalid Thumbnail` and the reason in `extra`. The check runs before the connection is looked up and before anything is stored, downloaded, uploaded or sent, so a headless caller gets the 400 too.
- The check reads the JPEG header and does not decode the picture. A file that is cut off after the header passes and goes out as it is.
- **Audio ignores the thumbnail**, because WhatsApp has no field for it there. It is not refused: for a URL without a `fileName` the type is known only after the download, when a headless caller already has the answer. A bad thumbnail is a 400 for audio too.
- **`/v1` ignores the field**, whatever it holds, and makes its thumbnails as before. The field is therefore not part of the shared request structs, where a value of the wrong type would fail the whole request.
- The thumbnail reaches the core in the context (`WithCallerThumbnail`), so the exported send functions keep their signatures. A context without it, as from `/v1` and the soham client, makes the core generate one. A new `/v2` media handler must get its connection from `lookupMediaConnection`, which sets this for every send.

## History sync

After a QR scan the phone sends its old messages to the server, which has no use for them. To skip them for a number, add this next to `webhooks` in `server.config.json`, with the server stopped:

```json
"historySync": { "<api token>": false }
```

- **On by default.** A token without an entry, or with a wrong value (logged), syncs as before. `Save` writes the entry back as it was typed.
- **It works at the next QR scan.** The phone sends its history only then, so a number that is already logged in does not change.
- **Skipped:** the recent and the full message history (types `RECENT` and `FULL`), which is nearly all of the data. The server does not download or read it.
- **Still read:** the small first part, names and settings. They hold the tokens and the phone number to LID list that WhatsApp uses to accept a send, so skipping them could make sends fail. A chat that comes only in the skipped part has no such token until it writes again.
- The phone still makes and uploads its history. Only the download is saved.
- New messages, also those that arrive while the server is offline, are not history. They and the webhooks work as before.

## Webhooks

A number can report to a portal over HTTP (first user: the CadPortal chat bot, whose contract is `docs/whatsapp-webhook.md` in `rpsoftech/CadPortal`).

### Settings

In `server.config.json`, one entry per API token:

```json
"webhooks": {
    "<api token>": { "portalUrl": "https://portal.example.com", "secret": "<from the portal>", "groupMessages": false }
}
```

- **Stop the server, edit, start it again.** The server reads the file only at start, and writes its own copy back when a number logs in or out, so an edit made while it runs is lost.
- An entry sets the addresses in one of two ways, `portalUrl` or `urls`. Tokens on the same server can use different ones. `portalUrl` stays supported for good.
- **`portalUrl`: our standard paths.** It is only the address, without a path. The server adds `/api/v1/public/whatsapp/incoming`, `/outgoing` and `/status`. It must be `https`; `http` works only for this machine.
- **`urls`: exact addresses**, for an app that does not have our paths. See [Exact addresses](#exact-addresses).
- A token without an entry reports nothing. A bad entry is logged as `webhook is off` with the reason and does not affect other tokens. An entry whose token is not in `tokens` (a typing mistake) is logged the same way.
- `groupMessages` is optional and off by default. `true` reports messages in groups and allows [sends to groups](#recipients), for this number only. Sends to groups need only this setting: they also work when the webhook itself is off, for example without a `portalUrl` or `urls`. The start log says for each number whether it is on. **Turn it on only for a portal that reads `group_id`**, see below.
- The secret must not hold a control character: Go refuses to send such a header, so every call would fail.
- **A value of the wrong type never deletes settings.** An entry that cannot be read is logged and off, the other entries work, and `Save` writes `webhooks` back as it was typed. The log line names the masked token, never the value.

#### Exact addresses

```json
"webhooks": {
    "<api token>": {
        "urls": {
            "incoming": "https://app.example.com/hooks/wa-in",
            "outgoing": "https://app.example.com/hooks/wa-out",
            "status": "https://app.example.com/hooks/wa-status"
        },
        "secret": "<from the app>",
        "groupMessages": false
    }
}
```

- **Each address is called as typed**, with nothing added. Only spaces around it are removed. A trailing `/`, the query and escaped characters stay. Headers, body, retries and limits are the same as with `portalUrl`.
- An event that is missing or empty is not sent. At least one is needed.
- **Set `portalUrl` or `urls`, not both.** With both, the webhook of that token is off, so nobody has to guess which one is used.
- An address must be `https`; `http` works only for this machine. A path and a query are fine. A login (`user:pass@`), a `#` part and a space inside are refused. One wrong address turns off the whole entry, and the log names the event.
- **The start log shows each event** with its scheme and host, or `off`. A misspelled event name (`incomming`) is not an error in JSON, so it shows only there.
- **An exact address can hold a key in its path or query, so never log more than its scheme and host.** The error text of a failed request holds the full address, so only the inner error is logged, and a fixed text for a redirect with a broken `Location`, which often repeats the path. The answer of the app is not logged either, only its status code: many servers repeat the path in an error page. With `portalUrl` both are logged as before.
- `Save` writes the addresses as typed. It does not escape `&`, which would make a query in the file hard to read.
- **Before a rollback:** a build without this option ignores `urls`. A token that uses only `urls` then reports nothing until it has a `portalUrl`.

### Messages (#241)

The paths below are those of `portalUrl`. With `urls`, the same body goes to the exact address of the event.

| Event | Call | Body |
|-------|------|------|
| message to the number | `POST <portal>/api/v1/public/whatsapp/incoming` | `message_id`, `from`, `name`, `text`, `timestamp`, `lid`, `group_id`, `from_me` |
| message sent by hand | `POST <portal>/api/v1/public/whatsapp/outgoing` | `message_id`, `to`, `text`, `timestamp`, `lid`, `group_id`, `from_me` |

```json
{"message_id": "3EB0...", "from": "919876543210", "name": "Mehta Jewellers", "text": "Hi", "timestamp": 1798349400, "lid": "123456789012345@lid", "group_id": "", "from_me": false}
```

| Field | Value |
|-------|-------|
| `from`, `to` | phone number of the other person, digits with the country code. Empty when only the LID is known. For a message sent by hand in a group, `to` is the group id |
| `lid` | hidden id of the other person, with `@lid`. In a group this is the sender. Empty when it is not known, and for a message sent by hand in a group |
| `group_id` | the group, like `1203630...@g.us`. Empty for a chat with one person |
| `from_me` | `true` when the message was sent by hand from the number (always so on `outgoing`), `false` on `incoming` |

- `lid`, `group_id` and `from_me` came later and are always there. The older fields kept their names and meaning, so a portal that does not know the new ones can ignore them.

- "By hand" is any message from the number that this server did not send: the phone, WhatsApp Web, or another program linked to the same number. WhatsApp does not play back the messages this server sends itself.
- `text` holds the caption of a picture, video or file, and the label of a pressed button. It is empty for a picture without a caption, a voice note, a sticker, a location or a contact.
- `timestamp` is WhatsApp's time in Unix seconds. After a time offline, WhatsApp delivers the missed messages with their old times and they are reported too.
- Left out: notes to oneself (the "message yourself" chat), groups (by default), status updates, channels, WhatsApp's own bots, reactions, edits, deletes, polls, and messages sent to an own broadcast list. Groups can be turned on with `groupMessages`; the rest stays out, also inside a group.
- WhatsApp often addresses a chat by a hidden id (LID, `...@lid`). The phone number comes from the message itself or from the device store. When neither has it, the message is still reported, with an empty `from` or `to` and the `lid`. Only a message without a number and without a LID is dropped and logged.
- **Never put a LID in `from` or `to`.** It is a long number too: the CadPortal bot keeps only the digits of `from`, so it would take the LID for a phone number and could write to a stranger. With an empty `from` it answers 400, and the server logs the message and does not try it again. To handle such a message, a portal must accept an empty `from` when `lid` is there.
- **In a group, `from` is the person who wrote.** A portal that does not look at `group_id` takes the message for a private one, and a chat bot would answer that person in private. This is why groups are off by default.
- Messages of one group go out in order, like those of one person.
- `EventTap` runs on the goroutine that reads from WhatsApp. Never block in it; put work in the queue.

### Status (#242)

`POST <portal>/api/v1/public/whatsapp/status` with `message_id`, `status`, `timestamp`, `lid`, `group_id` and `from_me`, one message per request. For a send with a `reference` the body also has `reference` and `to`.

```json
{"message_id": "3EB0...", "status": "read", "timestamp": 1798349400, "lid": "123456789012345@lid", "group_id": "", "from_me": true}
```

| Status | When |
|--------|------|
| `sent` | WhatsApp took a message this server sent, to a person or a group |
| `delivered` | the other person's phone got it |
| `read` | the other person opened the chat, or played the voice note |

| Field | Value |
|-------|-------|
| `lid` | hidden id of the person the message went to. Empty when it is not known, and for a group |
| `group_id` | the group the message went to. Empty for a person |
| `from_me` | always `true`: only messages from the number have a status |

- `lid`, `group_id` and `from_me` came later and are always there. The older fields are unchanged.
- **A message to a group gives only `sent`.** Each member sends their own `delivered` and `read`. One of them does not mean that the group read the message, and a big group would send hundreds of calls for each message. This holds also with `groupMessages` on.
- **An unconfirmed message to a group gives `sent` with the first receipt of a member**, once, with the time of that receipt. Without it the portal would never learn that the message went out, and could send it again. The server remembers unconfirmed group messages in memory like the references below, so after a restart this `sent` does not come.

- **A caller needs the ids of `/v2` or a reference to use a status.** The status names the message by its id. `/v1` sends, headless sends and `/v1/send_media_url_multiple` do not answer ids, so their callers must send a `reference`.
- **Every status waits until the send call is over, and then 3 seconds more.** The portal learns a message's id from the answer to its send call and ignores a status for an id it does not know, without asking again. A status that overtakes that answer would be lost for good. One call can send for a long time after its first message: a text that follows an audio file, or many numbers. A receipt can also come before the send returns, or for a send that ends without an answer. The core therefore chooses the message id itself and gives `EventTap` a `SendStarted` with it before the message goes out, and a `SendFinished` with all ids when the call is over. The dispatcher holds the statuses in between. The 3 seconds also count while the server stops. They start when the core call returns, just before the answer is written. Only encoding the answer is left then, so the 3 seconds are for the network and for the portal to store the ids. A hold until the answer is written would gain nothing, because the server cannot see when the portal has stored it. `TestNoStatusBeforeTheAnswerOfALongSend` checks this from the route to the portal for a send that lasts longer than the wait.
- `delivered` and `read` are also reported for messages typed on the phone. The server does not remember across a restart which messages were its own, and the portal ignores the others.
- The held statuses are queued under the same lock that ends the holding. Queued after the unlock, a receipt that came at that moment went out before `sent`.
- The same status can come more than once, for example from a phone and its linked computer. The portal never moves a status back.
- A person who turned read receipts off never gives `read`.
- Statuses have their own queue limit and their own requests, so a flood of them cannot push out or hold up visitors' messages.
- whatsmeow has no event for "sent", so the core gives `EventTap` its own `MessageSent`.

#### Caller reference (#257)

```json
{"message_id": "3EB0...", "status": "delivered", "timestamp": 1798349400, "reference": "order-7", "to": "919876543210", "lid": "123456789012345@lid", "group_id": "", "from_me": true}
```

- `reference` is what the caller sent. `to` is the recipient as the caller gave it, without a leading `+`, also when WhatsApp answers another address for that number. For a LID or a group it is that address. Without a reference both fields are missing.
- **One reference can cover many numbers.** `reference` and `to` together name the recipient.
- **Several messages can share a reference and a number:** each file of `/v1/send_media_url_multiple`, and an audio file and its text. They differ only in `message_id`, and the status does not say which file it is about. A caller that needs a status per file sends each file with `/send_media_url` and its own reference.
- **The portal should store `message_id` from the first status with a reference** (normally `sent`) and match later ones by it. Then it does not matter when the server forgets the reference.
- The server remembers the references in memory, because `delivered` and `read` can come days after the send: the last 20000 messages of each token, for 7 days. The oldest is forgotten first. After that, and **after a restart**, a status goes out without `reference` and `to`. It is not stored on disk, because the portal can keep the id itself.
- Each token has its own memory and limit, so one customer cannot push out or read the references of another. Only tokens with a webhook use it.
- A message that was never sent gives no status, so a headless caller does not learn of a failure this way. Statuses are still held until the send call is over, also for headless sends; for `send_media_url_multiple` each file is a call of its own.
- The reference travels in the context of the send (`WithReference`), so the exported send functions keep their signatures. The core gives it to `EventTap` in `SendStarted`, before the message goes out and before any receipt.

### Delivery (#240)

- One event per request, with `Content-Type: application/json` and `X-Webhook-Secret`.
- No answer (timeout after 30 seconds, connection error), a 5xx or a 429 is tried again with the same body, after 2s, 5s, 15s, 30s, 1m, 2m and 5m. Then the event is dropped and logged. A `Retry-After` in seconds makes the wait longer, up to 5 minutes; it is capped before it becomes a duration, because a huge number overflows. Any other answer that is not 2xx, including a redirect, is dropped at once.
- Events of one chat go out in order, so a visitor's second answer cannot overtake the first. A chat that is being retried does not hold up other chats.
- **Tokens share nothing.** Each token may have 8 message requests and 4 status requests open at a time. A portal that accepts calls and never answers keeps each request open for 30 seconds; with one shared limit, 8 such calls stopped the webhooks of every customer on the server. Do not add a limit across tokens.
- The queue is in memory. Per token it holds 10000 messages and 5000 statuses; events above that are dropped and logged. On shutdown each waiting event gets one attempt, also one that waits for a retry; what is left is lost.
- **Give the server time to stop.** Webhooks that wait for a retry go out as soon as the stop signal arrives (`Flush`), before the server waits for open requests. Then it waits up to 10 seconds for the requests and up to 5 seconds for the webhooks. pm2go kills an app 1600 ms after the signal by default, so start this server with `"kill_timeout": 20000` in the ecosystem file or `--kill-timeout 20000`. With the default, webhooks to a slow portal are still lost.
- Logs name the call and the message id, never the secret, the full token or the message text.

## Design decisions

- **One connection per token.** `ConnectionMap.Reserve` claims a token atomically by storing a nil entry. Callers of `ConnectionMap.Get` treat nil as "not found". `ConnectReserved` removes the entry when a connect fails or a QR scan times out, so `/start` can retry. After a logout the connection stays in the map while its client is replaced and a new QR code is shown, so a `/start` in between cannot open a second client; an expired code releases the token in the same way (`connectOrRelease`). Deleting the device also deletes its sessions (`ON DELETE CASCADE`). Do not call `Store.DeleteAllSessions`: in whatsmeow it only panics, and that panic used to stop the logout before the new QR code.
- **The token is copied out of the request.** Fiber reuses the memory of a header value for later requests, and a connection started by `/v1/start` keeps its token for as long as it lives. `TokenDecrypter` therefore stores `strings.Clone` of the header. Without the copy a later request changes the token of a running connection to its own, which mixes up two customers. Copy any other request string that must outlive its handler: the send handlers copy the numbers, text, reference, file name, URL and file data right after reading the body, because Fiber also reuses the memory of a form body. This holds for every send, not only for headless ones: whatsmeow keeps the last 256 messages and encrypts one again when a phone could not read it.
- **Background connects.** `/v1/start` and auto-connect never block on the QR channel. Auto-connect starts one goroutine per token.
- **Paired numbers keep trying.** `InitialAutoReconnect` is on for a paired device, so whatsmeow also retries when the first connect fails, for example when the server starts before the network. `Connect` then returns no error although no socket is open, so `connectOrRelease` goes by the error and not by `IsConnected`. The pause between attempts grows by 2 seconds each time. The token stays taken meanwhile. An error that a retry cannot fix releases it.
- **Never wait for QR codes without a connection.** whatsmeow closes the QR channel only on an event of the connection. `ConnectAndGetQRCode` therefore returns when `GetQRChannel` or `Connect` fails, so the token is released and `/v1/start` can try again.
- **Timeouts.** Sends allow 30s per person and 2 minutes per group (times the URL count for `send_media_url_multiple`), capped at 15 minutes. The first message to a big group takes longer: whatsmeow asks for the members, their devices and their keys, and encrypts for each device. The 2 minutes are an estimate, not measured on a big group. Headless sends create their own timeout context inside the goroutine.
- **Recipients.** Every `to` entry is checked: spaces and one leading `+` are stripped, then at least 7 digits are required. A LID or a group must match exactly, see [Recipients](#recipients). `/v2` sends once to a number that is listed twice, because its answer has one entry per number. `/v1` sends as often as the number is listed, as before.
- **Who may send.** A send needs a connection that is up. The number in `tokens` may be empty, also after the QR scan: nothing fills it in. `AllowOnlyValidLoggedInWhatsapp` therefore refuses an empty number with 401 only when the connection is not logged in either (`IsLoggedIn`: status 1, 2 or -2). An offline number passes, so the send handler gives the same answer as for a token with a number.
- **`/v1` answers never change (#247).** Projects that use this server compare the answer with `true` or decode booleans. Anything that would change what a `/v1` caller gets goes under `/v2`, and a project moves when it is ready. A test holds the `/v1` answer.
- **Message ids in send answers (#239).** Core sends return `SendResults`, number to `SendResult`, with an empty id for "not sent". `answerSend` writes it as ids for `/v2` and as booleans for `/v1`; the soham client answers booleans too, through `SendResults.Sent()`. For audio with a text, two messages go out and the id is the audio's.
- **Unconfirmed is not "not sent".** When the wait for WhatsApp's answer is cut short (timeout, lost connection), the message may have gone out. An error before whatsmeow wrote the message (`DebugTimings`, see `written` in `send_results.go`) is a plain `false`: calling it unconfirmed would lose the message, because the caller counts it as sent. For an unconfirmed message `false` would make a caller send it again, so `/v2` answers the id with the status `unconfirmed`. To a person no `sent` webhook comes for it, but `delivered` and `read` still can. To a group one `sent` comes with the first receipt of a member, see [Status](#status-242). `/v1` still answers `false`.
- **Webhook per token, not per server.** One server can hold numbers of several customers. A server-wide setting would send all their messages to one portal.
- **File type.** `GetMime` finds the type by the extension of the file name, in any case. The type decides whether a file goes out as a picture, video, audio or document. An unknown or missing extension is a document of type `application/octet-stream`.
- **Uploads.** Each upload goes to a new `os.CreateTemp("./tmp", "upload-*<ext>")` file and is removed after the send, so two uploads with the same name never collide.
- **Config saves.** `Save` runs after each login and logout. A failure is logged and never ends the process, because that would take every number offline; the values stay in memory and the next save writes them. The file is written next to the old one and renamed, so a crash or a full disk cannot cut it short. Without the right to create files in the folder it is written in place. A new file gets the mode 0600, because it holds the API tokens; an existing file keeps its mode.
- **Log file.** `AppendToOutPutFile` recomputes `<midnight-unix>.log.csv` on each write, so the file rotates daily.
- **Log levels.** Write log lines with `levellog` (`Debugf`, `Infof`, `Warnf`, `Errorf`, `Fatalf`), never with `log`, `println` or `fmt.Print`: the standard `log` and `println` write everything to stderr, so pm2 showed normal lines in its error log. `TestLogLinesHaveALevel` guards this.
  - ERROR goes to stderr: something is lost or a person must act (webhook is off or dropped for good, a connection ended by WhatsApp, a failed config save). The rest goes to stdout: WARN (the server deals with it itself, like a webhook retry or a lost connection), INFO (server start and stop, `registration completed`, `login successful`, webhook is on) and DEBUG (each send, receipt and other WhatsApp events).
  - `LOG_LEVEL` in `whatsapp-server.env` is the lowest level to write: `debug`, `info` (default), `warn` or `error`. It is read at start, so restart after a change. The request log goes to stdout and has only failed requests (status 400 and up); with `debug` it has all of them. The QR code always goes to stdout.
  - A line looks like `time=... level=INFO msg="..."`.
  - `utility/updater` still uses `log`, because pm2go and the backup tools share it. Its lines, also a failed update, count as INFO here.
  - The soham client does not call `levellog.Setup`. There the shared lines have a level, but all go to stderr, and DEBUG is off.
- **No tokens in logs.** The request logger uses an explicit format (no header, query or body tags). `/scan/<token>` logs as `/scan/***`, and the token is removed from error text. Do not switch to `logger.DefaultFormat`: Fiber writes it through a fast path that ignores custom tags, so the masking would stop working. A test guards this. In `functions/whatsapp/core` a print or log call writes a token only through `maskToken`; `TestNoLogLineHoldsAFullToken` reads the source and fails on any other.
- **Local no-auth.** `ALLOW_LOCAL_NO_AUTH=true` skips the token only for loopback clients. Spoofed `X-Forwarded-For` is ignored unless a proxy is trusted.
- **Status of a connection.** `Status()` gives 0 (waits for a QR scan), 1 (connected), 2 (connection lost, whatsmeow connects again by itself), -1 (logged out) or -2 (ended by WhatsApp: replaced by another program, banned, outdated or refused). Only 1 can send. A `/v2` send answers 503 `ERROR_CONNECTION_RECONNECTING` for 2, so a caller can try again, and 409 `ERROR_CONNECTION_STOPPED` with the reason for -2. **`/v1` keeps its old answers:** a number that was connected counts as connected until it logs out, so a send while it is offline answers 200 with `false` per number, and `/v1/qr_code` answers `success` (`StatusV1`, `ReturnStatusErrorV1`). Nothing connects a stopped number again by itself; `/v1/start` does, because `Reserve` takes its token over. Before #252 a lost number counted as connected everywhere.
- **Picture thumbnails (`/v1` and soham only).** `ImageThumbnail` makes a new go-thumbnail generator for each picture, because the generator keeps the size of the last one. It returns no data on an error, recovers from a panic in a decoder, and refuses pictures without pixels, very long pictures, pictures above 50 million pixels and thumbnails above 512 KB. Those go out without a thumbnail. A small file can hold a huge picture, and running out of memory cannot be recovered from, so the size is checked from the header and only one picture is decoded at a time. Never use the picture itself as its thumbnail: it travels inside the message.
- **Video thumbnails (`/v1` and soham only).** `GenerateVideoThumbnail` runs ffmpeg directly, never through a shell, on a temporary file with a fixed name. File names come from callers (`fileName`, an upload, a URL), so never put one in a path or a command. ffmpeg is stopped after 20 seconds, so a damaged video cannot hold up a send. Without ffmpeg on the PATH a video goes out without a thumbnail.
- **Outbound URLs.** Web media is fetched with `utility_functions.FetchUserURL`, which blocks loopback, private, link-local, metadata and CGNAT addresses, also after redirects, and caps the size.
- **Shared code.** `functions/whatsapp` is also built into the soham client. Keep exported signatures stable, or update both servers in one PR.

## Known gaps

- Sends to a LID or a group were not tested against a live WhatsApp account. What WhatsApp answers for a LID that does not exist is not known.
- The `/v2` thumbnails (#247) were not tested against a live WhatsApp account.
- Nothing from #56-#60 was tested against a live WhatsApp account before merge.

## Release

`whatsapp-server` is a release component in `utility/deploy/components.go`. A push to `main` that changes any package it imports (including `functions/whatsapp`), `go.mod` or the deploy tool auto-releases it to STAGING. PRODUCTION is manual.

## Testing

- `go test -race ./functions/whatsapp/... ./interfaces/whatsapp/... ./utility/functions/... ./servers/whatsapp-server/...`.
- Handler tests use Fiber `app.Test` with a stub connection (`getConnection` package var). Core send tests use a fake `mediaClient`; `send_status_test.go` replaces `clientFor` and runs route, core and dispatcher together with a fake clock (`testing/synctest`). The clock in core is `var now = time.Now` for log rotation tests.
