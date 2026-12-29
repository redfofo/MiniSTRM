package pan115

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

const transientDownloadRetryDelay = 300 * time.Millisecond

// DownloadLink resolves a direct CDN URL and required request headers for pickCode.
// It applies shared per-mode rate limiting, retries once on transient transport errors,
// and backs off on 115 throttling errors (HTTP 405/429/503, API 770004).
func (c *Client) DownloadLink(ctx context.Context, pickCode, userAgent string) (DownloadLink, error) {
	link, err := c.downloadLinkWithRetry(ctx, pickCode, userAgent)
	if err != nil && c.shouldFallback(ctx) {
		if isRateLimitError(err) && c.isLive115Endpoint() {
			if serr := sleepCtx(ctx, time.Second); serr != nil {
				return DownloadLink{}, serr
			}
		}
		fbLink, fbErr := c.fallback.downloadLinkWithRetry(ctx, pickCode, userAgent)
		if fbErr == nil {
			return fbLink, nil
		}
		primaryMode := "cookie"
		if c.authMode == "open" {
			primaryMode = "open"
		}
		fallbackMode := "cookie"
		if c.fallback.authMode == "open" {
			fallbackMode = "open"
		}
		return DownloadLink{}, fmt.Errorf("primary(%s): %w; fallback(%s): %v", primaryMode, err, fallbackMode, fbErr)
	}
	return link, err
}

func (c *Client) downloadLinkWithRetry(ctx context.Context, pickCode, userAgent string) (DownloadLink, error) {
	var backoffs []time.Duration
	if c.isLive115Endpoint() {
		backoffs = []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second}
	}
	link, err := withRateLimitRetry(ctx, c.rateLimiterFor(bucketDownURL), backoffs, isRateLimitError, func() (DownloadLink, error) {
		return c.downloadLinkOnce(ctx, pickCode, userAgent)
	})
	if err != nil && ctx.Err() == nil && isTransientDownloadError(err) {
		if c.isLive115Endpoint() {
			if serr := sleepCtx(ctx, transientDownloadRetryDelay); serr != nil {
				return DownloadLink{}, err
			}
		}
		lim := c.rateLimiterFor(bucketDownURL)
		if werr := lim.Wait(ctx); werr != nil {
			return DownloadLink{}, err
		}
		rlink, rerr := c.downloadLinkOnce(ctx, pickCode, userAgent)
		if rerr == nil {
			lim.RecordSuccess()
			return rlink, nil
		}
		return DownloadLink{}, rerr
	}
	return link, err
}

func isTransientDownloadError(err error) bool {
	if err == nil || isRateLimitError(err) {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNABORTED) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.Code {
		case http.StatusBadGateway, http.StatusGatewayTimeout, http.StatusInternalServerError:
			return true
		}
	}
	return false
}

func (c *Client) downloadLinkOnce(ctx context.Context, pickCode, userAgent string) (DownloadLink, error) {
	if pickCode == "" {
		return DownloadLink{}, fmt.Errorf("pick_code is empty")
	}
	headers := map[string]string{
		// Always forward the exact caller User-Agent (even when empty) so 115's signature matches
		// the client that follows the 302 redirect (e.g. Emby's internal HttpClient sends empty UA).
		"User-Agent": userAgent,
	}
	form := url.Values{}
	endpoint := c.endpoints.ProAPI + "/app/chrome/downurl"
	if c.authMode == "open" {
		endpoint = c.endpoints.ProAPI + "/open/ufile/downurl"
		form.Set("pick_code", pickCode)
	} else {
		form.Set("pickcode", pickCode)
	}
	raw, err := c.doJSON(ctx, http.MethodPost, endpoint, form, headers)
	if err != nil {
		return DownloadLink{}, err
	}
	if err := CheckResponse(raw); err != nil {
		return DownloadLink{}, err
	}
	link := findDownloadLink(raw)
	if link == nil || link.URL == "" {
		return DownloadLink{}, fmt.Errorf("115 returned no download url for pickcode=%s", pickCode)
	}
	if link.Headers == nil {
		link.Headers = map[string]string{}
	}
	if userAgent != "" && link.Headers["User-Agent"] == "" {
		link.Headers["User-Agent"] = userAgent
	}
	return *link, nil
}

func findDownloadLink(v any) *DownloadLink {
	switch x := v.(type) {
	case map[string]any:
		if u := asString(x["url"]); strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
			hdrs := map[string]string{}
			if hm := asMap(x["headers"]); hm != nil {
				for k, hv := range hm {
					if s := asString(hv); s != "" {
						hdrs[k] = s
					}
				}
			}
			return &DownloadLink{URL: u, Headers: hdrs}
		}
		// Nested url object: {"url": {"url": "https://..."}, ...}
		if nested := asMap(x["url"]); nested != nil {
			if link := findDownloadLink(nested); link != nil {
				if hm := asMap(x["headers"]); hm != nil && len(link.Headers) == 0 {
					for k, hv := range hm {
						if s := asString(hv); s != "" {
							link.Headers[k] = s
						}
					}
				}
				return link
			}
		}
		for _, child := range x {
			if link := findDownloadLink(child); link != nil {
				return link
			}
		}
	case []any:
		for _, child := range x {
			if link := findDownloadLink(child); link != nil {
				return link
			}
		}
	}
	return nil
}

// readRangeSHA1 downloads the requested inclusive byte range ("start-end") and returns its uppercase SHA1.
func (c *Client) readRangeSHA1(ctx context.Context, pickCode, signCheck string) (string, error) {
	parts := strings.Split(signCheck, "-")
	if len(parts) != 2 {
		return "", fmt.Errorf("invalid sign_check range: %q", signCheck)
	}
	link, err := c.DownloadLink(ctx, pickCode, c.userAgent)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link.URL, nil)
	if err != nil {
		return "", err
	}
	for k, v := range link.Headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%s-%s", strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])))
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		return "", &HTTPError{Code: resp.StatusCode, Message: "range read failed"}
	}
	h := sha1.New()
	if _, err := io.Copy(h, resp.Body); err != nil {
		return "", err
	}
	return strings.ToUpper(hex.EncodeToString(h.Sum(nil))), nil
}
