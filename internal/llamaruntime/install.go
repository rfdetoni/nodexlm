// Copyright (C) 2026 Rodrigo Felipe de Toni Grave
// SPDX-License-Identifier: AGPL-3.0-only
package llamaruntime

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/rfdetoni/nodexlm/internal/safedownload"
)

// A reviewed, immutable upstream release and per-artifact checksums.
// Update the tag and all hashes together, never download unverified "latest".
var repoURL = "https://github.com/ggml-org/llama.cpp/releases/download/" + Version + "/"

type Artifact struct{ Name, SHA256 string }

// The pinned source release has no reviewed official binary asset hashes.
// Do not reuse nightly archive names or hashes from a different source commit.
var releases = map[string]Artifact{}

func Backend(requested string) (string, error) {
	if requested == "" || requested == "auto" {
		if runtime.GOOS == "darwin" {
			return "metal", nil
		}
		// Prefer the portable CPU build unless the operator deliberately enables a
		// GPU backend. A visible GPU does not establish that drivers work.
		return "cpu", nil
	}
	if requested != "cpu" && requested != "vulkan" && requested != "metal" && requested != "cuda" {
		return "", fmt.Errorf("backend %q unsupported; use auto, cpu, vulkan, metal or cuda", requested)
	}
	return requested, nil
}
func installDir(home, backend string) string {
	return filepath.Join(home, "runtimes", "llama.cpp", Version, runtime.GOOS+"-"+runtime.GOARCH, backend+"-sealed-v1")
}
func exe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}
func executable(dir, name string) string {
	var found string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if d.Name() == exe(name) {
			found = p
			return io.EOF
		}
		return nil
	})
	return found
}
func Installed(home, backend string) (string, string, error) {
	b, err := Backend(backend)
	if err != nil {
		return "", "", err
	}
	dir := installDir(home, b)
	if err := verifyRuntimeCache(dir); err != nil {
		return "", "", err
	}
	server := executable(dir, "llama-server")
	if server == "" {
		return "", "", os.ErrNotExist
	}
	rpc := executable(dir, "ggml-rpc-server")
	if rpc == "" {
		rpc = executable(dir, "rpc-server")
	}
	return server, rpc, nil
}
func Ensure(ctx context.Context, home, backend string) (string, string, error) {
	b, err := Backend(backend)
	if err != nil {
		return "", "", err
	}
	if server, rpc, err := Installed(home, b); err == nil {
		return server, rpc, nil
	}
	a, ok := releases[runtime.GOOS+"/"+runtime.GOARCH+"/"+b]
	if !ok {
		// For source-only releases, use the same verified matching pair as RPC.
		return EnsureDistributed(ctx, home, b)
	}
	dir := installDir(home, b)
	unlock, err := lockRuntimeInstall(dir)
	if err != nil {
		return "", "", err
	}
	defer unlock()
	if server, rpc, err := Installed(home, b); err == nil {
		return server, rpc, nil
	}
	if err := quarantineRuntimeCache(dir); err != nil {
		return "", "", err
	}
	// Atomic directory installation: concurrent installers never overwrite a live runtime.
	stage, err := os.MkdirTemp(filepath.Dir(dir), ".llama-install-")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(stage)
	tmp, err := os.CreateTemp(stage, "download-")
	if err != nil {
		return "", "", err
	}
	defer tmp.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, repoURL+a.Name, nil)
	if err != nil {
		return "", "", err
	}
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", "", fmt.Errorf("official llama.cpp download HTTP %d", resp.StatusCode)
	}
	const maxArchive = int64(800 << 20)
	if resp.ContentLength > maxArchive {
		return "", "", errors.New("llama.cpp archive exceeds limit")
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, hash), io.LimitReader(resp.Body, maxArchive+1))
	if err != nil {
		return "", "", err
	}
	if n > maxArchive {
		return "", "", errors.New("llama.cpp archive exceeds limit")
	}
	if !strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), a.SHA256) {
		return "", "", errors.New("official llama.cpp archive SHA-256 mismatch")
	}
	if _, err = tmp.Seek(0, 0); err != nil {
		return "", "", err
	}
	payload := filepath.Join(stage, "payload")
	if err = os.Mkdir(payload, 0700); err != nil {
		return "", "", err
	}
	if strings.HasSuffix(a.Name, ".zip") {
		err = extractZip(tmp, payload)
	} else {
		err = extractTar(tmp, payload)
	}
	if err != nil {
		return "", "", err
	}
	if executable(payload, "llama-server") == "" {
		return "", "", errors.New("downloaded artifact has no llama-server binary")
	}
	if err := sealRuntimeCache(payload); err != nil {
		return "", "", err
	}
	if err = os.Rename(payload, dir); err != nil {
		if srv, rpc, existingErr := Installed(home, b); existingErr == nil {
			return srv, rpc, nil
		}
		return "", "", err
	}
	return Installed(home, b)
}
func securePath(root, name string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(name))
	if strings.HasPrefix(name, "/") || strings.Contains(name, ":") || clean == "." || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) || strings.Contains(name, "\\") {
		return "", errors.New("unsafe runtime archive path")
	}
	dest := filepath.Join(root, clean)
	rel, err := filepath.Rel(root, dest)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", errors.New("archive path escapes installation")
	}
	return dest, nil
}
func unpackFile(dst string, src io.Reader, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	written, err := io.Copy(f, io.LimitReader(src, 1<<30))
	if err == nil && written >= 1<<30 {
		err = errors.New("archive file exceeds limit")
	}
	if er := f.Close(); err == nil {
		err = er
	}
	if err != nil {
		return err
	}
	if mode&0111 != 0 {
		return os.Chmod(dst, 0700)
	}
	return nil
}

