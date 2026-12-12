package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ReserveRequest struct {
	SKU      string `json:"sku"`
	Quantity int    `json:"quantity"`
	Mode     string `json:"mode"` // normal | slow | out_of_stock | error | timeout
}

type ReserveResponse struct {
	OK        bool   `json:"ok"`
	Remaining int    `json:"remaining,omitempty"`
	Message   string `json:"message"`
}

var (
	logger *slog.Logger
	mu     sync.Mutex
	stock  = map[string]int{
		"SKU-COURSE-001": 100,
		"SKU-CLOUD-002":  50,
		"SKU-GO-003":     200,
	}
)

func main() {
	logger = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})).With("service", "inventory-service")
	initTracer()

	port := os.Getenv("PORT")
	if port == "" {
		port = "8082"
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", handleHealth)
	mux.HandleFunc("GET /metrics", handleMetrics)
	mux.HandleFunc("POST /internal/inventory/reserve", handleReserve)

	handler := requestLogMiddleware(mux)

	logger.Info("inventory-service starting", "port", port)
	if err := http.ListenAndServe(":"+port, handler); err != nil {
		logger.Error("server exited with error", "error", err.Error())
		os.Exit(1)
	}
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"service": "inventory-service",
	})
}

func handleReserve(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	reqID := r.Header.Get("X-Request-ID")
	if reqID == "" {
		reqID = "unknown"
	}
	traceID, parentSpanID := parseTraceparent(r.Header.Get("traceparent"))
	serverSpanID := newSpanID()
	statusCode := http.StatusOK
	spanErr := ""
	defer func() {
		exportSpanAsync("inventory-service", makeSpan(
			traceID, serverSpanID, parentSpanID,
			"POST /internal/inventory/reserve", 2,
			start, time.Now(), statusCode, spanErr,
			map[string]string{
				"http.method":      "POST",
				"http.route":       "/internal/inventory/reserve",
				"http.status_code": strconv.Itoa(statusCode),
				"request_id":       reqID,
			},
		))
	}()

	reqLogger := logger.With("request_id", reqID, "trace_id", traceID)

	var req ReserveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		reqLogger.Warn("invalid reserve payload", "error", err.Error())
		statusCode = http.StatusBadRequest
		writeJSON(w, statusCode, ReserveResponse{OK: false, Message: "参数解析失败"})
		return
	}

	reqLogger = reqLogger.With("sku", req.SKU, "quantity", req.Quantity, "mode", req.Mode)
	reqLogger.Info("checking inventory in database")

	dbStart := time.Now()
	dbSpanID := newSpanID()

	switch req.Mode {
	case "slow":
		// 模拟数据库慢查询（1.2s ~ 1.8s）
		delay := time.Duration(1200+rand.IntN(600)) * time.Millisecond
		time.Sleep(delay)
		reqLogger.Warn("slow db query detected during stock check",
			"db_query", "SELECT stock FROM inventory WHERE sku = ? FOR UPDATE",
			"duration_ms", delay.Milliseconds(),
		)
		exportSpanAsync("inventory-service", makeSpan(
			traceID, dbSpanID, serverSpanID,
			"db.query SELECT stock FOR UPDATE (slow)", 3,
			dbStart, time.Now(), 200, "",
			map[string]string{"db.system": "postgresql", "sku": req.SKU, "mode": "slow"},
		))

	case "timeout":
		// 模拟下游锁等待超时（超过 order-service 的 2.5s 超时）
		reqLogger.Warn("waiting for row lock on inventory table", "expected_wait_ms", 3200)
		time.Sleep(3200 * time.Millisecond)
		reqLogger.Error("lock wait finished after caller timeout", "duration_ms", time.Since(start).Milliseconds())
		statusCode = http.StatusRequestTimeout
		spanErr = "db row lock wait timeout"
		exportSpanAsync("inventory-service", makeSpan(
			traceID, dbSpanID, serverSpanID,
			"db.query SELECT stock FOR UPDATE (lock timeout)", 3,
			dbStart, time.Now(), 504, spanErr,
			map[string]string{"db.system": "postgresql", "sku": req.SKU, "mode": "timeout"},
		))
		writeJSON(w, statusCode, ReserveResponse{OK: false, Message: "数据库行锁等待超时"})
		return

	case "out_of_stock":
		reqLogger.Warn("insufficient stock for requested sku",
			"available", 0,
			"requested", req.Quantity,
		)
		statusCode = http.StatusConflict
		exportSpanAsync("inventory-service", makeSpan(
			traceID, dbSpanID, serverSpanID,
			"db.query SELECT stock (insufficient)", 3,
			dbStart, time.Now(), 409, "",
			map[string]string{"db.system": "postgresql", "sku": req.SKU, "mode": "out_of_stock"},
		))
		writeJSON(w, statusCode, ReserveResponse{
			OK:        false,
			Remaining: 0,
			Message:   "商品库存不足（模拟业务警告 WARN）",
		})
		return

	case "error":
		reqLogger.Error("database connection pool exhausted",
			"error", "dial tcp 10.0.1.42:5432: too many connections",
			"active_conns", 100,
			"max_conns", 100,
		)
		statusCode = http.StatusInternalServerError
		spanErr = "database connection pool exhausted"
		exportSpanAsync("inventory-service", makeSpan(
			traceID, dbSpanID, serverSpanID,
			"db.connect postgresql (pool exhausted)", 3,
			dbStart, time.Now(), 500, spanErr,
			map[string]string{"db.system": "postgresql", "sku": req.SKU, "mode": "error"},
		))
		writeJSON(w, statusCode, ReserveResponse{
			OK:      false,
			Message: "数据库连接池耗尽（模拟服务端 500 异常）",
		})
		return

	default:
		// 正常请求模拟 20~80ms 数据库耗时
		time.Sleep(time.Duration(20+rand.IntN(60)) * time.Millisecond)
		exportSpanAsync("inventory-service", makeSpan(
			traceID, dbSpanID, serverSpanID,
			"db.query UPDATE inventory SET stock = stock - ?", 3,
			dbStart, time.Now(), 200, "",
			map[string]string{"db.system": "postgresql", "sku": req.SKU, "mode": "normal"},
		))
	}

	mu.Lock()
	current, ok := stock[req.SKU]
	if !ok {
		current = 100
	}
	if current < req.Quantity {
		current = 100 // 教学演示自动补货，防止正常按钮点久了没库存
	}
	current -= req.Quantity
	stock[req.SKU] = current
	mu.Unlock()

	reqLogger.Info("inventory reserved successfully",
		"remaining_stock", current,
		"duration_ms", time.Since(start).Milliseconds(),
	)

	writeJSON(w, http.StatusOK, ReserveResponse{
		OK:        true,
		Remaining: current,
		Message:   "库存扣减成功",
	})
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

