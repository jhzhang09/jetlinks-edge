# Changelog

All notable engineering milestones and architectural upgrades on top of baseline tag `v0.5.1-baseline` (`10b97f0`).

## v0.7.1 (2026-12-22) — Follow-System Theme, Server Version Display & Unified Bilingual Plugin Descriptions

### Web UI & Theme
- **Follow-system theme mode**: Extended `useThemeStore` (`web/src/stores/theme.ts`) with `'system' | 'light' | 'dark'` modes (defaulting to `'system'`), live `prefers-color-scheme` tracking via `matchMedia`, and `localStorage` persistence; added theme selector dropdowns to `LayoutView.vue` and `LoginView.vue` plus Vitest coverage (`web/src/stores/__tests__/theme.test.ts`).
- **Service version display**: Exposed real runtime version from `StatusHandler` (`NewStatusHandlerWithVersion`) on `/api/v1/status` and `/api/v1/operations` (keeping `/healthz` unchanged and updating `DiagnosticsHandler`), and displayed the version badge in the top bar and dashboard health overview.

### Plugin Descriptions & Localization
- **Unified plugin descriptions**: Standardized all 6 official external plugin manifests (`south-http`, `south-mqtt`, `south-s7`, `south-simulator`, `north-webhook`, `north-influxdb`) to concise Chinese descriptions matching the built-in plugins.
- **Full `zh`/`en` plugin localization**: Added `plugin.desc.*` translations for all 11 official plugins and exported `pluginDesc()` in `web/src/i18n.ts`, wired into `DashboardView.vue` and `NorthboundView.vue` with unit tests in `web/src/__tests__/i18n.test.ts`.

---

## v0.7.0 (2026-12-22) — Multi-User RBAC, At-Rest Encryption, Queue Scaling & Frontend Tests

### Auth, Session Revocation & Multi-User RBAC
- **Unified SSE ticket auth**: Connected `StreamHandler` to `auth.Service` (`NewStreamHandlerWithAuth`, `IssueSSETicketWithLimit`) so pending SSE tickets bind to `UserID` and `TokenVersion` and are revoked immediately on password change or logout.
- **Server-side logout**: Added `POST /api/v1/auth/logout` bumping `TokenVersion` and clearing pending SSE tickets; wired async `useAuthStore.logout()` in the web console (still clearing local state if offline).
- **Multi-user RBAC (`admin` / `viewer`)**: Added `internal/store/user.go`, admin-only `/api/v1/users` REST API (`internal/web/handler/user.go`) with self-delete, self-demote, and last-admin protections, plus `UsersView.vue`.
- **Full frontend viewer role收口**: Made `router.beforeEach` async to enforce `requiresAdmin` on `/users` and `/audit` even on direct reload, and restricted admin-only mutation buttons/columns across `DashboardView`, `ConnectionsView`, `GroupsView`, `GroupDetailView`, `NorthboundView`, `AlarmCenterView`, `TemplatesView`, `RulesView`, `MonitorView`, `TopologyView`, and `PluginsView`.

### At-Rest Encryption & Plugin Hardening
- **Optional AES-256-GCM encryption**: Added `storage.encryption_key` (≥16 chars when set) and `internal/store/crypto.go` transparently encrypting `Connection.ConfigJSON`, `NorthApp.ConfigJSON`, `Group.ConfigJSON`, and `Group.Device.SecureKey` (with `enc:v1:` prefix, legacy plaintext read compatibility, and non-mutating saves including `ApplyConfigSnapshot`).
- **Offline key rotation CLI**: Added `Store.Rekey` and `jetlinks-edge rekey [-c config.yaml] (-new-key <key> | JETLINKS_EDGE_NEW_ENCRYPTION_KEY=<key> | -decrypt)` for transactional plaintext-to-encrypted migration, key rotation, and decryption rollback.
- **Plugin upload guard**: Added `plugins.allow_upload` (default `true`); when disabled, `/api/v1/plugins/upload` and `DELETE /api/v1/plugins/:manifest` return `403`, `/api/v1/plugins` reports `allowUpload: false`, and `PluginsView.vue` hides/disables upload and uninstall controls with a notice banner.

