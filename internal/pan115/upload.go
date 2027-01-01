package pan115

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DefaultUploadChunkSize is the default OSS multipart chunk size (10 MiB).
const DefaultUploadChunkSize int64 = 10 * 1024 * 1024

// UploadInitResult mirrors the response of 115 initupload.php.
type UploadInitResult struct {
	Status       int    `json:"status"` // 1=upload required, 2=instant hit, 7=secondary sha1 check
	FileID       string `json:"file_id"`
	PickCode     string `json:"pick_code"`
	Bucket       string `json:"bucket"`
	Object       string `json:"object"`
	Callback     string `json:"callback"`
	CallbackVar  string `json:"callback_var"`
	SignKey      string `json:"sign_key"`
	SignCheck    string `json:"sign_check"`
	RequestError string `json:"statusmsg"`
}

// OSSCredentials holds temporary STS credentials from uplb.115.com/3.0/gettoken.php.
type OSSCredentials struct {
	Endpoint        string
	AccessKeyID     string
	AccessKeySecret string
	SecurityToken   string
}

// UploadResumeState carries persisted OSS multipart state so interrupted uploads resume safely.
// UploadResumePart records one persisted OSS multipart upload part and its byte range.
type UploadResumePart struct {
	ETag      string
	Offset    int64
	Size      int64
	ChunkSize int64
}

type UploadResumeState struct {
	UploadID       string
	Bucket         string
	Object         string
	ChunkSize      int64
	CompletedParts map[int]string           // partNumber -> ETag
	PartMeta       map[int]UploadResumePart // optional detailed byte-range metadata
}

// ErrRapidMiss is returned when UploadOptions.RapidCheckOnly is true and 115 does not instant-hit.
var ErrRapidMiss = errors.New("115 rapid upload not hit")

// ErrUploadCallbackFailed indicates OSS merged the multipart object but 115's
// callback rejected it (for example API error 10002).
var ErrUploadCallbackFailed = errors.New("OSS complete multipart callback failed")

const defaultRapidRecheckInterval = 10 * time.Minute

// Aliyun OSS STS credentials issued by 115 expire after ~1h; refresh proactively at 45m
// so multi-hour uploads rarely hit a wasted 403 on a part upload.
const ossCredsRefreshInterval = 45 * time.Minute

func isOSSTokenExpiredError(err error) bool {
	if err == nil {
		return false
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) && httpErr.Code != http.StatusForbidden {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "SecurityTokenExpired") || strings.Contains(msg, "ExpiredToken")
}

type uploadCallbackError struct {
	size    int64
	parts   int
	resumed int
	elapsed time.Duration
	err     error
}

func (e *uploadCallbackError) Error() string {
	return fmt.Sprintf("OSS complete multipart callback failed (size=%d parts=%d resumed=%d elapsed=%s): %v",
		e.size, e.parts, e.resumed, e.elapsed.Round(time.Second), e.err)
}

func (e *uploadCallbackError) Unwrap() error { return e.err }

func (e *uploadCallbackError) Is(target error) bool {
	return target == ErrUploadCallbackFailed
}

type ossUploadMeta struct {
	parts   int
	resumed int
	elapsed time.Duration
}

// UploadOptions tunes local-to-115 uploading.
type UploadOptions struct {
	ChunkSize            int64
	KnownSHA1            string
	RapidCheckOnly       bool
	RapidRecheckInterval time.Duration // 0 defaults to 10m; negative disables mid-upload rapid checks
	Resume               *UploadResumeState
	OnMultipartInit      func(uploadID, bucket, object string)
	OnPartDone           func(partNumber int, etag string, size int64)
	OnProgress           func(uploaded, total int64)
	OnPhase              func(phase string, done, total int64)
}

type progressReader struct {
	r          io.Reader
	total      int64
	base       int64
	read       int64
	lastEmit   time.Time
	onProgress func(done, total int64)
}

func (p *progressReader) Read(buf []byte) (int, error) {
	n, err := p.r.Read(buf)
	if n > 0 {
		p.read += int64(n)
		if p.onProgress != nil {
			now := time.Now()
			if err == io.EOF || now.Sub(p.lastEmit) >= 150*time.Millisecond {
				p.lastEmit = now
				done := p.base + p.read
				if p.total > 0 && done > p.total {
					done = p.total
				}
				p.onProgress(done, p.total)
			}
		}
	}
	return n, err
}

const preIDMaxBytes = 128 * 1024

// preIDWriter hashes at most the first 128 KiB written to it (115 upload preid).
type preIDWriter struct {
	h         io.Writer
	remaining int64
}

func (w *preIDWriter) Write(p []byte) (int, error) {
	if w.remaining <= 0 {
		return len(p), nil
	}
	chunk := p
	if int64(len(chunk)) > w.remaining {
		chunk = chunk[:w.remaining]
	}
	if _, err := w.h.Write(chunk); err != nil {
		return 0, err
	}
	w.remaining -= int64(len(chunk))
	return len(p), nil
}

