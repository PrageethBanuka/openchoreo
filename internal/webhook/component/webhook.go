// Copyright 2025 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	openchoreodevv1alpha1 "github.com/openchoreo/openchoreo/api/v1alpha1"
)

// nolint:unused
// log is for logging in this package.
var componentlog = logf.Log.WithName("component-resource")

// SetupComponentWebhookWithManager registers the webhook for Component in the manager.
func SetupComponentWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &openchoreodevv1alpha1.Component{}).
		WithCustomValidator(&Validator{Client: mgr.GetClient()}).
		WithCustomDefaulter(&Defaulter{}).
		Complete()
}

// TODO(user): EDIT THIS FILE!  THIS IS SCAFFOLDING FOR YOU TO OWN!

// +kubebuilder:webhook:path=/mutate-openchoreo-dev-v1alpha1-component,mutating=true,failurePolicy=fail,sideEffects=None,groups=openchoreo.dev,resources=components,verbs=create;update,versions=v1alpha1,name=mcomponent-v1alpha1.kb.io,admissionReviewVersions=v1

// Defaulter struct is responsible for setting default values on the custom resource of the
// Kind Component when those are created or updated.
//
// NOTE: The +kubebuilder:object:generate=false marker prevents controller-gen from generating DeepCopy methods,
// as it is used only for temporary operations and does not need to be deeply copied.
type Defaulter struct {
	// TODO(user): Add more fields as needed for defaulting
}

var _ webhook.CustomDefaulter = &Defaulter{}

// Default implements webhook.CustomDefaulter so a webhook will be registered for the Kind Component.
func (d *Defaulter) Default(_ context.Context, obj runtime.Object) error {
	// No-op: Defaulting logic disabled for now
	return nil
}

// NOTE: The 'path' attribute must follow a specific pattern and should not be modified directly here.
// Modifying the path for an invalid path can cause API server errors; failing to locate the webhook.
// +kubebuilder:webhook:path=/validate-openchoreo-dev-v1alpha1-component,mutating=false,failurePolicy=fail,sideEffects=None,groups=openchoreo.dev,resources=components,verbs=create;update;delete,versions=v1alpha1,name=vcomponent-v1alpha1.kb.io,admissionReviewVersions=v1

// Validator struct is responsible for validating the Component resource
// when it is created, updated, or deleted.
//
// NOTE: The +kubebuilder:object:generate=false marker prevents controller-gen from generating DeepCopy methods,
// as this struct is used only for temporary operations and does not need to be deeply copied.
type Validator struct {
	Client client.Client
}

var _ webhook.CustomValidator = &Validator{}

// ValidateCreate implements webhook.CustomValidator so a webhook will be registered for the type Component.
func (v *Validator) ValidateCreate(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	component, ok := obj.(*openchoreodevv1alpha1.Component)
	if !ok {
		return nil, fmt.Errorf("expected a Component object but got %T", obj)
	}
	componentlog.Info("Validation for Component upon creation", "name", component.GetName())

	allErrs := field.ErrorList{}
	var warnings admission.Warnings

	// Note: Required field validations (componentType, owner.projectName, traits.name, traits.instanceName) are enforced by the CRD schema
	// Note: Cross-resource validation (ComponentType, Trait, schema validation) is handled by the controller

	// Validate component name against DNS-1035 constraints.
	// The component name is used directly as a Kubernetes Service name, which must satisfy DNS-1035.
	allErrs = append(allErrs, validateComponentName(component)...)

	// Validate unique trait instance names
	allErrs = append(allErrs, validateUniqueTraitInstanceNames(component)...)

	if len(allErrs) > 0 {
		return warnings, apierrors.NewInvalid(component.GroupVersionKind().GroupKind(), component.GetName(), allErrs)
	}

	return warnings, nil
}