### DiskQueue Scaling & Benchmarks
- **`internal/core/disk_queue.go`**: Maintained O(1) in-memory `depth`/`totalBytes`, replaced `WHERE IN (...)` eviction with indexed prefix `DELETE FROM queued_messages WHERE id <= ?`, chunked `Ack` deletions at 500 IDs with automatic `resyncStatsLocked` recovery on corrupt rows/underflow, and added `TestDiskQueueLargePrefixEvictionAndStatsParity`.
- **Go benchmarks**: Added `internal/core/benchmark_test.go` (`DiskQueue`, `Pipeline`, `ValueCache`, `EventBus`) and `pkg/modbuslib/codec_benchmark_test.go` (`DecodeBytes`, `EncodeBytes`).

### Frontend Tests, CI & Dependency Upgrades
- **Vitest suite**: Added `vitest` (`web/vitest.config.ts`, `npm test`) with unit tests for utils, `configDefaults`, Pinia auth store, and 100% `zh`/`en` i18n key parity; integrated `npm test` into `.github/workflows/ci.yml` and `.github/workflows/release.yml`.
- **Toolchain & dependency maintenance (`9b73f1e`, `8729b08`)**: Upgraded GitHub Actions to Node 24 majors, Go/npm dependencies, Alpine 3.25 runtime, release build parallelism, and pinned `nfpm` to `v2.48.0`.

---

## v0.6.0 (2026-12-21) — Production Stability Hardening

### Optional Native TLS/mTLS & HTTPS
- **`internal/northbound/mqtttls`**: Added backward-compatible TLS/mTLS helper (`caCert`, `clientCert`, `clientKey` masked as password, `insecureSkipVerify`) activated strictly for `tls://`/`ssl://`/`tcps://`/`wss://` broker URLs while leaving `tcp://`/`ws://` untouched. Wired into built-in `jetlinks-mqtt` and `generic-mqtt`.
- **Native Web HTTPS**: Added optional `web.tls_cert` / `web.tls_key` (TLS 1.2+) in `internal/config` and `internal/web/server.go`, relative path resolution, startup URL scheme logging, and HSTS header emitted strictly on TLS requests.

### Long-Running Resilience & Large Transfers
- **Per-request deadlines**: Added `extendRequestReadDeadline`/`extendRequestWriteDeadline` (`internal/web/handler/deadline.go`) for backup create/upload/restore/download, plugin bundle upload, history export, diagnostics bundle, and config export/import so slow links do not trip the global 30s server timeout.
- **Log rotation & format**: Added thread-safe size/count/age rotating file writer (`internal/logger/rotator.go`), ANSI-free console formatting for `file:` outputs, optional `log.format: json`, and proper `logger.Close()` lifecycle.
- **Alarm pruning & SSE limits**: Wired `collector.alarm_retention` (default `720h`) into `AlarmManager` to periodically call `PruneAlarms` on resolved alarms; capped SSE pending tickets (`128`) and active clients (`64`) with `429` responses in `StreamHandler`.

### CI Packaging Guardrails
- **`.github/workflows/ci.yml`**: Added parallel `Packaging & Scripts` job running `bash -n`/`sh -n`, `shellcheck -S warning`, YAML/`docker compose config -q` validation, and `nfpm` `.deb`/`.rpm` smoke packaging.
- **`scripts/uninstall.sh`**: Trimmed `--help` output so it excludes `set -euo pipefail`.

---

## Linux Deployment, Upgrade & Release Packaging (`a9badb9`)

### Installer, Upgrader & Systemd Hardening
- **`scripts/install.sh`**: Now installs all bundled official v2 plugins into `${PREFIX}/plugins/`, grants `ReadWritePaths=${PREFIX}/data ${PREFIX}/plugins` under `ProtectSystem=strict`, auto-adds the service user to `dialout`/`uucp` for Modbus RTU serial access, symlinks `/usr/local/bin/jetlinks-edge`, retains `scripts/` for uninstall/upgrade, supports idempotent config-preserving upgrades (stopping before binary replacement with `.prev` backup), and probes `/healthz` after startup.
- **`scripts/uninstall.sh`**: Removes the `/usr/local/bin/jetlinks-edge` symlink when pointing at `${PREFIX}/jetlinks-edge` and fixes `--keep-data` by removing `userdel -r`.
- **`scripts/get.sh`**: Added POSIX-sh one-line Linux installer/upgrader with `amd64`/`arm64` detection, `--version`/`--repo`/`--mirror` options, strict SHA-256 verification against `sha256sums.txt`, and forwarded `install.sh` flags.

