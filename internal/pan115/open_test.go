package pan115

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestOpenAPIPKCEAuthRefreshAndFileOps(t *testing.T) {
	var challengeSeen string
	var statusCalls, refreshCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/authDeviceCode":
			_ = r.ParseForm()
			if r.FormValue("client_id") != "100195125" {
				t.Errorf("unexpected client_id: %q", r.FormValue("client_id"))
			}
			challengeSeen = r.FormValue("code_challenge")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data":  map[string]any{"uid": "qr_u1", "time": "123", "sign": "sig1", "qrcode": "https://115.com/scan/dg-qr_u1"},
			})
		case "/get/status/":
			if statusCalls.Add(1) == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{"status": 1}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{"status": 2}})
		case "/open/deviceCodeToToken":
			_ = r.ParseForm()
			verifier := r.FormValue("code_verifier")
			sum := sha256.Sum256([]byte(verifier))
			wantChallenge := base64.StdEncoding.EncodeToString(sum[:])
			if wantChallenge != challengeSeen {
				t.Errorf("PKCE mismatch: verifier hash %q != challenge %q", wantChallenge, challengeSeen)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data":  map[string]any{"access_token": "tok_init", "refresh_token": "rt_init", "expires_in": 7200},
			})
		case "/open/refreshToken":
			refreshCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data":  map[string]any{"access_token": "tok_new", "refresh_token": "rt_new", "expires_in": 7200},
			})
		case "/open/ufile/files":
			if r.Header.Get("Authorization") != "Bearer tok_new" {
				t.Errorf("expected refreshed Bearer token, got %q", r.Header.Get("Authorization"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "count": 1,
				"data": []any{map[string]any{"fid": "f1", "pid": "0", "fn": "Demo.mkv", "pc": "pc1", "fs": 100}},
			})
		case "/open/ufile/downurl":
			_ = r.ParseForm()
			if r.FormValue("pick_code") != "pc1" {
				t.Errorf("expected pick_code param, got %v", r.Form)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data":  map[string]any{"url": map[string]any{"url": "https://open-cdn.example/pc1"}},
			})
		case "/open/upload/init":
			_ = r.ParseForm()
			if r.Header.Get("Authorization") != "Bearer tok_new" || r.FormValue("file_name") == "" {
				t.Errorf("invalid open upload init request: auth=%q form=%v", r.Header.Get("Authorization"), r.Form)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 2, "fileid": "f_open_up", "pickcode": "pc_open_up"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mgr := NewOpenAuthManager(srv.Client(), srv.URL)
	sess, err := mgr.Start(context.Background(), "100195125", "OpenMain", "main", "/ministrm/临时")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := mgr.Poll(context.Background(), sess.Token); err != nil {
		t.Fatalf("Poll 1: %v", err)
	}
	polled, err := mgr.Poll(context.Background(), sess.Token)
	if err != nil || polled.Status != "authorized" || polled.Tokens.AccessToken != "tok_init" {
		t.Fatalf("Poll 2 unexpected: %+v err=%v", polled, err)
	}

	var savedAccess, savedRefresh string
	c := NewOpenClient("100195125", polled.Tokens.AccessToken, polled.Tokens.RefreshToken, 1, // force expired -> auto refresh
		WithEndpoints(Endpoints{ProAPI: srv.URL, QRAPI: srv.URL}),
		WithOpenToken("100195125", polled.Tokens.AccessToken, polled.Tokens.RefreshToken, 1, func(a, r string, _ int64) {
			savedAccess, savedRefresh = a, r
		}),
	)
	items, _, err := c.ListFolder(context.Background(), "0", 0, 100)
	if err != nil || len(items) != 1 || !strings.EqualFold(items[0].PickCode, "pc1") {
		t.Fatalf("ListFolder open: %+v err=%v", items, err)
	}
	if refreshCalls.Load() != 1 || savedAccess != "tok_new" || savedRefresh != "rt_new" {
		t.Fatalf("expected auto refresh callback, calls=%d access=%q refresh=%q", refreshCalls.Load(), savedAccess, savedRefresh)
	}
	link, err := c.DownloadLink(context.Background(), "pc1", "Infuse/8")
	if err != nil || link.URL != "https://open-cdn.example/pc1" {
		t.Fatalf("DownloadLink open: %+v err=%v", link, err)
	}
}

