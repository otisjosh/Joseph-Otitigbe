package observability

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func discardTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func scrapeMetrics(t *testing.T, metrics *Metrics, token string) string {
	t.Helper()
	res := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	metrics.Handler(token).ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("metrics response = %d %q", res.Code, res.Body.String())
	}
	return res.Body.String()
}

func TestMetricsHTTPCountsStatusesAndBoundedRouteLabels(t *testing.T) {
	metrics := NewMetrics()
	handler := RequestLoggingWithMetrics(discardTestLogger(), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}), metrics)

	const secret = "private-record-value"
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/records/98765?email="+secret, strings.NewReader(secret)))
	if res.Code != http.StatusCreated {
		t.Fatalf("response status = %d", res.Code)
	}
	if res.Header().Get(RequestIDHeader) == "" {
		t.Fatal("request ID header was removed")
	}

	output := scrapeMetrics(t, metrics, "")
	for _, want := range []string{
		`atlas_http_requests_total{method="POST",route="/records/{id}",status="201"} 1`,
		`atlas_http_request_duration_seconds_count{method="POST",route="/records/{id}",status="201"} 1`,
		"atlas_http_requests_in_flight 0",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("metrics output missing %q\n%s", want, output)
		}
	}
	for _, unwanted := range []string{"98765", secret, "email="} {
		if strings.Contains(output, unwanted) {
			t.Errorf("metrics output leaked %q\n%s", unwanted, output)
		}
	}
}

func TestMetricsHTTPUnmatchedAndUnknownMethodLabelsAreBounded(t *testing.T) {
	metrics := NewMetrics()
	handler := RequestLoggingWithMetrics(discardTestLogger(), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.NotFound(w, nil)
	}), metrics)
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("WEIRD", "/not-a-route/secret-value", nil))

	output := scrapeMetrics(t, metrics, "")
	for _, want := range []string{
		`atlas_http_requests_total{method="other",route="unmatched",status="404"} 1`,
	} {
		if !strings.Contains(output, want) {
			t.Errorf("metrics output missing %q\n%s", want, output)
		}
	}
	if strings.Contains(output, "secret-value") {
		t.Errorf("unmatched path leaked into metrics\n%s", output)
	}
}

func TestMetricsHTTPInFlightIncrementsAndDecrements(t *testing.T) {
	metrics := NewMetrics()
	started := make(chan struct{})
	release := make(chan struct{})
	handler := RequestLoggingWithMetrics(discardTestLogger(), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusNoContent)
	}), metrics)

	done := make(chan struct{})
	go func() {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("request did not reach the handler")
	}
	if output := scrapeMetrics(t, metrics, ""); !strings.Contains(output, "atlas_http_requests_in_flight 1") {
		t.Fatalf("in-flight metric did not increment\n%s", output)
	}
	close(release)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("request did not complete")
	}
	if output := scrapeMetrics(t, metrics, ""); !strings.Contains(output, "atlas_http_requests_in_flight 0") {
		t.Fatalf("in-flight metric did not decrement\n%s", output)
	}
}

func TestMetricsHTTPErrorStatusIsCaptured(t *testing.T) {
	metrics := NewMetrics()
	handler := RequestLoggingWithMetrics(discardTestLogger(), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}), metrics)
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if output := scrapeMetrics(t, metrics, ""); !strings.Contains(output, `atlas_http_requests_total{method="GET",route="/readyz",status="503"} 1`) {
		t.Fatalf("error status was not captured\n%s", output)
	}
}

func TestMetricsHandlerAccessTokenAndMethods(t *testing.T) {
	metrics := NewMetrics()
	token := "0123456789abcdef"
	handler := metrics.Handler(token)

	tests := []struct {
		name   string
		method string
		token  string
		want   int
	}{
		{name: "missing token", method: http.MethodGet, want: http.StatusUnauthorized},
		{name: "wrong token", method: http.MethodGet, token: "wrong-token", want: http.StatusUnauthorized},
		{name: "correct token", method: http.MethodGet, token: token, want: http.StatusOK},
		{name: "method not allowed", method: http.MethodPost, token: token, want: http.StatusMethodNotAllowed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/metrics", nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != tc.want {
				t.Fatalf("response = %d, want %d", res.Code, tc.want)
			}
			if strings.Contains(res.Body.String(), token) {
				t.Fatal("metrics response leaked the access token")
			}
		})
	}
}

