# 第 6 课：日志存储——Loki 架构与标签设计最佳实践

> **本节目标**：理解 Loki 与 Elasticsearch 的核心区别，搞清楚日志在 Loki 里是如何通过“索引 + 压缩块（Chunks）”存储的，并掌握生产环境最重要的一条铁律——**避免高基数标签爆炸**。

---

## 1. 为什么选 Loki 而不是 Elasticsearch（ELK）？

在日志领域，最著名的两套方案是 **ELK（Elasticsearch）** 和 **PLG（Promtail + Loki + Grafana）**。

- **Elasticsearch 的做法（全文倒排索引）**：
  - 就像给一本 1000 页的书的**每一个单词**都做了目录索引。
  - 优点：全文模糊搜索极快。
  - 缺点：**索引体积巨大、极其吃内存和磁盘**，小团队或中小规模项目运维成本很高。

- **Loki 的做法（“Like Prometheus, but for logs”）**：
  - **只对少量的标签（Labels）建索引**（比如 `service="order-service", level="ERROR"`），就像只给书的**章节标题**做目录。
  - **日志正文不做索引**，直接按时间顺序拼在一起，经过高比例压缩（Snappy/Gzip）打包成一个个 **Chunk（数据块）** 存起来。
  - 优点：**架构极轻、内存占用极低、存储成本通常只有 ES 的 1/5 ~ 1/10**，非常适合云原生与中小团队落地。

---

## 2. Loki 内部核心原理：日志是怎么写进去、又怎么查出来的？

Loki 内部由 **4 个核心逻辑组件**分工协作（在我们本项目的单机演示模式下，这 4 个组件运行在同一个 `loki` 容器进程中，称为 **Monolithic 单机全合一模式**；生产环境高并发时可以把它们拆成独立服务各自扩容）：

```mermaid
flowchart TB
    Push["Promtail 推送<br/>POST /loki/api/v1/push"] --> Dist["1. Distributor（分发器 / 门卫）<br/>校验格式、时间戳与限流"]
    Dist -->|"按 Labels 组合归类"| Ing["2. Ingester（摄入器 / 打包员）<br/>在内存中按 Stream 排序、缓冲与压缩"]

    Ing -->|"攒满 / 超时刷盘 (Flush)"| Chunks["3a. Chunk 存储（日志正文）<br/>/loki/chunks (Snappy/Gzip 压缩块)"]
    Ing -->|"写入 标签→Chunk 映射"| Index["3b. Index 倒排索引（标签目录）<br/>boltdb-shipper (prefix: index_, 24h 切片)"]

    Q["Grafana 发起 LogQL 查询"] --> Querier["4. Querier（查询器 / 图书管理员）"]
    Querier -->|"① 查未刷盘的最新实时日志"| Ing
    Querier -->|"② 查 Index 定位历史 Chunk ID"| Index
    Querier -->|"③ 并发读取并解压 Chunk，执行 | json 过滤"| Chunks
```

### 写入路径（Write Path）发生了什么？
1. **Distributor（门卫）接单**：收到 Promtail 的 HTTP Push 后，先做合法性校验（例如检查 `limits_config`：如果日志时间戳早于 7 天前，直接拒绝写入，防止旧数据打乱索引）。
2. **Ingester（打包员）分流建 Stream**：
   - 把**标签完全相同**的日志归入同一条 **Stream（数据流）**。例如 `{service="order-service", level="ERROR"}` 是一条 Stream，`{service="order-service", level="INFO"}` 是另一条。
   - 在内存中把同一条 Stream 的日志按时间戳排好序，不断压缩拼接。
3. **刷盘（Flush）落盘**：当内存里的某条 Stream 攒够了大小（或超过规定时间），Ingester 会把它封口打包成一个**不可变的压缩文件块（Chunk）**写进 `/loki/chunks`，同时在 **BoltDB 倒排索引**里记一笔：“某时间段内，`service=order-service` 且 `level=ERROR` 的日志存放在 `Chunk_ABC` 里”。

### 查询路径（Read Path）发生了什么？
当你在 Grafana 执行 `{service="order-service", level="ERROR"} | json | request_id="req-123"` 时，**Querier（图书管理员）**会分两步干活：
1. **查目录（极快）**：先查 BoltDB 倒排索引，毫秒级找出“最近 15 分钟内，满足 `service=order-service` 且 `level=ERROR` 的所有 Chunk 文件清单”（同时顺手向 Ingester 拿一份还没来得及刷盘的“热日志”，保证你刚点完按钮就能查到）。
2. **翻正文（并行扫描）**：并行读取这几个 Chunk 文件并解压，在内存中逐行解析 JSON，把 `request_id == "req-123"` 的行挑出来返回给 Grafana。