func TestNormalizeFileFolderDetection(t *testing.T) {
	openDir := NormalizeFile(map[string]any{
		"fid": "3536137016330683700", "pid": "0", "fn": "云下载", "fc": "0", "pc": "pc_dir",
	}, "0")
	if !openDir.IsDir || openDir.FileID != "3536137016330683700" || openDir.Name != "云下载" {
		t.Fatalf("expected Open API folder with fc='0' to be dir, got %+v", openDir)
	}

	openFile := NormalizeFile(map[string]any{
		"fid": "999", "pid": "0", "fn": "Movie.mkv", "fc": "1", "fs": 1024, "pc": "pc_file",
	}, "0")
	if openFile.IsDir || openFile.Size != 1024 {
		t.Fatalf("expected Open API file with fc='1' to not be dir, got %+v", openFile)
	}

	cookieDir := NormalizeFile(map[string]any{
		"cid": "3536137016330683700", "pid": "0", "n": "云下载", "fc": float64(0), "pc": "pc_dir",
	}, "0")
	if !cookieDir.IsDir || cookieDir.FileID != "3536137016330683700" || cookieDir.Name != "云下载" {
		t.Fatalf("expected Cookie folder to be dir, got %+v", cookieDir)
	}
}

func TestOpenAPIUploadInitDataEnvelopeAndPreID(t *testing.T) {
	payload := make([]byte, 200*1024)
	for i := range payload {
		payload[i] = byte(i % 251)
	}
	preSum := sha1.Sum(payload[:128*1024])
	wantPreID := strings.ToUpper(hex.EncodeToString(preSum[:]))
	fullSum := sha1.Sum(payload)
	wantFileID := strings.ToUpper(hex.EncodeToString(fullSum[:]))

	localFile := filepath.Join(t.TempDir(), "sample.mkv")
	if err := os.WriteFile(localFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	var initCalls atomic.Int32
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open/upload/init":
			_ = r.ParseForm()
			if r.FormValue("preid") != wantPreID {
				t.Errorf("preid mismatch: got %q want %q", r.FormValue("preid"), wantPreID)
			}
			if r.FormValue("fileid") != wantFileID {
				t.Errorf("fileid mismatch: got %q want %q", r.FormValue("fileid"), wantFileID)
			}
			call := initCalls.Add(1)
			if call == 1 {
				if r.Form.Has("sign_key") || r.Form.Has("sign_val") {
					t.Errorf("unexpected empty sign_key/sign_val on initial call: %v", r.Form)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true, "code": 0, "message": "",
					"data": map[string]any{
						"status":     7,
						"sign_key":   "sk1",
						"sign_check": "0-15",
					},
				})
				return
			}
			wantRange := sha1.Sum(payload[:16])
			wantSignVal := strings.ToUpper(hex.EncodeToString(wantRange[:]))
			if r.FormValue("sign_key") != "sk1" || r.FormValue("sign_val") != wantSignVal {
				t.Errorf("unexpected challenge response: sign_key=%q sign_val=%q want=%q", r.FormValue("sign_key"), r.FormValue("sign_val"), wantSignVal)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "code": 0, "message": "",
				"data": map[string]any{
					"status": 1,
					"bucket": "fhnfile",
					"object": "obj1",
					"callback": map[string]any{
						"callback":     `{"callbackUrl":"https://uplb.115.com/3.0/completeupload.php"}`,
						"callback_var": `{"x:user_id":"1"}`,
					},
				},
			})
		case r.URL.Path == "/open/upload/get_token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "code": 0, "message": "",
				"data": map[string]any{
					"endpoint":        srvURL + "/oss",
					"AccessKeyId":     "ak",
					"AccessKeySecret": "sk",
					"SecurityToken":   "st",
				},
			})
		case strings.HasPrefix(r.URL.Path, "/oss/fhnfile/obj1"):
			switch {
			case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
				w.Header().Set("Content-Type", "application/xml")
				_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>up-open-1</UploadId></InitiateMultipartUploadResult>`)
			case r.Method == http.MethodPut:
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("ETag", `"etag-open-1"`)
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodPost && r.URL.Query().Get("uploadId") == "up-open-1":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true,
					"data":  map[string]any{"file_id": "fid-open-1", "pick_code": "pc-open-1"},
				})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	c := NewOpenClient("100195135", "tok", "", time.Now().Add(time.Hour).Unix(), WithEndpoints(Endpoints{ProAPI: srv.URL}))
	res, err := c.UploadFile(context.Background(), localFile, "0", "sample.mkv", UploadOptions{ChunkSize: 128 * 1024})
	if err != nil {
		t.Fatalf("UploadFile open envelope: %v", err)
	}
	if res.InstantHit || res.FileID != "fid-open-1" || res.PickCode != "pc-open-1" {
		t.Fatalf("unexpected open upload result: %+v", res)
	}
}

func TestUploadFilePreservesFallbackError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/upload/init":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": false, "errno": 99, "message": "open boom"})
		case "/4.0/initupload.php":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 4, "statusmsg": "sig invalid"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	localFile := filepath.Join(t.TempDir(), "tiny.mkv")
	if err := os.WriteFile(localFile, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	ep := Endpoints{ProAPI: srv.URL, UplbAPI: srv.URL}
	openCli := NewOpenClient("100195135", "tok", "", time.Now().Add(time.Hour).Unix(), WithEndpoints(ep))
	cookieCli := NewClient("UID=123_A1_1", WithEndpoints(ep))
	cli := NewStrategyClient(StrategyOpenFirst, cookieCli, openCli)
	_, err := cli.UploadFile(context.Background(), localFile, "0", "tiny.mkv", UploadOptions{})
	if err == nil || !strings.Contains(err.Error(), "open boom") || !strings.Contains(err.Error(), "sig invalid") {
		t.Fatalf("expected combined primary+fallback error, got: %v", err)
	}
}

func TestSharedOpenTokenRefreshDeduplicatesConcurrentClients(t *testing.T) {
	var refreshCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/refreshToken":
			refreshCalls.Add(1)
			time.Sleep(40 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"access_token":  "fresh-access",
					"refresh_token": "fresh-refresh",
					"expires_in":    7200,
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	var onRefreshCalls atomic.Int32
	tokens := make([]string, 5)
	errs := make([]error, 5)
	for i := range 5 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			c := NewOpenClient("app", "stale-access", "shared-rt", 1,
				WithEndpoints(Endpoints{QRAPI: srv.URL}),
				WithOpenToken("app", "stale-access", "shared-rt", 1, func(a, r string, _ int64) {
					onRefreshCalls.Add(1)
				}),
			)
			tokens[idx], errs[idx] = c.ensureAccessToken(context.Background())
		}(i)
	}
	wg.Wait()

	for i := range 5 {
		if errs[i] != nil {
			t.Fatalf("client %d refresh failed: %v", i, errs[i])
		}
		if tokens[i] != "fresh-access" {
			t.Fatalf("client %d got token %q, want fresh-access", i, tokens[i])
		}
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 /open/refreshToken call, got %d", got)
	}
	if got := onRefreshCalls.Load(); got != 1 {
		t.Fatalf("expected onRefresh called once, got %d", got)
	}
}

func TestUploadFileSkipsFallbackOnMissingLocalFile(t *testing.T) {
	var initCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		initCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	ep := Endpoints{ProAPI: srv.URL, UplbAPI: srv.URL}
	openCli := NewOpenClient("100195135", "tok", "", time.Now().Add(time.Hour).Unix(), WithEndpoints(ep))
	cookieCli := NewClient("UID=123_A1_1", WithEndpoints(ep))
	cli := NewStrategyClient(StrategyOpenFirst, cookieCli, openCli)

	missing := filepath.Join(t.TempDir(), "gone.mkv")
	_, err := cli.UploadFile(context.Background(), missing, "0", "gone.mkv", UploadOptions{})
	if err == nil {
		t.Fatal("expected error for missing file")
	}
	if strings.Contains(err.Error(), "fallback failed") {
		t.Fatalf("expected no fallback on missing local file, got: %v", err)
	}
	if initCalls.Load() != 0 {
		t.Fatalf("expected 0 API calls for missing local file, got %d", initCalls.Load())
	}
}

func TestUploadOSSCompleteErrorIncludesDetailsAndIgnoresMismatchedResume(t *testing.T) {
	localFile := filepath.Join(t.TempDir(), "ep.mkv")
	if err := os.WriteFile(localFile, []byte("hello world"), 0o644); err != nil {
		t.Fatal(err)
	}
	var ossInitCalls atomic.Int32
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open/upload/init":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"status": 1, "bucket": "bkt-new", "object": "obj/new",
				},
			})
		case r.URL.Path == "/open/upload/get_token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"endpoint": srvURL + "/oss", "AccessKeyId": "ak", "AccessKeySecret": "sk", "SecurityToken": "st",
				},
			})
		case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
			ossInitCalls.Add(1)
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>fresh-up-id</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut:
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("ETag", `"etag-1"`)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Query().Get("uploadId") == "fresh-up-id":
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<Error><Code>SecurityTokenExpired</Code><Message>token expired</Message></Error>`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	c := NewOpenClient("app", "tok", "", time.Now().Add(time.Hour).Unix(), WithEndpoints(Endpoints{ProAPI: srv.URL}))
	_, err := c.UploadFile(context.Background(), localFile, "0", "ep.mkv", UploadOptions{
		Resume: &UploadResumeState{
			UploadID:       "old-up-id",
			Bucket:         "bkt-old",
			Object:         "obj/old",
			CompletedParts: map[int]string{1: `"old-etag"`},
		},
	})
	if err == nil {
		t.Fatal("expected 403 error from complete multipart")
	}
	if ossInitCalls.Load() != 1 {
		t.Fatalf("expected fresh multipart init when resume bucket/object mismatch, got %d", ossInitCalls.Load())
	}
	if !strings.Contains(err.Error(), "SecurityTokenExpired") || !strings.Contains(err.Error(), "token expired") {
		t.Fatalf("expected parsed OSS XML error details, got: %v", err)
	}
	if IsAuthError(err) {
		t.Fatalf("OSS error must not be classified as 115 account auth error: %v", err)
	}
}

