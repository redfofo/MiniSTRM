package pan115

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestUploadMultipartIgnoresInitPickCodeAndResolvesViaFolderList(t *testing.T) {
	payload := []byte("hello-multipart-resolve-test")
	localFile := filepath.Join(t.TempDir(), "Demo.S01E01.mkv")
	if err := os.WriteFile(localFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha1.Sum(payload)
	wantSHA1 := strings.ToUpper(hex.EncodeToString(sum[:]))
	const initSessionID = "6b364b60070bcb14c8628dfa"

	var srvURL string
	var listCalled bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/4.0/initupload.php":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":   1,
				"pickcode": initSessionID,
				"bucket":   "bkt",
				"object":   "obj/demo.mkv",
				"callback": map[string]any{"callback": `{"callbackUrl":"https://cb.115.com"}`, "callback_var": `{"x:uid":"1"}`},
			})
		case "/3.0/getuploadinfo.php":
			_ = json.NewEncoder(w).Encode(map[string]any{"endpoint": srvURL + "/oss", "gettokenurl": srvURL + "/3.0/gettoken.php"})
		case "/3.0/gettoken.php":
			_ = json.NewEncoder(w).Encode(map[string]any{"AccessKeyId": "ak", "AccessKeySecret": "sk", "SecurityToken": "st"})
		case "/oss/bkt/obj/demo.mkv":
			switch {
			case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
				_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>up-1</UploadId></InitiateMultipartUploadResult>`)
			case r.Method == http.MethodPut:
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("ETag", `"etag-1"`)
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodPost:
				_, _ = io.Copy(io.Discard, r.Body)
				// Simulate 115 cookie callback omitting real file_id / pick_code.
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{}})
			}
		case "/files":
			listCalled = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"count": 1,
				"data": []any{
					map[string]any{
						"fid":  "3596249999999999999",
						"n":    "Demo.S01E01.mkv",
						"pc":   "ev62w0v7r3196zz3u",
						"s":    len(payload),
						"sha":  wantSHA1,
						"cid":  "100",
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	c := NewClient("UID=123_A1_1", WithEndpoints(Endpoints{UplbAPI: srv.URL, WebAPI: srv.URL, ProAPI: srv.URL}))
	res, err := c.UploadFile(context.Background(), localFile, "100", "Demo.S01E01.mkv", UploadOptions{ChunkSize: 16})
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if !listCalled {
		t.Fatalf("expected ListFolder fallback lookup when callback omitted file_id/pick_code")
	}
	if res.FileID != "3596249999999999999" || res.PickCode != "ev62w0v7r3196zz3u" {
		t.Fatalf("unexpected resolved result: %+v", res)
	}
}

func TestUploadMultipartEchoedInitPickCodeNeverReturned(t *testing.T) {
	payload := []byte("echoed-init-pickcode-test")
	localFile := filepath.Join(t.TempDir(), "Echo.mkv")
	if err := os.WriteFile(localFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	const initSessionID = "6b364081b2a5ea6b8a5fbdae"

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/4.0/initupload.php":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":   1,
				"pickcode": initSessionID,
				"bucket":   "bkt",
				"object":   "obj/echo.mkv",
				"callback": map[string]any{"callback": "cb", "callback_var": "cv"},
			})
		case "/3.0/getuploadinfo.php":
			_ = json.NewEncoder(w).Encode(map[string]any{"endpoint": srvURL + "/oss", "gettokenurl": srvURL + "/3.0/gettoken.php"})
		case "/3.0/gettoken.php":
			_ = json.NewEncoder(w).Encode(map[string]any{"AccessKeyId": "ak", "AccessKeySecret": "sk", "SecurityToken": "st"})
		case "/oss/bkt/obj/echo.mkv":
			switch {
			case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
				_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>up-2</UploadId></InitiateMultipartUploadResult>`)
			case r.Method == http.MethodPut:
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("ETag", `"etag-1"`)
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodPost:
				_, _ = io.Copy(io.Discard, r.Body)
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "pickcode": initSessionID})
			}
		case "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	c := NewClient("UID=123_A1_1", WithEndpoints(Endpoints{UplbAPI: srv.URL, WebAPI: srv.URL, ProAPI: srv.URL}))
	res, err := c.UploadFile(context.Background(), localFile, "100", "Echo.mkv", UploadOptions{ChunkSize: 16})
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if res.PickCode != "" {
		t.Fatalf("expected empty pick_code instead of init session token, got %q", res.PickCode)
	}
}