func computeFilePreID(localPath string) (string, int64, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	size := st.Size()
	if size == 0 {
		return "", 0, nil
	}
	preH := sha1.New()
	if _, err := io.CopyN(preH, f, preIDMaxBytes); err != nil && !errors.Is(err, io.EOF) {
		return "", 0, err
	}
	return strings.ToUpper(hex.EncodeToString(preH.Sum(nil))), size, nil
}

func computeFileSHA1AndPreIDWithProgress(localPath string, onProgress func(done, total int64)) (string, string, int64, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return "", "", 0, err
	}
	defer f.Close()
	var total int64
	if st, serr := f.Stat(); serr == nil {
		total = st.Size()
	}
	if onProgress != nil {
		onProgress(0, total)
	}
	h := sha1.New()
	preH := sha1.New()
	mw := io.MultiWriter(h, &preIDWriter{h: preH, remaining: preIDMaxBytes})
	pr := &progressReader{r: f, total: total, onProgress: onProgress}
	n, err := io.Copy(mw, pr)
	if err != nil {
		return "", "", 0, err
	}
	if onProgress != nil {
		onProgress(n, n)
	}
	preID := ""
	if n > 0 {
		preID = strings.ToUpper(hex.EncodeToString(preH.Sum(nil)))
	}
	return strings.ToUpper(hex.EncodeToString(h.Sum(nil))), preID, n, nil
}

// computeLocalRangeSHA1 hashes an inclusive byte range [start, end] of a local file.
func computeLocalRangeSHA1(localPath, signCheck string) (string, error) {
	parts := strings.Split(signCheck, "-")
	if len(parts) != 2 {
		return "", fmt.Errorf("invalid sign_check: %q", signCheck)
	}
	start, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
	if err != nil || start < 0 {
		return "", fmt.Errorf("invalid sign_check start: %q", parts[0])
	}
	end, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
	if err != nil || end < start {
		return "", fmt.Errorf("invalid sign_check end: %q", parts[1])
	}
	f, err := os.Open(localPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return "", err
	}
	h := sha1.New()
	if _, err := io.CopyN(h, f, end-start+1); err != nil {
		return "", err
	}
	return strings.ToUpper(hex.EncodeToString(h.Sum(nil))), nil
}

func (c *Client) uploadInit(ctx context.Context, filename string, size int64, fileSHA1, parentID, signKey, signVal string) (UploadInitResult, error) {
	return c.uploadInitWithPreID(ctx, filename, size, fileSHA1, "", parentID, signKey, signVal)
}

func (c *Client) uploadInitWithPreID(ctx context.Context, filename string, size int64, fileSHA1, preID, parentID, signKey, signVal string) (UploadInitResult, error) {
	form := url.Values{}
	endpoint := c.endpoints.UplbAPI + "/4.0/initupload.php"
	if c.authMode == "open" {
		endpoint = c.endpoints.ProAPI + "/open/upload/init"
		form.Set("file_name", filename)
		form.Set("file_size", strconv.FormatInt(size, 10))
		form.Set("fileid", strings.ToUpper(fileSHA1))
		if preID != "" {
			form.Set("preid", strings.ToUpper(preID))
		}
		form.Set("target", fmt.Sprintf("U_1_%s", parentID))
		form.Set("topupload", "0")
		if signKey != "" {
			form.Set("sign_key", signKey)
		}
		if signVal != "" {
			form.Set("sign_val", signVal)
		}
	} else {
		form.Set("appid", "0")
		form.Set("appversion", "36.2.28")
		form.Set("userid", c.userID)
		form.Set("filename", filename)
		form.Set("filesize", strconv.FormatInt(size, 10))
		form.Set("fileid", strings.ToUpper(fileSHA1))
		if preID != "" {
			form.Set("preid", strings.ToUpper(preID))
		}
		form.Set("target", fmt.Sprintf("U_1_%s", parentID))
		form.Set("sign_key", signKey)
		form.Set("sign_val", signVal)
		form.Set("topupload", "true")
	}

	raw, err := c.doJSON(ctx, http.MethodPost, endpoint, form, nil)
	if err != nil {
		return UploadInitResult{}, err
	}
	payload := raw
	if c.authMode == "open" {
		if _, hasState := raw["state"]; hasState {
			if err := CheckResponse(raw); err != nil {
				return UploadInitResult{}, err
			}
		}
		if data := asMap(raw["data"]); data != nil {
			payload = data
		}
	}
	cb := ""
	cbVar := ""
	if cbm := asMap(payload["callback"]); cbm != nil {
		cb = asString(cbm["callback"])
		cbVar = asString(cbm["callback_var"])
	} else if s := asString(payload["callback"]); s != "" {
		cb = s
		cbVar = asString(payload["callback_var"])
	}
	res := UploadInitResult{
		Status:       int(asInt64(payload["status"])),
		FileID:       asString(firstNonNil(payload["fileid"], payload["file_id"])),
		PickCode:     asString(firstNonNil(payload["pickcode"], payload["pick_code"])),
		Bucket:       asString(payload["bucket"]),
		Object:       asString(payload["object"]),
		Callback:     cb,
		CallbackVar:  cbVar,
		SignKey:      asString(payload["sign_key"]),
		SignCheck:    asString(payload["sign_check"]),
		RequestError: asString(firstNonNil(payload["statusmsg"], payload["error"], payload["message"], raw["message"], raw["error"])),
	}
	return res, nil
}

