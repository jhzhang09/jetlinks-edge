# 项目路线图 (Roadmap)

本文档记录 JetLinks Edge 已经完成的工程里程碑，以及后续按优先级规划的演进方向。

## 已完成阶段

### Phase 1 — 关键缺陷修复与安全加固 (`0e4a485`)
- 修复并发竞态、Modbus/OPC UA 编解码与会话管理、外部插件安全性与 SQLite 事务问题。
- 增加 JWT `TokenVersion` 服务端吊销、登录限流、可信代理配置与 HTTP 安全响应头。

### Phase 2 — 模块化管线、DiskQueue 续传、绑定模型与插件协议 v2 (`13dd7ac`)
- 抽离标准数据处理管线 `Pipeline`（`bias`、`deadband`、`reportOnChange`、`minReportIntervalMs`、`valueMap`）、`ValueCache`、`PacketTracerHub` 与 SQLite `DiskQueue` 断网续传。
- 支持 `GroupNorthAppBinding` 独立绑定配置与每绑定私有 `BindingSchema`，支持 `poll`/`subscribe` 双采集模式。
- 实现多路复用外部插件协议 v2（`jetlinks-edge-plugin/v2`），支持共享进程池、`instanceId` 隔离、双向 Host Call 与崩溃自动重同步。

### Phase 3 — 设备模板、边缘规则、持久化告警与可观测性
- 新增设备模板库与 `addressOffset` 实例化、批量点位 CSV/JSON 导入预演与导出、整包配置导入导出。
- 新增 `AlarmManager` 持久化告警与 `RuleEngine` 本地边缘联动规则引擎。
- 新增一次性 ticket 鉴权 SSE 实时数据流、TX/RX 报文抓包、节点浏览、Prometheus `/metrics` 以及 `MonitorView`/`TemplatesView`/`RulesView` 控制台视图。

### Phase 4 — Go 插件 SDK、实用 v2 插件、历史趋势分析与 DiskQueue 运维 (`114e667`)
- 提供零外部依赖的 `pkg/pluginsdk` 以及 `south-simulator`、`north-webhook` 两个 v2 插件。
- 补齐本地历史多条件筛选查询、CSV/JSON 导出、`HistoryTrendChart.vue` 趋势图。
- 补齐 `DiskQueue` 检查器（摘要、预览、单消费者安全补发、清空）与指标键名修复。
- 完成 Vite/Rolldown 分包优化，消除大体积 chunk 构建警告。

### Phase 5 — 协议扩展、规则深度增强与生产运维加固 (`df7d59c`)
- 新增两个 v2 外部插件：
  - `south-http`（HTTP/REST JSON 轮询、同端点请求合并、JSONPath 取值、Bearer/Basic/Header 认证与 HTTP 回写）
  - `north-influxdb`（InfluxDB Line Protocol 编码、精度/额外标签、事件标签、按绑定覆盖 measurement 与重试策略）
- 增强 `RuleEngine` 边缘规则深度：
  - 新增条件运算符：`between`、`outside`、`contains`、`changed`、`delta_gt`
  - 支持消息模板变量：`{{rule}}`、`{{ruleId}}`、`{{group}}`、`{{groupId}}`、`{{timestamp}}`、`{{tag.<name>}}`
  - 新增 `emit_event` 联动动作，经 `Runner.EmitGroupEvent` 分发到 `jetlinksmqtt`（子设备事件主题）、通用 `mqtt`、`north-webhook` 与 `north-influxdb`
  - 新增 `GET /api/v1/rules/runtime`、`jetlinks_edge_rules_triggered_total` 指标与前端运行态展示列
- 强化生产运维与排障能力：
  - `POST /api/v1/config/import?dryRun=true` 差异预览（`merge` / `replace`），修复控制台导入弹窗缺失问题
  - `GET /api/v1/diagnostics/bundle` 一键导出脱敏离线诊断支持包（运行态、配置、队列摘要、插件状态与错误、活动告警、规则运行态与近期审计）

