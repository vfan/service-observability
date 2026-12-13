# Go 微服务可观测性全链路实战（LGTM 全栈）

一个面向云原生与服务端开发者的**可观测性全链路实战教程与参考实现**。项目通过 `Docker Compose` 一键编排前端故障演练台、两个**零第三方依赖**的 Go 微服务，以及完整的 **LGTM（Loki + Grafana + Tempo + Prometheus/Metrics）+ Grafana Alloy** 可观测性体系，直观演示 **Logs（日志）+ Metrics（指标）+ Traces（链路追踪）** 三大支柱如何联动排障。

![故障演练与流量控制台](docs/images/01-frontend-console.png)

---

## 1. 系统架构与数据流

本项目包含两条核心链路：**业务请求链路**（同步 HTTP 调用）与 **可观测性链路**（异步采集、存储与关联查询），业务代码与基础设施完全解耦。

```mermaid
flowchart LR
    User["浏览器 / 客户端<br/>(localhost:8080)"] -->|HTTP /api/orders| Nginx["Nginx 前端控制台<br/>(frontend)"]
    Nginx -->|"反向代理<br/>透传 X-Request-ID"| Order["order-service<br/>(Go :8081)"]
    Order -->|"POST /internal/inventory/reserve<br/>透传 X-Request-ID + traceparent"| Inventory["inventory-service<br/>(Go :8082)"]

    Nginx -->|stdout JSON 日志| DockerLog["Docker 容器日志<br/>(json-file)"]
    Order -->|stdout JSON 日志| DockerLog
    Inventory -->|stdout JSON 日志| DockerLog

    DockerLog -->|"docker.sock 自动发现<br/>解析 level 标签"| Alloy["Grafana Alloy (:12345)<br/>(日志采集管道)"]
    Alloy -->|"HTTP Push"| Loki["Loki (:3100)<br/>(日志索引 + Chunk 存储)"]

    Order -->|GET /metrics| Prometheus["Prometheus (:9090)<br/>(时序指标拉取与存储)"]
    Inventory -->|GET /metrics| Prometheus

    Order -->|"OTLP/HTTP :4318"| Tempo["Grafana Tempo (:3200)<br/>(分布式链路追踪)"]
    Inventory -->|"OTLP/HTTP :4318"| Tempo

    Loki -->|LogQL| Grafana["Grafana (:3000)<br/>(统一大盘 · 检索 · 三柱联动)"]
    Prometheus -->|PromQL| Grafana
    Tempo -->|TraceQL| Grafana
```

### 核心设计亮点
- **零第三方依赖的 Go 服务**：仅使用 Go 标准库实现 `log/slog` JSON 结构化日志、Prometheus `/metrics` 暴露（Counter / Gauge / Histogram）以及 OpenTelemetry OTLP/HTTP JSON 链路追踪上报，镜像构建极快、代码透明易读。
- **三层日志与全链路串联**：Nginx (`frontend`) → `order-service` → `inventory-service` 全程透传 `X-Request-ID` 与 W3C `traceparent`，在 Grafana 中支持 **Logs ↔ Traces 一键双向跳转**。
- **Grafana Alloy 可视化采集管道**：替代传统 Promtail，仅将低基数字段（`service`、`container`、`level`）提取为 Loki Label，高基数字段（`request_id`、`trace_id`、`order_id`）保留在 JSON 正文中避免索引爆炸。
- **开箱即用的 Grafana Provisioning**：内置匿名 Admin 登录、Loki / Prometheus / Tempo 三大数据源、双向关联跳转及两套预设大盘，启动即用。

![Grafana Alloy 可视化采集管道拓扑](docs/images/05-alloy-topology.png)

---

## 2. 快速启动

确保本地已安装 `Docker` 与 `Docker Compose`，在项目根目录执行：

```bash
docker compose up -d --build
```

启动完成后访问以下地址：

