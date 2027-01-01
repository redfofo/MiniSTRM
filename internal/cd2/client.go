package cd2

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"golang.org/x/net/http2"
)

const (
	servicePrefix = "/clouddrive.CloudDriveFileSrv/"

	// DefaultWriteChunkSize stays well below gRPC's standard 4 MiB max receive message size.
	DefaultWriteChunkSize = 1 * 1024 * 1024
	maxWriteChunkSize     = 2 * 1024 * 1024
	maxGRPCFrameSize      = 32 * 1024 * 1024
)

// SystemInfo summarizes CloudDrive2 GetSystemInfo response.
type SystemInfo struct {
	IsLogin       bool   `json:"is_login"`
	UserName      string `json:"user_name"`
	FullUserName  string `json:"full_user_name,omitempty"`
	SystemReady   bool   `json:"system_ready"`
	SystemMessage string `json:"system_message,omitempty"`
	HasError      bool   `json:"has_error,omitempty"`
}

// FileOperationResult maps clouddrive.FileOperationResult.
type FileOperationResult struct {
	Success         bool
	ErrorMessage    string
	ResultFilePaths []string
}

// FileItem represents one directory or file entry returned by CloudDrive2.
type FileItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	FullPath    string `json:"full_path"`
	Size        int64  `json:"size"`
	IsDirectory bool   `json:"is_directory"`
	IsCloudRoot bool   `json:"is_cloud_root,omitempty"`
	IsCloudDir  bool   `json:"is_cloud_dir,omitempty"`
}

// UploadOptions configures CloudDrive2 file upload behavior.
type UploadOptions struct {
	ChunkSize         int
	UploadImmediately bool
	OnPhase           func(phase string, done, total int64)
}

// UploadResult reports the completed CloudDrive2 upload.
type UploadResult struct {
	FileHandle     uint64 `json:"file_handle"`
	BytesWritten   uint64 `json:"bytes_written"`
	ConfirmedBytes uint64 `json:"confirmed_bytes"`
	SentBytes      uint64 `json:"sent_bytes"`
	RemotePath     string `json:"remote_path"`
}

// ErrIncompleteUpload indicates CloudDrive2 did not confirm all bytes of the uploaded file.
var ErrIncompleteUpload = errors.New("CloudDrive2 未确认全部写入字节")

// StatusError represents a non-zero gRPC status returned by CloudDrive2.
type StatusError struct {
	Code    string
	Message string
}

func (e *StatusError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("CloudDrive2 gRPC 错误 (%s): %s", e.Code, e.Message)
	}
	return fmt.Sprintf("CloudDrive2 gRPC 错误 (%s)", e.Code)
}

// Client speaks native gRPC over HTTP/2 (h2c or TLS h2) to a CloudDrive2 server.
type Client struct {
	baseURL    string
	apiToken   string
	httpClient *http.Client
}

// NormalizeBaseURL validates and normalizes a CloudDrive2 API base URL (e.g. http://127.0.0.1:19798).
func NormalizeBaseURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", nil
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("无效的 CloudDrive2 API 地址: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("CloudDrive2 API 地址必须是合法的 http:// 或 https:// URL")
	}
	return u.Scheme + "://" + u.Host + strings.TrimRight(u.Path, "/"), nil
}

// NewClient constructs a CloudDrive2 gRPC client.
func NewClient(baseURL, apiToken string) (*Client, error) {
	norm, err := NormalizeBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	if norm == "" {
		return nil, fmt.Errorf("未配置 CloudDrive2 API 地址")
	}
	u, _ := url.Parse(norm)
	var transport http.RoundTripper
	if strings.EqualFold(u.Scheme, "https") {
		transport = &http2.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
			},
			ReadIdleTimeout: 30 * time.Second,
			PingTimeout:     15 * time.Second,
		}
	} else {
		transport = &http2.Transport{
			AllowHTTP: true,
			DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, network, addr)
			},
			ReadIdleTimeout: 30 * time.Second,
			PingTimeout:     15 * time.Second,
		}
	}
	return &Client{
		baseURL:    norm,
		apiToken:   strings.TrimSpace(apiToken),
		httpClient: &http.Client{Transport: transport},
	}, nil
}

// CloseIdleConnections releases idle HTTP/2 connections held by this client.
func (c *Client) CloseIdleConnections() {
	if c != nil && c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
}

// GetSystemInfo verifies connectivity and login state against CloudDrive2.
func (c *Client) GetSystemInfo(ctx context.Context) (SystemInfo, error) {
	raw, err := c.unaryCall(ctx, "GetSystemInfo", nil)
	if err != nil {
		return SystemInfo{}, err
	}
	return decodeSystemInfo(raw)
}

