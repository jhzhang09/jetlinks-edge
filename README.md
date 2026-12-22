# JetLinks Edge

JetLinks Edge 是面向工业物联网场景的高性能、轻量级边缘采集网关，基于 Go 语言开发。

系统采用模块化与插件化架构，提供：**南向多协议工业设备采集**（内置 Modbus TCP、OPC UA 及跨平台进程级外部插件）→ **统一调度与事件总线引擎** → **北向物联网平台上报**（原生支持 JetLinks 平台官方网关与子设备模型，以及通用 MQTT 协议）。

---

## 核心设计与技术亮点

* **纯 Go 零 CGO 编译**：存储层使用纯 Go 实现的 SQLite（`glebarez/sqlite`，兼容标准 SQLite），在 `CGO_ENABLED=0` 下可无缝跨平台交叉编译，支持 AMD64、ARM64、ARMv7 等各类边缘计算硬件与工控机。
* **单二进制自包含交付**：前端静态资源通过 Go 1.16+ `embed.FS` 机制直接内嵌至可执行文件中，无需部署外部 Nginx、Node.js 运行时或外部数据库，单文件开箱即用。
* **物理链路与逻辑设备解耦**：采用 **“南向连接 (Connection) - 采集组 (Group) - 点位 (Tag) - 北向绑定 (Binding) - 北向应用 (NorthApp)”** 模型，支持多个采集组复用物理连接、`poll` / `subscribe` 双采集模式以及每绑定私有 `BindingSchema` 配置。
* **全链路边缘数据处理与可靠性**：
  * **标准处理管线 (`Pipeline`)**：原生支持线性偏置 `bias`、死区过滤 `deadband`、变化上送 `reportOnChange`、最小心跳周期 `minReportIntervalMs` 与状态值映射 `valueMap`。
  * **SQLite `DiskQueue` 断网续传**：每个北向通道支持内存异步重试与持久化 `DiskQueue` 落盘续传，网络断连后恢复自动按序补发。
  * **边缘联动规则 & 持久化告警**：内置本地规则引擎（多条件 `AND/OR`、持续时长防抖、冷却抑制、告警触发与设备反控写点）及支持去重、确认（Ack）与自愈解决（Resolve）的持久化告警记录。
* **双轨插件生态机制**：
  * **内置高性能插件**：基于统一 `DriverLifecycle`、`TagValidator`、`BatchTagWriter`、`GroupSyncer`、`PacketTracer` 与 `BindingAwareNorth` 接口。
  * **进程级外部独立插件 (`v1` & 多路复用 `v2`)**：基于 Stdio JSON 管道与 Manifest 元信息声明，v2 支持单进程池 `instanceId` 多路复用、双向 Host Call 与崩溃自动重启重建。
* **全功能工业运维控制台与可观测性**：内置 Vue 3 + TypeScript + Naive UI 控制台（实时点位监控 SSE 大屏、设备模板库与偏移量实例化、边缘规则可视化编排与试运行、抓包 HEX 诊断、整包配置导入导出），并对外暴露 Prometheus `/metrics` 端点。

---

## 界面预览 (Web Console)

### 🌌 实时工控拓扑大屏 (Topology Live Monitor)

拓扑图直观呈现 **“南向插件 - 南向连接 - 采集组 - 北向应用 - 北向插件”** 五级全链路拓扑，将静态插件归属卡片与实时运行态节点进行视觉分层设计，实时展示网络连通状态、绑定关系与动态数据流。

![实时拓扑大屏 - 夜间荧光模式](docs/assets/screenshot-topology-dark.png)

---

### 📊 核心管理界面大屏

