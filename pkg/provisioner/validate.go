package provisioner

import (
	"fmt"
	"strings"
)

// Provider preflight.
//
// A provider knows things about the host it provisions from that no template
// can express and no generic code can guess: whether the hypervisor answers,
// whether the base image is there, whether the host has the memory to spare.
// Without somewhere to say them, those failures surface from inside
// `tofu apply` with a message about the wrong layer - or, worse, not at all.
//
// The shape is deliberately the same as RegisterTemplate's: a map, a Register
// call, one init() per provider. Providers that register nothing behave exactly
// as before, so this is additive for aws, hetzner, ovh and scaleway.
//
// Why this exists: the local platform was crash-tested on a clean machine on
// 2026-11-06/07. It produced 23 findings, 6 of them blocking, and **not one was
// inside the platform** - every one was in getting a machine to exist. None of
// the platform's own 13 acceptance checks could have seen any of them, because
// all 13 presuppose a machine that already runs.

// Validator reports why this host cannot provision, or nil if it can.
// It must not change anything.
type Validator func(config ProviderConfig) error

var providerValidators = map[string]Validator{}

// RegisterValidator registers a preflight check for a provider. Called from
// each template_<provider>.go's init(); registering none is legal.
func RegisterValidator(provider string, fn Validator) {
	providerValidators[provider] = fn
}

// Validate runs the provider's preflight, if it has one. A provider with no
// validator returns nil, which is the behaviour every provider had before.
//
// Errors are returned joined rather than one at a time: a host missing three
// things should say so once, not over three runs.
func Validate(config ProviderConfig) error {
	fn, ok := providerValidators[config.Provider]
	if !ok {
		return nil
	}
	if err := fn(config); err != nil {
		return fmt.Errorf("cannot provision with provider %q on this host:\n%w", config.Provider, err)
	}
	return nil
}

// JoinProblems renders a validator's findings as one error, or nil if there are
// none. Exported because every validator wants it and none should reimplement
// the formatting.
func JoinProblems(problems []string) error {
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("  - %s", strings.Join(problems, "\n  - "))
}
