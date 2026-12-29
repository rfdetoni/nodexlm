package local

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKittCalibrationValidatesCoverage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	raw := `{"checkpoint":"` + strings.Repeat("a", 64) + `","context":2048,"samples":[{"endpoint":"127.0.0.1:1234","start":0,"end":2,"stage_ms":1.4},{"endpoint":"","start":2,"end":4,"stage_ms":2.1}]}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readKittCalibration(path, 2048, 4, []string{"127.0.0.1:1234"}); err != nil {
		t.Fatal(err)
	}
	if _, err := readKittCalibration(path, 2048, 4, []string{"127.0.0.1:4321"}); err == nil {
		t.Fatal("stale endpoint accepted")
	}
	if _, err := readKittCalibration(path, 2048, 5, []string{"127.0.0.1:1234"}); err == nil {
		t.Fatal("incomplete stage coverage accepted")
	}
}
