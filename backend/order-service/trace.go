package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// ==================== OpenTelemetry OTLP/HTTP JSON 轻量追踪器（零第三方依赖） ====================

var (
	otlpTracesURL = "http://tempo:4318/v1/traces"
	otlpClient    = &http.Client{Timeout: 1500 * time.Millisecond}
)

func initTracer() {
	if v := os.Getenv("OTLP_TRACES_URL"); v != "" {
		otlpTracesURL = v
	}
}

type otlpExportRequest struct {
	ResourceSpans []otlpResourceSpans `json:"resourceSpans"`
}

type otlpResourceSpans struct {
	Resource   otlpResource     `json:"resource"`
	ScopeSpans []otlpScopeSpans `json:"scopeSpans"`
}

type otlpResource struct {
	Attributes []otlpKeyValue `json:"attributes"`
}

type otlpScopeSpans struct {
	Scope otlpScope  `json:"scope"`
	Spans []otlpSpan `json:"spans"`
}

type otlpScope struct {
	Name string `json:"name"`
}

type otlpSpan struct {
	TraceID           string         `json:"traceId"`
	SpanID            string         `json:"spanId"`
	ParentSpanID      string         `json:"parentSpanId,omitempty"`
	Name              string         `json:"name"`
	Kind              int            `json:"kind"` // 1=INTERNAL, 2=SERVER, 3=CLIENT
	StartTimeUnixNano string         `json:"startTimeUnixNano"`
	EndTimeUnixNano   string         `json:"endTimeUnixNano"`
	Attributes        []otlpKeyValue `json:"attributes,omitempty"`
	Status            otlpStatus     `json:"status"`
}

type otlpStatus struct {
	Code    int    `json:"code"` // 1=OK, 2=ERROR
	Message string `json:"message,omitempty"`
}

type otlpKeyValue struct {
	Key   string       `json:"key"`
	Value otlpAnyValue `json:"value"`
}

type otlpAnyValue struct {
	StringValue string `json:"stringValue,omitempty"`
}

func newTraceID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func newSpanID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// parseTraceparent 解析 W3C traceparent Header: "00-<32hex traceId>-<16hex spanId>-01"
func parseTraceparent(header string) (traceID, parentSpanID string) {
	parts := strings.Split(strings.TrimSpace(header), "-")
	if len(parts) == 4 && len(parts[1]) == 32 && len(parts[2]) == 16 {
		return parts[1], parts[2]
	}
	return newTraceID(), ""
}

func formatTraceparent(traceID, spanID string) string {
	return fmt.Sprintf("00-%s-%s-01", traceID, spanID)
}

func exportSpanAsync(serviceName string, span otlpSpan) {
	if otlpTracesURL == "" {
		return
	}
	payload := otlpExportRequest{
		ResourceSpans: []otlpResourceSpans{
			{
				Resource: otlpResource{
					Attributes: []otlpKeyValue{
						{Key: "service.name", Value: otlpAnyValue{StringValue: serviceName}},
					},
				},
				ScopeSpans: []otlpScopeSpans{
					{
						Scope: otlpScope{Name: "demo-go-otlp"},
						Spans: []otlpSpan{span},
					},
				},
			},
		},
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return
	}

	go func() {
		req, err := http.NewRequest(http.MethodPost, otlpTracesURL, bytes.NewReader(data))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := otlpClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
}

func makeSpan(traceID, spanID, parentSpanID, name string, kind int, start, end time.Time, statusCode int, errMsg string, attrs map[string]string) otlpSpan {
	kv := make([]otlpKeyValue, 0, len(attrs))
	for k, v := range attrs {
		kv = append(kv, otlpKeyValue{Key: k, Value: otlpAnyValue{StringValue: v}})
	}
	st := otlpStatus{Code: 1}
	if statusCode >= 500 || errMsg != "" {
		st = otlpStatus{Code: 2, Message: errMsg}
	}
	return otlpSpan{
		TraceID:           traceID,
		SpanID:            spanID,
		ParentSpanID:      parentSpanID,
		Name:              name,
		Kind:              kind,
		StartTimeUnixNano: strconv.FormatInt(start.UnixNano(), 10),
		EndTimeUnixNano:   strconv.FormatInt(end.UnixNano(), 10),
		Attributes:        kv,
		Status:            st,
	}
}