| ☀️ 拓扑大屏 (白天清晰模式) | 📈 运维看板 (实时趋势图 & 配置快照) |
| :---: | :---: |
| ![白天拓扑](docs/assets/screenshot-topology-light.png) | ![控制台总览](docs/assets/screenshot-dashboard.png) |
| **🔌 南向连接 (抓包诊断 / 节点浏览)** | **📦 采集组 (订阅模式 / 绑定 Schema / 模板实例化)** |
| ![通道管理](docs/assets/screenshot-connections.png) | ![采集组管理](docs/assets/screenshot-groups.png) |
| **🏷️ 点位详情 (SSE 实时流 / 管线 / CSV 导入导出)** | **🚨 持久化告警中心 (过滤 / Ack / Resolve)** |
| ![点位详情](docs/assets/screenshot-group-detail.png) | ![告警中心](docs/assets/screenshot-alarms.png) |
| **🔑 系统登录页** | **🧩 插件中心 (v1 / v2 协议 & 异常清单提示)** |
| ![登录页](docs/assets/screenshot-login.png) | 另有 **实时监控 (`/monitor`)**、**设备模板 (`/templates`)** 与 **边缘规则 (`/rules`)** 视图 |

---

## 核心数据与业务模型

网关内部实体遵循严格的物理与逻辑分层设计（定义见 `internal/core/types.go`、`template.go`、`rule_engine.go` 与 `alarm.go`）：

```
[南向插件] ──> [南向连接 Connection] ──> [采集组 Group (poll/subscribe)] ──> [Binding] ──> [北向应用 North App] ──> [北向插件]
  (驱动)            (物理通信链路)           (点位 Tags / 数据管线 Pipeline)      (绑定配置)        (云端出口/DiskQueue)       (协议)
```

| 实体 | 对应概念 | 说明 | 核心字段 |
|---|---|---|---|
| **南向连接** (`Connection`) | 物理通信链路 | 维持到底层设备或网关的 TCP/会话连接，支持 `PacketTracer` TX/RX 原始报文抓包与直连节点浏览 | `driver`, `enabled`, `config` |
| **采集组** (`Group`) | 逻辑子设备 | 统筹轮询（`poll`）或订阅（`subscribe`）采集并关联北向绑定 | `connectionId`, `mode`, `intervalMs`, `bindings`, `device` |
| **点位** (`Tag`) | 物模型属性 | 映射物理寄存器/NodeId，并携带边缘管线参数与编解码规则 | `address`, `type`, `byteOrder`, `decimal`, `bias`, `deadband`, `reportOnChange`, `minReportIntervalMs`, `valueMap` |
| **北向应用** (`NorthApp`) | 云端出口通道 | 维护云端长连接与异步重试 / `DiskQueue` 队列，并通过 `BindingSchema` 定义每绑定私有配置 | `type`, `enabled`, `config` |
| **设备模板** (`DeviceTemplate`) | 可复用物模型模板 | 沉淀标准点位集合，支持以 `addressOffset` 快速实例化多个同类设备采集组 | `driver`, `groupConfig`, `tags` |
| **边缘规则** (`EdgeRule`) | 本地联动规则 | 基于采集样本实时评估多条件与持续防抖/冷却，触发告警或反控写点 | `groupId`, `logic`, `durationMs`, `cooldownMs`, `conditions`, `actions` |
| **持久化告警** (`AlarmRecord`) | 告警历史状态 | 支持按 `dedupeKey` 合并计数、自动恢复（`resolved`）及人工确认/关闭 | `severity`, `status`, `count`, `sourceType`, `ackedBy` |

---

## 协议支持与插件体系

### 1. 南向协议驱动

* **Modbus TCP / RTU (`internal/driver/modbus`, `pkg/modbuslib`)**：
  * RTU 走系统串口（波特率、校验、数据位、停止位），帧格式为地址 + PDU + CRC16，点位地址和批量读写与 TCP 共用。
