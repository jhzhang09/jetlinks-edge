# 外部插件协议与热插拔（v1 与多路复用 v2）

JetLinks Edge 支持两类插件：随主程序编译的内置插件，以及通过独立进程加载的外部插件。外部插件不依赖 Go 的 `plugin.so`，因此 Linux、macOS、Windows 均使用同一套生命周期模型，也不要求插件与主程序使用相同 Go 版本或相同开发语言（只要支持 Stdio NDJSON 即可）。

## 目录与清单

默认扫描 `config.yaml` 同目录下的 `plugins/`。每个插件由一个 JSON 清单和一个可执行文件组成：

```json
{
  "apiVersion": "jetlinks-edge-plugin/v2",
  "kind": "driver",
  "command": "./example-driver",
  "args": [],
  "descriptor": {
    "type": "example-driver",
    "name": "Example Driver",
    "version": "2.0.0",
    "capabilities": ["polling", "read", "write", "batch-write", "push"],
    "connectionSchema": [],
    "configSchema": [],
    "tagSchema": [],
    "bindingSchema": []
  }
}
```

* `apiVersion`：支持 `"jetlinks-edge-plugin/v1"`（单实例进程模型）或 `"jetlinks-edge-plugin/v2"`（多路复用共享进程池模型）。加载清单时会自动填充 `descriptor.protocolVersion`。
* `kind=driver`：南向插件；`kind=north`：北向插件。
* `descriptor.bindingSchema`：可选。用于声明每个「采集组 ↔ 北向应用」绑定所需的私有配置字段（例如通用 MQTT 的 `uploadTopic`/`writeTopic`/`qos`，或 JetLinks 的 `productId`/`deviceId`）。
* 安全校验：
  * `command` 必须位于插件目录内且具有可执行权限，禁止路径穿越。
  * 外部插件不能覆盖内置插件或其他外部插件的 `descriptor.type`。
  * 主程序会校验清单和可执行文件的 SHA-256；替换任意一项后再次扫描会触发重建。
  * 插件子进程仅继承基础环境（如 `PATH`、`LANG`、`TZ` 等）与 `JETLINKS_EDGE_PLUGIN_PROTOCOL`，不继承主进程数据库密码、JWT 密钥等敏感环境变量。

---

## 协议 v1：单实例进程协议 (`jetlinks-edge-plugin/v1`)

每个 Connection 或 NorthApp 拥有独立插件进程。主程序通过 `stdin` 逐行发送 JSON 请求，插件通过 `stdout` 逐行返回 JSON 响应（可并发，响应带回原 `id` 即可），`stderr` 接入主程序结构化日志。

请求 / 响应示例：

```json
{"id":1,"method":"connect","payload":{"instanceId":"conn-1","config":{}}}
{"id":1,"result":{"connected":true,"stats":{}}}
```

失败响应：

```json
{"id":1,"error":"connection refused"}
```

* **v1 南向方法**：`connect`、`disconnect`、`readTags`、`writeTag`、`invokeFunction`、`browse`。
* **v1 北向方法**：`start`、`onMessage`、`stop`。
* **v1 受控 Host Call**（插件写入 `stdout`，主程序通过 `stdin` 回复）：
  * `executeCommand`：执行有归属校验的南向读写或功能调用。
  * `groupStatus`：读取指定采集组运行状态。

---

## 协议 v2：多路复用共享进程协议 (`jetlinks-edge-plugin/v2`)

v2 针对大规模多连接/多设备接入设计：**同一插件类型共享一个长期运行（或按需拉起）的插件子进程池**，并在请求、响应和双向 Host Call 中携带 `instanceId` 进行上下文多路复用，同时原生支持点位校验、配置同步、批量写、事件订阅推送、绑定感知与崩溃后自动重同步。

### 1. 消息信封与多路复用规则

* 主程序 → 插件请求：

```json
{"id":101,"instanceId":"drv-conn-1","method":"readTags","payload":{"tags":[...]}}
```

* 插件 → 主程序响应：

```json
{"id":101,"instanceId":"drv-conn-1","result":[...]}
```

* 插件 → 主程序双向 Host Call（必须设置 `"hostCall":true` 且带回所属 `instanceId`）：

```json
{"id":9001,"hostCall":true,"instanceId":"drv-conn-1","method":"pushValues","payload":{"groupId":"group-1","values":[...]}}
```

主程序回复：

```json
{"id":9001,"hostCall":true,"instanceId":"drv-conn-1","result":{"accepted":1}}
```

### 2. 实例生命周期方法（通用）