// ListFolders returns direct subdirectories under remotePath via server-streaming GetSubFiles.
func (c *Client) ListFolders(ctx context.Context, remotePath string, forceRefresh bool) ([]FileItem, error) {
	target := cleanCD2Path(remotePath)
	reqBytes := encodeListSubFileRequest(target, forceRefresh)
	resp, err := c.doGRPC(ctx, "GetSubFiles", bytes.NewReader(frameMessage(reqBytes)))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, readHTTPError(resp)
	}
	var dirs []FileItem
	seen := make(map[string]struct{})
	for {
		msg, err := readFrame(resp.Body)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("读取 CloudDrive2 目录流失败: %w", err)
		}
		items, err := decodeSubFilesReply(msg)
		if err != nil {
			return nil, fmt.Errorf("解析 CloudDrive2 目录数据失败: %w", err)
		}
		for _, it := range items {
			if !it.IsDirectory || it.Name == "" {
				continue
			}
			full := it.FullPath
			if full == "" {
				full = joinCD2Path(target, it.Name)
			} else {
				full = cleanCD2Path(full)
			}
			if _, dup := seen[full]; dup {
				continue
			}
			seen[full] = struct{}{}
			it.FullPath = full
			dirs = append(dirs, it)
		}
	}
	if err := checkGRPCStatus(resp); err != nil {
		return nil, err
	}
	sort.Slice(dirs, func(i, j int) bool {
		return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name)
	})
	return dirs, nil
}

// CreateFolder creates a single directory under parentPath.
func (c *Client) CreateFolder(ctx context.Context, parentPath, folderName string) (FileOperationResult, error) {
	raw, err := c.unaryCall(ctx, "CreateFolder", encodeCreateFolderRequest(cleanCD2Path(parentPath), folderName))
	if err != nil {
		return FileOperationResult{}, err
	}
	_, opRes, err := decodeCreateFolderResult(raw)
	if err != nil {
		return FileOperationResult{}, err
	}
	return opRes, nil
}

// EnsurePath verifies the cloud root exists and creates any missing subdirectories along remoteDir.
func (c *Client) EnsurePath(ctx context.Context, remoteDir string, cache map[string]struct{}) error {
	norm := cleanCD2Path(remoteDir)
	if norm == "/" {
		return fmt.Errorf("不能直接上传到 CloudDrive2 根目录 '/'，请选择具体的云盘目录")
	}
	if cache != nil {
		if _, ok := cache[norm]; ok {
			return nil
		}
	}
	parts := strings.Split(strings.Trim(norm, "/"), "/")
	cur := "/"
	for i, seg := range parts {
		next := joinCD2Path(cur, seg)
		if cache != nil {
			if _, ok := cache[next]; ok {
				cur = next
				continue
			}
		}
		children, err := c.ListFolders(ctx, cur, false)
		if err != nil {
			return err
		}
		found := false
		for _, ch := range children {
			if ch.Name == seg {
				found = true
				break
			}
		}
		if !found {
			if i == 0 {
				return fmt.Errorf("CloudDrive2 中未找到云盘根目录 /%s", seg)
			}
			opRes, err := c.CreateFolder(ctx, cur, seg)
			if err != nil {
				return fmt.Errorf("创建 CloudDrive2 目录 %s 失败: %w", next, err)
			}
			if !opRes.Success && !looksLikeAlreadyExists(opRes.ErrorMessage) {
				return fmt.Errorf("创建 CloudDrive2 目录 %s 失败: %s", next, opRes.ErrorMessage)
			}
		}
		if cache != nil {
			cache[next] = struct{}{}
		}
		cur = next
	}
	return nil
}

// CreateFile opens a new file for writing in CloudDrive2 and returns its fileHandle.
func (c *Client) CreateFile(ctx context.Context, parentPath, fileName string) (uint64, error) {
	raw, err := c.unaryCall(ctx, "CreateFile", encodeCreateFileRequest(cleanCD2Path(parentPath), fileName))
	if err != nil {
		return 0, err
	}
	handle, err := decodeCreateFileResult(raw)
	if err != nil {
		return 0, err
	}
	if handle == 0 {
		return 0, fmt.Errorf("CloudDrive2 CreateFile 未返回有效文件句柄")
	}
	return handle, nil
}