* **Modbus TCP** 细节：
  * 功能码全覆盖：FC01 (读线圈)、FC02 (读离散输入)、FC03 (读保持寄存器)、FC04 (读输入寄存器)、FC05 (写单线圈)、FC06 (写单寄存器)、FC15 (写多线圈)、FC16 (写多寄存器)。
  * **连续区间智能合并与批量写入**：读取自动合并离散区间；实现了 `BatchTagWriter`（对连续保持寄存器自动合并 FC16 报文写入）、`TagValidator` 与 `PacketTracer` TX/RX 报文追踪。
  * 支持类型：`bool`、`int16`、`uint16`、`int32`、`uint32`、`int64`、`uint64`、`float32`、`float64`、`string`、`bytes`。
  * 字节序全面支持：`AB`、`BA`、`ABCD`、`BADC`、`CDAB`、`DCBA`，支持寄存器 bit 位提取及管线缩放偏置。
* **OPC UA (`internal/driver/opcua`)**：
  * 支持安全策略：`None`、`Basic256Sha256`、`Basic128Rsa15`；安全模式：`None`、`Sign`、`SignAndEncrypt`；支持匿名与用户名密码认证。
  * 实现 `NodeBrowser` 节点树浏览、`TagValidator`、`BatchTagWriter`（单 `WriteRequest` 批量写）、`GroupSyncer` 与 `DataPusher`（`subscribe` 订阅模式服务端推送）。

### 2. 北向数据上送

* **JetLinks 平台官方协议 (`internal/northbound/jetlinksmqtt`)**：
  * 严格遵循官方协议规范 V1.3.1，实现网关 + 子设备模型与动态时间戳 MD5 安全认证。
  * 实现 `BindingSchema`（per-binding `productId` / `deviceId`）与 `BindingAwareNorth`，支持官方读写属性、功能调用下行反控。
* **Generic MQTT (`internal/northbound/mqtt`)**：
  * 支持向通用 MQTT Broker（如 EMQX、Mosquitto）推送数据，实现每绑定独立 `BindingSchema`（`uploadTopic`、`writeTopic`、`payloadFormat`、`qos`）及按绑定动态订阅下行写主题。

### 3. 进程级外部插件协议 (External Plugins)

* 支持 `jetlinks-edge-plugin/v1`（独立进程）与 `jetlinks-edge-plugin/v2`（单进程 `instanceId` 多路复用共享池），详见 [外部插件协议与热插拔](docs/external-plugins.md)。
* 在 `plugins/` 目录放置 Manifest JSON 与对应可执行文件，支持连接/采集组/点位/绑定四类动态 Schema、崩溃重启后自动重同步、热加载与受控 Host Call 双向调用。

---

## 目录结构

```
jetlinks-edge/
├── cmd/jetlinks-edge/              # 程序主入口（main.go，依赖装配与优雅停机）
├── internal/
│   ├── auth/                       # JWT 认证与服务端 TokenVersion 吊销管理
│   ├── config/                     # 配置加载（Viper，支持 YAML/JSON 与环境变量覆盖）
│   ├── core/                       # 核心引擎：Runner、Pipeline、ValueCache、EventBus、DiskQueue、AlarmManager、RuleEngine、DeviceTemplate、PacketTracer
│   ├── driver/
│   │   ├── modbus/                 # Modbus TCP 南向驱动（区间合并、FC16 批量写、抓包挂钩）
│   │   └── opcua/                  # OPC UA 南向驱动（NodeId 浏览、订阅推送、批量写）
│   ├── externalplugin/             # 跨平台外部进程插件管理器（v1 与多路复用 v2 共享进程池）
│   ├── logger/                     # Zap 结构化日志引擎
│   ├── northbound/
│   │   ├── jetlinksmqtt/           # JetLinks 官方网关与子设备 MQTT 协议实现
│   │   └── mqtt/                   # Generic MQTT 通用上送与每绑定主题订阅
│   ├── store/                      # 持久化存储层（纯 Go SQLite / PostgreSQL，含模板/告警/规则/绑定仓储）
│   └── web/                        # Gin Web 路由、中间件、REST API、SSE 实时流与 Prometheus /metrics
├── pkg/
│   └── modbuslib/                  # 纯 Go 自研零外部依赖 Modbus 编解码库与 TCP 客户端
├── web/                            # Vue 3 + Vite + TypeScript + Naive UI 工业控制台
├── plugins/                        # 外部独立进程插件存放目录
├── scripts/                        # 自动化与仿真测试脚本（Modbus 仿真服务、E2E 测试、打包脚本）
├── docs/                           # 完整技术设计、协议规范与实操文档
├── CHANGELOG.md                    # 版本与里程碑变更记录
├── Makefile                        # 统一工程构建脚本
└── config.yaml                     # 默认配置文件
```

