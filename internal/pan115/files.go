package pan115

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// NormalizeFile converts a raw 115 item dictionary into PanFile.
func NormalizeFile(raw map[string]any, fallbackParentID string) PanFile {
	fid := asString(firstNonNil(raw["fid"], raw["cid"], raw["file_id"], raw["id"]))
	pid := asString(firstNonNil(raw["pid"], raw["parent_id"], fallbackParentID))
	// In 115 webapi /files responses: folders have no "fid" (their id is in "cid").
	// In 115 Open API /open/ufile/files responses: both files and folders have "fid",
	// and folder vs file is signaled by "fc" ("0" = folder, "1" = file) or "file_category".
	isDir := false
	hasFid := asString(firstNonNil(raw["fid"], raw["file_id"])) != ""
	if !hasFid && asString(raw["cid"]) != "" {
		isDir = true
	} else if fc, ok := raw["fc"]; ok && fc != nil {
		isDir = asString(fc) == "0"
	} else if d, ok := asBool(raw["is_dir"]); ok {
		isDir = d
	} else if fc, ok := raw["file_category"]; ok && fc != nil {
		isDir = asString(fc) == "0"
	} else if asString(raw["ico"]) == "" && asString(raw["sha"]) == "" && asString(raw["sha1"]) == "" {
		if asInt64(firstNonNil(raw["s"], raw["size"], raw["fs"], raw["file_size"])) == 0 && !hasFid {
			isDir = true
		}
	}
	name := asString(firstNonNil(raw["n"], raw["file_name"], raw["name"], raw["fn"]))
	pickCode := asString(firstNonNil(raw["pc"], raw["pick_code"], raw["pickcode"]))
	size := asInt64(firstNonNil(raw["s"], raw["size_byte"], raw["file_size"], raw["fs"], raw["size"]))
	if size == 0 {
		size = asInt64(firstNonNil(raw["size"], raw["fs"]))
	}
	sha1 := strings.ToUpper(asString(firstNonNil(raw["sha"], raw["sha1"], raw["file_sha1"])))
	modified := asInt64(firstNonNil(raw["te"], raw["t"], raw["upt"], raw["modified_at"], raw["user_ptime"]))
	return PanFile{
		FileID:     fid,
		ParentID:   pid,
		Name:       name,
		IsDir:      isDir,
		PickCode:   pickCode,
		Size:       size,
		SHA1:       sha1,
		ModifiedAt: modified,
	}
}

// AccountSummary queries the 115 user profile and storage space.
func (c *Client) AccountSummary(ctx context.Context) (AccountSummary, error) {
	if c.authMode == "open" && c.fallback != nil && c.fallback.authMode != "open" {
		return c.fallback.AccountSummary(ctx)
	}
	summary := AccountSummary{UID: c.userID}
	profile, err := c.doJSON(ctx, http.MethodGet, c.endpoints.MyAPI+"/0/user/info", nil, nil)
	if err == nil {
		if data := asMap(profile["data"]); data != nil {
			if uid := asString(firstNonNil(data["user_id"], data["uid"])); uid != "" {
				summary.UID = uid
			}
			summary.Name = asString(firstNonNil(data["user_name"], data["name"], data["nick"]))
			if vip, ok := asBool(data["vip"]); ok {
				summary.IsVIP = vip
			}
		}
	}
	space, err := c.doJSON(ctx, http.MethodGet, c.endpoints.WebAPI+"/files/index_info", nil, nil)
	if err == nil {
		if data := asMap(space["data"]); data != nil {
			if si := asMap(data["space_info"]); si != nil {
				summary.SpaceTotal = asInt64(asMap(si["all_total"])["size"])
				summary.SpaceUsed = asInt64(asMap(si["all_use"])["size"])
				summary.SpaceFree = asInt64(asMap(si["all_remain"])["size"])
			}
		}
	}
	if summary.UID == "" && err != nil {
		return summary, err
	}
	return summary, nil
}

