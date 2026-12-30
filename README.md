# Booking Confirmation Delivery

When a guest books, the server generates a unique 5-character confirmation code and delivers it to the guest out-of-band, never in the POST response, on three channels: an in-app push, SMS and email. The push is retried until the guest's app acknowledges it, even if the phone is offline for a while. SMS and email go through a third-party provider (simulated, like Twilio and SendGrid), whose delivery receipt is the acknowledgement. On each channel the guest gets each confirmation once, and if they change their phone or email before it is acknowledged, it goes to the new one (see [CHANGE 1](#change-1-sms-and-email)).

Go 1.26, standard library only, no database.

```
                 POST /bookings                      webhook (push)
  booking system ──────────────▶ server ─────────────────────────────▶ guest's app
  PUT …/contact                   │  ▲   retries with backoff until ack   │
                                  │  └──── POST /deliveries/{code}/ack ───┘
                                  │  ▲                 PUT /devices (on app start)
                                  │  │
                POST /messages    │  │ POST /receipts/{reservationId} (signed)
                (until accepted)  ▼  │
                         SMS/email provider ──── holds while offline ────▶ phone / mailbox
                 GET /{code}
  anyone ◀──────────────── server
```

| Endpoint | What it does |
|---|---|
| `POST /bookings` `{"reservationId","guest","email"?,"phone"?}` | Creates the booking and a unique code. `guest` identifies the guest for the in-app push; `email` and `phone` are optional and each one turns on its channel. Returns `201`, or `200` if that reservation already exists (idempotent), or `409` if it exists for another guest. The response shows each channel's status; the code is **not** in it. |
| `PUT /bookings/{reservationId}/contact` `{"email"}` or `{"phone"}` | The booking system changes (or adds) the guest's email or phone. That channel then sends to the new contact only. `409` once that channel was delivered; `409` with `Retry-After` while a send on it is in flight. |
| `GET /{code}` | Public booking details: masked guest and contacts, and each channel's status. Case-insensitive. Returns `400` for a malformed code, `404` for an unknown one, and `429` after too many unknown codes from one client. |
| `PUT /devices` `{"guest","endpoint"}` | The guest's app registers where it receives confirmations (stands in for a push token). |
| `POST /deliveries/{code}/ack` | The app confirms receipt. Idempotent. |
| `POST /receipts/{reservationId}` | The SMS/email provider's status callback, signed with HMAC. Unsigned: `401`. |

**Layout:** `internal/controller → service → repository → storage`, with `domain` shared by all layers. `internal/device` simulates the guest's phone app, `internal/provider` simulates the SMS/email provider, `internal/notifier` holds the clients for both, `internal/app` wires everything, and `cmd/` holds the three binaries.

## HOW TO RUN

### With Docker (one command)

```bash
docker compose up --build
```

This starts the server on `:3000`, the simulated SMS/email provider on `:3001`, and two simulated phones running the app: **Ana** (`:4001`, loses 70% of her acks) and **Bob** (`:4002`, well behaved). **Carla**'s phone (`:4003`) is defined too but only starts when you ask for it (step 7).

Run the steps below in another terminal, in order. Each phone has `GET /inbox`, which shows what the guest has seen in the app; the provider has `GET /inbox/{sms|email}/{to}` for what each number or mailbox received. The confirmation code is only there, never in the `POST` response. Steps 1–7 use the app only; step 8 covers SMS and email.

**1. Happy path: book and get the confirmation**

```bash
curl -i -X POST localhost:3000/bookings -d '{"reservationId":"R1","guest":"bob@example.com"}'
# 201 {"reservationId":"R1","deliveries":{"app":"pending"}}  (no code here)
curl localhost:4002/inbox
# one notification; copy its confirmationCode
curl localhost:3000/<code>
# "deliveries":{"app":{"status":"delivered",...}}, guest masked as "b***@example.com"
```

**2. Idempotent POST**

```bash
curl -i -X POST localhost:3000/bookings -d '{"reservationId":"R1","guest":"bob@example.com"}'
# 200, same booking with its current status ({"app":"delivered"}): no new code, no second notification (Bob's inbox still has one)
curl -i -X POST localhost:3000/bookings -d '{"reservationId":"R1","guest":"ana@example.com"}'
# 409: that reservation belongs to another guest
```

**3. `GET /{code}` and input errors**

```bash
curl -i localhost:3000/<CODE IN UPPERCASE>   # 200: codes are case-insensitive
curl -i localhost:3000/abc                   # 400 invalid confirmation code
curl -i localhost:3000/zzzzz                 # 404 unknown confirmation code
curl -i -X POST localhost:3000/bookings -d '{"reservationId":"R9"}'   # 400 guest is required
curl -i -X POST localhost:3000/bookings -d 'not json'                 # 400 invalid JSON body
curl -i -X POST localhost:3000/bookings -d '{"reservationId":"R9","guest":"bob@example.com","phone":"123"}'   # 400 phone
```

