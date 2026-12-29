package pan115

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func TestIsRateLimitError(t *testing.T) {
	yes := []error{
		&APIError{Code: 770004, Message: "已达到当前访问上限，请稍后再试"},
		&APIError{Code: 770001, Message: "rate limit"},
		&APIError{Code: 990001, Message: "too frequent"},
		&HTTPError{Code: http.StatusMethodNotAllowed, Message: "405"},
		&HTTPError{Code: http.StatusTooManyRequests, Message: "429"},
		&HTTPError{Code: http.StatusServiceUnavailable, Message: "503"},
	}
	for _, err := range yes {
		if !IsRateLimitError(err) {
			t.Fatalf("expected IsRateLimitError(%v) = true", err)
		}
	}
	no := []error{
		nil,
		&HTTPError{Code: http.StatusForbidden, Message: "403"},
		&HTTPError{Code: http.StatusNotFound, Message: "404"},
		&APIError{Code: 99, Message: "please login"},
		errors.New("network timeout"),
	}
	for _, err := range no {
		if IsRateLimitError(err) {
			t.Fatalf("expected IsRateLimitError(%v) = false", err)
		}
	}
}

func TestRateLimiterBurstAndPacing(t *testing.T) {
	ctx := context.Background()
	lim := newRateLimiter(60*time.Millisecond, 2)

	start := time.Now()
	if err := lim.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := lim.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d >= 40*time.Millisecond {
		t.Fatalf("expected burst calls to be immediate, took %v", d)
	}

	thirdStart := time.Now()
	if err := lim.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(thirdStart); d < 40*time.Millisecond {
		t.Fatalf("expected 3rd call to wait for refill, took only %v", d)
	}
}

func TestRateLimiterCooldownAndRetry(t *testing.T) {
	ctx := context.Background()
	lim := newRateLimiter(10*time.Millisecond, 2)

	var attempts atomic.Int32
	start := time.Now()
	got, err := withRateLimitRetry(ctx, lim, []time.Duration{50 * time.Millisecond, 50 * time.Millisecond}, IsRateLimitError, func() (string, error) {
		if attempts.Add(1) < 2 {
			return "", &APIError{Code: 770004, Message: "limit"}
		}
		return "ok", nil
	})
	if err != nil {
		t.Fatalf("expected retry to succeed, got %v", err)
	}
	if got != "ok" || attempts.Load() != 2 {
		t.Fatalf("unexpected result=%q attempts=%d", got, attempts.Load())
	}
	if d := time.Since(start); d < 45*time.Millisecond {
		t.Fatalf("expected shared cooldown backoff before retry, took %v", d)
	}
	if lim.consecutiveRL != 0 {
		t.Fatalf("expected consecutiveRL reset to 0 after success, got %d", lim.consecutiveRL)
	}
}

func TestRateLimiterWaitRespectsContext(t *testing.T) {
	lim := newRateLimiter(10*time.Millisecond, 1)
	lim.RecordRateLimit(5 * time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := lim.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
}

func TestOpenAPIBucketConfigIsConservative(t *testing.T) {
	downInterval, downBurst := bucketConfig("open", bucketDownURL)
	if downInterval < time.Second || downBurst < 1 || downBurst > 2 {
		t.Fatalf("unexpected open downurl config: interval=%v burst=%d", downInterval, downBurst)
	}
	filesInterval, _ := bucketConfig("open", bucketFiles)
	infoInterval, _ := bucketConfig("open", bucketGetInfo)
	if filesInterval < 500*time.Millisecond || infoInterval < 400*time.Millisecond {
		t.Fatalf("unexpected open scan config: files=%v get_info=%v", filesInterval, infoInterval)
	}
}
