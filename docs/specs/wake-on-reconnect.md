# Spec: wake pending deliveries when the guest's device comes back

Baseline: e1dd0c2d1921a103cc76e26f2d09ce027e549238
Branch: main

## Problem Statement

A guest whose phone is registered but unreachable for a long time (phone off, a flight) keeps the server retrying every 15–30s forever. With many such guests the retries flood the worker and the storage, and new bookings wait behind them. And when the phone does come back, the guest still waits for the next scheduled retry instead of getting the confirmation right away.

## Solution

Deliveries that stay pending for a while are retried slowly ("waiting for device"), but never given up. When the phone gets its connection back, the app re-registers (`PUT /devices`, the same call it makes on start). That is the device's sign of life: the server makes that guest's pending deliveries due immediately and wakes the worker, so the confirmation arrives within about a second, whatever phase the retries were in.

Acceptance scenario: a guest loses connection, 10 minutes pass (slow phase, retries ~15 min apart), the phone reconnects and re-registers, and the guest receives the confirmation within seconds, without waiting for the next slow retry. They still see it only once.

## User Stories

1. As a guest whose phone was off for 10 minutes, I want my confirmation as soon as the phone reconnects, so that I don't wait up to 15 more minutes.
2. As a guest with a short drop (elevator, tunnel), I want retries every few seconds, so that a brief outage costs me seconds.
3. As a guest whose phone is off for days, I want the server to keep trying anyway, so that I still get my confirmation even if the reconnect signal is lost.
4. As an operator, I want long-offline devices retried slowly, so that thousands of unreachable phones don't flood the worker.
5. As a guest, I want a reconnect that happens while a send is in flight to never cause two simultaneous sends, so that the delivery guarantees hold.
6. As a guest, I want a reconnect during a failing send to still bring the next attempt forward, so that bad timing doesn't cost me the slow-phase wait.
7. As a guest, I want my reconnect to only affect my deliveries, so that other guests' schedules don't change.
8. As a guest, I want to still see each confirmation exactly once, even if the reconnect causes an extra send.
9. As an operator, I want backoff to stay within its cap no matter how many attempts a delivery has made, so that there is no overflow or busy loop.

## Implementation Decisions

- **Lease and backoff become separate fields.** `Delivery.LeaseUntil` (omitempty) marks a send in flight; `Delivery.NextAttemptAt` is only the schedule. A delivery is due when it is pending, `NextAttemptAt` is not after now, and `LeaseUntil` is not after now. Claim sets `LeaseUntil = now + 2*SendTimeout` and increments Attempts; recording the attempt clears `LeaseUntil` and sets `NextAttemptAt`. Old data without `LeaseUntil` loads as not leased.
- **Two retry phases, by age of the booking.** `DeliveryConfig` gains `FastWindow` and `SlowMaxBackoff`. While `now - CreatedAt < FastWindow` the backoff cap is `MaxBackoff`; afterwards it is `SlowMaxBackoff`. The exponential growth and the equal jitter (d/2..d) are unchanged, as is the overflow guard. Server defaults: FastWindow 5 min, MaxBackoff 30s, SlowMaxBackoff 15 min.
- **Expedite on registration.** The booking repository gains an operation that, for every pending booking whose guest matches (by `domain.GuestKey`), sets `NextAttemptAt = now` when it is in the future, or when a send is in flight (leased) and it is in the past. It never touches `LeaseUntil`. `DeliveryService` exposes `Expedite(ctx, guest)` that runs it and calls `Wake`. `DeviceService` takes an `onRegistered func(ctx, guest) error` callback, wired to `Expedite` in `app`; it runs after the device is saved. If it fails, the error is logged and registration still succeeds (the slow retries remain as a safety net).
- **A reconnect during a send is not lost.** When recording an attempt, if `NextAttemptAt` differs from (is later than) the value seen at claim, an expedite happened during the send, and the next attempt is scheduled for now instead of now + backoff.
  - *Correction during slice 3:* the original wording ("`NextAttemptAt` moved earlier than the lease") could not work: while leased, `NextAttemptAt` is already in the past (the delivery was due at claim), so it is always before the lease, and "set to now when in the future" would never fire mid-send. Hence the leased case in the expedite bullet and the compare-with-claim signal here. Known edge: an expedite at the exact instant of the claim, when the old schedule was that same instant, is not detected; the next retry then follows the normal backoff and still delivers.
- **The simulator models the app's connectivity callback.** In `cmd/guest-device`, when the device comes back online after `-offline-for`, it re-registers. The `device` package itself does not change.
- No new delivery status in the public `GET /{code}` view: "waiting for device" is an internal schedule, still `pending`.

## Testing Decisions

Good tests here check behavior from outside: when sends happen, how many, and what the guest ends up with. Not field values.

- **Seam 1, service with the virtual clock** (`internal/service/delivery_service_test.go`, existing `synctest` harness and fakes):
  - Acceptance: device unreachable, 10 minutes of virtual time pass, the device becomes reachable and the guest registers; it is delivered within a few seconds (far below SlowMaxBackoff).
  - Without a registration, after FastWindow the gap between attempts is between SlowMaxBackoff/2 and SlowMaxBackoff; before it, at most MaxBackoff.
  - Registering while a send is in flight never overlaps two sends, and if that send fails the next attempt happens right after it, not after a backoff.
  - Registering one guest doesn't bring forward another guest's delivery.
  - Backoff with a very large attempt count stays within the cap (no overflow, no zero wait).
