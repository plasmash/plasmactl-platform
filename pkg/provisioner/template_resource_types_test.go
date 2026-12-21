package provisioner

import (
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// This is the test that was missing.
//
// template_scaleway.go rendered scaleway_dedibox_server, scaleway_dedibox_
// server_install, scaleway_dedibox_failover_ip, scaleway_dedibox_rpn_group and
// data.scaleway_dedibox_offer. None of those exist — not in scaleway/scaleway
// v2.92, not in 2.75, not in 2.60, not in 2.50 (the version the template
// required), and there is no separate dedibox provider in the registry. The
// HCL could never be planned, let alone applied.
//
// Five unit tests asserted on that template and all five passed, because they
// asserted on strings in the rendered output: import blocks, address names,
// ignore_changes. Not one of them asked whether the resource types were real.
// A template is not a string; it is a contract with a provider.
//
// So: every resource and data type a registered template renders must appear
// below, and every entry below was checked against its provider's own docs
// tree rather than remembered. Adding a type here is a deliberate act that
// requires looking it up.
// A type can legitimately be both: OVH publishes docs/resources/
// dedicated_server.md and docs/data-sources/dedicated_server.md, and the OVH
// template uses both. So the value is the set of block kinds that provider
// actually publishes for the type.
var verifiedResourceTypes = map[string][]string{
	// github.com/ovh/terraform-provider-ovh — docs/resources, docs/data-sources
	"ovh_dedicated_server":                 {"resource", "data"},
	"ovh_vrack_dedicated_server_interface": {"resource"},
	"ovh_me":                               {"data"},
	// github.com/hetznercloud/terraform-provider-hcloud
	"hcloud_server":  {"resource"},
	"hcloud_ssh_key": {"resource", "data"},
	// github.com/hashicorp/terraform-provider-aws — website/docs/{r,d}
	"aws_instance": {"resource"},
	"aws_key_pair": {"resource", "data"},
	// github.com/scaleway/terraform-provider-scaleway — docs/{resources,data-sources}
	// Elastic Metal. Scaleway's OTHER bare-metal product, Dedibox, has no
	// Terraform resources at all and is served by the SDK engine instead.
	"scaleway_baremetal_server": {"resource"},
	"scaleway_baremetal_offer":  {"data"},
	"scaleway_baremetal_os":     {"data"},
	// github.com/dmacvicar/terraform-provider-libvirt — docs/resources, listed
	// at v0.9.9, the current release and the template's version floor:
	// cloudinit_disk, combustion, domain, ignition, network, pool, volume -
	// confirmed against `tofu providers schema -json` on 2026-12-21, which is
	// the provider itself rather than its docs.
	//
	// ignition joined the list that day, when the template moved from
	// cloud-init to Ignition: a Plasma node runs Flatcar, and Flatcar reads no
	// cloud-init at all. cloudinit_disk stays entered because it is still a
	// real type in this provider - the template simply no longer renders it,
	// which TestLibvirtIgnitionTakesNoPool is what asserts.
	"libvirt_domain":         {"resource"},
	"libvirt_volume":         {"resource"},
	"libvirt_ignition":       {"resource"},
	"libvirt_cloudinit_disk": {"resource"},
	"libvirt_pool":           {"resource"},
}

// fictionalTypes must never reappear in any template. Keeping the list
// explicit means the mistake has a name, and a grep for it lands here.
var fictionalTypes = []string{
	"scaleway_dedibox_server",
	"scaleway_dedibox_server_install",
	"scaleway_dedibox_failover_ip",
	"scaleway_dedibox_rpn_group",
	"scaleway_dedibox_offer",
}

var blockTypeRe = regexp.MustCompile(`(?m)^\s*(resource|data)\s+"([a-z0-9_]+)"`)

// declaredTypes extracts the (block, type) pairs a template declares. It reads
// the template source rather than a rendered instance, so a type that only
// appears under a conditional branch is still covered.
func declaredTypes(tmpl string) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, m := range blockTypeRe.FindAllStringSubmatch(tmpl, -1) {
		block, typ := m[1], m[2]
		if out[typ] == nil {
			out[typ] = map[string]bool{}
		}
		out[typ][block] = true
	}
	return out
}

