package observability

import (
	"context"
	"crypto/subtle"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const metricsNamespace = "atlas"

var httpDurationBuckets = []float64{
	0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10,
}

// Metrics owns a private Prometheus registry. Nothing is registered in the
// process-global default registry, so tests and callers can create isolated
// instances and the endpoint exposes only Atlas metrics.
type Metrics struct {
	registry *prometheus.Registry

	httpRequests        *prometheus.CounterVec
	httpRequestDuration *prometheus.HistogramVec
	httpInFlight        prometheus.Gauge

	dbPoolRegistered bool
	dbPoolMu         sync.Mutex

	webhookDeliveryAttempts   *prometheus.CounterVec
	webhookDeliverySucceeded  *prometheus.CounterVec
	webhookDeliveryFailed     *prometheus.CounterVec
	webhookDeliveryRetries    *prometheus.CounterVec
	webhookWorkerRunning      prometheus.Gauge
	webhookWorkerInFlight     prometheus.Gauge
	webhookWorkerOutstanding  prometheus.Gauge
	webhookWorkerClaimFailure prometheus.Counter
	webhookQueue              *prometheus.GaugeVec
	webhookQueueRefreshErrors prometheus.Counter
}

func NewMetrics() *Metrics {
	m := &Metrics{
		registry: prometheus.NewRegistry(),
		httpRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Subsystem: "http",
			Name:      "requests_total",
			Help:      "Total HTTP requests by method, normalized route, and status code.",
		}, []string{"method", "route", "status"}),
		httpRequestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: metricsNamespace,
			Subsystem: "http",
			Name:      "request_duration_seconds",
			Help:      "HTTP request duration in seconds by method, normalized route, and status code.",
			Buckets:   httpDurationBuckets,
		}, []string{"method", "route", "status"}),
		httpInFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: metricsNamespace,
			Subsystem: "http",
			Name:      "requests_in_flight",
			Help:      "Current number of HTTP requests being served.",
		}),
		webhookDeliveryAttempts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Subsystem: "webhook",
			Name:      "delivery_attempts_total",
			Help:      "Webhook HTTP delivery attempts by event type.",
		}, []string{"event_type"}),
		webhookDeliverySucceeded: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Subsystem: "webhook",
			Name:      "deliveries_succeeded_total",
			Help:      "Webhook deliveries persisted as succeeded by event type.",
		}, []string{"event_type"}),
		webhookDeliveryFailed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Subsystem: "webhook",
			Name:      "deliveries_failed_total",
			Help:      "Webhook deliveries persisted as terminal failures by event type.",
		}, []string{"event_type"}),
		webhookDeliveryRetries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Subsystem: "webhook",
			Name:      "delivery_retries_total",
			Help:      "Webhook delivery retry outcomes persisted by event type.",
		}, []string{"event_type"}),
		webhookWorkerRunning: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: metricsNamespace,
			Subsystem: "webhook_worker",
			Name:      "running",
			Help:      "Whether the webhook worker is running (1) or stopped (0).",
		}),
		webhookWorkerInFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: metricsNamespace,
			Subsystem: "webhook_worker",
			Name:      "in_flight",
			Help:      "Webhook deliveries currently being processed by the worker.",
		}),
		webhookWorkerOutstanding: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: metricsNamespace,
			Subsystem: "webhook_worker",
			Name:      "outstanding",
			Help:      "Claimed webhook deliveries not yet processed by the worker.",
		}),
		webhookWorkerClaimFailure: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Subsystem: "webhook_worker",
			Name:      "claim_failures_total",
			Help:      "Webhook claim attempts that failed.",
		}),
		webhookQueue: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: metricsNamespace,
			Subsystem: "webhook",
			Name:      "queue_deliveries",
			Help:      "Current webhook deliveries by persisted status.",
		}, []string{"status"}),
		webhookQueueRefreshErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Subsystem: "webhook",
			Name:      "queue_refresh_errors_total",
			Help:      "Webhook queue metric refreshes that failed.",
		}),
	}

	m.registry.MustRegister(
		m.httpRequests,
		m.httpRequestDuration,
		m.httpInFlight,
		m.webhookDeliveryAttempts,
		m.webhookDeliverySucceeded,
		m.webhookDeliveryFailed,
		m.webhookDeliveryRetries,
		m.webhookWorkerRunning,
		m.webhookWorkerInFlight,
		m.webhookWorkerOutstanding,
		m.webhookWorkerClaimFailure,
		m.webhookQueue,
		m.webhookQueueRefreshErrors,
	)
	for _, eventType := range []string{
		"record.created",
		"record.updated",
		"record.deleted",
		"other",
	} {
		m.webhookDeliveryAttempts.WithLabelValues(eventType)
		m.webhookDeliverySucceeded.WithLabelValues(eventType)
		m.webhookDeliveryFailed.WithLabelValues(eventType)
		m.webhookDeliveryRetries.WithLabelValues(eventType)
	}
	m.webhookQueue.WithLabelValues("pending").Set(0)
	m.webhookQueue.WithLabelValues("delivering").Set(0)

	return m
}