| 服务 / 面板 | 访问地址 | 说明 |
|---|---|---|
| **故障演练控制台** | http://localhost:8080 | 触发正常下单、慢查询、库存不足、500、超时与混合流量 |
| **Grafana 日志大盘** | http://localhost:3000/d/go-logs-o11y/go-service-logs | 免登录，按 Service / Level / Request ID 检索跨服务日志 |
| **Grafana 指标大盘** | http://localhost:3000/d/go-metrics-o11y | QPS、P50/P95 延迟、错误率、各 SKU 实时剩余库存与 Go 运行时指标 |
| **Grafana Explore（Tempo / Loki）** | http://localhost:3000/explore | 自由编写 LogQL / PromQL / TraceQL 与查看 Tempo 瀑布图 |
| **Prometheus 控制台** | http://localhost:9090/query | 直接调试 PromQL 表达式与查看 Targets 抓取状态 |
| **Grafana Alloy UI** | http://localhost:12345/graph | 查看实时日志采集管道拓扑图 |

停止并清理容器与网络：
```bash
docker compose down
```

---

## 3. 三大支柱实战演练

### 演练一：日志可观测性（Logs · Alloy + Loki）
1. 打开演练控制台 http://localhost:8080 ，点击 **「正常下单」**、**「模拟慢查询」**、**「模拟数据库 500」** 或 **「模拟一波混合流量」**。
2. 点击任意请求记录右侧的 **「日志 ↗」**，或直接打开 Grafana 日志大盘，观察顶部的三色柱状图（绿色 `INFO`、橙色 `WARN`、红色 `ERROR`）以及下方 `frontend` → `order-service` → `inventory-service` 三层结构化 JSON 日志流。

![Grafana 日志可观测性大盘](docs/images/02-grafana-logs.png)

常用 **LogQL** 检索示例（在 Grafana Explore → `Loki` 中尝试）：
```logql
# 1. 利用 Label 索引快速过滤所有服务的 ERROR 日志
{service=~".+", level="ERROR"}

# 2. 先文本粗筛，再解析 JSON 筛选耗时超过 1000ms 的慢请求
{service="order-service"} |= "completed" | json | duration_ms > 1000

# 3. 按指定 request_id 跨三服务串联完整请求轨迹
{service=~".+"} |= "替换成具体的request_id"

# 4. 日志转指标：统计最近 5 分钟各服务报错数
sum by (service) (count_over_time({level="ERROR"}[5m]))
```

---

### 演练二：指标监控（Metrics · Prometheus + PromQL）
打开 Grafana 指标大盘（http://localhost:3000/d/go-metrics-o11y ），可实时查看服务在线状态（`up`）、按状态码统计的累计请求数、各 SKU 当前剩余库存（Gauge）、QPS、P50/P95 响应延迟（Histogram）以及 Go Goroutines / 堆内存趋势：

![Grafana Prometheus 指标大盘](docs/images/03-grafana-metrics.png)

常用 **PromQL** 实战表达式（在 http://localhost:9090/query 中可直接运行）：
```promql
# 1. 各服务实时 QPS（Counter 必须配合 rate()）
sum by (service) (rate(http_requests_total[1m]))

# 2. 各服务 P95 响应延迟（注意 sum by 中必须保留 le 标签）
histogram_quantile(0.95, sum by (service, le) (rate(http_request_duration_seconds_bucket[1m])))

# 3. 当前各 SKU 剩余库存（Gauge 瞬时值）
inventory_stock_remaining
```

---

### 演练三：分布式链路追踪与三柱联动（Traces · OpenTelemetry + Tempo）
1. 在控制台点击 **「模拟慢查询」**（耗时 1.2~1.8s），然后点击该条记录右侧的紫色 **「链路 ↗」** 按钮。
2. 页面会直接打开 Grafana Tempo 展示该请求的 **4 层调用瀑布图**，一眼锁定耗时瓶颈在 `inventory-service` 的 `db.query SELECT stock FOR UPDATE (slow)`。
3. 点击右上角 **「Logs for this trace」**，即可一键带着 `trace_id` 跳回 Loki 查看该次请求的原始报错/慢查询日志，完成 **Metrics → Traces → Logs** 排障闭环。

