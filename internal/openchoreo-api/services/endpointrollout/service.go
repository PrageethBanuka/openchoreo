// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package endpointrollout

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	openchoreov1alpha1 "github.com/openchoreo/openchoreo/api/v1alpha1"
	"github.com/openchoreo/openchoreo/internal/labels"
	"github.com/openchoreo/openchoreo/internal/openchoreo-api/services"
	endpointsvc "github.com/openchoreo/openchoreo/internal/openchoreo-api/services/endpoint"
	endpointreleasebindingsvc "github.com/openchoreo/openchoreo/internal/openchoreo-api/services/endpointreleasebinding"
	"github.com/openchoreo/openchoreo/internal/server/middleware/auth"
)

const conditionResourcesReady = "ResourcesReady"

type service struct {
	endpoints endpointsvc.Service
	bindings  endpointreleasebindingsvc.Service
	logger    *slog.Logger
	now       func() time.Time
}

var _ Service = (*service)(nil)

// NewService creates the rollout service on top of the Endpoint and
// EndpointReleaseBinding services, whose authorization checks apply: plan
// changes need endpoint update, traffic changes binding update in the
// environment.
func NewService(endpoints endpointsvc.Service, bindings endpointreleasebindingsvc.Service, logger *slog.Logger) Service {
	return &service{endpoints: endpoints, bindings: bindings, logger: logger, now: time.Now}
}

func (s *service) Get(ctx context.Context, namespaceName, endpointName string) (*Status, error) {
	endpoint, err := s.endpoints.GetEndpoint(ctx, namespaceName, endpointName)
	if err != nil {
		return nil, err
	}
	bindings, err := s.listBindings(ctx, namespaceName, endpointName)
	if err != nil {
		return nil, err
	}
	return statusOf(endpoint, bindings), nil
}

func (s *service) Start(ctx context.Context, namespaceName, endpointName string, req StartRequest) (*Status, error) {
	endpoint, err := s.endpoints.GetEndpoint(ctx, namespaceName, endpointName)
	if err != nil {
		return nil, err
	}
	if r, source := Current(endpoint.Annotations, endpoint.Spec.BackendRefs); source == SourceAnnotation {
		return nil, conflict(fmt.Sprintf("a %s rollout to %s is already running; finish it first", r.Strategy, r.Candidate))
	}
	refs, plan, err := planStart(endpoint.Spec.BackendRefs, req)
	if err != nil {
		return nil, err
	}
	if err := validateRefs(refs); err != nil {
		return nil, err
	}
	plan.StartedAt = s.now().UTC().Format(time.RFC3339)
	plan.StartedBy = startedBy(ctx)
	endpoint.Labels = keepSourceLabels(endpoint.Labels, endpoint.Spec.BackendRefs, refs)
	endpoint.Annotations = withAnnotation(endpoint.Annotations, Serialize(plan))
	endpoint.Spec.BackendRefs = refs
	return s.updateEndpoint(ctx, namespaceName, endpoint)
}

func (s *service) UpdateSettings(ctx context.Context, namespaceName, endpointName string, settings Settings) (*Status, error) {
	endpoint, r, err := s.requireRollout(ctx, namespaceName, endpointName)
	if err != nil {
		return nil, err
	}
	refs, next, changed, err := reconfigure(endpoint.Spec.BackendRefs, r, settings)
	if err != nil {
		return nil, err
	}
	if changed {
		if err := validateRefs(refs); err != nil {
			return nil, err
		}
		endpoint.Spec.BackendRefs = refs
	}
	endpoint.Annotations = withAnnotation(endpoint.Annotations, Serialize(next))
	return s.updateEndpoint(ctx, namespaceName, endpoint)
}

