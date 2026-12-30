package strm

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"ministrm/internal/pan115"
)

// MediaFingerprint computes the exact SHA-1 fingerprint used by MiniSTRM Python's strm.media_fingerprint.
func MediaFingerprint(item pan115.PanFile) string {
	raw := fmt.Sprintf("%s|%s|%s|%d|%d|%s", item.FileID, item.ParentID, item.SHA1, item.Size, item.ModifiedAt, item.Name)
	sum := sha1.Sum([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// TemplatePreset describes one built-in STRM content format example users can pick from.
type TemplatePreset struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
	Template    string `json:"template"`
	Example     string `json:"example"`
}

// STRMTemplatePresets lists built-in STRM content format presets.
var STRMTemplatePresets = []TemplatePreset{
	{
		ID:          "short_path",
		Label:       "简单格式（仅文件名，默认）",
		Description: "仅保留最终文件名，默认不编码",
		Template:    "{{redirect_base}}/redirect/p/{{pick_code}}/{{filename}}",
		Example:     "http://10.0.0.10:3005/redirect/p/abc123/Dune (2021).mkv",
	},
	{
		ID:          "full_path",
		Label:       "完整格式（含文件路径）",
		Description: "保留完整云盘文件路径，默认不编码",
		Template:    "{{redirect_base}}/redirect/p/{{pick_code}}{{cloud_path}}",
		Example:     "http://10.0.0.10:3005/redirect/p/abc123/Movies/Dune (2021).mkv",
	},
}

// ValidateURLTemplate checks that tpl contains no control characters and no unclosed braces.
func ValidateURLTemplate(raw string) error {
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return fmt.Errorf("STRM 模板不能包含换行或控制字符")
		}
	}
	tpl := strings.TrimSpace(raw)
	if tpl == "" {
		return nil
	}
	if strings.Contains(tpl, "{{") != strings.Contains(tpl, "}}") {
		return fmt.Errorf("STRM 模板存在未闭合的占位符括号")
	}
	return nil
}

// EncodeRFC3986Segment percent-encodes a URL path segment strictly per RFC 3986 (spaces -> %20).
func EncodeRFC3986Segment(s string) string {
	var b strings.Builder
	b.Grow(len(s) * 2)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// RenderPlaybackURL renders a custom STRM content template, or falls back to PlaybackURL when empty.
func RenderPlaybackURL(template, baseURL, fileID, pickCode, filePath string, encodeContent bool) string {
	tpl := strings.TrimSpace(template)
	if tpl == "" {
		return PlaybackURL(baseURL, pickCode, filePath, encodeContent)
	}
	normPath := strings.ReplaceAll(filePath, "\\", "/")
	if normPath != "" && !strings.HasPrefix(normPath, "/") {
		normPath = "/" + normPath
	}
	rawName := filepath.Base(normPath)
	if rawName == "." || rawName == "/" || rawName == "" {
		rawName = "video.mkv"
	}
	encodedName := EncodeRFC3986Segment(rawName)
	pathParts := strings.Split(normPath, "/")
	for i, part := range pathParts {
		if part != "" {
			pathParts[i] = EncodeRFC3986Segment(part)
		}
	}
	encodedPath := strings.Join(pathParts, "/")
	base := strings.TrimRight(baseURL, "/")

	replacer := strings.NewReplacer(
		"{{redirect_base}}", base,
		"{{pick_code}}", url.PathEscape(pickCode),
		"{{file_id}}", url.PathEscape(fileID),
		"{{filename}}", rawName,
		"{{encoded_filename}}", encodedName,
		"{{cloud_path}}", normPath,
		"{{encoded_cloud_path}}", encodedPath,
	)
	return replacer.Replace(tpl)
}

// PlaybackURL builds the default STRM URL:
// <baseURL>/redirect/p/<pickCode>/<filename> (unencoded by default; RFC 3986 encoded when encodeContent is true).
func PlaybackURL(baseURL, pickCode, filePath string, encodeContent bool) string {
	normPath := strings.ReplaceAll(filePath, "\\", "/")
	fileName := filepath.Base(normPath)
	if fileName == "." || fileName == "/" || fileName == "" {
		fileName = "video.mkv"
	}
	if encodeContent {
		fileName = EncodeRFC3986Segment(fileName)
	}
	return strings.TrimRight(baseURL, "/") + "/redirect/p/" + url.PathEscape(pickCode) + "/" + fileName
}

// AtomicWrite writes content to a sibling temp file and atomically replaces path.
func AtomicWrite(path, content string) error {
	return AtomicWriteBytes(path, []byte(content))
}

// AtomicWriteBytes writes raw bytes to a sibling temp file and atomically replaces path.
func AtomicWriteBytes(path string, content []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	success := false
	defer func() {
		if !success {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	success = true
	return nil
}

// RemoveEmptyParentDirs deletes empty generated ancestor directories up to (but excluding) root.
func RemoveEmptyParentDirs(filePath, root string) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return
	}
	current, err := filepath.Abs(filepath.Dir(filePath))
	if err != nil {
		return
	}
	rel, err := filepath.Rel(absRoot, current)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return
	}
	for current != absRoot {
		if err := os.Remove(current); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				current = filepath.Dir(current)
				continue
			}
			// Non-empty directory (or permission error) — stop safely.
			return
		}
		current = filepath.Dir(current)
	}
}

// TargetSTRMPath maps a cloud relative media path into a local .strm path under strmRoot.
func TargetSTRMPath(strmRoot, relRemotePath string) (string, error) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(relRemotePath), "\\", "/")
	cleaned = strings.TrimLeft(cleaned, "/")
	if cleaned == "" {
		return "", fmt.Errorf("empty remote path")
	}
	ext := filepath.Ext(cleaned)
	stem := strings.TrimSuffix(cleaned, ext)
	if stem == "" {
		return "", fmt.Errorf("invalid remote path: %s", relRemotePath)
	}
	joined := filepath.Join(strmRoot, filepath.FromSlash(stem+".strm"))
	absRoot, err := filepath.Abs(strmRoot)
	if err != nil {
		return "", err
	}
	absTarget, err := filepath.Abs(joined)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("STRM target escapes root: %s", relRemotePath)
	}
	return absTarget, nil
}

// TargetCompanionPath maps a cloud relative companion file path (e.g. subtitle) into a local path
// under strmRoot while preserving its original filename and extension.
func TargetCompanionPath(strmRoot, relRemotePath string) (string, error) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(relRemotePath), "\\", "/")
	cleaned = strings.TrimLeft(cleaned, "/")
	if cleaned == "" {
		return "", fmt.Errorf("empty remote companion path")
	}
	joined := filepath.Join(strmRoot, filepath.FromSlash(cleaned))
	absRoot, err := filepath.Abs(strmRoot)
	if err != nil {
		return "", err
	}
	absTarget, err := filepath.Abs(joined)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("companion target escapes root: %s", relRemotePath)
	}
	return absTarget, nil
}