### Multi-Arch Docker & Native Packages
- **`Dockerfile`**: Switched to fast Buildx cross-arch builds (`$BUILDPLATFORM`, `$TARGETOS`/`$TARGETARCH`) bundling all 6 official v2 plugins and exposing writable `VOLUME ["/app/data", "/app/plugins"]`.
- **`docker-compose.yml`**: Replaced read-only `./plugins:/app/plugins:ro` host bind with named volume `jetlinks-edge-plugins`, preserving bundled plugins while keeping Web plugin upload writable; enabled default `backup_interval: 24h` env vars.
- **`packaging/` & `.github/workflows/release.yml`**: Added `nfpm` `.deb`/`.rpm` packaging (`conffiles`/`noreplace` config protection, systemd unit, serial-group drop-in, random first-install credentials) and a multi-arch (`linux/amd64,linux/arm64`) GHCR Docker publish job.
- **`README.md`**: Documented one-line install/upgrade, GHCR Docker, `.deb`/`.rpm`, corrected offline bundle paths, new env vars, and linked `docs/roadmap.md`.

---

## Phase 7 Completion (`e5c2c9a`) — Scheduled Backups, Safe Restore, Web Plugin Bundles & Release Bundling

### SQLite Reliability Closure
- Added `storage.backup_interval` and `storage.backup_max_keep` config options (`internal/config/config.go`, `config.yaml`) and background `StartBackupScheduler` in `cmd/jetlinks-edge/main.go`.
- Strengthened `verifySQLiteBackup` with magic-header + `PRAGMA quick_check;` + core table schema verification.
- Added `SaveUploadedBackup`, safe atomic `RestoreFromBackup` (automatic `pre-restore-*.db` safety copy before single-connection `ATTACH` copy + `AutoMigrate`), and offline CLI `RestoreSQLiteFile` (`jetlinks-edge restore [-c config.yaml] <backup-file.db>`).
- Extended admin backup API (`POST /api/v1/storage/backups/upload`, `POST /api/v1/storage/backups/:name/restore`, `status` in `GET /api/v1/storage/backups`), exposed `jetlinks_edge_backups_total` and `jetlinks_edge_last_backup_timestamp_seconds` on `/metrics`, and upgraded the「数据备份」modal in `DashboardView.vue` with policy summary, snapshot upload, and confirmed restore.

### External Plugin Management & Out-of-the-Box Delivery
- Added `InstallBundle` (`.tar.gz`/`.tgz`/`.zip`, zip-slip/symlink/size/entry limits, built-in type conflict guard, atomic manifest commit) and `RemovePlugin` on `externalplugin.Manager` (`internal/externalplugin/install.go`) with unit tests (`install_test.go`).
- Added admin `POST /api/v1/plugins/upload` and `DELETE /api/v1/plugins/:manifest` endpoints and upgraded `PluginsView.vue` with bundle upload and confirmed uninstall.
- Updated `scripts/build-bundle.sh` (with `--without-plugins` opt-out and Windows `.exe` manifest rewrite) and `Dockerfile` to compile and bundle all 6 official v2 plugins out of the box.

---

## Universal Tag Write Controls & Modbus Write Compatibility (`b3856f7`)

### Modbus Protocol Write Compatibility
- **`pkg/modbuslib/rtu.go`**: Added `WriteMultipleCoilsWithSlaveIDContext` (FC15 `0x0F`, LSB-first packing, quantity `1..1968`) with unit test `TestRTUWriteMultipleCoils`.
- **`internal/driver/modbus`**:
  - Added `WriteMultipleCoilsWithSlaveIDContext` to `busClient` and extended `WriteTags` (`BatchTagWriter`) to coalesce strictly contiguous same-unit coil writes into FC15 (`0x0F`), falling back to FC05 (`0x05`) for single coils.
  - Added `forceSingleWriteFC16` connection option (`ModbusConfig.ForceSingleWriteFC16` + TCP/RTU `ConnectionSchema`) routing all single-register holding writes through FC16 (`0x10`) for slaves that reject FC06 (`0x06`).
  - Added TCP/RTU tests: `TestBatchWriteTagsCoalescesContiguousCoilsFC15`, `TestForceSingleWriteFC16`, and `TestRTUForceSingleWriteFC16AndCoilBatchFC15`.

