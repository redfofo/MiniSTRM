package cd2

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
)

func testEncodeVarintField(dst []byte, field int, v uint64) []byte {
	dst = binary.AppendUvarint(dst, uint64(field)<<3)
	return binary.AppendUvarint(dst, v)
}

func testFrameMsg(payload []byte) []byte {
	out := make([]byte, 5+len(payload))
	binary.BigEndian.PutUint32(out[1:5], uint32(len(payload)))
	copy(out[5:], payload)
	return out
}

func TestUploadFileRejectsShortWriteConfirmation(t *testing.T) {
	tmp := t.TempDir()
	local := filepath.Join(tmp, "sample.bin")
	if err := os.WriteFile(local, make([]byte, 30), 0o644); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler: h2c.NewHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/grpc")
			w.Header().Set("Trailer", "Grpc-Status, Grpc-Message")
			w.WriteHeader(http.StatusOK)
			switch r.URL.Path {
			case "/clouddrive.CloudDriveFileSrv/CreateFile":
				var msg []byte
				msg = testEncodeVarintField(msg, 1, 42)
				_, _ = w.Write(testFrameMsg(msg))
			case "/clouddrive.CloudDriveFileSrv/WriteToFileStream":
				_, _ = io.Copy(io.Discard, r.Body)
				// Confirm only 29 of 30 bytes written.
				var msg []byte
				msg = testEncodeVarintField(msg, 1, 29)
				_, _ = w.Write(testFrameMsg(msg))
			case "/clouddrive.CloudDriveFileSrv/CloseFile":
				var msg []byte
				msg = testEncodeVarintField(msg, 1, 1)
				_, _ = w.Write(testFrameMsg(msg))
			}
			w.Header().Set("Grpc-Status", "0")
		}), &http2.Server{}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	cli, err := NewClient("http://"+ln.Addr().String(), "tok")
	if err != nil {
		t.Fatal(err)
	}
	_, err = cli.UploadFile(context.Background(), local, "/media", "sample.bin", UploadOptions{UploadImmediately: true})
	if !errors.Is(err, ErrIncompleteUpload) {
		t.Fatalf("expected ErrIncompleteUpload, got %v", err)
	}
}
