package dashboard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rfdetoni/nodexlm/internal/clusterplan"
	"github.com/rfdetoni/nodexlm/internal/local"
)

func placementTestFingerprint(t *testing.T, m *Manager, s Settings) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(m.modelDir, s.Model), []byte("GGUF"), 0600); err != nil {
		t.Fatal(err)
	}
	fingerprint := m.benchmarkSignature(s, s.Model)
	if fingerprint == "" {
		t.Fatal("missing benchmark fingerprint")
	}
	return fingerprint
}

func TestChooseRPCUsesMeasuredInference(t *testing.T) {
	const gib = uint64(1 << 30)
	m, err := NewManager(t.TempDir(), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	settings := Settings{Model: "small.gguf", PlacementStrategy: "speed"}
	fingerprint := placementTestFingerprint(t, m, settings)
	slow := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	fast := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	m.samples["small.gguf@"+slow] = InferenceSample{Model: "small.gguf@" + slow, Kind: "benchmark", RateBasis: "native_decode", Fingerprint: fingerprint, MeasuredAt: time.Now(), TokensPerSecond: 2}
	m.samples["small.gguf@"+fast] = InferenceSample{Model: "small.gguf@" + fast, Kind: "benchmark", RateBasis: "native_decode", Fingerprint: fingerprint, MeasuredAt: time.Now(), TokensPerSecond: 14}
	guests := []RPCGuest{{ID: slow, CapacityBytes: 8 * gib}, {ID: fast, CapacityBytes: 8 * gib}}
	selection, err := m.chooseRPC(settings, local.GGUFInfo{BlockCount: 40}, 6*gib, gib, guests)
	if err != nil {
		t.Fatal(err)
	}
	if len(selection.Guests) != 1 || selection.Guests[0].ID != fast {
		t.Fatalf("did not prioritize the observed faster Guest: %+v", selection)
	}
}

func TestSettingsRejectUnsupportedNativeOptions(t *testing.T) {
	m, err := NewManager(t.TempDir(), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	valid := m.Settings()
	valid.Model = ""
	cases := []func(*Settings){
		func(s *Settings) { s.PlacementStrategy = "unknown" },
		func(s *Settings) { s.FlashAttention = "always" },
		func(s *Settings) { s.KVCacheType = "unsafe" },
		func(s *Settings) { s.BatchSize = 999999 },
		func(s *Settings) { s.BatchSize = 64; s.UBatchSize = 128 },
		func(s *Settings) { s.SpeculativeMode = "remote" },
	}
	for i, mutate := range cases {
		s := valid
		mutate(&s)
		if err := m.validate(s); err == nil {
			t.Fatalf("case %d accepted invalid native settings", i)
		}
	}
}

func TestUpdateInvalidatesMeasurementsAfterPerformanceSettingsChange(t *testing.T) {
	root := t.TempDir()
	m, err := NewManager(root, t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	original := m.Settings()
	m.samples["old-model@node"] = InferenceSample{Model: "old-model@node", TokensPerSecond: 12, MeasuredAt: time.Now(), Kind: "benchmark"}
	modified := original
	modified.BatchSize = 512
	if err := m.Update(modified); err != nil {
		t.Fatal(err)
	}
	if len(m.InferenceSamples()) != 0 {
		t.Fatal("stale benchmark was retained across tuning change")
	}
}

func TestExperimentalBackendSelectionAndGuard(t *testing.T) {
	m, err := NewManager(t.TempDir(), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	config := m.Settings()
	config.Backend = "unsupported"
	if err = m.Update(config); err == nil {
		t.Fatal("unsupported backend accepted")
	}
	config.Backend = "mistralrs"
	config.Distributed = true
	if err = m.Update(config); err == nil {
		t.Fatal("mistral.rs accepted as a NodexLM RPC Guest runtime")
	}
	config.Distributed = false
	if err = m.Update(config); err != nil {
		t.Fatal(err)
	}
	if got := m.State()["backend"]; got != "mistralrs" {
		t.Fatalf("configured backend not exposed: %v", got)
	}
	config.Backend = ""
	if err = m.Update(config); err != nil {
		t.Fatal(err)
	}
	if got := m.State()["backend"]; got != "llama.cpp" {
		t.Fatalf("backwards-compatible llama default lost: %v", got)
	}
}

func TestChooseRPCSpeedCanUseHostAlone(t *testing.T) {
	const gib = uint64(1 << 30)
	m, err := NewManager(t.TempDir(), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	node := "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	settings := Settings{Model: "small.gguf", PlacementStrategy: "speed"}
	fingerprint := placementTestFingerprint(t, m, settings)
	meta := local.GGUFInfo{BlockCount: 40}
	guest := []RPCGuest{{ID: node, CapacityBytes: 8 * gib}}
	hostOnly, err := m.chooseRPC(settings, meta, gib, 8*gib, guest)
	if err != nil || len(hostOnly.Guests) != 0 || hostOnly.LocalLayers != 40 ||
		len(hostOnly.Excluded) != 1 || hostOnly.Excluded[0] != node {
		t.Fatalf("Host-only speed option was not selected: %+v %v", hostOnly, err)
	}
	m.samples["small.gguf"] = InferenceSample{Model: "small.gguf", TokensPerSecond: 10, Tokens: 64, PromptTokens: 16, ElapsedMilliseconds: 7000, LoadMilliseconds: 1200, MeasuredAt: time.Now(), Kind: "benchmark", RateBasis: "native_decode", Fingerprint: fingerprint}
	m.samples["small.gguf@"+node] = InferenceSample{Model: "small.gguf@" + node, TokensPerSecond: 30, Tokens: 64, PromptTokens: 16, ElapsedMilliseconds: 2500, LoadMilliseconds: 1000, MeasuredAt: time.Now(), Kind: "benchmark", RateBasis: "native_decode", Fingerprint: fingerprint}
	remote, err := m.chooseRPC(settings, meta, gib, 8*gib, guest)
	if err != nil || len(remote.Guests) != 1 || remote.Guests[0].ID != node {
		t.Fatalf("faster measured Guest must remain eligible: %+v %v", remote, err)
	}
	m.samples["small.gguf"] = InferenceSample{Model: "small.gguf", TokensPerSecond: 40, MeasuredAt: time.Now(), Kind: "benchmark", RateBasis: "native_decode", Fingerprint: fingerprint}
	hostOnly, err = m.chooseRPC(settings, meta, gib, 8*gib, guest)
	if err != nil || len(hostOnly.Guests) != 0 {
		t.Fatalf("faster measured Host must be eligible: %+v %v", hostOnly, err)
	}
	settings.PlacementStrategy = "capacity"
	required, err := m.chooseRPC(settings, meta, gib, 8*gib, guest)
	if err != nil || len(required.Guests) != 1 {
		t.Fatalf("explicit distributed capacity strategy must keep Guest: %+v %v", required, err)
	}
	settings.PlacementStrategy = "speed"
	noGuest, err := m.chooseRPC(settings, meta, gib, 8*gib, nil)
	if err != nil || len(noGuest.Guests) != 0 || noGuest.LocalLayers != 40 {
		t.Fatalf("Host-only must work without an RPC provider: %+v %v", noGuest, err)
	}
}

func TestChooseRPCSkipsGuestsWithoutUsableRAM(t *testing.T) {
	const gib = uint64(1 << 30)
	m, err := NewManager(t.TempDir(), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	settings := Settings{Model: "small.gguf", PlacementStrategy: "capacity", ContextTokens: 2048}
	guests := []RPCGuest{
		{ID: "android-low-memory", CapacityBytes: 0},
		{ID: "linux-healthy", CapacityBytes: 8 * gib},
	}
	meta := local.GGUFInfo{BlockCount: 32}
	result, err := m.chooseRPC(settings, meta, 3*gib, gib, guests)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Guests) != 1 || result.Guests[0].ID != "linux-healthy" ||
		len(result.Excluded) != 1 || result.Excluded[0] != "android-low-memory" {
		t.Fatalf("unavailable Android blocked healthy Guest: %+v", result)
	}
	if _, err := m.chooseRPC(settings, meta, 3*gib, gib, guests[:1]); err == nil {
		t.Fatal("zero-memory Guest was admitted without a usable alternative")
	}
	if _, err := m.chooseRPC(settings, meta, 3*gib, gib,
		[]RPCGuest{{ID: "duplicated", CapacityBytes: 0}, {ID: "duplicated", CapacityBytes: 8 * gib}}); err == nil {
		t.Fatal("duplicate Guest ID must not become valid after filtering")
	}
}

func TestSpeedUsesLocalByDefaultAndNeverTrustsUnmeasuredHost(t *testing.T) {
	const gib = uint64(1 << 30)
	m, err := NewManager(t.TempDir(), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if m.Settings().PlacementStrategy != "speed" || effectivePlacementStrategy("") != "speed" {
		t.Fatal("new and legacy settings without explicit strategy must prefer low-latency execution")
	}
	node := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	guest := []RPCGuest{{ID: node, CapacityBytes: 8 * gib}}
	meta := local.GGUFInfo{BlockCount: 32}
	s := Settings{Model: "small.gguf", PlacementStrategy: ""}
	// A live Guest sample is not a comparable benchmark. Even a real
	// Guest benchmark alone cannot prove that it beats an unmeasured Host.
	m.samples[s.Model+"@"+node] = InferenceSample{
		Model: s.Model + "@" + node, TokensPerSecond: 35, MeasuredAt: time.Now(), Kind: "benchmark"}
	choice, err := m.chooseRPC(s, meta, 3*gib, 8*gib, guest)
	if err != nil || choice.LocalLayers != 32 || len(choice.Guests) != 0 {
		t.Fatalf("small unmeasured model was distributed needlessly: %+v %v", choice, err)
	}
	s.PlacementStrategy = "capacity"
	capacity, err := m.chooseRPC(s, meta, 3*gib, 8*gib, guest)
	if err != nil || len(capacity.Guests) != 1 {
		t.Fatalf("explicit capacity still must allow distribution: %+v %v", capacity, err)
	}
}

func TestSpeedRequiresComparableBenchmarksAndRemoteOnlyForFasterGuest(t *testing.T) {
	const gib = uint64(1 << 30)
	m, err := NewManager(t.TempDir(), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	node := "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	guest := []RPCGuest{{ID: node, CapacityBytes: 8 * gib}}
	settings := Settings{Model: "small.gguf", ContextTokens: 2048, PlacementStrategy: "speed"}
	fingerprint := placementTestFingerprint(t, m, settings)
	meta := local.GGUFInfo{BlockCount: 32}
	hostKey, guestKey := settings.Model, settings.Model+"@"+node
	m.samples[hostKey] = InferenceSample{Model: hostKey, TokensPerSecond: 30, Tokens: 64, PromptTokens: 16, ElapsedMilliseconds: 2500, LoadMilliseconds: 1000,
		MeasuredAt: time.Now(), Kind: "live"}
	m.samples[guestKey] = InferenceSample{Model: guestKey, TokensPerSecond: 40,
		MeasuredAt: time.Now(), Kind: "benchmark", RateBasis: "native_decode", Fingerprint: fingerprint}
	choice, err := m.chooseRPC(settings, meta, 3*gib, 8*gib, guest)
	if err != nil || len(choice.Guests) != 0 {
		t.Fatalf("live Host metrics were treated as controlled benchmark: %+v %v", choice, err)
	}
	m.samples[hostKey] = InferenceSample{Model: hostKey, TokensPerSecond: 30, Tokens: 64, PromptTokens: 16, ElapsedMilliseconds: 2500, LoadMilliseconds: 1000,
		MeasuredAt: time.Now(), Kind: "benchmark", RateBasis: "native_decode", Fingerprint: fingerprint}
	// 10% is smaller than the minimum speed margin.
	m.samples[guestKey] = InferenceSample{Model: guestKey, TokensPerSecond: 33,
		MeasuredAt: time.Now(), Kind: "benchmark", RateBasis: "native_decode", Fingerprint: fingerprint}
	choice, err = m.chooseRPC(settings, meta, 3*gib, 8*gib, guest)
	if err != nil || len(choice.Guests) != 0 {
		t.Fatalf("noise-level improvement triggered RPC splitting: %+v %v", choice, err)
	}
	m.samples[guestKey] = InferenceSample{Model: guestKey, TokensPerSecond: 45, Tokens: 64, PromptTokens: 16, ElapsedMilliseconds: 1500, LoadMilliseconds: 1200,
		MeasuredAt: time.Now(), Kind: "benchmark", RateBasis: "native_decode", Fingerprint: fingerprint}
	choice, err = m.chooseRPC(settings, meta, 3*gib, 8*gib, guest)
	if err != nil || choice.LocalLayers != 0 || len(choice.Guests) != 1 {
		t.Fatalf("faster whole-model Guest was split with slower Host: %+v %v", choice, err)
	}
	current := m.samples[guestKey]
	stale := current
	stale.HardwareIdentity = "old-device"
	m.samples[guestKey] = stale
	choice, err = m.chooseRPC(settings, meta, 3*gib, 8*gib, guest)
	if err != nil || len(choice.Guests) != 0 {
		t.Fatalf("replaced hardware reused the old rate: %+v %v", choice, err)
	}
	slowLoad := current
	slowLoad.LoadMilliseconds = 12000
	m.samples[guestKey] = slowLoad
	choice, err = m.chooseRPC(settings, meta, 3*gib, 8*gib, guest)
	if err != nil || len(choice.Guests) != 0 {
		t.Fatalf("faster decode hid the cost of upload: %+v %v", choice, err)
	}
	m.samples[guestKey] = current
	guest[0].CapacityBytes = 2 * gib // Cannot fit full model.
	choice, err = m.chooseRPC(settings, meta, 3*gib, 8*gib, guest)
	if err != nil || len(choice.Guests) != 0 {
		t.Fatalf("Guest-only speed was wrongly applied to an unmeasured split: %+v %v", choice, err)
	}
}

func TestNoGuestsFallsBackToHostRegardlessOfSavedStrategy(t *testing.T) {
	const gib = uint64(1 << 30)
	m, err := NewManager(t.TempDir(), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	meta := local.GGUFInfo{BlockCount: 32}
	for _, strategy := range []string{"", "speed", "capacity"} {
		t.Run("strategy_"+strategy, func(t *testing.T) {
			settings := Settings{Model: "small.gguf", Distributed: true, PlacementStrategy: strategy, ContextTokens: 2048}
			selection, err := m.chooseRPC(settings, meta, 3*gib, 8*gib, nil)
			if err != nil {
				t.Fatalf("local Host model wrongly requires an RPC Guest: %v", err)
			}
			if selection.LocalLayers != 32 || len(selection.Guests) != 0 || len(selection.Excluded) != 0 ||
				!strings.Contains(selection.Reason, "Host") {
				t.Fatalf("invalid local fallback for %q: %+v", strategy, selection)
			}
			selection, err = m.chooseRPC(settings, meta, 3*gib, 8*gib, []RPCGuest{})
			if err != nil || selection.LocalLayers != 32 || len(selection.Guests) != 0 {
				t.Fatalf("empty provider must behave as missing provider: %+v %v", selection, err)
			}
		})
	}
}

func TestNoGuestsOnlyFailsWhenLocalMemoryIsInsufficient(t *testing.T) {
	const gib = uint64(1 << 30)
	m, err := NewManager(t.TempDir(), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	settings := Settings{Model: "large.gguf", Distributed: true, PlacementStrategy: "capacity", ContextTokens: 2048}
	meta := local.GGUFInfo{BlockCount: 32}
	if _, err := m.chooseRPC(settings, meta, 5*gib, 3*gib, nil); err == nil ||
		!strings.Contains(err.Error(), "memória local insuficiente") {
		t.Fatalf("no Guest and insufficient Host RAM must report memory instead of credentials: %v", err)
	}
	// The same runtime can fit on the Host when enough memory is available.
	got, err := m.chooseRPC(settings, meta, 5*gib, 8*gib, nil)
	if err != nil || got.LocalLayers != 32 || len(got.Guests) != 0 {
		t.Fatalf("sufficient Host RAM must lift the error: %+v %v", got, err)
	}
}

func TestPlacementBenchmarksRejectIncompatibleSamples(t *testing.T) {
	now := time.Now()
	valid := InferenceSample{Model: "model", Kind: "benchmark", RateBasis: "native_decode",
		Fingerprint: "current", TokensPerSecond: 10, Tokens: 64, PromptTokens: 16, ElapsedMilliseconds: 7000, LoadMilliseconds: 1200, MeasuredAt: now}
	for _, mutate := range []func(*InferenceSample){
		func(s *InferenceSample) { s.Kind = "live" },
		func(s *InferenceSample) { s.Suspect = true },
		func(s *InferenceSample) { s.RateBasis = "" },
		func(s *InferenceSample) { s.Fingerprint = "" },
		func(s *InferenceSample) { s.Fingerprint = "old" },
		func(s *InferenceSample) { s.MeasuredAt = now.Add(-24 * time.Hour) },
		func(s *InferenceSample) { s.MeasuredAt = now.Add(time.Second) },
	} {
		sample := valid
		mutate(&sample)
		if got := placementBenchmarks([]InferenceSample{sample}, "current", now); len(got) != 0 {
			t.Fatalf("incompatible benchmark admitted: %+v", sample)
		}
	}
	if got := placementBenchmarks([]InferenceSample{valid}, "current", now); len(got) != 1 {
		t.Fatal("valid benchmark rejected")
	}
}

func TestChooseRPCIncompatibleRateBasisFallsBackToMemory(t *testing.T) {
	const gib = uint64(1 << 30)
	m, err := NewManager(t.TempDir(), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s := Settings{Model: "small.gguf", PlacementStrategy: "speed"}
	fingerprint := placementTestFingerprint(t, m, s)
	now := time.Now()
	m.samples[s.Model] = InferenceSample{Model: s.Model, Kind: "benchmark", RateBasis: "native_decode",
		Fingerprint: fingerprint, TokensPerSecond: 100, MeasuredAt: now}
	m.samples[s.Model+"@guest"] = InferenceSample{Model: s.Model + "@guest", Kind: "benchmark", RateBasis: "end_to_end",
		Fingerprint: fingerprint, TokensPerSecond: 1, MeasuredAt: now}
	got, err := m.chooseRPC(s, local.GGUFInfo{BlockCount: 40}, 8*gib, 6*gib, []RPCGuest{{ID: "guest", CapacityBytes: 6 * gib}})
	if err != nil || got.LocalLayers != 20 {
		t.Fatalf("incompatible measurements changed memory split: %+v %v", got, err)
	}
}

func TestChooseRPCRejectsMixedGuestRatesWithoutHostBenchmark(t *testing.T) {
	const gib = uint64(1 << 30)
	m, err := NewManager(t.TempDir(), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s := Settings{Model: "small.gguf", PlacementStrategy: "speed"}
	fingerprint := placementTestFingerprint(t, m, s)
	now := time.Now()
	m.samples[s.Model+"@small"] = InferenceSample{Model: s.Model + "@small", Kind: "benchmark",
		RateBasis: "native_decode", Fingerprint: fingerprint, TokensPerSecond: 100, MeasuredAt: now}
	m.samples[s.Model+"@large"] = InferenceSample{Model: s.Model + "@large", Kind: "benchmark",
		RateBasis: "end_to_end", Fingerprint: fingerprint, TokensPerSecond: 1, MeasuredAt: now}
	guests := []RPCGuest{{ID: "small", CapacityBytes: 3 * gib}, {ID: "large", CapacityBytes: 5 * gib}}
	got, err := m.chooseRPC(s, local.GGUFInfo{BlockCount: 40}, 3*gib, gib, guests)
	if err != nil || len(got.Guests) != 1 || got.Guests[0].ID != "large" || got.Guests[0].Performance.TokensPerSecond != 0 {
		t.Fatalf("mixed rate bases must fall back to memory: %+v %v", got, err)
	}
}

func TestChooseRPCSuspectRateFallsBackUntilRemeasured(t *testing.T) {
	const gib = uint64(1 << 30)
	m, err := NewManager(t.TempDir(), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s := Settings{Model: "small.gguf", PlacementStrategy: "speed"}
	fingerprint := placementTestFingerprint(t, m, s)
	now := time.Now()
	m.samples[s.Model] = InferenceSample{Model: s.Model, Kind: "benchmark", RateBasis: "native_decode", Fingerprint: fingerprint, TokensPerSecond: 10, Tokens: 64, PromptTokens: 16, ElapsedMilliseconds: 7000, LoadMilliseconds: 1200, MeasuredAt: now}
	key := s.Model + "@guest"
	sample := InferenceSample{Model: key, Kind: "benchmark", RateBasis: "native_decode", Fingerprint: fingerprint, TokensPerSecond: 100, Tokens: 64, PromptTokens: 16, ElapsedMilliseconds: 900, LoadMilliseconds: 300, MeasuredAt: now, Suspect: true}
	m.samples[key] = sample
	guests := []RPCGuest{{ID: "guest", CapacityBytes: 8 * gib}}
	meta := local.GGUFInfo{BlockCount: 40}
	got, err := m.chooseRPC(s, meta, 3*gib, 8*gib, guests)
	if err != nil || len(got.Guests) != 0 || !strings.Contains(got.Reason, "medição suspeita") {
		t.Fatalf("suspect rate changed placement: %+v %v", got, err)
	}
	sample.Suspect = false
	sample.MeasuredAt = time.Now()
	m.samples[key] = sample
	got, err = m.chooseRPC(s, meta, 3*gib, 8*gib, guests)
	if err != nil || len(got.Guests) != 1 || got.LocalLayers != 0 {
		t.Fatalf("fresh controlled rate not admitted: %+v %v", got, err)
	}
}

func TestKVWhatIfDoesNotLoseComparableRates(t *testing.T) {
	const gib = uint64(1 << 30)
	m, err := NewManager(t.TempDir(), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s := Settings{Model: "small.gguf", PlacementStrategy: "speed", ContextTokens: 256}
	fingerprint := placementTestFingerprint(t, m, s)
	now := time.Now()
	for key, rate := range map[string]float64{s.Model: 10, s.Model + "@guest": 100} {
		m.samples[key] = InferenceSample{Model: key, Kind: "benchmark", RateBasis: "native_decode", Fingerprint: fingerprint, TokensPerSecond: rate, Tokens: 64, PromptTokens: 16, ElapsedMilliseconds: 64000 / rate, LoadMilliseconds: 1000, MeasuredAt: now}
	}
	meta := local.GGUFInfo{BlockCount: 32, EmbeddingLength: 4096, HeadCount: 32, KVHeadCount: 8}
	guests := []RPCGuest{{ID: "guest", CapacityBytes: 8 * gib, RAMBudgetBytes: 8 * gib, RPCDeviceKinds: []string{"cpu"}}}
	measurements := m.placementMeasurements(s)
	original, _, err := m.planRPC(s, meta, 3*gib, 8*gib, guests, measurements)
	if err != nil || len(original.Guests) != 1 {
		t.Fatalf("fixture did not select measured Guest: %+v %v", original, err)
	}
	q8 := s
	q8.KVCacheType = "q8_0"
	unmatched, err := m.chooseRPC(q8, meta, 3*gib, 8*gib, guests)
	if err != nil || len(unmatched.Guests) != 0 {
		t.Fatalf("fixture did not reproduce fingerprint loss: %+v %v", unmatched, err)
	}
	devices := planRPCDevices(original, guests, meta, s, 3*gib)
	if got := m.kvPlacementSuggestion(s, meta, 3*gib, 8*gib, guests, original, devices, measurements); len(got) != 0 {
		t.Fatalf("spurious KV recommendation: %+v", got)
	}
}

func TestKVWhatIfSuggestsGPUOnlyWhenMemoryActuallyFits(t *testing.T) {
	const mib = uint64(1 << 20)
	m, err := NewManager(t.TempDir(), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s := Settings{Model: "small.gguf", PlacementStrategy: "capacity", ContextTokens: 4096}
	placementTestFingerprint(t, m, s)
	meta := local.GGUFInfo{BlockCount: 32, EmbeddingLength: 4096, HeadCount: 32, KVHeadCount: 8}
	guests := []RPCGuest{{ID: "guest", CapacityBytes: 8192 * mib, GPUBudgetBytes: 4700 * mib, RAMBudgetBytes: 3492 * mib, RPCDeviceKinds: []string{"gpu", "cpu"}}}
	measurements := m.placementMeasurements(s)
	original, _, err := m.planRPC(s, meta, 4096*mib, 0, guests, measurements)
	if err != nil {
		t.Fatal(err)
	}
	devices := planRPCDevices(original, guests, meta, s, 4096*mib)
	if devices.Modes["guest"] != "gpu+ram" {
		t.Fatalf("fixture did not require hybrid: %+v", devices)
	}
	if got := m.kvPlacementSuggestion(s, meta, 4096*mib, 0, guests, original, devices, measurements); len(got) != 1 || got[0].Kind != "kv_q8_0" {
		t.Fatalf("missing KV-only recommendation: %+v", got)
	}
}

func (m *Manager) chooseRPC(s Settings, meta local.GGUFInfo, size, hostBudget uint64, guests []RPCGuest) (clusterplan.Selection, error) {
	selection, _, err := m.planRPC(s, meta, size, hostBudget, guests, m.placementMeasurements(s))
	return selection, err
}