### General-Purpose Write Bounds, Read-Back & Pulse Write
- **`internal/core`**:
  - Added nullable `WriteMin`/`WriteMax` bounds on `Tag` and `TemplateTag`, enforced in `WriteTag`, `WriteTags`, and `WriteTagWithOptions` (`ErrWriteOutOfRange`).
  - Added `WriteOptions`, `WriteResult`, and `Runner.WriteTagWithOptions` supporting pulse write (`pulseMs` `10..60000`, auto-reset with independent bounded safety reset context on mid-pulse cancellation) and immediate post-write read-back (skipped for `wo` tags) that updates `ValueCache` and broadcasts a `SampleBatch` to `EventBus` for instant SSE refresh.
  - Added optional `PulseMs` on `RuleAction` (`write_tag`).
- **`internal/web/handler/tag.go`**: Validated `writeMin <= writeMax` on tag create/update; extended `POST /api/v1/tags/:id/write` with optional `readBack` (default `true`), `pulseMs`, and `pulseReset`, returning structured `readBack`/`readBackError`/`pulseMs`/`resetValue` and mapping `ErrTagReadOnly` → `403`, `ErrWriteOutOfRange`/`ErrInvalidWriteOptions` → `400`. Added `tag_write_test.go`.

### Web Console
- Added reusable type-adaptive `TagWriteModal.vue` (bool set/reset buttons, `valueMap` selector with raw override, numeric input + auto slider when bounded, pulse mode presets & reset config, read-back switch, and two-step confirmation guard).
- Replaced inline text inputs with `TagWriteModal` in `GroupDetailView.vue` (also adding `writeMin`/`writeMax` fields and hiding Write on `ro` tags) and `MonitorView.vue`, with immediate local snapshot patch on `readBack`.

---

## Phase 6 & 7 Core (`f12913b`) — Siemens S7 / MQTT Southbound Plugins & SQLite Online Snapshot Backups

### External v2 Plugins
- **`cmd/plugins/south-s7` (`siemens-s7`)**: Added zero-dependency pure-Go ISO-on-TCP (RFC 1006 TPKT + COTP + S7comm) v2 southbound driver supporting `DB`/`M`/`I`/`Q` areas, TSAP calculation/override, negotiated PDU chunking (`[240, 960]`), batched reads/writes, `ro` write rejection, `ValidateTag`, and single auto-reconnect retry.
- **`cmd/plugins/south-mqtt` (`mqtt-sub`)**: Added v2 MQTT southbound subscriber plugin (`paho.mqtt.golang`) supporting `+`/`#` wildcard matching, optional JSONPath extraction, `subscribe` push mode via `host.PushValues`, cached `ReadTags` with `staleAfterSec` expiry, `writeTopic`/`writeTemplate` write-back (rejecting `ro`), and `ValidateTag`.
- Updated `Makefile` `plugins` target, `plugins/README.md`, `docs/external-plugins.md`, `docs/roadmap.md`, and extended `internal/externalplugin/plugins_e2e_test.go` to build and test all 6 v2 plugins (4 southbound + 2 northbound).

### SQLite Online Snapshot Backups
- Added `internal/store/backup.go` with `CreateBackup` (`VACUUM INTO ?` + `PRAGMA quick_check;` integrity verification + `maxKeep` pruning), `ListBackups`, `ResolveBackupPath` (strict filename regex + directory containment check), and `DeleteBackup`.
- Added admin `BackupHandler` (`internal/web/handler/backup.go`) exposing `GET/POST /api/v1/storage/backups` and `GET/DELETE /api/v1/storage/backups/:name`.
- Added `StorageBackupInfo` API client helpers, `zh`/`en` localization keys, and the「数据备份」snapshot management modal in `web/src/views/DashboardView.vue`.

---

## Phase 5 (`df7d59c`) — Protocol Expansion, Edge Rule Depth & Production Ops Hardening

### External v2 Plugins
- **`cmd/plugins/south-http` (`http-poller`)**: Added v2 HTTP/REST JSON polling plugin with per-endpoint request coalescing, dot/bracket JSONPath extraction, Bearer/Basic/Header auth, `ValidateTag`, and templated HTTP write-back (rejecting `ro` tags).
- **`cmd/plugins/north-influxdb` (`influxdb-line`)**: Added v2 InfluxDB Line Protocol northbound plugin with strict escaping, `org`/`bucket`/`precision`/`token` support, `extraTagsJson`, binding overrides (`measurementOverride`), event tagging, and transient-only retry.
- Updated `Makefile` `plugins` target, `plugins/README.md`, `docs/external-plugins.md`, and extended `internal/externalplugin/plugins_e2e_test.go` to verify all 4 v2 plugins end-to-end.