// Handler returns a Prometheus exposition handler. When token is non-empty,
// requests must present it as an Authorization: Bearer header.
func (m *Metrics) Handler(token string) http.Handler {
	exposition := promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if token != "" && !bearerTokenMatches(r.Header.Get("Authorization"), token) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="atlas-metrics"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		exposition.ServeHTTP(w, r)
	})
}

func bearerTokenMatches(header, expected string) bool {
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	provided := strings.TrimPrefix(header, prefix)
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

// RegisterDatabasePool registers local pgxpool statistics as Prometheus
// collectors. It does not issue SQL or expose connection strings.
func (m *Metrics) RegisterDatabasePool(pool interface{ Stat() *pgxpool.Stat }) {
	if m == nil || pool == nil {
		return
	}
	m.dbPoolMu.Lock()
	defer m.dbPoolMu.Unlock()
	if m.dbPoolRegistered {
		return
	}
	m.dbPoolRegistered = true

	stat := func() *pgxpool.Stat {
		return pool.Stat()
	}
	gauge := func(state string, value func(*pgxpool.Stat) float64) prometheus.Collector {
		return prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace: metricsNamespace,
			Subsystem: "db_pool",
			Name:      "connections",
			Help:      "PostgreSQL pool connection counts by state.",
			ConstLabels: prometheus.Labels{
				"state": state,
			},
		}, func() float64 {
			snapshot := stat()
			if snapshot == nil {
				return 0
			}
			return value(snapshot)
		})
	}
	m.registry.MustRegister(
		gauge("total", func(s *pgxpool.Stat) float64 { return float64(s.TotalConns()) }),
		gauge("acquired", func(s *pgxpool.Stat) float64 { return float64(s.AcquiredConns()) }),
		gauge("idle", func(s *pgxpool.Stat) float64 { return float64(s.IdleConns()) }),
		gauge("constructing", func(s *pgxpool.Stat) float64 { return float64(s.ConstructingConns()) }),
		gauge("max", func(s *pgxpool.Stat) float64 { return float64(s.MaxConns()) }),
	)
	m.registry.MustRegister(
		prometheus.NewCounterFunc(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Subsystem: "db_pool",
			Name:      "acquires_total",
			Help:      "Cumulative successful acquires from the PostgreSQL pool.",
		}, func() float64 {
			snapshot := stat()
			if snapshot == nil {
				return 0
			}
			return float64(snapshot.AcquireCount())
		}),
		prometheus.NewCounterFunc(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Subsystem: "db_pool",
			Name:      "empty_acquires_total",
			Help:      "Cumulative acquires that waited for an empty PostgreSQL pool.",
		}, func() float64 {
			snapshot := stat()
			if snapshot == nil {
				return 0
			}
			return float64(snapshot.EmptyAcquireCount())
		}),
		prometheus.NewCounterFunc(prometheus.CounterOpts{
			Namespace: metricsNamespace,
			Subsystem: "db_pool",
			Name:      "canceled_acquires_total",
			Help:      "Cumulative canceled acquires from the PostgreSQL pool.",
		}, func() float64 {
			snapshot := stat()
			if snapshot == nil {
				return 0
			}
			return float64(snapshot.CanceledAcquireCount())
		}),
	)
}