---

## 快速开始（Linux 生产部署首选）

### 方式 1：一行在线安装 / 无损升级（最推荐）

自动识别 `linux/amd64` / `linux/arm64`、拉取最新 GitHub Release、校验 `sha256sums.txt`、安装主程序与 6 个官方 v2 插件、配置串口权限与 systemd 沙箱并执行 `/healthz` 探活；重复执行自动进入无损升级模式（保留现有 `config.yaml` 与 `data/`）：

```bash
# 安装最新版本（默认目录 /opt/jetlinks-edge，端口 7001）
curl -fsSL https://raw.githubusercontent.com/jhzhang09/jetlinks-edge/main/scripts/get.sh | sudo sh

# 可选：指定版本或端口（支持 --mirror 指定下载加速前缀）
curl -fsSL https://raw.githubusercontent.com/jhzhang09/jetlinks-edge/main/scripts/get.sh | sudo sh -s -- --version v1.0.0 --port 8080
```

### 方式 2：Docker / GHCR 多架构镜像

GitHub Release 自动构建并推送 `linux/amd64` 与 `linux/arm64` 镜像至 GHCR（无需拉源码或本地编译，内置 6 个官方 v2 插件）：

```bash
# 直接拉起容器（数据目录与插件目录均持久化且可写）
docker run -d --name jetlinks-edge --restart unless-stopped \
  -p 7001:7001 \
  -v jetlinks-edge-data:/app/data \
  -v jetlinks-edge-plugins:/app/plugins \
  ghcr.io/jhzhang09/jetlinks-edge:latest

# 或使用仓库自带 docker-compose.yml（支持 JETLINKS_EDGE_IMAGE 覆盖镜像地址）
docker compose up -d
docker compose logs -f
```

### 方式 3：原生 `.deb` / `.rpm` 系统包（内网工控机首选）

