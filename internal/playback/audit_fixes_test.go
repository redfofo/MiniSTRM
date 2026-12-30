package playback

import (
	"net/http/httptest"
	"testing"
)

func TestBuildContextParsesXFFRightToLeft(t *testing.T) {
	req := httptest.NewRequest("GET", "/redirect/p/abc/demo.mkv", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	// Leftmost is attacker-spoofed; middle is real client; rightmost is trusted proxy.
	req.Header.Set("X-Forwarded-For", "1.2.3.4, 203.0.113.42, 10.0.0.2")
	pctx := BuildContext(req, "10.0.0.0/8", "TestUA")
	if pctx.Identity.ClientIP != "203.0.113.42" {
		t.Fatalf("expected rightmost untrusted IP 203.0.113.42, got %q", pctx.Identity.ClientIP)
	}
}
