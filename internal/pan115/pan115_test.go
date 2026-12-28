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
	"sync/atomic"
	"testing"
)

func TestLifeEventsFallbackAndFiltering(t *testing.T) {
	var webCalled, androidCalled atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/behavior/detail":
			webCalled.Add(1)
			w.WriteHeader(http.StatusMethodNotAllowed)
		case "/android/behavior/detail":
			androidCalled.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"count": 4,
					"list": []any{
						map[string]any{"id": 105, "type": 22, "file_id": "f1", "update_time": 1000},
						map[string]any{"id": 104, "type": 8, "file_id": "f_browse", "update_time": 999}, // ignored
						map[string]any{"id": 103, "type": 2, "file_id": "f1", "update_time": 998},  // older dup of f1
						map[string]any{"id": 102, "type": 2, "file_id": "f2", "pick_code": "pc2", "update_time": 997},
						map[string]any{"id": 100, "type": 2, "file_id": "f_old", "update_time": 900}, // <= fromID
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient("UID=12345_A1_1; CID=x; SEID=y", WithEndpoints(Endpoints{WebAPI: srv.URL, ProAPI: srv.URL}))
	events, err := c.LifeEvents(context.Background(), 100, 950, 0)
	if err != nil {
		t.Fatalf("LifeEvents: %v", err)
	}
	if webCalled.Load() != 1 || androidCalled.Load() != 1 {
		t.Fatalf("expected web->android fallback, got web=%d android=%d", webCalled.Load(), androidCalled.Load())
	}
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2: %+v", len(events), events)
	}
	if events[0].FileID != "f1" || !events[0].IsDelete() {
		t.Fatalf("expected first event to be delete of f1, got %+v", events[0])
	}
	if events[1].FileID != "f2" || events[1].PickCode != "pc2" {
		t.Fatalf("expected second event to be f2/pc2, got %+v", events[1])
	}
}

func TestWalkTreeAndEnsurePath(t *testing.T) {
	created := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			cid := r.URL.Query().Get("cid")
			switch cid {
			case "0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true, "count": 1,
					"data": []any{
						map[string]any{"cid": "10", "pid": "0", "n": "Movies"},
					},
				})
			case "10":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true, "count": 1,
					"data": []any{
						map[string]any{"fid": "100", "cid": "10", "pid": "10", "n": "Dune.mkv", "pc": "pcdune", "s": 2048, "sha": "abcd"},
					},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
			}
		case "/files/add":
			_ = r.ParseForm()
			name := r.FormValue("cname")
			cid := "new_" + name
			created[name] = cid
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": cid})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient("UID=1_A1_1", WithEndpoints(Endpoints{WebAPI: srv.URL}))
	var found []PanFile
	if err := c.WalkTree(context.Background(), "0", func(item PanFile) error {
		found = append(found, item)
		return nil
	}); err != nil {
		t.Fatalf("WalkTree: %v", err)
	}
	if len(found) != 1 || found[0].Path != "Movies/Dune.mkv" || found[0].PickCode != "pcdune" {
		t.Fatalf("unexpected WalkTree result: %+v", found)
	}
	if len(found[0].AncestorIDs) != 1 || found[0].AncestorIDs[0] != "10" {
		t.Fatalf("unexpected ancestors: %+v", found[0].AncestorIDs)
	}

	cid, err := c.EnsurePath(context.Background(), "0", []string{"Movies", "2026"}, nil)
	if err != nil {
		t.Fatalf("EnsurePath: %v", err)
	}
	if cid != "new_2026" {
		t.Fatalf("got cid=%q, want new_2026", cid)
	}
}

