package llamaruntime

import (
	"crypto/sha256"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestOptionalRuntimeArtifactAdmission(t *testing.T) {
	for _, id := range []string{"llamafile", "koboldcpp"} {
		a, ok := optionalRuntimeArtifact(id, "linux", "amd64")
		if !ok || len(a.digest) != 64 || a.size <= 0 || a.version == "latest" {
			t.Fatalf("unreviewed artifact: %+v", a)
		}
		if _, ok := optionalRuntimeArtifact(id, "android", "arm64"); ok {
			t.Fatal("desktop executable admitted on Android")
		}
	}
	if _, ok := optionalRuntimeArtifact("vllm", "linux", "amd64"); ok {
		t.Fatal("unreviewed backend admitted")
	}
}

func TestOptionalRuntimeRejectsCorruptOrTruncatedDownload(t *testing.T) {
	a := optionalArtifact{size: 4, digest: fmt.Sprintf("%x", sha256.Sum256([]byte("test")))}
	for _, data := range []string{"tes", "test!", "xxxx"} {
		if err := copyOptionalArtifact(io.Discard, strings.NewReader(data), a); err == nil {
			t.Fatalf("accepted invalid download %q", data)
		}
	}
	if err := copyOptionalArtifact(io.Discard, strings.NewReader("test"), a); err != nil {
		t.Fatal(err)
	}
}

func TestOptionalRuntimePlatformDetection(t *testing.T) {
	for _, tc := range []struct {
		raw, want string
	}{
		{"ID=ubuntu\nVERSION_ID=\"24.04\"\n", "linux-ubuntu24"},
		{"ID=ubuntu\nVERSION_ID=22.04\n", "linux-ubuntu22"},
		{"ID=debian\nVERSION_ID=24.04\n", "linux"},
		{"ID=ubuntu\nVERSION_ID=26.04\n", "linux"},
	} {
		if got := openVINOPlatform(tc.raw); got != tc.want {
			t.Fatalf("wrong platform: %q, want %q", got, tc.want)
		}
	}
	if _, ok := optionalRuntimeArtifact("openvino", "linux", "amd64"); ok {
		t.Fatal("unreviewed Linux distribution admitted")
	}
}