func (c *Client) fetchOSSCredentials(ctx context.Context) (OSSCredentials, error) {
	if c.authMode == "open" {
		tok, err := c.doJSON(ctx, http.MethodGet, c.endpoints.ProAPI+"/open/upload/get_token", nil, nil)
		if err != nil {
			return OSSCredentials{}, err
		}
		if err := CheckResponse(tok); err != nil {
			return OSSCredentials{}, err
		}
		data := asMap(tok["data"])
		if data == nil {
			data = tok
		}
		creds := OSSCredentials{
			Endpoint:        strings.TrimRight(asString(data["endpoint"]), "/"),
			AccessKeyID:     asString(data["AccessKeyId"]),
			AccessKeySecret: asString(data["AccessKeySecret"]),
			SecurityToken:   asString(data["SecurityToken"]),
		}
		if creds.Endpoint == "" || creds.AccessKeyID == "" || creds.AccessKeySecret == "" {
			return OSSCredentials{}, fmt.Errorf("115 open OSS credentials incomplete")
		}
		return creds, nil
	}
	info, err := c.doJSON(ctx, http.MethodGet, c.endpoints.UplbAPI+"/3.0/getuploadinfo.php", nil, nil)
	if err != nil {
		return OSSCredentials{}, err
	}
	endpoint := asString(info["endpoint"])
	getTokenURL := asString(info["gettokenurl"])
	if getTokenURL == "" {
		getTokenURL = c.endpoints.UplbAPI + "/3.0/gettoken.php"
	}
	tok, err := c.doJSON(ctx, http.MethodGet, getTokenURL, nil, nil)
	if err != nil {
		return OSSCredentials{}, err
	}
	creds := OSSCredentials{
		Endpoint:        strings.TrimRight(endpoint, "/"),
		AccessKeyID:     asString(tok["AccessKeyId"]),
		AccessKeySecret: asString(tok["AccessKeySecret"]),
		SecurityToken:   asString(tok["SecurityToken"]),
	}
	if creds.Endpoint == "" || creds.AccessKeyID == "" || creds.AccessKeySecret == "" {
		return OSSCredentials{}, fmt.Errorf("115 OSS credentials incomplete")
	}
	return creds, nil
}

// UploadFile uploads a local file into 115 parentID using rapid upload (秒传) first
// and falling back to Aliyun OSS multipart upload when the file is not yet on 115.
func (c *Client) UploadFile(ctx context.Context, localPath, parentID, remoteName string, opts UploadOptions) (UploadResult, error) {
	res, err := c.uploadFileOnce(ctx, localPath, parentID, remoteName, opts)
	if err != nil && !isLocalFileError(err) && !errors.Is(err, ErrRapidMiss) && !errors.Is(err, ErrUploadCallbackFailed) && c.shouldFallback(ctx) {
		fbOpts := opts
		// Clear resume state so fallback never pairs primary upload's parts with a new UploadId.
		fbOpts.Resume = nil
		fbRes, fbErr := c.fallback.UploadFile(ctx, localPath, parentID, remoteName, fbOpts)
		if fbErr == nil {
			return fbRes, nil
		}
		return UploadResult{}, fmt.Errorf("%w (fallback failed: %v)", err, fbErr)
	}
	return res, err
}

func isLocalFileError(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission)
}

type ossErrorXML struct {
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

func formatOSSError(prefix string, body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return prefix
	}
	var xe ossErrorXML
	if xml.Unmarshal(body, &xe) == nil && (xe.Code != "" || xe.Message != "") {
		if xe.Code != "" && xe.Message != "" {
			return fmt.Sprintf("%s [%s]: %s", prefix, xe.Code, xe.Message)
		}
		if xe.Code != "" {
			return fmt.Sprintf("%s [%s]", prefix, xe.Code)
		}
		return fmt.Sprintf("%s: %s", prefix, xe.Message)
	}
	if len(trimmed) > 200 {
		trimmed = trimmed[:200] + "..."
	}
	return fmt.Sprintf("%s: %s", prefix, trimmed)
}

func (c *Client) tryRapidCheck(ctx context.Context, localPath, parentID, remoteName, fileSHA1, preID string, size int64) (UploadResult, bool, error) {
	initRes, err := c.uploadInitWithPreID(ctx, remoteName, size, fileSHA1, preID, parentID, "", "")
	if err != nil {
		return UploadResult{}, false, err
	}
	if initRes.Status == 7 && initRes.SignKey != "" && initRes.SignCheck != "" {
		signVal, err := computeLocalRangeSHA1(localPath, initRes.SignCheck)
		if err != nil {
			return UploadResult{}, false, err
		}
		initRes, err = c.uploadInitWithPreID(ctx, remoteName, size, fileSHA1, preID, parentID, initRes.SignKey, signVal)
		if err != nil {
			return UploadResult{}, false, err
		}
	}
	if initRes.Status == 2 {
		return UploadResult{
			FileID:       initRes.FileID,
			PickCode:     initRes.PickCode,
			Name:         remoteName,
			Size:         size,
			SHA1:         fileSHA1,
			InstantHit:   true,
			RemoteParent: parentID,
		}, true, nil
	}
	return UploadResult{}, false, nil
}

