# Go 微服务日志可观测性实战（Go + Promtail + Loki + Grafana）

一个面向云原生开发者的**服务端日志可观测性实战教程与参考实现**。项目通过 `Docker Compose` 一键编排前端故障演练台、两个零第三方依赖的 Go 微服务，以及完整的日志收集、存储与可视化体系（`Promtail` + `Loki` + `Grafana`），演示如何在分布式架构中实现结构化日志输出、低成本存储与跨服务链路排查。

---

## 1. 系统架构与数据流

本项目包含两条核心链路：**业务请求链路**（同步 HTTP 调用）与 **日志可观测链路**（异步采集、存储与查询）。

```mermaid
flowchart LR
    User["浏览器 / 客户端<br/>(localhost:8080)"] -->|HTTP /api/orders| Nginx["Nginx 前端控制台<br/>(frontend)"]
    Nginx -->|反向代理| Order["order-service<br/>(Go :8081)"]
    Order -->|"POST /internal/inventory/reserve<br/>透传 X-Request-ID"| Inventory["inventory-service<br/>(Go :8082)"]

    Order -->|stdout JSON 日志| DockerLog["Docker 容器日志<br/>(json-file)"]
    Inventory -->|stdout JSON 日志| DockerLog

    DockerLog -->|"docker_sd 自动发现<br/>解析 level 标签"| Promtail["Promtail<br/>(日志采集器)"]
    Promtail -->|"HTTP Push<br/>/loki/api/v1/push"| Loki["Loki (:3100)<br/>(索引 + Chunk 存储)"]
    Loki -->|LogQL 查询| Grafana["Grafana<br/>(localhost:3000)"]

    Order -->|GET /metrics| Prometheus["Prometheus (:9090)<br/>(时序指标采集与存储)"]
    Inventory -->|GET /metrics| Prometheus
    Prometheus -->|PromQL 查询| Grafana
```

### 核心设计亮点
- **零第三方依赖的 Go 服务**：基于 Go 1.22 标准库 `log/slog` 输出结构化 JSON 日志，无需引入外部日志库即可实现字段绑定与级别控制，镜像构建轻量快速。
- **跨服务请求追踪（`X-Request-ID`）**：`order-service` 在中间件层自动生成或透传 `X-Request-ID`，并在调用 `inventory-service` 时写入请求头，实现单次请求在多服务间的完整日志串联。
- **Loki 低基数标签最佳实践**：Promtail 仅将低基数字段（`service`、`container`、`level`）提取为 Loki Index Label，将高基数字段（`request_id`、`order_id`、`sku`）保留在 JSON 日志体中，从根本上避免索引膨胀。
- **开箱即用的 Grafana Provisioning**：已配置匿名访问（Admin 权限）、自动注入 Loki 数据源及预设大盘，启动后即可直接查看实时日志与指标。

---

## 2. 快速启动

确保本地已安装 `Docker` 与 `Docker Compose`，在项目根目录执行：

```bash
docker compose up -d --build
```

启动完成后访问以下地址：
- **故障演练控制台**：http://localhost:8080
- **Grafana 日志大盘**（免登录，自动进入预设大盘）：http://localhost:3000
- **Grafana Prometheus 指标大盘**：http://localhost:3000/d/go-metrics-o11y
- **Prometheus 控制台**：http://localhost:9090
- **Loki 就绪检查**：http://localhost:3100/ready

停止并清理容器与网络：
```bash
docker compose down
```

---

## 3. 实战演练指南

### 演练一：结构化日志（JSON）与集中采集
1. 打开演练控制台 http://localhost:8080 ，分别点击 **「正常下单」** 与 **「模拟一波混合流量」**。
2. 打开 Grafana http://localhost:3000 ，观察顶部的日志量分布柱状图（绿色 `INFO`、橙色 `WARN`、红色 `ERROR`）以及下方的实时日志流。
3. 展开任意一条日志，可以看到 Go `log/slog` 输出的标准结构化字段（如 `time`、`level`、`msg`、`service`、`request_id`、`sku`、`duration_ms` 等），无需正则即可直接被下游解析。

### 演练二：基于 Request ID 的跨服务故障定位
1. 在控制台点击 **「模拟数据库 500」** 或 **「模拟下游超时」**。
2. 在页面下方的「最近请求记录」列表中，点击该条失败记录右侧的 **「追踪日志 ↗」** 按钮。
3. 浏览器会跳转到 Grafana 大盘并自动传入 `var-request_id` 变量，直观呈现同一个请求在 `order-service` 与 `inventory-service` 两个容器中的完整执行轨迹，从而快速定位根因（例如下游数据库连接池耗尽或行锁等待超时）。

### 演练三：使用 LogQL 进行多维日志检索
打开 Grafana Explore（http://localhost:3000/explore ），选择 `Loki` 数据源，尝试以下常用查询：

```logql
# 1. 利用 Label 索引快速过滤所有服务的 ERROR 日志
{service=~"order-service|inventory-service", level="ERROR"}

# 2. 运行时解析 JSON 字段，筛选耗时超过 1000ms 的慢请求
{service="order-service"} | json | duration_ms > 1000

# 3. 按指定 request_id 跨服务追踪完整请求链路
{service=~".+"} | json | request_id="替换成具体的req-xxxx"

# 4. 聚合统计最近 5 分钟各服务的错误日志数量
sum by (service) (count_over_time({level="ERROR"}[5m]))
```

---

## 4. 核心原理解析

为了帮助读者深入理解整套可观测性方案的底层机制，项目单独整理了 [系统原理与核心代码详解（docs/internals.md）](docs/internals.md)，重点涵盖以下内容：

1. **日志采集与存储原理**：
   - **Promtail 服务发现与标签提取**：如何通过 `/var/run/docker.sock` 自动发现带 `logging=promtail` 标签的容器，并通过 `pipeline_stages` 区分 Label 与日志体。
   - **Loki 存储架构（Index + Chunks）**：解析 `loki-config.yaml` 中的 `boltdb-shipper` 索引与 `filesystem` 块存储机制，以及为什么 Loki 不像 Elasticsearch 那样对日志全文建倒排索引。
2. **关键服务端代码实现**：
   - **`order-service`**：`slog.NewJSONHandler` 初始化、`requestLogMiddleware` 中间件如何统一记录状态码与耗时、如何生成并向下游透传 `X-Request-ID`，以及下游超时（`2.5s`）的捕获与分级日志输出。
   - **`inventory-service`**：如何接收并绑定 `request_id` 到请求级 Logger，以及 `normal` / `slow` / `timeout` / `out_of_stock` / `error` 五种故障模拟模式的实现。

---

## 5. 目录结构

```text
.
├── docker-compose.yaml
├── docs/
│   └── internals.md                       # 存储原理、采集链路与服务端核心代码深度解析
├── frontend/                              # Nginx 反向代理 + 故障演练控制台单页
├── backend/
│   ├── order-service/                     # Go 订单服务（生成/透传 X-Request-ID、超时控制）
│   └── inventory-service/                 # Go 库存服务（模拟慢查询/缺货/500/超时）
└── observability/
    ├── loki/loki-config.yaml              # Loki 单机配置（BoltDB 索引 + 本地 Chunk 存储）
    ├── promtail/promtail-config.yaml      # Docker 服务发现 + JSON 级别标签提取
    └── grafana/provisioning/              # 自动注入 Loki 数据源与预设大盘
```
