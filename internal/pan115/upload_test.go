package pan115

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
