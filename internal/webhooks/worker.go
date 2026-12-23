package webhooks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultBatchSize   = 10
	maxResponseBody    = 64 << 10
	maxLastErrorLength = 1000
)

type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// LifecycleMetrics is implemented by the observability package. Keeping the
// dependency here as an interface avoids a package cycle with auth and logging.
type LifecycleMetrics interface {
	DeliveryAttempt(eventType string)
	DeliverySucceeded(eventType string)
	DeliveryFailed(eventType string)
	DeliveryRetry(eventType string)
	WorkerStarted()
	WorkerStopped()
	WorkerInFlight(count int64)
	WorkerOutstanding(count int64)
	WorkerClaimFailed()
}

type Worker struct {
	store           Store
	client          HTTPDoer
	logger          *slog.Logger
	pollInterval    time.Duration
	shutdownTimeout time.Duration
	leaseDuration   time.Duration
	batchSize       int
	now             func() time.Time
	metrics         LifecycleMetrics
	runOnce         sync.Once
	inFlight        atomic.Int64
	outstanding     atomic.Int64
}

func NewWorker(store Store, logger *slog.Logger, client HTTPDoer) *Worker {
	return newWorker(store, logger, client, DefaultWorkerConfig())
}

func NewWorkerWithConfig(store Store, logger *slog.Logger, client HTTPDoer, config WorkerConfig) (*Worker, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return newWorker(store, logger, client, config), nil
}

// SetMetrics attaches lifecycle instrumentation. Call it before Run.
func (w *Worker) SetMetrics(metrics LifecycleMetrics) {
	if w != nil {
		w.metrics = metrics
	}
}

func newWorker(store Store, logger *slog.Logger, client HTTPDoer, config WorkerConfig) *Worker {
	if logger == nil {
		logger = slog.Default()
	}
	if client == nil {
		client = NewSafeClient(10 * time.Second)
	}
	return &Worker{
		store:           store,
		client:          client,
		logger:          logger,
		pollInterval:    config.PollInterval,
		shutdownTimeout: config.ShutdownTimeout,
		leaseDuration:   config.LeaseDuration,
		batchSize:       defaultBatchSize,
		now:             time.Now,
	}
}

// Run starts the claim loop and blocks until ctx is canceled. Once shutdown
// begins, no new claims are made. In-flight deliveries get shutdownTimeout to
// finish before their request contexts are canceled.
func (w *Worker) Run(ctx context.Context) {
	if w == nil || ctx == nil {
		return
	}
	w.runOnce.Do(func() {
		if w.metrics != nil {
			w.metrics.WorkerStarted()
			defer func() {
				w.metrics.WorkerInFlight(0)
				w.metrics.WorkerOutstanding(0)
				w.metrics.WorkerStopped()
			}()
		}
		w.run(ctx)
	})
}

func (w *Worker) run(ctx context.Context) {
	workCtx, cancelWork := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelWork()

	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		w.loop(ctx, workCtx)
	}()

	<-ctx.Done()
	w.logger.Info("webhook_worker_shutdown_initiated",
		slog.Duration("shutdown_timeout", w.shutdownTimeout),
	)
	inFlightAtShutdown := w.inFlight.Load()

	timer := time.NewTimer(w.shutdownTimeout)
	defer timer.Stop()
	select {
	case <-loopDone:
		w.logger.Info("webhook_worker_inflight_completed", slog.Int64("count", inFlightAtShutdown))
		if left := w.inFlight.Load() + w.outstanding.Load(); left > 0 {
			w.logger.Warn("webhook_worker_unfinished_claims_left_for_recovery", slog.Int64("count", left))
		}
	case <-timer.C:
		unfinished := w.inFlight.Load() + w.outstanding.Load()
		w.logger.Warn("webhook_worker_shutdown_timeout",
			slog.Duration("shutdown_timeout", w.shutdownTimeout),
			slog.Int64("unfinished", unfinished),
		)
		cancelWork()
		w.closeIdleConnections()
		<-loopDone
		w.logger.Warn("webhook_worker_unfinished_claims_left_for_recovery", slog.Int64("count", unfinished))
	}
	w.closeIdleConnections()
	w.logger.Info("webhook_worker_shutdown_completed")
}

func (w *Worker) loop(stopCtx, workCtx context.Context) {
	timer := time.NewTimer(0)
	defer func() {
		timer.Stop()
		w.logger.Info("webhook_worker_claims_stopped")
	}()
	for {
		select {
		case <-stopCtx.Done():
			return
		case <-timer.C:
			w.drainWithContext(stopCtx, workCtx)
			timer.Reset(w.pollInterval)
		}
	}
}

// drain is retained for focused delivery tests. Run uses drainWithContext so
// in-flight requests can outlive cancellation of the claim loop.
func (w *Worker) drain(ctx context.Context) {
	w.drainWithContext(ctx, ctx)
}

