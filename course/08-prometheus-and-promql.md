# 第 8 课：指标监控——Prometheus 原理与 PromQL 语法实战

> **本节目标**：理解为什么有了日志还需要指标（Metrics），掌握 Prometheus 的数据模型与核心指标类型，学会编写常用 PromQL 语句（QPS、错误率、P95 延迟、业务库存），并能在 Prometheus 原生控制台（`http://localhost:9090/query`）和 Grafana 中熟练排障。

---

## 1. 为什么有了日志，还需要 Prometheus 指标？

日志（Logs）记录的是**“某一次请求发生了什么细节”**，而指标（Metrics）记录的是**“系统整体在一段时间内表现如何”**。

| 维度 | 日志（Loki） | 指标（Prometheus） |
| :--- | :--- | :--- |
| **数据结构** | 文本 / JSON 事件流 | 纯数字 + 时间戳 + 标签（时序数据） |
| **最擅长回答的问题** | “`req-a1b2` 为什么报 500？” | “现在 QPS 是多少？错误率飙升了吗？P95 延迟多少？库存还剩多少？” |
| **存储与计算成本** | 较高（单条日志几百字节） | 极低（每个采样点压缩后仅 1~2 字节） |
| **典型用途** | 定位单次故障根因 | 全局大盘监控、阈值告警、容量评估 |

在我们的项目中，Prometheus 采用 **Pull（主动拉取）模式**：
- `order-service`（[backend/order-service/main.go](../backend/order-service/main.go)）和 `inventory-service`（[backend/inventory-service/main.go](../backend/inventory-service/main.go)）各自暴露了 `GET /metrics` 接口；
- Prometheus 按 [observability/prometheus/prometheus.yml](../observability/prometheus/prometheus.yml) 的配置，每 **5 秒**（`scrape_interval: 5s`）主动拉取一次数据并存入时序数据库（TSDB）；
- Grafana 再通过 **PromQL** 向 Prometheus 查数据画图。

---

## 2. Prometheus 的核心指标类型（结合本项目）

理解 PromQL 之前，必须先认识最常用的 3 种指标类型（在 `/metrics` 输出的 `# TYPE` 行中声明）：

1. **Counter（计数器）**：**只增不减**（除非进程重启归零）。
   - 本项目示例：`http_requests_total{method="POST", path="/api/orders", status="201"}`
   - **用法铁律**：直接看 Counter 原值通常意义不大，一般要配合 `rate()` 或 `increase()` 算速率和增量。
2. **Gauge（仪表盘）**：**可增可减的瞬时值**，像汽车油表或温度计。
   - 本项目示例：`inventory_stock_remaining{sku="SKU-COURSE-001"}`、`go_goroutines`、`go_memstats_alloc_bytes`、`up`
   - **用法**：可以直接查询原值，也可以配合 `avg_over_time()`、`min()`、`max()` 使用。
3. **Histogram（直方图）**：把观测值（如请求耗时）按预设区间（bucket）分桶计数，用来计算 **P50 / P95 / P99 分位数**。
   - 本项目示例：`http_request_duration_seconds_bucket{le="0.5"}`（同时会自动伴随 `_sum` 和 `_count`）
   - **用法**：配合 `histogram_quantile()` 计算百分位延迟。

> 另外还有一种 `Summary` 类型（在客户端直接算好分位数），但在微服务多实例聚合时无法合并，生产中通常优先用 **Histogram**。

### 深入理解：为什么 Counter 要设计成“内存累加、重启归零”？

很多同学第一次看 Counter 时会有两个疑问：**“累计次数是什么？”、“为什么进程重启会归零？这是我们 Demo 特有的吗？”**

1. **用“汽车总里程表 vs 油表”秒懂**：
   - **Counter = 汽车总里程表**：在我们的 Go 代码中就是内存里的 `httpReqTotal[reqKey]++`，每来一个请求就 `+1`（`0 → 1 → 2 → 10245`），**只增不减**。直接画原值只会得到一条永远往右上角爬的斜线；想知道此刻“车速（QPS）”，必须套一层 `rate(http_requests_total[1m])`（过去 1 分钟跑的里程 ÷ 60 秒）。
   - **Gauge = 汽车油表 / 温度计**：可增可减（如剩余库存 `inventory_stock_remaining`、Goroutine 数），直接看当前数值就有意义。
2. **这不是 Demo 特有的，而是全行业通用标准**：
   - 无论 Go 官方 `prometheus/client_golang`、Java Spring Boot Actuator / Micrometer、Node.js `prom-client`，还是 Nginx、Redis、Linux 内核（Node Exporter 的网卡总流量），Counter **全都是在内存里累加、重启即归零**。
