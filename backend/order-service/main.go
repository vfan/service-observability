package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type OrderRequest struct {
	SKU      string `json:"sku"`
	Quantity int    `json:"quantity"`
	Mode     string `json:"mode"` // normal | slow | out_of_stock | error | timeout
}

type OrderResponse struct {
	OrderID   string `json:"order_id,omitempty"`
	RequestID string `json:"request_id"`
	TraceID   string `json:"trace_id,omitempty"`
	Status    string `json:"status"`
	Message   string `json:"message"`
	LatencyMs int64  `json:"latency_ms"`
}

type InventoryReserveRequest struct {
	SKU      string `json:"sku"`
	Quantity int    `json:"quantity"`
	Mode     string `json:"mode"`
}

type InventoryReserveResponse struct {
	OK        bool   `json:"ok"`
	Remaining int    `json:"remaining,omitempty"`
	Message   string `json:"message"`
}

var (
	logger       *slog.Logger
	inventoryURL string
	httpClient   = &http.Client{Timeout: 2500 * time.Millisecond}
)

func main() {
	logger = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})).With("service", "order-service")
	initTracer()

	inventoryURL = os.Getenv("INVENTORY_SERVICE_URL")
	if inventoryURL == "" {
		inventoryURL = "http://inventory-service:8082"
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8081"
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", handleHealth)
	mux.HandleFunc("GET /metrics", handleMetrics)
	mux.HandleFunc("POST /api/orders", handleCreateOrder)

	handler := requestLogMiddleware(mux)

	logger.Info("order-service starting", "port", port, "inventory_url", inventoryURL)
	if err := http.ListenAndServe(":"+port, handler); err != nil {
		logger.Error("server exited with error", "error", err.Error())
		os.Exit(1)
	}
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"service": "order-service",
	})
}

func handleCreateOrder(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	reqID := r.Header.Get("X-Request-ID")
	traceID := r.Header.Get("X-Trace-ID")
	parentSpanID := r.Header.Get("X-Span-ID")
	reqLogger := logger.With("request_id", reqID, "trace_id", traceID)

	var req OrderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		reqLogger.Warn("invalid order payload", "error", err.Error())
		writeJSON(w, http.StatusBadRequest, OrderResponse{
			RequestID: reqID,
			TraceID:   traceID,
			Status:    "bad_request",
			Message:   "请求体 JSON 格式错误",
			LatencyMs: time.Since(start).Milliseconds(),
		})
		return
	}

	if req.SKU == "" {
		req.SKU = "SKU-COURSE-001"
	}
	if req.Quantity <= 0 {
		req.Quantity = 1
	}
	if req.Mode == "" {
		req.Mode = "normal"
	}

	orderID := "ord-" + randomHex(4)
	reqLogger = reqLogger.With("order_id", orderID, "sku", req.SKU, "quantity", req.Quantity, "mode", req.Mode)
	reqLogger.Info("received create order request")

	// 调用下游库存服务，透传 X-Request-ID 与 W3C traceparent，并上报客户端子 Span 到 Tempo
	invResp, statusCode, err := callInventoryService(r.Context(), reqID, traceID, parentSpanID, InventoryReserveRequest{
		SKU:      req.SKU,
		Quantity: req.Quantity,
		Mode:     req.Mode,
	})
	if err != nil {
		reqLogger.Error("failed to call inventory-service",
			"error", err.Error(),
			"downstream", "inventory-service",
			"duration_ms", time.Since(start).Milliseconds(),
		)
		code := http.StatusBadGateway
		msg := "调用下游库存服务失败: " + err.Error()
		if errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err) {
			code = http.StatusGatewayTimeout
			msg = "调用下游库存服务超时（>2.5s）"
		}
		writeJSON(w, code, OrderResponse{
			OrderID:   orderID,
			RequestID: reqID,
			TraceID:   traceID,
			Status:    "downstream_error",
			Message:   msg,
			LatencyMs: time.Since(start).Milliseconds(),
		})
		return
	}

	if statusCode == http.StatusConflict {
		reqLogger.Warn("order rejected due to insufficient inventory",
			"downstream_status", statusCode,
			"reason", invResp.Message,
		)
		writeJSON(w, http.StatusConflict, OrderResponse{
			OrderID:   orderID,
			RequestID: reqID,
			TraceID:   traceID,
			Status:    "out_of_stock",
			Message:   invResp.Message,
			LatencyMs: time.Since(start).Milliseconds(),
		})
		return
	}

	if statusCode >= 500 {
		reqLogger.Error("inventory-service returned internal error",
			"downstream_status", statusCode,
			"reason", invResp.Message,
		)
		writeJSON(w, http.StatusInternalServerError, OrderResponse{
			OrderID:   orderID,
			RequestID: reqID,
			TraceID:   traceID,
			Status:    "error",
			Message:   "库存服务内部异常: " + invResp.Message,
			LatencyMs: time.Since(start).Milliseconds(),
		})
		return
	}

	reqLogger.Info("order created successfully",
		"remaining_stock", invResp.Remaining,
		"duration_ms", time.Since(start).Milliseconds(),
	)

	writeJSON(w, http.StatusCreated, OrderResponse{
		OrderID:   orderID,
		RequestID: reqID,
		TraceID:   traceID,
		Status:    "created",
		Message:   fmt.Sprintf("下单成功！商品 %s 剩余库存 %d", req.SKU, invResp.Remaining),
		LatencyMs: time.Since(start).Milliseconds(),
	})
}

