# 课前速查：核心名词词典（Glossary）

在学习服务端与云原生可观测性时，经常会遇到各种英文缩写和架构术语。本页按链路顺序整理了本系列课中出现的所有高频名词，用**大白话 + 类比**帮你快速建立直觉。

---

## 一、架构与网络基础

| 名词 | 英文 | 通俗解释 | 在本项目中的体现 |
| :--- | :--- | :--- | :--- |
| **可观测性** | Observability (o11y) | 不打断点、不登服务器，仅靠系统向外输出的日志、指标和链路数据，就能推断出内部哪里出了问题。 | 整套 Promtail + Loki + Grafana 体系 |
| **反向代理** | Reverse Proxy | 站在后端服务器前面的“前台接待员”。外部请求统一找它，它再按规则转发给内部不同的后端服务。 | `frontend` 容器里的 Nginx |
| **动静分离** | Static/Dynamic Separation | 静态文件（HTML/JS/图片）直接由 Nginx 返回，动态业务逻辑（`/api/*`）转发给后端服务处理。 | [nginx.conf](../frontend/nginx.conf) 中的 `/` 与 `/api/` |
| **跨域** | CORS | 浏览器的安全机制：如果网页地址和接口地址的协议、域名、端口有任何一个不同，浏览器默认拦截请求。 | 通过 Nginx 统一 8080 端口，彻底规避跨域 |
| **服务发现** | Service Discovery | 不用写死 IP 地址（容器重启 IP 会变），而是通过名字或标签动态找到目标服务在哪里。 | Docker 内网 DNS（`order-service:8081`）与 Promtail 的 `docker_sd` |

---

## 二、Go 后端与日志基础

| 名词 | 英文 | 通俗解释 | 在本项目中的体现 |
| :--- | :--- | :--- | :--- |
| **结构化日志** | Structured Logging | 把日志写成固定 `key-value` 结构（通常是 JSON），而不是随意的纯文本句子，方便机器直接解析和筛选。 | Go 标准库 `log/slog` 的 `NewJSONHandler` |
| **标准输出** | `stdout` | 程序默认把文字打印到终端屏幕的那个输出通道。云原生规范要求容器日志直接打到 `stdout`，不要写本地文件。 | `slog.NewJSONHandler(os.Stdout, ...)` |
| **HTTP 中间件** | HTTP Middleware | 包裹在真实业务函数外层的一层“拦截器”，用来统一处理日志、耗时、鉴权等公共逻辑，避免重复写代码。 | `order-service` 中的 `requestLogMiddleware` |
| **请求追踪 ID** | `X-Request-ID` | 给每一次用户请求发一个全局唯一的“快递单号”，跨服务调用时通过 HTTP Header 传下去，用来串联多服务的日志。 | `req-xxxxxxxxxxxx` |
| **级联雪崩** | Cascading Failure | 下游一个服务卡死，导致上游所有等待它的请求越积越多、连接耗尽跟着崩溃，像多米诺骨牌一样全线瘫痪。 | `order-service` 设置 `2.5s` Timeout 防止被下游拖死 |

---

## 三、日志采集（Docker & Promtail）

| 名词 | 英文 | 通俗解释 | 在本项目中的体现 |
| :--- | :--- | :--- | :--- |
| **日志驱动** | Logging Driver | Docker 用来接管容器 `stdout` 输出的插件。默认的 `json-file` 驱动会把容器输出按行存成宿主机上的 JSON 文件。 | Docker Engine 默认行为 |
| **Docker Socket** | `/var/run/docker.sock` | 宿主机上和 Docker 引擎对话的“本地通信管道”。挂载它之后，Promtail 就能查询当前有哪些容器在运行并读取其日志。 | [docker-compose.yaml](../docker-compose.yaml) 中只读挂载 `:ro` |
| **Push / Pull 模式** | Push vs Pull | **Push（推）**：采集端主动把数据发给服务端（如 Promtail 推给 Loki）；**Pull（拉）**：服务端定时主动去抓（如 Prometheus）。 | Promtail 通过 HTTP POST 推送到 Loki |
| **断点续传文件** | Positions File | 采集器用来记“书签”的文件，记录每个容器的日志已经读到第几字节，重启后接着读，防止漏采或重采。 | `positions.yaml` |
| **标签重写** | Relabeling | 在日志发送前，把冗长的原始元数据（如容器标签）改名、裁剪或过滤成干净的标签。 | `relabel_configs` 提取 `service` 和 `container` |
| **处理流水线** | Pipeline Stages | 采集器对每一行日志做的“流水线加工”（解析 JSON、提取字段、转换时间戳等）。 | `pipeline_stages` 解析出 `level` |

---

## 四、日志存储与查询（Loki & Grafana）

| 名词 | 英文 | 通俗解释 | 在本项目中的体现 |
| :--- | :--- | :--- | :--- |
| **标签** | Label | 贴在日志流上的“分类索引卡片”（如 `service="order-service"`、`level="ERROR"`），Loki 只对标签建索引。 | `service`、`container`、`level` |
| **数据流** | Stream | 拥有**完全相同标签组合**的一组日志。按时间先后排成一条流水线。 | 例如 `{service="order-service", level="ERROR"}` 是一条 Stream |
| **基数 / 高基数** | Cardinality / High Cardinality | 某个字段可能取值的**不重复个数**。比如性别基数是 2（低基数），订单号基数是几百万（高基数）。**高基数字段绝不能做 Loki Label**。 | `request_id`、`order_id` 保留在 JSON 正文，不设为 Label |
| **数据块** | Chunk | Loki 把同一条 Stream 的多行日志打包并高度压缩后形成的不可变文件块，存放在磁盘或对象存储里。 | `/loki/chunks` 目录 |
| **倒排索引** | Inverted Index | 像书本末尾的关键词索引表：给你一个标签（如 `level="ERROR"`），立刻查出它出现在哪些 Chunk 文件里。 | `boltdb-shipper` 管理的 `index_*` 文件 |
| **LogQL** | Log Query Language | Loki 专用的日志查询语言，前半段按标签选流，后半段用管道 `\|` 解析 JSON、过滤关键词或做统计聚合。 | `{service="order-service"} \| json \| duration_ms > 1000` |
| **声明式配置** | Provisioning | 用 YAML/JSON 配置文件自动完成数据源注册和看板导入，无需人工在网页里点鼠标配置。 | `observability/grafana/provisioning/` |

---

↩️ **返回目录**：[课程导学与目录](./README.md)
