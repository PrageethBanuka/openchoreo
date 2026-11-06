// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package endpointrollout

import (
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"

	openchoreov1alpha1 "github.com/openchoreo/openchoreo/api/v1alpha1"
)

const maxWeight = 1_000_000

// headerName is a header name as the CRD accepts it (an HTTP token).
var headerName = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+\\-.^_`|~]+$")

// mobileUserAgent matches phones and most tablets.
var mobileUserAgent = HeaderMatch{Name: "user-agent", Type: "RegularExpression", Value: ".*Mobi.*"}

// Target is the component workload endpoint a rollout adds as its new version.
type Target struct {
	Component   string `json:"component"`
	Endpoint    string `json:"endpoint"`
	ReleaseLine string `json:"releaseLine,omitempty"`
}

// StartRequest is what to start: the strategy, the new version and how
// people reach it first.
type StartRequest struct {
	Strategy  Strategy `json:"strategy"`
	Candidate Target   `json:"candidate"`
	// Replaces is the backend the new version replaces; defaults to the one
	// with the most traffic. Other backends keep their weights.
	Replaces string   `json:"replaces,omitempty"`
	Steps    []int32  `json:"steps,omitempty"`
	Preview  *Preview `json:"preview,omitempty"`
	// MirrorPercent is the share of requests a mirror copies; defaults to 100.
	MirrorPercent *int32 `json:"mirrorPercent,omitempty"`
}

// Settings is what can change on a running rollout.
type Settings struct {
	Steps         []int32  `json:"steps,omitempty"`
	Preview       *Preview `json:"preview,omitempty"`
	MirrorPercent *int32   `json:"mirrorPercent,omitempty"`
}

func refWeight(ref openchoreov1alpha1.EndpointBackendRef) int32 {
	if ref.Weight == nil {
		return 1
	}
	return *ref.Weight
}

func refNames(refs []openchoreov1alpha1.EndpointBackendRef) []string {
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, r.Name)
	}
	return out
}

func sameBackend(ref openchoreov1alpha1.EndpointBackendRef, t Target) bool {
	return ref.Component != nil &&
		ref.Component.Name == t.Component &&
		ref.Component.Endpoint == t.Endpoint &&
		ref.Component.ReleaseLine == t.ReleaseLine
}

// baselineOf is every backend other than the candidate, with its weight.
func baselineOf(refs []openchoreov1alpha1.EndpointBackendRef, candidate string) []Weight {
	var out []Weight
	for _, r := range refs {
		if r.Name != candidate {
			out = append(out, Weight{Name: r.Name, Weight: ptr(refWeight(r))})
		}
	}
	return out
}

// Current is the rollout an Endpoint runs: the recorded one, or one detected
// from its backends for Endpoints changed with kubectl or GitOps.
func Current(annotations map[string]string, refs []openchoreov1alpha1.EndpointBackendRef) (*Rollout, Source) {
	names := refNames(refs)
	if r := Parse(annotations); r != nil && slices.Contains(names, r.Stable) && slices.Contains(names, r.Candidate) {
		if r.Baseline != nil {
			var kept []Weight
			for _, b := range r.Baseline {
				if slices.Contains(names, b.Name) {
					kept = append(kept, b)
				}
			}
			r.Baseline = kept
		}
		return r, SourceAnnotation
	}
	if r := detect(refs); r != nil {
		return r, SourceDetected
	}
	return nil, SourceNone
}

// detect reads a rollout from the backends: a weight-0 backend with a mirror
// is a mirror rollout, with a cookie match an A/B test, with any other match
// a canary (a blue/green leaves the same shape; the annotation tells them
// apart).
func detect(refs []openchoreov1alpha1.EndpointBackendRef) *Rollout {
	if len(refs) < 2 {
		return nil
	}
	ci := slices.IndexFunc(refs, func(r openchoreov1alpha1.EndpointBackendRef) bool {
		return refWeight(r) == 0 && (r.Mirror != nil || r.Match != nil)
	})
	if ci < 0 {
		return nil
	}
	candidate := refs[ci]
	others := slices.Clone(refs)
	others = slices.Delete(others, ci, ci+1)
	sort.SliceStable(others, func(a, b int) bool { return refWeight(others[a]) > refWeight(others[b]) })
	r := &Rollout{
		Stable:    others[0].Name,
		Candidate: candidate.Name,
		Baseline:  baselineOf(refs, candidate.Name),
	}
	switch {
	case candidate.Mirror != nil:
		r.Strategy, r.Steps = StrategyMirror, slices.Clone(mirrorSteps)
	case len(candidate.Match.Cookies) > 0:
		r.Strategy, r.Steps = StrategyABTest, []int32{100}
	default:
		r.Strategy, r.Steps = StrategyCanary, slices.Clone(defaultCanarySteps)
	}
	return r
}

// withTarget adds the target at weight 0 with the given match or mirror; a
// backend the Endpoint already has for it is reused.
func withTarget(
	refs []openchoreov1alpha1.EndpointBackendRef,
	t Target,
	match *openchoreov1alpha1.EndpointMatch,
	mirror *openchoreov1alpha1.EndpointMirror,
) ([]openchoreov1alpha1.EndpointBackendRef, string) {
	out := slices.Clone(refs)
	if i := slices.IndexFunc(out, func(r openchoreov1alpha1.EndpointBackendRef) bool { return sameBackend(r, t) }); i >= 0 {
		out[i].Weight, out[i].Match, out[i].Mirror = ptr(int32(0)), match, mirror
		return out, out[i].Name
	}
	name := t.Component
	if t.ReleaseLine != "" {
		name = t.Component + "-" + t.ReleaseLine
	}
	out = append(out, openchoreov1alpha1.EndpointBackendRef{
		Name: name,
		Kind: openchoreov1alpha1.EndpointBackendKindComponent,
		Component: &openchoreov1alpha1.EndpointComponentBackend{
			Name: t.Component, Endpoint: t.Endpoint, ReleaseLine: t.ReleaseLine,
		},
		Weight: ptr(int32(0)),
		Match:  match,
		Mirror: mirror,
	})
	return out, name
}

func headerMatch(name, value string) *openchoreov1alpha1.EndpointMatch {
	return &openchoreov1alpha1.EndpointMatch{Headers: []openchoreov1alpha1.EndpointHeaderMatch{{
		Name: name, Type: openchoreov1alpha1.EndpointHeaderMatchExact, Value: value,
	}}}
}

// abAudience is the header an A/B group must also carry: the recorded
// audience, or the phone User-Agent for rollouts recorded with mobileOnly.
func abAudience(p *Preview) *HeaderMatch {
	switch {
	case p == nil:
		return nil
	case p.Audience != nil:
		return p.Audience
	case p.MobileOnly:
		return &mobileUserAgent
	}
	return nil
}

// reach is the match or mirror a strategy gives the new version.
func reach(strategy Strategy, p *Preview, mirrorPercent *int32) (*openchoreov1alpha1.EndpointMatch, *openchoreov1alpha1.EndpointMirror) {
	get := func(v, fallback string) string {
		if v != "" {
			return v
		}
		return fallback
	}
	var name, value string
	if p != nil {
		name, value = p.Name, p.Value
	}
	switch strategy {
	case StrategyBlueGreen:
		if p != nil && p.Kind == "path" && p.Value != "" {
			return &openchoreov1alpha1.EndpointMatch{Path: &openchoreov1alpha1.EndpointPathMatch{
				Type: openchoreov1alpha1.EndpointPathMatchPathPrefix, Value: p.Value,
			}}, nil
		}
		return headerMatch(get(name, "x-preview"), get(value, "green")), nil
	case StrategyABTest:
		m := &openchoreov1alpha1.EndpointMatch{Cookies: []openchoreov1alpha1.EndpointCookieMatch{{
			Name: get(name, "exp_group"), Value: get(value, "b"),
		}}}
		if a := abAudience(p); a != nil {
			m.Headers = []openchoreov1alpha1.EndpointHeaderMatch{{
				Name:  a.Name,
				Type:  openchoreov1alpha1.EndpointHeaderMatchType(get(a.Type, string(openchoreov1alpha1.EndpointHeaderMatchExact))),
				Value: a.Value,
			}}
		}
		return m, nil
	case StrategyMirror:
		percent := int32(100)
		if mirrorPercent != nil {
			percent = *mirrorPercent
		}
		return nil, &openchoreov1alpha1.EndpointMirror{Percent: percent}
	}
	if p != nil && p.Kind == "header" && p.Name != "" && p.Value != "" {
		return headerMatch(p.Name, p.Value), nil
	}
	return nil, nil
}

func stepsFor(strategy Strategy, steps []int32, mirrorPercent *int32) []int32 {
	switch strategy {
	case StrategyCanary:
		if len(steps) == 0 {
			steps = defaultCanarySteps
		}
		return normalizeSteps(steps)
	case StrategyMirror:
		all := slices.Clone(mirrorSteps)
		if mirrorPercent != nil {
			all = append(all, *mirrorPercent)
		}
		return normalizeSteps(all)
	}
	return []int32{100}
}

// audienceProblem says what is wrong with an A/B audience header. Go's
// regexp is RE2, the engine the gateway matches with.
func audienceProblem(h *HeaderMatch) string {
	switch {
	case h == nil:
		return ""
	case !headerName.MatchString(h.Name):
		return fmt.Sprintf("header name %q must be a valid HTTP header name", h.Name)
	case h.Value == "":
		return fmt.Sprintf("give a value for %s", h.Name)
	case len(h.Value) > 4096:
		return fmt.Sprintf("the value for %s is too long", h.Name)
	case h.Type == "RegularExpression":
		if _, err := regexp.Compile(h.Value); err != nil {
			return fmt.Sprintf("%q is not a valid regular expression", h.Value)
		}
	}
	return ""
}

// planStart is the backends and plan that start a rollout, written in one
// update: the new version joins at 0% with the match or mirror its strategy
// needs.
func planStart(refs []openchoreov1alpha1.EndpointBackendRef, req StartRequest) ([]openchoreov1alpha1.EndpointBackendRef, *Rollout, error) {
	if !req.Strategy.valid() {
		return nil, nil, invalid("strategy must be one of canary, blueGreen, abTest, mirror")
	}
	if req.Candidate.Component == "" || req.Candidate.Endpoint == "" {
		return nil, nil, invalid("candidate needs a component and an endpoint")
	}
	if p := audienceProblem(abAudience(req.Preview)); p != "" {
		return nil, nil, invalid(p)
	}
	if req.MirrorPercent != nil && (*req.MirrorPercent < 0 || *req.MirrorPercent > 100) {
		return nil, nil, invalid("mirrorPercent must be from 0 to 100")
	}
	match, mirror := reach(req.Strategy, req.Preview, req.MirrorPercent)
	out, candidate := withTarget(refs, req.Candidate, match, mirror)
	baseline := baselineOf(refs, candidate)
	stable := candidate
	if i := slices.IndexFunc(baseline, func(b Weight) bool { return b.Name == req.Replaces && b.weight() > 0 }); i >= 0 {
		stable = baseline[i].Name
	} else if len(baseline) > 0 {
		sorted := slices.Clone(baseline)
		sort.SliceStable(sorted, func(a, b int) bool { return sorted[a].weight() > sorted[b].weight() })
		stable = sorted[0].Name
	}
	return out, &Rollout{
		Strategy:  req.Strategy,
		Stable:    stable,
		Candidate: candidate,
		Baseline:  baseline,
		Steps:     stepsFor(req.Strategy, req.Steps, req.MirrorPercent),
		Preview:   req.Preview,
	}, nil
}

// reconfigure changes a running rollout's steps and how the new version is
// reached. releaseChanged says whether the backends change, which cuts a
// release; steps alone live only in the plan.
func reconfigure(refs []openchoreov1alpha1.EndpointBackendRef, r *Rollout, s Settings) ([]openchoreov1alpha1.EndpointBackendRef, *Rollout, bool, error) {
	i := slices.IndexFunc(refs, func(ref openchoreov1alpha1.EndpointBackendRef) bool { return ref.Name == r.Candidate })
	if i < 0 || refs[i].Component == nil {
		return refs, r, false, nil
	}
	if p := audienceProblem(abAudience(s.Preview)); p != "" {
		return nil, nil, false, invalid(p)
	}
	match, mirror := reach(r.Strategy, s.Preview, s.MirrorPercent)
	out := slices.Clone(refs)
	out[i].Match, out[i].Mirror = match, mirror
	next := *r
	next.Steps = stepsFor(r.Strategy, s.Steps, s.MirrorPercent)
	next.Preview = s.Preview
	changed := !reflect.DeepEqual(refs[i].Match, match) || !reflect.DeepEqual(refs[i].Mirror, mirror)
	return out, &next, changed, nil
}

// convertToCanary turns a mirror into a canary on the same backend: the
// mirror goes and the testers' header, if any, becomes its match.
func convertToCanary(refs []openchoreov1alpha1.EndpointBackendRef, r *Rollout, header *HeaderMatch) ([]openchoreov1alpha1.EndpointBackendRef, *Rollout) {
	out := slices.Clone(refs)
	var match *openchoreov1alpha1.EndpointMatch
	var preview *Preview
	if header != nil && header.Name != "" && header.Value != "" {
		match = headerMatch(header.Name, header.Value)
		preview = &Preview{Kind: "header", Name: header.Name, Value: header.Value}
	}
	for i := range out {
		if out[i].Name == r.Candidate {
			out[i].Weight, out[i].Match, out[i].Mirror = ptr(int32(0)), match, nil
		}
	}
	next := *r
	next.Strategy = StrategyCanary
	next.Steps = slices.Clone(defaultCanarySteps)
	next.Preview = preview
	return out, &next
}

// finishRefs keeps only the given backends, at the given weights, as plain
// weighted backends without a match or mirror.
func finishRefs(refs []openchoreov1alpha1.EndpointBackendRef, keep []Weight) []openchoreov1alpha1.EndpointBackendRef {
	weights := map[string]int32{}
	for _, k := range keep {
		weights[k.Name] = k.weight()
	}
	var out []openchoreov1alpha1.EndpointBackendRef
	for _, r := range refs {
		if w, ok := weights[r.Name]; ok {
			r.Weight, r.Match, r.Mirror = ptr(w), nil, nil
			out = append(out, r)
		}
	}
	return out
}

// validateRefs refuses backends the Endpoint CRD or controller would refuse,
// with a readable message.
func validateRefs(refs []openchoreov1alpha1.EndpointBackendRef) error {
	var problems []string
	seen := map[string]bool{}
	anyWeighted := false
	for _, r := range refs {
		w := refWeight(r)
		if w < 0 || w > maxWeight {
			problems = append(problems, fmt.Sprintf("%s: weight must be from 0 to %d", r.Name, maxWeight))
		}
		if w > 0 {
			anyWeighted = true
		}
		key := r.Name
		if r.Component != nil {
			key = r.Component.Name + "/" + r.Component.Endpoint + "/" + r.Component.ReleaseLine
		}
		if seen[key] {
			problems = append(problems, fmt.Sprintf("backend %s is listed twice", key))
		}
		seen[key] = true
		if r.Mirror != nil && (w != 0 || r.Match != nil) {
			problems = append(problems, fmt.Sprintf("%s: a mirror backend needs weight 0 and no match", r.Name))
		}
	}
	if !anyWeighted {
		problems = append(problems, "at least one backend must have a weight above 0")
	}
	if len(problems) > 0 {
		return invalid("invalid backends: " + strings.Join(problems, "; "))
	}
	return nil
}