// CloseFile closes an open file handle and optionally triggers immediate cloud upload.
func (c *Client) CloseFile(ctx context.Context, fileHandle uint64, uploadImmediately bool) error {
	raw, err := c.unaryCall(ctx, "CloseFile", encodeCloseFileRequest(fileHandle, uploadImmediately))
	if err != nil {
		return err
	}
	opRes, err := decodeFileOperationResult(raw)
	if err != nil {
		return err
	}
	if !opRes.Success {
		if opRes.ErrorMessage != "" {
			return fmt.Errorf("CloudDrive2 CloseFile 失败: %s", opRes.ErrorMessage)
		}
		return fmt.Errorf("CloudDrive2 CloseFile 返回失败")
	}
	return nil
}

// UploadFile creates, streams via WriteToFileStream, and closes a file in CloudDrive2.
func (c *Client) UploadFile(ctx context.Context, localPath, remoteDir, fileName string, opts UploadOptions) (UploadResult, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return UploadResult{}, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return UploadResult{}, err
	}
	totalSize := info.Size()
	parent := cleanCD2Path(remoteDir)
	fullRemote := joinCD2Path(parent, fileName)

	chunkSize := opts.ChunkSize
	if chunkSize <= 0 {
		chunkSize = DefaultWriteChunkSize
	}
	if chunkSize > maxWriteChunkSize {
		chunkSize = maxWriteChunkSize
	}

	report := func(phase string, done int64) {
		if opts.OnPhase != nil {
			opts.OnPhase(phase, done, totalSize)
		}
	}

	handle, err := c.CreateFile(ctx, parent, fileName)
	if err != nil {
		return UploadResult{}, fmt.Errorf("CloudDrive2 CreateFile(%s) 失败: %w", fullRemote, err)
	}

	var confirmedBytes uint64
	var sentBytes uint64
	if totalSize > 0 {
		report("uploading", 0)
		written, sent, err := c.streamFileChunks(ctx, handle, f, totalSize, chunkSize, func(done int64) {
			report("uploading", done)
		})
		if err != nil {
			// Best-effort handle cleanup so CloudDrive2 does not leak an open write handle.
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			_ = c.CloseFile(cleanupCtx, handle, false)
			cancel()
			return UploadResult{}, fmt.Errorf("CloudDrive2 WriteToFileStream(%s) 失败: %w", fullRemote, err)
		}
		confirmedBytes = written
		sentBytes = sent
		if sentBytes != uint64(totalSize) || confirmedBytes != uint64(totalSize) {
			// Attempt to close handle cleanly without committing an incomplete immediate upload.
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			_ = c.CloseFile(cleanupCtx, handle, false)
			cancel()
			return UploadResult{
				FileHandle:     handle,
				BytesWritten:   confirmedBytes,
				ConfirmedBytes: confirmedBytes,
				SentBytes:      sentBytes,
				RemotePath:     fullRemote,
			}, fmt.Errorf("%w: sent=%d confirmed=%d expected=%d (%s)", ErrIncompleteUpload, sentBytes, confirmedBytes, totalSize, fullRemote)
		}
	}

	report("completing", totalSize)
	if err := c.CloseFile(ctx, handle, opts.UploadImmediately); err != nil {
		return UploadResult{}, fmt.Errorf("CloudDrive2 CloseFile(%s) 失败: %w", fullRemote, err)
	}
	return UploadResult{
		FileHandle:     handle,
		BytesWritten:   confirmedBytes,
		ConfirmedBytes: confirmedBytes,
		SentBytes:      sentBytes,
		RemotePath:     fullRemote,
	}, nil
}

func (c *Client) streamFileChunks(
	ctx context.Context,
	fileHandle uint64,
	r io.Reader,
	totalSize int64,
	chunkSize int,
	onProgress func(done int64),
) (uint64, uint64, error) {
	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	var sent uint64

	go func() {
		buf := make([]byte, chunkSize)
		var offset uint64
		for {
			if err := ctx.Err(); err != nil {
				_ = pw.CloseWithError(err)
				errCh <- err
				return
			}
			n, rerr := r.Read(buf)
			if n > 0 {
				msg := encodeWriteFileRequest(fileHandle, offset, buf[:n], false, false)
				if _, werr := pw.Write(frameMessage(msg)); werr != nil {
					errCh <- werr
					return
				}
				offset += uint64(n)
				sent = offset
				if onProgress != nil {
					onProgress(int64(offset))
				}
			}
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				_ = pw.CloseWithError(rerr)
				errCh <- rerr
				return
			}
		}
		_ = pw.Close()
		errCh <- nil
	}()

	resp, err := c.doGRPC(ctx, "WriteToFileStream", pr)
	if err != nil {
		_ = pr.CloseWithError(err)
		<-errCh
		return 0, sent, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_ = pr.CloseWithError(errors.New("http error"))
		<-errCh
		return 0, sent, readHTTPError(resp)
	}
	msg, rerr := readSingleMessage(resp.Body)
	if rerr != nil {
		_ = pr.CloseWithError(rerr)
	} else {
		_ = pr.Close()
	}
	writeErr := <-errCh
	if rerr != nil {
		if statusErr := checkGRPCStatus(resp); statusErr != nil {
			return 0, sent, statusErr
		}
		if writeErr != nil {
			return 0, sent, writeErr
		}
		return 0, sent, rerr
	}
	if err := checkGRPCStatus(resp); err != nil {
		return 0, sent, err
	}
	if writeErr != nil {
		return 0, sent, writeErr
	}
	written, err := decodeWriteFileResult(msg)
	if err != nil {
		return 0, sent, err
	}
	return written, sent, nil
}

