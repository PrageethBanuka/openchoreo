// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package endpointrollout

import (
	"context"

	openchoreov1alpha1 "github.com/openchoreo/openchoreo/api/v1alpha1"
)

// Service runs progressive delivery on Endpoints: the rollout plan on the
// Endpoint and each environment's traffic on its EndpointReleaseBinding.
type Service interface {
	Get(ctx context.Context, namespaceName, endpointName string) (*Status, error)
	Start(ctx context.Context, namespaceName, endpointName string, req StartRequest) (*Status, error)
	UpdateSettings(ctx context.Context, namespaceName, endpointName string, s Settings) (*Status, error)
	Convert(ctx context.Context, namespaceName, endpointName string, testerHeader *HeaderMatch) (*Status, error)
	SetTraffic(ctx context.Context, namespaceName, endpointName string, req TrafficRequest) (*Status, error)
	Step(ctx context.Context, namespaceName, endpointName string, req StepRequest) (*Status, error)
	Finish(ctx context.Context, namespaceName, endpointName string, req FinishRequest) (*Status, error)
}

// Source says where the rollout plan comes from.
type Source string

const (
	SourceAnnotation Source = "annotation"
	SourceDetected   Source = "detected"
	SourceNone       Source = "none"
)

// Plan is the rollout plan as the API returns it.
type Plan struct {
	Strategy   Strategy `json:"strategy"`
	Stable     string   `json:"stable"`
	Candidates []string `json:"candidates"`
	Steps      []int32  `json:"steps"`
	Baseline   []Weight `json:"baseline,omitempty"`
	Preview    *Preview `json:"preview,omitempty"`
	StartedAt  string   `json:"startedAt,omitempty"`
	StartedBy  string   `json:"startedBy,omitempty"`
}

// ServedBackend is a backend as it serves in one environment.
type ServedBackend struct {
	Name     string `json:"name"`
	Weight   int32  `json:"weight"`
	Mirror   *int32 `json:"mirror,omitempty"`
	Resolved bool   `json:"resolved"`
	Reason   string `json:"reason,omitempty"`
}

// EnvironmentStatus is what one environment sets and serves.
type EnvironmentStatus struct {
	Environment     string          `json:"environment"`
	BindingName     string          `json:"bindingName"`
	EndpointRelease string          `json:"endpointRelease,omitempty"`
	Position        *Position       `json:"position,omitempty"`
	Set             []Weight        `json:"set"`
	Actual          []ServedBackend `json:"actual"`
	// Applied is true when the data plane serves what is set.
	Applied bool `json:"applied"`
	// Reason says why it is not applied yet.
	Reason string `json:"reason,omitempty"`
}

// Change is what an action writes, returned instead of writing on a dry run.
type Change struct {
	Environment string                                  `json:"environment,omitempty"`
	Before      []Weight                                `json:"before,omitempty"`
	After       []Weight                                `json:"after,omitempty"`
	BackendRefs []openchoreov1alpha1.EndpointBackendRef `json:"backendRefs,omitempty"`
}

// Status is an Endpoint's rollout: its backends, the plan and each bound
// environment.
type Status struct {
	Endpoint      string                                  `json:"endpoint"`
	LatestRelease string                                  `json:"latestRelease,omitempty"`
	Backends      []openchoreov1alpha1.EndpointBackendRef `json:"backends"`
	Source        Source                                  `json:"source"`
	Plan          *Plan                                   `json:"plan,omitempty"`
	Stages        []Stage                                 `json:"stages,omitempty"`
	Environments  []EnvironmentStatus                     `json:"environments"`
	Change        *Change                                 `json:"change,omitempty"`
}

// TrafficRequest sets one environment's traffic: the new version's share of
// the plan (Percent), or raw weights and mirror shares (Shares).
type TrafficRequest struct {
	Environment string   `json:"environment"`
	Percent     *int32   `json:"percent,omitempty"`
	Shares      []Weight `json:"shares,omitempty"`
	// ExpectedStep refuses the change when the environment is not at this
	// stage, so a retry can't skip a step.
	ExpectedStep *int `json:"expectedStep,omitempty"`
	DryRun       bool `json:"dryRun,omitempty"`
}

// StepRequest moves one environment to the plan's next stage.
type StepRequest struct {
	Environment  string `json:"environment"`
	ExpectedStep *int   `json:"expectedStep,omitempty"`
	DryRun       bool   `json:"dryRun,omitempty"`
}

// FinishRequest ends the rollout keeping one backend: the new version
// completes it, the replaced one abandons it.
type FinishRequest struct {
	Keep   string `json:"keep"`
	DryRun bool   `json:"dryRun,omitempty"`
}