**4. Lost acks: resent, but shown once**

```bash
for r in R2 R3 R4; do curl -s -X POST localhost:3000/bookings -d "{\"reservationId\":\"$r\",\"guest\":\"ana@example.com\"}"; done
# wait ~30s
docker compose logs ana
# "NEW notification shown to guest" once per booking, "ack failed, server will resend",
# then "duplicate suppressed, re-acking" for each resend
curl localhost:4001/inbox
# exactly three notifications, one per booking
```

`GET /<code>` for each one shows `delivered` once an ack gets through (it can say `pending` for a few more seconds).

**5. Phone off: the server keeps trying, and delivers when it comes back**

```bash
docker compose stop bob
curl -X POST localhost:3000/bookings -d '{"reservationId":"R5","guest":"bob@example.com"}'
# wait a few seconds
docker compose logs server | grep R5
# "delivery attempt failed" with attempt 1, 2, 3...
docker compose start bob
curl localhost:4002/inbox
# R5 is there within about a second of Bob starting: the phone re-registers and the server sends right away
```

**6. Server restart in the middle of the retries: nothing is lost**

```bash
docker compose stop bob
curl -X POST localhost:3000/bookings -d '{"reservationId":"R6","guest":"bob@example.com"}'
docker compose restart server
docker compose start bob
curl localhost:4002/inbox
# R6 arrives: the pending delivery was saved to disk and resumed after the restart
```

**7. A guest whose phone registers after the booking**

```bash
curl -X POST localhost:3000/bookings -d '{"reservationId":"R7","guest":"carla@example.com"}'
docker compose logs server | grep R7
# "guest has no registered device", retried
docker compose --profile late up -d carla
curl localhost:4003/inbox
# R7 arrives within about a second of Carla's phone registering
```

**8. SMS and email, and a number changed before the SMS arrives**

```bash
# Ana's old phone is off: the provider holds SMS for it, like a carrier would
curl -X PUT localhost:3001/recipients/sms/+5491111111111 -d '{"state":"unreachable"}'
curl -X POST localhost:3000/bookings -d '{"reservationId":"R8","guest":"ana@example.com","phone":"+54 9 11 1111-1111","email":"ana@example.com"}'
curl localhost:3001/inbox/email/ana@example.com
# one email with the code: its receipt was the ack. Copy the code.
curl localhost:3000/<code>
# "email":{"status":"delivered"}, "sms":{"status":"sent","to":"+***11"}: accepted, waiting for the receipt
curl -X PUT localhost:3000/bookings/R8/contact -d '{"phone":"+54 9 11 2222-2222"}'
# 200: the SMS channel now sends to the new number
curl localhost:3001/inbox/sms/+5491122222222
# one SMS with the code
curl localhost:3000/<code>
# "sms":{"status":"delivered","to":"+***22"}: acked by the new number's receipt
curl -X PUT localhost:3001/recipients/sms/+5491111111111 -d '{"state":"reachable"}'
curl localhost:3001/inbox/sms/+5491111111111
# the held SMS still arrives on the old phone: no provider can recall it (see CHANGE 1)
docker compose logs server | grep R8
# "receipt recorded, not the ack (old contact or repeated)": it changed nothing, and nothing was resent
curl -i -X PUT localhost:3000/bookings/R8/contact -d '{"phone":"+5491133333333"}'
# 409: the SMS was already delivered
```

A number the provider can't deliver to ends as `failed` and isn't retried; fixing the number with `PUT …/contact` sends again:

```bash
curl -X PUT localhost:3001/recipients/sms/+5490000000000 -d '{"state":"invalid"}'
curl -X POST localhost:3000/bookings -d '{"reservationId":"R10","guest":"bob@example.com","phone":"+5490000000000"}'
docker compose logs server | grep R10
# "provider could not deliver, not retrying" (Bob's app still got its push)
curl -X PUT localhost:3000/bookings/R10/contact -d '{"phone":"+5493333333333"}'
curl localhost:3001/inbox/sms/+5493333333333   # one SMS
```