// ==================== Prometheus 指标采集（零第三方依赖） ====================

var (
	metricsMu       sync.Mutex
	httpReqTotal    = make(map[string]uint64)
	httpReqDurHist  = make(map[string]*durationHist)
	durationBuckets = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5}
)

type durationHist struct {
	buckets []uint64
	count   uint64
	sum     float64
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if ip := strings.TrimSpace(strings.Split(xff, ",")[0]); ip != "" {
			return ip
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		return xri
	}
	return r.RemoteAddr
}

func requestLogMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" || r.URL.Path == "/metrics" {
			next.ServeHTTP(w, r)
			return
		}

		start := time.Now()
		reqID := r.Header.Get("X-Request-ID")
		if reqID == "" {
			reqID = "unknown"
		} else {
			w.Header().Set("X-Request-ID", reqID)
		}

		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		duration := time.Since(start)
		durationMs := duration.Milliseconds()
		recordHTTPMetrics(r.Method, r.URL.Path, rec.status, duration.Seconds())

		attrs := []any{
			"request_id", reqID,
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", durationMs,
			"client_ip", clientIP(r),
		}

		switch {
		case rec.status >= 500:
			logger.Error("http request completed", attrs...)
		case rec.status >= 400 || durationMs > 1000:
			logger.Warn("http request completed", attrs...)
		default:
			logger.Info("http request completed", attrs...)
		}
	})
}

