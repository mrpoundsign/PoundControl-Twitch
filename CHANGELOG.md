# Changelog

## [Unreleased]

## v0.2.0 — 2026-12-24

### Added
- **Real-Time Twitch EventSub WebSocket (`internal/twitch/eventsub.go`, `main.go`)**:
  - Connected to `wss://eventsub.wss.twitch.tv/ws` via PoundControl v0.2.0's `pc_on_start`, `pc_on_ws_event`, and `pc_ws_*` host ABI with zero-downtime `session_reconnect` handoffs, exponential backoff (`5s`–`60s`), and keepalive watchdog recovery.
  - Subscribed to `channel.shield_mode.{begin,end}`, `stream.{online,offline}`, `channel.update` (v2), and `channel.channel_points_custom_reward.{add,update,remove}` for instant tile and cache updates.
- **Channel Point Reward Action (`internal/twitch/manifest.go`, `internal/twitch/client.go`, `internal/twitch/plugin.go`)**:
  - Added the 13th action (**Channel Point Reward**) supporting `Toggle Pause / Resume`, `Pause`, `Resume (Unpause)`, `Toggle Enable / Disable`, `Enable`, and `Disable`.
  - Published live-synced reward choices (`"<Title> (<Cost> pts)"` → `rewardId`) via `pc_set_dynamic_options` (`twitch.rewards`) for PoundControl v0.2.0's searchable dropdown picker.
- **Automatic Token & Scope Validation (`internal/twitch/client.go`, `internal/twitch/plugin.go`)**:
  - Added `ValidateToken()` (`GET https://id.twitch.tv/oauth2/validate` with one-shot `401` refresh retry) running on startup, token changes, and **Verify Connection**.
  - Persisted granted OAuth scopes (`scopes`) and surfaced missing-scope upgrades with an in-place **Re-Authorize with Twitch** button (preserving existing session if canceled) and `Re-Auth` reward tile status.
  - Automatically detected expired/revoked sessions (`401` with unrefreshable token), clearing dead credentials (preserving custom `Client ID`), stopping EventSub, and resetting tiles to `Sign In`.

### Changed
- Added `channel:manage:redemptions` to required OAuth scopes and `eventsub.wss.twitch.tv` to `permissions.allowedHosts`.
- Skipped redundant own-channel Shield Mode polling while EventSub is connected and cached.
- Skipped Channel Point reward Helix calls and reward EventSub subscriptions while `channel:manage:redemptions` is missing or forbidden.

## v0.1.1 — 2026-11-27

### Added
- Added CI workflow, SLSA OIDC build provenance release workflow, MIT license, and pre-commit quality gate hook.

### Changed
- Masked custom Twitch Client ID overrides in the OS keyring, added `backgroundColor` tile patch support, and respected host timer budgets.

## v0.1.0 — 2026-11-24

### Added
- Initial sandboxed WebAssembly Twitch plugin for PoundControl with OAuth 2.0 Device Code authentication and 12 broadcast, chat, and moderation actions.
