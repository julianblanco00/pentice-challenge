# Spec: GET /{code} — booking details by confirmation code

Baseline: 67bace61b687fead976543f4e351754c97551d1f
Branch: main

## Problem Statement

The challenge requires `GET /:code` to return a JSON object with the booking details for a confirmation code, e.g. `GET http://localhost:3000/a2b34 → {"reservationId": "R123", ...}`. Today there is no read endpoint. The code is a 5-character secret, so whoever guesses one would see the booking: the response must not leak the guest's full contact.

## Solution

`GET /{code}` at the root path returns the booking's public details: confirmation code, reservation id, a masked guest contact, creation time, and the delivery status (pending/delivered, and when it was delivered). Codes are case-insensitive and trimmed, like the ack endpoint. A malformed code answers 400 and an unknown code answers 404, both as `{"error": "..."}`.

## User Stories

1. As the booking system, I want to look up a booking by its confirmation code, so that I can show its details.
2. As a guest, I want my code to work regardless of letter case or surrounding spaces, so that typing it is forgiving.
3. As a client, I want a 400 for a malformed code, so that I can tell typos from unknown codes.
4. As a client, I want a 404 for a well-formed code that matches no booking, so that I know it doesn't exist.
5. As a guest, I want my contact masked in the response, so that someone guessing codes cannot harvest emails or phone numbers.
6. As the booking system, I want to see whether the confirmation reached the guest (pending/delivered and when), so that I can follow up.
7. As the operator, I do not want internal delivery fields (attempts, next attempt time, last error) exposed, so that infrastructure details (URLs, network errors) don't leak.
8. As a maintainer, I want the API response to be its own type, so that changing the domain model doesn't silently change the public API.

## Implementation Decisions

- **Route:** `GET /{code}` on the existing router, next to `POST /bookings`, `PUT /devices` and `POST /deliveries/{code}/ack`. `GET /bookings` falls into `{code}` and returns 400 (invalid format); accepted.
- **Layers:** controller → `BookingService.FindByCode(ctx, code)` → `BookingRepository.FindByCode`. The service stays thin. It expects a normalized, valid code (validated by the controller, consistent with `CreateBookingInput`).
- **Validation (controller):** `domain.NormalizeCode` (trim + lowercase), then `domain.ValidCode`. Invalid gives 400 `{"error":"invalid confirmation code"}`. `domain.ErrNotFound` gives 404 `{"error":"unknown confirmation code"}`. Any other error gives 500 `{"error":"internal error"}` and is logged.
- **Response contract (200, JSON):**
  ```json
  {
    "confirmationCode": "a2b34",
    "reservationId": "R123",
    "guest": "a***@example.com",
    "createdAt": "2026-12-29T00:00:00Z",
    "delivery": { "status": "delivered", "deliveredAt": "2026-12-29T00:00:05Z" }
  }
  ```
  `deliveredAt` is omitted while pending. No `attempts`, `nextAttemptAt` or `lastError`.
- **Masking (`domain.MaskContact`, pure function):**
  - Email (`local@domain`, one `@` with non-empty parts): first character of the local part + `***` + `@domain` (e.g. `ana@example.com` → `a***@example.com`).
  - Anything else (phone, free text): if longer than 4 characters, first character + `***` + last 2 characters (`+5491122334455` → `+***55`). Otherwise `***`.
  - Masking is applied in the controller when building the response (a presentation decision); the function lives in `domain` so it is reusable and unit-tested.
- **Enumeration:** not rate-limited in this feature (documented in README NOT BUILT). Masking is the mitigation in scope.

## Testing Decisions

- Test external behavior only, through public interfaces.
- **Seam 1, HTTP (highest):** the existing controller test harness (`httptest` server over `controller.NewRouter` with in-memory repositories and a fixed code generator `a2b34`). Covers: 200 with exact public fields and a masked guest; `deliveredAt` absent while pending, present after an ack; case-insensitive and trimmed lookup (`A2B34`); 400 for malformed (`bad!`, wrong length); 404 for unknown well-formed (`zzzzz`); no internal fields in the body (`attempts`, `nextAttemptAt`, `lastError`, the full email).
- **Seam 2, domain unit:** table test for `MaskContact` (email, short local part, phone, short string, empty, malformed email like `@x.com` or `ana@`).
- **End-to-end:** extend the existing `internal/app` test to `GET /{code}` after delivery and assert `delivery.status == "delivered"` with a masked guest.
- Prior art: `internal/controller/booking_controller_test.go` (`TestAckDelivery` table style), `internal/domain/code_test.go`.

## Out of Scope

- Rate limiting or lockout against code enumeration.
- Authentication on the lookup.
- Exposing delivery attempts or errors.
- Any change to delivery, devices or storage.

## Accepted Findings

- internal/domain/contact.go (standards): bare literals 4 and 2 in the generic mask. Accepted: they are the spec's rule ("longer than 4 … last 2 characters"), stated once in a one-function file.
- internal/domain/contact.go (standards): a 5-char non-email shows 3 of 5 chars. Accepted: prescribed by the spec masking rule; contacts are emails or phones in practice.
- internal/domain/contact_test.go (standards): case name "two at signs" hides that it uses the generic branch. Accepted: cosmetic; the expected value documents the behavior.
- internal/domain/contact_test.go (standards): `@x.com` → `@***om` pinned as expected output. Accepted: spec-compliant fallback for a malformed email; pinning it documents the edge case.
- internal/controller/booking_controller_test.go (standards+spec): masked guest asserted only as "changed", not the literal. Accepted: MaskContact is pinned by its unit test; slice 3 (end-to-end) asserts the literal `a***@example.com`.
- internal/controller/booking_controller_test.go (standards): get/post helpers share shape; TestGetBookingDeliveryState checks pending, ack and delivered in one test; io.ReadAll error ignored in a helper. Accepted: cosmetic test-style nits.
- internal/controller (spec, minor): the 500 path is untested. Accepted: not in Testing Decisions; the in-memory repos can't fail through the HTTP harness.
- internal/app/app_test.go (standards): assertLookup ignores the io.ReadAll error, checks several fields in one helper, and takes two adjacent string params. Accepted: test-style nits, same kind as the accepted controller ones; each check fails with its own named message.

## Checklist

- [x] 1. `domain.MaskContact` with unit tests (Seam 2).
- [x] 2. `BookingService.FindByCode` + `GET /{code}` controller handler, route, response type, validation and error mapping, with HTTP tests (Seam 1).
- [x] 3. End-to-end: assert `GET /{code}` after delivery in `internal/app` test.

## Flow Log
1. MaskContact | risk: low | rounds: 1 | review: accepted 4 standards nits | verifier: 53/53 pass | Jira: n/a | commit: 15f58f8 | next: item 2 GET /{code}
2. GET /{code} | risk: medium | rounds: 1 | review: accepted weak-assert (covered in 3), test-style nits, untested 500 | verifier: 45/45 tests, 58 incl. subtests | Jira: n/a | commit: 0bed67a | next: item 3 e2e
3. e2e GET after delivery | risk: low | rounds: 1 | review: accepted test-style nits | verifier: 45/45, e2e 5/5 | Jira: n/a | commit: b4e0f30 | next: final review

Final review: APPROVE (warnings: root catch-all GET returns 400 for any single-segment path, accepted; enumeration documented in README NOT BUILT)