func callInventoryService(ctx context.Context, reqID, traceID, parentSpanID string, payload InventoryReserveRequest) (*InventoryReserveResponse, int, error) {
	spanStart := time.Now()
	clientSpanID := newSpanID()

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, inventoryURL+"/internal/inventory/reserve", bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Request-ID", reqID)
	httpReq.Header.Set("traceparent", formatTraceparent(traceID, clientSpanID))

	resp, err := httpClient.Do(httpReq)
	if err != nil {
		exportSpanAsync("order-service", makeSpan(
			traceID, clientSpanID, parentSpanID,
			"HTTP POST inventory-service/internal/inventory/reserve", 3,
			spanStart, time.Now(), 504, err.Error(),
			map[string]string{"http.method": "POST", "peer.service": "inventory-service", "request_id": reqID, "sku": payload.SKU},
		))
		return nil, 0, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, err
	}

	var invResp InventoryReserveResponse
	if err := json.Unmarshal(respBytes, &invResp); err != nil {
		invResp.Message = string(respBytes)
	}
	errMsg := ""
	if resp.StatusCode >= 500 {
		errMsg = invResp.Message
	}
	exportSpanAsync("order-service", makeSpan(
		traceID, clientSpanID, parentSpanID,
		"HTTP POST inventory-service/internal/inventory/reserve", 3,
		spanStart, time.Now(), resp.StatusCode, errMsg,
		map[string]string{
			"http.method":      "POST",
			"http.status_code": strconv.Itoa(resp.StatusCode),
			"peer.service":     "inventory-service",
			"request_id":       reqID,
			"sku":              payload.SKU,
		},
	))
	return &invResp, resp.StatusCode, nil
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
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
			reqID = "req-" + randomHex(6)
			r.Header.Set("X-Request-ID", reqID)
		}
		traceID, parentSpanID := parseTraceparent(r.Header.Get("traceparent"))
		serverSpanID := newSpanID()
		r.Header.Set("X-Trace-ID", traceID)
		r.Header.Set("X-Span-ID", serverSpanID)
		w.Header().Set("X-Request-ID", reqID)
		w.Header().Set("X-Trace-ID", traceID)

		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		end := time.Now()
		duration := end.Sub(start)
		durationMs := duration.Milliseconds()
		recordHTTPMetrics(r.Method, r.URL.Path, rec.status, duration.Seconds())
		exportSpanAsync("order-service", makeSpan(
			traceID, serverSpanID, parentSpanID,
			r.Method+" "+r.URL.Path, 2,
			start, end, rec.status, "",
			map[string]string{
				"http.method":      r.Method,
				"http.route":       r.URL.Path,
				"http.status_code": strconv.Itoa(rec.status),
				"request_id":       reqID,
			},
		))
		attrs := []any{
			"request_id", reqID,
			"trace_id", traceID,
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

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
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

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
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

var promLabelReplacer = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func escapePromLabel(v string) string {
	return promLabelReplacer.Replace(v)
}

func normalizeMetricPath(rawPath string) string {
	switch rawPath {
	case "/api/orders":
		return "/api/orders"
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