- **Seam 2, end to end** (`internal/app/app_test.go`): a phone offline past a short FastWindow (test config), with a long SlowMaxBackoff, comes back and re-registers; it is delivered well before SlowMaxBackoff and its inbox holds exactly one notification.
- Existing tests, especially the lease/backoff timing test and no-overlap test, must stay green.

## Out of Scope

- Push-provider store-and-forward (FCM/APNs), a device-side pull of pending confirmations, a public "waiting for device" status.
- Storage that scales (indexed due queries, batched claims, multiple workers); documented in README NOT BUILT.
- Re-registration on a real OS connectivity callback; the simulator stands in for it.

## Accepted Findings

- internal/service/delivery_service_test.go (standards, slice 1): TestFailedAttemptRetriesAfterBackoffNotAfterLease hand-wires the harness instead of using newHarness. Accepted for now: slice 2 needs custom config too and will give newHarness a config parameter.
- internal/service/delivery_service_test.go (standards, slice 1): `neverAcks` declared between tests instead of beside fakeDevice. Accepted: cosmetic placement.
- internal/domain/booking.go (spec, slice 1): no test that old data without leaseUntil loads as not leased. Accepted: omitzero + the zero time.Time is "not leased" by construction in Due.
- internal/service/delivery_service_test.go (standards, slice 2): phase tests repeat setup and the gap loop; minimum counts (10, 60, 3 slow gaps) aren't derived from config; `cfg := phaseConfig` copied where unchanged. Accepted: test-style nits; each minimum only guards against a vacuous pass.
- internal/service/delivery_service.go (standards+spec, slice 2): FastWindow == 0 has no test; no guard for SlowMaxBackoff < MaxBackoff. Accepted: zero-value fallback is not in the spec and only keeps configs without the fields working; the server sets both.
- internal/repository/booking_repository.go ExpediteGuest via DeviceService.Register (danger Warning, slice 3): unauthenticated PUT /devices lets anyone who knows a guest contact bypass that guest's backoff and force sends plus a file rewrite. Accepted: the spec sanctions it ("the server makes that guest's pending deliveries due immediately"); lease untouched, guest-scoped, no-op when nothing pending. Slice 4 adds it to README NOT BUILT with a per-guest expedite cooldown as the fix.
- internal/service/device_service.go (standards, slice 3): NewDeviceService takes a bare `func(ctx, guest) error` callback (nil in controller tests). Accepted: the spec prescribes this callback shape.
- internal/service/delivery_service_test.go (standards, slice 3): ack-on-receive block and the `2*PollInterval + 1s` settle bound repeat across tests. Accepted: test-style nits, same kind as slice 2.
- cmd/guest-device/main.go (standards+spec, slice 4): registerUntilDone called twice with the same five arguments; the reconnect wiring in cmd has no unit test. Accepted: cosmetic; the spec only asks for the e2e test and cmd has no test files.
- internal/app/app_test.go (standards+spec, slice 4): booking/poll code repeats the other e2e test; real-clock 1s sleep and 2s deadline. Accepted: test-style nit; real HTTP can't use synctest (CLAUDE.md), and the margin against the 1-minute slow backoff is large.

## Checklist

- [x] 1. Separate lease from backoff (`LeaseUntil`), behavior unchanged; backoff-cap overflow test.
- [x] 2. Slow phase: `FastWindow` + `SlowMaxBackoff`, server defaults 5 min / 15 min, phase tests.
- [x] 3. Expedite on registration: repository operation, `DeliveryService.Expedite`, `DeviceService` callback, wiring, expedite-during-send rule; acceptance test (10 min offline → delivered in seconds), no-overlap and other-guest tests.
- [x] 4. Simulator re-registers on reconnect; end-to-end test of the reconnect; README updates (ASSUMPTIONS, NOT BUILT scale paragraph).

## Flow Log
1. Separate lease from backoff | risk: medium | rounds: 2 | review: fixed lease-not-cleared (no test caught it); accepted harness dup, placement, old-data test | verifier: 47/47, 67 incl. subtests | Jira: n/a | commit: d3e2866 | next: item 2 slow phase
2. Slow phase | risk: medium | rounds: 1 | review: accepted test-style nits, zero-value edge cases | verifier: 50/50, 70 incl. subtests | Jira: n/a | commit: fd8be8a | next: item 3 expedite on registration
3. Expedite on registration | risk: medium | rounds: 3 | review: fixed spec in-flight signal (spec corrected), 2 untested reqs, flaky test, readability; accepted unauth-expedite warning (README in 4), bare callback, test nits | verifier: 56/56, 83 incl. subtests, service 10/10 | Jira: n/a | commit: e56744e | next: item 4 simulator + e2e + README
4. Simulator + e2e + README | risk: low | rounds: 2 | review: fixed weak precondition assert; accepted dup args, real-clock e2e | verifier: 57/57, 84 incl. subtests, app 5/5, service 10/10, binaries re-register | Jira: n/a | commit: 2320343 | next: final review (README stays uncommitted draft)

Final review: APPROVE (warnings: a reconnect during a successful send can cause one extra resend, deduped by the device; the claim-instant edge documented in the slice-3 correction)