func (s *service) Convert(ctx context.Context, namespaceName, endpointName string, testerHeader *HeaderMatch) (*Status, error) {
	endpoint, r, err := s.requireRollout(ctx, namespaceName, endpointName)
	if err != nil {
		return nil, err
	}
	if r.Strategy != StrategyMirror {
		return nil, conflict(fmt.Sprintf("%s is running a %s rollout, not a mirror", endpointName, r.Strategy))
	}
	if testerHeader != nil && !headerName.MatchString(testerHeader.Name) {
		return nil, invalid(fmt.Sprintf("header name %q must be a valid HTTP header name", testerHeader.Name))
	}
	refs, next := convertToCanary(endpoint.Spec.BackendRefs, r, testerHeader)
	if err := validateRefs(refs); err != nil {
		return nil, err
	}
	endpoint.Spec.BackendRefs = refs
	endpoint.Annotations = withAnnotation(endpoint.Annotations, Serialize(next))
	return s.updateEndpoint(ctx, namespaceName, endpoint)
}

func (s *service) SetTraffic(ctx context.Context, namespaceName, endpointName string, req TrafficRequest) (*Status, error) {
	if (req.Percent == nil) == (len(req.Shares) == 0) {
		return nil, invalid("give either percent or shares")
	}
	endpoint, err := s.endpoints.GetEndpoint(ctx, namespaceName, endpointName)
	if err != nil {
		return nil, err
	}
	bindings, err := s.listBindings(ctx, namespaceName, endpointName)
	if err != nil {
		return nil, err
	}
	binding := bindingFor(bindings, req.Environment)
	if binding == nil {
		return nil, fmt.Errorf("%w: %s is not deployed in %s; deploy a release there first", ErrEnvironmentNotBound, endpointName, req.Environment)
	}
	r, _ := Current(endpoint.Annotations, endpoint.Spec.BackendRefs)
	if req.ExpectedStep != nil {
		if r == nil {
			return nil, ErrNoRollout
		}
		if at := positionIn(r, binding); at.Index != *req.ExpectedStep {
			return nil, conflict(fmt.Sprintf("%s is at %s, not step %d; check its status and retry", req.Environment, describe(at), *req.ExpectedStep))
		}
	}
	var overrides []Weight
	if req.Percent != nil {
		if r == nil {
			return nil, ErrNoRollout
		}
		if *req.Percent < 0 || *req.Percent > 100 {
			return nil, invalid("percent must be from 0 to 100")
		}
		overrides = Weights(r, refNames(endpoint.Spec.BackendRefs), *req.Percent)
	} else {
		if err := validateShares(endpoint.Spec.BackendRefs, req.Shares); err != nil {
			return nil, err
		}
		overrides = req.Shares
	}
	before := toWeights(binding.Spec.BackendOverrides)
	if req.DryRun {
		status := statusOf(endpoint, bindings)
		status.Change = &Change{Environment: req.Environment, Before: before, After: overrides}
		return status, nil
	}
	binding.Spec.BackendOverrides = toOverrides(overrides)
	if _, err := s.bindings.UpdateEndpointReleaseBinding(ctx, namespaceName, binding); err != nil {
		return nil, err
	}
	s.logger.Info("Endpoint traffic set", "namespace", namespaceName, "endpoint", endpointName, "environment", req.Environment)
	status, err := s.Get(ctx, namespaceName, endpointName)
	if err != nil {
		return nil, err
	}
	status.Change = &Change{Environment: req.Environment, Before: before, After: overrides}
	return status, nil
}

func (s *service) Step(ctx context.Context, namespaceName, endpointName string, req StepRequest) (*Status, error) {
	endpoint, r, err := s.requireRollout(ctx, namespaceName, endpointName)
	if err != nil {
		return nil, err
	}
	bindings, err := s.listBindings(ctx, namespaceName, endpointName)
	if err != nil {
		return nil, err
	}
	binding := bindingFor(bindings, req.Environment)
	if binding == nil {
		return nil, fmt.Errorf("%w: %s is not deployed in %s; deploy a release there first", ErrEnvironmentNotBound, endpointName, req.Environment)
	}
	at := positionIn(r, binding)
	next, ok := Next(r, at)
	if !ok {
		return nil, conflict(fmt.Sprintf("%s is already at the last step; finish the rollout with --keep %s", req.Environment, r.Candidate))
	}
	expected := req.ExpectedStep
	if expected == nil {
		expected = &at.Index
	}
	return s.SetTraffic(ctx, namespaceName, endpoint.Name, TrafficRequest{
		Environment:  req.Environment,
		Percent:      ptr(next.Percent),
		ExpectedStep: expected,
		DryRun:       req.DryRun,
	})
}

