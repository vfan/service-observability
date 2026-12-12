# 第 5 课：日志采集——Docker 日志与 Promtail 原理

> **本节目标**：搞清楚容器输出到 `stdout` 的日志去了哪里，理解为什么要用独立的日志采集器（Promtail）而不是让业务代码直连 Loki，并读懂 Promtail 的服务发现与流水线配置。

---

## 1. 为什么不让 Go 代码直接把日志发给 Loki？

这是初学者最容易问的一个架构问题：“既然 Loki 提供了 HTTP 写入接口 `/loki/api/v1/push`，为什么不直接在 Go 里写个函数，每打一条日志就 `http.Post` 发给 Loki，还要多部署一个 Promtail 呢？”

答案是**“解耦”与“高可用”**——如果业务代码直连日志库，会有 4 个致命隐患：
1. **日志系统故障会拖垮业务**：一旦 Loki 抖动或网络延迟，同步发日志会卡死业务接口；哪怕做成异步队列，积压也会吃光业务进程的内存。
2. **多语言重复造轮子**：公司里往往同时有 Go、Java、Python、Nginx，如果每个服务都自己集成推送 SDK，维护成本极高。
3. **丢失断点续传能力**：业务进程崩了，内存里没来得及发出去的最后几条致命错误日志（最关键的现场！）就丢了。而独立采集器会把日志先落盘再异步读取，支持**断点续传（Positions 文件）**。
4. **违背单一职责**：业务代码只管把 JSON 吐给 `stdout`，采集、重试、批量压缩打包、打标签全部交给专业的采集 Agent（如 Promtail / Fluent Bit / Vector）。

---

## 2. 日志到底是怎么被收集的？（底层机制揭秘）

很多同学对“日志怎么从 Go 程序跑到 Loki 里”感觉很抽象，其实整个过程就像一条**快递揽收流水线**，分 4 步完成：

```mermaid
flowchart TB
    App["1. Go 服务打印 JSON 到 stdout"] --> Docker["2. Docker Engine 日志驱动 (json-file)<br/>接管输出流并落盘，同时通过 docker.sock 暴露日志流"]
    Docker -->|"每 5s 发现新容器<br/>建立实时 tail 日志流"| Tail["3. Promtail 实时读取 + 记书签<br/>(positions.yaml 记录读取偏移量)"]
    Tail -->|"relabel + json 提取 level<br/>攒批压缩 (Batch + Snappy)"| Push["4. HTTP POST Push<br/>http://loki:3100/loki/api/v1/push"]
```

1. **Docker 接管标准输出**：当 Go 服务执行 `os.Stdout.Write(...)` 时，Docker Engine 默认的 `json-file` 日志驱动会自动拦截这些输出，按行附加上时间戳和流类型（`stdout`/`stderr`）写入宿主机磁盘，并可通过 Docker Daemon API（`/var/run/docker.sock`）实时读取。
2. **Promtail 通过 `docker.sock` 动态盯梢**：在 [docker-compose.yaml](../docker-compose.yaml) 中，我们把宿主机的 `/var/run/docker.sock` 以**只读（`:ro`）**方式挂载给 Promtail：
   ```yaml
   promtail:
     volumes:
       - ./observability/promtail/promtail-config.yaml:/etc/promtail/config.yml:ro
       - /var/run/docker.sock:/var/run/docker.sock:ro
   ```
   Promtail 每隔 `5s` 询问一次 Docker：“当前有哪些带 `logging=promtail` 标签的容器在运行？”一旦发现新容器启动，就立刻对它发起类似 `docker logs -f`（实时追踪）的日志流订阅。
3. **记书签防丢防重（Positions）**：每读完一批日志，Promtail 就会把“读到了哪个时间点/字节位置”记在 `/tmp/positions.yaml` 里。就算 Promtail 意外重启，也能从书签处接着读。
4. **攒批压缩，主动推送（Push 模式）**：Promtail **不会**每读到 1 行日志就发 1 次 HTTP 请求（那样网络开销太大），而是在内存里攒够一批（例如达到一定体积或等待 1 秒），打包压缩后通过一次 `POST /loki/api/v1/push` 批量推送给 Loki；如果 Loki 暂时连不上，Promtail 还会自动重试。