func TestExtractUploadCallbackMetaVariants(t *testing.T) {
	initRes := UploadInitResult{PickCode: "6b36455b702a673d09753dd6"}
	fid, pc := extractUploadCallbackMeta(map[string]any{
		"fileid":   "12345",
		"pickcode": "bfha3admue9tt8865",
	}, initRes)
	if fid != "12345" || pc != "bfha3admue9tt8865" {
		t.Fatalf("unexpected top-level extract: fid=%q pc=%q", fid, pc)
	}

	fid, pc = extractUploadCallbackMeta(map[string]any{
		"data": map[string]any{"fid": "67890", "pc": "ctlvmnicaj56addun"},
	}, initRes)
	if fid != "67890" || pc != "ctlvmnicaj56addun" {
		t.Fatalf("unexpected nested extract: fid=%q pc=%q", fid, pc)
	}
}

func TestUploadMultipartFailsOnOSS203CallbackFailed(t *testing.T) {
	payload := []byte("oss-203-callback-failed-test")
	localFile := filepath.Join(t.TempDir(), "Fail203.mkv")
	if err := os.WriteFile(localFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/4.0/initupload.php":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":   1,
				"pickcode": "6b364081b2a5ea6b8a5fbdae",
				"bucket":   "bkt",
				"object":   "obj/fail203.mkv",
				"callback": map[string]any{"callback": `{"callbackUrl":"https://cb.115.com"}`, "callback_var": `{"x:uid":"1"}`},
			})
		case "/3.0/getuploadinfo.php":
			_ = json.NewEncoder(w).Encode(map[string]any{"endpoint": srvURL + "/oss", "gettokenurl": srvURL + "/3.0/gettoken.php"})
		case "/3.0/gettoken.php":
			_ = json.NewEncoder(w).Encode(map[string]any{"AccessKeyId": "ak", "AccessKeySecret": "sk", "SecurityToken": "st"})
		case "/oss/bkt/obj/fail203.mkv":
			switch {
			case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
				_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>up-203</UploadId></InitiateMultipartUploadResult>`)
			case r.Method == http.MethodPut:
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("ETag", `"etag-1"`)
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodPost:
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusNonAuthoritativeInfo)
				_, _ = io.WriteString(w, `<Error><Code>CallbackFailed</Code><Message>Response body is not valid json format.</Message></Error>`)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	c := NewClient("UID=123_A1_1", WithEndpoints(Endpoints{UplbAPI: srv.URL, WebAPI: srv.URL, ProAPI: srv.URL}))
	_, err := c.UploadFile(context.Background(), localFile, "100", "Fail203.mkv", UploadOptions{ChunkSize: 16})
	if err == nil || !strings.Contains(err.Error(), "CallbackFailed") {
		t.Fatalf("expected CallbackFailed error on OSS 203, got %v", err)
	}
}

func TestUploadMultipartFailsOnNonJSONCallback200(t *testing.T) {
	payload := []byte("oss-200-xml-callback-test")
	localFile := filepath.Join(t.TempDir(), "FailXML.mkv")
	if err := os.WriteFile(localFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/4.0/initupload.php":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":   1,
				"pickcode": "6b364081b2a5ea6b8a5fbdae",
				"bucket":   "bkt",
				"object":   "obj/failxml.mkv",
				"callback": map[string]any{"callback": `{"callbackUrl":"https://cb.115.com"}`, "callback_var": `{"x:uid":"1"}`},
			})
		case "/3.0/getuploadinfo.php":
			_ = json.NewEncoder(w).Encode(map[string]any{"endpoint": srvURL + "/oss", "gettokenurl": srvURL + "/3.0/gettoken.php"})
		case "/3.0/gettoken.php":
			_ = json.NewEncoder(w).Encode(map[string]any{"AccessKeyId": "ak", "AccessKeySecret": "sk", "SecurityToken": "st"})
		case "/oss/bkt/obj/failxml.mkv":
			switch {
			case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
				_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>up-xml</UploadId></InitiateMultipartUploadResult>`)
			case r.Method == http.MethodPut:
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("ETag", `"etag-1"`)
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodPost:
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, `<CompleteMultipartUploadResult><Bucket>bkt</Bucket></CompleteMultipartUploadResult>`)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	c := NewClient("UID=123_A1_1", WithEndpoints(Endpoints{UplbAPI: srv.URL, WebAPI: srv.URL, ProAPI: srv.URL}))
	_, err := c.UploadFile(context.Background(), localFile, "100", "FailXML.mkv", UploadOptions{ChunkSize: 16})
	if err == nil || !strings.Contains(err.Error(), "callback returned non-JSON") {
		t.Fatalf("expected non-JSON callback error on OSS 200 XML, got %v", err)
	}
}

