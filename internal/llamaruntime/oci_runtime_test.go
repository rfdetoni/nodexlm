package llamaruntime

import (
	"fmt"
	"strings"
	"testing"
)

func TestOCIProvisioningPins(t *testing.T) {
	for _, id := range []string{"tgi", "tabbyapi", "tensorrt-llm"} {
		pin, ok := ociRuntimeArtifact(id, "linux", "amd64", true)
		if !ok || !strings.Contains(pin.reference, "@sha256:") || pin.disk == 0 {
			t.Fatalf("missing digest pin for %s", id)
		}
		if _, ok := ociRuntimeArtifact(id, "android", "arm64", true); ok {
			t.Fatal("desktop container admitted on Android")
		}
		raw := []byte(fmt.Sprintf(`{"Os":"linux","Architecture":"amd64","RepoDigests":[%q]}`, pin.reference))
		if !matchesOCIImage(raw, pin) {
			t.Fatal("correct image rejected")
		}
		if matchesOCIImage([]byte(`{"Os":"linux","Architecture":"amd64","RepoDigests":["other@sha256:bad"]}`), pin) {
			t.Fatal("wrong image accepted")
		}
	}
	if _, ok := ociRuntimeArtifact("tgi", "linux", "amd64", false); !ok {
		t.Fatal("missing CPU TGI candidate")
	}
	if _, ok := ociRuntimeArtifact("tensorrt-llm", "linux", "amd64", false); ok {
		t.Fatal("GPU-only runtime admitted without GPU")
	}
}