func (w *Worker) drainWithContext(stopCtx, workCtx context.Context) {
	for {
		if stopCtx.Err() != nil {
			return
		}
		jobs, err := w.store.ClaimDeliveries(stopCtx, w.batchSize, w.leaseDuration)
		if err != nil {
			if stopCtx.Err() != nil {
				return
			}
			w.logger.Error("webhook_claim_failed")
			if w.metrics != nil {
				w.metrics.WorkerClaimFailed()
			}
			return
		}
		if len(jobs) == 0 {
			return
		}
		w.outstanding.Add(int64(len(jobs)))
		w.observeWorkerCounts()
		for _, job := range jobs {
			if stopCtx.Err() != nil {
				return
			}
			w.outstanding.Add(-1)
			w.inFlight.Add(1)
			w.observeWorkerCounts()
			w.deliver(workCtx, job)
			w.inFlight.Add(-1)
			w.observeWorkerCounts()
		}
	}
}

func (w *Worker) deliver(ctx context.Context, job DeliveryJob) {
	if ctx.Err() != nil {
		return
	}
	if w.metrics != nil {
		w.metrics.DeliveryAttempt(job.EventType)
	}
	timestamp := w.now().UTC()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, job.URL, bytes.NewReader(job.Payload))
	if err != nil {
		w.fail(ctx, job, "delivery request could not be built", true)
		return
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", UserAgent)
	request.Header.Set(HeaderEvent, job.EventType)
	request.Header.Set(HeaderDelivery, strconv.FormatInt(job.ID, 10))
	request.Header.Set(HeaderTimestamp, strconv.FormatInt(timestamp.Unix(), 10))
	request.Header.Set(HeaderSignature, Sign(job.Secret, timestamp, job.Payload))

	response, err := w.client.Do(request)
	if err != nil {
		message := "delivery request failed"
		if errors.Is(err, context.DeadlineExceeded) {
			message = "delivery request timed out"
		}
		w.logger.Warn("webhook_delivery_failed", "delivery_id", job.ID, "endpoint_id", job.EndpointID)
		w.fail(ctx, job, message, false)
		return
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxResponseBody))

	if response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices {
		if err := w.store.CompleteDelivery(ctx, job.ID, job.ClaimToken); err != nil {
			if errors.Is(err, ErrClaimLost) {
				w.logger.Warn("webhook_delivery_claim_lost", "delivery_id", job.ID, "endpoint_id", job.EndpointID)
				return
			}
			w.logger.Error("webhook_complete_failed", "delivery_id", job.ID, "endpoint_id", job.EndpointID)
			return
		}
		if w.metrics != nil {
			w.metrics.DeliverySucceeded(job.EventType)
		}
		return
	}

	message := fmt.Sprintf("endpoint returned HTTP %d", response.StatusCode)
	retryable := response.StatusCode == http.StatusRequestTimeout ||
		response.StatusCode == http.StatusTooManyRequests ||
		response.StatusCode >= http.StatusInternalServerError
	w.logger.Warn("webhook_delivery_rejected", "delivery_id", job.ID, "endpoint_id", job.EndpointID, "status", response.StatusCode)
	w.fail(ctx, job, message, !retryable)
}

func (w *Worker) fail(ctx context.Context, job DeliveryJob, message string, permanent bool) {
	if ctx.Err() != nil {
		return
	}
	final := permanent || job.Attempts >= MaxAttempts
	nextAttempt := w.now().UTC()
	if !final {
		nextAttempt = nextAttempt.Add(RetryDelay(job.Attempts))
	}
	if len(message) > maxLastErrorLength {
		message = message[:maxLastErrorLength]
	}
	if err := w.store.FailDelivery(ctx, job.ID, job.ClaimToken, nextAttempt, message, final); err != nil {
		if errors.Is(err, ErrClaimLost) {
			w.logger.Warn("webhook_delivery_claim_lost", "delivery_id", job.ID, "endpoint_id", job.EndpointID)
			return
		}
		w.logger.Error("webhook_fail_record_failed", "delivery_id", job.ID, "endpoint_id", job.EndpointID)
		return
	}
	if w.metrics != nil {
		if final {
			w.metrics.DeliveryFailed(job.EventType)
		} else {
			w.metrics.DeliveryRetry(job.EventType)
		}
	}
}

func (w *Worker) observeWorkerCounts() {
	if w.metrics == nil {
		return
	}
	w.metrics.WorkerInFlight(w.inFlight.Load())
	w.metrics.WorkerOutstanding(w.outstanding.Load())
}

type idleConnectionCloser interface {
	CloseIdleConnections()
}

func (w *Worker) closeIdleConnections() {
	if closer, ok := w.client.(idleConnectionCloser); ok {
		closer.CloseIdleConnections()
	}
}