var promLabelReplacer = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func escapePromLabel(v string) string {
	return promLabelReplacer.Replace(v)
}

func normalizeMetricPath(rawPath string) string {
	switch rawPath {
	case "/internal/inventory/reserve":
		return "/internal/inventory/reserve"
	default:
		return "/__unmatched__"
	}
}

func recordHTTPMetrics(method, path string, status int, seconds float64) {
	metricsMu.Lock()
	defer metricsMu.Unlock()

	m := escapePromLabel(method)
	p := escapePromLabel(normalizeMetricPath(path))

	reqKey := fmt.Sprintf(`method="%s",path="%s",status="%d"`, m, p, status)
	httpReqTotal[reqKey]++

	histKey := fmt.Sprintf(`method="%s",path="%s"`, m, p)
	h, ok := httpReqDurHist[histKey]
	if !ok {
		h = &durationHist{buckets: make([]uint64, len(durationBuckets))}
		httpReqDurHist[histKey] = h
	}
	for i, bound := range durationBuckets {
		if seconds <= bound {
			h.buckets[i]++
		}
	}
	h.count++
	h.sum += seconds
}

func handleMetrics(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer

	metricsMu.Lock()
	buf.WriteString("# HELP http_requests_total Total number of HTTP requests.\n")
	buf.WriteString("# TYPE http_requests_total counter\n")
	reqKeys := make([]string, 0, len(httpReqTotal))
	for k := range httpReqTotal {
		reqKeys = append(reqKeys, k)
	}
	sort.Strings(reqKeys)
	for _, k := range reqKeys {
		fmt.Fprintf(&buf, "http_requests_total{%s} %d\n", k, httpReqTotal[k])
	}

	buf.WriteString("# HELP http_request_duration_seconds HTTP request latency distributions.\n")
	buf.WriteString("# TYPE http_request_duration_seconds histogram\n")
	histKeys := make([]string, 0, len(httpReqDurHist))
	for k := range httpReqDurHist {
		histKeys = append(histKeys, k)
	}
	sort.Strings(histKeys)
	for _, k := range histKeys {
		h := httpReqDurHist[k]
		for i, bound := range durationBuckets {
			fmt.Fprintf(&buf, "http_request_duration_seconds_bucket{%s,le=\"%s\"} %d\n",
				k, strconv.FormatFloat(bound, 'g', -1, 64), h.buckets[i])
		}
		fmt.Fprintf(&buf, "http_request_duration_seconds_bucket{%s,le=\"+Inf\"} %d\n", k, h.count)
		fmt.Fprintf(&buf, "http_request_duration_seconds_sum{%s} %.6f\n", k, h.sum)
		fmt.Fprintf(&buf, "http_request_duration_seconds_count{%s} %d\n", k, h.count)
	}
	metricsMu.Unlock()

	mu.Lock()
	buf.WriteString("# HELP inventory_stock_remaining Current remaining stock per SKU.\n")
	buf.WriteString("# TYPE inventory_stock_remaining gauge\n")
	skus := make([]string, 0, len(stock))
	for sku := range stock {
		skus = append(skus, sku)
	}
	sort.Strings(skus)
	for _, sku := range skus {
		fmt.Fprintf(&buf, "inventory_stock_remaining{sku=\"%s\"} %d\n", escapePromLabel(sku), stock[sku])
	}
	mu.Unlock()

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	buf.WriteString("# HELP go_goroutines Number of goroutines that currently exist.\n")
	buf.WriteString("# TYPE go_goroutines gauge\n")
	fmt.Fprintf(&buf, "go_goroutines %d\n", runtime.NumGoroutine())

	buf.WriteString("# HELP go_memstats_alloc_bytes Number of bytes allocated and still in use.\n")
	buf.WriteString("# TYPE go_memstats_alloc_bytes gauge\n")
	fmt.Fprintf(&buf, "go_memstats_alloc_bytes %d\n", mem.Alloc)

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}
