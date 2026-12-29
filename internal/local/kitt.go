package local

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/rfdetoni/nodexlm/internal/config"
	"github.com/rfdetoni/nodexlm/internal/kittruntime"
	"github.com/rfdetoni/nodexlm/internal/rpcmesh"
)

const BackendKitt = "kitt-inference"

// Updated together with the independently published KITT runtime.
const KittVersion = kittruntime.Version
const KittRevision = kittruntime.SourceCommit

type KittStatus struct {
	Provider      string `json:"provider"`
	State         string `json:"state"`
	LoadedModel   string `json:"loaded_model"`
	Backend       string `json:"backend"`
	Device        string `json:"device"`
	ContextWindow int    `json:"context_window"`
	BuildInfo     string `json:"build_info"`
	BuildRevision string `json:"build_revision"`
}

func kittStatus(response *http.Response) (KittStatus, bool) {
	var status KittStatus
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 256<<10)).Decode(&status) != nil {
		return status, false
	}
	return status, status.Provider == BackendKitt && status.State == "ready" && status.LoadedModel != "" && status.Backend != "" && status.ContextWindow > 0 && status.BuildInfo == BackendKitt+" "+KittVersion && status.BuildRevision == KittRevision
}

func (m *Managed) kittLaunch(port, nctx, threads int, gpu string, meta GGUFInfo) (backendLaunchSpec, error) {
	if m.TrellisRuntime || meta.Trellis || meta.PoolingType > 0 || m.VisionProjectorPath != "" || strings.Contains(strings.ToLower(filepath.Base(m.ModelPath)), "-00001-of-") {
		return backendLaunchSpec{}, errors.New("KITT adapter requires a single text GGUF without external projector")
	}
	if m.ParallelSlots > 1 || m.MoECPU || m.MoECPULayers != 0 || m.MoECacheMiB != 0 || m.MoECacheCPUShare != 0 || m.BatchSize != 0 || m.UBatchSize != 0 || m.ThreadsBatch != 0 || m.CacheReuseTokens != 0 || m.PromptCacheMiB != 0 || m.SpeculativeTokens != 0 || m.NUMA != "" || m.DraftModelPath != "" || m.RPCNativeScheduler || (m.SpeculativeMode != "" && m.SpeculativeMode != "off") || (m.FlashAttention != "" && m.FlashAttention != "auto") || (m.LoadMode != "" && m.LoadMode != "auto") || (m.LazyMode != "" && m.LazyMode != "auto") {
		return backendLaunchSpec{}, errors.New("KITT adapter requires default llama-specific inference options")
	}
	if gpu != "auto" && gpu != "all" && gpu != "0" {
		return backendLaunchSpec{}, errors.New("KITT uses automatic GPU placement, not explicit llama.cpp layer counts")
	}
	binary := m.Binary
	if binary == "" && len(m.RPCServers) == 0 {
		binary = os.Getenv("NODEXLM_KITT_BIN")
	}
	if len(m.RPCServers) > 0 && binary != "" {
		return backendLaunchSpec{}, errors.New("KITT cluster requires pinned managed runtime")
	}
	if binary != "" {
		resolved, err := exec.LookPath(binary)
		if err != nil {
			return backendLaunchSpec{}, fmt.Errorf("configured KITT binary: %w", err)
		}
		binary = resolved
	}
	key, err := config.RandomSecret()
	if err != nil {
		return backendLaunchSpec{}, err
	}
	ctxArg := strconv.Itoa(nctx)
	if nctx == 0 {
		if len(m.RPCServers) > 0 {
			return backendLaunchSpec{}, errors.New("KITT RPC requires a numeric context")
		}
		ctxArg = "auto"
	}
	args := []string{"serve", "--model", m.ModelPath, "--addr", "127.0.0.1:" + strconv.Itoa(port), "--alias", m.kittAlias(), "--ctx", ctxArg, "--threads", strconv.Itoa(threads), "--parallel", "1"}
	env := []string{"KITT_INFERENCE_API_KEY=" + key}
	backend := m.KittComputeBackend
	switch backend {
	case "", "auto", "cpu":
		if gpu == "all" {
			return backendLaunchSpec{}, errors.New("select CUDA/Vulkan explicitly for KITT GPU placement")
		}
	case "cuda", "vulkan", "hip":
		if gpu != "0" {
			args = append(args, "--gpu", "--backend", backend)
		}
	default:
		return backendLaunchSpec{}, errors.New("unsupported KITT compute backend")
	}
	kv := m.KVCacheType
	switch kv {
	case "", "f16":
		kv = "f16"
	case "q8_0":
		kv = "q8"
	case "q4_0":
		kv = "q4"
	default:
		return backendLaunchSpec{}, errors.New("unsupported KITT cache type")
	}
	if gpu == "0" || backend == "" || backend == "auto" || backend == "cpu" {
		if kv != "f16" {
			if kv != "q8" || meta.IsMoE || (meta.Architecture != "qwen2" && meta.Architecture != "qwen3") {
				return backendLaunchSpec{}, errors.New("KITT CPU quantized KV requires dense Qwen2/Qwen3 Q8")
			}
			args = append(args, "--cpu-kv", "q8")
			kv = "f16" // Native generic --kv controls GPU format only.
		}
	}
	args = append(args, "--kv", kv)
	if len(m.RPCServers) > 0 {
		if gpu == "0" || backend == "" || backend == "auto" || backend == "cpu" || m.KittRPCKey == "" {
			return backendLaunchSpec{}, errors.New("KITT RPC requires explicit GPU backend and authenticated relay credentials")
		}
		for _, addr := range m.RPCServers {
			if err := rpcmesh.ValidateRPCAddress(addr); err != nil {
				return backendLaunchSpec{}, err
			}
		}
		args = append(args, "--rpc", strings.Join(m.RPCServers, ","), "--mtp", "0", "--spec-type", "none")
		if m.KittSplit != "" {
			parts := strings.Split(m.KittSplit, ",")
			if len(parts) != len(m.RPCServers)+1 {
				return backendLaunchSpec{}, errors.New("KITT split must contain one range per Guest and Host")
			}
			var sum int
			for _, part := range parts {
				n, e := strconv.Atoi(part)
				if e != nil || n <= 0 || n > int(meta.BlockCount) {
					return backendLaunchSpec{}, errors.New("invalid KITT split range")
				}
				sum += n
			}
			if sum != int(meta.BlockCount) {
				return backendLaunchSpec{}, errors.New("KITT split does not cover model")
			}
			args = append(args, "--split", m.KittSplit)
		}
		env = append(env, "STRATA_RPC_KEY="+m.KittRPCKey)
	}
	return backendLaunchSpec{Binary: binary, Args: args, Env: env, APIKey: key, ReadyPath: "/props", Timeout: 15 * time.Minute}, nil
}
func (m *Managed) kittAlias() string {
	if m.Alias != "" {
		return m.Alias
	}
	return filepath.Base(m.ModelPath)
}

// The inherited environment must not enable MCP, router or admission overrides.
func stripKittUnsafeEnv(env []string) []string {
	out := env[:0]
	for _, v := range env {
		name, _, _ := strings.Cut(v, "=")
		if name == "KITT_INFERENCE_MCP" || name == "KITT_INFERENCE_ALLOWED_HOSTS" || name == "KITT_RPC_CALIBRATION_REPORT" {
			continue
		}
		out = append(out, v)
	}
	return out
}
