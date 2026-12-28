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

	"github.com/rfdetoni/nodexlm/internal/netclient"
	"github.com/rfdetoni/nodexlm/internal/protocol"
	"github.com/rfdetoni/nodexlm/internal/safedownload"
)

// EnsureModel downloads only the signed digest from the paired Host. It
// stages into a private temporary file, verifies before publishing, and
// deletes failed or partial transfers. Stock KITT workers still need full GGUF.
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
	if free, err := safedownload.FreeBytes(root); err == nil && free < uint64(size)+(256<<20) {
		return "", "", errors.New("not enough disk for verified KITT checkpoint and reserve")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, client.Base+"/v1/nodes/kitt/model/"+digest, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Authorization", "Bearer "+client.Token)
	req.Header.Set("X-Nodex-Node", client.NodeID)
	req.Header.Set("Accept-Encoding", "identity")
	response, err := client.HTTP.Do(req)
	if err != nil {
		return "", "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.ContentLength != size || response.Header.Get("ETag") != "\""+digest+"\"" {
		return "", "", fmt.Errorf("KITT checkpoint response identity mismatch (HTTP %d)", response.StatusCode)
	}
	out, err := os.CreateTemp(root, ".model-")
	if err != nil {
		return "", "", err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	hash, native := sha256.New(), newNativeIdentity(size)
	n, err := io.Copy(io.MultiWriter(out, hash, native), io.LimitReader(response.Body, size+1))
	if err != nil || n != size || hex.EncodeToString(hash.Sum(nil)) != digest {
		return "", "", errors.New("checkpoint length or SHA-256 mismatch")
	}
	if err = out.Sync(); err != nil {
		return "", "", err
	}
	if err = out.Close(); err != nil {
		return "", "", err
	}
	if err = os.Rename(out.Name(), dest); err != nil {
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
