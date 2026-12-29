// SPDX-License-Identifier: AGPL-3.0-only
package kittruntime

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

func TestExtractPrebuilt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries []string
		mode    os.FileMode
		valid   bool
	}{
		{"exact", []string{Engine, "LICENSE.md", "NOTICE.md", "UPSTREAM.md"}, 0600, true},
		{"traversal", []string{Engine, "../LICENSE.md", "NOTICE.md", "UPSTREAM.md"}, 0600, false},
		{"duplicate", []string{Engine, "LICENSE.md", "LICENSE.md", "UPSTREAM.md"}, 0600, false},
		{"link", []string{Engine, "LICENSE.md", "NOTICE.md", "UPSTREAM.md"}, os.ModeSymlink | 0600, false},
		{"extra", []string{Engine, "LICENSE.md", "NOTICE.md", "UPSTREAM.md", "untrusted"}, 0600, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			archive := filepath.Join(root, "runtime.zip")
			f, err := os.Create(archive)
			if err != nil {
				t.Fatal(err)
			}
			z := zip.NewWriter(f)
			for _, name := range tc.entries {
				header := &zip.FileHeader{Name: name, Method: zip.Store}
				header.SetMode(tc.mode)
				w, err := z.CreateHeader(header)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = w.Write([]byte("fixture")); err != nil {
					t.Fatal(err)
				}
			}
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(root, "out")
			err = extractPrebuilt(archive, Engine, out)
			if (err == nil) != tc.valid {
				t.Fatalf("unexpected result %v", err)
			}
			if tc.valid {
				got, err := os.ReadFile(filepath.Join(out, Engine))
				if err != nil || string(got) != "fixture" {
					t.Fatalf("executable bytes: %q %v", got, err)
				}
			}
		})
	}
}
