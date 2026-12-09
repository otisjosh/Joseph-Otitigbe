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
	"time"
)

const (
	defaultPollInterval = time.Second
	defaultBatchSize    = 10
	maxResponseBody     = 64 << 10
	maxLastErrorLength  = 1000
)

type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

type Worker struct {
	store        Store
	client       HTTPDoer
	logger       *slog.Logger
	pollInterval time.Duration
	batchSize    int
	now          func() time.Time
}

func NewWorker(store Store, logger *slog.Logger, client HTTPDoer) *Worker {
	if logger == nil {
		logger = slog.Default()
	}
	if client == nil {
		client = NewSafeClient(10 * time.Second)
	}
	return &Worker{
		store:        store,
		client:       client,
		logger:       logger,
		pollInterval: defaultPollInterval,
		batchSize:    defaultBatchSize,
		now:          time.Now,
	}
}

func (w *Worker) Run(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			w.drain(ctx)
			timer.Reset(w.pollInterval)
		}
	}
}

func (w *Worker) drain(ctx context.Context) {
	for {
		jobs, err := w.store.ClaimDeliveries(ctx, w.batchSize)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			w.logger.Error("webhook_claim_failed")
			return
		}
		if len(jobs) == 0 {
			return
		}
		for _, job := range jobs {
			if ctx.Err() != nil {
				return
			}
			w.deliver(ctx, job)
		}
	}
}

func (w *Worker) deliver(ctx context.Context, job DeliveryJob) {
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
		if err := w.store.CompleteDelivery(ctx, job.ID); err != nil {
			w.logger.Error("webhook_complete_failed", "delivery_id", job.ID, "endpoint_id", job.EndpointID)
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
	if err := w.store.FailDelivery(ctx, job.ID, nextAttempt, message, final); err != nil {
		w.logger.Error("webhook_fail_record_failed", "delivery_id", job.ID, "endpoint_id", job.EndpointID)
	}
}