func TestSignOSSRequestSortsHeadersByName(t *testing.T) {
	req, err := http.NewRequest(http.MethodPost, "https://bkt.oss.example/obj?uploadId=abc", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/xml")
	cb := base64.StdEncoding.EncodeToString([]byte(`{"callbackUrl":"https://cb.example"}`))
	cbVar := base64.StdEncoding.EncodeToString([]byte(`{"x:user_id":"1"}`))
	req.Header.Set("x-oss-callback", cb)
	req.Header.Set("x-oss-callback-var", cbVar)

	creds := OSSCredentials{
		AccessKeyID:     "ak",
		AccessKeySecret: "sk",
		SecurityToken:   "st",
	}
	signOSSRequest(req, creds, "/bkt/obj?uploadId=abc", "application/xml")

	// Per Aliyun OSS V1 spec, header names must sort strictly by lowercase name:
	// x-oss-callback < x-oss-callback-var < x-oss-security-token.
	canonOSS := "x-oss-callback:" + cb + "\n" +
		"x-oss-callback-var:" + cbVar + "\n" +
		"x-oss-security-token:st\n"
	stringToSign := "POST\n\napplication/xml\n" + req.Header.Get("Date") + "\n" + canonOSS + "/bkt/obj?uploadId=abc"
	mac := hmac.New(sha1.New, []byte("sk"))
	_, _ = mac.Write([]byte(stringToSign))
	wantAuth := "OSS ak:" + base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if got := req.Header.Get("Authorization"); got != wantAuth {
		t.Fatalf("Authorization mismatch:\n got: %s\nwant: %s", got, wantAuth)
	}
}

func TestIsAuthErrorIgnoresOSSErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"oss signature mismatch", &HTTPError{Code: http.StatusForbidden, Message: "OSS complete multipart failed [SignatureDoesNotMatch]: mismatch"}, false},
		{"oss security token expired", &HTTPError{Code: http.StatusForbidden, Message: "OSS complete multipart failed [SecurityTokenExpired]: token expired"}, false},
		{"wrapped oss error with fallback", func() error {
			return errWrap(&HTTPError{Code: http.StatusForbidden, Message: "OSS complete multipart failed [SignatureDoesNotMatch]: mismatch"}, "fallback failed: 115 upload init failed (status=4 msg=sig invalid)")
		}(), false},
		{"real 115 403", &HTTPError{Code: http.StatusForbidden, Message: "Forbidden"}, true},
	}
	for _, tc := range cases {
		if got := IsAuthError(tc.err); got != tc.want {
			t.Fatalf("%s: IsAuthError(%v)=%v want %v", tc.name, tc.err, got, tc.want)
		}
	}
}

func errWrap(err error, suffix string) error {
	return &wrappedTestErr{err: err, suffix: suffix}
}

type wrappedTestErr struct {
	err    error
	suffix string
}

func (e *wrappedTestErr) Error() string { return e.err.Error() + " (" + e.suffix + ")" }
func (e *wrappedTestErr) Unwrap() error { return e.err }