![Grafana Tempo 4 层调用瀑布图](docs/images/04-tempo-waterfall.png)

---

## 4. 配套课程讲义与资料

本项目配套了从 0 到 1 的系列中文课程文档，按学习顺序组织在 `course/` 目录中：

| 章节 | 讲义文件 | 核心内容 |
|---|---|---|
| 导学 | [course/README.md](course/README.md) · [名词速查表](course/00-glossary.md) | 学习路线与核心术语速查 |
| 第 00 课 | [PLG + Tempo 全景概览](course/00-plg-overview.md) | 三大支柱关系、组件分工与三阶段落地路线 |
| 第 01 课 | [为什么需要可观测性](course/01-why-observability.md) | 从 `fmt.Println` 到云原生解耦架构 |
| 第 02 课 | [Nginx 反向代理与网关架构](course/02-nginx-and-gateway.md) | 动静分离、CORS、IP 透传与超时梯度 |
| 第 03 课 | [Go 结构化日志（log/slog）](course/03-go-structured-logging.md) | Twelve-Factor `stdout` 规范、上下文绑定与分级矩阵 |
| 第 04 课 | [HTTP 中间件与 X-Request-ID](course/04-http-middleware-and-request-id.md) | `statusRecorder`、跨服务串联与无超时雪崩防范 |
| 第 05 课 | [日志采集管道（Promtail / Alloy）](course/05-promtail-log-collection.md) | `docker.sock` 自动发现、标签重写与采集解耦 |
| 第 06 课 | [Loki 存储架构与标签治理](course/06-loki-storage-and-labels.md) | Index + Chunks 原理与高基数灾难避坑 |
| 第 07 课 | [Grafana Provisioning 与 LogQL](course/07-grafana-and-logql.md) | 声明式大盘、LogQL 性能漏斗与 On-Call 排障 SOP |
| 第 08 课 | [Prometheus 原理与 PromQL 实战](course/08-prometheus-and-promql.md) | Pull 模型、Counter/Gauge/Histogram 与 RED 指标 |
| 第 09 课 | [OpenTelemetry 与 Tempo 链路追踪](course/09-opentelemetry-and-tempo.md) | Trace/Span、W3C `traceparent`、OTLP 与三柱联动 |
| 原理速查 | [系统原理与核心代码详解](docs/internals.md) | 底层实现与核心代码逐段解析 |

---

## 5. 目录结构

```text
.
├── docker-compose.yaml                    # 全栈一键编排（Frontend + 2 Go Services + LGTM + Alloy）
├── course/                                # 00 ~ 09 配套实战课程讲义（Markdown）
├── docs/
│   ├── internals.md                       # 存储原理、采集链路与服务端核心代码深度解析
│   └── images/                            # README 实拍效果图
├── frontend/                              # Nginx 反向代理（JSON 访问日志）+ 故障演练控制台
├── backend/
│   ├── order-service/                     # Go 订单服务（slog + /metrics + OTLP Trace 上报）
│   └── inventory-service/                 # Go 库存服务（模拟慢查询/缺货/500/超时 + DB Span）
└── observability/
    ├── alloy/config.alloy                 # Grafana Alloy Docker 日志自动发现与 JSON 解析管道
    ├── loki/loki-config.yaml              # Loki 单机配置（BoltDB 索引 + 本地 Chunk 存储）
    ├── prometheus/prometheus.yml          # Prometheus 抓取配置（5s 间隔）
    ├── tempo/tempo.yaml                   # Grafana Tempo OTLP（4317/4318）接收与本地存储配置
    └── grafana/provisioning/              # 声明式数据源（含 Loki ↔ Tempo 互跳）与预设大盘
```