func TestUploadCallback10002RechecksRapidAndHits(t *testing.T) {
	payload := []byte("callback-10002-rapid-hit-payload")
	localFile := filepath.Join(t.TempDir(), "Hit10002.mkv")
	if err := os.WriteFile(localFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	var initCalls, cookieCalls atomic.Int32
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/upload/init":
			n := initCalls.Add(1)
			if n == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true,
					"data": map[string]any{
						"status": 1,
						"bucket": "bkt",
						"object": "obj/hit10002.mkv",
						"callback": map[string]any{
							"callback":     `{"callbackUrl":"https://cb.115.com"}`,
							"callback_var": `{"x:uid":"1"}`,
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"status":    2,
					"file_id":   "fid-rapid-after-10002",
					"pick_code": "pc-rapid-after-10002",
				},
			})
		case "/4.0/initupload.php":
			cookieCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 4, "statusmsg": "sig invalid"})
		case "/open/upload/get_token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"endpoint":        srvURL + "/oss",
					"AccessKeyId":     "ak",
					"AccessKeySecret": "sk",
					"SecurityToken":   "st",
				},
			})
		case "/oss/bkt/obj/hit10002.mkv":
			switch {
			case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
				_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>up-10002</UploadId></InitiateMultipartUploadResult>`)
			case r.Method == http.MethodPut:
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("ETag", `"etag-1"`)
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodPost:
				_, _ = io.Copy(io.Discard, r.Body)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state":   false,
					"code":    10002,
					"message": "校验文件失败，请重新上传。",
				})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	ep := Endpoints{ProAPI: srv.URL, UplbAPI: srv.URL, WebAPI: srv.URL}
	openCli := NewOpenClient("100195135", "tok", "", time.Now().Add(time.Hour).Unix(), WithEndpoints(ep))
	cookieCli := NewClient("UID=123_A1_1", WithEndpoints(ep))
	cli := NewStrategyClient(StrategyOpenFirst, cookieCli, openCli)

	res, err := cli.UploadFile(context.Background(), localFile, "100", "Hit10002.mkv", UploadOptions{ChunkSize: 16})
	if err != nil {
		t.Fatalf("expected rapid re-check hit to recover from 10002, got err=%v", err)
	}
	if !res.InstantHit || res.FileID != "fid-rapid-after-10002" || res.PickCode != "pc-rapid-after-10002" {
		t.Fatalf("unexpected rapid-hit result: %+v", res)
	}
	if initCalls.Load() != 2 || cookieCalls.Load() != 0 {
		t.Fatalf("expected 2 open init calls and 0 cookie fallback calls, got open=%d cookie=%d", initCalls.Load(), cookieCalls.Load())
	}
}

func TestUploadCallback10002MissReturnsWrappedErrorWithoutCookieFallback(t *testing.T) {
	payload := []byte("callback-10002-miss-payload-1234567890")
	localFile := filepath.Join(t.TempDir(), "Miss10002.mkv")
	if err := os.WriteFile(localFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	var initCalls, cookieCalls atomic.Int32
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/upload/init":
			initCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"status": 1,
					"bucket": "bkt",
					"object": "obj/miss10002.mkv",
					"callback": map[string]any{
						"callback":     `{"callbackUrl":"https://cb.115.com"}`,
						"callback_var": `{"x:uid":"1"}`,
					},
				},
			})
		case "/4.0/initupload.php":
			cookieCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 4, "statusmsg": "sig invalid"})
		case "/open/upload/get_token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"endpoint":        srvURL + "/oss",
					"AccessKeyId":     "ak",
					"AccessKeySecret": "sk",
					"SecurityToken":   "st",
				},
			})
		case "/oss/bkt/obj/miss10002.mkv":
			switch {
			case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
				_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>up-10002-miss</UploadId></InitiateMultipartUploadResult>`)
			case r.Method == http.MethodPut:
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("ETag", `"etag-1"`)
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodPost:
				_, _ = io.Copy(io.Discard, r.Body)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state":   false,
					"code":    10002,
					"message": "校验文件失败，请重新上传。",
				})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	ep := Endpoints{ProAPI: srv.URL, UplbAPI: srv.URL, WebAPI: srv.URL}
	openCli := NewOpenClient("100195135", "tok", "", time.Now().Add(time.Hour).Unix(), WithEndpoints(ep))
	cookieCli := NewClient("UID=123_A1_1", WithEndpoints(ep))
	cli := NewStrategyClient(StrategyOpenFirst, cookieCli, openCli)

	_, err := cli.UploadFile(context.Background(), localFile, "100", "Miss10002.mkv", UploadOptions{ChunkSize: 16})
	if err == nil {
		t.Fatal("expected callback 10002 error")
	}
	if !strings.Contains(err.Error(), "OSS complete multipart callback failed") ||
		!strings.Contains(err.Error(), "10002") ||
		!strings.Contains(err.Error(), "parts=3") ||
		!strings.Contains(err.Error(), "resumed=0") {
		t.Fatalf("unexpected callback error message: %v", err)
	}
	if cookieCalls.Load() != 0 {
		t.Fatalf("expected no cookie fallback after callback rejection, got %d calls", cookieCalls.Load())
	}
	if initCalls.Load() != 2 {
		t.Fatalf("expected initial init + 1 rapid re-check, got %d", initCalls.Load())
	}
}

