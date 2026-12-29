# Appointment alerts at /human

## Goal and boundaries

Let a visitor browse the next two weeks at Superhealth Koramangala and follow a doctor or specialty by email. The visitor completes booking on Superhealth. We never sign in there, hold a slot, take a patient ID, or change AI service status, ranking, team entitlements or subscriptions.

## Shape and precedents

- Reuse the account session, Google return path, site layout, mail transport, daily mail budget, GoFr cron and Dodo signed event inbox. No second login, crawler per user, billing provider or mail queue.
- One shared poll reads the public directory and bounded, batched availability pages. Only a complete snapshot can trigger mail. Keep the last good view with a stale warning. Keep one shared polling lease.
- Watches belong to a user. Match in chronological order and send to the account mailbox. Stopping a watch leaves the account's usage intact. A unique key covers the account, doctor, local date and start time even if the provider changes the slot ID. A second key limits usage across watches. A failed send releases its claim. Use the same delivery key on retry.
- One free email ever per account. A one-time ₹99 pass lasts 336 hours from confirmation and permits the first ten distinct matches per calendar day in India. No renewal. An unused free email remains after expiry. Separate test checkouts from live purchases. Follow the sponsor checkout precedent of matching a signed payment to a saved session.
- Keep watch choices out of analytics and query strings. Persist identifiers and usage hashes, cascade on account deletion. Email contains appointment details. No booking history.

## Review and rollout

Leave HUMAN_APPOINTMENTS off until the operator confirms permission and polling limits with the provider, reviews privacy and refund terms, and verifies email capacity. A provider schema change or rate limit can interrupt monitoring. Set HUMAN_APPOINTMENTS=on on the main server with simulated probes off. Use the same feature and billing settings on every web replica so any of them can accept callbacks. Use existing Google and mail settings. Only configure DODO_PRODUCT_HUMAN after verifying a dedicated one-time, tax-inclusive INR 99 product with currency switching and discounts disabled. Use existing Dodo test mode and an administrator first. Verify payment, replay, refund and expiry before selling. A redirect never grants access.

## Acceptance and rollback

Test partial feeds, pagination, duplicate openings, overlapping rules, daily limits at midnight IST, expiry, failed mail and signed payment routing. Check the site with and without a session. Disable sales by clearing the product setting. Honor outstanding passes before turning off polling. Leave additive tables in place on rollback.

## Source protection

All replicas compete for one MySQL lease. The winner makes at most 16 requests per scan, serially, at least three seconds apart. The cron runs once a minute for accounts with alerts remaining. With only visitors it refreshes at most once per ten minutes. With neither it stops. Cache the directory for six hours. Page views never fetch upstream. A missing database or failed lease means no outbound request. A timeout, bad payload or failed page discards the scan. Back off exponentially with jitter and honor longer Retry-After dates and seconds. A 429 pauses for at least one hour. An authorization failure pauses for at least a day. Only one scan may probe again.

- For a source outage, retain the last snapshot, pause mail and check the provider before the next automatic attempt.
- For a changed directory or repeated partial pages, disable polling and update fixtures before resuming.
- For a mail failure, check the site budget and mail provider. Failed sends release their quota and retry on a fresh scan.
