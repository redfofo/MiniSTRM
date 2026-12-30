package pan115

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLifeEventsFiltersIgnoredBeforeDedup(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": true,
			"data": map[string]any{
				"count": 2,
				"list": []any{
					// Newer ignored event (browse_video = 8) for f1
					map[string]any{"id": "20", "file_id": "f1", "type": 8, "update_time": 200},
					// Older real upload_file event (1) for f1 — must NOT be dropped!
					map[string]any{"id": "19", "file_id": "f1", "type": 1, "update_time": 199},
				},
			},
		})
	}))
	defer srv.Close()

	cli := NewClient("UID=1_A_1", WithEndpoints(Endpoints{WebAPI: srv.URL}))
	events, err := cli.LifeEvents(context.Background(), 0, -1, 0)
	if err != nil {
		t.Fatalf("LifeEvents: %v", err)
	}
	if len(events) != 1 || events[0].ID != 19 || events[0].FileID != "f1" {
		t.Fatalf("expected upload_file event id=19 preserved, got %+v", events)
	}
}
