// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package endpointrollout

import (
	"encoding/json"
	"math"
	"slices"
	"sort"
	"strconv"
)

// Annotation records the rollout running on an Endpoint, in the shape of the
// planned spec.rollout field.
const Annotation = "openchoreo.dev/rollout"

// Strategy is how a rollout moves traffic to the new version.
type Strategy string

const (
	StrategyCanary    Strategy = "canary"
	StrategyBlueGreen Strategy = "blueGreen"
	StrategyABTest    Strategy = "abTest"
	StrategyMirror    Strategy = "mirror"
)

func (s Strategy) valid() bool {
	switch s {
	case StrategyCanary, StrategyBlueGreen, StrategyABTest, StrategyMirror:
		return true
	}
	return false
}

func (s Strategy) stepped() bool {
	return s == StrategyCanary || s == StrategyMirror
}

var (
	defaultCanarySteps = []int32{5, 25, 50, 100}
	mirrorSteps        = []int32{5, 10, 25, 50, 100}
)

// sharedTotal is what weights add up to when untouched backends share the
// route, so a step of a small slice still reads back exactly.
const sharedTotal = 10000

// HeaderMatch is a header condition, as a backend match writes it.
type HeaderMatch struct {
	Name  string `json:"name"`
	Type  string `json:"type,omitempty"`
	Value string `json:"value"`
}

// Preview is how people reach the new version before it gets traffic.
type Preview struct {
	Kind       string       `json:"kind"`
	Name       string       `json:"name,omitempty"`
	Value      string       `json:"value,omitempty"`
	Audience   *HeaderMatch `json:"audience,omitempty"`
	MobileOnly bool         `json:"mobileOnly,omitempty"`
}

// Weight is a backend's weight, or a mirror backend's copy share.
type Weight struct {
	Name   string `json:"name"`
	Weight *int32 `json:"weight,omitempty"`
	Mirror *int32 `json:"mirror,omitempty"`
}

func (w Weight) weight() int32 {
	if w.Weight == nil {
		return 0
	}
	return *w.Weight
}

// Rollout is the plan of a running rollout: traffic moves from Stable to
// Candidate through Steps.
type Rollout struct {
	Strategy  Strategy
	Stable    string
	Candidate string
	Steps     []int32
	Baseline  []Weight
	Preview   *Preview
	StartedAt string
	StartedBy string
}

type stepsField struct {
	Steps []int32 `json:"steps"`
}

type annotationValue struct {
	Strategy   Strategy    `json:"strategy"`
	Stable     string      `json:"stable"`
	Baseline   []Weight    `json:"baseline,omitempty"`
	Preview    *Preview    `json:"preview,omitempty"`
	StartedAt  string      `json:"startedAt,omitempty"`
	StartedBy  string      `json:"startedBy,omitempty"`
	Candidates []string    `json:"candidates"`
	Canary     *stepsField `json:"canary,omitempty"`
	Mirror     *stepsField `json:"mirror,omitempty"`
}

// Parse reads the rollout annotation; nil when it is absent or unreadable.
func Parse(annotations map[string]string) *Rollout {
	raw := annotations[Annotation]
	if raw == "" {
		return nil
	}
	var v annotationValue
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return nil
	}
	if !v.Strategy.valid() || v.Stable == "" || len(v.Candidates) == 0 || v.Candidates[0] == "" {
		return nil
	}
	steps := []int32{100}
	if v.Strategy == StrategyCanary && v.Canary != nil {
		steps = v.Canary.Steps
	}
	if v.Strategy == StrategyMirror && v.Mirror != nil {
		steps = v.Mirror.Steps
	}
	baseline := v.Baseline
	for _, b := range baseline {
		if b.Name == "" || b.Weight == nil || *b.Weight < 0 {
			baseline = nil
			break
		}
	}
	return &Rollout{
		Strategy:  v.Strategy,
		Stable:    v.Stable,
		Candidate: v.Candidates[0],
		Steps:     steps,
		Baseline:  baseline,
		Preview:   v.Preview,
		StartedAt: v.StartedAt,
		StartedBy: v.StartedBy,
	}
}

// Serialize writes the rollout annotation value.
func Serialize(r *Rollout) string {
	v := annotationValue{
		Strategy:   r.Strategy,
		Stable:     r.Stable,
		Baseline:   r.Baseline,
		Preview:    r.Preview,
		StartedAt:  r.StartedAt,
		StartedBy:  r.StartedBy,
		Candidates: []string{r.Candidate},
	}
	switch r.Strategy {
	case StrategyCanary:
		v.Canary = &stepsField{Steps: r.Steps}
	case StrategyMirror:
		v.Mirror = &stepsField{Steps: r.Steps}
	}
	out, _ := json.Marshal(v)
	return string(out)
}

// Stage is one stop of a rollout: the new version's share of traffic.
type Stage struct {
	ID      string `json:"id"`
	Percent int32  `json:"percent"`
}

// Stages are the stops of a rollout in order; the first is always 0%.
func Stages(r *Rollout) []Stage {
	switch r.Strategy {
	case StrategyBlueGreen:
		return []Stage{{ID: "preview", Percent: 0}, {ID: "switched", Percent: 100}}
	case StrategyABTest:
		return []Stage{{ID: "experiment", Percent: 0}, {ID: "shipped", Percent: 100}}
	}
	prefix := string(r.Strategy)
	out := []Stage{{ID: prefix + "-0", Percent: 0}}
	for _, p := range r.Steps {
		out = append(out, Stage{ID: prefix + "-" + strconv.Itoa(int(p)), Percent: p})
	}
	return out
}