从 [GitHub Releases](https://github.com/jhzhang09/jetlinks-edge/releases) 下载对应架构的包：

```bash
# Debian / Ubuntu / 国产统信等
sudo apt install ./jetlinks-edge_<version>_amd64.deb

# CentOS / RHEL / Rocky / openEuler 等
sudo rpm -Uvh jetlinks-edge_<version>_amd64.rpm
```

系统包自动保护 `/opt/jetlinks-edge/config.yaml`（`conffiles` / `noreplace`），注册 `jetlinks-edge.service` 并内置 6 个官方 v2 插件。

### 方式 4：离线自包含 Bundle 安装

```bash
# 1. 本地打包（生成 deployments/edge-bundle.tar.gz，自动包含 6 个官方 v2 插件）
make bundle

# 2. 拷贝至目标 Linux 服务器并解压安装（全平台包目录名为 edge-bundle-linux-amd64）
scp deployments/edge-bundle-linux-amd64.tar.gz user@edge-box:/tmp/
ssh user@edge-box
tar -xzf /tmp/edge-bundle-linux-amd64.tar.gz -C /opt/
cd /opt/edge-bundle-linux-amd64
sudo ./scripts/install.sh
```

**生产运维常用命令**：
```bash
sudo systemctl status  jetlinks-edge              # 检查服务状态
sudo systemctl restart jetlinks-edge              # 重启服务
journalctl -u jetlinks-edge -f                    # 实时查看日志
jetlinks-edge restore -c /opt/jetlinks-edge/config.yaml <backup.db>  # 离线恢复 SQLite 快照
JETLINKS_EDGE_NEW_ENCRYPTION_KEY=<new-key> jetlinks-edge rekey -c /opt/jetlinks-edge/config.yaml  # 离线轮换/启用配置加密密钥
sudo /opt/jetlinks-edge/scripts/uninstall.sh --keep-data             # 卸载并保留数据与配置
```

### 方式 5：本地源码构建与开发调试

```bash
# 一键全栈构建并运行
make build
make run

# 开发模式（后端 :7001 + 前端 Vite 热重载 :5173）
make dev

# 跨平台发布打包（可选 make bundle-all-docker）
make bundle-all
```

---

## 配置参考

支持通过 `config.yaml` 或系统环境变量进行配置。环境变量优先级高于配置文件。

### 核心环境变量速查

所有配置项均遵循 `JETLINKS_EDGE_<SECTION>_<KEY>` 命名规约：

| 环境变量 | 默认值 | 说明 |
|---|---|---|
| `JETLINKS_EDGE_WEB_ADDR` | `0.0.0.0:7001` | Web 管理控制台与 RESTful API 监听地址与端口 |
| `JETLINKS_EDGE_WEB_PRODUCTION` | `false` | 生产模式标识；开启时拒绝使用默认弱口令与初始 JWT 密钥 |
| `JETLINKS_EDGE_WEB_JWT_SECRET` | `jetlinks-edge-default-secret-change-me` | JWT Token 签名密钥（生产环境务必修改） |
| `JETLINKS_EDGE_WEB_TOKEN_TTL` | `24h` | 用户登录 Token 有效期 |
| `JETLINKS_EDGE_WEB_DEFAULT_USER` | `admin` | 首次初始化默认管理员用户名 |
| `JETLINKS_EDGE_WEB_DEFAULT_PASSWORD` | `admin123` | 首次初始化默认管理员密码 |
| `JETLINKS_EDGE_WEB_STATIC_DIR` | `""` | 前端静态目录（留空表示启用内嵌模式；填路径用于外挂调试） |
| `JETLINKS_EDGE_WEB_TRUSTED_PROXIES` | `[]` | 反向代理 CIDR 白名单（防 X-Forwarded-For 伪造绕过限流） |
| `JETLINKS_EDGE_WEB_METRICS_MODE` | `open`（安装模板默认 `localhost`） | `/metrics` 访问控制：`open` / `localhost` / `private` / `auth` |
| `JETLINKS_EDGE_WEB_TLS_CERT` | `""` | 可选：HTTPS 服务端证书路径（与 `TLS_KEY` 成对设置时启用原生 HTTPS） |
| `JETLINKS_EDGE_WEB_TLS_KEY` | `""` | 可选：HTTPS 服务端私钥路径 |
| `JETLINKS_EDGE_LOG_LEVEL` | `info` | 日志级别：`debug` / `info` / `warn` / `error` |
| `JETLINKS_EDGE_LOG_OUTPUT` | `stdout` | 日志输出目标：`stdout` / `stderr` / `file:/path/to/log` |
| `JETLINKS_EDGE_LOG_FORMAT` | `console` | 日志格式：`console`（文件输出自动去除 ANSI 颜色）或 `json` |
| `JETLINKS_EDGE_LOG_MAX_SIZE_MB` | `50` | 文件日志单文件上限（MiB，`0` 表示不轮转） |
| `JETLINKS_EDGE_LOG_MAX_BACKUPS` | `5` | 文件日志最多保留历史文件数（`0` 表示不按数量清理） |
| `JETLINKS_EDGE_LOG_MAX_AGE_DAYS` | `14` | 文件日志最长保留天数（`0` 表示不按时间清理） |
| `JETLINKS_EDGE_STORAGE_DRIVER` | `sqlite` | 存储引擎：`sqlite`（纯 Go 零依赖）或 `postgres` |
| `JETLINKS_EDGE_STORAGE_DSN` | `data/jetlinks-edge.db` | 数据库路径（相对路径自动以可执行程序所在目录为基准） |
| `JETLINKS_EDGE_STORAGE_BACKUP_INTERVAL` | `0s`（生产模板默认 `24h`） | SQLite 自动在线快照备份周期（`0s` 为仅手动备份） |
| `JETLINKS_EDGE_STORAGE_BACKUP_MAX_KEEP` | `10` | SQLite 快照最多保留份数 |
| `JETLINKS_EDGE_STORAGE_ENCRYPTION_KEY` | `""` | 可选：静态密钥加密主口令（≥16 字符），开启后以 AES-256-GCM 透明加密连接/北向配置与设备密钥 |
| `JETLINKS_EDGE_COLLECTOR_MAX_CONCURRENCY` | `100` | 采集调度器最大并发任务数 |
| `JETLINKS_EDGE_COLLECTOR_READ_TIMEOUT` | `3s` | 南向单次点位读取超时时间 |
| `JETLINKS_EDGE_COLLECTOR_WRITE_TIMEOUT` | `3s` | 南向单次点位写入超时时间 |
| `JETLINKS_EDGE_COLLECTOR_RECONNECT_DELAY` | `5s` | 南向/北向断线自动重连间隔时间 |
| `JETLINKS_EDGE_COLLECTOR_ALARM_RETENTION` | `720h` | 已解决历史告警自动清理保留时长（`0s` 表示不自动清理） |
| `JETLINKS_EDGE_PLUGINS_ENABLED` | `true` | 是否启用外部独立进程扩展插件 |
| `JETLINKS_EDGE_PLUGINS_DIRECTORY` | `plugins` | 外部插件配置文件与可执行程序所在目录 |
| `JETLINKS_EDGE_PLUGINS_ALLOW_UPLOAD` | `true` | 是否允许通过 Web 控制台上传/卸载外部插件包（高安全场景建议设为 `false`） |

---

## 本地仿真与测试

项目自带一套轻量级仿真与全链路测试工具（**仅依赖 Python 3 标准库，无外部 pip 包依赖**）：

### 1. 启动模拟 Modbus TCP 设备
```bash
# 启动本地 Modbus TCP 仿真响应器（监听 5020 端口，保持寄存器 0/1/2 预设值 100/200/300）
python3 scripts/mock_modbus_server.py 5020
```
在网关管理后台添加南向连接 `127.0.0.1:5020`，即可采集测试数据。

### 2. 执行端到端自动化验收测试 (E2E)
```bash
# 启动网关服务后运行一键全链路自动化测试
python3 scripts/e2e_test.py
```
自动测试链路：登录认证 → 校验插件 Schema → 创建南向连接 → 创建采集组与设备身份 → 添加点位 → 采集数据质量与数值验证 → 主动写/读寄存器 → 多采集组共享与解绑测试。

### 3. 代码规约与单元测试
```bash
make test    # 运行全项目单元测试（启用 -race 内存并发竞争检测）
make vet     # 运行 Go 静态规约检查
make lint    # 运行 golangci-lint 深度代码分析
```

---

## 核心技术文档导航

| 领域 | 文档指引 | 内容说明 |
|---|---|---|
| **架构与模型** | [系统架构设计](docs/architecture.md) | 总体设计、调度器 Runner、引用计数复用与生命周期 |
| **术语与概念** | [概念与术语规范](docs/terminology.md) | 物理连接、采集组、点位与北向应用的严格定义与映射关系 |
| **外部插件扩展** | [外部插件协议与热插拔](docs/external-plugins.md) | 独立进程插件 JSON 管道通信协议、Manifest 格式与热加载 |
| **南向驱动** | [Modbus TCP 采集插件](docs/south-modbus.md) | 寄存器功能码映射、连续区间合并算法、字节序及缩放 |
| **南向驱动** | [OPC UA 采集插件](docs/south-opcua.md) | 安全模式与策略、证书认证、节点树 Browse 批量导入技巧 |
| **北向集成** | [JetLinks 平台接入指南](docs/north-jetlinks.md) | 官方网关与子设备模型、MD5 动态认证、Topic 与指令交互 |
| **北向集成** | [Generic MQTT 插件指引](docs/north-generic.md) | 通用 MQTT 数据推送与下行控制指令映射 |
| **云端落地实操** | [JetLinks 平台实操集成](docs/jetlinks-integration.md) | 从平台创建网关产品、子设备到边缘网关上线的完整实战指南 |
| **运维与可视化** | [运维中心与拓扑看板设计](docs/operations-center-design.md) | 拓扑图、趋势折线图与告警中心的交互与状态模型设计 |

---

## 路线图 (Roadmap)

完整演进记录与后续规划见 [docs/roadmap.md](docs/roadmap.md)。

- [x] **v0.5.0 / v0.5.1-baseline**：
  - 进程级外部独立插件热插拔架构（v1）与插件中心
  - 实时拓扑图视觉分层与动态数据流动画
  - 纯 Go SQLite 架构解耦，支持无 CGO 全平台编译
- [x] **Phase 1 ~ Phase 3（安全加固、管线化与工业网关增强）**：
  - JWT `TokenVersion` 吊销、登录限流、可信代理与安全响应头
  - 核心管线化（偏置 `bias` / 死区 `deadband` / 变化上送 / 心跳周期 / 值映射 `valueMap`）、`ValueCache`、`EventBus` 与 SQLite `DiskQueue` 断网续传
  - 北向 `BindingSchema` 每绑定私有配置、Modbus FC16 批量写合并、OPC UA `subscribe` 订阅模式与单请求批量写
  - 多路复用外部插件协议 `jetlinks-edge-plugin/v2`（共享进程池 + 双向 Host Call + 崩溃自恢复重建）
  - 设备物模型模板库、`addressOffset` 实例化、CSV/JSON 批量点位导入预演与导出、整包配置导入导出、持久化告警中心、边缘联动规则引擎
  - SSE 一次性 Ticket 实时点位流、TX/RX 报文抓包诊断与 Prometheus `/metrics`
- [x] **Phase 4 ~ Phase 7（插件生态、通用写控、数据可靠性与 Linux 交付）**：
  - 零外部依赖 `pkg/pluginsdk` 与 6 个官方 v2 插件随包/随镜像交付：`south-simulator`、`south-http`、`south-s7`、`south-mqtt`、`north-webhook`、`north-influxdb`
  - 本地历史趋势查询/导出、`DiskQueue` 检查与安全补发、规则条件与 `emit_event` 联动增强、配置导入 `?dryRun=true` 差异预览与一键脱敏诊断包
  - 通用点位写控（`WriteMin`/`WriteMax` 边界校验、脉冲写入与取消安全复位、写后立即回读并推送 SSE、`TagWriteModal.vue`）及 Modbus FC15 线圈合并写 / `forceSingleWriteFC16`
  - SQLite 定时自动快照与 Prometheus 指标、快照上传校验、带 `pre-restore` 保护点的在线原子恢复与离线 `jetlinks-edge restore` 命令、Web 插件包上传与卸载
  - Linux 一键安装/升级（`scripts/get.sh`）、GHCR 多架构镜像（`linux/amd64`、`linux/arm64`）、`.deb`/`.rpm` 安装包与带安全加固的 `systemd` 服务
- [ ] **后续规划**：
  - IEC-104、BACnet/IP 等更多工业协议插件
  - 节点高可用部署、多节点统一纳管与远程灰度升级（OTA）
  - 按需提供精细化多用户 RBAC 权限体系

---

## License

本项目基于 [Apache 2.0](LICENSE) 许可证分发。