// CheckAuth probes whether this client's single credential (Cookie or Open API) is currently valid.
// It intentionally does not invoke fallback clients so each credential can be verified independently.
func (c *Client) CheckAuth(ctx context.Context) error {
	if c == nil {
		return errors.New("115 client not configured")
	}
	_, _, err := c.listFolderOnce(ctx, "0", 0, 1)
	return err
}

// IsAuthError reports whether err indicates an invalid, expired, or revoked 115 credential
// rather than a transient network issue or rate limit.
func IsAuthError(err error) bool {
	if err == nil || isRateLimitError(err) {
		return false
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.Code == http.StatusUnauthorized || httpErr.Code == http.StatusForbidden
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		if apiErr.Code == 99 || apiErr.Code == 990009 {
			return true
		}
		if apiErr.Code >= 40140100 && apiErr.Code <= 40140199 {
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	for _, kw := range []string{"重新登录", "未登录", "请登录", "已失效", "已过期", "token", "unauthorized", "invalid_grant", "cookie"} {
		if strings.Contains(msg, kw) {
			return true
		}
	}
	return false
}

// isRateLimitError reports whether err indicates 115 request throttling (HTTP 405/429/503 or API 770004).
func isRateLimitError(err error) bool {
	if err == nil {
		return false
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.Code == http.StatusMethodNotAllowed ||
			httpErr.Code == http.StatusTooManyRequests ||
			httpErr.Code == http.StatusServiceUnavailable
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Code == 770004 || apiErr.Code == 770001 || apiErr.Code == 990001
	}
	return false
}

func (c *Client) isLive115Endpoint() bool {
	return strings.Contains(c.endpoints.WebAPI, ".115.com") || strings.Contains(c.endpoints.ProAPI, ".115.com")
}

func (c *Client) listCooldown() time.Duration {
	if !c.isLive115Endpoint() {
		return 0
	}
	if c.authMode == "open" {
		return 450 * time.Millisecond
	}
	return 300 * time.Millisecond
}

func (c *Client) getInfoCooldown() time.Duration {
	if !c.isLive115Endpoint() {
		return 0
	}
	if c.authMode == "open" {
		return 250 * time.Millisecond
	}
	return 150 * time.Millisecond
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ListFolder fetches one page of direct children inside folderID.
// Retries transient 115 rate limits (HTTP 405/429, API 770004) with backoff.
func (c *Client) ListFolder(ctx context.Context, folderID string, offset, limit int) ([]PanFile, int, error) {
	items, total, err := c.listFolderWithRetry(ctx, folderID, offset, limit)
	if err != nil && c.shouldFallback(ctx) {
		if isRateLimitError(err) && c.isLive115Endpoint() {
			if serr := sleepCtx(ctx, time.Second); serr != nil {
				return nil, 0, serr
			}
		}
		if fbItems, fbTotal, fbErr := c.fallback.listFolderWithRetry(ctx, folderID, offset, limit); fbErr == nil {
			return fbItems, fbTotal, nil
		}
	}
	return items, total, err
}

func (c *Client) listFolderWithRetry(ctx context.Context, folderID string, offset, limit int) ([]PanFile, int, error) {
	var backoffs []time.Duration
	if c.isLive115Endpoint() {
		backoffs = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 12 * time.Second}
	}
	var lastErr error
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		if attempt > 0 {
			if err := sleepCtx(ctx, backoffs[attempt-1]); err != nil {
				return nil, 0, err
			}
		}
		items, total, err := c.listFolderOnce(ctx, folderID, offset, limit)
		if err == nil {
			return items, total, nil
		}
		lastErr = err
		if !isRateLimitError(err) {
			return nil, 0, err
		}
	}
	return nil, 0, lastErr
}

func (c *Client) listFolderOnce(ctx context.Context, folderID string, offset, limit int) ([]PanFile, int, error) {
	if limit <= 0 || limit > 1150 {
		limit = 1000
	}
	q := url.Values{}
	q.Set("aid", "1")
	q.Set("cid", folderID)
	q.Set("o", "user_ptime")
	q.Set("asc", "0")
	q.Set("offset", fmt.Sprintf("%d", offset))
	q.Set("limit", fmt.Sprintf("%d", limit))
	q.Set("show_dir", "1")
	q.Set("natsort", "1")
	q.Set("format", "json")
	endpoint := c.endpoints.WebAPI + "/files"
	if c.authMode == "open" {
		endpoint = c.endpoints.ProAPI + "/open/ufile/files"
	}
	raw, err := c.doJSON(ctx, http.MethodGet, endpoint, q, nil)
	if err != nil {
		return nil, 0, err
	}
	if err := CheckResponse(raw); err != nil {
		return nil, 0, err
	}
	total := int(asInt64(raw["count"]))
	list := asSlice(raw["data"])
	items := make([]PanFile, 0, len(list))
	for _, entry := range list {
		m := asMap(entry)
		if m == nil {
			continue
		}
		items = append(items, NormalizeFile(m, folderID))
	}
	if total == 0 {
		total = len(items)
	}
	return items, total, nil
}

// ListFilesFlat fetches one page of all nested non-directory files under folderID (cur=0, show_dir=0).
// Retries transient 115 rate limits (HTTP 405/429/503, API 770004) with backoff.
func (c *Client) ListFilesFlat(ctx context.Context, folderID string, offset, limit int) ([]PanFile, int, error) {
	items, total, err := c.listFilesFlatWithRetry(ctx, folderID, offset, limit)
	if err != nil && c.shouldFallback(ctx) {
		if isRateLimitError(err) && c.isLive115Endpoint() {
			if serr := sleepCtx(ctx, time.Second); serr != nil {
				return nil, 0, serr
			}
		}
		if fbItems, fbTotal, fbErr := c.fallback.listFilesFlatWithRetry(ctx, folderID, offset, limit); fbErr == nil {
			return fbItems, fbTotal, nil
		}
	}
	return items, total, err
}

func (c *Client) listFilesFlatWithRetry(ctx context.Context, folderID string, offset, limit int) ([]PanFile, int, error) {
	var backoffs []time.Duration
	if c.isLive115Endpoint() {
		backoffs = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 12 * time.Second}
	}
	var lastErr error
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		if attempt > 0 {
			if err := sleepCtx(ctx, backoffs[attempt-1]); err != nil {
				return nil, 0, err
			}
		}
		items, total, err := c.listFilesFlatOnce(ctx, folderID, offset, limit)
		if err == nil {
			return items, total, nil
		}
		lastErr = err
		if !isRateLimitError(err) {
			return nil, 0, err
		}
	}
	return nil, 0, lastErr
}