func (c *Client) uploadFileOnce(ctx context.Context, localPath, parentID, remoteName string, opts UploadOptions) (UploadResult, error) {
	if remoteName == "" {
		remoteName = filepath.Base(localPath)
	}
	if parentID == "" {
		parentID = "0"
	}
	var fileSHA1, preID string
	var size int64
	var err error
	if known := strings.ToUpper(strings.TrimSpace(opts.KnownSHA1)); known != "" {
		preID, size, err = computeFilePreID(localPath)
		fileSHA1 = known
	} else {
		var hashProgress func(done, total int64)
		if opts.OnPhase != nil {
			hashProgress = func(done, total int64) {
				opts.OnPhase("hashing", done, total)
			}
		}
		fileSHA1, preID, size, err = computeFileSHA1AndPreIDWithProgress(localPath, hashProgress)
	}
	if err != nil {
		return UploadResult{}, err
	}
	if opts.OnPhase != nil {
		opts.OnPhase("checking", size, size)
	}
	initRes, err := c.uploadInitWithPreID(ctx, remoteName, size, fileSHA1, preID, parentID, "", "")
	if err != nil {
		return UploadResult{}, err
	}
	if initRes.Status == 7 && initRes.SignKey != "" && initRes.SignCheck != "" {
		if opts.OnPhase != nil {
			opts.OnPhase("hashing", size, size)
		}
		signVal, err := computeLocalRangeSHA1(localPath, initRes.SignCheck)
		if err != nil {
			return UploadResult{}, err
		}
		if opts.OnPhase != nil {
			opts.OnPhase("checking", size, size)
		}
		initRes, err = c.uploadInitWithPreID(ctx, remoteName, size, fileSHA1, preID, parentID, initRes.SignKey, signVal)
		if err != nil {
			return UploadResult{}, err
		}
	}
	if initRes.Status == 2 {
		if opts.OnPhase != nil {
			opts.OnPhase("rapid_hit", size, size)
		}
		if opts.OnProgress != nil {
			opts.OnProgress(size, size)
		}
		return UploadResult{
			FileID:       initRes.FileID,
			PickCode:     initRes.PickCode,
			Name:         remoteName,
			Size:         size,
			SHA1:         fileSHA1,
			InstantHit:   true,
			RemoteParent: parentID,
		}, nil
	}
	if initRes.Status != 1 {
		return UploadResult{}, fmt.Errorf("115 upload init failed (status=%d msg=%s)", initRes.Status, initRes.RequestError)
	}
	if opts.RapidCheckOnly {
		return UploadResult{
			Name:         remoteName,
			Size:         size,
			SHA1:         fileSHA1,
			InstantHit:   false,
			RemoteParent: parentID,
		}, ErrRapidMiss
	}
	if c.isLive115UploadEndpoint() && strings.TrimSpace(initRes.Callback) == "" {
		return UploadResult{}, fmt.Errorf("115 upload init returned empty callback; aborting multipart upload")
	}
	creds, err := c.fetchOSSCredentials(ctx)
	if err != nil {
		return UploadResult{}, err
	}
	chunkSize := opts.ChunkSize
	if chunkSize <= 0 {
		chunkSize = DefaultUploadChunkSize
	}
	if opts.OnPhase != nil {
		opts.OnPhase("uploading", 0, size)
	}
	rapidInterval := opts.RapidRecheckInterval
	if rapidInterval == 0 {
		rapidInterval = defaultRapidRecheckInterval
	}
	var midRapidCheck func() (UploadResult, bool, error)
	if rapidInterval > 0 {
		midRapidCheck = func() (UploadResult, bool, error) {
			return c.tryRapidCheck(ctx, localPath, parentID, remoteName, fileSHA1, preID, size)
		}
	}
	cbResp, rapidRes, meta, err := c.uploadOSSMultipart(ctx, creds, initRes, localPath, size, chunkSize, opts, rapidInterval, midRapidCheck)
	if err != nil {
		return UploadResult{}, err
	}
	if rapidRes != nil {
		if opts.OnPhase != nil {
			opts.OnPhase("rapid_hit", size, size)
		}
		if opts.OnProgress != nil {
			opts.OnProgress(size, size)
		}
		return *rapidRes, nil
	}
	if cbResp != nil {
		if _, hasState := cbResp["state"]; hasState {
			if cbErr := CheckResponse(cbResp); cbErr != nil {
				// Another uploader may have completed the exact same file during a long
				// multipart upload (115 returns 10002 on callback); re-check rapid upload
				// once before failing and resetting resume state.
				if hitRes, hit, _ := c.tryRapidCheck(ctx, localPath, parentID, remoteName, fileSHA1, preID, size); hit {
					if opts.OnPhase != nil {
						opts.OnPhase("rapid_hit", size, size)
					}
					if opts.OnProgress != nil {
						opts.OnProgress(size, size)
					}
					return hitRes, nil
				}
				return UploadResult{}, &uploadCallbackError{
					size:    size,
					parts:   meta.parts,
					resumed: meta.resumed,
					elapsed: meta.elapsed,
					err:     cbErr,
				}
			}
		}
	}
	fileID, pickCode := extractUploadCallbackMeta(cbResp, initRes)
	if fileID == "" || pickCode == "" {
		fileID, pickCode = c.resolveUploadedMeta(ctx, parentID, remoteName, fileSHA1, size, initRes.PickCode, fileID, pickCode)
	}
	return UploadResult{
		FileID:       fileID,
		PickCode:     pickCode,
		Name:         remoteName,
		Size:         size,
		SHA1:         fileSHA1,
		InstantHit:   false,
		RemoteParent: parentID,
	}, nil
}

