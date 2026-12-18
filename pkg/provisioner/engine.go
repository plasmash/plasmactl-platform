package provisioner

import (
	"context"
	"fmt"
)

// Engine is the provisioning port. Two implementations exist:
//
//   - tofuEngine wraps Manager and drives OpenTofu against a registered HCL
//     template. Used by every provider that has a real Terraform provider:
//     ovh, hetzner, aws, elastic_metal.
//
//   - dediboxEngine talks to the Scaleway Dedibox API through the official Go
//     SDK and uses no Terraform at all. Used by Dedibox, because the Scaleway
//     Terraform provider has no Dedibox resources — see dedibox.go.
//
// The two share ProviderConfig, PlanSummary and ServerOutput, so the calling
// action does not branch on provider.
type Engine interface {
	// Prepare makes the engine ready to plan: for Terraform that is
	// clean-state + render + init, for the API engine it is reading the
	// account and resolving offers. It must not create or modify anything.
	Prepare(ctx context.Context, cfg ProviderConfig) error

	// Plan returns what Apply would do. Prepare must have been called.
	Plan(ctx context.Context) (*PlanSummary, error)

	// PlanText is the operator-facing rendering of the same plan. Best-effort
	// UX: callers log a warning and continue if it fails. PlanSummary is the
	// load-bearing call for safety decisions.
	PlanText(ctx context.Context) (string, error)

	// Apply enacts the plan. Spends money.
	Apply(ctx context.Context) error

	// Outputs reports the resulting servers, for node file generation.
	Outputs(ctx context.Context) ([]ServerOutput, error)

	// WorkDir is where an operator can inspect what the engine produced.
	// The API engine has no artefacts and returns "".
	WorkDir() string

	// Close releases transient state. Safe to call more than once; callers
	// should `defer` it immediately after construction.
	Close() error
}

// EngineKind names the two provisioning mechanisms, for messages and tests.
type EngineKind string

const (
	EngineTofu    EngineKind = "opentofu"
	EngineDedibox EngineKind = "dedibox-api"
)

// providerEngines records which mechanism serves which metal_provider value.
//
// Scaleway sells two bare-metal products that share no mechanism, so each name
// carries its vendor: "scaleway_dedibox" is served by the Scaleway SDK, because
// the Terraform provider has no Dedibox resources at all, and
// "scaleway_elastic_metal" by Terraform's scaleway_baremetal_* resources.
//
// Bare "scaleway" is kept as a deprecated spelling of scaleway_dedibox: every
// platform built with plasmactl v1 declares `metal_provider: scaleway` and
// every machine behind that value is a Dedibox, so changing what it means
// would break them.
var providerEngines = map[string]EngineKind{
	"scaleway_dedibox":       EngineDedibox,
	"scaleway_elastic_metal": EngineTofu,
	"scaleway":               EngineDedibox, // deprecated spelling of scaleway_dedibox
	"ovh":                    EngineTofu,
	"hetzner":                EngineTofu,
	"aws":                    EngineTofu,
	// libvirt is a hypervisor rather than a vendor: the machine is a domain on
	// a host we already have, reached locally or over qemu+ssh://. Listed even
	// though EngineKindFor already defaults to Tofu, so this table reads as the
	// set of known providers rather than a partial one.
	"libvirt": EngineTofu,
}

// EngineKindFor reports the mechanism for a metal_provider value. Unknown
// providers default to OpenTofu, which fails loudly in GenerateHCL with
// "no HCL template registered for provider" rather than silently.
func EngineKindFor(provider string) EngineKind {
	if k, ok := providerEngines[provider]; ok {
		return k
	}
	return EngineTofu
}

// NewEngine builds the engine for cfg.Provider.
//
// dryRun is passed through for parity with NewManager but neither engine acts
// on it: refusing to apply is the caller's decision, taken in the action after
// it has seen the plan (see plasmactl-node actions/provision). Both engines
// treat Apply as "do it".
func NewEngine(envName string, cfg ProviderConfig, dryRun, autoApprove bool) (Engine, error) {
	switch EngineKindFor(cfg.Provider) {
	case EngineDedibox:
		return newDediboxEngine(cfg)
	default:
		m, err := NewManager(envName, dryRun, autoApprove)
		if err != nil {
			return nil, err
		}
		return &tofuEngine{m: m}, nil
	}
}

// tofuEngine adapts Manager to Engine. Manager keeps its own API unchanged so
// existing callers (node:destroy, node:join) are unaffected.
type tofuEngine struct {
	m        *Manager
	prepared bool
}

func (e *tofuEngine) Prepare(ctx context.Context, cfg ProviderConfig) error {
	// Import blocks in the rendered HCL are the sole source of truth for
	// existing resources, so any state left by a previous run must go first.
	if err := e.m.CleanState(); err != nil {
		return fmt.Errorf("clean provisioning state: %w", err)
	}
	if err := e.m.GenerateHCL(cfg); err != nil {
		return err
	}
	if err := e.m.Init(ctx); err != nil {
		return fmt.Errorf("provisioner init failed: %w", err)
	}
	e.prepared = true
	return nil
}

func (e *tofuEngine) Plan(ctx context.Context) (*PlanSummary, error) {
	if !e.prepared {
		return nil, fmt.Errorf("provisioner: Prepare must be called before Plan")
	}
	if _, err := e.m.Plan(ctx); err != nil {
		return nil, err
	}
	return e.m.PlanSummary(ctx)
}

func (e *tofuEngine) PlanText(ctx context.Context) (string, error) {
	return e.m.PlanText(ctx)
}

func (e *tofuEngine) Apply(ctx context.Context) error {
	return e.m.Apply(ctx)
}

func (e *tofuEngine) Outputs(ctx context.Context) ([]ServerOutput, error) {
	return e.m.GetOutputs(ctx)
}

func (e *tofuEngine) WorkDir() string { return e.m.GetWorkDir() }

func (e *tofuEngine) Close() error { return e.m.Close() }