func (s *service) Finish(ctx context.Context, namespaceName, endpointName string, req FinishRequest) (*Status, error) {
	endpoint, r, err := s.requireRollout(ctx, namespaceName, endpointName)
	if err != nil {
		return nil, err
	}
	var leaving string
	var keep []Weight
	switch req.Keep {
	case r.Candidate:
		if r.Strategy == StrategyMirror {
			return nil, conflict(fmt.Sprintf("%s only receives copies; convert the mirror into a canary first", r.Candidate))
		}
		leaving, keep = r.Stable, completeSplit(r)
	case r.Stable:
		leaving, keep = r.Candidate, stableSplit(r)
	default:
		return nil, invalid(fmt.Sprintf("keep must be %s (the new version) or %s (the current one)", r.Candidate, r.Stable))
	}
	bindings, err := s.listBindings(ctx, namespaceName, endpointName)
	if err != nil {
		return nil, err
	}
	var serving []string
	for i := range bindings {
		for _, b := range bindings[i].Status.Backends {
			if b.Name == leaving && b.Weight > 0 {
				serving = append(serving, bindings[i].Spec.Environment)
			}
		}
	}
	if len(serving) > 0 {
		return nil, conflict(fmt.Sprintf("%s still gets traffic in %s; move it to 0%% there first", leaving, strings.Join(serving, ", ")))
	}
	refs := finishRefs(endpoint.Spec.BackendRefs, keep)
	if err := validateRefs(refs); err != nil {
		return nil, err
	}
	if req.DryRun {
		status := statusOf(endpoint, bindings)
		status.Change = &Change{After: keep, BackendRefs: refs}
		return status, nil
	}
	endpoint.Spec.BackendRefs = refs
	annotations := maps.Clone(endpoint.Annotations)
	delete(annotations, Annotation)
	endpoint.Annotations = annotations
	return s.updateEndpoint(ctx, namespaceName, endpoint)
}

func (s *service) requireRollout(ctx context.Context, namespaceName, endpointName string) (*openchoreov1alpha1.Endpoint, *Rollout, error) {
	endpoint, err := s.endpoints.GetEndpoint(ctx, namespaceName, endpointName)
	if err != nil {
		return nil, nil, err
	}
	r, _ := Current(endpoint.Annotations, endpoint.Spec.BackendRefs)
	if r == nil {
		return nil, nil, ErrNoRollout
	}
	return endpoint, r, nil
}

func (s *service) updateEndpoint(ctx context.Context, namespaceName string, endpoint *openchoreov1alpha1.Endpoint) (*Status, error) {
	updated, err := s.endpoints.UpdateEndpoint(ctx, namespaceName, endpoint)
	if err != nil {
		return nil, err
	}
	s.logger.Info("Endpoint rollout updated", "namespace", namespaceName, "endpoint", updated.Name)
	bindings, err := s.listBindings(ctx, namespaceName, updated.Name)
	if err != nil {
		return nil, err
	}
	return statusOf(updated, bindings), nil
}

func (s *service) listBindings(ctx context.Context, namespaceName, endpointName string) ([]openchoreov1alpha1.EndpointReleaseBinding, error) {
	var out []openchoreov1alpha1.EndpointReleaseBinding
	opts := services.ListOptions{Limit: 100}
	for {
		page, err := s.bindings.ListEndpointReleaseBindings(ctx, namespaceName, endpointName, opts)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if page.NextCursor == "" {
			return out, nil
		}
		opts.Cursor = page.NextCursor
	}
}

