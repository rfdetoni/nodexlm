// Copyright (C) 2026 Rodrigo Felipe de Toni Grave
// SPDX-License-Identifier: AGPL-3.0-only
package local

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"regexp"
)

type KittStageSample struct {
	Endpoint string  `json:"endpoint"`
	Start    int     `json:"start"`
	End      int     `json:"end"`
	StageMS  float64 `json:"stage_ms"`
}

type KittCalibration struct {
	Checkpoint string            `json:"checkpoint"`
	Context    int               `json:"context"`
	Samples    []KittStageSample `json:"samples"`
}

var kittSHA256 = regexp.MustCompile("^[a-f0-9]{64}$")

// Only the private native child emits this report. Check exact ordered
// endpoints and contiguous ranges before feeding it back into scheduling.
func readKittCalibration(path string, context int, blocks uint32, endpoints []string) (KittCalibration, error) {
	var c KittCalibration
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 65537))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&c); err != nil {
		return KittCalibration{}, err
	}
	if err = dec.Decode(new(any)); err != io.EOF {
		return KittCalibration{}, errors.New("trailing KITT calibration data")
	}
	if !kittSHA256.MatchString(c.Checkpoint) || c.Context != context || len(c.Samples) != len(endpoints)+1 {
		return KittCalibration{}, errors.New("invalid KITT calibration identity")
	}
	end := 0
	for i, s := range c.Samples {
		want := ""
		if i < len(endpoints) {
			want = endpoints[i]
		}
		if s.Endpoint != want || s.Start != end || s.End <= s.Start || s.End > int(blocks) || s.StageMS <= 0 || s.StageMS > 120000 || math.IsNaN(s.StageMS) || math.IsInf(s.StageMS, 0) {
			return KittCalibration{}, errors.New("invalid KITT calibration sample")
		}
		end = s.End
	}
	if end != int(blocks) {
		return KittCalibration{}, errors.New("incomplete KITT calibration coverage")
	}
	return c, nil
}
