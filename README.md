# Booking Confirmation Delivery

When a guest books, the server generates a unique 5-character confirmation code and delivers it to the guest's device out-of-band, never in the POST response. It keeps retrying until the device acknowledges it, even if the device is offline for a while, and the guest sees each confirmation once even if it is sent several times.

Go 1.26, standard library only, no database.

```
                 POST /bookings                      webhook (push)
  booking system ──────────────▶ server ─────────────────────────────▶ guest device
                                  │  ▲   retries with backoff until ack   │
                                  │  └──── POST /deliveries/{code}/ack ───┘
                 GET /{code}      │                PUT /devices (on app start)
  anyone ◀────────────────────────┘
```

| Endpoint | What it does |
|---|---|
| `POST /bookings` `{"reservationId","guest"}` | Creates the booking and a unique code. Returns `201`, or `200` if that reservation already exists (idempotent), or `409` if it exists for another guest. The code is **not** in the response. |
| `GET /{code}` | Public booking details: masked guest contact and delivery status. Case-insensitive. Returns `400` for a malformed code, `404` for an unknown one, and `429` after too many unknown codes from one client. |
| `PUT /devices` `{"guest","endpoint"}` | The guest's app registers where it receives confirmations (stands in for a push token). |
| `POST /deliveries/{code}/ack` | The device confirms receipt. Idempotent. |

**Layout:** `internal/controller → service → repository → storage`, with `domain` shared by all layers. `internal/device` is the guest phone simulator, `internal/app` wires everything, and `cmd/` holds the two binaries.

## HOW TO RUN

### With Docker (one command)

```bash
docker compose up --build
```

This starts the server on `:3000` and two simulated phones: **Ana** (`:4001`, loses 70% of her acks) and **Bob** (`:4002`, well behaved). **Carla**'s phone (`:4003`) is defined too but only starts when you ask for it (step 7).

Run the steps below in another terminal, in order. Each phone has `GET /inbox`, which shows what the guest has seen; the confirmation code is only there, never in the `POST` response.

**1. Happy path: book and get the confirmation**

```bash
curl -i -X POST localhost:3000/bookings -d '{"reservationId":"R1","guest":"bob@example.com"}'
# 201 {"reservationId":"R1","status":"pending"}  (no code here)
curl localhost:4002/inbox
# one notification; copy its confirmationCode
curl localhost:3000/<code>
# "delivery":{"status":"delivered",...}, guest masked as "b***@example.com"
```

**2. Idempotent POST**