func (c *Client) unaryCall(ctx context.Context, method string, payload []byte) ([]byte, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
	}
	resp, err := c.doGRPC(ctx, method, bytes.NewReader(frameMessage(payload)))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, readHTTPError(resp)
	}
	msg, err := readSingleMessage(resp.Body)
	if err != nil {
		if statusErr := checkGRPCStatus(resp); statusErr != nil {
			return nil, statusErr
		}
		return nil, err
	}
	if err := checkGRPCStatus(resp); err != nil {
		return nil, err
	}
	return msg, nil
}

func (c *Client) doGRPC(ctx context.Context, method string, body io.Reader) (*http.Response, error) {
	endpoint := c.baseURL + servicePrefix + method
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("TE", "trailers")
	req.Header.Set("User-Agent", "MiniSTRM-CD2/1.0")
	if c.apiToken != "" {
		req.Header.Set("authorization", "Bearer "+c.apiToken)
	}
	return c.httpClient.Do(req)
}

func frameMessage(payload []byte) []byte {
	out := make([]byte, 5+len(payload))
	out[0] = 0 // uncompressed
	binary.BigEndian.PutUint32(out[1:5], uint32(len(payload)))
	copy(out[5:], payload)
	return out
}

func readFrame(r io.Reader) ([]byte, error) {
	var hdr [5]byte
	_, err := io.ReadFull(r, hdr[:])
	if err != nil {
		return nil, err
	}
	if hdr[0] != 0 {
		return nil, fmt.Errorf("unsupported compressed gRPC frame flag: %d", hdr[0])
	}
	length := binary.BigEndian.Uint32(hdr[1:5])
	if length > maxGRPCFrameSize {
		return nil, fmt.Errorf("gRPC frame too large: %d bytes", length)
	}
	msg := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(r, msg); err != nil {
			return nil, err
		}
	}
	return msg, nil
}

func readSingleMessage(r io.Reader) ([]byte, error) {
	msg, err := readFrame(r)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.EOF
		}
		return nil, err
	}
	// Drain any remaining bytes so HTTP/2 trailers are parsed.
	_, _ = io.Copy(io.Discard, r)
	return msg, nil
}

func checkGRPCStatus(resp *http.Response) error {
	status := resp.Trailer.Get("Grpc-Status")
	msg := resp.Trailer.Get("Grpc-Message")
	if status == "" {
		status = resp.Header.Get("Grpc-Status")
		msg = resp.Header.Get("Grpc-Message")
	}
	if status == "" {
		return fmt.Errorf("CloudDrive2 响应缺少 grpc-status，请确认目标地址支持原生 gRPC (HTTP/2)")
	}
	if status == "0" {
		return nil
	}
	if unesc, err := url.PathUnescape(msg); err == nil {
		msg = unesc
	}
	return &StatusError{Code: status, Message: msg}
}

func readHTTPError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	msg := strings.TrimSpace(string(body))
	if msg != "" {
		return fmt.Errorf("CloudDrive2 HTTP %d: %s", resp.StatusCode, msg)
	}
	return fmt.Errorf("CloudDrive2 HTTP %d", resp.StatusCode)
}

func cleanCD2Path(raw string) string {
	p := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if p == "" || p == "/" {
		return "/"
	}
	parts := strings.Split(p, "/")
	cleaned := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			if len(cleaned) > 0 {
				cleaned = cleaned[:len(cleaned)-1]
			}
			continue
		}
		cleaned = append(cleaned, part)
	}
	if len(cleaned) == 0 {
		return "/"
	}
	return "/" + strings.Join(cleaned, "/")
}

func joinCD2Path(parent, name string) string {
	if parent == "/" || parent == "" {
		return "/" + strings.TrimLeft(name, "/")
	}
	return path.Join(cleanCD2Path(parent), name)
}

func looksLikeAlreadyExists(msg string) bool {
	low := strings.ToLower(msg)
	return strings.Contains(low, "exist") || strings.Contains(low, "已存在")
}
