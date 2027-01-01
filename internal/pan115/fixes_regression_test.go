package pan115

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestResolveUploadedMetaNeverMixesDifferentObjects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "get_info"):
			// Simulate newly uploaded file details not visible yet.
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": false, "message": "not found"})
		default:
			// Folder contains an OLD file with the same name and size, different file_id and SHA1.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"count": 1,
				"data": []map[string]any{
					{
						"fid":  "old_fid",
						"pid":  "parent1",
						"n":    "Film.mkv",
						"pc":   "old_pick",
						"s":    1024,
						"sha":  "OLDSHA1",
						"ico":  "mkv",
					},
				},
			})
		}
	}))
	defer srv.Close()

	cli := NewClient("UID=1_A_1", WithEndpoints(Endpoints{WebAPI: srv.URL, ProAPI: srv.URL, UplbAPI: srv.URL}))
	fid, pc := cli.resolveUploadedMeta(context.Background(), "parent1", "Film.mkv", "NEWSHA1", 1024, "", "new_fid", "")
	if fid != "new_fid" {
		t.Fatalf("expected fileID kept as new_fid, got %q", fid)
	}
	if pc != "" {
		t.Fatalf("expected pickCode empty instead of mixing old_pick, got %q", pc)
	}
}

func TestOSSMultipartRejectsMismatchedResumeChunkSize(t *testing.T) {
	tmp := t.TempDir()
	local := filepath.Join(tmp, "data.bin")
	payload := bytes.Repeat([]byte("0123456789"), 4) // 40 bytes
	if err := os.WriteFile(local, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var initCalled bool
	var gotBytes int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.RawQuery, "uploads"):
			mu.Lock()
			initCalled = true
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<InitiateMultipartUploadResult><UploadId>new-uid</UploadId></InitiateMultipartUploadResult>`))
		case r.Method == http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			gotBytes += int64(len(b))
			mu.Unlock()
			w.Header().Set("ETag", `"etag-new"`)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && strings.Contains(r.URL.RawQuery, "uploadId="):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"state":true,"data":{"file_id":"fid1","pick_code":"pc1"}}`))
		}
	}))
	defer srv.Close()

	cli := NewClient("UID=1_A_1", WithEndpoints(Endpoints{WebAPI: srv.URL, ProAPI: srv.URL, UplbAPI: srv.URL}))
	_, _, _, err := cli.uploadOSSMultipart(
		context.Background(),
		OSSCredentials{Endpoint: srv.URL, AccessKeyID: "ak", AccessKeySecret: "sk"},
		UploadInitResult{Bucket: "b", Object: "obj"},
		local,
		int64(len(payload)),
		20, // Changed from 16 -> 20
		UploadOptions{
			Resume: &UploadResumeState{
				UploadID:       "old-uid",
				Bucket:         "b",
				Object:         "obj",
				ChunkSize:      16,
				CompletedParts: map[int]string{1: `"etag-old"`},
			},
		},
		0,
		nil,
	)
	if err != nil {
		t.Fatalf("uploadOSSMultipart: %v", err)
	}
	if !initCalled || gotBytes != 40 {
		t.Fatalf("expected fresh session uploading all 40 bytes, initCalled=%v gotBytes=%d", initCalled, gotBytes)
	}
}