func TestMetricsDatabasePoolStatistics(t *testing.T) {
	config, err := pgxpool.ParseConfig("postgres://metrics:not-a-real-password@127.0.0.1:5432/metrics_test?sslmode=disable")
	if err != nil {
		t.Fatalf("parse test pool config: %v", err)
	}
	config.MaxConns = 3
	config.MinConns = 0
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("create test pool: %v", err)
	}
	defer pool.Close()

	metrics := NewMetrics()
	metrics.RegisterDatabasePool(pool)
	output := scrapeMetrics(t, metrics, "")
	for _, want := range []string{
		`atlas_db_pool_connections{state="max"} 3`,
		`atlas_db_pool_connections{state="total"} 0`,
		`atlas_db_pool_acquires_total 0`,
		`atlas_db_pool_empty_acquires_total 0`,
		`atlas_db_pool_canceled_acquires_total 0`,
	} {
		if !strings.Contains(output, want) {
			t.Errorf("metrics output missing %q\n%s", want, output)
		}
	}
	if strings.Contains(output, "not-a-real-password") || strings.Contains(output, "127.0.0.1") {
		t.Fatal("database connection details appeared in metrics output")
	}
}

type fakeQueueCounter struct {
	pending    int64
	delivering int64
	err        error
}

func (f *fakeQueueCounter) CountDeliveryStatuses(context.Context) (int64, int64, error) {
	return f.pending, f.delivering, f.err
}

func TestMetricsWebhookLifecycleAndQueue(t *testing.T) {
	metrics := NewMetrics()
	metrics.DeliveryAttempt("record.created")
	metrics.DeliverySucceeded("record.created")
	metrics.DeliveryAttempt("record.updated")
	metrics.DeliveryRetry("record.updated")
	metrics.DeliveryAttempt("record.deleted")
	metrics.DeliveryFailed("record.deleted")
	metrics.DeliveryAttempt("unrecognized-event")
	metrics.WorkerStarted()
	metrics.WorkerInFlight(2)
	metrics.WorkerOutstanding(3)
	metrics.WorkerClaimFailed()
	metrics.WorkerStopped()
	queue := &fakeQueueCounter{pending: 4, delivering: 2}
	metrics.refreshWebhookQueue(context.Background(), queue, discardTestLogger())

	output := scrapeMetrics(t, metrics, "")
	for _, want := range []string{
		`atlas_webhook_delivery_attempts_total{event_type="record.created"} 1`,
		`atlas_webhook_deliveries_succeeded_total{event_type="record.created"} 1`,
		`atlas_webhook_delivery_retries_total{event_type="record.updated"} 1`,
		`atlas_webhook_deliveries_failed_total{event_type="record.deleted"} 1`,
		`atlas_webhook_delivery_attempts_total{event_type="other"} 1`,
		"atlas_webhook_worker_running 0",
		"atlas_webhook_worker_in_flight 2",
		"atlas_webhook_worker_outstanding 3",
		"atlas_webhook_worker_claim_failures_total 1",
		`atlas_webhook_queue_deliveries{status="pending"} 4`,
		`atlas_webhook_queue_deliveries{status="delivering"} 2`,
	} {
		if !strings.Contains(output, want) {
			t.Errorf("metrics output missing %q\n%s", want, output)
		}
	}
	if strings.Contains(output, "endpoint") || strings.Contains(output, "payload") || strings.Contains(output, "secret") {
		t.Errorf("webhook metrics exposed an unsafe label\n%s", output)
	}

	queue.err = errors.New("database unavailable")
	metrics.refreshWebhookQueue(context.Background(), queue, discardTestLogger())
	output = scrapeMetrics(t, metrics, "")
	if !strings.Contains(output, `atlas_webhook_queue_deliveries{status="pending"} 4`) ||
		!strings.Contains(output, `atlas_webhook_queue_deliveries{status="delivering"} 2`) ||
		!strings.Contains(output, "atlas_webhook_queue_refresh_errors_total 1") {
		t.Fatalf("queue metrics changed after a failed refresh\n%s", output)
	}
}