3. **为什么不把计数器存进数据库/Redis 防止归零？**
   - **极致性能**：高并发接口内存原子 `+1` 只需几纳秒；每次请求都写 DB/Redis 记监控会把业务拖垮。
   - **容器天生无状态**：Docker / K8s 容器随时发版、扩缩容、重启；业务进程只管记“本次启动以来的账”，**历史数据统一由 Prometheus TSDB 持久化**。
   - **归零由 Prometheus 引擎兜底**：`rate()` / `increase()` 内置 **Counter Reset 检测**——一旦发现数字突然从 `10245` 跌到 `2`，会自动识别为进程重启归零，按 `0 → 2` 平滑计算，永远不会算出负数尖刺。

---

## 3. PromQL 核心语法精讲

一条时间序列（Time Series）在 Prometheus 里长这样：

```text
http_requests_total{service="order-service", method="POST", status="500"}  12
└──── 指标名 ────┘ └────────────────── 标签 (Labels) ──────────────────┘  └值┘
```

### ① 指标选择与 4 种标签匹配符

| 匹配符 | 含义 | 示例 |
| :--- | :--- | :--- |
| `=` | 精确等于 | `http_requests_total{service="order-service"}` |
| `!=` | 不等于 | `http_requests_total{status!="200"}` |
| `=~` | 正则匹配 | `http_requests_total{status=~"5.."}`（匹配所有 5xx） |
| `!~` | 正则排除 | `http_requests_total{path!~"/health\|/metrics"}` |

多个条件用逗号分隔，表示 **AND（且）** 关系：
```promql
http_requests_total{service="order-service", status=~"4..|5.."}
```

### ② 瞬时向量 vs 区间向量（初学者最易混淆）

* **瞬时向量（Instant Vector）**：每个时间序列在**当前时间点**的最新 1 个值。可以直接在 Table / Graph 里画图。
  ```promql
  inventory_stock_remaining
  ```
* **区间向量（Range Vector）**：在指标后面加 `[时间窗口]`，表示取**过去一段时间内的一串采样点**（如 `[1m]`、`[5m]`、`[1h]`）。
  ```promql
  http_requests_total[1m]
  ```
  > **注意**：区间向量**不能直接画折线图**，它必须作为参数传给 `rate()`、`increase()`、`avg_over_time()` 等函数，转换成瞬时向量后才能画图。

### ③ 最核心的 4 个函数

#### 1. `rate()`：计算每秒平均增长速率（最常用于算 QPS）
```promql
# 计算每个服务、每个状态码在最近 1 分钟内的平均每秒请求数 (QPS)
rate(http_requests_total[1m])
```
- `rate()` 会自动处理进程重启导致的 Counter 归零（reset），永远不会算出负数。
- **经验法则**：时间窗口（如 `[1m]`）至少应为 `scrape_interval` 的 **4 倍以上**（本项目抓取间隔 5s，窗口至少用 `[30s]` 或 `[1m]`）。

#### 2. `increase()`：计算时间窗口内的总增量
```promql
# 统计过去 5 分钟一共收到了多少次 500 错误
increase(http_requests_total{status="500"}[5m])
```

#### 3. `irate()`：瞬时速率
只取时间窗口内**最后两个采样点**计算速率，对突发尖峰更敏感，适合盯盘排障；告警和长周期趋势图推荐用更平滑的 `rate()`。

#### 4. `histogram_quantile()`：计算 P50 / P95 / P99 延迟
```promql
# 计算各服务最近 1 分钟的 P95 响应耗时（单位：秒）
histogram_quantile(
  0.95,
  sum by (service, le) (rate(http_request_duration_seconds_bucket[1m]))
)
```
> **关键细节**：做 `sum by (...)` 聚合时，**必须保留 `le` 标签**（`le` 表示 *less than or equal*，即桶的上边界），否则 `histogram_quantile` 不知道每个桶的阈值，会直接报错或无数据。

### ④ 聚合运算符与分组（`by` / `without`）

常用聚合函数：`sum`（求和）、`avg`（平均）、`max`（最大）、`min`（最小）、`count`（计数）、`topk(k, ...)`（前 K 名）。

默认情况下聚合会把所有标签拍扁成一个总值；想按某个维度分组，就用 `by (...)`（保留指定标签）或 `without (...)`（去掉指定标签）：

```promql
# 按服务名和状态码分组，汇总 QPS
sum by (service, status) (rate(http_requests_total[1m]))

# 统计库存最少的 2 个 SKU
bottomk(2, inventory_stock_remaining)
```

### ⑤ 算术运算与条件过滤

PromQL 支持 `+`、`-`、`*`、`/`、`%` 以及 `>`、`<`、`>=`、`<=`、`==`、`!=`：

```promql
# 1. 把 Go 堆内存字节数换算成 MB
go_memstats_alloc_bytes / 1024 / 1024

# 2. 筛选出当前剩余库存低于 30 的商品（常用于配置告警规则）
inventory_stock_remaining < 30

# 3. 计算 order-service 最近 5 分钟的 5xx 错误率（百分比）
sum(rate(http_requests_total{service="order-service", status=~"5.."}[5m]))
/
sum(rate(http_requests_total{service="order-service"}[5m]))
* 100
```

