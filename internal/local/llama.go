// Copyright (C) 2026 Rodrigo Felipe de Toni Grave
// SPDX-License-Identifier: AGPL-3.0-only
package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rfdetoni/nodexlm/internal/catalog"
	"github.com/rfdetoni/nodexlm/internal/protocol"
)

type Engine struct {
	KittExpectedAlias, KittExpectedBackend string
	KittExpectedContext                    int
	KittReadyStatus                        KittStatus
	BackendURL                             string
	HTTP                                   *http.Client
	APIKey                                 string // Per-process token of the managed llama-server.
}

func New(backend string) (*Engine, error) {
	u, err := url.Parse(backend)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") || u.RawPath != "" {
		return nil, errors.New("backend must be a loopback HTTP llama-server endpoint")
	}
	host := u.Hostname()
	if host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return nil, errors.New("backend must use loopback; external runtimes are not trusted")
	}
	// Model generation may legitimately exceed three minutes on a slow
	// multi-Guest RPC cluster. A client-wide timeout aborts even an actively
	// streaming response; callers already own bounded, cancellable contexts.
	return &Engine{BackendURL: strings.TrimRight(backend, "/"), HTTP: &http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext, MaxIdleConnsPerHost: 1}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func encodeChatPayload(request protocol.ChatRequest) ([]byte, error) {
	data, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	if request.ReasoningEffort != "none" {
		return data, nil
	}
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil {
		return nil, err
	}
	obj["chat_template_kwargs"] = map[string]any{"enable_thinking": false}
	return json.Marshal(obj)
}

func (e *Engine) Complete(ctx context.Context, request protocol.ChatRequest) (json.RawMessage, error) {
	request.Stream = false
	data, err := encodeChatPayload(request)
	if err != nil {
		return nil, err
	}
	r, err := http.NewRequestWithContext(ctx, "POST", e.BackendURL+"/v1/chat/completions", bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	if e.APIKey != "" {
		r.Header.Set("Authorization", "Bearer "+e.APIKey)
	}
	resp, err := e.HTTP.Do(r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("llama-server HTTP %d: %.200s", resp.StatusCode, raw)
	}
	var out struct {
		Choices []struct {
			Message protocol.Message `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if len(out.Choices) == 0 {
		return nil, errors.New("backend returned no choices")
	}
	return raw, nil
}

func (e *Engine) Generate(ctx context.Context, request protocol.ChatRequest) (string, error) {
	raw, err := e.Complete(ctx, request)
	if err != nil {
		return "", err
	}
	var out struct {
		Choices []struct {
			Message protocol.Message `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	return out.Choices[0].Message.Content, nil
}

// ModelInventory is the display-only view of the model directory. The load
// path validates GGUF independently before execution.
type ModelInventory struct {
	mu      sync.Mutex
	entries map[string]modelInventoryEntry
}

type modelInventoryEntry struct {
	parts  []os.FileInfo
	record protocol.ModelRecord
}

func Models(root string) ([]protocol.ModelRecord, error) {
	return (&ModelInventory{}).Models(root)
}

func (m *ModelInventory) Models(root string) ([]protocol.ModelRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dirs, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	entries := make(map[string]modelInventoryEntry, len(dirs))
	items := make([]protocol.ModelRecord, 0)
	for _, d := range dirs {
		if d.IsDir() || !strings.EqualFold(filepath.Ext(d.Name()), ".gguf") {
			continue
		}
		first := filepath.Join(root, d.Name())
		names, err := catalog.ShardNames(d.Name())
		if err != nil {
			continue
		}
		parts := make([]os.FileInfo, 0, len(names))
		for _, name := range names {
			info, err := os.Lstat(filepath.Join(root, name))
			if err != nil || !info.Mode().IsRegular() {
				break
			}
			parts = append(parts, info)
		}
		if len(parts) != len(names) {
			continue
		}

		old, ok := m.entries[first]
		same := ok && len(old.parts) == len(parts)
		if same {
			for i, info := range parts {
				previous := old.parts[i]
				if !os.SameFile(info, previous) || info.Size() != previous.Size() || !info.ModTime().Equal(previous.ModTime()) {
					same = false
					break
				}
			}
		}
		if !same {
			meta, err := InspectGGUF(first)
			if err != nil {
				continue
			}
			size, err := ModelSize(first)
			if err != nil {
				continue
			}
			old = modelInventoryEntry{parts: parts, record: protocol.ModelRecord{
				Name: d.Name(), Size: size, Architecture: meta.Architecture,
				MoE: meta.IsMoE, ExpertCount: meta.ExpertCount, ActiveExperts: meta.ActiveExperts,
			}}
		}
		entries[first] = old
		items = append(items, old.record)
	}
	m.entries = entries
	return items, nil
}

// ModelSize checks that every shard exists as a regular file and sums all
// parts. The first shard alone must never be considered a complete model.
func ModelSize(first string) (int64, error) {
	names, err := catalog.ShardNames(filepath.Base(first))
	if err != nil {
		return 0, err
	}
	var total int64
	for _, name := range names {
		filename := filepath.Join(filepath.Dir(first), name)
		info, err := os.Lstat(filename)
		if err != nil {
			return 0, fmt.Errorf("GGUF part %s missing: %w", name, err)
		}
		if !info.Mode().IsRegular() || info.Size() < 4 || total > (1<<63-1)-info.Size() {
			return 0, errors.New("invalid GGUF shard")
		}
		file, err := os.Open(filename)
		if err != nil {
			return 0, err
		}
		var magic [4]byte
		_, readErr := io.ReadFull(file, magic[:])
		_ = file.Close()
		if readErr != nil || string(magic[:]) != "GGUF" {
			return 0, errors.New("invalid GGUF shard header")
		}
		total += info.Size()
	}
	return total, nil
}
