package pricing

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func boundedClient() *http.Client {
	return &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return fmt.Errorf("redirect_limit")
		}
		if req.URL.Scheme != "https" || req.URL.User != nil || len(via) == 0 || !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			return fmt.Errorf("redirect_outside_source_host")
		}
		return nil
	}}
}

// fetchDocument GETs one published document of the expected media type.
func fetchDocument(ctx context.Context, client *http.Client, source, mediaType string) ([]byte, string, error) {
	u, err := url.Parse(source)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, "", fmt.Errorf("source_url_invalid")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return nil, "", fmt.Errorf("request_create_failed")
	}
	req.Header.Set("Accept", mediaType)
	req.Header.Set("User-Agent", "Gormlin-PricingObserver/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("source_fetch_failed: %s", safeNetCause(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("source_http_status_%d", resp.StatusCode)
	}
	if ct := strings.ToLower(resp.Header.Get("Content-Type")); ct != "" && !strings.Contains(ct, mediaType) {
		return nil, "", fmt.Errorf("source_content_type_unexpected")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSourceBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("source_read_failed")
	}
	if len(body) > maxSourceBytes {
		return nil, "", fmt.Errorf("source_body_exceeds_limit")
	}
	sum := sha256.Sum256(body)
	return body, fmt.Sprintf("%x", sum[:]), nil
}

func safeNetCause(err error) string {
	text := strings.ToLower(err.Error())
	switch {
	case strings.Contains(text, "timeout"):
		return "timeout"
	case strings.Contains(text, "certificate"):
		return "tls_validation_failed"
	case strings.Contains(text, "redirect_outside_source_host"):
		return "redirect_outside_source_host"
	case strings.Contains(text, "redirect_limit"):
		return "redirect_limit"
	default:
		return "transport_error"
	}
}
