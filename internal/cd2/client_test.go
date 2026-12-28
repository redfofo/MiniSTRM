package cd2

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
)

func encodeCloudDriveFileForTest(name, fullPath string, isDir, isCloudRoot bool) []byte {
	var b []byte
	b = appendStringField(b, 2, name)
	b = appendStringField(b, 3, fullPath)
	if isDir {
		b = appendBoolField(b, 30, true)
	}
	if isCloudRoot {
		b = appendBoolField(b, 32, true)
	}
	return b
}

func encodeSubFilesReplyForTest(items ...[]byte) []byte {
	var b []byte
	for _, it := range items {
		b = appendBytesField(b, 1, it)
	}
	return b
}

func writeGRPCResponse(w http.ResponseWriter, frames [][]byte) {
	w.Header().Set("Content-Type", "application/grpc")
	w.Header().Set("Trailer", "Grpc-Status, Grpc-Message")
	w.WriteHeader(http.StatusOK)
	for _, f := range frames {
		_, _ = w.Write(frameMessage(f))
	}
	w.Header().Set("Grpc-Status", "0")
}

func startMockCD2Server(t *testing.T, handler http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler: h2c.NewHandler(handler, &http2.Server{}),
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
	})
	return "http://" + ln.Addr().String()
}

func TestCD2ClientEndToEnd(t *testing.T) {
	var (
		mu              sync.Mutex
		createdFolders  []string
		createdFiles    []string
		receivedContent []byte
		sawImmediate    bool
		sawAuth         bool
		subFolders      = map[string][]string{
			"/":        {"115open"},
			"/115open": {"Existing"},
		}
	)

	baseURL := startMockCD2Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("authorization") == "Bearer test-token" {
			mu.Lock()
			sawAuth = true
			mu.Unlock()
		}
		switch r.URL.Path {
		case servicePrefix + "GetSystemInfo":
			var resp []byte
			resp = appendBoolField(resp, 1, true)
			resp = appendStringField(resp, 2, "demo***")
			resp = appendBoolField(resp, 3, true)
			writeGRPCResponse(w, [][]byte{resp})

		case servicePrefix + "GetSubFiles":
			msg, err := readFrame(r.Body)
			if err != nil {
				t.Errorf("read GetSubFiles frame: %v", err)
				return
			}
			var reqPath string
			for len(msg) > 0 {
				f, wt, _, raw, rest, err := consumeField(msg)
				if err != nil {
					t.Errorf("consume GetSubFiles: %v", err)
					return
				}
				msg = rest
				if f == 1 && wt == wireBytes {
					reqPath = string(raw)
				}
			}
			mu.Lock()
			names := append([]string(nil), subFolders[reqPath]...)
			mu.Unlock()
			var frames [][]byte
			for _, name := range names {
				full := joinCD2Path(reqPath, name)
				frames = append(frames, encodeSubFilesReplyForTest(
					encodeCloudDriveFileForTest(name, full, true, reqPath == "/"),
				))
			}
			// Include a non-directory file that ListFolders must ignore.
			frames = append(frames, encodeSubFilesReplyForTest(
				encodeCloudDriveFileForTest("ignore.mkv", joinCD2Path(reqPath, "ignore.mkv"), false, false),
			))
			writeGRPCResponse(w, frames)

		case servicePrefix + "CreateFolder":
			msg, _ := readFrame(r.Body)
			var parent, name string
			for len(msg) > 0 {
				f, wt, _, raw, rest, _ := consumeField(msg)
				msg = rest
				if f == 1 && wt == wireBytes {
					parent = string(raw)
				} else if f == 2 && wt == wireBytes {
					name = string(raw)
				}
			}
			full := joinCD2Path(parent, name)
			mu.Lock()
			createdFolders = append(createdFolders, full)
			subFolders[parent] = append(subFolders[parent], name)
			mu.Unlock()
			var opRes []byte
			opRes = appendBoolField(opRes, 1, true)
			var reply []byte
			reply = appendBytesField(reply, 2, opRes)
			writeGRPCResponse(w, [][]byte{reply})

		case servicePrefix + "CreateFile":
			msg, _ := readFrame(r.Body)
			var parent, name string
			for len(msg) > 0 {
				f, wt, _, raw, rest, _ := consumeField(msg)
				msg = rest
				if f == 1 && wt == wireBytes {
					parent = string(raw)
				} else if f == 2 && wt == wireBytes {
					name = string(raw)
				}
			}
			mu.Lock()
			createdFiles = append(createdFiles, joinCD2Path(parent, name))
			mu.Unlock()
			var reply []byte
			reply = appendVarintField(reply, 1, 42)
			writeGRPCResponse(w, [][]byte{reply})

		case servicePrefix + "WriteToFileStream":
			var total uint64
			for {
				msg, err := readFrame(r.Body)
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Errorf("read WriteToFileStream frame: %v", err)
					return
				}
				var handle, startPos uint64
				var chunk []byte
				for len(msg) > 0 {
					f, wt, v, raw, rest, err := consumeField(msg)
					if err != nil {
						t.Errorf("consume WriteFileRequest: %v", err)
						return
					}
					msg = rest
					switch {
					case f == 1 && wt == wireVarint:
						handle = v
					case f == 2 && wt == wireVarint:
						startPos = v
					case f == 4 && wt == wireBytes:
						chunk = raw
					}
				}
				if handle != 42 {
					t.Errorf("unexpected handle %d", handle)
				}
				mu.Lock()
				if startPos != uint64(len(receivedContent)) {
					t.Errorf("unexpected offset %d, want %d", startPos, len(receivedContent))
				}
				receivedContent = append(receivedContent, chunk...)
				mu.Unlock()
				total += uint64(len(chunk))
			}
			var reply []byte
			reply = appendVarintField(reply, 1, total)
			writeGRPCResponse(w, [][]byte{reply})

		case servicePrefix + "CloseFile":
			msg, _ := readFrame(r.Body)
			for len(msg) > 0 {
				f, wt, v, _, rest, _ := consumeField(msg)
				msg = rest
				if f == 2 && wt == wireVarint && v == 1 {
					mu.Lock()
					sawImmediate = true
					mu.Unlock()
				}
			}
			var opRes []byte
			opRes = appendBoolField(opRes, 1, true)
			writeGRPCResponse(w, [][]byte{opRes})

		default:
			w.Header().Set("Content-Type", "application/grpc")
			w.Header().Set("Grpc-Status", "12")
			w.Header().Set("Grpc-Message", "unimplemented%20rpc")
			w.WriteHeader(http.StatusOK)
		}
	}))

	cli, err := NewClient(baseURL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	info, err := cli.GetSystemInfo(ctx)
	if err != nil {
		t.Fatalf("GetSystemInfo: %v", err)
	}
	if !info.IsLogin || !info.SystemReady || info.UserName != "demo***" {
		t.Fatalf("unexpected info: %+v", info)
	}

	dirs, err := cli.ListFolders(ctx, "/115open", false)
	if err != nil {
		t.Fatalf("ListFolders: %v", err)
	}
	if len(dirs) != 1 || dirs[0].Name != "Existing" {
		t.Fatalf("unexpected dirs: %+v", dirs)
	}

	cache := make(map[string]struct{})
	if err := cli.EnsurePath(ctx, "/115open/Media/Movies", cache); err != nil {
		t.Fatalf("EnsurePath: %v", err)
	}
	if len(createdFolders) != 2 || createdFolders[0] != "/115open/Media" || createdFolders[1] != "/115open/Media/Movies" {
		t.Fatalf("unexpected createdFolders: %v", createdFolders)
	}

	payload := bytes.Repeat([]byte("MiniSTRM-CD2-chunk-data-"), 200)
	localFile := filepath.Join(t.TempDir(), "movie.mkv")
	if err := os.WriteFile(localFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	var phases []string
	res, err := cli.UploadFile(ctx, localFile, "/115open/Media/Movies", "movie.mkv", UploadOptions{
		ChunkSize:         512,
		UploadImmediately: true,
		OnPhase: func(phase string, done, total int64) {
			phases = append(phases, phase)
		},
	})
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if res.FileHandle != 42 || res.BytesWritten != uint64(len(payload)) {
		t.Fatalf("unexpected upload result: %+v", res)
	}
	if !bytes.Equal(receivedContent, payload) {
		t.Fatalf("uploaded payload mismatch: got %d bytes want %d", len(receivedContent), len(payload))
	}
	if !sawAuth || !sawImmediate {
		t.Fatalf("expected auth=%v and immediate=%v", sawAuth, sawImmediate)
	}
	if len(createdFiles) != 1 || createdFiles[0] != "/115open/Media/Movies/movie.mkv" {
		t.Fatalf("unexpected createdFiles: %v", createdFiles)
	}
	if len(phases) == 0 {
		t.Fatal("expected progress phase callbacks")
	}

	// Verify Trailers-Only error decoding.
	_, err = cli.unaryCall(ctx, "NoSuchRPC", nil)
	if err == nil {
		t.Fatal("expected gRPC error for unknown RPC")
	}
	if se, ok := err.(*StatusError); !ok || se.Code != "12" || se.Message != "unimplemented rpc" {
		t.Fatalf("unexpected error: %v", err)
	}
}