func (c *Client) listFilesFlatOnce(ctx context.Context, folderID string, offset, limit int) ([]PanFile, int, error) {
	if limit <= 0 || limit > 1150 {
		limit = 1150
	}
	q := url.Values{}
	q.Set("aid", "1")
	q.Set("cid", folderID)
	q.Set("cur", "0")
	q.Set("show_dir", "0")
	q.Set("offset", fmt.Sprintf("%d", offset))
	q.Set("limit", fmt.Sprintf("%d", limit))
	q.Set("o", "user_ptime")
	q.Set("asc", "0")
	q.Set("natsort", "1")
	q.Set("format", "json")
	endpoint := c.endpoints.WebAPI + "/files"
	if c.authMode == "open" {
		endpoint = c.endpoints.ProAPI + "/open/ufile/files"
	}
	raw, err := c.doJSON(ctx, http.MethodGet, endpoint, q, nil)
	if err != nil {
		return nil, 0, err
	}
	if err := CheckResponse(raw); err != nil {
		return nil, 0, err
	}
	total := int(asInt64(raw["count"]))
	list := asSlice(raw["data"])
	items := make([]PanFile, 0, len(list))
	for _, entry := range list {
		m := asMap(entry)
		if m == nil {
			continue
		}
		items = append(items, NormalizeFile(m, folderID))
	}
	if total == 0 {
		total = len(items)
	}
	return items, total, nil
}

