package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"net/http"
	"strings"
	"time"
)

const defaultHealthcheckURL = "http://127.0.0.1:8080/readyz"

func loadHealthcheckURL(getenv func(string) string) string {
	if value := strings.TrimSpace(getenv("ATLAS_HEALTHCHECK_URL")); value != "" {
		return value
	}
	return defaultHealthcheckURL
}

func runHealthcheck(args []string, getenv func(string) string, client *http.Client) error {
	flags := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	url := flags.String("url", loadHealthcheckURL(getenv), "health endpoint URL")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}

	target := strings.TrimSpace(*url)
	if target == "" {
		return errors.New("healthcheck URL is required")
	}
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
	if err != nil {
		return errors.New("healthcheck URL is invalid")
	}
	response, err := client.Do(request)
	if err != nil {
		return errors.New("healthcheck request failed")
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return errors.New("healthcheck returned an unhealthy status")
	}
	return nil
}

func healthcheckClient() *http.Client {
	return &http.Client{Timeout: 2500 * time.Millisecond}
}
