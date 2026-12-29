// Copyright (C) 2026 Rodrigo Felipe de Toni Grave
// SPDX-License-Identifier: AGPL-3.0-only
package kittruntime

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rfdetoni/nodexlm/internal/netclient"
	"github.com/rfdetoni/nodexlm/internal/protocol"
	"github.com/rfdetoni/nodexlm/internal/safedownload"
)

// EnsureModel downloads only the signed digest from the paired Host. It
// stages into a private temporary file, verifies before publishing, and
// retains only private resumable prefixes; final SHA-256 gates publication.
func EnsureModel(ctx context.Context, client *netclient.Client, home, digest string, size int64) (string, error) {
	path, _, err := EnsureModelIdentity(ctx, client, home, digest, size)
	return path, err
}

// EnsureModelIdentity hashes the raw transfer and native single-GGUF identity
// together, avoiding a redundant multi-GiB disk scan before worker readiness.
func EnsureModelIdentity(ctx context.Context, client *netclient.Client, home, digest string, size int64) (string, string, error) {
	if !protocol.IsSHA256Hex(digest) || size < 8 || size > 150<<30 || client == nil || client.NodeID == "" || client.Token == "" || !strings.HasPrefix(client.Base, "https://") {
		return "", "", errors.New("invalid signed KITT checkpoint request")
	}
	root := filepath.Join(home, "runtimes", Engine, "models")
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", "", err
	}
	dest := filepath.Join(root, digest+".gguf")
	unlock, err := safedownload.LockTransfer(dest + ".lock")
	if err != nil {
		return "", "", err
	}
	defer unlock()

	if st, err := os.Lstat(dest); err == nil {
		if !st.Mode().IsRegular() || st.Size() != size {
			return "", "", errors.New("invalid cached checkpoint; remove it explicitly")
		}
		file, err := os.Open(dest)
		if err != nil {
			return "", "", err
		}
		raw, native := sha256.New(), newNativeIdentity(size)
		n, err := io.Copy(io.MultiWriter(raw, native), io.LimitReader(file, size+1))
		_ = file.Close()
		if err != nil || n != size || hex.EncodeToString(raw.Sum(nil)) != digest {
			return "", "", errors.New("cached checkpoint checksum mismatch")
		}
		return dest, finishNativeIdentity(native), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	stage := dest + ".part"
	var offset int64
	if st, err := os.Lstat(stage); err == nil {
		if !st.Mode().IsRegular() || st.Size() > size {
			return "", "", errors.New("invalid KITT partial checkpoint")
		}
		offset = st.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	if free, err := safedownload.FreeBytes(root); err == nil && free < uint64(size-offset)+(256<<20) {
		return "", "", errors.New("not enough disk for verified KITT checkpoint and reserve")
	}
	out, err := os.OpenFile(stage, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return "", "", err
	}
	defer out.Close()
	raw, native := sha256.New(), newNativeIdentity(size)
	if n, err := io.Copy(io.MultiWriter(raw, native), io.LimitReader(out, offset)); err != nil || n != offset {
		return "", "", errors.New("cannot hash partial checkpoint")
	}
	// Keep only contiguous bytes from validated TLS responses. Rehash on
	// restart and never trust a partial prefix until the signed final hash matches.
	for attempt := 0; offset < size && attempt < 3; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, client.Base+"/v1/nodes/kitt/model/"+digest, nil)
		if err != nil {
			return "", "", err
		}
		req.Header.Set("Authorization", "Bearer "+client.Token)
		req.Header.Set("X-Nodex-Node", client.NodeID)
		req.Header.Set("Accept-Encoding", "identity")
		status := http.StatusOK
		if offset > 0 {
			status = http.StatusPartialContent
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
			req.Header.Set("If-Range", "\""+digest+"\"")
		}
		response, err := client.HTTP.Do(req)
		if err == nil {
			encoding := response.Header.Get("Content-Encoding")
			if response.StatusCode != status || response.ContentLength != size-offset || response.Header.Get("ETag") != "\""+digest+"\"" ||
				(encoding != "" && encoding != "identity") || (offset > 0 && response.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", offset, size-1, size)) {
				response.Body.Close()
				return "", "", fmt.Errorf("KITT checkpoint response identity mismatch (HTTP %d)", response.StatusCode)
			}
			n, copyErr := io.Copy(io.MultiWriter(out, raw, native), io.LimitReader(response.Body, size-offset))
			response.Body.Close()
			// MultiWriter can report a short write after writing to disk but
			// before updating hashes; truncate back to the known hashed prefix.
			offset += n
			if err = out.Truncate(offset); err != nil {
				return "", "", err
			}
			if _, err = out.Seek(offset, io.SeekStart); err != nil {
				return "", "", err
			}
			if err = out.Sync(); err != nil {
				return "", "", err
			}
			if copyErr == nil && offset == size {
				break
			}
		}
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		if attempt < 2 {
			select {
			case <-ctx.Done():
				return "", "", ctx.Err()
			case <-time.After(time.Duration(attempt+1) * 200 * time.Millisecond):
			}
		}
	}
	if offset != size {
		return "", "", errors.New("KITT checkpoint transfer incomplete; verified restart will resume")
	}
	if hex.EncodeToString(raw.Sum(nil)) != digest {
		_ = out.Close()
		_ = os.Remove(stage)
		return "", "", errors.New("checkpoint SHA-256 mismatch")
	}
	if err = out.Sync(); err != nil {
		return "", "", err
	}
	if err = out.Close(); err != nil {
		return "", "", err
	}
	if err = os.Rename(stage, dest); err != nil {
		return "", "", err
	}

	return dest, finishNativeIdentity(native), nil
}

func newNativeIdentity(size int64) hash.Hash {
	h := sha256.New()
	h.Write([]byte("kitt-checkpoint/1"))
	var bytes [16]byte
	binary.LittleEndian.PutUint64(bytes[:8], 1)
	binary.LittleEndian.PutUint64(bytes[8:], uint64(size))
	h.Write(bytes[:])
	return h
}
func finishNativeIdentity(h hash.Hash) string {
	h.Write([]byte("no-aux"))
	return hex.EncodeToString(h.Sum(nil))
}

// NewCheckpointHasher and FinishCheckpointHasher bind a native worker to the
// original complete GGUF checkpoint even when a signed stage artifact is used.
func NewCheckpointHasher(size int64) hash.Hash  { return newNativeIdentity(size) }
func FinishCheckpointHasher(h hash.Hash) string { return finishNativeIdentity(h) }
