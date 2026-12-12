# 第 3 课：告别 `fmt.Println`——结构化日志与 `log/slog`

> **本节目标**：理解为什么要放弃纯文本打印改用 JSON 结构化日志，掌握日志级别的正确划分，以及为什么云原生应用要把日志写到标准输出（`stdout`）而不是本地文件。

---

## 1. 为什么不要用 `fmt.Println` 打日志？

对比下面两种日志输出，假设你想在 100 万条日志中**“找出耗时大于 1000ms 的订单请求”**：

**❌ 方式一：非结构化纯文本（`fmt.Printf`）**
```text
2026/12/12 10:00:01 order-service 下单成功 sku=SKU-COURSE-001 耗时 1520 毫秒
2026/12/12 10:00:02 [order] create order ok, cost: 1.52s, item: SKU-COURSE-001
```
痛点：
- 每个开发者写的格式都不一样（有人写“耗时”，有人写 `cost:`，有人用毫秒，有人用秒）。
- 机器无法直接理解哪个数字是耗时，检索时只能写极其脆弱的正则表达式。
- 没有标准化的日志级别（`INFO` / `WARN` / `ERROR`），告警系统无法自动区分严重程度。

**✅ 方式二：JSON 结构化日志（`log/slog`）**
```json
{"time":"2026-12-12T10:00:01.123Z","level":"WARN","msg":"http request completed","service":"order-service","request_id":"req-9a2f1c","sku":"SKU-COURSE-001","duration_ms":1520}
```
优势：
- **对机器极其友好**：每一行都是合法的 JSON，下游采集器和查询引擎（如 Loki 的 `| json`）无需正则就能直接把 `duration_ms` 当成数值做 `duration_ms > 1000` 过滤。
- **字段名统一**：时间永远是 `time`，级别永远是 `level`，消息永远是 `msg`，业务上下文以严格的 `key-value` 形式附着。

---

## 2. 为什么日志要打到 `stdout`，而不是写进本地 `.log` 文件？

很多同学写过把日志写入 `/var/log/app.log` 的代码，但在 Docker 和 Kubernetes（云原生）时代，**最佳实践是直接输出到标准输出 `os.Stdout`**。这源自著名的 **Twelve-Factor App（十二要素应用）** 原则：

1. **业务代码与运维解耦**：应用不应该关心日志文件存在哪个目录、多大需要切割（Logrotate）、磁盘满不满、旧日志几天删除。业务只管往 `stdout` 写，剩下的交给容器运行时（Docker）和日志采集器（Promtail）。
2. **杜绝容器磁盘被打爆**：如果在容器内部写文件却忘了做切割，几天后容器磁盘写满会导致整个节点宕机；交给 Docker 托管后，运维可以在宿主机统一配置日志滚动大小。
3. **排障统一**：无论服务是 Go、Java 还是 Python，在任何机器上只要执行 `docker logs <容器名>` 就能立刻看到日志。

---

## 3. Go 标准库 `log/slog` 的用法

Go 1.21+ 在标准库中引入了 `log/slog`（Structured Logging），零第三方依赖且性能优异。在 [order-service/main.go](../backend/order-service/main.go) 中，初始化只需要 3 行代码：

```go
logger = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
    Level: slog.LevelInfo, // 低于 INFO 的 DEBUG 日志在生产环境默认不输出
})).With("service", "order-service")
```

### 非常实用的技巧：子 Logger 上下文绑定（`.With(...)`）
在一个请求的处理函数里，通常要打 3~5 条日志。如果每条都手写 `"request_id", reqID, "order_id", orderID`，既啰嗦又容易漏。

通过 `.With(...)` 可以派生出一个**自带上下文的子 Logger**：
```go
// 一次性绑定本次请求的所有公共字段
reqLogger := logger.With(
    "request_id", reqID,
    "order_id", orderID,
    "sku", req.SKU,
    "mode", req.Mode,
)

// 后续打印时，所有公共字段会自动附带！
reqLogger.Info("received create order request")
reqLogger.Info("order created successfully", "remaining_stock", invResp.Remaining)
```

---

## 4. 日志级别（Log Level）怎么划分才专业？

乱打日志级别（例如把用户输错密码打成 `ERROR`）会导致半夜告警群“狼来了”。本项目的分级标准也是业界的通用规范：

| 级别 | 含义 | 本项目中的典型场景 | 是否需要触发告警？ |
| :--- | :--- | :--- | :--- |
| **`DEBUG`** | 细粒度调试信息 | 变量中间值、完整 SQL 参数（生产默认关闭） | 否 |
| **`INFO`** | 正常的业务里程碑 | 服务启动、收到下单请求、扣减库存成功 | 否 |
| **`WARN`** | **可预期的异常或性能退化**（系统没挂，但值得关注） | 参数校验失败（400）、库存不足（409）、慢查询（>1000ms） | 仅在突增时关注 |
| **`ERROR`** | **非预期的系统级故障**（需要工程师介入） | 下游数据库连接池耗尽（500）、调用下游超时（504） | **是** |

---

## 5. 本节小结与思考

- **核心收获**：用 JSON 结构化日志替代纯文本，用 `.With()` 绑定公共上下文，遵循 12-Factor 原则输出到 `stdout`，严格区分 `WARN`（业务异常/慢请求）与 `ERROR`（系统故障）。
- **思考题**：为什么在 `order-service` 中，“库存不足（409）”被打成了 `WARN`，而“数据库连接池耗尽（500）”被打成了 `ERROR`？如果把库存不足也打成 `ERROR`，双十一大促商品卖光时会发生什么？

---

👉 **下一课**：[第 4 课：跨服务串联——Go HTTP 中间件与 `X-Request-ID`](./04-http-middleware-and-request-id.md)