// ListAllFolder paginates through all children of folderID.
func (c *Client) ListAllFolder(ctx context.Context, folderID string) ([]PanFile, error) {
	var all []PanFile
	offset := 0
	const pageSize = 1000
	for {
		page, total, err := c.ListFolder(ctx, folderID, offset, pageSize)
		if err != nil {
			return nil, err
		}
		all = append(all, page...)
		if len(page) == 0 || offset+len(page) >= total {
			break
		}
		offset += len(page)
	}
	return all, nil
}

// FindChild locates a single direct child by exact name inside parentID.
func (c *Client) FindChild(ctx context.Context, parentID, name string) (*PanFile, error) {
	items, err := c.ListAllFolder(ctx, parentID)
	if err != nil {
		return nil, err
	}
	for i := range items {
		if items[i].Name == name {
			return &items[i], nil
		}
	}
	return nil, nil
}

// ResolvePath walks from root "0" to an absolute 115 folder path and returns its cid.
func (c *Client) ResolvePath(ctx context.Context, absPath string) (string, error) {
	cleaned := strings.Trim(strings.ReplaceAll(absPath, "\\", "/"), "/")
	if cleaned == "" {
		return "0", nil
	}
	parentID := "0"
	for _, part := range strings.Split(cleaned, "/") {
		if part == "" || part == "." {
			continue
		}
		child, err := c.FindChild(ctx, parentID, part)
		if err != nil {
			return "", err
		}
		if child == nil || !child.IsDir {
			return "", fmt.Errorf("%w: %s", ErrNotFound, absPath)
		}
		parentID = child.FileID
	}
	return parentID, nil
}

// Mkdir creates a folder under parentID and returns the new folder cid.
func (c *Client) Mkdir(ctx context.Context, parentID, name string) (string, error) {
	cid, err := c.mkdirOnce(ctx, parentID, name)
	if err != nil && c.shouldFallback(ctx) {
		if fbCID, fbErr := c.fallback.Mkdir(ctx, parentID, name); fbErr == nil {
			return fbCID, nil
		}
	}
	return cid, err
}

func (c *Client) mkdirOnce(ctx context.Context, parentID, name string) (string, error) {
	form := url.Values{}
	endpoint := c.endpoints.WebAPI + "/files/add"
	if c.authMode == "open" {
		endpoint = c.endpoints.ProAPI + "/open/folder/add"
		form.Set("pid", parentID)
		form.Set("file_name", name)
	} else {
		form.Set("pid", parentID)
		form.Set("cname", name)
	}
	raw, err := c.doJSON(ctx, http.MethodPost, endpoint, form, nil)
	if err != nil {
		return "", err
	}
	if err := CheckResponse(raw); err != nil {
		return "", err
	}
	cid := asString(firstNonNil(raw["cid"], raw["file_id"], asMap(raw["data"])["cid"], asMap(raw["data"])["file_id"]))
	if cid == "" {
		return "", fmt.Errorf("115 mkdir returned no cid for %q", name)
	}
	return cid, nil
}

// EnsurePath creates any missing segments under rootID, using cache when provided.
func (c *Client) EnsurePath(ctx context.Context, rootID string, parts []string, cache map[string]string) (string, error) {
	current := rootID
	if current == "" {
		current = "0"
	}
	key := ""
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" || part == "." {
			continue
		}
		if key == "" {
			key = part
		} else {
			key += "/" + part
		}
		if cache != nil {
			if cached, ok := cache[key]; ok && cached != "" {
				current = cached
				continue
			}
		}
		child, err := c.FindChild(ctx, current, part)
		if err != nil {
			return "", err
		}
		if child != nil && child.IsDir {
			current = child.FileID
		} else {
			cid, err := c.Mkdir(ctx, current, part)
			if err != nil {
				// Re-check once in case a concurrent worker created the same folder.
				retry, retryErr := c.FindChild(ctx, current, part)
				if retryErr == nil && retry != nil && retry.IsDir {
					cid = retry.FileID
				} else {
					return "", err
				}
			}
			current = cid
		}
		if cache != nil {
			cache[key] = current
		}
	}
	return current, nil
}

