package llamaruntime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
)

const runtimeIntegrityManifest = "runtime-integrity.json"
const maxRuntimeManifest = 1 << 20

// Seal only trusted, private staging trees after a pinned archive has been
// verified or a pinned source build completed. This detects local corruption,
// not an attacker who can replace both the files and the local manifest.
func runtimeTreeDigests(root string) (map[string]string, error) {
	return runtimeTreeDigestsBounded(root, 4096)
}

func runtimeTreeDigestsBounded(root string, maxFiles int) (map[string]string, error) {
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return nil, errors.New("runtime cache must be a real directory")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string)
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if name == runtimeIntegrityManifest {
			if entry.IsDir() {
				return errors.New("runtime manifest is a directory")
			}
			return nil
		}
		if len(out) >= maxFiles {
			return errors.New("runtime inventory exceeds file limit")
		}
		if entry.IsDir() {
			out[name] = "dir"
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			// Source builds may contain relative library aliases. Never
			// accept absolute links, directory links or targets outside root.
			target, err := os.Readlink(path)
			if err != nil || filepath.IsAbs(target) || filepath.VolumeName(target) != "" {
				return errors.New("unsafe runtime library alias")
			}
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil {
				return err
			}
			inside, err := filepath.Rel(root, resolved)
			if err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(os.PathSeparator)) || inside == runtimeIntegrityManifest {
				return errors.New("runtime library alias escapes inventory")
			}
			stat, err := os.Stat(resolved)
			if err != nil || !stat.Mode().IsRegular() {
				return errors.New("runtime library alias must target a regular file")
			}
			out[name] = "link:" + target
			return nil
		}
		digest, err := runtimeFileDigest(path)
		if err != nil {
			return err
		}
		out[name] = digest
		return nil
	})
	return out, err
}

func runtimeFileDigest(path string) (string, error) {
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() {
		return "", errors.New("invalid runtime file")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(before, opened) {
		return "", errors.New("runtime file changed before hashing")
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, before.Size()+1))
	if err != nil {
		return "", err
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, after) || n != before.Size() || before.Size() != after.Size() || before.Mode() != after.Mode() || !before.ModTime().Equal(after.ModTime()) {
		return "", errors.New("runtime file changed during hashing")
	}
	return fmt.Sprintf("%o:%s", before.Mode().Perm(), hex.EncodeToString(h.Sum(nil))), nil
}

func sealRuntimeCache(root string) error {
	return sealRuntimeCacheBounded(root, 4096, maxRuntimeManifest)
}

func sealRuntimeCacheBounded(root string, maxFiles, maxManifest int) error {
	digests, err := runtimeTreeDigestsBounded(root, maxFiles)
	if err != nil {
		return err
	}
	if len(digests) == 0 {
		return errors.New("empty runtime inventory")
	}
	raw, err := json.Marshal(digests)
	if err != nil || len(raw) > maxManifest {
		return errors.New("runtime integrity manifest exceeds limit")
	}
	f, err := os.OpenFile(filepath.Join(root, runtimeIntegrityManifest), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	return errors.Join(err, f.Sync(), f.Close())
}

func verifyRuntimeCache(root string) error {
	return verifyRuntimeCacheBounded(root, 4096, maxRuntimeManifest)
}

func verifyRuntimeCacheBounded(root string, maxFiles, maxManifest int) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("invalid runtime cache directory")
	}
	manifest := filepath.Join(root, runtimeIntegrityManifest)
	info, err = os.Lstat(manifest)
	if err != nil || !info.Mode().IsRegular() || info.Size() > int64(maxManifest) {
		return errors.New("runtime integrity manifest missing or invalid")
	}
	f, err := os.Open(manifest)
	if err != nil {
		return err
	}
	raw, readErr := io.ReadAll(io.LimitReader(f, int64(maxManifest)+1))
	if err := errors.Join(readErr, f.Close()); err != nil {
		return err
	}
	var expected map[string]string
	if len(raw) > maxManifest || json.Unmarshal(raw, &expected) != nil || len(expected) == 0 || len(expected) > maxFiles {
		return errors.New("invalid runtime integrity manifest")
	}
	actual, err := runtimeTreeDigestsBounded(root, maxFiles)
	if err != nil {
		return err
	}
	if !maps.Equal(expected, actual) {
		return errors.New("runtime integrity inventory or SHA-256 mismatch")
	}
	return nil
}

// Caller serializes installation. Never delete the only potentially
// recoverable copy. Legacy unsealed directories are left untouched.
func quarantineRuntimeCache(dir string) error {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	stage, err := os.MkdirTemp(filepath.Dir(dir), ".invalid-runtime-")
	if err != nil {
		return err
	}
	if err := os.Rename(dir, filepath.Join(stage, "runtime")); err != nil {
		_ = os.Remove(stage)
		return err
	}
	return nil
}