// extractTar accepts safe in-archive file aliases used for shared-library
// SONAMEs in official llama.cpp releases. Never extract a symbolic link
// directly: that would allow subsequent file entries to follow it outside
// the staging directory. Instead, defer all aliases until the complete
// regular-file payload has been extracted, resolve chains only to archive
// regular files, then materialize aliases with hard links to those files.
func extractTar(r io.Reader, root string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer gz.Close()
	return extractTarStream(gz, root, 2<<30)
}

func extractTarStream(r io.Reader, root string, maxExpanded int64) error {
	t := tar.NewReader(r)
	var total int64
	regular := make(map[string]bool)
	aliases := make(map[string]string)
	aliasOrder := make([]string, 0)
	finishAliases := func() error {
		for _, name := range aliasOrder {
			current := aliases[name]
			seen := map[string]bool{name: true}
			for !regular[current] {
				if seen[current] {
					return fmt.Errorf("runtime archive contains cyclic link at %q", name)
				}
				seen[current] = true
				next, ok := aliases[current]
				if !ok {
					return fmt.Errorf("runtime archive link %q does not target an extracted regular file", name)
				}
				current = next
			}
			source, err := securePath(root, current)
			if err != nil {
				return err
			}
			destination, err := securePath(root, name)
			if err != nil {
				return err
			}
			// Hard links stay within the staging filesystem and preserve the
			// executable flag. Unlike symlinks, they cannot later escape root
			// through a relative path or symlink resolution.
			if err := os.Link(source, destination); err != nil {
				return fmt.Errorf("materialize runtime library alias %q: %w", name, err)
			}
		}
		return nil
	}
	for i := 0; i < 4096; i++ {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			return finishAliases()
		}
		if err != nil {
			return err
		}
		// Some upstream tarballs explicitly include the archive root.
		// Only the directory entry itself is harmless; files/links named
		// "." still fail securePath.
		if h.Typeflag == tar.TypeDir && (h.Name == "." || h.Name == "./") {
			continue
		}
		extracted, err := securePath(root, h.Name)
		if err != nil {
			return err
		}
		name := path.Clean(h.Name)
		switch h.Typeflag {
		case tar.TypeDir:
			if aliases[name] != "" || regular[name] {
				return fmt.Errorf("runtime archive duplicate directory %q", name)
			}
			if err = os.MkdirAll(extracted, 0700); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if h.Size < 0 || h.Size > 1<<30 {
				return errors.New("oversized archive entry")
			}
			total += h.Size
			if total > maxExpanded {
				return errors.New("runtime archive expanded size limit exceeded")
			}
			if aliases[name] != "" || regular[name] {
				return fmt.Errorf("runtime archive duplicate file %q", name)
			}
			if err = unpackFile(extracted, t, os.FileMode(h.Mode)); err != nil {
				return err
			}
			regular[name] = true
		case tar.TypeSymlink, tar.TypeLink:
			// Preserve only aliases to regular files already present in the
			// verified archive. Symlink targets are relative to their parent;
			// TAR hardlink targets are relative to the archive root.
			if h.Linkname == "" || strings.HasPrefix(h.Linkname, "/") ||
				strings.ContainsAny(h.Linkname, ":\\") {
				return fmt.Errorf("unsafe runtime archive link target for %q", name)
			}
			if aliases[name] != "" || regular[name] {
				return fmt.Errorf("runtime archive duplicate alias %q", name)
			}
			target := path.Clean(h.Linkname)
			if h.Typeflag == tar.TypeSymlink {
				target = path.Clean(path.Join(path.Dir(name), target))
			}
			if _, err = securePath(root, target); err != nil {
				return fmt.Errorf("unsafe runtime archive link %q: %w", name, err)
			}
			aliases[name] = target
			aliasOrder = append(aliasOrder, name)
		default:
			return fmt.Errorf("runtime archive contains unsupported entry type %d at %q", h.Typeflag, h.Name)
		}
	}
	return errors.New("runtime archive has too many files")
}