### Edge Rule Engine Depth & Event Routing
- Added `between`, `outside`, `contains`, `changed`, and `delta_gt` operators (with per-rule+group previous good-value tracking and `unknown=true` on missing previous sample) and `EvaluateRuleConditionsWithPrev`.
- Added message template rendering (`{{rule}}`, `{{ruleId}}`, `{{group}}`, `{{groupId}}`, `{{timestamp}}`, `{{tag.<name>}}`) for `raise_alarm`, `emit_event`, and `log`.
- Added `emit_event` action and `Runner.EmitGroupEvent` routing `NorthMessage{Type:"event"}` to `jetlinksmqtt` (`/{gwPid}/{gwDid}/child/{childDid}/event/{eventId}`) and generic `mqtt` (preserving `type`, `event`, `data`).
- Added `GET /api/v1/rules/runtime`, `jetlinks_edge_rules_triggered_total`, fixed `jetlinks_edge_north_queue_depth` metric key mapping, and updated `RulesView.vue` with new operators, `emit_event`, `prevValues` dry-run testing, and a live Runtime status column.

### Production Ops & Diagnostics
- Added `?dryRun=true` diff preview (`add`/`update`/`remove` ID lists per entity) to `POST /api/v1/config/import`, extracted shared `buildRedactedConfigBundle`, and added the missing config import modal with Diff Preview table in `DashboardView.vue`.
- Added admin `GET /api/v1/diagnostics/bundle` exporting a redacted offline support bundle (runtime, config, queues, plugins, active alarms, rule runtimes, recent audits) plus Header button in `DashboardView.vue`.
- Added `docs/roadmap.md` capturing Phases 1–5 and future Phase 6+ direction.

---

## Phase 4 — Plugin SDK, Practical v2 Plugins, History Trends, DiskQueue Ops & Build Optimization

### Plugin SDK & External Plugins
- **Standalone Go Plugin SDK (`pkg/pluginsdk`)**: Added zero-dependency v2 multiplexed NDJSON stdio RPC SDK (`ServeDriver`/`ServeDriverIO`, `ServeNorth`/`ServeNorthIO`, `HostCaller`, optional `TagWriter`, `BatchTagWriter`, `TagValidator`, `GroupSyncer`, `NodeBrowser`, `FunctionInvoker`, `BindingAware`).
- **Two Practical v2 Plugins**: Added `cmd/plugins/north-webhook` (HTTP/HTTPS Webhook with HMAC-SHA256 `X-JetLinks-Signature`, custom headers, retries skipping 4xx except 429, binding `urlOverride`/`eventName`) and `cmd/plugins/south-simulator` (waveform simulator supporting `sine`/`ramp`/`square`/`random`/`constant`, `ro` write rejection, virtual node browse, subscribe push loop).
- **Build & E2E**: Added `make plugins` target generating binaries and manifests into gitignored `plugins/`, subprocess E2E test (`internal/externalplugin/plugins_e2e_test.go`), and updated `plugins/README.md` and `docs/external-plugins.md`.

### Local History Trend Analysis & Export
- Added `HistoryFilter` (`internal/core/history.go`), `QueryHistory` (`internal/store/history.go`), filtered `GET /api/v1/groups/:id/history`, and `GET /api/v1/groups/:id/history/export?format=csv|json`.
- Added theme-aware `HistoryTrendChart.vue` canvas chart (numeric `min`/`max`/`avg`/`count`, bad-quality markers, crosshair tooltip) and upgraded the Local History panel in `GroupDetailView.vue` with tag/time-range/quality/limit filters, CSV/JSON export, and paginated `n-data-table`.

### DiskQueue Operations Inspector & Control
- Added `DiskQueue.Summary()` and `DiskQueue.Clear()` (`internal/core/disk_queue.go`), single-consumer-safe `InspectQueue`/`FlushQueue`/`ClearQueue` (`internal/core/north_delivery.go`), and `NorthManager` wrappers avoiding empty queue file creation for offline apps.
- Added `GET /api/v1/north-apps/:id/queue`, admin `POST /api/v1/north-apps/:id/queue/flush`, and admin `DELETE /api/v1/north-apps/:id/queue`, and fixed `jetlinks_edge_north_queue_bytes` in Prometheus `/metrics`.
- Fixed queue stat key mappings in `NorthboundView.vue` and `DashboardView.vue`, and added a Queue Inspector modal in `NorthboundView.vue` with KPI strip, manual flush, confirmed clear, and pending message preview.

