# ADR-0010: Opt-in Codex reset scheduling: one-shot and expiry guard

**Status:** Accepted
**Date:** 2026-09-08, updated 2026-12-14 (persistent expiry guard added, issue #54) and 2026-12-25 (attempt records kept past expiry, refresh timer follows a delayed check)
**History:** [archive/ADR-0010-one-shot-codex-reset-history.md](archive/ADR-0010-one-shot-codex-reset-history.md)
**Applies to:** `cmd/dankaiusage`, `DankAIUsageWidget.qml`, settings
**Amends:** ADR-0008's read-only reset decision

Check scheduling and post-consumption usage refresh timing are amended by
[ADR-0015](ADR-0015-shared-usage-refresh-cooldown.md).

## Context

Earned Codex resets expire. Users want to use an available reset late enough to
retain their existing allowance, without missing its expiry. The Codex app
server documents `account/rateLimitResetCredit/consume`, including a credit
identifier, idempotency key, and explicit outcomes.

Users who hold several credits lose all but one to expiry unless they re-arm
the one-shot control before each expiry. Some users also want the expiry
fallback without the 99% trigger.

## Decision

Two independent controls, both off by default, share one helper state:

- **Auto-use one reset** (one-shot): arming selects the earliest-expiring
  available `codexRateLimits` credit whose identifier and future expiry are
  known. With no eligible credit, arming leaves it off; it does not opt into
  future credits automatically. It triggers at 99% general Codex usage,
  unless a known natural reset is within ten minutes; alternatively, it tries
  within ten minutes of the credit's expiry if there is general usage in a
  window whose natural reset time is known and still in the future. While
  the expiry guard is on, that fallback uses the guard window instead of ten
  minutes. It is
  persisted as off **before** its single attempt, so a crash, timeout, or
  failure cannot lead to an unattended second attempt; another attempt needs
  the user to re-arm. It never silently chooses a replacement credit.
- **Use resets before they expire** (expiry guard): stays on until turned
  off, and needs no credit to be turned on. It never uses the 99% trigger. On
  each check it selects the earliest-expiring eligible credit, skipping any
  credit pinned by an armed one-shot and any credit either control has already
  sent to the consume RPC, and uses it only when that credit expires within
  the guard window and the general allowance has live usage (as above).
- The guard window is the larger of 30 minutes and three times the selected
  usage refresh interval. Checks follow the refresh interval, and the shared
  cooldown (ADR-0015) can push a fresh read up to one interval later, so a
  window shorter than a few intervals could be stepped over entirely. Three
  intervals leave room for one missed or cooled-down check; the 30-minute floor
  keeps short intervals from spending a credit needlessly early.
- Provide both controls in plugin settings and, when a spendable reset is
  available or a control is on, the Advanced Codex dropdown. Keep enabled
  controls and recovery states visible in either dropdown mode even without
  available resets.
- Keep durable state for both controls in the helper's one state file, not in
  DMS preferences. Serialize access across processes under one lock, store
  state with restrictive permissions, and pin each logical attempt to one
  credit and its own UUID idempotency key, persisted before the RPC together
  with the usage-cache invalidation.
- One check runs the one-shot first, unchanged. If it attempted a consumption,
  the guard does nothing in that check, so a check sends at most one consume
  RPC. Both decide from the same fresh provider read.
- The widget's refresh timer fires one interval after the last fetch, which
  the summary made a moment after the previous check, so the check can miss
  the end of the shared cooldown (ADR-0015) by seconds in every cycle. When a
  check is kept from a fresh read by a cooldown that ends within a minute, the
  helper reports when it ends (`retryAt`), and the widget holds the summary
  back and runs the cycle again just after it, once per cycle, so the check
  takes the fresh read. The refresh timer restarts from that delayed check, so
  the delays do not add up until a check is skipped.
- Re-read provider limits before acting and decide with a clock sample taken
  after the read. Unknown or stale reset timestamps, or limits served from the
  cooldown cache, are insufficient for an automatic account mutation.
  Spark-only usage never triggers consumption. These are conservative local
  heuristics, not provider guarantees of eligibility or optimal timing.
- Never attempt a credit twice automatically. Each attempt adds the credit to
  a record of the 64 most recent attempted credits. Records are kept past the
  credit's expiry, because the provider can list it again with a later one.
  The guard stays on after any outcome for one credit and shows the last
  result in its status; an uncertain result is shown explicitly.
- Treat `reset` and `alreadyRedeemed` as success. The usage cache is already
  invalidated, so the first refresh after the cooldown fetches new limits. Do
  not infer fresh percentages from a successful consume response.
- Each off action turns off only its own control. On unreadable or
  unsupported saved state, either off action replaces it with defaults, which
  turns both controls off.
- The widget checks on its refresh cycle while loaded and either control is
  on. Hiding Codex pauses automatic checks. Sleep, shutdown, unavailable
  authentication, or connectivity can prevent timely use; this is not a
  background service or an expiry guarantee.
- Test consumption only with fake servers and temporary state. Installing or
  upgrading the plugin never arms the one-shot, turns on the guard, or redeems
  a live reset.

## Alternatives

Keeping resets manual avoids account writes but does not address expiring
credits. A background daemon could run without DMS, but adds lifecycle and
deployment complexity.

An always-on recurring policy that also used the 99% trigger was rejected: it
would consume credits the user might rather keep, without renewed intent. The
expiry guard is acceptable because it uses a credit only when it is about to
be lost anyway, and only while there is usage for it to restore, so it gives
up nothing the user would otherwise keep. Turning it on is the explicit,
standing intent.

Letting the guard take over a credit pinned by an armed one-shot would let one
credit be governed by two different attempt records and idempotency keys; the
guard instead leaves that credit to the one-shot. So that the credit cannot be
lost between the two windows, the one-shot's expiry fallback widens to the
guard window while the guard is on.

## Consequences

Users holding several credits can have each used near its own expiry without
re-arming. The guard spends credits only in the last part of their life, so a
credit can still be lost when DMS is not running, Codex is hidden, or the
provider is unreachable through the whole window. A credit whose attempt
outcome is unknown is not tried again automatically, even if it was in fact
not redeemed, and arming the one-shot never pins one either control has
tried; using it by hand from Codex's usage settings remains the way to retry
it. Both controls read tried credits from one list, into which a one-shot
attempt saved by an older helper is migrated when the state is loaded.
Replacing unreadable state with defaults, the recovery path of both off
actions, also clears that list.

## References

- [Codex app-server: earned rate-limit resets](https://learn.chatgpt.com/docs/app-server#8-earned-rate-limit-resets-chatgpt)
- [Codex-Spark has separate usage limits](https://learn.chatgpt.com/docs/agent-configuration/speed#codex-spark)
