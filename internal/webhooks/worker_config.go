package webhooks

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	DefaultWorkerPollInterval    = time.Second
	DefaultWorkerShutdownTimeout = 10 * time.Second
	DefaultWorkerLeaseDuration   = 5 * time.Minute

	minWorkerPollInterval    = 100 * time.Millisecond
	maxWorkerPollInterval    = time.Minute
	minWorkerShutdownTimeout = time.Second
	maxWorkerShutdownTimeout = 5 * time.Minute
	minWorkerLeaseDuration   = 30 * time.Second
	maxWorkerLeaseDuration   = time.Hour
)

var ErrWorkerConfig = errors.New("webhook worker configuration is invalid")

type WorkerConfigError struct {
	message string
}

func (e WorkerConfigError) Error() string { return e.message }

func (e WorkerConfigError) Unwrap() error { return ErrWorkerConfig }

func IsWorkerConfigError(err error) bool {
	return errors.Is(err, ErrWorkerConfig)
}

type WorkerConfig struct {
	PollInterval    time.Duration
	ShutdownTimeout time.Duration
	LeaseDuration   time.Duration
}

func DefaultWorkerConfig() WorkerConfig {
	return WorkerConfig{
		PollInterval:    DefaultWorkerPollInterval,
		ShutdownTimeout: DefaultWorkerShutdownTimeout,
		LeaseDuration:   DefaultWorkerLeaseDuration,
	}
}

func LoadWorkerConfig(getenv func(string) string) (WorkerConfig, error) {
	config := DefaultWorkerConfig()
	var err error
	if config.PollInterval, err = workerDurationSetting(getenv, "ATLAS_WEBHOOK_POLL_INTERVAL", config.PollInterval, minWorkerPollInterval, maxWorkerPollInterval); err != nil {
		return WorkerConfig{}, err
	}
	if config.ShutdownTimeout, err = workerDurationSetting(getenv, "ATLAS_WEBHOOK_SHUTDOWN_TIMEOUT", config.ShutdownTimeout, minWorkerShutdownTimeout, maxWorkerShutdownTimeout); err != nil {
		return WorkerConfig{}, err
	}
	if config.LeaseDuration, err = workerDurationSetting(getenv, "ATLAS_WEBHOOK_LEASE_DURATION", config.LeaseDuration, minWorkerLeaseDuration, maxWorkerLeaseDuration); err != nil {
		return WorkerConfig{}, err
	}
	if err := config.Validate(); err != nil {
		return WorkerConfig{}, err
	}
	return config, nil
}

func (c WorkerConfig) Validate() error {
	if c.PollInterval < minWorkerPollInterval || c.PollInterval > maxWorkerPollInterval {
		return workerConfigError("ATLAS_WEBHOOK_POLL_INTERVAL must be a duration between 100ms and 1m")
	}
	if c.ShutdownTimeout < minWorkerShutdownTimeout || c.ShutdownTimeout > maxWorkerShutdownTimeout {
		return workerConfigError("ATLAS_WEBHOOK_SHUTDOWN_TIMEOUT must be a duration between 1s and 5m")
	}
	if c.LeaseDuration < minWorkerLeaseDuration || c.LeaseDuration > maxWorkerLeaseDuration {
		return workerConfigError("ATLAS_WEBHOOK_LEASE_DURATION must be a duration between 30s and 1h")
	}
	if c.LeaseDuration < c.ShutdownTimeout {
		return workerConfigError("ATLAS_WEBHOOK_LEASE_DURATION must not be shorter than ATLAS_WEBHOOK_SHUTDOWN_TIMEOUT")
	}
	return nil
}

func workerDurationSetting(getenv func(string) string, key string, fallback, minimum, maximum time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value < minimum || value > maximum {
		return 0, workerConfigError(fmt.Sprintf("%s must be a duration between %s and %s", key, minimum, maximum))
	}
	return value, nil
}

func workerConfigError(message string) error {
	return WorkerConfigError{message: fmt.Sprintf("%s: %s", ErrWorkerConfig, message)}
}
