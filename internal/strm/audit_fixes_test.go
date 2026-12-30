package strm

import "testing"

func TestRenderPlaybackURLEncodedCloudPathPreservesSlashes(t *testing.T) {
	got := RenderPlaybackURL(
		"{{redirect_base}}/redirect/p/{{pick_code}}{{encoded_cloud_path}}?fid={{file_id}}",
		"http://10.0.0.10:3005",
		"f 1",
		"pc/1",
		"/Movies/Dune (2021).mkv",
		true,
	)
	want := "http://10.0.0.10:3005/redirect/p/pc%2F1/Movies/Dune%20%282021%29.mkv?fid=f%201"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
