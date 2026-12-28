package pan115

import (
	"errors"
	"fmt"
	"time"
)

var (
	// ErrNotFound indicates a 115 file or folder does not exist.
	ErrNotFound = errors.New("115 resource not found")
	// ErrQRUnavailable indicates a transient QR status polling failure.
	ErrQRUnavailable = errors.New("115 QR status temporarily unavailable")
)

// HTTPError wraps an unexpected HTTP status from 115 endpoints.
type HTTPError struct {
	Code    int
	Message string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("115 HTTP %d: %s", e.Code, e.Message)
}

// APIError wraps a business-level failure response returned by 115 JSON APIs.
type APIError struct {
	Code    int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("115 API error %d: %s", e.Code, e.Message)
}

// QRClients lists supported 115 QR login client identifiers.
var QRClients = map[string]string{
	"web":        "网页版",
	"android":    "115生活 Android",
	"115android": "115 Android",
	"ios":        "115生活 iOS",
	"115ios":     "115 iOS",
	"ipad":       "115生活 iPad",
	"115ipad":    "115 iPad",
	"tv":         "115网盘 TV",
	"apple_tv":   "115生活 Apple TV",
	"qandroid":   "115管理 Android",
	"qios":       "115管理 iOS",
	"qipad":      "115管理 iPad",
	"alipaymini": "支付宝小程序",
	"wechatmini": "微信小程序",
	"harmony":    "115 鸿蒙",
}

// BehaviorTypeToName maps 115 life behavior numeric codes to semantic names.
var BehaviorTypeToName = map[int]string{
	1:  "upload_image_file",
	2:  "upload_file",
	3:  "star_image",
	4:  "star_file",
	5:  "move_image_file",
	6:  "move_file",
	7:  "browse_image",
	8:  "browse_video",
	9:  "browse_audio",
	10: "browse_document",
	14: "receive_files",
	17: "new_folder",
	18: "copy_folder",
	19: "folder_label",
	20: "folder_rename",
	22: "delete_file",
	23: "copy_file",
	24: "file_rename",
}

// IgnoredBehaviorTypes contains read-only/label events skipped by incremental sync.
var IgnoredBehaviorTypes = map[int]struct{}{
	3: {}, 4: {}, 7: {}, 8: {}, 9: {}, 10: {}, 19: {},
}

// PanFile is MiniSTRM's normalized 115 file/folder descriptor.
type PanFile struct {
	FileID      string   `json:"file_id"`
	ParentID    string   `json:"parent_id"`
	Name        string   `json:"name"`
	IsDir       bool     `json:"is_dir"`
	PickCode    string   `json:"pick_code"`
	Size        int64    `json:"size"`
	SHA1        string   `json:"sha1"`
	ModifiedAt  int64    `json:"modified_at"`
	Path        string   `json:"path"`
	AncestorIDs []string `json:"ancestor_ids"`
}

// DownloadLink holds a resolved 115 CDN download URL and mandatory headers.
type DownloadLink struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

// LifeEvent is one normalized event returned by 115 life behavior APIs.
type LifeEvent struct {
	ID         int64  `json:"id"`
	Type       int    `json:"type"`
	EventName  string `json:"event_name"`
	FileID     string `json:"file_id"`
	PickCode   string `json:"pick_code"`
	ParentID   string `json:"parent_id"`
	FileName   string `json:"file_name"`
	SHA1       string `json:"sha1"`
	UpdateTime int64  `json:"update_time"`
}

// IsDelete reports whether the event represents a file/folder deletion.
func (e LifeEvent) IsDelete() bool {
	return e.Type == 22 || e.EventName == "delete_file"
}

// AccountSummary summarizes the authenticated 115 account and storage quota.
type AccountSummary struct {
	UID        string `json:"uid"`
	Name       string `json:"name"`
	IsVIP      bool   `json:"is_vip"`
	SpaceTotal int64  `json:"space_total"`
	SpaceUsed  int64  `json:"space_used"`
	SpaceFree  int64  `json:"space_free"`
}

// QRSession tracks an in-flight 115 QR login attempt.
type QRSession struct {
	Token          string    `json:"token"`
	UID            string    `json:"uid"`
	App            string    `json:"app"`
	QRURL          string    `json:"qr_url"`
	Status         string    `json:"status"`
	AccountName    string    `json:"account_name"`
	Role           string    `json:"role"`
	TempFolderPath string    `json:"temp_folder_path"`
	Cookie         string    `json:"-"`
	ExpiresAt      time.Time `json:"expires_at"`
	sign           string
	qrTime         string
	claimedAt      time.Time
}

// UploadResult describes the outcome of uploading (or rapid-uploading) a local file.
type UploadResult struct {
	FileID       string `json:"file_id"`
	PickCode     string `json:"pick_code"`
	Name         string `json:"name"`
	Size         int64  `json:"size"`
	SHA1         string `json:"sha1"`
	InstantHit   bool   `json:"instant_hit"`
	RemoteParent string `json:"remote_parent"`
}