```bash
curl -i -X POST localhost:3000/bookings -d '{"reservationId":"R1","guest":"bob@example.com"}'
# 200, same booking with its current status ("delivered"): no new code, no second notification (Bob's inbox still has one)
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

**8. Guessing codes gets you blocked** (run it last: it blocks your IP's lookups for a minute)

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
# 1. Server on :3000 (data in ./data)
go run ./cmd/server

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
- Server env vars: `ADDR` (default `:3000`), `DATA_DIR` (default `data`).
- Device flags: `-guest` (required), `-addr`, `-server`, `-data`, `-endpoint`, `-offline-for`, `-ack-drop`.
- To start from scratch: `rm -rf data data-device`.

## ASSUMPTIONS

**Delivery**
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
- **`POST /bookings` is idempotent per `reservationId`.** A retried POST returns the same booking and never creates a second code. The same `reservationId` with a different guest is a caller bug, not a retry, so it gets `409 Conflict`.
- **The guest contact is a free-form string** (email or phone) and isn't validated beyond length. It's matched case-insensitively.
- **`GET /{code}` returns a public view.** The guest is masked (`a***@example.com`) and only the delivery status is shown. Attempt counts and errors stay internal.
- **`GET /{code}` is public by code, as the brief asks, so the code is the credential.** There is no real authentication (see NOT BUILT → *Auth*); the limit below is only a stopgap against guessing. To slow down guessing, a client (by IP) that looks up 10 unknown codes within a minute gets `429` with `Retry-After` for every lookup until that minute is over. Malformed and existing codes don't count. The IP is the connection's address; `X-Forwarded-For` is ignored, because trusting it without a known proxy would let anyone pick their own IP. IPv6 clients are counted per `/64`, since one host can rotate through a whole `/64`.
- **No UI.** The brief says it's optional.

## NOT BUILT

- **Auth.** Nothing is authenticated, and this is the biggest thing missing for production: it needs a real authentication system (guest accounts and sign-in in the app, sessions or tokens, service credentials for the booking system), not patches per endpoint. The `GET /{code}` limit below is not authentication; it only slows down guessing. The gaps, by how bad they are:

  | Endpoint | Who can call it today | What an attacker can do | In production |
  |---|---|---|---|
  | `PUT /devices` | anyone | Register their own phone with someone else's contact and receive that guest's confirmations, code included. Arbitrary URLs also allow SSRF (making the server call internal addresses), and registering brings deliveries forward, so it can force resends. | The guest signs in to the app; the device is registered for the signed-in guest, not for the contact in the body. Real push tokens instead of URLs, and a per-guest cooldown on "bring forward". |
  | `POST /deliveries/{code}/ack` | anyone with the code | Mark as delivered a confirmation the guest never got. | Accept acks only from the device registered for that booking's guest. |
  | `GET /{code}` | anyone with the code, or who guesses it | See the reservation id, date and status (contact masked). | Two levels, like airlines: the code alone shows only the status; code + a second factor (the guest's email, or the signed-in guest) shows the booking. Rate limiting is built (see ASSUMPTIONS). |
  | `POST /bookings` | anyone | Create fake bookings and fill the code space. | Service-to-service auth for the booking system (API key or mTLS). |
- **Stronger protection against guessing codes.** A 5-character code is a weak secret: with 1M bookings, 1 in 60 random codes hits. The per-IP limit slows one client down, but many IPs (a botnet) still get 10 tries a minute each, and blocks are in memory, so they reset on restart and aren't shared between servers. Accepted limits of this version: everyone behind one NAT or proxy shares a counter, so one guesser blocks them all; a fixed window allows up to 20 misses around its edge; parallel misses can overshoot the limit slightly; and the counter map has no size cap (one entry per client, dropped once a minute). Next steps: the second factor above, a global miss rate alarm, longer codes, and a shared store (e.g. Redis) for the counters.
- **Code recycling.** Codes are never freed. As the space fills up, collisions grow, and once it's full creating a booking returns `503`. A fix is freeing codes after checkout plus a grace period, but that relaxes "unique" to "unique among active bookings", which is a product decision.
- **Storage that scales.** Every write rewrites the whole JSON file. Finding due deliveries scans every booking. The `fsync` runs under the write lock, so reads wait during writes. Only one process can use a data directory. Next step: an append-only log, or a real database with a unique index.
- **Scale: many guests offline at once.** The slow phase keeps 100k phones that are off at roughly 110 attempts per second instead of ~4,500 at a 30s cap, but this design still wouldn't carry that. Each attempt is two writes and every write rewrites the whole JSON file (~35MB at 100k bookings) under the lock; the worker sends 8 at a time with a 3s timeout; and the due list comes from scanning every booking in map order, so a new booking can wait behind a backlog of dead phones. In order of impact: a real database with an index on the next attempt and batched claims (`SELECT … FOR UPDATE SKIP LOCKED`) so several workers can run; first attempts kept apart from retries so new bookings never queue behind them; much higher send concurrency; and a push provider (FCM/APNs) that stores and forwards, so the server isn't the one retrying dead phones at all.
- **Smarter scheduling.** The worker polls every second and claims due bookings one by one; a timer to the earliest due delivery would avoid polling.
- **Operations.** No metrics, no alerting on deliveries stuck for many attempts, no dead-letter handling.
- **Multiple devices per guest.** Dedup is per device, so if a guest switches phones right after an ack was lost, the confirmation could show again on the new phone.
- **Stale confirmations and other channels.** A guest who books without the app and registers a phone days later gets the push at that moment, possibly after the stay or long after they knew the booking was confirmed. That's confusing; I kept it only because the brief asks for eventual delivery over one channel. What I'd build instead:
  - **Email at booking time** as the primary confirmation, since it doesn't need the guest to be online or have the app.
  - **The booking shown in the app** when the guest opens it or signs in (fetched, not pushed), so a late install shows "confirmed" with the code instead of a notification out of the blue.
  - **Push only while it is timely**: drop it once another channel has confirmed, or after an expiry (better, the check-in date, which today's API doesn't take). An expired delivery would show as `expired` instead of retrying forever.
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
- **Details:** times saved in mixed time zones, a leftover import, and comments that were too long and noisy (I asked to cut them down).

### How I verified it

- `go test -race` on every change; 62 tests (89 with subtests), timing-sensitive packages re-run 5–10 times to rule out flakiness.
- `testing/synctest` (virtual clock) to test minutes of retries deterministically.
- End-to-end tests with a real server and real devices over HTTP: lost acks plus a device that starts offline (each guest ends with exactly one notification, and `GET /{code}` shows `delivered` with a masked contact), and a phone that is offline past the fast phase, reconnects and gets its confirmation within about a second.
- Manual runs of the binaries with chaos flags.
- The Docker walkthrough in HOW TO RUN, run by copying its commands literally from a clean start; every case gave the documented result.
- Mutation checks: I broke the lease, and later the unknown-code counting, on purpose and confirmed the tests fail.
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
