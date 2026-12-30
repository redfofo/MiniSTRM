package pan115

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// LifeEvents fetches incremental 115 life behavior events newer than (fromID, fromTime).
// Tries web first, falls back to android on HTTP 405
// before any event has been yielded, filters ignored browse/star events, and keeps only
// the latest event per file_id.
func (c *Client) LifeEvents(ctx context.Context, fromID int64, fromTime int64, cooldown time.Duration) ([]LifeEvent, error) {
	if c.authMode == "open" && c.fallback != nil && c.fallback.authMode != "open" {
		return c.fallback.LifeEvents(ctx, fromID, fromTime, cooldown)
	}
	if fromID > 0 && fromTime == 0 {
		fromTime = -1
	}
	apps := []string{"web", "android"}
	for i, app := range apps {
		events, err := c.fetchLifeEventsForApp(ctx, app, fromID, fromTime, cooldown)
		if err != nil {
			var httpErr *HTTPError
			if i == 0 && errors.As(err, &httpErr) && httpErr.Code == http.StatusMethodNotAllowed {
				continue
			}
			return nil, err
		}
		return events, nil
	}
	return nil, fmt.Errorf("115 life events exhausted fallback apps")
}

func (c *Client) fetchLifeEventsForApp(ctx context.Context, app string, fromID int64, fromTime int64, cooldown time.Duration) ([]LifeEvent, error) {
	endpoint := c.endpoints.WebAPI + "/behavior/detail"
	if app != "web" {
		endpoint = fmt.Sprintf("%s/%s/behavior/detail", c.endpoints.ProAPI, url.PathEscape(app))
	}
	const pageSize = 1000
	offset := 0
	seen := make(map[string]struct{})
	var out []LifeEvent
	var lastCall time.Time

	for {
		if cooldown > 0 && !lastCall.IsZero() {
			if wait := time.Until(lastCall.Add(cooldown)); wait > 0 {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(wait):
				}
			}
		}
		q := url.Values{}
		q.Set("limit", fmt.Sprintf("%d", pageSize))
		q.Set("offset", fmt.Sprintf("%d", offset))
		lastCall = time.Now()
		raw, err := c.doJSON(ctx, http.MethodGet, endpoint, q, nil)
		if err != nil {
			return nil, err
		}
		if err := CheckResponse(raw); err != nil {
			return nil, err
		}
		data := asMap(raw["data"])
		list := asSlice(data["list"])
		if len(list) == 0 {
			return out, nil
		}
		for _, entry := range list {
			m := asMap(entry)
			if m == nil {
				continue
			}
			ev := normalizeLifeEvent(m)
			// Stop once we pass the saved cursor watermark (115 returns newest first).
			if fromID > 0 && ev.ID > 0 && ev.ID <= fromID {
				return out, nil
			}
			if fromTime >= 0 && ev.UpdateTime > 0 && ev.UpdateTime < fromTime {
				return out, nil
			}
			if ev.FileID == "" {
				continue
			}
			if _, skip := IgnoredBehaviorTypes[ev.Type]; skip {
				continue
			}
			if _, dup := seen[ev.FileID]; dup {
				continue
			}
			seen[ev.FileID] = struct{}{}
			out = append(out, ev)
		}
		offset += len(list)
		total := int(asInt64(data["count"]))
		if total > 0 && offset >= total {
			return out, nil
		}
		if len(list) < pageSize {
			return out, nil
		}
	}
}

func normalizeLifeEvent(m map[string]any) LifeEvent {
	evType := int(asInt64(m["type"]))
	name := asString(m["event_name"])
	if name == "" {
		name = BehaviorTypeToName[evType]
	}
	return LifeEvent{
		ID:         asInt64(m["id"]),
		Type:       evType,
		EventName:  name,
		FileID:     asString(firstNonNil(m["file_id"], m["fid"])),
		PickCode:   asString(firstNonNil(m["pick_code"], m["pickcode"], m["pc"])),
		ParentID:   asString(firstNonNil(m["parent_id"], m["pid"])),
		FileName:   asString(firstNonNil(m["file_name"], m["name"])),
		SHA1:       asString(firstNonNil(m["sha1"], m["sha"])),
		UpdateTime: asInt64(firstNonNil(m["update_time"], m["utime"], m["create_time"])),
	}
}