---

## 4. 动手实验：在 Prometheus UI 敲出第一批查询

1. 先打开前端实验台 http://localhost:8080 ，点击 2 次 **「模拟一波混合流量」** 制造一些请求数据。
2. 打开 Prometheus 抓取状态页 http://localhost:9090/targets ，确认 `order-service` 和 `inventory-service` 的 State 均为绿色的 **`UP`**。
3. 打开 Prometheus 查询控制台 http://localhost:9090/query ，依次执行下面 5 条查询，并对比 **Table** 与 **Graph** 视图的区别：

```promql
# 实验 1：查看各 SKU 实时剩余库存（Gauge）
inventory_stock_remaining

# 实验 2：查看各服务每秒请求速率（Counter + rate + sum by）
sum by (service, status) (rate(http_requests_total[1m]))

# 实验 3：查看各服务 P95 响应耗时（Histogram + histogram_quantile）
histogram_quantile(0.95, sum by (service, le) (rate(http_request_duration_seconds_bucket[1m])))

# 实验 4：查看各服务内存占用（MB）
go_memstats_alloc_bytes / 1024 / 1024

# 实验 5：把「正常下单」点几次，观察库存下降与 QPS 曲线联动
```

4. 最后打开 Grafana 的 **「Go 服务 Prometheus 指标大盘」**（http://localhost:3000/d/go-metrics-o11y ），点任意面板右上角的 **Edit**，你会发现 Grafana 里的每一张图，底层正是由上面这些 PromQL 驱动的。

---

## 5. 新手最常踩的 3 个坑

1. **直接拿 Counter 画图，看到一条永远向上爬的斜线**：Counter 只能说明“启动以来累计了多少次”，想看当前流量（QPS）一定要套一层 `rate(xxx[1m])`。
2. **`histogram_quantile` 聚合时漏掉 `le` 标签**：写成 `sum by (service) (rate(..._bucket[1m]))` 会导致没有结果，必须写成 `sum by (service, le) (...)`。
3. **两个不同标签集的指标直接相除得到空结果（Empty query result）**：做 `A / B`（如算错误率）时，分子和分母的标签集合必须能对齐，通常需要先各自用 `sum(...)` 或 `sum by (service) (...)` 统一维度后再相除。

---

## 6. 从课程 Demo 到生产级可观测性架构

我们本套课程的实验环境已经打通了 **业务日志（Loki）+ 业务指标（Prometheus）+ 统一可视化（Grafana）**。如果把这套体系推广到真实生产环境，只需要在现有基础上做三点自然演进，就能构成完整的企业级架构：

```mermaid
flowchart TB
    subgraph 数据源层["一、数据源层"]
        A["业务服务 / Go / Node.js / Nginx"]
        B["服务器 / Docker / K8s"]
    end

    subgraph 采集与存储层["二、采集与存储层"]
        C["Prometheus<br/>指标采集与存储"]
        D["Grafana Alloy<br/>日志采集"]
        E["Loki<br/>日志存储与查询"]
    end

    subgraph 可视化与告警层["三、统一可视化与告警层"]
        F["Grafana<br/>统一可视化平台"]
        G["监控大盘"]
        H["日志检索"]
        I["告警通知"]
    end

    A -->|Metrics / Pull| C
    B -->|Exporter / Pull| C
    A -->|Logs| D
    B -->|Logs| D
    D -->|Push| E
    C --> F
    E --> F
    F --> G
    F --> H
    F --> I
```

### 生产演进的 3 个关键点
1. **Promtail → Grafana Alloy**：本课程为了入门概念清晰使用了 `Promtail`；在生产环境中，Grafana 官方已推荐演进为新一代统一采集器 **Grafana Alloy**，它既能收集日志推送给 Loki，也能同时采集指标和链路追踪（OpenTelemetry）。
2. **补齐基础设施指标（Exporter）**：除了业务服务自己暴露 `/metrics` 外，生产环境通常还会部署 **Node Exporter**（采集主机 CPU/内存/磁盘）和 **cAdvisor / kube-state-metrics**（采集 Docker/K8s 容器资源），统一交给 Prometheus 定时拉取。
3. **闭环告警通知（Alerting）**：在 Grafana 中直接基于 PromQL（如 5xx 错误率 > 5%、库存 < 10）或 LogQL 配置告警规则，触发后自动推送到企业微信、钉钉、飞书或 Slack，真正做到“故障先于用户发现”。

---

⬅️ **上一课**：[第 7 课：排障闭环——Grafana 自动化配置与 LogQL 实战](./07-grafana-and-logql.md)  
➡️ **下一课**：[第 9 课：链路追踪——OpenTelemetry 与 Grafana Tempo 三柱联动](./09-opentelemetry-and-tempo.md)  
↩️ **返回目录**：[课程导学与目录](./README.md)