func TestUploadMidMultipartRapidRecheckAbortsRemainingParts(t *testing.T) {
	payload := make([]byte, 64)
	for i := range payload {
		payload[i] = byte('a' + (i % 26))
	}
	localFile := filepath.Join(t.TempDir(), "MidHit.mkv")
	if err := os.WriteFile(localFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	var initCalls, putCalls, completeCalls atomic.Int32
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/upload/init":
			n := initCalls.Add(1)
			if n == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true,
					"data": map[string]any{
						"status": 1,
						"bucket": "bkt",
						"object": "obj/midhit.mkv",
						"callback": map[string]any{
							"callback":     `{"callbackUrl":"https://cb.115.com"}`,
							"callback_var": `{"x:uid":"1"}`,
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"status":    2,
					"file_id":   "fid-mid-hit",
					"pick_code": "pc-mid-hit",
				},
			})
		case "/open/upload/get_token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"endpoint":        srvURL + "/oss",
					"AccessKeyId":     "ak",
					"AccessKeySecret": "sk",
					"SecurityToken":   "st",
				},
			})
		case "/oss/bkt/obj/midhit.mkv":
			switch {
			case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
				_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>up-mid</UploadId></InitiateMultipartUploadResult>`)
			case r.Method == http.MethodPut:
				putCalls.Add(1)
				_, _ = io.Copy(io.Discard, r.Body)
				time.Sleep(5 * time.Millisecond)
				w.Header().Set("ETag", `"etag-1"`)
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodPost:
				completeCalls.Add(1)
				w.WriteHeader(http.StatusOK)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	cli := NewOpenClient("100195135", "tok", "", time.Now().Add(time.Hour).Unix(), WithEndpoints(Endpoints{ProAPI: srv.URL}))
	res, err := cli.UploadFile(context.Background(), localFile, "100", "MidHit.mkv", UploadOptions{
		ChunkSize:            16,
		RapidRecheckInterval: time.Millisecond,
	})
	if err != nil {
		t.Fatalf("expected mid-upload rapid hit success, got %v", err)
	}
	if !res.InstantHit || res.FileID != "fid-mid-hit" || res.PickCode != "pc-mid-hit" {
		t.Fatalf("unexpected mid-upload rapid result: %+v", res)
	}
	if putCalls.Load() != 1 {
		t.Fatalf("expected upload stopped after part 1 on rapid hit, got %d puts", putCalls.Load())
	}
	if completeCalls.Load() != 0 {
		t.Fatalf("expected no CompleteMultipartUpload after mid-upload rapid hit, got %d", completeCalls.Load())
	}
}

func TestUploadRefreshesExpiredOSSCredentialsOnPartAndComplete(t *testing.T) {
	payload := []byte("0123456789abcdef0123456789abcdef") // 2 parts of 16 bytes
	localFile := filepath.Join(t.TempDir(), "LongUpload.mkv")
	if err := os.WriteFile(localFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	var tokenCalls, part2Expired, completeExpired atomic.Int32
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/upload/init":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"status": 1,
					"bucket": "bkt",
					"object": "obj/long.mkv",
					"callback": map[string]any{
						"callback":     `{"callbackUrl":"https://cb.115.com"}`,
						"callback_var": `{"x:uid":"1"}`,
					},
				},
			})
		case "/open/upload/get_token":
			n := tokenCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"endpoint":        srvURL + "/oss",
					"AccessKeyId":     fmt.Sprintf("ak-%d", n),
					"AccessKeySecret": fmt.Sprintf("sk-%d", n),
					"SecurityToken":   fmt.Sprintf("tok-%d", n),
				},
			})
		case "/oss/bkt/obj/long.mkv":
			tok := r.Header.Get("x-oss-security-token")
			switch {
			case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
				_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>up-sts-refresh</UploadId></InitiateMultipartUploadResult>`)
			case r.Method == http.MethodPut:
				_, _ = io.Copy(io.Discard, r.Body)
				if r.URL.Query().Get("partNumber") == "2" && tok == "tok-1" {
					part2Expired.Add(1)
					w.Header().Set("Content-Type", "application/xml")
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, `<Error><Code>SecurityTokenExpired</Code><Message>The security token you provided has expired.</Message></Error>`)
					return
				}
				w.Header().Set("ETag", `"etag-`+r.URL.Query().Get("partNumber")+`"`)
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodPost:
				_, _ = io.Copy(io.Discard, r.Body)
				if tok == "tok-2" {
					completeExpired.Add(1)
					w.Header().Set("Content-Type", "application/xml")
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, `<Error><Code>SecurityTokenExpired</Code><Message>The security token you provided has expired.</Message></Error>`)
					return
				}
				if tok != "tok-3" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true,
					"data":  map[string]any{"file_id": "fid-sts-ok", "pick_code": "pc-sts-ok"},
				})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	cli := NewOpenClient("100195135", "tok", "", time.Now().Add(time.Hour).Unix(), WithEndpoints(Endpoints{ProAPI: srv.URL}))
	res, err := cli.UploadFile(context.Background(), localFile, "100", "LongUpload.mkv", UploadOptions{
		ChunkSize:            16,
		RapidRecheckInterval: -1,
	})
	if err != nil {
		t.Fatalf("expected upload to succeed after STS refreshes, got %v", err)
	}
	if res.FileID != "fid-sts-ok" || res.PickCode != "pc-sts-ok" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if tokenCalls.Load() != 3 || part2Expired.Load() != 1 || completeExpired.Load() != 1 {
		t.Fatalf("unexpected refresh counts: tokens=%d part2Expired=%d completeExpired=%d",
			tokenCalls.Load(), part2Expired.Load(), completeExpired.Load())
	}
}
