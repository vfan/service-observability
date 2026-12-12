# 第 2 课：请求入口——Nginx 反向代理与动静分离

> **本节目标**：理解为什么在浏览器和 Go 后端之间要放一层 Nginx，掌握反向代理、动静分离、请求头透传与超时配置的基本概念。

---

## 1. 为什么浏览器不直接请求 `order-service:8081`？

刚接触前后端分离时，很多同学会问：“前端页面在 8080 端口，Go 后端在 8081 端口，前端代码里直接 `fetch("http://localhost:8081/api/orders")` 不就行了吗？为什么还要多一层 Nginx？”

在真实生产环境中，让浏览器直连后端微服务至少有 **4 个大问题**：
1. **跨域限制（CORS）**：浏览器出于安全策略，不同端口（8080 vs 8081）属于不同源，直连会触发复杂的跨域预检请求；通过 Nginx 统一暴露 8080 端口后，前端静态页面与 `/api/*` 接口同源，彻底消除跨域烦恼。
2. **暴露内部网络拓扑**：后端可能有订单、库存、支付十几个微服务，每个端口都暴露给公网既危险又难维护。在我们的 [docker-compose.yaml](../docker-compose.yaml) 中，`order-service` 和 `inventory-service` **根本没有把端口映射到宿主机**，外部只能通过 Nginx 这一扇大门进来。
3. **静动态资源混跑效率低**：Nginx 是用 C 语言写的高性能事件驱动服务器，托管 HTML/CSS/JS 等静态文件极其省内存、吞吐极高，不应浪费 Go 业务服务的资源去吐静态文件。
4. **缺少统一治理点**：HTTPS 证书卸载、限流、负载均衡、请求超时兜底，都适合放在统一网关层做。

---

## 2. 两个基础概念：反向代理与动静分离

### 什么是反向代理（Reverse Proxy）？
- **正向代理**（如科学上网代理）：站在**客户端**这边，替客户端去访问目标网站（服务器不知道真实客户端是谁）。
- **反向代理**（如 Nginx）：站在**服务端**这边，替后端服务器接收所有请求，再按规则转发给内部对应的服务（客户端不知道背后到底有几台后端机器、分别在什么端口）。

### 什么是动静分离？
把**静态资源**（`index.html`、图片、JS）和**动态接口**（`/api/*`）分开处理：静态请求由 Nginx 直接从磁盘返回，动态请求转发给后端 Go 服务计算。

```mermaid
flowchart LR
    Browser["浏览器<br/>localhost:8080"] --> Nginx["Nginx (:80)"]
    Nginx -->|"GET / (静态资源)"| Static["/usr/share/nginx/html<br/>直接返回 index.html"]
    Nginx -->|"POST /api/orders (动态接口)"| Go["order-service:8081<br/>Docker 内网直连"]
```

---

## 3. 逐行读懂项目中的 `nginx.conf`

打开 [frontend/nginx.conf](../frontend/nginx.conf)，核心配置只有不到 20 行，却包含了生产实践中最经典的几个指令：

```nginx
server {
    listen 80;
    server_name localhost;

    root /usr/share/nginx/html;
    index index.html;

    # 1. 静态资源：托管前端单页应用
    location / {
        try_files $uri $uri/ /index.html;
    }

    # 2. 动态接口：反向代理到 Go 订单服务
    location /api/ {
        proxy_pass http://order-service:8081/api/;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_read_timeout 10s;
    }
}
```

### 关键配置原理解析：
- **`try_files $uri $uri/ /index.html;`**：前端单页应用（SPA）的标配。如果请求的路径找不到对应的真实文件，就回退返回 `index.html`，把路由交给前端处理，避免刷新页面报 404。
- **`proxy_pass http://order-service:8081/api/;`**：
  - 注意这里的 `order-service` 不是 IP，而是 Docker Compose 内网自动提供的 **DNS 服务名**。容器重启 IP 会变，但服务名永远不变。
- **`X-Real-IP` 与 `X-Forwarded-For`**：
  - **为什么必须加？** 因为经过 Nginx 转发后，Go 服务端看到的 TCP 连接来源 IP（`r.RemoteAddr`）其实是 Nginx 容器的内网 IP，而不是真实用户的 IP。加上这两个请求头，才能把真实客户端 IP 传递下去，方便后续安全审计和日志分析。
- **`proxy_read_timeout 10s;`**：
  - 限制 Nginx 等待后端返回响应的最长时间。如果后端死锁卡死，Nginx 不会无限期挂起连接耗尽自身资源，而是超时后主动断开返回 `504 Gateway Timeout`。

---

## 4. 最佳实践总结

1. **最小暴露原则**：只对外暴露网关（Nginx）端口，内部微服务（如 `order-service`、`inventory-service`）仅在私有网络（`o11y-net`）内互通。
2. **永远透传真实客户端信息**：配置反向代理时务必设置 `Host`、`X-Real-IP` 和 `X-Forwarded-For`。
3. **超时时间层层递增（外层 > 内层）**：注意本项目中的超时梯度设计：
   - 内层：`order-service` 调 `inventory-service` 超时设为 **2.5s**
   - 外层：Nginx 调 `order-service` 超时设为 **10s**
   - 这样当下游超时时，`order-service` 有充足的时间捕获错误、打完日志并返回友好的 JSON 给前端，而不是被 Nginx 提前粗暴切断连接。

---

## 5. 本节小结与思考

- **核心收获**：Nginx 充当了系统的统一门面，解决了跨域、安全隔离、动静分离与入口超时保护问题。
- **思考题**：如果把 `nginx.conf` 中的 `proxy_read_timeout` 改成 `1s`（小于 `order-service` 的 `2.5s`），当你在演练台点击“模拟慢查询（1.5s）”时会发生什么现象？

---

👉 **下一课**：[第 3 课：告别 `fmt.Println`——结构化日志与 `log/slog`](./03-go-structured-logging.md)