func extractZip(f *os.File, root string) error {
	return extractZipBounded(f, root, 2<<30)
}

func extractZipBounded(f *os.File, root string, maxExpanded uint64) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	z, err := zip.NewReader(f, info.Size())
	if err != nil {
		return err
	}
	if len(z.File) > 4096 {
		return errors.New("runtime archive has too many files")
	}
	var total uint64
	for _, item := range z.File {
		dst, err := securePath(root, item.Name)
		if err != nil {
			return err
		}
		if item.Mode()&os.ModeSymlink != 0 {
			return errors.New("runtime archive contains symlink")
		}
		if item.FileInfo().IsDir() {
			if err = os.MkdirAll(dst, 0700); err != nil {
				return err
			}
			continue
		}
		if item.UncompressedSize64 > maxExpanded-total {
			return errors.New("runtime archive expanded size limit exceeded")
		}
		total += item.UncompressedSize64
		if total > maxExpanded {
			return errors.New("runtime archive expanded size limit exceeded")
		}
		rd, err := item.Open()
		if err != nil {
			return err
		}
		err = unpackFile(dst, rd, item.Mode())
		rd.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
func AutoExecutable(ctx context.Context, home, requested string) (string, error) {
	if requested != "" && requested != "llama-server" {
		return requested, nil
	}
	// The default must use the reviewed revision, not an unrelated PATH
	// binary. Custom binaries remain an explicit operator override.
	s, _, err := Ensure(ctx, home, "auto")
	return s, err
}

// Official release archives are preferred. When they were built without RPC,
// create a matched llama-server + ggml-rpc-server pair from the pinned upstream
// source. Both programs must use the same RPC protocol revision.

func SupportsRPC(ctx context.Context, server string) bool {
	// The precompiled release contains libggml.so.N beside the executable,
	// not in the system library path. Match the runtime environment used by
	// the Guest process, or --help will fail before checking RPC support.
	testCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(testCtx, server, "--help")
	cmd.Env = NativeEnvironment(server)
	out, err := cmd.CombinedOutput()
	// llama-server commonly prints help to stderr and exits 0 or 1.
	return (err == nil || len(out) > 0) && strings.Contains(string(out), "--rpc")
}

// Use a revision-scoped cache to isolate matching RPC protocol binaries.
// Earlier runtime releases may contain incompatible binaries
// libraries and must not be reused after upgrading the CLI.
func distributedDir(home, backend string) string {
	dir := installDir(home, backend) + "-rpc"
	if modelWideRPCBuild() {
		return dir + "-model-wide-v2-" + revision.RPCRelease
	}
	if nativeTraceBuild() || smolmaxSingleRowBuild(backend) {
		dir += "-" + revision.RPCRelease
		if nativeTraceBuild() {
			dir += "-native-trace-v1"
		}
		if smolmaxSingleRowBuild(backend) {
			dir += "-smolmax-row-v1"
		}
		return dir
	}
	if experimentalCUDASelected(backend) {
		return dir + "-" + experimentalCUDARelease
	}
	if publishedRPCSupported(backend) {
		return dir + "-" + revision.RPCRelease
	}
	return dir
}

func lockRuntimeInstall(dir string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return nil, err
	}
	return safedownload.LockTransfer(dir + ".lock")
}