### Frontend Build
- Configured `build.rolldownOptions.output.codeSplitting` in `web/vite.config.ts` to split `naive-ui` and `vue-vendor` chunks cleanly.

---

## Phase 3 — Edge Capabilities, Observability, Templates, Alarms, Rules & Web UI

### Backend
- **Device Templates & Address Offset**: Added `DeviceTemplate` / `TemplateTag` persistence (`internal/store/template.go`), REST CRUD + `/templates/:id/apply` (supporting numeric `addressOffset`), and `POST /api/v1/groups/:id/save-template`.
- **Batch Tag Management & Config Snapshots**: Added `POST /api/v1/groups/:id/tags/batch`, CSV/JSON import with `?dryRun=true` validation preview (`POST /api/v1/groups/:id/tags/import`), tag export (`GET /api/v1/groups/:id/tags/export?format=csv|json`), and full redacted gateway bundle export/import (`GET /api/v1/config/export`, `POST /api/v1/config/import?mode=merge|replace`).
- **Persistent Alarms & Local Edge Rule Engine**: Added `AlarmManager` (`alarm` table with `dedupeKey`, active count merge, `ack`/`resolve`, auto-resolve on tag recovery) and `RuleEngine` (`edge_rules` table, `AND`/`OR` multi-condition evaluator, duration debounce, cooldown suppression, `raise_alarm`/`write_tag`/`log` actions, and `POST /api/v1/rules/:id/test` dry-run).
- **Observability & Diagnostics**: Added single-use 30s ticket-authenticated SSE telemetry & alarm stream (`POST /api/v1/stream/ticket`, `GET /api/v1/stream/values`), connection raw TX/RX ring-buffer trace endpoints (`/connections/:id/trace`), direct connection node browsing (`/connections/:id/browse`), and Prometheus text v0.0.4 `/metrics`.

### Frontend Web Console
- Removed hardcoded default password in `LoginView.vue` and fixed interval polling overlaps and RAF canvas reallocations (`useOperations.ts`, `TopologyFlowCanvas.vue`).
- Upgraded existing views (`LayoutView`, `DashboardView`, `TopologyView`, `ConnectionsView`, `GroupsView`, `GroupDetailView`, `AlarmCenterView`, `PluginsView`, `NorthboundView`) for config export/import, binding inspector/editor + dynamic `BindingSchema`, TX/RX packet trace viewer, connection node browse, CSV/JSON dry-run tag import/export, tag pipeline configuration, SSE live streaming, persistent alarms Ack/Resolve, and v2 plugin/load error badges.
- Added new console views: `MonitorView.vue` (`/monitor`), `TemplatesView.vue` (`/templates`), and `RulesView.vue` (`/rules`) with full `zh`/`en` localization.

---

## Phase 2 (`13dd7ac`) — Modular Pipeline, Store-and-Forward DiskQueue, Bindings & Plugin v2
- Extracted modular core `Pipeline` (`bias`, `deadband`, `reportOnChange`, `minReportIntervalMs`, `valueMap`), thread-safe `ValueCache`, `PacketTracerHub`, and SQLite-backed `DiskQueue` store-and-forward with automatic replay.
- Added `BindingSchema`, `GroupNorthAppBinding` CRUD endpoints (`/api/v1/bindings`), per-binding config validation & propagation in `jetlinksmqtt` and generic `mqtt` (`writeTopic` per-binding subscribe/unsubscribe), and group collection modes (`poll` / `subscribe`).
- Upgraded `modbus` (`TagValidator`, `GroupSyncer`, `BatchTagWriter` FC16 coalescing, `PacketTracer`) and `opcua` (`TagValidator`, `BatchTagWriter`, `DataPusher`, `GroupSyncer` subscription mode).
- Implemented multiplexed External Plugin Protocol v2 (`jetlinks-edge-plugin/v2`) with `instanceId` routing, shared `v2ProcessPool`, `pushValues`/`executeCommand`/`groupStatus` host calls, and crash auto-restart with group/binding re-sync.

---

## Phase 1 (`0e4a485`) — Critical Driver, Plugin, Store, Auth & Security Fixes
- Resolved buildability issues and fixed P0/P1 concurrency, Modbus/OPC UA codec/session, external plugin safety, SQLite/store transaction, auth `TokenVersion` revocation, and HTTP security hardening defects.
- Tagged pre-overhaul snapshot at `v0.5.1-baseline` (`10b97f0`).
