# 系统原理与核心代码详解

本文档深入解析本项目的底层实现机制，涵盖**跨服务链路串联**、**Promtail 采集与标签治理**、**Loki 存储架构**以及**Go 服务端核心代码**。

---

## 1. 跨服务链路串联原理（`X-Request-ID`）

在微服务架构中，一次用户请求往往会跨越多个服务进程。为了让分散在不同容器中的日志能够关联到同一次请求，本项目采用了轻量级的 `X-Request-ID` 请求头透传方案：

```mermaid
sequenceDiagram
    autonumber
    participant B as 浏览器
    participant N as Nginx (:8080)
    participant O as order-service (:8081)
    participant I as inventory-service (:8082)

    B->>N: POST /api/orders
    N->>O: 转发请求
    Note over O: requestLogMiddleware 检查 X-Request-ID<br/>若缺失则生成 req-xxxxxxxxxxxx
    Note over O: reqLogger 绑定 request_id、order_id 等上下文
    O->>I: POST /internal/inventory/reserve<br/>Header: X-Request-ID: req-...
    Note over I: 提取 X-Request-ID 并绑定到 reqLogger
    I-->>O: 返回库存扣减结果 / 模拟异常
    Note over O: 记录业务结果日志 + 中间件汇总日志
    O-->>B: 返回响应（Header 携带 X-Request-ID）
```

通过这种方式，无论是 `order-service` 还是 `inventory-service` 输出的每一行 JSON 日志，都会携带完全相同的 `request_id` 字段。在 Grafana 中只需按该字段过滤，即可还原完整调用链路。

---

## 2. 日志采集与存储原理

### 2.1 Promtail 采集流水线

Promtail 负责将容器标准输出（`stdout`）中的日志采集、清洗并推送到 Loki，核心配置位于 [promtail-config.yaml](../observability/promtail/promtail-config.yaml)：

```mermaid
flowchart LR
    A["容器 stdout<br/>(JSON 日志行)"] --> B["Docker Engine<br/>(/var/run/docker.sock)"]
    B -->|"docker_sd_configs<br/>过滤 logging=promtail"| C["relabel_configs<br/>提取 service / container"]
    C -->|"pipeline_stages<br/>json 解析 level"| D["labels 阶段<br/>仅将 level 设为索引标签"]
    D -->|"POST /loki/api/v1/push"| E["Loki"]
```

关键配置解析：
1. **服务发现（`docker_sd_configs`）**：Promtail 通过挂载宿主机 `/var/run/docker.sock` 动态感知容器启停，并通过 `filters` 仅采集带有 `logging=promtail` 标签的业务容器，避免采集自身或基础设施的无关日志。
2. **元数据重写（`relabel_configs`）**：从 Docker 容器元数据 `__meta_docker_container_label_com_docker_compose_service` 中提取 `service` 标签，从 `__meta_docker_container_name` 提取 `container` 标签。
3. **标签基数控制（`pipeline_stages`）**：
   - 使用 `json` 阶段从日志体中提取 `level` 字段。
   - **最佳实践**：仅将低基数（枚举值有限）的 `level`、`service`、`container` 设为 Loki Label；**切勿**将 `request_id`、`order_id` 等高基数字段设为 Label，否则会导致 Loki 为每个唯一 ID 创建独立的数据流（Stream），引发内存与索引爆炸。

---

### 2.2 Loki 是如何存储日志的？

与 Elasticsearch 对日志内容建立全字段倒排索引不同，**Loki 仅对标签（Labels）建立索引，日志原文则被压缩后以数据块（Chunks）形式存储**。核心配置位于 [loki-config.yaml](../observability/loki/loki-config.yaml)。

```mermaid
flowchart TB
    Push["Promtail Push 写入<br/>{service='order-service', level='ERROR'} + JSON 原文"] --> Ingester["Loki Ingester<br/>按 Label 组合划分 Stream"]
    Ingester -->|压缩打包| Chunks["Chunk 存储<br/>/loki/chunks (filesystem)"]
    Ingester -->|定期刷盘| Index["Index 索引<br/>boltdb-shipper (prefix: index_, 24h 切片)"]
    Query["Grafana LogQL 查询"] --> Querier["Loki Querier"]
    Querier -->|1. 先查索引定位 Stream| Index
    Querier -->|2. 拉取对应 Chunk 解压并管道过滤| Chunks
```

#### 配置要点拆解（`loki-config.yaml`）：
- **索引引擎（`store: boltdb-shipper`）**：
  - 在单机或轻量级部署模式下，Loki 使用内置的嵌入式键值数据库 BoltDB 存储倒排索引（Label 集合到 Chunk ID 的映射）。
  - `period: 24h` 表示每 24 小时按天切分一个索引文件（前缀为 `index_`），便于后续按天清理过期数据。
- **对象/块存储（`object_store: filesystem`）**：
  - `chunks_directory: /loki/chunks`：用于存放经过压缩（默认 Snappy/Gzip）的日志正文数据块。生产环境中通常替换为 S3、OSS 或 GCS 等对象存储，实现存算分离。
  - `rules_directory: /loki/rules`：用于存放告警规则配置。
- **写入限制（`limits_config`）**：
  - `reject_old_samples: true` 与 `reject_old_samples_max_age: 168h`：拒绝写入超过 7 天（168 小时）的历史旧日志，防止乱序时间戳撑爆内存。