func (m *Metrics) beginHTTPRequest() {
	m.httpInFlight.Inc()
}

func (m *Metrics) endHTTPRequest() {
	m.httpInFlight.Dec()
}

func (m *Metrics) observeHTTPRequest(method, route string, status int, duration time.Duration) {
	method = normalizeHTTPMethod(method)
	route = normalizeRouteLabel(route)
	statusLabel := normalizeStatusLabel(status)
	m.httpRequests.WithLabelValues(method, route, statusLabel).Inc()
	m.httpRequestDuration.WithLabelValues(method, route, statusLabel).Observe(duration.Seconds())
}

func (m *Metrics) DeliveryAttempt(eventType string) {
	if m == nil {
		return
	}
	m.webhookDeliveryAttempts.WithLabelValues(normalizeEventType(eventType)).Inc()
}

func (m *Metrics) DeliverySucceeded(eventType string) {
	if m == nil {
		return
	}
	m.webhookDeliverySucceeded.WithLabelValues(normalizeEventType(eventType)).Inc()
}

func (m *Metrics) DeliveryFailed(eventType string) {
	if m == nil {
		return
	}
	m.webhookDeliveryFailed.WithLabelValues(normalizeEventType(eventType)).Inc()
}

func (m *Metrics) DeliveryRetry(eventType string) {
	if m == nil {
		return
	}
	m.webhookDeliveryRetries.WithLabelValues(normalizeEventType(eventType)).Inc()
}

func (m *Metrics) WorkerStarted() {
	if m == nil {
		return
	}
	m.webhookWorkerRunning.Set(1)
}

func (m *Metrics) WorkerStopped() {
	if m == nil {
		return
	}
	m.webhookWorkerRunning.Set(0)
}

func (m *Metrics) WorkerInFlight(count int64) {
	if m == nil {
		return
	}
	m.webhookWorkerInFlight.Set(float64(count))
}

func (m *Metrics) WorkerOutstanding(count int64) {
	if m == nil {
		return
	}
	m.webhookWorkerOutstanding.Set(float64(count))
}

func (m *Metrics) WorkerClaimFailed() {
	if m == nil {
		return
	}
	m.webhookWorkerClaimFailure.Inc()
}

type WebhookQueueCounter interface {
	CountDeliveryStatuses(context.Context) (pending, delivering int64, err error)
}

// StartWebhookQueueCollector refreshes aggregate queue depth on a bounded
// schedule. It never includes delivery, endpoint, or event identifiers and
// leaves the last successful values in place when a refresh fails.
func (m *Metrics) StartWebhookQueueCollector(ctx context.Context, counter WebhookQueueCounter, interval time.Duration, logger *slog.Logger) {
	if m == nil || counter == nil || interval <= 0 {
		return
	}
	if logger == nil {
		logger = slog.Default()
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		m.refreshWebhookQueue(ctx, counter, logger)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.refreshWebhookQueue(ctx, counter, logger)
			}
		}
	}()
}

func (m *Metrics) refreshWebhookQueue(ctx context.Context, counter WebhookQueueCounter, logger *slog.Logger) {
	queryCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	pending, delivering, err := counter.CountDeliveryStatuses(queryCtx)
	if err != nil {
		m.webhookQueueRefreshErrors.Inc()
		if ctx.Err() == nil {
			logger.Warn("webhook_queue_metrics_refresh_failed")
		}
		return
	}
	m.webhookQueue.WithLabelValues("pending").Set(float64(pending))
	m.webhookQueue.WithLabelValues("delivering").Set(float64(delivering))
}

func normalizeHTTPMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace:
		return method
	default:
		return "other"
	}
}

func normalizeRouteLabel(route string) string {
	if route == "" {
		return "unmatched"
	}
	return route
}

func normalizeStatusLabel(status int) string {
	if status < 100 || status > 599 {
		return "other"
	}
	return strconv.Itoa(status)
}

func normalizeEventType(eventType string) string {
	switch eventType {
	case "record.created", "record.updated", "record.deleted":
		return eventType
	default:
		return "other"
	}
}