func startedBy(ctx context.Context) string {
	subject, ok := auth.GetSubjectContextFromContext(ctx)
	if !ok || subject == nil {
		return ""
	}
	if subject.ReadableID != "" {
		return subject.ReadableID
	}
	return subject.ID
}

func withAnnotation(annotations map[string]string, value string) map[string]string {
	out := maps.Clone(annotations)
	if out == nil {
		out = map[string]string{}
	}
	out[Annotation] = value
	return out
}

// keepSourceLabels drops the labels that tie an Endpoint to the component it
// was created for once its backends stop routing only to that component, as
// the portal does.
func keepSourceLabels(in map[string]string, before, after []openchoreov1alpha1.EndpointBackendRef) map[string]string {
	component := in[labels.LabelKeySourceComponent]
	onlyTo := func(refs []openchoreov1alpha1.EndpointBackendRef) bool {
		return component != "" && len(refs) > 0 && !slices.ContainsFunc(refs, func(r openchoreov1alpha1.EndpointBackendRef) bool {
			return r.Component == nil || r.Component.Name != component
		})
	}
	if !onlyTo(before) || onlyTo(after) {
		return in
	}
	out := maps.Clone(in)
	delete(out, labels.LabelKeySourceComponent)
	delete(out, labels.LabelKeySourceEndpoint)
	delete(out, labels.LabelKeySourceReleaseLine)
	return out
}

func bindingFor(bindings []openchoreov1alpha1.EndpointReleaseBinding, environment string) *openchoreov1alpha1.EndpointReleaseBinding {
	for i := range bindings {
		if bindings[i].Spec.Environment == environment {
			return &bindings[i]
		}
	}
	return nil
}

func servedWeights(b *openchoreov1alpha1.EndpointReleaseBinding) (map[string]int32, map[string]int32) {
	weights, mirrors := map[string]int32{}, map[string]int32{}
	for _, x := range b.Status.Backends {
		weights[x.Name] = x.Weight
		if x.Mirror != nil {
			mirrors[x.Name] = x.Mirror.Percent
		}
	}
	return weights, mirrors
}

func positionIn(r *Rollout, b *openchoreov1alpha1.EndpointReleaseBinding) Position {
	weights, mirrors := servedWeights(b)
	return PositionOf(r, weights, mirrors[r.Candidate])
}

func describe(p Position) string {
	if p.Manual {
		return fmt.Sprintf("%d%% set by hand", p.Percent)
	}
	return fmt.Sprintf("step %d", p.Index)
}

func validateShares(refs []openchoreov1alpha1.EndpointBackendRef, shares []Weight) error {
	names := refNames(refs)
	effective := map[string]int32{}
	for _, r := range refs {
		effective[r.Name] = refWeight(r)
	}
	var problems []string
	for _, w := range shares {
		switch {
		case !slices.Contains(names, w.Name):
			problems = append(problems, fmt.Sprintf("%s is not a backend of the endpoint", w.Name))
		case w.Weight == nil && w.Mirror == nil:
			problems = append(problems, fmt.Sprintf("%s needs a weight or a mirror share", w.Name))
		case w.Weight != nil && (*w.Weight < 0 || *w.Weight > maxWeight):
			problems = append(problems, fmt.Sprintf("%s: weight must be from 0 to %d", w.Name, maxWeight))
		case w.Mirror != nil && (*w.Mirror < 0 || *w.Mirror > 100):
			problems = append(problems, fmt.Sprintf("%s: mirror share must be from 0 to 100", w.Name))
		}
		if w.Weight != nil {
			effective[w.Name] = *w.Weight
		}
	}
	if !slices.ContainsFunc(names, func(n string) bool { return effective[n] > 0 }) {
		problems = append(problems, "at least one backend must keep a weight above 0")
	}
	if len(problems) > 0 {
		return invalid(strings.Join(problems, "; "))
	}
	return nil
}