func extractUploadCallbackMeta(cbResp map[string]any, initRes UploadInitResult) (fileID, pickCode string) {
	data := asMap(cbResp["data"])
	fileID = asString(firstNonNil(
		data["file_id"], data["fileid"], data["fid"],
		cbResp["file_id"], cbResp["fileid"], cbResp["fid"],
		initRes.FileID,
	))
	// Never fall back to initRes.PickCode after OSS multipart upload: 115's initupload.php
	// returns a 24-hex upload-session ObjectId in pickcode when status=1, not a file pick_code.
	pickCode = asString(firstNonNil(
		data["pick_code"], data["pickcode"], data["pc"],
		cbResp["pick_code"], cbResp["pickcode"], cbResp["pc"],
	))
	if pickCode != "" && initRes.PickCode != "" && strings.EqualFold(pickCode, initRes.PickCode) {
		pickCode = ""
	}
	return fileID, pickCode
}

func (c *Client) isLive115UploadEndpoint() bool {
	if c.authMode == "open" {
		return strings.Contains(c.endpoints.ProAPI, ".115.com")
	}
	return strings.Contains(c.endpoints.UplbAPI, ".115.com")
}

func (c *Client) resolveUploadedMeta(ctx context.Context, parentID, remoteName, fileSHA1 string, size int64, initPickCode, fileID, pickCode string) (string, string) {
	delays := []time.Duration{0}
	if c.isLive115UploadEndpoint() {
		delays = []time.Duration{0, 1500 * time.Millisecond, 3 * time.Second}
	}
	for _, d := range delays {
		if d > 0 {
			if err := sleepCtx(ctx, d); err != nil {
				break
			}
		}
		if fileID != "" && pickCode == "" {
			if item, err := c.GetFile(ctx, fileID); err == nil && item != nil && item.FileID == fileID {
				if item.PickCode != "" && (initPickCode == "" || !strings.EqualFold(item.PickCode, initPickCode)) {
					pickCode = item.PickCode
				}
			}
			if fileID != "" && pickCode != "" {
				return fileID, pickCode
			}
		}
		// Never combine a known fileID with a different remote object's pickCode.
		if fid, pc := c.findUploadedFileInFolder(ctx, parentID, remoteName, fileSHA1, size, initPickCode, fileID); fid != "" && pc != "" {
			if fileID == "" {
				fileID = fid
				pickCode = pc
			} else if fid == fileID {
				pickCode = pc
			}
			if fileID != "" && pickCode != "" {
				return fileID, pickCode
			}
		}
	}
	return fileID, pickCode
}

func (c *Client) findUploadedFileInFolder(ctx context.Context, parentID, remoteName, fileSHA1 string, size int64, initPickCode, expectedFileID string) (string, string) {
	const pageSize = 200
	const maxPages = 5
	var fallback *PanFile
	ambiguousFallback := false
	offset := 0
	for range maxPages {
		items, total, err := c.ListFolder(ctx, parentID, offset, pageSize)
		if err != nil {
			break
		}
		for i := range items {
			it := items[i]
			if it.IsDir || it.PickCode == "" {
				continue
			}
			if expectedFileID != "" && it.FileID != expectedFileID {
				continue
			}
			if initPickCode != "" && strings.EqualFold(it.PickCode, initPickCode) {
				continue
			}
			if expectedFileID != "" && it.FileID == expectedFileID {
				if fileSHA1 != "" && it.SHA1 != "" && !strings.EqualFold(it.SHA1, fileSHA1) {
					continue
				}
				return it.FileID, it.PickCode
			}
			if it.Name != remoteName {
				continue
			}
			if fileSHA1 != "" && it.SHA1 != "" {
				if strings.EqualFold(it.SHA1, fileSHA1) {
					return it.FileID, it.PickCode
				}
				// Known SHA1 mismatch — never fall back to size-only matching.
				continue
			}
			if size <= 0 || it.Size == size {
				if fallback == nil {
					cand := it
					fallback = &cand
				} else {
					ambiguousFallback = true
				}
			}
		}
		if len(items) < pageSize || offset+len(items) >= total {
			break
		}
		offset += len(items)
	}
	if fallback != nil && !ambiguousFallback {
		return fallback.FileID, fallback.PickCode
	}
	return "", ""
}

