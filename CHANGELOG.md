# Changelog

All notable engineering milestones and architectural upgrades on top of baseline tag `v0.5.1-baseline` (`10b97f0`).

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