// GetFile fetches metadata and ancestor chain for a single file or folder ID.
// Retries transient 115 rate limits (HTTP 405/429/503, API 770004) with backoff.
func (c *Client) GetFile(ctx context.Context, fileID string) (*PanFile, error) {
	item, err := c.getFileWithRetry(ctx, fileID)
	if err != nil && !errors.Is(err, ErrNotFound) && c.shouldFallback(ctx) {
		if isRateLimitError(err) && c.isLive115Endpoint() {
			if serr := sleepCtx(ctx, time.Second); serr != nil {
				return nil, serr
			}
		}
		if fbItem, fbErr := c.fallback.getFileWithRetry(ctx, fileID); fbErr == nil {
			return fbItem, nil
		}
	}
	return item, err
}

func (c *Client) getFileWithRetry(ctx context.Context, fileID string) (*PanFile, error) {
	var backoffs []time.Duration
	if c.isLive115Endpoint() {
		backoffs = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 12 * time.Second}
	}
	var lastErr error
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		if attempt > 0 {
			if err := sleepCtx(ctx, backoffs[attempt-1]); err != nil {
				return nil, err
			}
		}
		item, err := c.getFileOnce(ctx, fileID)
		if err == nil {
			return item, nil
		}
		lastErr = err
		if errors.Is(err, ErrNotFound) || !isRateLimitError(err) {
			return nil, err
		}
	}
	return nil, lastErr
}

