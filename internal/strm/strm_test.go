package strm

import (
	"os"
	"path/filepath"
	"testing"

	"ministrm/internal/pan115"
)

func TestPlaybackURLAndFingerprint(t *testing.T) {
	got := PlaybackURL("http://127.0.0.1:8090/", "abc123", "/Movies/Dune (2021)/Dune.mkv", false)
	want := "http://127.0.0.1:8090/redirect/p/abc123/Dune.mkv"
	if got != want {
		t.Fatalf("raw URL:\ngot:  %s\nwant: %s", got, want)
	}

	gotISO := PlaybackURL("http://127.0.0.1:8090", "iso1", "/BD/Film.ISO", true)
	wantISO := "http://127.0.0.1:8090/redirect/p/iso1/Film.ISO"
	if gotISO != wantISO {
		t.Fatalf("iso URL:\ngot:  %s\nwant: %s", gotISO, wantISO)
	}

	gotSpaceRaw := PlaybackURL("http://127.0.0.1:8090", "p1", "/A B/My Film (2026).mkv", false)
	wantSpaceRaw := "http://127.0.0.1:8090/redirect/p/p1/My Film (2026).mkv"
	if gotSpaceRaw != wantSpaceRaw {
		t.Fatalf("space raw URL:\ngot:  %s\nwant: %s", gotSpaceRaw, wantSpaceRaw)
	}

	gotSpace := PlaybackURL("http://127.0.0.1:8090", "p1", "/A B/My Film (2026).mkv", true)
	wantSpace := "http://127.0.0.1:8090/redirect/p/p1/My%20Film%20%282026%29.mkv"
	if gotSpace != wantSpace {
		t.Fatalf("space encoded URL:\ngot:  %s\nwant: %s", gotSpace, wantSpace)
	}

	fp := MediaFingerprint(pan115.PanFile{
		FileID: "1", ParentID: "2", SHA1: "AAA", Size: 100, ModifiedAt: 50, Name: "a.mkv",
	})
	if len(fp) != 40 {
		t.Fatalf("expected 40-char sha1 hex, got %q", fp)
	}
}

func TestAtomicWriteAndRemoveEmptyParents(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "Movies", "Dune", "Dune.strm")
	if err := AtomicWrite(target, "http://host/redirect?pickcode=x&filepath=/a"); err != nil {
		t.Fatalf("AtomicWrite: %v", err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(data) != "http://host/redirect?pickcode=x&filepath=/a" {
		t.Fatalf("unexpected content: %q", string(data))
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	RemoveEmptyParentDirs(target, root)
	if _, err := os.Stat(filepath.Join(root, "Movies")); !os.IsNotExist(err) {
		t.Fatalf("expected empty Movies dir removed, err=%v", err)
	}
}

func TestTargetSTRMPathPreventsTraversal(t *testing.T) {
	root := t.TempDir()
	if _, err := TargetSTRMPath(root, "../../etc/passwd.mkv"); err == nil {
		t.Fatal("expected traversal error")
	}
	got, err := TargetSTRMPath(root, "/Movies/Dune.mkv")
	if err != nil {
		t.Fatalf("TargetSTRMPath: %v", err)
	}
	want := filepath.Join(root, "Movies", "Dune.strm")
	if got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestRenderPlaybackURLTemplates(t *testing.T) {
	simple := RenderPlaybackURL(
		"{{redirect_base}}/redirect/p/{{pick_code}}/{{filename}}",
		"http://10.0.0.10:3005/",
		"999",
		"abc123",
		"/Movies/Dune (2021).mkv",
		false,
	)
	wantSimple := "http://10.0.0.10:3005/redirect/p/abc123/Dune (2021).mkv"
	if simple != wantSimple {
		t.Fatalf("simple template:\ngot:  %s\nwant: %s", simple, wantSimple)
	}
	full := RenderPlaybackURL(
		"{{redirect_base}}/redirect/p/{{pick_code}}{{cloud_path}}",
		"http://10.0.0.10:3005/",
		"999",
		"abc123",
		"/Movies/Dune (2021).mkv",
		false,
	)
	wantFull := "http://10.0.0.10:3005/redirect/p/abc123/Movies/Dune (2021).mkv"
	if full != wantFull {
		t.Fatalf("full template:\ngot:  %s\nwant: %s", full, wantFull)
	}
	if err := ValidateURLTemplate("http://a\nb"); err == nil {
		t.Fatal("expected newline control char rejection")
	}
	if err := ValidateURLTemplate("{{redirect_base}/redirect"); err == nil {
		t.Fatal("expected unclosed brace rejection")
	}
}
