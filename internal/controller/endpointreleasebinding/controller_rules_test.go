// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package endpointreleasebinding

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	openchoreov1alpha1 "github.com/openchoreo/openchoreo/api/v1alpha1"
	endpointpipeline "github.com/openchoreo/openchoreo/internal/pipeline/endpoint"
)

var _ = Describe("buildRules", func() {
	resolved := func(names ...string) []endpointpipeline.Backend {
		out := make([]endpointpipeline.Backend, 0, len(names))
		for i, n := range names {
			out = append(out, endpointpipeline.Backend{Name: n, ServiceName: n + "-svc", Weight: int32(100 - i*100)})
		}
		return out
	}

	It("puts one rule per matched backend before the weighted default rule", func() {
		canary := componentBackend("canary", "greeter-v2", 0)
		canary.Match = &openchoreov1alpha1.EndpointMatch{
			Headers: []openchoreov1alpha1.EndpointHeaderMatch{{Name: "X-Canary", Value: "true"}},
		}
		release := newRelease(testRelease, componentBackend("stable", "greeter", 100), canary)

		rules := buildRules(newBinding("rules", testRelease), release, resolved("stable", "canary"))

		Expect(rules).To(HaveLen(2))
		Expect(rules[0].Name).To(Equal("canary"))
		Expect(rules[0].Backends).To(ConsistOf(And(HaveField("Name", "canary"), HaveField("Weight", int32(1)))),
			"a match sends every request it matches, whatever the weights")
		Expect(rules[0].Matches[0].Conditions).To(Equal([]endpointpipeline.HeaderMatch{
			{Name: "x-canary", Type: endpointpipeline.HeaderMatchExact, Value: "true"},
		}))
		Expect(rules[1].Name).To(Equal(defaultRuleName))
		Expect(rules[1].Matches).To(BeEmpty())
		Expect(rules[1].Backends).To(HaveLen(2))
	})

	It("leaves out a matched backend that is not resolved here", func() {
		preview := componentBackend("preview", "greeter-v2", 0)
		preview.Match = &openchoreov1alpha1.EndpointMatch{
			Path: &openchoreov1alpha1.EndpointPathMatch{Value: "/next"},
		}
		release := newRelease(testRelease, componentBackend("stable", "greeter", 100), preview)

		rules := buildRules(newBinding("rules", testRelease), release, resolved("stable"))

		Expect(rules).To(HaveLen(1))
		Expect(rules[0].Name).To(Equal(defaultRuleName))
	})

	It("copies a share of the default rule's requests to a mirror, with the environment's share", func() {
		shadow := componentBackend("shadow", "greeter-v2", 0)
		shadow.Mirror = &openchoreov1alpha1.EndpointMirror{Percent: 10}
		release := newRelease(testRelease, componentBackend("stable", "greeter", 100), shadow)

		rules := buildRules(newBinding("rules", testRelease), release, resolved("stable", "shadow"))
		Expect(rules).To(HaveLen(1))
		Expect(rules[0].Mirrors).To(ConsistOf(
			And(HaveField("Backend.Name", "shadow"), HaveField("Percent", int32(10)))))

		b := newBinding("rules", testRelease)
		b.Spec.BackendOverrides = []openchoreov1alpha1.EndpointBackendOverride{
			{Name: "shadow", Mirror: &openchoreov1alpha1.EndpointMirror{Percent: 100}},
		}
		rules = buildRules(b, release, resolved("stable", "shadow"))
		Expect(rules[0].Mirrors).To(ConsistOf(HaveField("Percent", int32(100))))

		b.Spec.BackendOverrides[0].Mirror.Percent = 0
		Expect(buildRules(b, release, resolved("stable", "shadow"))[0].Mirrors).To(BeEmpty(),
			"a mirror share of 0 stops copying")
	})

	It("ignores and reports a mirror override on a backend that is not a mirror", func() {
		// A mirror turned into a canary keeps its old mirror override.
		canary := componentBackend("canary", "greeter-v2", 0)
		canary.Match = &openchoreov1alpha1.EndpointMatch{
			Headers: []openchoreov1alpha1.EndpointHeaderMatch{{Name: "x-canary", Value: "true"}},
		}
		release := newRelease(testRelease, componentBackend("stable", "greeter", 100), canary)
		b := newBinding("rules", testRelease)
		b.Spec.BackendOverrides = []openchoreov1alpha1.EndpointBackendOverride{
			{Name: "canary", Mirror: &openchoreov1alpha1.EndpointMirror{Percent: 50}},
		}
		Expect(ignoredOverrides(release, b)).To(ContainSubstring("no mirror"))
		rules := buildRules(b, release, resolved("stable", "canary"))
		Expect(rules[len(rules)-1].Mirrors).To(BeEmpty(), "the stale mirror share is ignored")
	})
})