func TestUploadRapidChallengeAndMultipart(t *testing.T) {
	dir := t.TempDir()
	content := []byte("0123456789ABCDEFhello-ministrm-go-upload")
	localFile := filepath.Join(dir, "sample.mkv")
	if err := os.WriteFile(localFile, content, 0o644); err != nil {
		t.Fatal(err)
	}
	rangeHash := sha1.Sum(content[0:10])
	expectedSignVal := strings.ToUpper(hex.EncodeToString(rangeHash[:]))

	var initCalls atomic.Int32
	var ossInit, ossPut, ossComplete atomic.Int32
	var mode atomic.Value
	mode.Store("challenge_rapid")

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/4.0/initupload.php":
			_ = r.ParseForm()
			call := initCalls.Add(1)
			if mode.Load() == "challenge_rapid" {
				if call == 1 {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"status":     7,
						"sign_key":   "sk1",
						"sign_check": "0-9",
					})
					return
				}
				if r.FormValue("sign_val") != expectedSignVal {
					t.Errorf("wrong sign_val: got %s want %s", r.FormValue("sign_val"), expectedSignVal)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status":   2,
					"fileid":   "f_rapid",
					"pickcode": "pc_rapid",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 1,
				"bucket": "bkt",
				"object": "obj/sample.mkv",
				"callback": map[string]any{
					"callback":     `{"callbackUrl":"https://cb.115.com"}`,
					"callback_var": `{"x:uid":"1"}`,
				},
			})
		case r.URL.Path == "/3.0/getuploadinfo.php":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"endpoint":    srvURL + "/oss",
				"gettokenurl": srvURL + "/3.0/gettoken.php",
			})
		case r.URL.Path == "/3.0/gettoken.php":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"AccessKeyId":     "ak",
				"AccessKeySecret": "sk",
				"SecurityToken":   "st",
			})
		case strings.HasPrefix(r.URL.Path, "/oss/bkt/"):
			switch {
			case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
				ossInit.Add(1)
				w.Header().Set("Content-Type", "application/xml")
				_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>up-1</UploadId></InitiateMultipartUploadResult>`)
			case r.Method == http.MethodPut && r.URL.Query().Get("uploadId") == "up-1":
				ossPut.Add(1)
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("ETag", `"etag-1"`)
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodPost && r.URL.Query().Get("uploadId") == "up-1":
				ossComplete.Add(1)
				if r.Header.Get("x-oss-callback") == "" {
					t.Error("missing x-oss-callback header on OSS complete")
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true,
					"data":  map[string]any{"file_id": "f_oss", "pick_code": "pc_oss"},
				})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	c := NewClient("UID=123_A1_1", WithEndpoints(Endpoints{UplbAPI: srv.URL, ProAPI: srv.URL, WebAPI: srv.URL}))

	// 1) Challenge -> Rapid upload hit
	res, err := c.UploadFile(context.Background(), localFile, "10", "sample.mkv", UploadOptions{})
	if err != nil {
		t.Fatalf("UploadFile rapid: %v", err)
	}
	if !res.InstantHit || res.FileID != "f_rapid" || res.PickCode != "pc_rapid" {
		t.Fatalf("unexpected rapid upload result: %+v", res)
	}

	// 2) Full OSS multipart upload
	mode.Store("multipart")
	res2, err := c.UploadFile(context.Background(), localFile, "10", "sample.mkv", UploadOptions{ChunkSize: 16})
	if err != nil {
		t.Fatalf("UploadFile multipart: %v", err)
	}
	if res2.InstantHit || res2.FileID != "f_oss" || res2.PickCode != "pc_oss" {
		t.Fatalf("unexpected multipart result: %+v", res2)
	}
	if ossInit.Load() != 1 || ossPut.Load() < 2 || ossComplete.Load() != 1 {
		t.Fatalf("unexpected OSS calls: init=%d put=%d complete=%d", ossInit.Load(), ossPut.Load(), ossComplete.Load())
	}
}

type memDirCache struct {
	m map[string]DirMeta
}

func (c *memDirCache) GetDir(_ context.Context, folderID string) (DirMeta, bool) {
	dm, ok := c.m[folderID]
	return dm, ok
}

func (c *memDirCache) PutDirs(_ context.Context, dirs []DirMeta) error {
	if c.m == nil {
		c.m = make(map[string]DirMeta)
	}
	for _, dm := range dirs {
		c.m[dm.FolderID] = dm
	}
	return nil
}

func TestWalkTreeFlatAndDirCache(t *testing.T) {
	var listCalls, infoCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/ufile/files":
			listCalls.Add(1)
			if r.URL.Query().Get("cur") != "0" || r.URL.Query().Get("show_dir") != "0" {
				t.Errorf("expected cur=0&show_dir=0, got %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"count": 3,
				"data": []any{
					map[string]any{"fid": "f1", "pid": "102", "fn": "Dune.mkv", "pc": "pc1", "fs": 2048, "sha1": "AAAA", "fc": "1"},
					map[string]any{"fid": "f2", "pid": "103", "fn": "notes.txt", "pc": "pc2", "fs": 12, "sha1": "BBBB", "fc": "1"},
					map[string]any{"fid": "f3", "pid": "100", "fn": "RootClip.mp4", "pc": "pc3", "fs": 100, "sha1": "CCCC", "fc": "1"},
				},
			})
		case "/open/folder/get_info":
			infoCalls.Add(1)
			if r.URL.Query().Get("file_id") == "102" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true,
					"data": map[string]any{
						"file_id":       "102",
						"file_name":     "SciFi",
						"file_category": "0",
						"paths": []any{
							map[string]any{"file_id": "0", "file_name": "根目录"},
							map[string]any{"file_id": "100", "file_name": "media"},
							map[string]any{"file_id": "101", "file_name": "movie"},
						},
					},
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewOpenClient("app", "tok", "", 0, WithEndpoints(Endpoints{ProAPI: srv.URL}))
	cache := &memDirCache{}
	opts := FlatScanOptions{
		DirCache: cache,
		ShouldInclude: func(item PanFile) bool {
			return strings.HasSuffix(item.Name, ".mkv") || strings.HasSuffix(item.Name, ".mp4")
		},
	}

	var first []PanFile
	if err := c.WalkTreeFlat(context.Background(), "100", opts, func(item PanFile) error {
		first = append(first, item)
		return nil
	}); err != nil {
		t.Fatalf("first WalkTreeFlat: %v", err)
	}
	if len(first) != 2 {
		t.Fatalf("expected 2 filtered files, got %d: %+v", len(first), first)
	}
	if first[0].Path != "movie/SciFi/Dune.mkv" {
		t.Fatalf("got path=%q, want movie/SciFi/Dune.mkv", first[0].Path)
	}
	if strings.Join(first[0].AncestorIDs, ",") != "100,101,102" {
		t.Fatalf("unexpected ancestors: %+v", first[0].AncestorIDs)
	}
	if first[1].Path != "RootClip.mp4" {
		t.Fatalf("got root file path=%q, want RootClip.mp4", first[1].Path)
	}
	if infoCalls.Load() != 1 {
		t.Fatalf("expected 1 get_info call (filtered out folder 103 & skipped root 100), got %d", infoCalls.Load())
	}
	if _, ok := cache.GetDir(context.Background(), "101"); !ok {
		t.Fatalf("expected intermediate ancestor folder 101 cached")
	}

	// Second run should hit cache and make zero get_info calls.
	var second []PanFile
	if err := c.WalkTreeFlat(context.Background(), "100", opts, func(item PanFile) error {
		second = append(second, item)
		return nil
	}); err != nil {
		t.Fatalf("second WalkTreeFlat: %v", err)
	}
	if len(second) != 2 || infoCalls.Load() != 1 {
		t.Fatalf("expected warm cache with 0 extra get_info calls, got infoCalls=%d len=%d", infoCalls.Load(), len(second))
	}
}
