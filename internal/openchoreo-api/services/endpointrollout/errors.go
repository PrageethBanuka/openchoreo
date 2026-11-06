// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package endpointrollout

import (
	"errors"

	"github.com/openchoreo/openchoreo/internal/openchoreo-api/services"
)

var (
	ErrNoRollout           = errors.New("no rollout is running on this endpoint")
	ErrEnvironmentNotBound = errors.New("the endpoint is not deployed in this environment")
)

// ConflictError is a change refused because of the rollout's current state:
// a rollout already running, a stale expected step, or traffic still on the
// backend that would leave.
type ConflictError struct {
	Msg string
}

func (e *ConflictError) Error() string { return e.Msg }

func conflict(msg string) error { return &ConflictError{Msg: msg} }

func invalid(msg string) error { return &services.ValidationError{Msg: msg} }