func installedDistributed(home, backend string) (string, string, error) {
	dir := distributedDir(home, backend)
	if err := verifyRuntimeCache(dir); err != nil {
		return "", "", err
	}
	server := executable(dir, "llama-server")
	rpc := executable(dir, "ggml-rpc-server")
	if rpc == "" {
		rpc = executable(dir, "rpc-server")
	}
	if server == "" || rpc == "" {
		return "", "", os.ErrNotExist
	}
	return server, rpc, nil
}
func EnsureDistributed(ctx context.Context, home, requested string) (string, string, error) {
	backend, err := Backend(requested)
	if err != nil {
		return "", "", err
	}
	if server, rpc, err := installedDistributed(home, backend); err == nil && (!UnixRPCBundles() || SupportsUnixRPC(ctx, server)) {
		slog.Info("Using cached verified RPC runtime", "backend", backend, "version", Version)
		return server, rpc, nil
	}
	dest := distributedDir(home, backend)
	unlock, err := lockRuntimeInstall(dest)
	if err != nil {
		return "", "", err
	}
	defer unlock()
	if server, rpc, err := installedDistributed(home, backend); err == nil && (!UnixRPCBundles() || SupportsUnixRPC(ctx, server)) {
		return server, rpc, nil
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	if err := quarantineRuntimeCache(dest); err != nil {
		return "", "", err
	}
	// Prefer a ready-to-run, pinned RPC pair: ordinary Linux Guests should not
	// need CMake, a compiler or root access just to join a trusted cluster.
	var publishedErr error
	if !modelWideRPCBuild() && experimentalCUDASelected(backend) {
		s, p, err := fetchPublishedRPC(ctx, home, backend, experimentalCUDABaseURL)
		if err != nil {
			return "", "", fmt.Errorf("verified experimental CUDA download: %w", err)
		}
		if !SupportsRPC(ctx, s) || !SupportsUnixRPC(ctx, s) {
			return "", "", errors.New("experimental CUDA runtime failed RPC capability probe; check CUDA dependencies")
		}
		return s, p, nil
	}
	if modelWideRPCBuild() || nativeTraceBuild() || smolmaxSingleRowBuild(backend) {
		slog.Info("Opt-in native optimization requires a separate pinned source build")
	} else if publishedRPCSupported(backend) {
		slog.Info("Checking verified RPC runtime download", "platform", runtime.GOOS+"/"+runtime.GOARCH, "backend", backend, "release", revision.RPCRelease)
		var s, p string
		s, p, publishedErr = fetchPublishedRPC(ctx, home, backend, publishedRPCBaseURL)
		if publishedErr == nil && SupportsRPC(ctx, s) && (!UnixRPCBundles() || SupportsUnixRPC(ctx, s)) {
			slog.Info("Verified RPC runtime ready", "backend", backend, "version", Version)
			return s, p, nil
		}
		if publishedErr == nil {
			publishedErr = errors.New("downloaded runtime lacks RPC support")
		}
		if os.Getenv("NODEXLM_RPC_MIRROR_URL") != "" {
			return "", "", fmt.Errorf("explicit RPC mirror failed: %w", publishedErr)
		}
		slog.Warn("Verified RPC runtime unavailable; trying alternate installation", "backend", backend, "error", publishedErr)
	}
	// Existing official archives may already include matching RPC binaries.
	if _, ok := releases[runtime.GOOS+"/"+runtime.GOARCH+"/"+backend]; ok && !modelWideRPCBuild() {
		server, rpc, err := Ensure(ctx, home, backend)
		if err == nil && rpc != "" && SupportsRPC(ctx, server) && (!UnixRPCBundles() || SupportsUnixRPC(ctx, server)) {
			return server, rpc, nil
		}
	}
	// Some official releases omit GGML_RPC. Automatically build the missing
	// backend from exactly the same signed release source for both executables.
	slog.Warn("Precompiled RPC runtime unavailable; checking native source build prerequisites",
		"backend", backend, "version", Version)
	if _, err := exec.LookPath("cmake"); err != nil {
		if publishedErr != nil {
			return "", "", fmt.Errorf("precompiled RPC download failed: %v; local fallback requires git, CMake and a C/C++ compiler (Ubuntu/Debian: sudo apt install -y git cmake build-essential)", publishedErr)
		}
		return "", "", errors.New("RPC runtime requires CMake and a C/C++ compiler to build the pinned llama.cpp release (Ubuntu/Debian: sudo apt install -y git cmake build-essential)")
	}
	if backend == "cuda" && runtime.GOOS != "linux" {
		return "", "", errors.New("automatic CUDA source build is currently supported on Linux; use a matching custom RPC binary on other systems")
	}
	if _, err := exec.LookPath("c++"); err != nil {
		return "", "", errors.New("RPC source build requires a C++ compiler (Ubuntu/Debian: sudo apt install -y build-essential)")
	}
	if _, err := exec.LookPath("git"); err != nil {
		return "", "", errors.New("RPC runtime needs git to retrieve pinned llama.cpp source")
	}
	// A downloaded but incompatible candidate must not mask the source build.
	if err := quarantineRuntimeCache(dest); err != nil {
		return "", "", err
	}
	stage, err := os.MkdirTemp(filepath.Dir(dest), ".build-rpc-")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(stage)
	src := filepath.Join(stage, "src")
	slog.Info("Fetching pinned llama.cpp sources for RPC fallback", "version", Version)
	fetch := exec.CommandContext(ctx, "git", "clone", "--quiet", "--depth=1", "--branch", Version, "https://github.com/ggml-org/llama.cpp", src)
	fetch.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := fetch.CombinedOutput(); err != nil {
		return "", "", fmt.Errorf("fetch upstream llama.cpp: %w: %s", err, string(out))
	}
	rev := exec.CommandContext(ctx, "git", "-C", src, "rev-parse", "HEAD")
	raw, err := rev.Output()
	if err != nil || strings.TrimSpace(string(raw)) != SourceCommit {
		return "", "", errors.New("pinned llama.cpp source commit mismatch")
	}
	if err := applyRPCPatch(ctx, src, backend); err != nil {
		return "", "", err
	}
	build := filepath.Join(stage, "build")
	flags := []string{
		"-S", src, "-B", build,
		"-DGGML_RPC=ON", "-DGGML_RPC_RDMA=OFF", "-DGGML_OPENMP=OFF",
		"-DLLAMA_BUILD_TESTS=OFF", "-DLLAMA_BUILD_EXAMPLES=ON", "-DLLAMA_BUILD_SERVER=ON",
		"-DLLAMA_BUILD_UI=OFF", "-DLLAMA_USE_PREBUILT_UI=OFF",
		"-DCMAKE_BUILD_TYPE=Release",
	}
	switch backend {
	case "vulkan":
		flags = append(flags, "-DGGML_VULKAN=ON")
	case "metal":
		flags = append(flags, "-DGGML_METAL=ON")
	case "cuda":
		flags = append(flags, "-DGGML_CUDA=ON", "-DGGML_NATIVE=OFF", "-DLLAMA_CURL=OFF")
	}
	slog.Info("Configuring native RPC source fallback", "backend", backend)
	configure := exec.CommandContext(ctx, "cmake", flags...)
	if out, err := configure.CombinedOutput(); err != nil {
		return "", "", fmt.Errorf("configure llama.cpp with RPC: %w: %s", err, string(out))
	}
	slog.Info("Compiling native RPC runtime fallback", "backend", backend)
	jobs := strconv.Itoa(max(2, min(runtime.NumCPU(), 8)))
	compile := exec.CommandContext(ctx, "cmake", "--build", build, "--config", "Release", "--parallel", jobs, "--target", "llama-server", "ggml-rpc-server")
	if out, err := compile.CombinedOutput(); err != nil {
		return "", "", fmt.Errorf("build llama.cpp with RPC: %w: %s", err, string(out))
	}
	// Keep the complete bin directory so sibling ggml dynamic libraries remain
	// alongside the executables on Linux, Windows and macOS.
	bin := filepath.Join(build, "bin")
	if executable(bin, "llama-server") == "" || (executable(bin, "ggml-rpc-server") == "" && executable(bin, "rpc-server") == "") {
		return "", "", errors.New("upstream RPC build did not produce both required programs")
	}
	if err := sealRuntimeCache(bin); err != nil {
		return "", "", err
	}
	if err := os.Rename(bin, dest); err != nil {
		if s, p, e := installedDistributed(home, backend); e == nil {
			return s, p, nil
		}
		return "", "", err
	}
	return installedDistributed(home, backend)
}
