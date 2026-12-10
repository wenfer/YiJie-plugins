package dlutil

import (
	"crypto/sha1"
	"encoding/base32"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeBaseURL(t *testing.T) {
	got, err := NormalizeBaseURL("http://192.168.1.10:9091", "/transmission/rpc")
	if err != nil || got != "http://192.168.1.10:9091/transmission/rpc" {
		t.Fatalf("unexpected normalized URL: got=%q err=%v", got, err)
	}
	gotExplicit, err := NormalizeBaseURL("http://192.168.1.10:9091/custom/rpc/", "/transmission/rpc")
	if err != nil || gotExplicit != "http://192.168.1.10:9091/custom/rpc" {
		t.Fatalf("expected explicit path preserved: got=%q err=%v", gotExplicit, err)
	}
	if _, err := NormalizeBaseURL("ftp://192.168.1.10", ""); err == nil {
		t.Fatalf("expected non-http scheme rejected")
	}
}

func TestPathMappingsAndJoin(t *testing.T) {
	mappings := ParsePathMappings(`
# comment
/downloads=/host/dl
/downloads/series=/host/series
`)
	if len(mappings) != 2 {
		t.Fatalf("expected 2 mappings, got %d", len(mappings))
	}
	if got := ApplyPathMappings(JoinRemoteSavePath("/downloads/series", "Andor/E01.mkv"), mappings); got != filepath.Clean("/host/series/Andor/E01.mkv") {
		t.Fatalf("expected longest prefix match, got %q", got)
	}
	if got := ApplyPathMappings("/downloads/movies/Dune.mkv", mappings); got != filepath.Clean("/host/dl/movies/Dune.mkv") {
		t.Fatalf("expected shorter prefix match, got %q", got)
	}
}

func TestFilterVideoFiles(t *testing.T) {
	in := []MediaFile{
		{Name: "Show/Sample/sample.mkv", Size: 25 * 1024 * 1024},
		{Name: "Show/sample-clip.mkv", Size: 20 * 1024 * 1024},
		{Name: "Show/NCOP1.mkv", Size: 30 * 1024 * 1024},
		{Name: "Show/poster.jpg", Size: 500 * 1024},
		{Name: "Show/E02.mkv", Size: 500 * 1024 * 1024},
		{Name: "Show/tiny-ad.mp4", Size: 2 * 1024 * 1024},
		{Name: "Show/E01.mkv", Size: 450 * 1024 * 1024},
	}
	out := FilterVideoFiles(in)
	if len(out) != 2 || out[0].Name != "Show/E01.mkv" || out[1].Name != "Show/E02.mkv" {
		t.Fatalf("unexpected filtered sorted files: %+v", out)
	}
}

func TestMagnetAndTorrentHash(t *testing.T) {
	want := "0123456789abcdef0123456789abcdef01234567"
	if got, ok := ExtractMagnetBTIH("magnet:?xt=urn:btih:" + strings.ToUpper(want)); !ok || got != want {
		t.Fatalf("hex magnet mismatch: ok=%v got=%q", ok, got)
	}
	rawBytes, _ := hex.DecodeString(want)
	b32 := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(rawBytes)
	if got, ok := ExtractMagnetBTIH("magnet:?xt=urn:btih:" + b32); !ok || got != want {
		t.Fatalf("base32 magnet mismatch: ok=%v got=%q", ok, got)
	}

	infoDict := fmt.Sprintf("d4:name%d:%s12:piece lengthi16384e6:pieces20:12345678901234567890e", len("Dune"), "Dune")
	sum := sha1.Sum([]byte(infoDict))
	wantTorrent := hex.EncodeToString(sum[:])
	torrent := []byte("d8:announce21:http://tracker.local/4:info" + infoDict + "e")
	gotTorrent, err := ComputeTorrentInfoHash(torrent)
	if err != nil || gotTorrent != wantTorrent {
		t.Fatalf("ComputeTorrentInfoHash mismatch: err=%v got=%q want=%q", err, gotTorrent, wantTorrent)
	}
}
