# Plugins

把外部插件清单（`*.json`）和对应可执行文件放在此目录。

## 官方 v2 外部插件（基于 `pkg/pluginsdk`）

仓库内置四个可一键构建的 v2 外部插件：

- `south-simulator`（南向波形仿真插件：支持轮询、`subscribe` 推送、写入覆盖、故障注入与节点浏览）
- `south-http`（南向 HTTP/REST 轮询插件：支持 JSONPath 取值、同端点请求合并、Bearer/Basic/Header 认证与 HTTP 回写）
- `north-webhook`（北向 HTTP Webhook 插件：支持 `POST`/`PUT`、自定义 Header、HMAC-SHA256 签名、重试与按绑定覆盖 URL）
- `north-influxdb`（北向 InfluxDB Line Protocol 插件：支持 InfluxDB v2/VictoriaMetrics、精度/Extra Tags、事件标签与按绑定覆盖 measurement）

在项目根目录执行：

```bash
make plugins
```

会自动将可执行文件及对应 Manifest（`*.json`）生成到本目录，随后在控制台 **插件中心** 点击「扫描并应用」即可热加载。

协议、SDK 用法、示例清单和热重载流程见 [`docs/external-plugins.md`](../docs/external-plugins.md)。