func (c *Client) getFileOnce(ctx context.Context, fileID string) (*PanFile, error) {
	q := url.Values{}
	q.Set("file_id", fileID)
	endpoint := c.endpoints.WebAPI + "/files/get_info"
	if c.authMode == "open" {
		endpoint = c.endpoints.ProAPI + "/open/folder/get_info"
	}
	raw, err := c.doJSON(ctx, http.MethodGet, endpoint, q, nil)
	if err != nil {
		return nil, err
	}
	if err := CheckResponse(raw); err != nil {
		if apiErr, ok := err.(*APIError); ok && (apiErr.Code == 20004 || apiErr.Code == 20005 || apiErr.Code == 50001 || apiErr.Code == 50003) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	data := asMap(raw["data"])
	if data == nil {
		// Some 115 endpoints return array under data.
		if list := asSlice(raw["data"]); len(list) > 0 {
			data = asMap(list[0])
		}
	}
	if data == nil {
		return nil, ErrNotFound
	}
	item := NormalizeFile(data, "")
	if item.FileID == "" {
		item.FileID = fileID
	}
	if paths := asSlice(data["paths"]); len(paths) > 0 {
		var segs []string
		var anc []string
		for _, p := range paths {
			pm := asMap(p)
			if pm == nil {
				continue
			}
			pid := asString(pm["file_id"])
			pname := asString(pm["file_name"])
			if pid != "" && pid != "0" {
				anc = append(anc, pid)
			}
			if pname != "" && pid != "0" {
				segs = append(segs, pname)
			}
		}
		item.AncestorIDs = anc
		if item.ParentID == "" {
			if len(anc) > 0 {
				item.ParentID = anc[len(anc)-1]
			} else {
				item.ParentID = "0"
			}
		}
		if len(segs) > 0 {
			item.Path = "/" + strings.Join(segs, "/") + "/" + item.Name
		} else {
			item.Path = "/" + item.Name
		}
	}
	return &item, nil
}

// Move moves one or more files/folders into targetParentID.
func (c *Client) Move(ctx context.Context, targetParentID string, fileIDs ...string) error {
	err := c.moveOnce(ctx, targetParentID, fileIDs...)
	if err != nil && c.shouldFallback(ctx) {
		if fbErr := c.fallback.Move(ctx, targetParentID, fileIDs...); fbErr == nil {
			return nil
		}
	}
	return err
}

func (c *Client) moveOnce(ctx context.Context, targetParentID string, fileIDs ...string) error {
	if len(fileIDs) == 0 {
		return nil
	}
	form := url.Values{}
	endpoint := c.endpoints.WebAPI + "/files/move"
	if c.authMode == "open" {
		endpoint = c.endpoints.ProAPI + "/open/ufile/move"
		form.Set("file_ids", strings.Join(fileIDs, ","))
		form.Set("to_cid", targetParentID)
	} else {
		form.Set("pid", targetParentID)
		for i, id := range fileIDs {
			form.Set(fmt.Sprintf("fid[%d]", i), id)
		}
	}
	raw, err := c.doJSON(ctx, http.MethodPost, endpoint, form, nil)
	if err != nil {
		return err
	}
	return CheckResponse(raw)
}

// Rename renames a single file or folder.
func (c *Client) Rename(ctx context.Context, fileID, newName string) error {
	err := c.renameOnce(ctx, fileID, newName)
	if err != nil && c.shouldFallback(ctx) {
		if fbErr := c.fallback.Rename(ctx, fileID, newName); fbErr == nil {
			return nil
		}
	}
	return err
}

func (c *Client) renameOnce(ctx context.Context, fileID, newName string) error {
	form := url.Values{}
	endpoint := c.endpoints.WebAPI + "/files/batch_rename"
	if c.authMode == "open" {
		endpoint = c.endpoints.ProAPI + "/open/ufile/update"
		form.Set("file_id", fileID)
		form.Set("file_name", newName)
	} else {
		form.Set("fid", fileID)
		form.Set("file_name", newName)
		form.Set(fmt.Sprintf("files_new_name[%s]", fileID), newName)
	}
	raw, err := c.doJSON(ctx, http.MethodPost, endpoint, form, nil)
	if err != nil {
		return err
	}
	return CheckResponse(raw)
}

// Delete removes one or more files/folders (to recycle bin).
func (c *Client) Delete(ctx context.Context, fileIDs ...string) error {
	err := c.deleteOnce(ctx, fileIDs...)
	if err != nil && c.shouldFallback(ctx) {
		if fbErr := c.fallback.Delete(ctx, fileIDs...); fbErr == nil {
			return nil
		}
	}
	return err
}

func (c *Client) deleteOnce(ctx context.Context, fileIDs ...string) error {
	if len(fileIDs) == 0 {
		return nil
	}
	form := url.Values{}
	endpoint := c.endpoints.WebAPI + "/rb/delete"
	if c.authMode == "open" {
		endpoint = c.endpoints.ProAPI + "/open/ufile/delete"
		form.Set("file_ids", strings.Join(fileIDs, ","))
	} else {
		for i, id := range fileIDs {
			form.Set(fmt.Sprintf("fid[%d]", i), id)
		}
	}
	raw, err := c.doJSON(ctx, http.MethodPost, endpoint, form, nil)
	if err != nil {
		return err
	}
	return CheckResponse(raw)
}

// Copy duplicates a file into targetParentID within the same 115 account (used for main multi-device playback).
func (c *Client) Copy(ctx context.Context, sourceFileID, sourceName, targetParentID string) (PanFile, error) {
	item, err := c.copyOnce(ctx, sourceFileID, sourceName, targetParentID)
	if err != nil && c.shouldFallback(ctx) {
		fbItem, fbErr := c.fallback.Copy(ctx, sourceFileID, sourceName, targetParentID)
		if fbErr == nil {
			return fbItem, nil
		}
		return PanFile{}, fmt.Errorf("%w (fallback failed: %v)", err, fbErr)
	}
	return item, err
}

func (c *Client) copyOnce(ctx context.Context, sourceFileID, sourceName, targetParentID string) (PanFile, error) {
	form := url.Values{}
	endpoint := c.endpoints.WebAPI + "/files/copy"
	if c.authMode == "open" {
		endpoint = c.endpoints.ProAPI + "/open/ufile/copy"
		form.Set("pid", targetParentID)
		form.Set("file_id", sourceFileID)
		form.Set("nodupli", "0")
	} else {
		form.Set("pid", targetParentID)
		form.Set("fid[0]", sourceFileID)
	}
	raw, err := c.doJSON(ctx, http.MethodPost, endpoint, form, nil)
	if err != nil {
		return PanFile{}, err
	}
	if err := CheckResponse(raw); err != nil {
		return PanFile{}, err
	}
	// Copy API may omit pick_code; look up the copied item inside targetParentID with brief retry for eventual consistency.
	if data := asMap(raw["data"]); data != nil {
		item := NormalizeFile(data, targetParentID)
		if item.FileID != "" && item.PickCode != "" {
			return item, nil
		}
	}
	var lastErr error
	for attempt := range 3 {
		items, err := c.ListAllFolder(ctx, targetParentID)
		if err != nil {
			lastErr = err
		} else {
			for _, it := range items {
				if it.Name == sourceName && !it.IsDir && it.PickCode != "" {
					return it, nil
				}
			}
			lastErr = fmt.Errorf("115 copy completed but target pick_code not found for %q", sourceName)
		}
		if attempt < 2 {
			select {
			case <-ctx.Done():
				return PanFile{}, ctx.Err()
			case <-time.After(time.Duration(attempt+1) * 150 * time.Millisecond):
			}
		}
	}
	return PanFile{}, lastErr
}

// InstantSave transfers a file from sourceClient to c's targetParentID via 115 SHA1 rapid upload.
func (c *Client) InstantSave(ctx context.Context, sourceClient *Client, item PanFile, targetParentID string) (PanFile, error) {
	saved, err := c.instantSaveOnce(ctx, sourceClient, item, targetParentID)
	if err != nil && c.shouldFallback(ctx) {
		if fbSaved, fbErr := c.fallback.InstantSave(ctx, sourceClient, item, targetParentID); fbErr == nil {
			return fbSaved, nil
		}
	}
	return saved, err
}

func (c *Client) instantSaveOnce(ctx context.Context, sourceClient *Client, item PanFile, targetParentID string) (PanFile, error) {
	if item.SHA1 == "" || item.Size <= 0 {
		return PanFile{}, fmt.Errorf("instant save requires sha1 and size")
	}
	// First attempt initupload without sign_key/sign_val.
	initRes, err := c.uploadInit(ctx, item.Name, item.Size, item.SHA1, targetParentID, "", "")
	if err != nil {
		return PanFile{}, err
	}
	if initRes.Status == 7 && initRes.SignKey != "" && initRes.SignCheck != "" {
		// 115 requested a secondary byte-range SHA1 challenge; fetch that range from sourceClient.
		signVal, err := sourceClient.readRangeSHA1(ctx, item.PickCode, initRes.SignCheck)
		if err != nil {
			return PanFile{}, err
		}
		initRes, err = c.uploadInit(ctx, item.Name, item.Size, item.SHA1, targetParentID, initRes.SignKey, signVal)
		if err != nil {
			return PanFile{}, err
		}
	}
	if initRes.Status != 2 {
		return PanFile{}, fmt.Errorf("115 instant save did not hit (status=%d)", initRes.Status)
	}
	saved := PanFile{
		FileID:   initRes.FileID,
		ParentID: targetParentID,
		Name:     item.Name,
		PickCode: initRes.PickCode,
		Size:     item.Size,
		SHA1:     item.SHA1,
	}
	if saved.PickCode == "" && saved.FileID != "" {
		if fetched, err := c.GetFile(ctx, saved.FileID); err == nil {
			saved.PickCode = fetched.PickCode
		}
	}
	return saved, nil
}


