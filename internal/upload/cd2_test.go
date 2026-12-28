package upload

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"

	"ministrm/internal/config"
	"ministrm/internal/database"
	"ministrm/internal/lifecycle"
)

func testAppendVarint(dst []byte, field int, v uint64) []byte {
	dst = binary.AppendUvarint(dst, uint64(field)<<3)
	return binary.AppendUvarint(dst, v)
}

func testAppendBytes(dst []byte, field int, b []byte) []byte {
	dst = binary.AppendUvarint(dst, uint64(field)<<3|2)
	dst = binary.AppendUvarint(dst, uint64(len(b)))
	return append(dst, b...)
}

func testFrame(payload []byte) []byte {
	out := make([]byte, 5+len(payload))
	binary.BigEndian.PutUint32(out[1:5], uint32(len(payload)))
	copy(out[5:], payload)
	return out
}

func testReadFrame(r io.Reader) ([]byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:5])
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func testWriteGRPC(w http.ResponseWriter, frames ...[]byte) {
	w.Header().Set("Content-Type", "application/grpc")
	w.Header().Set("Trailer", "Grpc-Status, Grpc-Message")
	w.WriteHeader(http.StatusOK)
	for _, f := range frames {
		_, _ = w.Write(testFrame(f))
	}
	w.Header().Set("Grpc-Status", "0")
}

func TestUploadProcessCD2AndDeduplicates(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	watchDir := filepath.Join(tmp, "watch")
	subDir := filepath.Join(watchDir, "Shows")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := []byte("cd2-upload-integration-payload")
	videoFile := filepath.Join(subDir, "Ep01.mkv")
	if err := os.WriteFile(videoFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var uploaded []byte
	var createCalls atomic.Int32
	var folders = map[string][]string{
		"/":        {"115open"},
		"/115open": {"Media"},
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler: h2c.NewHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/clouddrive.CloudDriveFileSrv/GetSubFiles":
				msg, _ := testReadFrame(r.Body)
				var reqPath string
				if len(msg) >= 2 && msg[0] == 0x0a {
					reqPath = string(msg[2 : 2+int(msg[1])])
				}
				mu.Lock()
				names := append([]string(nil), folders[reqPath]...)
				mu.Unlock()
				var items [][]byte
				for _, n := range names {
					var f []byte
					f = testAppendBytes(f, 2, []byte(n))
					f = testAppendVarint(f, 30, 1)
					items = append(items, testAppendBytes(nil, 1, f))
				}
				testWriteGRPC(w, items...)
			case "/clouddrive.CloudDriveFileSrv/CreateFolder":
				var op []byte
				op = testAppendVarint(op, 1, 1)
				testWriteGRPC(w, testAppendBytes(nil, 2, op))
			case "/clouddrive.CloudDriveFileSrv/CreateFile":
				createCalls.Add(1)
				testWriteGRPC(w, testAppendVarint(nil, 1, 9))
			case "/clouddrive.CloudDriveFileSrv/WriteToFileStream":
				var total uint64
				for {
					msg, err := testReadFrame(r.Body)
					if err == io.EOF {
						break
					}
					if err != nil {
						return
					}
					// Scan protobuf fields for bytes field 4.
					buf := msg
					for len(buf) > 0 {
						tag, n := binary.Uvarint(buf)
						buf = buf[n:]
						fn := tag >> 3
						wt := tag & 7
						switch wt {
						case 0:
							_, m := binary.Uvarint(buf)
							buf = buf[m:]
						case 2:
							l, m := binary.Uvarint(buf)
							buf = buf[m:]
							if fn == 4 {
								mu.Lock()
								uploaded = append(uploaded, buf[:l]...)
								mu.Unlock()
								total += l
							}
							buf = buf[l:]
						}
					}
				}
				testWriteGRPC(w, testAppendVarint(nil, 1, total))
			case "/clouddrive.CloudDriveFileSrv/CloseFile":
				testWriteGRPC(w, testAppendVarint(nil, 1, 1))
			default:
				w.Header().Set("Content-Type", "application/grpc")
				w.Header().Set("Grpc-Status", "12")
				w.WriteHeader(http.StatusOK)
			}
		}), &http2.Server{}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	db, err := database.Open(filepath.Join(tmp, "ministrm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Initialize(ctx); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		STRMDir:              filepath.Join(tmp, "media"),
		UploadChunkSize:      1024 * 1024,
		UploadStableDuration: 50 * time.Millisecond,
		CD2APIURL:            "http://" + ln.Addr().String(),
		CD2APIToken:          "tok",
		CD2UploadImmediately: true,
	}
	lc := lifecycle.NewService(cfg, db)
	svc := NewService(cfg, db, lc, nil, nil)

	rule := config.WatchRule{
		Name:         "CD2Shows",
		LocalDir:     watchDir,
		TargetType:   "cd2",
		RemotePath:   "/115open/Media",
		GenerateSTRM: true, // Should be safely skipped for CD2 target
		IncludeExts:  config.DefaultVideoExts,
	}
	res, err := svc.ProcessFile(ctx, rule, videoFile)
	if err != nil {
		t.Fatalf("ProcessFile(cd2): %v", err)
	}
	if res.Size != int64(len(payload)) || !bytes.Equal(uploaded, payload) {
		t.Fatalf("unexpected uploaded data: res=%+v got=%q want=%q", res, string(uploaded), string(payload))
	}

	// Second call with unchanged file must skip re-uploading.
	if _, err := svc.ProcessFile(ctx, rule, videoFile); err != nil {
		t.Fatalf("second ProcessFile(cd2): %v", err)
	}
	if createCalls.Load() != 1 {
		t.Fatalf("expected CreateFile called once due to dedup, got %d", createCalls.Load())
	}

	jobs, err := svc.ListJobs(ctx, 10)
	if err != nil || len(jobs) != 1 || jobs[0].TargetType != "cd2" || jobs[0].State != "completed" {
		t.Fatalf("unexpected jobs: %+v err=%v", jobs, err)
	}
}
