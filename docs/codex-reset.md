# Automatic Codex resets

The Codex card and plugin settings offer two independent switches, both off
by default:

- **Auto-use one reset** uses one reset at 99% usage or just before it
  expires, then turns itself off.
- **Use resets before they expire** stays on and uses each reset shortly
  before it expires, so held resets are not lost. It never fires at 99%.

Hover a switch in the dropdown for its trigger rules. The one-shot's status
line appears only while it is armed, unknown, or reporting a problem; the
expiry switch shows the reset it is watching while it is on.

## Auto-use one reset

Turning it on selects the earliest-expiring available reset with a known ID
and expiry. It waits until general Codex usage reaches 99%, or until ten
minutes before that reset expires (the wider expiry window below while **Use
resets before they expire** is on) with some general allowance used in a window
whose natural reset time is known and still in the future. It avoids the 99%
trigger when a natural quota reset is already within ten minutes. Only the
general five-hour and weekly windows count: Spark usage, or a window of another
length, does not trigger it.

The control turns off before its single redemption attempt, including if that
attempt fails. After an uncertain result, check Codex's usage page; arming
again never picks a reset either switch has tried, so apply that one by hand
there if it is still offered. It never purchases credits or chooses another
reset silently.
Only the provider decides whether a window is eligible to reset.

## Use resets before they expire

While it is on, each check looks at the earliest-expiring available reset
with a known ID and expiry. It uses that reset only when it expires within
the expiry window and some general Codex allowance is used in a window whose
natural reset time is known and still in the future. With no usage to
restore, it lets the reset expire rather than waste it on nothing. Spark
usage never triggers it.

The expiry window is 30 minutes, or three usage refresh intervals when that
is longer (one hour at a 20-minute interval), so a slow refresh cannot skip
past it. After a reset is used, the switch stays on and moves to the next
one. It leaves the reset pinned by an armed **Auto-use one reset** to that
switch, which then uses the same wider expiry window, and when both could act
in the same check, the one-shot goes first and only one reset is used.

A reset is tried at most once. If the result is uncertain, the switch shows
it and never tries that reset again by itself; check Codex's usage page, and
use it by hand from Codex **Settings → Usage** if it is still offered. Neither
switch picks a reset either one has already tried. Turning the switch on
does not contact Codex and works with no resets held: it picks up resets as
they are earned.

If you are considering a subscription change, see the cautious, anecdotal
[upgrade timing note](usage-tips.md#timing-a-codex-subscription-upgrade).

## Limits

Checks follow the selected usage refresh interval while DMS is running,
Codex is visible, and either switch is on. Sleeping, closing DMS, hiding Codex, or losing connectivity
can miss the expiry; there is no separate background service. The timing
balances retained allowance against a small safety margin, rather than
guaranteeing the last possible moment. Longer refresh intervals delay checks
and may miss a credit's expiry window.

The helper owns the state of both switches in one file under one lock, so
restarting DMS does not forget them, and multiple widget instances or the two
switches cannot redeem the same reset. Terminal controls are
listed in the [CLI reference](cli.md#codex-reset).

Requires a Codex CLI exposing the documented
[earned-reset app-server method](https://learn.chatgpt.com/docs/app-server#8-earned-rate-limit-resets-chatgpt).
Unsupported helpers or CLI versions show an error rather than using an
undocumented endpoint. See
[ADR-0010](adr/ADR-0010-one-shot-codex-reset.md) for the design.

You can also apply a reset yourself from Codex **Settings → Usage**.
