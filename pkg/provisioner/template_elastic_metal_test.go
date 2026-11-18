package provisioner

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The shape of a real platform: several pools, each with a different offer,
// and five machines already running. Modelled on example-prod, whose five
// nodes have five distinct zone sets — which is why every pool here holds
// exactly one machine.
func emShape() ProviderConfig {
	return ProviderConfig{
		EnvName:           "example-prod",
		Provider:          "scaleway_elastic_metal",
		Zone:              "fr-par-2",
		Region:            "fr-par",
		ProjectID:         "proj-1",
		SSHKeyID:          "key-1,key-2",
		Image:             "Ubuntu:22.04",
		ScalewayAccessKey: "AK",
		ScalewaySecretKey: "SK",
		Pools: []PoolSpec{
			{Name: "control", Zones: []string{"platform.foundation.cluster.control"}, Machine: "EM-B112X-SSD", Count: 3},
			{Name: "ingress", Zones: []string{"platform.foundation.network.ingress"}, Machine: "EM-A210R-SATA", Count: 1},
			{Name: "storage", Zones: []string{"platform.foundation.storage.kv"}, Machine: "EM-L105X-SATA", Count: 1},
		},
		ExistingNodes: []ExistingNode{
			{Pool: "control", Index: 0, ImportID: "aaaaaaaa-0000-0000-0000-000000000001", Hostname: "example-prod-control-001"},
			{Pool: "control", Index: 1, ImportID: "aaaaaaaa-0000-0000-0000-000000000002", Hostname: "example-prod-control-002"},
			{Pool: "control", Index: 2, ImportID: "aaaaaaaa-0000-0000-0000-000000000003", Hostname: "example-prod-control-003"},
			{Pool: "ingress", Index: 0, ImportID: "bbbbbbbb-0000-0000-0000-000000000001", Hostname: "example-prod-ingress-001"},
			{Pool: "storage", Index: 0, ImportID: "cccccccc-0000-0000-0000-000000000001", Hostname: "example-prod-storage-001"},
		},
	}
}

var (
	emImportRe    = regexp.MustCompile(`(?m)^import \{`)
	emServerRe    = regexp.MustCompile(`(?m)^resource "scaleway_baremetal_server" "([a-z0-9_]+)"`)
	emAdoptedRe   = regexp.MustCompile(`_existing_\d+"`)
	emFreshNameRe = regexp.MustCompile(`(?m)^\s+name\s+= "example-prod-`)
)

func renderEM(t *testing.T, cfg ProviderConfig) string {
	t.Helper()
	out, err := renderOnly("scaleway_elastic_metal", cfg)
	require.NoError(t, err)
	return out
}

// The whole point: adopting an existing platform plans no creations. This is
// the regression the Dedibox template got wrong — it rendered the OS install,
// the failover IP and the RPN group with no matching import, so a real plan
// came back with eleven creations on a live production platform.
func TestEM_Adoption_CreatesNothing(t *testing.T) {
	out := renderEM(t, emShape())

	imports := len(emImportRe.FindAllString(out, -1))
	assert.Equal(t, 5, imports, "one import per existing node")

	servers := emServerRe.FindAllStringSubmatch(out, -1)
	require.Len(t, servers, 5, "five server resources, all of them adopted")
	for _, s := range servers {
		assert.Contains(t, s[1], "_existing_",
			"resource %q is a fresh create on a platform that is fully adopted", s[1])
	}
	assert.NotRegexp(t, emFreshNameRe, out,
		"a fresh server block (which sets name =) was rendered for an adopted platform")
}

func TestEM_Adoption_FreezesWhatItAdopts(t *testing.T) {
	out := renderEM(t, emShape())

	// Count on the indented forms: the file's own comments mention both.
	assert.Equal(t, 5, strings.Count(out, "    ignore_changes = all"),
		"every adopted server must ignore all changes")
	assert.Equal(t, 5, strings.Count(out, "  reinstall_on_config_changes = false"),
		"every adopted server must refuse a reinstall")
}

// The provider wants "{zone}/{uuid}". A node file carries the bare UUID, so
// the template has to qualify it — and must not double-qualify one that is
// already written that way by hand.
func TestEM_Adoption_ImportIDIsZoneQualified(t *testing.T) {
	cfg := emShape()
	cfg.ExistingNodes = []ExistingNode{
		{Pool: "control", Index: 0, ImportID: "aaaaaaaa-0000-0000-0000-000000000001"},
		{Pool: "control", Index: 1, ImportID: "fr-par-2/aaaaaaaa-0000-0000-0000-000000000002"},
	}
	cfg.Pools = []PoolSpec{{Name: "control", Machine: "EM-B112X-SSD", Count: 2}}
	out := renderEM(t, cfg)

	assert.Contains(t, out, `id = "fr-par-2/aaaaaaaa-0000-0000-0000-000000000001"`)
	assert.Contains(t, out, `id = "fr-par-2/aaaaaaaa-0000-0000-0000-000000000002"`)
	assert.NotContains(t, out, "fr-par-2/fr-par-2/")
}

