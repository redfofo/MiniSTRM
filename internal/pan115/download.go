package pan115

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DownloadLink resolves a direct CDN URL and required request headers for pickCode.
// It applies shared per-mode rate limiting and backs off on 115 throttling errors (HTTP 405/429/503, API 770004).
func (c *Client) DownloadLink(ctx context.Context, pickCode, userAgent string) (DownloadLink, error) {
	link, err := c.downloadLinkWithRetry(ctx, pickCode, userAgent)
	if err != nil && c.shouldFallback(ctx) {
		if isRateLimitError(err) && c.isLive115Endpoint() {
			if serr := sleepCtx(ctx, time.Second); serr != nil {
				return DownloadLink{}, serr
			}
		}
		if fbLink, fbErr := c.fallback.downloadLinkWithRetry(ctx, pickCode, userAgent); fbErr == nil {
			return fbLink, nil
		}
	}
	return link, err
}

func (c *Client) downloadLinkWithRetry(ctx context.Context, pickCode, userAgent string) (DownloadLink, error) {
	var backoffs []time.Duration
	if c.isLive115Endpoint() {
		backoffs = []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second}
	}
	return withRateLimitRetry(ctx, c.rateLimiterFor(bucketDownURL), backoffs, isRateLimitError, func() (DownloadLink, error) {
		return c.downloadLinkOnce(ctx, pickCode, userAgent)
	})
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
