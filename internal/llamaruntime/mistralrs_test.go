package llamaruntime

import "testing"

func TestMistralRSArtifactCatalog(t *testing.T) {
	for _, platform := range []struct{ os, arch string }{
		{"linux", "amd64"}, {"linux", "arm64"}, {"windows", "amd64"}, {"darwin", "arm64"},
	} {
		a, cpuOnly, ok := mistralRSArtifact(platform.os, platform.arch)
		if !ok || a.Name == "" || len(a.SHA256) != 64 || cpuOnly == (platform.os == "darwin") {
			t.Fatalf("invalid artifact for %s/%s: %+v", platform.os, platform.arch, a)
		}
	}
	for _, platform := range []struct{ os, arch string }{
		{"android", "arm64"}, {"windows", "arm64"}, {"darwin", "amd64"},
	} {
		if _, _, ok := mistralRSArtifact(platform.os, platform.arch); ok {
			t.Fatalf("unreviewed platform admitted: %s/%s", platform.os, platform.arch)
		}
	}
}