// ValidateUpdate implements webhook.CustomValidator so a webhook will be registered for the type Component.
func (v *Validator) ValidateUpdate(ctx context.Context, oldObj, newObj runtime.Object) (admission.Warnings, error) {
	_, ok := oldObj.(*openchoreodevv1alpha1.Component)
	if !ok {
		return nil, fmt.Errorf("expected a Component object for the oldObj but got %T", oldObj)
	}

	newComponent, ok := newObj.(*openchoreodevv1alpha1.Component)
	if !ok {
		return nil, fmt.Errorf("expected a Component object for the newObj but got %T", newObj)
	}
	componentlog.Info("Validation for Component upon update", "name", newComponent.GetName())

	allErrs := field.ErrorList{}
	var warnings admission.Warnings

	// Note: Required field validations (componentType, owner.projectName, traits.name, traits.instanceName) are enforced by the CRD schema
	// Note: spec.componentType immutability is enforced by CEL rules in the CRD schema
	// Note: Cross-resource validation (ComponentType, Trait, schema validation) is handled by the controller

	// Validate component name against DNS-1035 constraints.
	// The component name is used directly as a Kubernetes Service name, which must satisfy DNS-1035.
	allErrs = append(allErrs, validateComponentName(newComponent)...)

	// Validate unique trait instance names
	allErrs = append(allErrs, validateUniqueTraitInstanceNames(newComponent)...)

	if len(allErrs) > 0 {
		return warnings, apierrors.NewInvalid(newComponent.GroupVersionKind().GroupKind(), newComponent.GetName(), allErrs)
	}

	return warnings, nil
}

// ValidateDelete implements webhook.CustomValidator so a webhook will be registered for the type Component.
func (v *Validator) ValidateDelete(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	component, ok := obj.(*openchoreodevv1alpha1.Component)
	if !ok {
		return nil, fmt.Errorf("expected a Component object but got %T", obj)
	}
	componentlog.Info("Validation for Component upon deletion", "name", component.GetName())

	routing, err := v.endpointsRoutingTo(ctx, component)
	if err != nil {
		return nil, err
	}
	if len(routing) > 0 {
		return nil, apierrors.NewForbidden(openchoreodevv1alpha1.GroupVersion.WithResource("components").GroupResource(),
			component.Name, fmt.Errorf(
				"Endpoint(s) %s still route to this component; set its weight to 0, remove it from "+
					"spec.backendRefs and let the change roll out, then delete the component",
				strings.Join(routing, ", ")))
	}
	return nil, nil
}

// endpointsRoutingTo returns the names of the Endpoints of the component's
// project that list it as a backend. Deleting such a component would leave
// their routes pointing at a Service that no longer exists until they are
// re-rendered, so traffic to it would fail.
func (v *Validator) endpointsRoutingTo(ctx context.Context, component *openchoreodevv1alpha1.Component) ([]string, error) {
	if v.Client == nil {
		return nil, nil
	}
	var endpoints openchoreodevv1alpha1.EndpointList
	if err := v.Client.List(ctx, &endpoints, client.InNamespace(component.Namespace)); err != nil {
		return nil, fmt.Errorf("list Endpoints: %w", err)
	}
	var names []string
	for _, ep := range endpoints.Items {
		if ep.Spec.Owner.ProjectName != component.Spec.Owner.ProjectName || !ep.DeletionTimestamp.IsZero() {
			continue
		}
		for _, ref := range ep.Spec.BackendRefs {
			if ref.Component != nil && ref.Component.Name == component.Name {
				names = append(names, ep.Name)
				break
			}
		}
	}
	return names, nil
}

// validateComponentName validates that the Component metadata.name satisfies the Kubernetes
// DNS-1035 label format required by downstream resource names (e.g. Service names).
// validation.IsDNS1035Label enforces both the character/position rules and the 63 character
// limit, and returns the same messages the API server uses for built-in resources.
func validateComponentName(component *openchoreodevv1alpha1.Component) field.ErrorList {
	allErrs := field.ErrorList{}
	name := component.GetName()
	if name == "" {
		return allErrs
	}
	if msgs := validation.IsDNS1035Label(name); len(msgs) > 0 {
		allErrs = append(allErrs, field.Invalid(
			field.NewPath("metadata").Child("name"),
			name,
			strings.Join(msgs, "; "),
		))
	}
	return allErrs
}

// validateUniqueTraitInstanceNames validates that trait instance names are unique within a component
func validateUniqueTraitInstanceNames(component *openchoreodevv1alpha1.Component) field.ErrorList {
	allErrs := field.ErrorList{}
	instanceNames := make(map[string]bool)

	for i, trait := range component.Spec.Traits {
		if instanceNames[trait.InstanceName] {
			allErrs = append(allErrs, field.Duplicate(
				field.NewPath("spec", "traits").Index(i).Child("instanceName"),
				trait.InstanceName))
		}
		instanceNames[trait.InstanceName] = true
	}

	return allErrs
}
