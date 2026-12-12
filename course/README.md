# 服务端可观测性系列课：Logs + Metrics + Traces 全链路实战

欢迎来到这套实战系列课！本课程依托本仓库中的 **Go + Nginx + Grafana Alloy + Loki + Prometheus + Tempo + Grafana** 微服务演示项目，带你从零理清一条 HTTP 请求流经的每一个环节、可观测性三大支柱的核心原理，以及生产环境中**“为什么一定要这样做”**的工程原因。

> 💡 **课堂演示 PPT**：直接用浏览器打开 [ppt/index.html](../ppt/index.html) 即可全屏演示（支持键盘 `←` `→` 翻页、`ESC` 总览、`B` 快捷键与代码一键复制）。

---

## 课程目标

学完本系列课后，你将能够：
1. 理解微服务架构下为什么不能靠“登服务器翻文件”排障，建立完整的可观测性认知。
2. 掌握请求入口（Nginx）、业务服务（Go `log/slog` 与 HTTP 中间件）、日志采集（Promtail）、日志存储（Loki）与可视化查询（Grafana + LogQL）各自的核心职责。
3. 掌握生产级日志系统的关键最佳实践（12-Factor 标准输出、低基数标签设计、`X-Request-ID` 跨服务串联、下游超时防护）。

---

## 学习路线图

```mermaid
flowchart LR
    L1["01. 为什么需要<br/>可观测性"] --> L2["02. Nginx<br/>反向代理"]
    L2 --> L3["03. Go 结构化日志<br/>log/slog"]
    L3 --> L4["04. HTTP 中间件与<br/>X-Request-ID"]
    L4 --> L5["05. Docker 日志与<br/>Promtail 采集"]
    L5 --> L6["06. Loki 存储原理与<br/>标签治理"]
    L6 --> L7["07. Grafana 与<br/>LogQL 排障闭环"]
    L7 --> L8["08. Prometheus 与<br/>PromQL 指标实战"]
    L8 --> L9["09. OpenTelemetry<br/>与 Tempo 链路追踪"]
```

---

## 课程目录

| 课时 | 标题 | 核心关键词 |
| :--- | :--- | :--- |
| 课前导读 | [全景总览：Prometheus + Loki + Grafana (+ Tempo)](./00-plg-overview.md) | 三者关系、分工对比、排查配合、三阶段教学路线 |
| 课前速查 | [核心名词词典（Glossary）](./00-glossary.md) | 全链路高频术语大白话解释与类比速查 |
| 第 1 课 | [为什么需要可观测性？](./01-why-observability.md) | 分布式排障痛点、三大支柱（Logs / Metrics / Traces）、全局架构 |
| 第 2 课 | [请求入口：Nginx 反向代理与动静分离](./02-nginx-and-gateway.md) | 反向代理、跨域（CORS）、`proxy_pass`、`X-Forwarded-For`、超时保护 |
| 第 3 课 | [告别 `fmt.Println`：结构化日志与 `log/slog`](./03-go-structured-logging.md) | JSON 结构化日志、日志级别划分、12-Factor `stdout` 原则 |
| 第 4 课 | [跨服务串联：Go HTTP 中间件与 `X-Request-ID`](./04-http-middleware-and-request-id.md) | HTTP 中间件、洋葱模型、`statusRecorder`、请求追踪、下游 Timeout |
| 第 5 课 | [日志采集：Docker 日志与采集器原理（Promtail → Alloy）](./05-promtail-log-collection.md) | `json-file` 驱动、采集解耦、Grafana Alloy、`docker_sd`、JSON 解析 |
| 第 6 课 | [日志存储：Loki 架构与标签设计最佳实践](./06-loki-storage-and-labels.md) | Loki vs ES、Index + Chunks、**高基数标签爆炸**、`boltdb-shipper` |
| 第 7 课 | [排障闭环：Grafana 自动化配置与 LogQL 实战](./07-grafana-and-logql.md) | Provisioning、LogQL 管道与聚合、生产排障 SOP |
| 第 8 课 | [指标监控：Prometheus 原理与 PromQL 语法实战](./08-prometheus-and-promql.md) | Pull 模型、Counter/Gauge/Histogram、PromQL、RED 指标 |
| 第 9 课 | [链路追踪：OpenTelemetry 与 Tempo 三柱联动](./09-opentelemetry-and-tempo.md) | Trace / Span、W3C `traceparent`、OTLP、Tempo 瀑布图、Logs↔Traces 跳转 |

---

## 课前准备

在开始第 1 课之前，请先在项目根目录启动整套实验环境：

```bash
docker compose up -d --build
```

启动后确认以下页面均可正常打开：
- 故障演练控制台：http://localhost:8080
- Grafana 可观测性大盘：http://localhost:3000
- Prometheus 查询控制台：http://localhost:9090/query

> 建议边读课程、边对照项目源码与 Grafana 界面动手操作，理解会深刻得多。
