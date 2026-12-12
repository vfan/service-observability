# 课前全景导读：Prometheus + Loki + Grafana (+ Tempo) 如何协同工作？

> **一句话总结**：**Prometheus 负责监控指标，Loki 负责日志，Tempo 负责链路追踪，Grafana 负责统一查询和可视化展示。**  
> 四者组合起来，即可搭建一套完整、轻量的现代云原生可观测性系统（LGTM / PLG 栈）。

---

## 一、三者的关系

```mermaid
flowchart TB
    A[业务服务 / Go / Node.js / Nginx]
    B[服务器 / Docker / K8s]
    C[Prometheus<br/>指标采集与存储]
    D[Grafana Alloy<br/>日志采集]
    E[Loki<br/>日志存储与查询]
    F[Grafana<br/>统一可视化平台]
    G[监控大盘]
    H[日志检索]
    I[告警通知]

    A -->|Metrics| C
    B -->|Exporter| C
    A -->|Logs| D
    B -->|Logs| D
    D --> E
    C --> F
    E --> F
    F --> G
    F --> H
    F --> I
```

---

## 二、各自负责什么

| 对比项 | Prometheus | Loki | Grafana |
| :--- | :--- | :--- | :--- |
| **核心定位** | 指标监控系统 | 日志聚合系统 | 可视化平台 |
| **处理数据** | Metrics | Logs | 多种数据源 |
| **数据存储** | 时序数据库（TSDB） | 日志块及标签索引 | 主要存储自身配置 |
| **查询语言** | PromQL | LogQL | 使用对应数据源的查询语言 |
| **数据采集** | 主动拉取（Pull）为主 | 接收采集器推送（Push） | 主要负责查询与展示 |
| **典型用途** | CPU、内存、QPS、延迟 | 错误日志、业务日志 | 监控大盘、分析、告警 |

### 1. Prometheus —— 系统运行得怎么样？

主要关注数值型数据及其随时间的变化。例如：
- CPU 使用率 85%
- 内存使用率 72%
- 每秒请求数 1,200
- 接口平均响应时间 350ms
- HTTP 500 错误率 3%

Go 服务通常暴露一个 `/metrics` 接口，Prometheus 定时拉取：

```text
http_requests_total{method="GET",status="200"} 10245
http_requests_total{method="GET",status="500"} 35
online_users 1280
```

通过 PromQL 查询最近 5 分钟的 QPS：

```promql
sum(rate(http_requests_total[5m]))
```

### 2. Loki —— 系统具体发生了什么？

主要负责存储和检索日志。例如 Go 服务输出的日志：

```text
2026-12-12 10:01:23 INFO 用户登录成功 user_id=1001
2026-12-12 10:01:25 ERROR 数据库连接超时
2026-12-12 10:01:26 ERROR Redis connection refused
```

通过 **Grafana Alloy** 采集容器日志并发送给 Loki。通过 LogQL 查询订单服务中的错误日志：

```logql
{service="order-service"} |= "ERROR"
```

甚至可以统计最近 5 分钟的错误日志数量：

```logql
sum(count_over_time({service="order-service"} |= "ERROR" [5m]))
```

Loki 的设计借鉴了 Prometheus，主要对标签建立索引，日志正文压缩存储，通常比全文索引方案更节省索引资源。

### 3. Grafana —— 统一查看系统运行情况

Grafana 可以同时连接多个数据源（Prometheus、Loki、Tempo、MySQL、PostgreSQL、Elasticsearch 等）。你可以在同一个 Dashboard 中同时展示：

| 监控面板 | 数据来源 |
| :--- | :--- |
| CPU 使用率曲线 | Prometheus |
| 内存使用率曲线 | Prometheus |
| 接口 QPS / P95 / P99 延迟 | Prometheus |
| 错误日志数量 / 实时错误日志详情 | Loki |
| 单次请求的跨服务调用瀑布图 | Tempo |
| 每日新增用户量 | MySQL |

---

## 三、实际排查问题时如何配合

假设你的 Go 服务突然出现大量请求失败：

```mermaid
flowchart TD
    A[Grafana 发出告警<br/>接口错误率超过 5%]
    B[查询 Prometheus<br/>发现 10 点开始响应时间激增]
    C[查询 Prometheus<br/>发现数据库连接池耗尽]
    D[切换到 Loki<br/>查看对应时间段的错误日志]
    E[发现大量数据库查询超时日志]
    F[进一步排查慢 SQL 和数据库负载]

    A --> B --> C --> D --> E --> F
```

整个过程可以在 Grafana 中一站式完成：
- **Prometheus 帮你发现问题。**
- **Loki 帮你定位问题。**
- **Grafana 将两者关联起来。**

---

## 四、如果再加一个 Tempo（三大支柱闭环）

现代可观测性（Observability）体系通常包含三大支柱：

| 类型 | 中文 | 代表组件 | 解决的问题 |
| :--- | :--- | :--- | :--- |
| **Metrics** | 指标 | Prometheus | 系统运行得怎么样？ |
| **Logs** | 日志 | Loki | 系统发生了什么？ |
| **Traces** | 链路追踪 | Tempo | 一次请求到底慢在哪里？ |

例如一次请求经过多个微服务：

```mermaid
flowchart LR
    A[网关<br/>10ms] --> B[用户服务<br/>20ms]
    B --> C[订单服务<br/>30ms]
    C --> D[库存服务<br/>800ms]
    D --> E[数据库<br/>15ms]
    style D fill:#ffcccc,stroke:#d33,color:#900
```

Tempo 可以帮助你直观发现这次请求的绝大部分耗时都卡在了库存服务中，并且能通过 `trace_id` 一键跳回 Loki 查看该次请求的详细报错日志。

---

## 五、推荐的三阶段教学路线

给 Go 服务端开发或应届生全栈培训设计可观测性课程，推荐循序渐进分三个阶段：

| 阶段 | 技术组合 | 学习目标 | 对应本仓库课时 |
| :--- | :--- | :--- | :--- |
| **第一阶段** | Prometheus + Grafana | 服务监控、性能指标、PromQL、告警 | 第 8 课 |
| **第二阶段** | Loki + Grafana Alloy + Grafana | 结构化日志、日志采集、LogQL、故障排查 | 第 1~7 课 |
| **第三阶段** | OpenTelemetry + Tempo | 分布式链路追踪、跨服务性能分析、三柱联动 | 第 9 课 |

> **选型建议**：对于一般的中小型项目，**Prometheus + Loki + Grafana + Alloy** 就已经可以满足大部分日常监控和日志分析需求；当微服务调用链超过 3 跳时，再引入 **OpenTelemetry + Tempo** 补齐链路追踪。

---

👉 **开始学习**：[第 1 课：为什么需要可观测性？](./01-why-observability.md)  
↩️ **返回目录**：[课程导学与目录](./README.md)