| 方法 | 请求 Payload | 响应 Result | 说明 |
|---|---|---|---|
| `initInstance` | `instanceId`, `name`/`appId`, `config` | 任意（可为空） | 初始化或重初始化逻辑连接/北向实例；进程崩溃重启后主程序会自动重新下发 |
| `closeInstance` | 空对象 `{}` | 空 | 销毁对应 `instanceId` 实例状态 |
| `status` | 空 | `DriverStatus` / `NorthState` | 轮询汇报运行态连接状态、错误信息与统计计数 |

### 3. 南向扩展方法 (`kind=driver`, v2)

| 方法 | 请求 Payload | 响应 Result | 对应 Go 接口 |
|---|---|---|---|
| `validateTag` | `tag` | 空（失败返回 `error`） | `core.TagValidator` |
| `syncGroup` | `group`, `tags` | 空 | `core.GroupSyncer`（每次热重载自动同步且在重启后自动重放） |
| `removeGroup` | `groupId` | 空 | 采集组停止/删除时清理驱动侧订阅或缓存 |
| `readTags` | `tags` | `TagValue[]` | `core.TagReader` |
| `writeTag` | `tag`, `value` | 空 | `core.TagWriter` |
| `writeTags` | `writes: [{tag, value}]` | `TagWriteResult[]` / 错误映射 | `core.BatchTagWriter` |
| `browse` | `nodeId` | `NodeItem[]` | `core.NodeBrowser` |
| `invokeFunction` | `functionId`, `inputs` | 任意 JSON | `core.FunctionInvoker` |

v2 南向支持的 **Host Call**：
* `pushValues`：主动向主程序推送订阅式采集值（Payload：`{"groupId":"...","values":[TagValue...]}`），直接进入 Runner 数据处理管线并分发至北向/SSE/规则引擎。

### 4. 北向扩展方法 (`kind=north`, v2)

| 方法 | 请求 Payload | 响应 Result | 对应 Go 接口 |
|---|---|---|---|
| `registerBinding` | `group`, `binding` | 空（成功即视为已注册） | `core.BindingAwareNorth`（重连/重启后自动重同步） |
| `deregisterBinding` | `group`, `binding` | 空 | 解除采集组绑定同步 |
| `send` | `message: NorthMessage` | 空 | `core.NorthMessageHandler`（`message.bindingConfig` 包含每绑定私有配置） |

v2 北向支持的 **Host Call**：
* `executeCommand`：执行经过归属校验的平台下行控制命令。
* `groupStatus` / `getGroupStatus`：查询指定采集组当前连接状态与点位统计。

---

## 热插拔流程与错误可观测性

1. 将 Manifest JSON 和可执行文件原子写入 `plugins/` 目录。
2. 目录监听器自动感知变更并平滑重构注册表；也可在 Web **插件中心** 点击「扫描并应用」，或调用 `POST /api/v1/plugins/reload`（仅 `admin` 角色）。
3. 若个别插件 Manifest 无效或二进制不可执行，不会阻塞其他正常插件加载；错误原因会记录在 `GET /api/v1/plugins` 的 `errors` 字段并在插件中心高亮提示。
4. v2 进程异常退出后，共享进程池会在下次调用（或重启恢复周期）自动拉起进程、按顺序重放所有存活实例的 `initInstance` 及对应 `syncGroup` / `registerBinding`。

---

## Go 插件 SDK（`pkg/pluginsdk`）与内置示例插件

项目提供零外部依赖的 Go SDK `pkg/pluginsdk`，封装了 v2 多路复用 NDJSON Stdio RPC、并发请求分发、`instanceId` 隔离、双向 Host Call 与优雅停机：

- 南向插件实现 `pluginsdk.DriverInstance`（可选实现 `TagWriter`、`BatchTagWriter`、`TagValidator`、`GroupSyncer`、`NodeBrowser`、`FunctionInvoker`），调用 `pluginsdk.ServeDriver(ctx, factory)`。
- 北向插件实现 `pluginsdk.NorthInstance`（可选实现 `BindingAware`），调用 `pluginsdk.ServeNorth(ctx, factory)`。

仓库自带六个可直接运行的示例插件：

- `cmd/plugins/south-simulator`（南向波形仿真插件 `simulator`）
- `cmd/plugins/south-http`（南向 HTTP/REST 轮询插件 `http-poller`）
- `cmd/plugins/south-s7`（南向西门子 S7Comm 插件 `siemens-s7`）
- `cmd/plugins/south-mqtt`（南向 MQTT 订阅插件 `mqtt-sub`）
- `cmd/plugins/north-webhook`（北向 HTTP Webhook 插件 `http-webhook`）
- `cmd/plugins/north-influxdb`（北向 InfluxDB Line Protocol 插件 `influxdb-line`）

执行以下命令即可一键编译并生成 Manifest 到 `plugins/`：

```bash
make plugins
```

随后重启网关或在控制台 **插件中心** 点击「扫描并应用」即可热加载。