func TestMetricsQueueRefreshHandlesCanceledAndExpiredContexts(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "canceled", err: context.Canceled},
		{name: "deadline exceeded", err: context.DeadlineExceeded},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			metrics := NewMetrics()
			queue := &fakeQueueCounter{pending: 5, delivering: 3}
			metrics.refreshWebhookQueue(context.Background(), queue, discardTestLogger())

			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			queue.pending = 0
			queue.delivering = 0
			queue.err = tc.err
			metrics.refreshWebhookQueue(ctx, queue, discardTestLogger())

			output := scrapeMetrics(t, metrics, "")
			if !strings.Contains(output, `atlas_webhook_queue_deliveries{status="pending"} 5`) ||
				!strings.Contains(output, `atlas_webhook_queue_deliveries{status="delivering"} 3`) ||
				!strings.Contains(output, "atlas_webhook_queue_refresh_errors_total 1") {
				t.Fatalf("queue metrics changed after a %s refresh failure\n%s", tc.name, output)
			}
		})
	}
}

func TestLoadMetricsConfig(t *testing.T) {
	tests := []struct {
		name       string
		values     map[string]string
		wantAddr   string
		wantToken  string
		wantEnable bool
		wantError  bool
	}{
		{name: "disabled by default"},
		{name: "token without listener", values: map[string]string{"ATLAS_METRICS_TOKEN": "0123456789abcdef"}, wantError: true},
		{name: "invalid address", values: map[string]string{"ATLAS_METRICS_ADDR": "not-an-address"}, wantError: true},
		{name: "non-loopback requires token", values: map[string]string{"ATLAS_METRICS_ADDR": "0.0.0.0:9090"}, wantError: true},
		{name: "short token", values: map[string]string{"ATLAS_METRICS_ADDR": "0.0.0.0:9090", "ATLAS_METRICS_TOKEN": "short"}, wantError: true},
		{
			name:       "loopback enabled",
			values:     map[string]string{"ATLAS_METRICS_ADDR": "127.0.0.1:9090"},
			wantAddr:   "127.0.0.1:9090",
			wantEnable: true,
		},
		{
			name:       "non-loopback with token",
			values:     map[string]string{"ATLAS_METRICS_ADDR": "0.0.0.0:9090", "ATLAS_METRICS_TOKEN": "0123456789abcdef"},
			wantAddr:   "0.0.0.0:9090",
			wantToken:  "0123456789abcdef",
			wantEnable: true,
		},
		{
			name:      "invalid refresh interval",
			values:    map[string]string{"ATLAS_METRICS_QUEUE_REFRESH_INTERVAL": "1s"},
			wantError: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			config, err := LoadMetricsConfig(func(key string) string { return tc.values[key] })
			if tc.wantError {
				if err == nil || !IsMetricsConfigError(err) {
					t.Fatalf("LoadMetricsConfig() error = %v, want metrics config error", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadMetricsConfig() error = %v", err)
			}
			if config.Addr != tc.wantAddr || config.Token != tc.wantToken || config.Enabled() != tc.wantEnable {
				t.Fatalf("LoadMetricsConfig() = %+v, want addr=%q token=%q enabled=%v", config, tc.wantAddr, tc.wantToken, tc.wantEnable)
			}
			if config.Enabled() && config.QueueRefreshInterval != DefaultMetricsQueueRefreshInterval {
				t.Fatalf("queue refresh interval = %s, want default %s", config.QueueRefreshInterval, DefaultMetricsQueueRefreshInterval)
			}
		})
	}
}
