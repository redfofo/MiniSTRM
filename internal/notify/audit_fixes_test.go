package notify

import (
	"strings"
	"testing"
)

func TestTruncateUTF16ClosesHTMLTagsCleanly(t *testing.T) {
	in := "<b>标题</b>\n<code>" + strings.Repeat("a", 50) + "&amp;tail</code>"
	got := truncateUTF16(in, 30)
	if !strings.HasSuffix(got, "</code>") {
		t.Fatalf("expected unclosed <code> tag to be closed, got %q", got)
	}
	if strings.Contains(got, "&am…") {
		t.Fatalf("entity must not be sliced mid-token, got %q", got)
	}
	if utf16Len(got) > 30 {
		t.Fatalf("expected len <= 30, got %d (%q)", utf16Len(got), got)
	}
}