func toWeights(overrides []openchoreov1alpha1.EndpointBackendOverride) []Weight {
	out := make([]Weight, 0, len(overrides))
	for _, o := range overrides {
		w := Weight{Name: o.Name, Weight: o.Weight}
		if o.Mirror != nil {
			w.Mirror = ptr(o.Mirror.Percent)
		}
		out = append(out, w)
	}
	return out
}

func toOverrides(weights []Weight) []openchoreov1alpha1.EndpointBackendOverride {
	out := make([]openchoreov1alpha1.EndpointBackendOverride, 0, len(weights))
	for _, w := range weights {
		o := openchoreov1alpha1.EndpointBackendOverride{Name: w.Name, Weight: w.Weight}
		if w.Mirror != nil {
			o.Mirror = &openchoreov1alpha1.EndpointMirror{Percent: *w.Mirror}
		}
		out = append(out, o)
	}
	return out
}

// applied says whether the data plane serves what the binding sets: every
// set value shows in status and the resources are ready for this spec.
func applied(b *openchoreov1alpha1.EndpointReleaseBinding) (bool, string) {
	weights, mirrors := servedWeights(b)
	for _, x := range b.Status.Backends {
		if !x.Resolved {
			return false, fmt.Sprintf("%s: %s", x.Name, firstOf(x.Message, x.Reason))
		}
	}
	for _, o := range b.Spec.BackendOverrides {
		if _, served := weights[o.Name]; !served {
			continue
		}
		if o.Weight != nil && weights[o.Name] != *o.Weight {
			return false, fmt.Sprintf("%s is moving to weight %d", o.Name, *o.Weight)
		}
		if o.Mirror != nil && mirrors[o.Name] != o.Mirror.Percent {
			return false, fmt.Sprintf("%s is moving to a %d%% copy", o.Name, o.Mirror.Percent)
		}
	}
	for _, c := range b.Status.Conditions {
		if c.Type != conditionResourcesReady {
			continue
		}
		if c.Status != metav1.ConditionTrue {
			return false, firstOf(c.Message, c.Reason)
		}
		if c.ObservedGeneration != 0 && c.ObservedGeneration < b.Generation {
			return false, "the latest change is still being applied"
		}
		return true, ""
	}
	return false, "the latest change is still being applied"
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func statusOf(endpoint *openchoreov1alpha1.Endpoint, bindings []openchoreov1alpha1.EndpointReleaseBinding) *Status {
	r, source := Current(endpoint.Annotations, endpoint.Spec.BackendRefs)
	status := &Status{
		Endpoint:     endpoint.Name,
		Backends:     endpoint.Spec.BackendRefs,
		Source:       source,
		Environments: []EnvironmentStatus{},
	}
	if endpoint.Status.LatestRelease != nil {
		status.LatestRelease = endpoint.Status.LatestRelease.Name
	}
	if r != nil {
		status.Plan = &Plan{
			Strategy:   r.Strategy,
			Stable:     r.Stable,
			Candidates: []string{r.Candidate},
			Steps:      r.Steps,
			Baseline:   r.Baseline,
			Preview:    r.Preview,
			StartedAt:  r.StartedAt,
			StartedBy:  r.StartedBy,
		}
		status.Stages = Stages(r)
	}
	for i := range bindings {
		b := &bindings[i]
		env := EnvironmentStatus{
			Environment:     b.Spec.Environment,
			BindingName:     b.Name,
			EndpointRelease: b.Spec.EndpointRelease,
			Set:             toWeights(b.Spec.BackendOverrides),
			Actual:          []ServedBackend{},
		}
		for _, x := range b.Status.Backends {
			served := ServedBackend{Name: x.Name, Weight: x.Weight, Resolved: x.Resolved, Reason: x.Reason}
			if x.Mirror != nil {
				served.Mirror = ptr(x.Mirror.Percent)
			}
			env.Actual = append(env.Actual, served)
		}
		env.Applied, env.Reason = applied(b)
		if r != nil {
			p := positionIn(r, b)
			env.Position = &p
		}
		status.Environments = append(status.Environments, env)
	}
	return status
}