// Position is where an environment stands in a rollout.
type Position struct {
	// Index into Stages; -1 when the weights match no stage.
	Index int `json:"index"`
	// Percent is the new version's share of traffic there, rounded.
	Percent int32 `json:"percent"`
	// Manual is true when the weights were set by hand and match no stage.
	Manual bool `json:"manual"`
}

// PositionOf finds an environment's stage from the effective weight of each
// backend and, for a mirror, the new version's effective copy share.
func PositionOf(r *Rollout, weights map[string]int32, mirrorPercent int32) Position {
	candidate := weights[r.Candidate]
	total := candidate + weights[r.Stable]
	var percent int32
	if total > 0 {
		percent = int32(math.Round(float64(candidate) / float64(total) * 100))
	}
	if r.Strategy == StrategyMirror {
		percent = mirrorPercent
	}
	index := slices.IndexFunc(Stages(r), func(s Stage) bool { return s.Percent == percent })
	return Position{Index: index, Percent: percent, Manual: index < 0}
}

// Next is the stage after a position; ok is false at the last stage.
func Next(r *Rollout, p Position) (Stage, bool) {
	stages := Stages(r)
	if p.Manual {
		for _, s := range stages {
			if s.Percent > p.Percent {
				return s, true
			}
		}
		return Stage{}, false
	}
	if p.Index+1 < len(stages) {
		return stages[p.Index+1], true
	}
	return Stage{}, false
}

// stableSplit is the Endpoint's split when the rollout started, which
// abandoning restores.
func stableSplit(r *Rollout) []Weight {
	var kept []Weight
	for _, b := range r.Baseline {
		if b.weight() > 0 {
			kept = append(kept, b)
		}
	}
	if len(kept) > 0 {
		return kept
	}
	return []Weight{{Name: r.Stable, Weight: ptr(int32(100))}}
}

// untouchedSplit is every version serving when the rollout started other
// than the one it replaces; they keep their traffic throughout.
func untouchedSplit(r *Rollout) []Weight {
	var out []Weight
	for _, b := range stableSplit(r) {
		if b.Name != r.Stable && b.Name != r.Candidate {
			out = append(out, b)
		}
	}
	return out
}

func replacedWeight(r *Rollout) int32 {
	for _, b := range stableSplit(r) {
		if b.Name == r.Stable {
			return b.weight()
		}
	}
	return 0
}

// completeSplit is the split a completed rollout leaves: the new version
// with the replaced version's weight, and every untouched backend as it was.
func completeSplit(r *Rollout) []Weight {
	untouched := untouchedSplit(r)
	if len(untouched) == 0 {
		return []Weight{{Name: r.Candidate, Weight: ptr(int32(100))}}
	}
	return append(untouched, Weight{Name: r.Candidate, Weight: ptr(replacedWeight(r))})
}

// shareOut splits total across weights in their ratio as whole numbers that
// add up to total exactly (largest remainder).
func shareOut(weights []Weight, total int32) map[string]int32 {
	var sum int64
	for _, w := range weights {
		sum += int64(w.weight())
	}
	out := make(map[string]int32, len(weights))
	if sum <= 0 {
		for _, w := range weights {
			out[w.Name] = 0
		}
		return out
	}
	type rest struct {
		i    int
		frac float64
	}
	floors := make([]int32, len(weights))
	rests := make([]rest, len(weights))
	left := total
	for i, w := range weights {
		exact := float64(w.weight()) / float64(sum) * float64(total)
		floors[i] = int32(math.Floor(exact))
		rests[i] = rest{i: i, frac: exact - float64(floors[i])}
		left -= floors[i]
	}
	sort.SliceStable(rests, func(a, b int) bool { return rests[a].frac > rests[b].frac })
	for _, r := range rests {
		if left <= 0 {
			break
		}
		floors[r.i]++
		left--
	}
	for i, w := range weights {
		out[w.Name] = floors[i]
	}
	return out
}

// Weights are the binding values that put an environment at percent: the new
// version gets that share of the replaced version's traffic, the replaced
// version the rest, untouched backends their baseline share and any other
// backend 0. A mirror sets only the new version's copy share.
func Weights(r *Rollout, backendNames []string, percent int32) []Weight {
	if r.Strategy == StrategyMirror {
		return []Weight{{Name: r.Candidate, Mirror: ptr(percent)}}
	}
	var untouched []Weight
	var untouchedTotal int32
	for _, b := range untouchedSplit(r) {
		if slices.Contains(backendNames, b.Name) {
			untouched = append(untouched, b)
			untouchedTotal += b.weight()
		}
	}
	replaced := replacedWeight(r)
	slice := int32(100)
	others := map[string]int32{}
	if len(untouched) > 0 && replaced > 0 {
		slice = int32(math.Round(float64(sharedTotal) * float64(replaced) / float64(replaced+untouchedTotal)))
		others = shareOut(untouched, sharedTotal-slice)
	}
	candidate := int32(math.Round(float64(slice) * float64(percent) / 100))
	out := make([]Weight, 0, len(backendNames))
	for _, name := range backendNames {
		switch name {
		case r.Candidate:
			out = append(out, Weight{Name: name, Weight: ptr(candidate)})
		case r.Stable:
			out = append(out, Weight{Name: name, Weight: ptr(slice - candidate)})
		default:
			out = append(out, Weight{Name: name, Weight: ptr(others[name])})
		}
	}
	return out
}

// normalizeSteps keeps the shares from 1 to 100 once each, in order, ending
// at 100.
func normalizeSteps(steps []int32) []int32 {
	var out []int32
	for _, s := range steps {
		if s > 0 && s <= 100 && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	if len(out) == 0 || out[len(out)-1] != 100 {
		out = append(out, 100)
	}
	return out
}

func ptr[T any](v T) *T { return &v }