- **关于持久化**：当前 [docker-compose.yaml](../docker-compose.yaml) 中未对 `/loki` 目录挂载宿主机 Volume，因此 `docker compose down` 重建容器后日志数据会重置，适合作为干净的实验环境；如需持久化，可在 `loki` 服务下挂载 `./data/loki:/loki`。

---

## 3. 关键服务端代码解析

两个 Go 微服务均基于 Go 1.22 标准库实现，零第三方依赖，核心设计围绕**结构化日志**、**请求上下文绑定**与**超时/错误分级**展开。

### 3.1 `order-service`（订单服务）

源码路径：[backend/order-service/main.go](../backend/order-service/main.go)

#### ① 结构化 JSON Logger 初始化
在 `main()` 中使用标准库 `log/slog` 的 `NewJSONHandler` 将日志直接输出到 `os.Stdout`，并通过 `.With("service", "order-service")` 注入全局服务标识：

```go
logger = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
    Level: slog.LevelInfo,
})).With("service", "order-service")
```

#### ② 统一请求日志中间件（`requestLogMiddleware`）
该中间件包裹了所有 HTTP 路由，负责四件事：
1. **过滤健康检查噪音**：跳过 `/health` 路径，避免探针日志淹没业务日志。
2. **生成与回写 `X-Request-ID`**：若请求头未携带 `X-Request-ID`，则调用 `randomHex(6)` 生成 `req-<12位hex>`，同时写入请求头与响应头。
3. **捕获响应状态码**：通过自定义 `statusRecorder` 包装 `http.ResponseWriter`，拦截 `WriteHeader` 记录最终 HTTP 状态码。
4. **按状态与耗时动态分级**：
   - `status >= 500` → `logger.Error`
   - `status >= 400` 或 `durationMs > 1000` → `logger.Warn`（自动捕获慢请求）
   - 其他情况 → `logger.Info`

#### ③ 业务上下文绑定与下游超时控制
在 `handleCreateOrder` 中，通过 `logger.With(...)` 派生出请求级 `reqLogger`，一次性绑定 `request_id`、`order_id`、`sku`、`quantity`、`mode`，后续该请求内的所有日志无需重复传参：

```go
reqLogger = reqLogger.With("order_id", orderID, "sku", req.SKU, "quantity", req.Quantity, "mode", req.Mode)
```

调用下游 `inventory-service` 时（`callInventoryService`）：
- 将 `reqID` 写入下游请求头 `httpReq.Header.Set("X-Request-ID", reqID)`。
- 使用全局 `httpClient = &http.Client{Timeout: 2500 * time.Millisecond}` 强制限定下游超时时间为 **2.5 秒**。当下游触发 `timeout` 模式（休眠 3.2 秒）时，`order-service` 会捕获 `context.DeadlineExceeded` / `os.IsTimeout(err)`，记录 `ERROR` 日志并返回 `504 Gateway Timeout`。

---

### 3.2 `inventory-service`（库存服务）

源码路径：[backend/inventory-service/main.go](../backend/inventory-service/main.go)

#### ① 接收透传的 `X-Request-ID`
在 `handleReserve` 入口处从 HTTP Header 读取 `X-Request-ID` 并绑定到 `reqLogger`，确保下游日志与上游 `order-service` 共享同一个 `request_id`：

```go
reqID := r.Header.Get("X-Request-ID")
if reqID == "" {
    reqID = "unknown"
}
reqLogger := logger.With("request_id", reqID)
```

#### ② 多场景故障注入（`Mode` 分支）
`handleReserve` 根据请求体中的 `mode` 字段模拟生产环境常见故障，输出不同级别的日志与 HTTP 状态码：

| `mode` | 模拟场景 | 日志级别 | HTTP 状态码 | 关键日志字段 |
| :--- | :--- | :--- | :--- | :--- |
| `normal` | 正常扣减（20~80ms 随机延迟） | `INFO` | `200 OK` | `remaining_stock`, `duration_ms` |
| `slow` | 数据库慢查询（1.2s~1.8s 延迟） | `WARN` | `200 OK` | `db_query`, `duration_ms` |
| `timeout` | 数据库行锁等待超时（休眠 3.2s） | `WARN` → `ERROR` | `408 Request Timeout` | `expected_wait_ms`, `duration_ms` |
| `out_of_stock` | 库存不足业务异常 | `WARN` | `409 Conflict` | `available`, `requested` |
| `error` | 数据库连接池耗尽 | `ERROR` | `500 Internal Server Error` | `active_conns`, `max_conns` |

> 注：内存库存 `stock` 使用 `sync.Mutex` 保证并发安全；当模拟正常下单导致库存不足时会自动重置为 `100`，方便持续压测与演示。

---

## 4. Grafana 自动化配置（Provisioning）

为了让环境启动后无需手动配置数据源和导入面板，项目在 [docker-compose.yaml](../docker-compose.yaml) 中通过环境变量与只读卷挂载实现了零配置启动：
- **免登录配置**：`GF_AUTH_ANONYMOUS_ENABLED=true` 与 `GF_AUTH_ANONYMOUS_ORG_ROLE=Admin`。
- **自动注入数据源**：挂载 `observability/grafana/provisioning/datasources/loki.yaml`，将 `http://loki:3100` 注册为默认数据源。
- **自动加载首页大盘**：通过 `GF_DASHBOARDS_DEFAULT_HOME_DASHBOARD_PATH` 指定默认首页为 `go-logs-dashboard.json`，大盘内已预设 `$request_id` 模板变量，支持从前端控制台携带参数一键跳转过滤。
