package observability

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultMetricsQueueRefreshInterval = 30 * time.Second
	minMetricsQueueRefreshInterval     = 5 * time.Second
	maxMetricsQueueRefreshInterval     = 10 * time.Minute
	minMetricsTokenLength              = 16
)

var ErrMetricsConfig = errors.New("metrics configuration is invalid")

// MetricsConfig controls the optional operational metrics listener. An empty
// address disables the listener entirely. A non-loopback address requires a
// bearer token so metrics cannot be exposed anonymously by accident.
type MetricsConfig struct {
	Addr                 string
	Token                string
	QueueRefreshInterval time.Duration
}

func (c MetricsConfig) Enabled() bool {
	return c.Addr != ""
}

func IsMetricsConfigError(err error) bool {
	return errors.Is(err, ErrMetricsConfig)
}

func LoadMetricsConfig(getenv func(string) string) (MetricsConfig, error) {
	config := MetricsConfig{
		Addr:                 strings.TrimSpace(getenv("ATLAS_METRICS_ADDR")),
		Token:                strings.TrimSpace(getenv("ATLAS_METRICS_TOKEN")),
		QueueRefreshInterval: DefaultMetricsQueueRefreshInterval,
	}

	rawInterval := strings.TrimSpace(getenv("ATLAS_METRICS_QUEUE_REFRESH_INTERVAL"))
	if rawInterval != "" {
		interval, err := time.ParseDuration(rawInterval)
		if err != nil || interval < minMetricsQueueRefreshInterval || interval > maxMetricsQueueRefreshInterval {
			return MetricsConfig{}, fmt.Errorf("%w: ATLAS_METRICS_QUEUE_REFRESH_INTERVAL must be a duration between %s and %s", ErrMetricsConfig, minMetricsQueueRefreshInterval, maxMetricsQueueRefreshInterval)
		}
		config.QueueRefreshInterval = interval
	}

	if config.Addr == "" {
		if config.Token != "" {
			return MetricsConfig{}, fmt.Errorf("%w: ATLAS_METRICS_TOKEN requires ATLAS_METRICS_ADDR", ErrMetricsConfig)
		}
		return config, nil
	}

	host, port, err := net.SplitHostPort(config.Addr)
	if err != nil {
		return MetricsConfig{}, fmt.Errorf("%w: ATLAS_METRICS_ADDR must be a valid host:port address", ErrMetricsConfig)
	}
	if port == "" {
		return MetricsConfig{}, fmt.Errorf("%w: ATLAS_METRICS_ADDR must include a port", ErrMetricsConfig)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return MetricsConfig{}, fmt.Errorf("%w: ATLAS_METRICS_ADDR must include a port between 1 and 65535", ErrMetricsConfig)
	}

	if config.Token != "" {
		if len(config.Token) < minMetricsTokenLength {
			return MetricsConfig{}, fmt.Errorf("%w: ATLAS_METRICS_TOKEN must be at least %d characters", ErrMetricsConfig, minMetricsTokenLength)
		}
		if strings.ContainsAny(config.Token, " \t\r\n") {
			return MetricsConfig{}, fmt.Errorf("%w: ATLAS_METRICS_TOKEN must not contain whitespace", ErrMetricsConfig)
		}
	}
	if !isLoopbackMetricsHost(host) && config.Token == "" {
		return MetricsConfig{}, fmt.Errorf("%w: ATLAS_METRICS_TOKEN is required when ATLAS_METRICS_ADDR is not loopback", ErrMetricsConfig)
	}

	return config, nil
}

func isLoopbackMetricsHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
