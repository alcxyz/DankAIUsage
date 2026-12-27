# Architecture Decision Records

| ADR | Title | Area |
|---|---|---|
| [ADR-0001](ADR-0001-claude-limits-from-oauth-usage-api.md) | Read Claude subscription limits from the OAuth usage endpoint | cmd/dankaiusage |
| [ADR-0002](ADR-0002-authoritative-window-percentages.md) | Display authoritative subscription-window percentages, not token-derived estimates | widget + cmd/dankaiusage |
| [ADR-0003](ADR-0003-token-history-from-local-cli-artifacts.md) | Token history from local CLI artifacts only | cmd/dankaiusage |
| [ADR-0004](ADR-0004-cached-token-display-policy.md) | Cached-token display policy and per-provider total semantics | widget + cmd/dankaiusage |
| [ADR-0008](ADR-0008-codex-duration-based-windows-and-banked-resets.md) | Classify Codex windows by duration and expose banked resets | widget + cmd/dankaiusage |
| [ADR-0009](ADR-0009-provider-defined-quota-buckets.md) | Render provider-defined quota buckets, including Claude credits | widget + cmd/dankaiusage |
| [ADR-0010](ADR-0010-one-shot-codex-reset.md) | Opt-in Codex reset scheduling: one-shot and expiry guard | widget + cmd/dankaiusage |
| [ADR-0011](ADR-0011-local-reset-observation-history.md) | Bounded local quota and reset history | widget + cmd/dankaiusage |
| [ADR-0012](ADR-0012-optional-persistent-token-totals.md) | Optional persistent local token totals | widget + cmd/dankaiusage |
| [ADR-0013](ADR-0013-dropdown-detail-modes.md) | Simple and Advanced dropdown modes | widget |
| [ADR-0014](ADR-0014-user-reported-history-explanations.md) | User-reported explanations for quota changes | widget + cmd/dankaiusage |
| [ADR-0015](ADR-0015-shared-usage-refresh-cooldown.md) | Shared usage refresh cooldown | widget + cmd/dankaiusage |
| [ADR-0016](ADR-0016-private-local-diagnostics.md) | Allowlisted local diagnostics | helper + widget + packaging |
| [ADR-0017](ADR-0017-public-reset-announcements.md) | Opt-in public reset announcements | helper + widget + settings |
| [ADR-0018](ADR-0018-dropdown-hierarchy-and-semantic-colors.md) | Dropdown information hierarchy and semantic status colors | widget |
| [ADR-0019](ADR-0019-link-plugin-reset-observations.md) | Link delayed observations to a confirmed plugin reset | helper + widget |
| [ADR-0020](ADR-0020-package-build-identity.md) | Stamp development identities into installed packages | packaging + helper |
| [ADR-0021](ADR-0021-top-bar-quota-bars.md) | Optional quota bars in the horizontal top bar | widget + settings |
| [ADR-0022](ADR-0022-manual-claude-limit-reset.md) | Explicit, confirmed use of Claude limit resets | widget + cmd/dankaiusage |
| [ADR-0023](ADR-0023-separate-claude-reset-availability-check.md) | Separate low-cadence request for Claude reset availability | cmd/dankaiusage |
| [ADR-0025](ADR-0025-credit-balance-bars-from-observed-top-ups.md) | Credit balance bars from observed top-ups | cmd/dankaiusage + widget + settings |
| [ADR-0026](ADR-0026-shared-quota-bar-heatmap.md) | Shared quota-bar heatmap with theme and pace options | widget + settings |
| [ADR-0027](ADR-0027-remove-five-hour-windows-prime-and-statusline.md) | Five-hour windows only where reported, and no statusline fallback | widget + cmd/dankaiusage + settings |
| [ADR-0028](ADR-0028-prime-only-an-idle-reported-five-hour-window.md) | Prime only an idle, reported five-hour window | cmd/dankaiusage + widget + settings |
| [ADR-0029](ADR-0029-aur-package.md) | Publish an AUR package from the released source | packaging |

Superseded and retired ADRs, and the history of rewritten ones, are in the
[archive](archive/README.md).