> **概念辨析：为什么 Loki/Promtail 是 Push（推），而 Prometheus 是 Pull（拉）？**
> - **Prometheus（指标）**：监控指标是“当前瞬时快照”（比如当前 CPU 45%），Prometheus 每 15 秒主动去拉（Pull）一次就够了。
> - **Loki（日志）**：日志是高频、连续产生的**事件流**，每一条都不能漏，而且容器随时可能销毁，所以必须由紧贴容器的采集器（Promtail）实时监听并主动推（Push）给 Loki。

---

## 3. Promtail 采集流水线全解析

Promtail 的工作可以概括为 **4 个阶段**：**发现目标 → 提取元数据标签 → 解析日志内容 → 批量推送给 Loki**。

```mermaid
flowchart LR
    SD["1. 服务发现<br/>docker_sd_configs<br/>只盯 logging=promtail"] --> RL["2. 元数据重写<br/>relabel_configs<br/>提取 service / container"]
    RL --> PS["3. 流水线解析<br/>pipeline_stages<br/>从 JSON 提取 level 标签"]
    PS --> PUSH["4. 批量推送<br/>POST /loki/api/v1/push"]
```

对照项目里的 [promtail-config.yaml](../observability/promtail/promtail-config.yaml)，逐段看懂它们的作用：

### 阶段一：记录读取位置（`positions`）
```yaml
positions:
  filename: /tmp/positions.yaml
```
Promtail 会把每个容器读到了哪一行（文件偏移量）记录在 `positions.yaml` 里。就算 Promtail 重启，也能从上次的位置接着读，不会漏采也不会大面积重复采集。

### 阶段二：自动服务发现与白名单过滤（`docker_sd_configs`）
```yaml
docker_sd_configs:
  - host: unix:///var/run/docker.sock
    refresh_interval: 5s
    filters:
      - name: label
        values: ["logging=promtail"]
```
- **为什么要加 `filters`？** 宿主机上可能跑着 Grafana、Loki、数据库等各种容器。通过 Docker Label 白名单（只有 `order-service` 和 `inventory-service` 在 `docker-compose.yaml` 里声明了 `logging=promtail`），我们可以精准控制只采集业务服务日志，避免“Promtail 采集自己的日志造成死循环”。

### 阶段三：把 Docker 元数据变成 Loki 标签（`relabel_configs`）
```yaml
relabel_configs:
  - source_labels: ["__meta_docker_container_label_com_docker_compose_service"]
    target_label: "service"
  - source_labels: ["__meta_docker_container_name"]
    regex: "/(.*)"
    target_label: "container"
```
Promtail 从 Docker 拿到的原始元数据名字很长（如 `__meta_docker_container_label_com_docker_compose_service`），且以 `__` 开头的内部标签最终会被丢弃。通过 `relabel_configs`，我们把它重命名为简洁的 `service`（值为 `order-service` / `inventory-service`）和去掉前导斜杠 `/` 的 `container`。

### 阶段四：从 JSON 日志体提取低基数标签（`pipeline_stages`）
```yaml
pipeline_stages:
  - json:
      expressions:
        level: level
  - labels:
      level:
```
这里只解析并提取了 `level`（`INFO` / `WARN` / `ERROR`）作为 Loki 的索引标签。**为什么不把 `request_id`、`order_id`、`sku` 也提取成 Label？** 这正是下一课（第 6 课）要重点讲解的 Loki 核心避坑点！

---

## 4. 本节小结与思考

- **核心收获**：日志采集必须与业务进程解耦；Promtail 通过 `docker.sock` 自动发现带白名单标签的容器，经由 `relabel` 和 `pipeline_stages` 加工后批量推送到 Loki。
- **思考题**：如果未来我们新增了一个第三个微服务 `payment-service`，要让它的日志自动出现在 Grafana 里，需要修改 `promtail-config.yaml` 吗？只需要在 `docker-compose.yaml` 里给它加上哪一行配置？

---

👉 **下一课**：[第 6 课：日志存储——Loki 架构与标签设计最佳实践](./06-loki-storage-and-labels.md)
