# 第 7 课：排障闭环——Grafana 自动化配置与 LogQL 实战

> **本节目标**：理解 Grafana Provisioning（声明式配置）的工程价值，掌握常用 LogQL 查询语法，并通过一套标准化的排障流程（SOP）完成一次真实的故障定位演练。

---

## 1. 为什么启动 Grafana 后，数据源和大盘就自动配好了？

在传统做法中，部署好 Grafana 后需要登录后台、手动点击“Add data source”、填入 Loki 地址、再一个个拖出图表保存。如果换台机器部署，或者容器不小心删了，一切都要重新点一遍。

本项目采用了云原生推崇的 **Grafana Provisioning（基础设施即代码 / 声明式配置）**，把数据源和看板全部写成配置文件放进 Git 仓库，容器一启动自动加载：

1. **自动注册 Loki 数据源**（[observability/grafana/provisioning/datasources/loki.yaml](../observability/grafana/provisioning/datasources/loki.yaml)）：
   ```yaml
   apiVersion: 1
   datasources:
     - name: Loki
       type: loki
       uid: loki
       access: proxy
       url: http://loki:3100
       isDefault: true
   ```
2. **自动挂载预设大盘**（[observability/grafana/provisioning/dashboards/dashboards.yaml](../observability/grafana/provisioning/dashboards/dashboards.yaml)）：
   指向 `/var/lib/grafana/dashboards` 目录，并将 `go-logs-dashboard.json` 设为默认首页（`GF_DASHBOARDS_DEFAULT_HOME_DASHBOARD_PATH`）。

**为什么要这样做？**
- **可复现、可版本控制**：大盘改动和代码一样走 Git Commit 与 Code Review。
- **开箱即用**：团队新成员拉下代码执行一条 `docker compose up`，10 秒内就能拥有一模一样的观测环境。

---

## 2. LogQL 核心语法 5 分钟上手

**LogQL** 是 Loki 的查询语言，语法设计深受 Prometheus（PromQL）启发。一个典型的 LogQL 由三部分拼接而成：

```text
{标签选择器}  |  管道解析与过滤  |  （可选）聚合计算
```

### ① 标签选择器（必须先写，走索引，速度最快）
```logql
# 精确匹配：只看 order-service 的 ERROR 日志
{service="order-service", level="ERROR"}

# 正则匹配：同时看订单服务和库存服务的日志
{service=~"order-service|inventory-service"}
```

### ② 日志管道（对解压后的正文做结构化解析与过滤）
```logql
# 1. 解析 JSON 字段，筛选耗时超过 1000ms 的慢请求
{service="order-service"} | json | duration_ms > 1000

# 2. 按指定 request_id 跨所有服务追踪完整调用链路
{service=~".+"} | json | request_id="req-替换成真实ID"

# 3. 简单的关键词包含过滤（|=）与排除过滤（!=）
{service="inventory-service"} |= "database" != "health"
```
> **性能优化小技巧**：能先用 `{service="...", level="..."}` 缩小范围的，一定要放在最前面；文本行过滤（`|= "req-xxx"`）放在 `| json` 之前执行速度更快，因为可以先丢弃不包含目标字符串的行，减少 JSON 解析开销。

### ③ 日志转指标（Metric Queries）
你甚至可以直接从日志里算出类似 Prometheus 的监控曲线（这也是大盘顶部柱状图的底层原理）：
```logql
# 统计最近 5 分钟，每个服务各自产生了多少条 ERROR 日志
sum by (service) (count_over_time({level="ERROR"}[5m]))
```

---

## 3. 生产排障标准 SOP（动手闭环演练）

现在，请打开演练台（http://localhost:8080 ）和 Grafana（http://localhost:3000 ），按真实线上值班（On-Call）的节奏走一遍排障流程：

```mermaid
flowchart LR
    S1["1. 发现异常<br/>大盘红色 ERROR 尖峰"] --> S2["2. 锁定样本<br/>筛选 level='ERROR'<br/>拿到一条 request_id"]
    S2 --> S3["3. 跨服务追踪<br/>按 request_id 查全部服务"]
    S3 --> S4["4. 定位根因<br/>比对上下游日志时间与报错"]
```

### 实战任务：排查一次“下单 500 / 504 故障”
1. **制造故障**：在前端控制台依次点击 **「模拟一波混合流量」**、**「模拟数据库 500」** 和 **「模拟下游超时」**。
2. **宏观发现**：切到 Grafana 首页大盘，观察顶部日志量柱状图是否出现明显的橙色（`WARN`）与红色（`ERROR`）尖峰。
3. **定位单条故障请求**：
   - 方法 A（快捷方式）：在前端控制台下方的「最近请求记录」中，点击任意一条失败记录右侧的 **「追踪日志 ↗」**，直接带着 `var-request_id` 跳转到 Grafana。
   - 方法 B（模拟真实线上排查）：打开 Grafana Explore（http://localhost:3000/explore ），先执行 `{service="order-service", level="ERROR"}` 找到报错日志，展开复制其中的 `request_id`，再执行：
     ```logql
     {service=~".+"} |= "你复制的request_id" | json
     ```
4. **还原真相**：
   - 如果是 **500 故障**：你会看到 `order-service` 报 `inventory-service returned internal error`，紧接着上一条 `inventory-service` 的日志明确指出了根因：`database connection pool exhausted (active_conns=100, max_conns=100)`。
   - 如果是 **504 超时故障**：你会看到 `inventory-service` 打出了 `waiting for row lock on inventory table (expected_wait_ms=3200)`，而 `order-service` 在第 `2500ms` 时果断触发了超时保护并报错。

---

## 4. 全系列课程总结

恭喜你完成了全部 7 节课程！回头看看一条请求与一条日志走过的完整旅程：

1. **Nginx** 守住统一入口，解决跨域、动静分离与外层超时兜底；
2. **Go `log/slog`** 输出标准 JSON 到 `stdout`，与运维存储彻底解耦；
3. **HTTP 中间件** 统一收口状态码、耗时分级与 `X-Request-ID` 透传，并用显式 `Timeout` 防止级联雪崩；
4. **Promtail** 通过 `docker.sock` 自动发现容器并批量异步采集，绝不阻塞业务；
5. **Loki** 用“低基数 Label 索引 + 高压缩 Chunk”以极低成本存下海量日志；
6. **Grafana + LogQL** 通过声明式大盘与管道查询，把散落各处的日志变成清晰高效的排障利器。

这套思维与架构不仅适用于 Go 和 Loki，同样适用于你在未来工作中接触的任何云原生后端系统（Java/Python/Node.js + OpenTelemetry + Prometheus + Grafana）。祝你在服务端工程之路上越走越稳！

---

➡️ **下一课**：[第 8 课：指标监控——Prometheus 原理与 PromQL 语法实战](./08-prometheus-and-promql.md)  
↩️ **返回目录**：[课程导学与目录](./README.md)