type ossInitResult struct {
	UploadID string `xml:"UploadId"`
}

type ossCompletePart struct {
	PartNumber int    `xml:"PartNumber"`
	ETag       string `xml:"ETag"`
}

type ossCompleteRequest struct {
	XMLName xml.Name          `xml:"CompleteMultipartUpload"`
	Parts   []ossCompletePart `xml:"Part"`
}

func (c *Client) uploadOSSMultipart(
	ctx context.Context,
	creds OSSCredentials,
	initRes UploadInitResult,
	localPath string,
	totalSize int64,
	chunkSize int64,
	opts UploadOptions,
	rapidInterval time.Duration,
	midRapidCheck func() (UploadResult, bool, error),
) (map[string]any, *UploadResult, ossUploadMeta, error) {
	startedAt := time.Now()
	credsFetchedAt := startedAt
	lastRapidCheck := startedAt
	var meta ossUploadMeta
	bucket := initRes.Bucket
	object := initRes.Object
	uploadID := ""
	completed := map[int]string{}
	partMeta := map[int]UploadResumePart{}
	if opts.Resume != nil && opts.Resume.UploadID != "" && opts.Resume.Bucket != "" && opts.Resume.Object != "" &&
		opts.Resume.Bucket == initRes.Bucket && opts.Resume.Object == initRes.Object {
		// Reject stale resume state when chunk layout changed so we never skip or overlap bytes.
		resumeCompatible := true
		if opts.Resume.ChunkSize > 0 && opts.Resume.ChunkSize != chunkSize {
			resumeCompatible = false
		}
		for pn, pm := range opts.Resume.PartMeta {
			if pm.ChunkSize > 0 && pm.ChunkSize != chunkSize {
				resumeCompatible = false
				break
			}
			expectedOffset := int64(pn-1) * chunkSize
			if pm.Size > 0 && pm.Offset != expectedOffset {
				resumeCompatible = false
				break
			}
		}
		if resumeCompatible {
			uploadID = opts.Resume.UploadID
			bucket = opts.Resume.Bucket
			object = opts.Resume.Object
			for pn, etag := range opts.Resume.CompletedParts {
				completed[pn] = etag
			}
			for pn, pm := range opts.Resume.PartMeta {
				partMeta[pn] = pm
			}
		}
	}
	objectBase := ossObjectURL(creds.Endpoint, bucket, object)
	canonObj := fmt.Sprintf("/%s/%s", bucket, strings.TrimLeft(object, "/"))
	refreshCreds := func() error {
		fresh, rerr := c.fetchOSSCredentials(ctx)
		if rerr != nil {
			return rerr
		}
		creds = fresh
		credsFetchedAt = time.Now()
		objectBase = ossObjectURL(creds.Endpoint, bucket, object)
		return nil
	}

	// 1. Initiate multipart upload unless resuming an existing UploadId.
	if uploadID == "" {
		initReq, err := http.NewRequestWithContext(ctx, http.MethodPost, objectBase+"?uploads", nil)
		if err != nil {
			return nil, nil, meta, err
		}
		signOSSRequest(initReq, creds, canonObj+"?uploads", "")
		initResp, err := c.httpClient.Do(initReq)
		if err != nil {
			return nil, nil, meta, err
		}
		initBody, err := io.ReadAll(initResp.Body)
		_ = initResp.Body.Close()
		if err != nil {
			return nil, nil, meta, err
		}
		if initResp.StatusCode >= 400 {
			return nil, nil, meta, &HTTPError{Code: initResp.StatusCode, Message: formatOSSError("OSS init multipart failed", initBody)}
		}
		var initXML ossInitResult
		if err := xml.Unmarshal(initBody, &initXML); err != nil || initXML.UploadID == "" {
			return nil, nil, meta, fmt.Errorf("invalid OSS multipart init response")
		}
		uploadID = initXML.UploadID
		if opts.OnMultipartInit != nil {
			opts.OnMultipartInit(uploadID, bucket, object)
		}
	}

	// 2. Upload parts sequentially (constant memory, skips already-persisted parts on resume).
	f, err := os.Open(localPath)
	if err != nil {
		return nil, nil, meta, err
	}
	defer f.Close()

	var parts []ossCompletePart
	var uploaded int64
	buf := make([]byte, chunkSize)
	for partNum := 1; ; partNum++ {
		if partNum > 1 && midRapidCheck != nil && rapidInterval > 0 && time.Since(lastRapidCheck) >= rapidInterval {
			lastRapidCheck = time.Now()
			if hitRes, hit, _ := midRapidCheck(); hit {
				meta.parts = len(parts)
				meta.elapsed = time.Since(startedAt)
				return nil, &hitRes, meta, nil
			}
		}
		n, readErr := io.ReadFull(f, buf)
		if readErr == io.EOF && partNum > 1 {
			break
		}
		if readErr != nil && readErr != io.ErrUnexpectedEOF && readErr != io.EOF {
			return nil, nil, meta, readErr
		}
		if n == 0 && totalSize > 0 {
			break
		}
		if prevETag, done := completed[partNum]; done && prevETag != "" {
			if pm, hasPM := partMeta[partNum]; hasPM && pm.Size > 0 && (pm.Size != int64(n) || pm.Offset != uploaded) {
				// Stored part range does not match current file layout; re-upload this part.
			} else {
				parts = append(parts, ossCompletePart{PartNumber: partNum, ETag: prevETag})
				meta.resumed++
				uploaded += int64(n)
				if opts.OnProgress != nil {
					opts.OnProgress(uploaded, totalSize)
				}
				if totalSize == 0 || readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
					break
				}
				continue
			}
		}
		if partNum > 1 && time.Since(credsFetchedAt) >= ossCredsRefreshInterval {
			_ = refreshCreds()
		}
		subRes := fmt.Sprintf("?partNumber=%d&uploadId=%s", partNum, url.QueryEscape(uploadID))
		var etag string
		var partErr error
		refreshedForPart := false
		for attempt := 0; attempt < 3; attempt++ {
			bodyReader := &progressReader{
				r:     bytes.NewReader(buf[:n]),
				total: totalSize,
				base:  uploaded,
				onProgress: func(done, total int64) {
					if opts.OnPhase != nil {
						opts.OnPhase("uploading", done, total)
					}
					if opts.OnProgress != nil {
						opts.OnProgress(done, total)
					}
				},
			}
			partReq, err := http.NewRequestWithContext(ctx, http.MethodPut, objectBase+subRes, bodyReader)
			if err != nil {
				return nil, nil, meta, err
			}
			partReq.ContentLength = int64(n)
			partReq.Header.Set("Content-Type", "application/octet-stream")
			signOSSRequest(partReq, creds, canonObj+fmt.Sprintf("?partNumber=%d&uploadId=%s", partNum, uploadID), "application/octet-stream")
			partResp, err := c.uploadClient().Do(partReq)
			if err != nil {
				partErr = err
			} else {
				etag = partResp.Header.Get("ETag")
				errBody, _ := io.ReadAll(io.LimitReader(partResp.Body, 4096))
				_, _ = io.Copy(io.Discard, partResp.Body)
				_ = partResp.Body.Close()
				if partResp.StatusCode < 400 {
					partErr = nil
					break
				}
				partErr = &HTTPError{Code: partResp.StatusCode, Message: formatOSSError(fmt.Sprintf("OSS upload part %d failed", partNum), errBody)}
				if !refreshedForPart && isOSSTokenExpiredError(partErr) {
					refreshedForPart = true
					if rerr := refreshCreds(); rerr != nil {
						return nil, nil, meta, fmt.Errorf("%w (refresh STS credentials failed: %v)", partErr, rerr)
					}
					attempt--
					continue
				}
				if partResp.StatusCode < 500 && partResp.StatusCode != http.StatusTooManyRequests {
					return nil, nil, meta, partErr
				}
			}
			if attempt < 2 {
				select {
				case <-ctx.Done():
					return nil, nil, meta, ctx.Err()
				case <-time.After(time.Duration(attempt+1) * 500 * time.Millisecond):
				}
			}
		}
		if partErr != nil {
			return nil, nil, meta, partErr
		}
		if opts.OnPartDone != nil {
			opts.OnPartDone(partNum, etag, int64(n))
		}
		parts = append(parts, ossCompletePart{PartNumber: partNum, ETag: etag})
		uploaded += int64(n)
		if opts.OnProgress != nil {
			opts.OnProgress(uploaded, totalSize)
		}
		if totalSize == 0 || readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
			break
		}
	}
	meta.parts = len(parts)
	meta.elapsed = time.Since(startedAt)
	if totalSize > 0 && uploaded != totalSize {
		return nil, nil, meta, fmt.Errorf("OSS multipart upload coverage mismatch: uploaded %d != total %d", uploaded, totalSize)
	}
	for i, p := range parts {
		if p.PartNumber != i+1 || p.ETag == "" {
			return nil, nil, meta, fmt.Errorf("OSS multipart upload has invalid part sequence at index %d (part %d)", i, p.PartNumber)
		}
	}

	// 3. Complete multipart upload with 115 callback headers.
	if opts.OnPhase != nil {
		opts.OnPhase("completing", totalSize, totalSize)
	}
	payload, err := xml.Marshal(ossCompleteRequest{Parts: parts})
	if err != nil {
		return nil, nil, meta, err
	}
	subRes := fmt.Sprintf("?uploadId=%s", url.QueryEscape(uploadID))
	var doneResp *http.Response
	var doneBody []byte
	for doneAttempt := 0; doneAttempt < 2; doneAttempt++ {
		doneReq, err := http.NewRequestWithContext(ctx, http.MethodPost, objectBase+subRes, bytes.NewReader(payload))
		if err != nil {
			return nil, nil, meta, err
		}
		doneReq.Header.Set("Content-Type", "application/xml")
		if initRes.Callback != "" {
			doneReq.Header.Set("x-oss-callback", base64.StdEncoding.EncodeToString([]byte(initRes.Callback)))
		}
		if initRes.CallbackVar != "" {
			doneReq.Header.Set("x-oss-callback-var", base64.StdEncoding.EncodeToString([]byte(initRes.CallbackVar)))
		}
		signOSSRequest(doneReq, creds, canonObj+fmt.Sprintf("?uploadId=%s", uploadID), "application/xml")
		doneResp, err = c.uploadClient().Do(doneReq)
		if err != nil {
			return nil, nil, meta, err
		}
		doneBody, err = io.ReadAll(doneResp.Body)
		_ = doneResp.Body.Close()
		if err != nil {
			return nil, nil, meta, err
		}
		if doneAttempt == 0 && doneResp.StatusCode == http.StatusForbidden {
			doneErr := &HTTPError{Code: doneResp.StatusCode, Message: formatOSSError("OSS complete multipart failed", doneBody)}
			if isOSSTokenExpiredError(doneErr) {
				if rerr := refreshCreds(); rerr != nil {
					return nil, nil, meta, fmt.Errorf("%w (refresh STS credentials failed: %v)", doneErr, rerr)
				}
				continue
			}
		}
		break
	}
	meta.elapsed = time.Since(startedAt)
	// Aliyun OSS returns HTTP 203 (CallbackFailed) when parts merge on OSS but the
	// callback to 115 fails; treating anything outside 200/201 as an error prevents
	// silent data loss when local files are deleted after upload.
	if doneResp.StatusCode != http.StatusOK && doneResp.StatusCode != http.StatusCreated {
		return nil, nil, meta, &HTTPError{Code: doneResp.StatusCode, Message: formatOSSError("OSS complete multipart failed", doneBody)}
	}
	var cb map[string]any
	trimmedDone := bytes.TrimSpace(doneBody)
	if len(trimmedDone) > 0 && trimmedDone[0] == '{' {
		if err := json.Unmarshal(trimmedDone, &cb); err != nil {
			return nil, nil, meta, &HTTPError{Code: doneResp.StatusCode, Message: fmt.Sprintf("OSS complete multipart failed (invalid callback JSON): %v", err)}
		}
	} else if initRes.Callback != "" {
		return nil, nil, meta, &HTTPError{Code: doneResp.StatusCode, Message: formatOSSError("OSS complete multipart failed (callback returned non-JSON)", doneBody)}
	}
	return cb, nil, meta, nil
}