### Phase 6 — 工业与物联网南向协议扩展（当前）
- 新增 `south-s7`（`siemens-s7`）纯 Go 零依赖西门子 S7Comm v2 南向插件：实现 ISO-on-TCP（RFC 1006 TPKT + COTP + S7comm）、`DB`/`M`/`I`/`Q` 地址解析、TSAP 配置与协商 PDU 分片读写、批量写入及断线自动重连。
- 新增 `south-mqtt`（`mqtt-sub`）MQTT 订阅 v2 南向插件：支持 `+`/`#` 通配符匹配、可选 JSONPath 提取、`subscribe` 主动推送、`ReadTags` 缓存与过期判定及 `writeTopic`/`writeTemplate` 回写发布。
- 更新 `Makefile` 与 E2E 测试，覆盖全部 6 个内置 v2 外部插件（4 南向 + 2 北向）。

### Phase 7 — SQLite 自动备份、上传恢复、通用写控与插件随包交付（当前）
- **通用点位写入与 Modbus 写兼容 (`b3856f7`)**：新增 `WriteMin`/`WriteMax` 写入边界校验、脉冲写入（取消安全复位）、写后立即回读与 `EventBus`/SSE 广播、`TagWriteModal.vue`、Modbus RTU/TCP FC15 线圈合并写与 `forceSingleWriteFC16`。
- **SQLite 数据可靠性闭环**：新增 `storage.backup_interval` / `storage.backup_max_keep` 定时自动快照任务、`jetlinks_edge_backups_total` / `jetlinks_edge_last_backup_timestamp_seconds` Prometheus 指标、快照上传校验（魔数 + `quick_check` + 核心表校验）、带 `pre-restore` 保护点的在线原子恢复（`POST /api/v1/storage/backups/:name/restore`）及离线 CLI 恢复子命令（`jetlinks-edge restore`）。
- **开箱即用交付与插件热装卸载**：`scripts/build-bundle.sh` 与 `Dockerfile` 默认随包/随镜像构建并内置全部 6 个官方 v2 插件；插件中心支持 Web 上传 `.tar.gz`/`.tgz`/`.zip` 插件包（防路径穿越、防符号链接、防覆盖内置插件）与确认卸载。
- **安全纵深、性能与前端测试闭环**：
  - 统一 SSE 一次性 Ticket 至 `auth.Service`（绑定 `UserID` 与 `TokenVersion`），新增 `POST /api/v1/auth/logout` 服务端即时吊销。
  - 新增最小可用多用户 RBAC 管理（`admin` / `viewer` 只读角色、`/api/v1/users`、控制台 `UsersView.vue` 与最后一个管理员/防自删保护）。
  - 新增可选 `storage.encryption_key`（AES-256-GCM 透明加密连接/北向配置与设备密钥，兼容旧明文）及 `plugins.allow_upload` 高安全开关。
  - 优化 `DiskQueue` 为 O(1) 内存计数、`WHERE id <= ?` 索引前缀淘汰与分批 `Ack`，补充核心链路 Go Benchmarks。
  - 前端接入 Vitest 单元测试（含 100% 中英文 i18n 键对齐校验）并集成至 CI / Release 流水线。

---

## 后续规划（Phase 6 进阶 / Phase 8+）

| 阶段 | 方向 | 关键内容 |
|---|---|---|
| Phase 6 进阶 | 更多工业协议 | 基于 `pkg/pluginsdk` 扩展 IEC-104、BACnet/IP 等常用工业协议 |
| Phase 7 进阶 | 节点高可用 | 边缘节点主备切换与外部 PostgreSQL 高可用部署指南 |
| Phase 8 | 边缘集群与远程运维 | 多节点统一纳管、配置模板下发、插件与主程序远程灰度升级（OTA） |
| 可选 | 精细化 RBAC / 插件签名 | 按资源级隔离权限、外部插件包数字签名验签与子进程资源配额 |
