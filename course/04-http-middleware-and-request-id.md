# 第 4 课：跨服务串联——Go HTTP 中间件与 `X-Request-ID`

> **本节目标**：理解什么是 HTTP 中间件以及为什么要抽离公共逻辑，掌握 `X-Request-ID` 跨服务透传的实现方式，并理解为什么跨服务调用必须设置超时时间（Timeout）。

---

## 1. 什么是 HTTP 中间件（Middleware）？

假设你的服务有 50 个接口（下单、取消、查询、退款……），每个接口都需要做这几件事：
1. 生成/提取 `X-Request-ID`；
2. 记录请求开始时间，算出总耗时；
3. 记录响应状态码并打印一条访问日志。

如果把这段代码复制粘贴到 50 个业务函数里，代码会瞬间变成灾难。**中间件（Middleware）**就是用来解决这个问题的——它本质上是**装饰器模式**，像洋葱一样包裹在真实业务处理函数的外层：

```mermaid
flowchart LR
    Req["HTTP 请求"] --> M1["中间件（前置）<br/>记录 start 时间<br/>生成 X-Request-ID"]
    M1 --> Biz["业务 Handler<br/>handleCreateOrder"]
    Biz --> M2["中间件（后置）<br/>计算 duration_ms<br/>根据状态码分级打日志"]
    M2 --> Resp["HTTP 响应"]
```

**为什么要这样做？**
- **关注点分离**：业务代码只管订单逻辑，通用横切逻辑（日志、鉴权、限流、Panic 恢复）统一收口在中间件。
- **不会遗漏**：只要新加的路由挂在中间件下，就自动拥有完整的请求日志与耗时监控。

---

## 2. 拆解项目中的 `requestLogMiddleware`

打开 [backend/order-service/main.go](../backend/order-service/main.go)，看看中间件里的 **3 个精妙细节**：

### 细节一：为什么要写一个 `statusRecorder`？
Go 标准库的 `http.ResponseWriter` 接口只提供了写入响应的能力，**并没有提供获取“已经写入了什么状态码”的方法**。
所以我们需要用结构体嵌套（组合）包一层，拦截 `WriteHeader(code int)` 把状态码偷偷记下来：

```go
type statusRecorder struct {
    http.ResponseWriter
    status int
}

func (r *statusRecorder) WriteHeader(code int) {
    r.status = code
    r.ResponseWriter.WriteHeader(code)
}
```

### 细节二：为什么跳过 `/health`？
```go
if r.URL.Path == "/health" {
    next.ServeHTTP(w, r)
    return
}
```
在 Kubernetes 或负载均衡器下，探针每几秒就会请求一次 `/health`。如果不跳过，日志系统里 90% 都会是毫无价值的健康检查日志，既浪费存储又干扰视线。

### 细节三：按状态码与耗时自动分级
```go
switch {
case rec.status >= 500:
    logger.Error("http request completed", attrs...)
case rec.status >= 400 || durationMs > 1000:
    logger.Warn("http request completed", attrs...)
default:
    logger.Info("http request completed", attrs...)
}
```
哪怕业务代码里没报错，只要某个接口响应慢于 `1000ms`，中间件就会自动把它升级为 `WARN`，方便我们在 Grafana 里一眼抓出慢接口。

---

## 3. 跨服务追踪的核心：`X-Request-ID` 透传

当用户请求到达 `order-service`，再由 `order-service` 调用 `inventory-service` 时，两个服务运行在**不同的容器进程**里，内存完全隔离。怎么把它们的日志串成一条线？

答案是：**借助 HTTP Header 传递一个全局唯一的凭证——`X-Request-ID`**。

1. **入口生成（`order-service` 中间件）**：
   - 先看上游（如网关或前端）有没有传 `X-Request-ID`，如果有就沿用；没有就生成一个新的 `req-<随机12位hex>`。
   - 同时把它写回 HTTP 响应头（`w.Header().Set("X-Request-ID", reqID)`），这样前端页面也能拿到这个 ID（比如弹窗报错时展示“请求单号：req-xxx”，方便客服/开发排查）。
2. **调用下游时透传（`callInventoryService`）**：
   ```go
   httpReq.Header.Set("X-Request-ID", reqID)
   ```
3. **下游接收并绑定（`inventory-service`）**：
   ```go
   reqID := r.Header.Get("X-Request-ID")
   reqLogger := logger.With("request_id", reqID)
   ```

> **工程演进提示**：`X-Request-ID` 是最轻量、零依赖的链路串联方式。在更大型的微服务系统中，通常会进一步采用 **OpenTelemetry + W3C `traceparent`** 标准，除了串起日志，还能自动生成每一跳的耗时瀑布图（Traces）。

---

## 4. 关键防御性编程：为什么下游调用必须设置 `Timeout`？

注意看 [order-service/main.go](../backend/order-service/main.go) 第 47 行：
```go
httpClient = &http.Client{Timeout: 2500 * time.Millisecond}
```
**这是一个极其常见的线上事故坑！**
Go 标准库默认的 `http.DefaultClient` **没有超时时间（Timeout = 0，即永不超时）**。

如果不设超时会发生什么？
1. 假设 `inventory-service` 发生数据库行锁卡死（就像我们项目里的 `timeout` 故障模式）。
2. 所有发往 `order-service` 的请求都会卡在等待下游响应，Goroutine 和 TCP 连接越积越多。
3. 几分钟内，`order-service` 内存/连接数耗尽崩溃，进而拖垮整个系统——这就是分布式系统著名的**级联雪崩（Cascading Failure）**。

**最佳实践**：
- 永远不要在生产代码里直接用 `http.Get()` 或 `http.DefaultClient`。
- 必须显式配置带 `Timeout` 的 `http.Client`（或使用 `context.WithTimeout`），并在超时发生时（`errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err)`）打印清晰的 `ERROR` 日志，返回 `504 Gateway Timeout`。

---

## 5. 本节小结与思考

- **核心收获**：中间件负责抽离通用横切逻辑；`X-Request-ID` 是跨服务日志串联的“纽带”；显式设置 HTTP `Timeout` 是防止微服务雪崩的生命线。
- **思考题**：当 `order-service` 因为 `2.5s` 超时主动断开了对 `inventory-service` 的调用，此时 `inventory-service` 内部（休眠 `3.2s`）真的立刻停止执行了吗？你可以在 Grafana 里用“模拟下游超时”触发一次请求，观察两条服务日志的时间戳来验证你的猜想！

---

👉 **下一课**：[第 5 课：日志采集——Docker 日志与 Promtail 原理](./05-promtail-log-collection.md)
