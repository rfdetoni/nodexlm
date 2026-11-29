package llamaruntime

import (
	"strings"
	"testing"
)

func TestLLMsterArtifactAndChecksum(t *testing.T) {
	for _, platform := range []string{"linux", "darwin", "windows"} {
		for _, arch := range []string{"amd64", "arm64"} {
			name, extension, ok := llmsterArtifact(platform, arch)
			if !ok || !strings.HasPrefix(name, llmsterVersion+"-") || extension == "" {
				t.Fatalf("bad vendor artifact: %s/%s", platform, arch)
			}
		}
	}
	if _, _, ok := llmsterArtifact("android", "arm64"); ok {
		t.Fatal("desktop bootstrap admitted on Android")
	}
	if _, err := parseLLMsterChecksum([]byte(strings.Repeat("a", 128) + "\n")); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"", "bad", strings.Repeat("z", 128)} {
		if _, err := parseLLMsterChecksum([]byte(raw)); err == nil {
			t.Fatal("invalid vendor checksum accepted")
		}
	}
}

func TestLLMsterPrivateEnvironment(t *testing.T) {
	env := llmsterPrivateEnvironment([]string{"HOME=/other", "LMS_NO_MODIFY_PATH=0", "PATH=/usr/bin", "USERPROFILE=/other"}, "/private")
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "/other") || strings.Contains(joined, "LMS_NO_MODIFY_PATH=0") ||
		!strings.Contains(joined, "HOME=/private") || !strings.Contains(joined, "PATH=/usr/bin") {
		t.Fatalf("unexpected private environment: %q", joined)
	}
}