> **为什么这样设计又省钱又快？**
> 因为第一步用倒排索引把搜索范围从“全量日志”瞬间缩小到了“特定服务 + 特定级别 + 特定时间段”的极少数 Chunk，第二步再并发解压扫描这几个小文件，完全不需要像 ES 那样为全文每个单词维护庞大的内存索引。

### 逐项看懂 `loki-config.yaml` 中的关键配置：
```yaml
common:
  path_prefix: /loki
  storage:
    filesystem:
      chunks_directory: /loki/chunks   # 存放压缩后的日志正文块
      rules_directory: /loki/rules     # 存放告警规则

schema_config:
  configs:
    - from: 2024-01-01
      store: boltdb-shipper            # 嵌入式 BoltDB 键值库存储标签索引
      object_store: filesystem         # 单机用本地磁盘；生产环境可无缝换为 S3 / 阿里云 OSS
      schema: v11
      index:
        prefix: index_
        period: 24h                    # 每 24 小时切分一个索引文件，方便按天过期清理

limits_config:
  reject_old_samples: true
  reject_old_samples_max_age: 168h     # 拒绝写入超过 7 天前的历史旧日志，保护内存
```

> **关于生产持久化**：为了保持实验环境干净，当前 `docker-compose.yaml` 没有将 `/loki` 挂载到宿主机目录，执行 `docker compose down` 后数据会清空。在生产部署时，只需挂载宿主机卷（如 `./data/loki:/loki`）或将 `object_store` 配置为对象存储（S3/OSS）即可实现持久化与存算分离。

---

## 3. 最重要的最佳实践：警惕“高基数标签爆炸”！

如果整套课程只能记住一条 Loki 铁律，那就是：**绝对不要把高基数字段设为 Label！**

### 什么是基数（Cardinality）？
**基数 = 某个字段可能出现的不重复值的数量。**
- **低基数字段（适合做 Label）**：
  - `service`：只有 `order-service`、`inventory-service`（2 个值）
  - `level`：只有 `INFO`、`WARN`、`ERROR`（3 个值）
  - 组合总数 = `2 × 3 = 6` 条数据流（Stream），索引轻如鸿毛！
- **高基数字段（绝对禁止做 Label）**：
  - `request_id`、`order_id`、`user_id`、`client_ip`：每天可能产生**几百万个**不重复的值！

### 如果把 `request_id` 设为 Label 会发生什么？
Loki 会为每一组唯一的 Label 组合在内存中创建一个独立的 **Stream（数据流）** 和 Chunk 缓冲区。
如果你把 `request_id` 设为 Label：
1. 100 万次请求 = 100 万个 Stream，每个 Stream 里只有 2~3 行日志。
2. 索引体积暴涨成千上万倍，**Loki 内存瞬间 OOM 崩溃**。
3. 压缩率彻底失效（只有几行字的 Chunk 根本压不动），产生海量小文件拖垮磁盘 IO。

### 正确做法（本项目演示的黄金法则）：
- **Label 层**（Promtail 配置）：只放 `service`、`container`、`level` 等低基数字段，用来**粗筛**。
- **日志体层**（JSON 正文）：把 `request_id`、`order_id`、`sku`、`duration_ms` 留在 JSON 日志正文里。查询时先用 Label 锁定时间范围和服务，再用 LogQL 的 `| json | request_id="..."` 在解压后的 Chunk 里高速过滤（Loki 支持并行扫描 Chunk，实测非常快）。

---

## 4. 本节小结与思考

- **核心收获**：Loki 通过“只索引标签 + 压缩存储正文块（Index + Chunks）”实现极致低成本；设计标签时必须严控基数，**低基数进 Label，高基数留正文**。
- **思考题**：假设公司有 5 个环境（dev/staging/prod）、20 个微服务、3 个日志级别，如果把 `env`、`service`、`level` 三个字段都设为 Label，最多会产生多少个 Stream？这个量级对 Loki 来说健康吗？（提示：`5 × 20 × 3 = 300`，非常健康！）

---

👉 **下一课**：[第 7 课：排障闭环——Grafana 自动化配置与 LogQL 实战](./07-grafana-and-logql.md)