// Raising a pool's Count adds a machine. The adopted ones keep their
// addresses, so nothing is renumbered and nothing is replaced.
func TestEM_Adoption_AddOneNode(t *testing.T) {
	cfg := emShape()
	for i := range cfg.Pools {
		if cfg.Pools[i].Name == "control" {
			cfg.Pools[i].Count = 4
		}
	}
	out := renderEM(t, cfg)

	assert.Equal(t, 5, len(emImportRe.FindAllString(out, -1)),
		"the five running machines are still imported, not recreated")

	servers := emServerRe.FindAllStringSubmatch(out, -1)
	require.Len(t, servers, 6)
	var fresh []string
	for _, s := range servers {
		if !strings.Contains(s[1], "_existing_") {
			fresh = append(fresh, s[1])
		}
	}
	require.Len(t, fresh, 1, "exactly one new machine")
	assert.Equal(t, "example_prod_control_0", fresh[0])
	assert.Contains(t, out, `name        = "example-prod-control-004"`,
		"the new machine continues the numbering after the three adopted ones")
}

func TestEM_Greenfield_HasNoImports(t *testing.T) {
	cfg := emShape()
	cfg.ExistingNodes = nil
	out := renderEM(t, cfg)

	assert.Empty(t, emImportRe.FindAllString(out, -1), "greenfield imports nothing")
	assert.Empty(t, emAdoptedRe.FindAllString(out, -1), "greenfield has no adopted address space")
	assert.Len(t, emServerRe.FindAllStringSubmatch(out, -1), 5,
		"3 control + 1 ingress + 1 storage")
	assert.Contains(t, out, `tags        = ["plasma", "plasma:example-prod", "pool:control"]`,
		"fresh machines are tagged so a later run can recognise them")
}

// infrastructure.image takes either "Name:version" or an OS UUID. Both have
// to reach the right data source argument, because os is a required field and
// a wrong one is a reinstall.
func TestEM_ImageForms(t *testing.T) {
	cfg := emShape()
	cfg.ExistingNodes = nil
	cfg.Pools = []PoolSpec{{Name: "control", Machine: "EM-B112X-SSD", Count: 1}}

	cfg.Image = "Ubuntu:22.04"
	out := renderEM(t, cfg)
	assert.Contains(t, out, `name    = "Ubuntu"`)
	assert.Contains(t, out, `version = "22.04"`)
	assert.NotContains(t, out, "os_id")

	cfg.Image = "d859aa89-8b4a-4551-af42-ff7c0c27260a"
	out = renderEM(t, cfg)
	assert.Contains(t, out, `os_id = "d859aa89-8b4a-4551-af42-ff7c0c27260a"`)
	assert.NotContains(t, out, `name    = "d859aa89`)

	// No image at all: no OS data source, and the server block must not
	// reference one that was never rendered.
	cfg.Image = ""
	out = renderEM(t, cfg)
	assert.NotContains(t, out, "scaleway_baremetal_os")
}

func TestEM_SSHKeysBecomeAList(t *testing.T) {
	out := renderEM(t, emShape())
	assert.Contains(t, out, `default     = ["key-1", "key-2"]`)
}

// The private network is optional and platform-scoped: rendering a block for
// a network that does not exist would fail the plan for every pool at once.
func TestEM_PrivateNetworkIsOptional(t *testing.T) {
	cfg := emShape()
	cfg.ExistingNodes = nil
	out := renderEM(t, cfg)
	assert.NotContains(t, out, "private_network {")

	cfg.PrivateNetworkID = "pn-1234"
	out = renderEM(t, cfg)
	assert.Contains(t, out, "private_network {")
	assert.Contains(t, out, `id = "pn-1234"`)
}

func TestEM_OutputsCoverBothSets(t *testing.T) {
	cfg := emShape()
	for i := range cfg.Pools {
		if cfg.Pools[i].Name == "control" {
			cfg.Pools[i].Count = 4
		}
	}
	out := renderEM(t, cfg)

	// adopted keyed by import id, fresh keyed by generated hostname
	assert.Contains(t, out, `"aaaaaaaa-0000-0000-0000-000000000001" = {`)
	assert.Contains(t, out, `"example-prod-control-004" = {`)
	assert.Contains(t, out, `provider    = "scaleway_elastic_metal"`)
	// machine must be resolvable for an adopted node, which carries a pool
	// but not a machine
	assert.Contains(t, out, `machine     = "EM-B112X-SSD"`)
}