func TestRegisteredTemplatesUseRealResourceTypes(t *testing.T) {
	require.NotEmpty(t, providerTemplates, "no templates registered")

	providers := make([]string, 0, len(providerTemplates))
	for p := range providerTemplates {
		providers = append(providers, p)
	}
	sort.Strings(providers)

	for _, provider := range providers {
		t.Run(provider, func(t *testing.T) {
			types := declaredTypes(providerTemplates[provider])
			require.NotEmpty(t, types,
				"template for %q declares no resources at all", provider)

			for typ, blocks := range types {
				allowed, known := verifiedResourceTypes[typ]
				if !assert.True(t, known,
					"template %q declares %q, which is not in verifiedResourceTypes.\n"+
						"Either it does not exist in the provider (this is exactly how\n"+
						"scaleway_dedibox_server shipped), or you must look it up in the\n"+
						"provider's docs and add it to the list.", provider, typ) {
					continue
				}
				for block := range blocks {
					assert.Contains(t, allowed, block,
						"template %q uses %q in a %q block, but the provider publishes it only as %v",
						provider, typ, block, allowed)
				}
			}
		})
	}
}

func TestNoTemplateResurrectsFictionalTypes(t *testing.T) {
	for provider, tmpl := range providerTemplates {
		for _, bad := range fictionalTypes {
			assert.NotContains(t, tmpl, bad,
				"template %q references %q, which does not exist in any version of "+
					"the Scaleway provider. Dedibox goes through the SDK engine "+
					"(dedibox.go), Elastic Metal through scaleway_baremetal_*.",
				provider, bad)
		}
	}
}

// Dedibox must not have a Terraform template, whatever it is called: having
// one is what let a plan be attempted against resources that do not exist.
func TestDediboxHasNoTerraformTemplate(t *testing.T) {
	for _, name := range []string{"scaleway", "scaleway_dedibox"} {
		_, ok := providerTemplates[name]
		assert.False(t, ok,
			"provider %q must have no HCL template: it is served by the Dedibox "+
				"SDK engine. EngineKindFor(%q) = %q", name, name, EngineKindFor(name))
	}
}

// TestRenderedTemplatesAreBalanced is a cheap structural check on the HCL that
// does not need tofu: braces must balance in every rendered template. It
// catches a conditional branch that opens a block it never closes — the kind
// of damage that only shows up when a rarely-taken branch is taken.
func TestRenderedTemplatesAreBalanced(t *testing.T) {
	shapes := map[string]ProviderConfig{
		"greenfield": {
			EnvName:  "t",
			Zone:     "fr-par-2",
			Region:   "DC5",
			Pools:    []PoolSpec{{Name: "control", Zones: []string{"z"}, Machine: "EM-A210R-SATA", Count: 3}},
			SSHKeyID: "key-1",
			Image:    "Ubuntu:22.04",
		},
		"adoption": {
			EnvName: "t",
			Zone:    "fr-par-2",
			Pools:   []PoolSpec{{Name: "control", Zones: []string{"z"}, Machine: "EM-A210R-SATA", Count: 2}},
			ExistingNodes: []ExistingNode{
				{Pool: "control", Index: 0, ImportID: "11111111-1111-1111-1111-111111111111", Hostname: "a"},
				{Pool: "control", Index: 1, ImportID: "fr-par-2/22222222-2222-2222-2222-222222222222", Hostname: "b"},
			},
		},
		"bare": {
			EnvName: "t",
			Pools:   []PoolSpec{{Name: "p", Machine: "m", Count: 1}},
		},
	}

	for provider := range providerTemplates {
		for shape, cfg := range shapes {
			cfg.Provider = provider
			out, err := renderOnly(provider, cfg)
			require.NoError(t, err, "%s/%s failed to render", provider, shape)
			assert.Equal(t, strings.Count(out, "{"), strings.Count(out, "}"),
				"%s/%s: unbalanced braces in rendered HCL", provider, shape)
			assert.NotContains(t, out, "<no value>",
				"%s/%s: template referenced a missing field", provider, shape)
		}
	}
}
