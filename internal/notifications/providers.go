package notifications

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type providerError struct {
	Status     int
	RetryAfter time.Duration
}

func (e *providerError) Error() string {
	return fmt.Sprintf("notification provider returned HTTP %d", e.Status)
}
func responseError(resp *http.Response) error {
	var delay time.Duration
	if seconds, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && seconds > 0 {
		delay = time.Duration(min(seconds, 86400)) * time.Second
	} else if at, err := http.ParseTime(resp.Header.Get("Retry-After")); err == nil {
		delay = time.Until(at)
	}
	if delay > 24*time.Hour {
		delay = 24 * time.Hour
	}
	return &providerError{Status: resp.StatusCode, RetryAfter: delay}
}

func telegramResponseError(resp *http.Response) error {
	const bodyLimit = 64 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, bodyLimit+1))
	var envelope struct {
		OK         *bool `json:"ok"`
		ErrorCode  int   `json:"error_code"`
		Parameters struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	decoded := err == nil && len(body) <= bodyLimit && json.Unmarshal(body, &envelope) == nil
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		failure := responseError(resp).(*providerError)
		if decoded && envelope.Parameters.RetryAfter > 0 {
			failure.RetryAfter = time.Duration(min(envelope.Parameters.RetryAfter, 86400)) * time.Second
		}
		return failure
	}
	if !decoded || envelope.OK == nil {
		return &providerError{Status: http.StatusBadGateway}
	}
	if *envelope.OK {
		return nil
	}
	status := envelope.ErrorCode
	if status < 400 || status > 599 {
		status = http.StatusBadGateway
	}
	return &providerError{Status: status, RetryAfter: time.Duration(min(max(envelope.Parameters.RetryAfter, 0), 86400)) * time.Second}
}
func sendNtfyMessage(ctx context.Context, client *http.Client, n NtfySettings, p WebhookPayload) error {
	priority := map[string]int{"info": 2, "warning": 3, "error": 4, "critical": 5}[p.Severity]
	if priority == 0 {
		priority = 3
	}
	body, err := json.Marshal(map[string]any{"topic": n.Topic, "title": "Stacklab", "message": p.Summary, "priority": priority, "click": p.DetailsURL})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(n.ServerURL, "/")+"/", bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid ntfy endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Stacklab-Notifications/2")
	if n.AccessToken != "" {
		req.Header.Set("Authorization", "Bearer "+n.AccessToken)
	}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("ntfy request failed")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8192))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return responseError(resp)
	}
	return nil
}

// Render only bounded structured context on mobile channels. Raw job errors,
// logs, repository addresses and arbitrary monitoring annotations stay local.
func safeMobilePayload(p WebhookPayload, settings Settings) WebhookPayload {
	p.Job = nil
	p.StacklabService = nil
	p.RuntimeLog = nil
	p.RuntimeHealth = nil
	p.PostUpdate = nil
	p.Backup = nil
	if settings.Policy.Privacy == "minimal" {
		p.Summary = "Stacklab needs attention. Open notification history for details."
	}
	p.Summary = boundedText(p.Summary, 1200)
	if settings.Policy.ApplicationURL != "" && p.DetailsURL != "" {
		p.DetailsURL = strings.TrimRight(settings.Policy.ApplicationURL, "/") + p.DetailsURL
	}
	return p
}
func boundedText(value string, limit int) string {
	value = strings.Map(func(r rune) rune {
		if r < 32 && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, value)
	runes := []rune(value)
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return value
}
