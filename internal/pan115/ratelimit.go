package pan115

import (
	"context"
	"sync"
	"time"
)

const (
	bucketDownURL = "downurl"
	bucketFiles   = "files"
	bucketGetInfo = "get_info"
)

// IsRateLimitError reports whether err indicates 115 request throttling
// (HTTP 405/429/503 or API 770004/770001/990001).
func IsRateLimitError(err error) bool {
	return isRateLimitError(err)
}

// rateLimiter enforces both steady-state token-bucket pacing and a shared
// cooldown gate after upstream rate-limit errors (e.g. 115 API 770004).
type rateLimiter struct {
	mu            sync.Mutex
	interval      time.Duration
	burst         float64
	tokens        float64
	lastRefill    time.Time
	blockedUntil  time.Time
	consecutiveRL int
}

func newRateLimiter(interval time.Duration, burst int) *rateLimiter {
	if burst < 1 {
		burst = 1
	}
	return &rateLimiter{
		interval:   interval,
		burst:      float64(burst),
		tokens:     float64(burst),
		lastRefill: time.Now(),
	}
}

func (l *rateLimiter) Wait(ctx context.Context) error {
	if l == nil {
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		l.mu.Lock()
		now := time.Now()
		if !l.blockedUntil.IsZero() && now.Before(l.blockedUntil) {
			wait := l.blockedUntil.Sub(now)
			l.mu.Unlock()
			if err := sleepCtx(ctx, wait); err != nil {
				return err
			}
			continue
		}
		if l.interval > 0 {
			if elapsed := now.Sub(l.lastRefill); elapsed > 0 {
				l.tokens += float64(elapsed) / float64(l.interval)
				if l.tokens > l.burst {
					l.tokens = l.burst
				}
				l.lastRefill = now
			}
			if l.tokens >= 1 {
				l.tokens -= 1
				l.mu.Unlock()
				return nil
			}
			need := (1 - l.tokens) * float64(l.interval)
			wait := time.Duration(need)
			if wait < time.Millisecond {
				wait = time.Millisecond
			}
			l.mu.Unlock()
			if err := sleepCtx(ctx, wait); err != nil {
				return err
			}
			continue
		}
		l.mu.Unlock()
		return nil
	}
}

func (l *rateLimiter) RecordSuccess() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.consecutiveRL = 0
	l.mu.Unlock()
}

func (l *rateLimiter) RecordRateLimit(backoff time.Duration) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.consecutiveRL++
	if backoff > 0 {
		until := time.Now().Add(backoff)
		if until.After(l.blockedUntil) {
			l.blockedUntil = until
		}
	}
	// Drain burst tokens so callers resume smoothly after cooldown expires.
	l.tokens = 0
	l.lastRefill = time.Now()
	l.mu.Unlock()
}

var (
	sharedLimitersMu sync.Mutex
	sharedLimiters   = make(map[string]*rateLimiter)
)

func bucketConfig(authMode, bucket string) (time.Duration, int) {
	isOpen := authMode == "open"
	switch bucket {
	case bucketDownURL:
		if isOpen {
			// Live test showed ~36 downurl calls in 10.5s triggered 115 API 770004.
			// Pace at ~0.8 QPS (<=48/min) with burst=2 so single playback clicks stay instant.
			return 1250 * time.Millisecond, 2
		}
		return 600 * time.Millisecond, 2
	case bucketFiles:
		if isOpen {
			return 600 * time.Millisecond, 2
		}
		return 400 * time.Millisecond, 3
	case bucketGetInfo:
		if isOpen {
			return 500 * time.Millisecond, 2
		}
		return 250 * time.Millisecond, 3
	default:
		if isOpen {
			return 600 * time.Millisecond, 2
		}
		return 350 * time.Millisecond, 3
	}
}

func sharedRateLimiter(authMode, bucket string) *rateLimiter {
	mode := "cookie"
	if authMode == "open" {
		mode = "open"
	}
	key := mode + ":" + bucket
	sharedLimitersMu.Lock()
	defer sharedLimitersMu.Unlock()
	if l, ok := sharedLimiters[key]; ok {
		return l
	}
	interval, burst := bucketConfig(mode, bucket)
	l := newRateLimiter(interval, burst)
	sharedLimiters[key] = l
	return l
}

func (c *Client) rateLimiterFor(bucket string) *rateLimiter {
	if !c.isLive115Endpoint() {
		return nil
	}
	return sharedRateLimiter(c.authMode, bucket)
}

func withRateLimitRetry[T any](
	ctx context.Context,
	lim *rateLimiter,
	backoffs []time.Duration,
	isRetryable func(error) bool,
	fn func() (T, error),
) (T, error) {
	var zero T
	var lastErr error
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		if err := lim.Wait(ctx); err != nil {
			return zero, err
		}
		val, err := fn()
		if err == nil {
			lim.RecordSuccess()
			return val, nil
		}
		lastErr = err
		if !isRateLimitError(err) {
			return zero, err
		}
		var backoff time.Duration
		if attempt < len(backoffs) {
			backoff = backoffs[attempt]
		} else if len(backoffs) > 0 {
			backoff = backoffs[len(backoffs)-1]
		}
		lim.RecordRateLimit(backoff)
		if isRetryable != nil && !isRetryable(err) {
			return zero, err
		}
		if attempt < len(backoffs) && lim == nil {
			if serr := sleepCtx(ctx, backoff); serr != nil {
				return zero, serr
			}
		}
	}
	return zero, lastErr
}