func ossObjectURL(endpoint, bucket, object string) string {
	ep := strings.TrimRight(endpoint, "/")
	obj := strings.TrimLeft(object, "/")
	if u, err := url.Parse(ep); err == nil && bucket != "" && !strings.HasPrefix(u.Host, bucket+".") {
		if !strings.Contains(u.Host, "127.0.0.1") && !strings.Contains(u.Host, "localhost") {
			u.Host = bucket + "." + u.Host
			return strings.TrimRight(u.String(), "/") + "/" + obj
		}
	}
	return ep + "/" + bucket + "/" + obj
}

func signOSSRequest(req *http.Request, creds OSSCredentials, canonicalResource, contentType string) {
	date := time.Now().UTC().Format(http.TimeFormat)
	req.Header.Set("Date", date)
	if creds.SecurityToken != "" {
		req.Header.Set("x-oss-security-token", creds.SecurityToken)
	}
	ossHeaderMap := make(map[string]string)
	var ossKeys []string
	for k, vals := range req.Header {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-oss-") {
			if _, exists := ossHeaderMap[lk]; !exists {
				ossKeys = append(ossKeys, lk)
			}
			ossHeaderMap[lk] = strings.TrimSpace(strings.Join(vals, ","))
		}
	}
	// Aliyun OSS V1 requires sorting strictly by lowercase header name; sorting "name:value"
	// puts '-' (45) before ':' (58), incorrectly ordering x-oss-callback-var before x-oss-callback.
	sort.Strings(ossKeys)
	var canonOSS strings.Builder
	for _, lk := range ossKeys {
		canonOSS.WriteString(lk)
		canonOSS.WriteByte(':')
		canonOSS.WriteString(ossHeaderMap[lk])
		canonOSS.WriteByte('\n')
	}
	stringToSign := req.Method + "\n\n" + contentType + "\n" + date + "\n" + canonOSS.String() + canonicalResource
	mac := hmac.New(sha1.New, []byte(creds.AccessKeySecret))
	_, _ = mac.Write([]byte(stringToSign))
	sig := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	req.Header.Set("Authorization", "OSS "+creds.AccessKeyID+":"+sig)
}
