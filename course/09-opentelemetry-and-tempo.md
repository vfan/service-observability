# 第 9 课：链路追踪——OpenTelemetry 与 Grafana Tempo 三柱联动

> **本节目标**：理解分布式链路追踪（Traces）的核心概念（Trace、Span、W3C `traceparent`、OTLP 协议），看懂本项目如何用零第三方依赖的 Go 代码向 **Grafana Tempo** 上报链路，并在 Grafana 中实现 **Metrics ↔ Traces ↔ Logs 三大支柱无缝跳转**。

---

## 1. 为什么有了 Logs 和 Metrics，还需要 Traces？

当一个下单请求依次经过多个微服务时：

```mermaid
flowchart LR
    A["网关 / Nginx<br/>10ms"] --> B["order-service<br/>30ms"]
    B --> C["inventory-service<br/>1,500ms"]
    C --> D["DB 慢查询<br/>1,480ms"]
    style C fill:#ffcccc,stroke:#d33,color:#900
    style D fill:#ffcccc,stroke:#d33,color:#900
```

- **Metrics（Prometheus）** 告诉你：“`order-service` 的 P95 耗时飙升到了 1.6 秒！”（**发现问题**）
- **Traces（Tempo）** 直接画出一张**时间轴瀑布图（Waterfall）**，一眼看穿 1.6 秒里 1.48 秒都卡在了 `inventory-service` 的 `db.query` 上！（**定位瓶颈在哪一跳**）
- **Logs（Loki）** 告诉你这一跳具体的 SQL、参数和报错堆栈！（**定位具体根因**）

---

## 2. 链路追踪的 4 个核心概念

1. **Trace（一条完整调用链）**：一次外部请求从进入系统到返回结果的完整生命周期，全局唯一标识为 32 位十六进制的 **`trace_id`**。
2. **Span（一个操作片段）**：Trace 中的单个工作单元（如一次 HTTP 接收、一次下游 HTTP 调用、一次数据库查询）。每个 Span 包含：
   - `span_id`（16 位十六进制）与 `parent_span_id`（父节点，用来拼出树状瀑布图）；
   - `startTime`、`endTime`（计算耗时）；
   - `attributes`（附加元数据，如 `http.status_code`、`sku`、`db.system`）；
   - `status`（`OK` 或 `ERROR`）。
3. **W3C `traceparent` 透传协议**：跨服务传递上下文的国际标准 HTTP Header：
   ```text
   traceparent: 00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01
                │  └──────── 32位 trace_id ────────┘ └── 16位 span_id ┘ │
                └版本                                                  └采样标志
   ```
4. **OTLP（OpenTelemetry Protocol）**：云原生可观测性的统一上报协议。业务服务只需把 Span 按标准 OTLP（HTTP `:4318/v1/traces` 或 gRPC `:4317`）发出去，后端无论是 **Grafana Tempo**、**Jaeger** 还是商业 APM 都能直接接收，彻底消除厂商锁定。

---

## 3. 本项目中的链路追踪实现

为了让课堂零依赖快速构建，我们在两个 Go 服务中用不到 140 行标准库代码实现了符合 **OTLP/HTTP JSON 规范** 的轻量追踪器：

- [backend/order-service/trace.go](../backend/order-service/trace.go) 与 [backend/order-service/main.go](../backend/order-service/main.go)：
  - 入口中间件生成/解析 `trace_id` 和 `serverSpanID`，同时写入所有 `slog` JSON 日志的 `trace_id` 字段；
  - 调用下游 `inventory-service` 时创建子 Span（`HTTP POST inventory-service/internal/inventory/reserve`），并通过 `traceparent` Header 透传给下游；
  - 请求结束时异步 POST 到 `http://tempo:4318/v1/traces`。
- [backend/inventory-service/trace.go](../backend/inventory-service/trace.go) 与 [backend/inventory-service/main.go](../backend/inventory-service/main.go)：
  - 从 `traceparent` 还原上游的 `trace_id` 和 `parent_span_id`；
  - 上报服务端 Span（`POST /internal/inventory/reserve`）以及数据库操作子 Span（`db.query ...`）。

因此，你在 Tempo 里看到的每一次下单请求，都会呈现出清晰的 **4 层调用瀑布图**：
1. `order-service`：`POST /api/orders`（Server Span）
2. `order-service`：`HTTP POST inventory-service/internal/inventory/reserve`（Client Span）
3. `inventory-service`：`POST /internal/inventory/reserve`（Server Span）
4. `inventory-service`：`db.query ...`（DB Span，慢查询/报错一目了然）

---

## 4. 三柱联动配置：Loki ↔ Tempo 一键互跳

我们在 Grafana Provisioning 中预置了双向关联：
1. **从日志跳链路**：[observability/grafana/provisioning/datasources/loki.yaml](../observability/grafana/provisioning/datasources/loki.yaml) 配置了 `derivedFields`，自动识别日志 JSON 中的 `"trace_id":"..."`，点击即可直达 Tempo 瀑布图。
2. **从链路跳日志**：[observability/grafana/provisioning/datasources/tempo.yaml](../observability/grafana/provisioning/datasources/tempo.yaml) 配置了 `tracesToLogsV2`，在 Tempo 瀑布图任意 Span 上点击 **Logs for this span**，自动带上 `trace_id` 跳回 Loki 查关联日志。

---

## 5. 动手实验：体验完整的「Metrics → Traces → Logs」黄金排障路径

1. 打开前端实验台 http://localhost:8080 ，点击 **「模拟慢查询」** 和 **「模拟数据库 500」**。
2. **方式 A（一键直达瀑布图）**：在页面下方「最近请求记录」中，点击紫色 **「链路 ↗」** 按钮，直接打开 Grafana Tempo 查看该请求的 4 层 Span 瀑布图。
3. **方式 B（模拟真实线上三柱联动）**：
   - 先看 **Grafana 指标大盘**（http://localhost:3000/d/go-metrics-o11y ）：发现 P95 延迟飙升或 5xx 曲线冒头；
   - 切到 **Grafana Explore → Tempo**（http://localhost:3000/explore ）搜索最近 15 分钟的 Trace，点开耗时最长或标红报错的那一条，观察瀑布图定位到 `inventory-service` 的 `db.query`；
   - 点击 **Logs for this span**，一键跳到 **Loki** 看到该次请求在两个服务里的全部结构化 JSON 日志，锁定最终根因！

---

⬅️ **上一课**：[第 8 课：指标监控——Prometheus 原理与 PromQL 语法实战](./08-prometheus-and-promql.md)  
↩️ **返回目录**：[课程导学与目录](./README.md)