**9. Guessing codes gets you blocked** (run it last: it blocks your IP's lookups for a minute)

```bash
for c in aaaa1 aaaa2 aaaa3 aaaa4 aaaa5 aaaa6 aaaa7 aaaa8 aaaa9 aaaa0; do curl -s -o /dev/null -w '%{http_code} ' localhost:3000/$c; done; echo
# 404 ten times
curl -i localhost:3000/<a real code>
# 429 Too Many Requests, Retry-After: <seconds>: blocked even for a real code until the minute is over
```

**Clean up:** `docker compose --profile late down` stops everything and drops the data.

**Tests without installing Go:**

```bash
docker run --rm -v "$PWD":/src -w /src golang:1.26-alpine go test ./...
```

### Without Docker

Requires **Go 1.26+**. No other dependencies.

```bash
go test -race ./...          # whole suite, including an end-to-end test over real HTTP
```

**Demo:** run each command in its own terminal.

```bash
# 1. SMS/email provider on :3001, and the server on :3000 (data in ./data); they share the receipt secret
PROVIDER_SECRET=dev-only-secret go run ./cmd/provider
PROVIDER_SECRET=dev-only-secret go run ./cmd/server

# 2. Ana's phone: starts offline for 5s and loses half of its acks
go run ./cmd/guest-device -guest ana@example.com -addr :4001 -data data-device/ana -offline-for 5s -ack-drop 0.5

# 3. Bob's phone: well behaved
go run ./cmd/guest-device -guest bob@example.com -addr :4002 -data data-device/bob

# 4. Create bookings
curl -X POST localhost:3000/bookings -d '{"reservationId":"R1","guest":"ana@example.com"}'
curl -X POST localhost:3000/bookings -d '{"reservationId":"R2","guest":"bob@example.com"}'
```

Watch the logs:
- **Server:** failed attempts (`guest has no registered device`) while Ana is offline, since a phone without signal can't register either; then retries until her ack gets through.
- **Ana's phone:** `registered with server` once it comes back online (which makes the server send right away), then `NEW notification shown to guest` once, then `duplicate suppressed, re-acking` for every resend.

Then check the results:

```bash
curl localhost:4001/inbox        # Ana's phone: exactly one notification
curl localhost:3000/<code>       # booking details; the code is in the inbox above
```

**Settings**
- Server env vars: `ADDR` (default `:3000`), `DATA_DIR` (default `data`), `PROVIDER_SECRET` (required), `PROVIDER_URL` (default `http://localhost:3001`), `PUBLIC_URL`, where the provider posts receipts (default `http://localhost:3000`).
- `dev-only-secret` in `docker-compose.yml` and above is for local runs only; a real deployment takes the secret from a secret store.
- Provider env vars: `ADDR` (default `:3001`), `PROVIDER_SECRET` (required). `PUT /recipients/{sms|email}/{to}` with `{"state":"reachable"|"unreachable"|"invalid"}` simulates a phone that is on, off, or doesn't exist.
- Device flags: `-guest` (required), `-addr`, `-server`, `-data`, `-endpoint`, `-offline-for`, `-ack-drop`.
- To start from scratch: `rm -rf data data-device`.

## CHANGE 1: SMS AND EMAIL

> Guests can now receive the code by SMS or by email. If a guest changes their contact before they acknowledge, the code must go to the new contact only, and the guest must still never receive the same confirmation twice.

### The approach in 5 lines

1. Every booking is delivered on each channel it has (in-app push, SMS, email). Each channel tracks its own status, current address and a contact version, so "never twice" holds per channel.
2. SMS and email go through a provider (a simulated Twilio/SendGrid). The server retries only until the provider accepts the message and never resends after that. The provider holds and delivers the message, and its signed delivery receipt is the ack.
3. Each accepted message is stored with the contact version it was sent to. Only a receipt for the current version counts as the ack, so a late receipt from the old contact changes nothing.
4. Changing the contact bumps the version and sends to the new contact only. The change is refused (409) once the channel is delivered, and briefly (409 + Retry-After) while a provider call is in flight, so nothing new goes to the old contact after a change.
5. Limitation: a message the provider already accepted can't be recalled (Twilio and SendGrid only cancel scheduled sends, at least 10–15 minutes ahead). The old contact may still get it, and we accept that rather than delay every confirmation.

### What can't be done, and what we chose

A message the provider has accepted can't be stopped. If the guest changes their number after the provider accepted the SMS to the old one and before its receipt, that SMS may still arrive on the old phone. In that window no design keeps both rules: sending to the new number may reach the guest twice (if the old number is still theirs), and not sending breaks "new contact only".

We looked for a way to cancel it:
- **Twilio** can only cancel a message while it is `scheduled`; scheduling must be at least 15 minutes ahead, through a Messaging Service. Once a message is `queued` or later, cancelling fails with error [30409](https://www.twilio.com/docs/api/errors/30409). There is no way to change its recipient. ([Message Scheduling](https://www.twilio.com/docs/messaging/features/message-scheduling), [Messages resource](https://www.twilio.com/docs/messaging/api/message-resource))
- **SendGrid** can cancel or pause only scheduled sends, by `batch_id`, and no later than 10 minutes before `send_at`; an email sent without a `batch_id` can't be cancelled. ([Cancel scheduled sends](https://www.twilio.com/docs/sendgrid/api-reference/cancel-scheduled-sends), [Canceling a scheduled send](https://www.twilio.com/docs/sendgrid/for-developers/sending-email/stopping-a-scheduled-send))

So cancelling would mean delaying every confirmation by 10–15 minutes, which is too slow for a booking confirmation.

The options, for a change that lands while waiting for the old message's receipt:

| | What happens | What breaks if the old message arrives |
|---|---|---|
| **A. Accept the change** (chosen) | Send to the new contact | "Never twice", but only if the old contact still reaches this guest |
| B. Refuse until the receipt | Don't send to the new contact | "New contact only"; and a phone that is off for days blocks the change for days |
| C. Refuse for a few minutes, then accept | B, then A | Same as A, with more moving parts |
| Schedule every message and cancel on change | Nothing reaches the old contact | Every confirmation arrives 10–15 minutes late |

We chose **A** because of why people change contact. Usually the old one was wrong or doesn't work (a typo, a lost phone, a dead mailbox): the old message never reaches them, and A gives exactly what the requirement asks. When the old contact works and is theirs, the SMS arrives in seconds, almost always before they could change it. The guarantees are:
- After a change is accepted, nothing new is sent to the old contact.
- Only a receipt for the current contact counts as the ack; an old one changes nothing.
- On each channel the guest gets the confirmation once. There are two exceptions: the window above, which no provider lets us close, and a send whose outcome the server never learned (a timeout, or a crash right after the provider accepted it), which is retried (see NOT BUILT → *Provider idempotency*).

### Other trade-offs

- **The ack for SMS and email is the provider's receipt, not something the guest does.** It is the closest thing to "the device acknowledges it arrived" that SMS and email have (Twilio's `delivered` status callback, SendGrid's `delivered` event). The in-app push keeps the device ack from the first version.
- **Retry only until the provider accepts.** Errors from the provider (5xx, a network failure, `429`, `401`/`403` while a key is rotated, `408`, `425`) are retried with backoff. Any other `4xx` (e.g. an invalid number) fails that channel for good, and an `undelivered` receipt does too; nothing resends on its own, so a failed channel can only be revived by `PUT …/contact` (the same address is fine).
- **A change during a provider call is refused for a few seconds** (`409` + `Retry-After`) instead of accepted, because until the call returns we don't know whether the provider took the message. This keeps the promise "after a change, nothing new goes to the old contact".
- **Receipts are authenticated.** The provider signs each one with an HMAC of the body (like `X-Twilio-Signature`), checked in constant time; unsigned receipts get `401`. Receipts for unknown, old or repeated messages get `200` (providers retry anything else), except one that arrives before its send was even recorded, which gets `503` so the provider tries again.
- **Contacts are normalized**: emails lowercased, phones as `+` and 7–15 digits, so `+54 9 11 2233-4455` and `+5491122334455` are the same number.
- **Channels aren't chosen by the guest**: every channel with a contact is used (see NOT BUILT → *Channel preferences*).

### How it was reached

The first idea was to resolve the contact right before each send. Then we found that a send already handed off can't be recalled, so we tried a two-phase protocol where the device shows the code only after the server accepts its ack. That works for an app, but not for SMS or email, whose text is read on arrival. Re-reading the original brief (retry until the guest's device acks) and the providers' docs led to the design above. An independent approach we compared (a queue that carries only the booking id, an atomic `PENDING → PROCESSING` claim, and freezing the destination while sending) matches this design. It treated "sent" as final, though, which doesn't retry until delivered, and it didn't cover the window between arrival and receipt.

## ASSUMPTIONS

**Delivery**
- **Channels:** SMS and email are described in [CHANGE 1](#change-1-sms-and-email); everything below is about the in-app push, which works as before.
- **Channel:** a simulated push. Each guest's app registers an HTTP endpoint (`PUT /devices`), standing in for an FCM/APNs token, and the server POSTs the confirmation there. I picked push over email because email can't give a real device ack. I picked it over SSE or polling because with those, retrying depends on the client being connected, and the brief asks the server to keep trying.
- **Protocol:** the server sends `POST <endpoint>` with JSON `{"confirmationCode","reservationId","guest"}` and a 3s timeout. Any `2xx` means the phone took it; anything else, a timeout or a dropped connection is a failed attempt. The phone answers `202` and then acks with `POST /deliveries/{code}/ack`.
- **Simulated guest:** `cmd/guest-device` is a separate process that plays the guest's phone. It registers as soon as it has a connection, shows each new confirmation once, and keeps its inbox on disk, so dedup survives a restart. To simulate a bad network, `-offline-for` drops connections without answering (like losing signal) and then comes back online, and `-ack-drop` loses a share of the acks. `GET /inbox` shows what the guest has seen.
- **Ack is separate from transport.** A `2xx` from the device only means "handed over". The confirmation is `delivered` only when the device calls the ack endpoint. Only someone who received the code can ack it.
- **"Never receive the same confirmation twice":** exactly-once delivery over a network isn't possible (an ack can always get lost), so delivery is **at-least-once + an idempotent receiver**. The device's inbox dedups by code, is persisted, keeps the original and re-acks duplicates. The guest sees and keeps one notification.
- **Retries never give up**, as the brief asks, but they slow down. Exponential backoff with jitter: the first attempt goes out right away, then up to 30s apart for the first 5 minutes ("fast phase", for short drops like an elevator), then up to 15 minutes apart ("waiting for device", for a phone that is off).
  - Before each send the booking is leased for 2× the send timeout, so two sends of one booking never overlap and a crash mid-send still leaves a retry scheduled.
  - A guest with no registered device counts as a failed attempt and is retried. If they register days later, they still get the push then: the brief asks for eventual delivery, so nothing expires (see NOT BUILT → *Stale confirmations*).
- **Reconnecting brings the confirmation right away.** The server can't tell "no signal for 5 minutes" from "phone off for 3 days"; the phone can. When the app gets its connection back it re-registers (`PUT /devices`, the same call it makes on start), and the server makes that guest's pending deliveries due immediately and wakes the worker. A phone that was offline for 10 minutes gets its confirmation within about a second of reconnecting, not on the next slow retry. The slow retries stay as a safety net in case that signal is lost.
  - A reconnect that lands while a send is in flight never starts a second, overlapping send; if that send fails, the next attempt goes out right after it.
- **The device is looked up on every attempt**, so a guest who switches phones gets the next retry on the new one. One device per guest; the latest registration wins.

**Data**
- **The booking is its own outbox.** The delivery state lives inside the booking record and is saved atomically with it, so there is no separate outbox table.
- **Storage is "async" the Go way.** Every repository method takes a `context` (cancellable I/O). Data is kept in memory and every write is saved to a JSON file before returning: temp file + `fsync` + `rename`, all-or-nothing. One server process owns a data directory.
- **Codes:** 5 characters from `[a-z0-9]` via `crypto/rand`, so they can't be guessed from earlier ones, and case-insensitive for the guest. The repository enforces uniqueness under a lock, with up to 10 regeneration attempts on collision. 36⁵ ≈ 60M codes.

**API**
- **`POST /bookings` is idempotent per `reservationId`.** A retried POST returns the same booking and never creates a second code. The same `reservationId` with a different guest is a caller bug, not a retry, so it gets `409 Conflict`. A retried POST with a different `email` or `phone` returns the booking as it is: contacts are changed with `PUT …/contact`, never by a repeated POST.
- **Response shapes changed in change 1.** `POST /bookings` returned `"status"` and `GET /{code}` returned `"delivery"`; both now return `"deliveries"`, one entry per channel. Bookings saved in the old format are read as the app channel.
- **`guest` is a free-form id** for the in-app push (the app registers under it), matched case-insensitively. `email` and `phone` are validated and normalized.
- **`GET /{code}` returns a public view.** The guest and contacts are masked (`a***@example.com`, `+***55`) and only each channel's status is shown. Attempt counts, errors and the message history stay internal.
- **`GET /{code}` is public by code, as the brief asks, so the code is the credential.** There is no real authentication (see NOT BUILT → *Auth*); the limit below is only a stopgap against guessing. To slow down guessing, a client (by IP) that looks up 10 unknown codes within a minute gets `429` with `Retry-After` for every lookup until that minute is over. Malformed and existing codes don't count. The IP is the connection's address; `X-Forwarded-For` is ignored, because trusting it without a known proxy would let anyone pick their own IP. IPv6 clients are counted per `/64`, since one host can rotate through a whole `/64`.
- **No UI.** The brief says it's optional.

## NOT BUILT

- **Auth.** Nothing is authenticated, and this is the biggest thing missing for production: it needs a real authentication system (guest accounts and sign-in in the app, sessions or tokens, service credentials for the booking system), not patches per endpoint. The `GET /{code}` limit below is not authentication; it only slows down guessing. The gaps, by how bad they are:

  | Endpoint | Who can call it today | What an attacker can do | In production |
  |---|---|---|---|
  | `PUT /devices` | anyone | Register their own phone with someone else's contact and receive that guest's confirmations, code included. Arbitrary URLs also allow SSRF (making the server call internal addresses), and registering brings deliveries forward, so it can force resends. | The guest signs in to the app; the device is registered for the signed-in guest, not for the contact in the body. Real push tokens instead of URLs, and a per-guest cooldown on "bring forward". |
  | `PUT /bookings/{reservationId}/contact` | anyone who knows the reservation id | Point the confirmation at a contact they control before the guest acks; the code then goes to them only. | Service-to-service auth: only the booking system changes a contact, after the guest proved who they are there. |
  | `POST /deliveries/{code}/ack` | anyone with the code | Mark as delivered a confirmation the guest never got. | Accept acks only from the device registered for that booking's guest. |
  | `GET /{code}` | anyone with the code, or who guesses it | See the reservation id, date and status (contact masked). | Two levels, like airlines: the code alone shows only the status; code + a second factor (the guest's email, or the signed-in guest) shows the booking. Rate limiting is built (see ASSUMPTIONS). |
  | `POST /bookings` | anyone | Create fake bookings and fill the code space. | Service-to-service auth for the booking system (API key or mTLS). |
- **Stronger protection against guessing codes.** A 5-character code is a weak secret: with 1M bookings, 1 in 60 random codes hits. The per-IP limit slows one client down, but many IPs (a botnet) still get 10 tries a minute each, and blocks are in memory, so they reset on restart and aren't shared between servers. Accepted limits of this version: everyone behind one NAT or proxy shares a counter, so one guesser blocks them all; a fixed window allows up to 20 misses around its edge; parallel misses can overshoot the limit slightly; and the counter map has no size cap (one entry per client, dropped once a minute). Next steps: the second factor above, a global miss rate alarm, longer codes, and a shared store (e.g. Redis) for the counters.
- **Channel preferences.** Every booking is delivered on all three channels (in-app push, SMS and email), each one independently. "Never twice" holds per channel: the guest gets at most one confirmation in the app, one by SMS and one by email. Next step: the guest picks which channels they want, and only those are used.
- **Code recycling.** Codes are never freed. As the space fills up, collisions grow, and once it's full creating a booking returns `503`. A fix is freeing codes after checkout plus a grace period, but that relaxes "unique" to "unique among active bookings", which is a product decision.
- **Storage that scales.** Every write rewrites the whole JSON file. Finding due deliveries scans every booking. The `fsync` runs under the write lock, so reads wait during writes. Only one process can use a data directory. Next step: an append-only log, or a real database with a unique index.
- **Scale: many guests offline at once.** The slow phase keeps 100k phones that are off at roughly 110 attempts per second instead of ~4,500 at a 30s cap, but this design still wouldn't carry that. Each attempt is two writes and every write rewrites the whole JSON file (~35MB at 100k bookings) under the lock; the worker sends 8 at a time with a 3s timeout; and the due list comes from scanning every booking in map order, so a new booking can wait behind a backlog of dead phones. In order of impact: a real database with an index on the next attempt and batched claims (`SELECT … FOR UPDATE SKIP LOCKED`) so several workers can run; first attempts kept apart from retries so new bookings never queue behind them; much higher send concurrency; and a push provider (FCM/APNs) that stores and forwards, so the server isn't the one retrying dead phones at all.
- **Smarter scheduling.** The worker polls every second and claims due bookings one by one; a timer to the earliest due delivery would avoid polling.
- **Operations.** No metrics, no alerting on deliveries stuck for many attempts, no dead-letter handling.
- **Multiple devices per guest.** Dedup is per device, so if a guest switches phones right after an ack was lost, the confirmation could show again on the new phone.
- **Provider idempotency.** A timeout on the provider call is retried, and so is a send the provider accepted if the server crashes before saving it. If the provider did create that message, the guest gets it twice on that channel. Neither the Twilio nor SendGrid send APIs take an idempotency key that I know of. A fix would be to look up recent messages to that recipient before retrying.
- **Stale confirmations.** A guest who books without the app and registers a phone days later gets the push at that moment, possibly after the stay or long after the SMS or email told them. That's confusing; I kept it because the brief asks for eventual delivery. What I'd build instead:
  - **The booking shown in the app** when the guest opens it or signs in (fetched, not pushed), so a late install shows "confirmed" with the code instead of a notification out of the blue.
  - **Push only while it is timely**: drop it once SMS or email has confirmed, or after an expiry (better, the check-in date, which today's API doesn't take). An expired delivery would show as `expired` instead of retrying forever.
- **Root-level routes.** `GET /{code}` sits at the root as in the brief, so any single-segment GET (e.g. `GET /bookings`) returns `400` instead of `404`.

## AI LOG

### Tools and way of working

- **Claude Code** (model Claude Opus 5.5) as a pair programmer in the terminal.
- Independent review sub-agents on the diffs: standards, spec fidelity, danger, plus simplification, efficiency and "altitude" (is a fix at the right depth).
- `GET /{code}` and the reconnect wake-up were built with a `feature-flow` workflow:
  1. A short design Q&A.
  2. A written spec (`docs/specs/get-booking-by-code.md`, `docs/specs/wake-on-reconnect.md`).
  3. Test-first slices (3 and 4), each reviewed by 2–3 agents and verified before committing.
  4. A final integration review (APPROVE for both).
- I worked in small steps. I defined each step, read the result, asked questions until I could defend it, and asked for changes before moving on. The AI wrote most of the code; the design decisions below were mine.

### Decisions I drove

| What I said / asked | What changed |
|---|---|
| Use Go, build it step by step | Stdlib-only Go 1.26, one endpoint at a time |
| "I don't like the code revolving around the filesystem" | Repository pattern; the disk sits behind a `Persister` interface |
| "Adding the generic table got too tangled" | Dropped a generic `Table[T]` mini-DB for concrete repositories |
| Asked for a controller that validates requests, and folders per layer | `controller → service → repository → storage` + `domain` |
| Compared channels: email vs SSE vs polling vs push | Simulated push + separate ack endpoint |
| "Do we need outbox/inbox tables?" | No tables. Delivery state lives inside the booking; the inbox is the device's dedup. |
| "Can two notifications arrive at once? Did you test the user only gets one?" | Showed the guarantee wasn't proven yet. Built the deduplicating device inbox and an end-to-end test. |
| "A global device URL isn't production code, every guest has their own device" | Per-guest device registration, resolved on every attempt |
| Questions to understand trade-offs: RWMutex vs Mutex, why the in-memory persister locks, "what happens past 60M bookings?", "don't we need mutexes here?" | Surfaced code-space exhaustion and the code-guessing risk → masked guest on `GET /{code}` |
| Decided the `GET /{code}` contract: path, fields, masking, 400/404, no rate limit for now | Spec + implementation |
| Asked to use the review agents and the feature flow | Independent reviews on every diff |
| "Is all this logic in `cmd/guest-device/main.go` needed?" / "Why not the same server?" | Trimmed flag handling; kept the phone as a separate process so "unreachable" and independent restarts are real |
| "A push days after registering, when they already know it's confirmed, is confusing" | Kept eventual delivery as the brief asks; documented email + in-app booking + push expiry as the production design |
| "With the code, anyone can see the booking" → I chose to document auth per actor and build a per-IP limit on unknown codes, and reviewed the result | Auth table in NOT BUILT; `429` after 10 unknown codes a minute |
| "Do we have idempotency keys?" | Found that a reused `reservationId` for another guest returned a silent `200`; now `409 Conflict` |
| Change 1: "When you say it's sent but not shown, how is that possible with an SMS or an email?" | Dropped the two-phase protocol for SMS/email: their text is read on arrival |
| Change 1: "The confirmation is the message, SMS or email, not only the code"; then the original brief's wording on the ack | "Never twice" counts messages per channel; the ack stays the device's / provider's receipt, and the server keeps retrying until it |
| Change 1: "If it's still pending, maybe Twilio/SendGrid let us cancel it" | Researched both APIs: only scheduled messages can be cancelled (see CHANGE 1) |
| Change 1: compared another assistant's proposal | Took "freeze the destination while sending" (`409` + `Retry-After`) |
| Change 1: "SMS and email shouldn't retry, a third party guarantees delivery"; chose option A; "never twice is per channel"; keep the in-app push, all three channels on | The design in CHANGE 1 |
| "Can't the backoff get huge if they're offline a long time?" → "what if 100k users are retrying?" → "what if the device is registered but had no connection for a long time?" | Worked out the load numbers; designed the slow "waiting for device" phase plus re-registration as the sign of life. I set the acceptance test: back online after 10 minutes → confirmation right away. |

### Where the AI got it wrong, and how it was caught

- **Constraint-order bug.** The generic table checked the primary key before the reservation index, so a repeated POST could return `503`. Caught by the tests.
- **Fix at the wrong depth.** The first fix for that bug was a fast path in the service, and a review showed the concurrent race was still there. The real fix was to make `reservationId` the primary key.
- **Overlapping sends.** With a backoff shorter than the send timeout, two sends of the same booking could run at once. Caught while writing the test for it.
- **Retry schedule mixed with the lease.** Retries waited an extra send timeout. Flagged by the altitude review and fixed by separating the lease from the backoff.
- **A reported fix that wasn't there.** While separating the send lease from the retry schedule, the implementing agent reported that it cleared the lease after each attempt; it didn't, which silently delayed first retries by ~5s. Two reviewers caught it independently; I verified it in the code and added a test that fails without the fix. Since then I check key claims in the code myself before review.
- **A spec rule that could not work.** My own spec said to detect "a reconnect during a send" by comparing the schedule with the lease, but while a send is in flight the schedule is always in the past. Spotted while briefing the slice; the spec now records the correction and the rule that replaced it.
- **Tests that could pass without testing anything.** The first end-to-end reconnect test passed even with the reconnect removed (a normal retry delivered anyway); found by forcing it red, then hardened with a precondition. Another test could fail by chance on a jittered retry; made deterministic.
- **A simplification that broke shutdown.** Asked to trim `cmd/guest-device/main.go`, the AI proposed replacing the shutdown `select` with a goroutine; that would have let the process exit before in-flight requests finished. Caught on re-reading before committing and reverted.
- **A hard-coded status.** `POST /bookings` always answered `"status":"pending_delivery"`, even for a repeated POST of a booking already delivered. Found while running the README walkthrough literally; it now returns the real status.
- **Change 1, a design built on the wrong premise.** The first design made the device show the code only after its ack was accepted, which can't work for SMS or email (their text is read on arrival). I caught it by asking how that works with a real SMS. It was rebuilt on a provider plus receipts.
- **Change 1, bugs found by review.**
  - Changing A→B→A sent A a second SMS.
  - A `429` from the provider failed the channel for good.
  - A failed channel couldn't be revived with the same number.
  - A late receipt could downgrade a delivered message.
  - The provider's receipt could arrive before the send was recorded, and was then ignored for good. The end-to-end test caught this one.

  Each one was fixed with a test that fails without the fix.
- **Details:** times saved in mixed time zones, a leftover import, and comments that were too long and noisy (I asked to cut them down).

### How I verified it

- `go test -race` on every change; 100 tests (136 with subtests), timing-sensitive packages re-run 5–10 times to rule out flakiness.
- `testing/synctest` (virtual clock) to test minutes of retries deterministically.
- End-to-end tests with a real server and real devices over HTTP: lost acks plus a device that starts offline (each guest ends with exactly one notification, and `GET /{code}` shows `delivered` with a masked contact), and a phone that is offline past the fast phase, reconnects and gets its confirmation within about a second.
- Manual runs of the binaries with chaos flags.
- The Docker walkthrough in HOW TO RUN, run by copying its commands literally from a clean start; every case gave the documented result.
- Mutation checks: I broke the lease, and later the unknown-code counting, on purpose and confirmed the tests fail. For change 1, three more: counting an old receipt as the ack, allowing a change during a send, and resending after the provider accepted.
- Change 1 end to end, with the real server and provider binaries: old phone off, number changed, new number acked by its receipt, the held SMS reaching the old phone later and its receipt ignored, `409` after the ack.
- The `GET /{code}` limit got its own standards and danger reviews; the IPv6 `/64` keying came from that review, and the accepted limits are listed in NOT BUILT.
- Every commit builds and passes its tests on its own.

### What I reviewed myself

I didn't read every line the AI wrote with the same care. What I did:

- **Architecture and layering.** Read the package layout and the repository/persister split, and rejected the first two versions: filesystem-centric code, then a generic mini-DB that was too tangled.
- **Concurrency.** Read the locking in the repositories and persisters and asked about each choice (`RWMutex` vs `Mutex`, why the in-memory persister locks, whether a path was missing a lock) until I could explain it.
- **The delivery guarantee.** Questioned whether two sends could overlap and whether the guest really sees only one notification; that is what led to the device inbox and the end-to-end test. I went through how offline delivery and dedup are tested.
- **Retry behaviour.** Questioned the backoff for long outages and at 100k offline guests, and set the acceptance test for reconnecting after 10 minutes.
- **Production-readiness of details.** Flagged a global device URL as not production code; questioned whether all the logic in `cmd/guest-device/main.go` was needed and why the phone runs as a separate process; asked about idempotency keys, which surfaced the silent `200` for a reservation reused by another guest (now `409`).
- **Auth and the `GET /{code}` limit.** I decided the scope (document auth per actor, build only the per-IP limit), and reviewed the limiter and its tests.
- **This README**, against the brief's requirements.

What I relied on the review agents and the tests for, rather than reading line by line: the test files, the JSON persistence details (temp file + `fsync` + `rename`), and the device simulator internals.

## TIME SPENT

3 hours
