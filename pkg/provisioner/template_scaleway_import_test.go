package provisioner

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// renderSCWCustom renders the scaleway template without forcing Pools, so a
// test can describe an already-built platform. renderSCW overrides Pools, which
// is what makes it unusable for adoption cases.
func renderSCWCustom(t *testing.T, cfg ProviderConfig) string {
	t.Helper()
	cfg.Provider = "scaleway"
	out, err := renderOnly("scaleway", cfg)
	require.NoError(t, err)
	return out
}

// exampleProdShape is a real plasmactl v1 platform being adopted: five Dedibox
// servers that already exist and are running. The server ids were recovered
// from their v1 hostnames (<env>-<serverid>-<role>) and the hostnames are the
// ones a human chose years ago - note that two of them say "bastion" and "node"
// while sitting in the control pool, which is exactly why a hostname is not a
// schema and the pool must come from the zones.
func exampleProdShape() ProviderConfig {
	return ProviderConfig{
		EnvName:           "example-prod",
		ScalewayAccessKey: "AK",
		ScalewaySecretKey: "SK",
		ProjectID:         "project-uuid",
		Zone:              "fr-par-2",
		Image:             "debian12_64",
		ImportOnly:        true,
		Pools: []PoolSpec{
			{Name: "control", Zones: []string{"foundation"}, Machine: "EM-A410R-NVME", Count: 5},
		},
		ExistingNodes: []ExistingNode{
			{Pool: "control", Index: 0, ImportID: "1234567", Hostname: "example-prod-1234567-control"},
			{Pool: "control", Index: 1, ImportID: "1234568", Hostname: "example-prod-1234568-bastion"},
			{Pool: "control", Index: 2, ImportID: "1234569", Hostname: "example-prod-1234569-control"},
			{Pool: "control", Index: 3, ImportID: "1234570", Hostname: "example-prod-1234570-node"},
			{Pool: "control", Index: 4, ImportID: "1234571", Hostname: "example-prod-1234571-control"},
		},
	}
}

func countResource(hcl, kind string) int {
	return len(regexp.MustCompile(`(?m)^resource "` + kind + `" `).FindAllString(hcl, -1))
}

// TestScalewayTemplate_Adoption_CreatesNothing is the one that matters.
//
// Adopting an already-built platform must describe it and change nothing. Every
// resource rendered without a matching import is a resource Terraform plans to
// CREATE, and on a live Dedibox that means reinstalling its OS, ordering more
// failover IPs, or building a second private network.
//
// Before the adopted-resource pattern was ported from template_ovh.go, this
// shape rendered 5 imports against 16 resources - eleven creations on a running
// production platform.
func TestScalewayTemplate_Adoption_CreatesNothing(t *testing.T) {
	out := renderSCWCustom(t, exampleProdShape())

	imports := strings.Count(out, "\nimport {")
	servers := countResource(out, "scaleway_dedibox_server")
	installs := countResource(out, "scaleway_dedibox_server_install")
	failovers := countResource(out, "scaleway_dedibox_failover_ip")
	rpn := countResource(out, "scaleway_dedibox_rpn_group")

	t.Logf("imports=%d  server=%d  server_install=%d  failover_ip=%d  rpn_group=%d",
		imports, servers, installs, failovers, rpn)

	assert.Equal(t, 5, imports, "one import per existing node")
	assert.Equal(t, 5, servers, "every server is matched by an import")
	assert.Equal(t, 0, installs, "adopting must never reinstall the OS")
	assert.Equal(t, 0, failovers, "adopting must never order failover IPs")
	assert.Equal(t, 0, rpn, "the RPN group already exists and carries no importable id")

	assert.Equal(t, servers, imports, "no resource without a matching import")
}

// TestScalewayTemplate_Adoption_FreezesWhatItAdopts covers the two guards that
// make an adopted resource safe to have in state at all.
func TestScalewayTemplate_Adoption_FreezesWhatItAdopts(t *testing.T) {
	out := renderSCWCustom(t, exampleProdShape())

	// A separate address space, so raising a pool's Count adds a machine
	// instead of renumbering the ones already running.
	assert.Contains(t, out, "scaleway_dedibox_server.example_prod_control_existing_0")
	assert.NotContains(t, out, "to = scaleway_dedibox_server.example_prod_control_0",
		"an adopted server must not share an address with a freshly created one")

	// The offer, the hostname and everything else are whatever the running
	// machine already is; adoption describes reality, it does not reconcile it.
	assert.Equal(t, 5, strings.Count(out, "\n    ignore_changes = all"),
		"the indented form: the template's own comment mentions it too")

	// Only the server is ever imported.
	assert.Equal(t, 5, strings.Count(out, "to = scaleway_dedibox_server."))
	assert.NotContains(t, out, "to = scaleway_dedibox_server_install.")
	assert.NotContains(t, out, "to = scaleway_dedibox_failover_ip.")
	assert.NotContains(t, out, "to = scaleway_dedibox_rpn_group.")
}

// TestScalewayTemplate_Adoption_KeepsTheV1Hostnames: a v1 platform's names were
// chosen by hand and are what the node files, the inventory and every operator
// already use. The output must carry them through rather than invent positional
// ones, which on an adopted machine would be a rename.
func TestScalewayTemplate_Adoption_KeepsTheV1Hostnames(t *testing.T) {
	out := renderSCWCustom(t, exampleProdShape())

	for _, h := range []string{
		"example-prod-1234567-control",
		"example-prod-1234568-bastion",
		"example-prod-1234570-node",
	} {
		assert.Contains(t, out, `"`+h+`" = {`, "adopted node keyed by its real name")
		assert.Contains(t, out, `hostname    = "`+h+`"`)
	}
	assert.NotContains(t, out, `"example-prod-control-001"`,
		"no positional name is generated for an adopted machine")
}

// TestScalewayTemplate_Adoption_AddOneNode is the other half of the ask: adding
// a node to a platform that is already built. Count goes from 5 to 6, so
// exactly one server is created - with its OS install and its failover IP - and
// the five adopted ones are untouched.
func TestScalewayTemplate_Adoption_AddOneNode(t *testing.T) {
	cfg := exampleProdShape()
	cfg.ImportOnly = false // not an adoption run: we are adding capacity
	cfg.Pools[0].Count = 6

	out := renderSCWCustom(t, cfg)

	assert.Equal(t, 5, strings.Count(out, "\nimport {"), "the five existing are still adopted")
	assert.Equal(t, 6, countResource(out, "scaleway_dedibox_server"), "five adopted + one fresh")
	assert.Equal(t, 1, countResource(out, "scaleway_dedibox_server_install"), "only the new node is installed")
	assert.Equal(t, 1, countResource(out, "scaleway_dedibox_failover_ip"), "only the new node gets an IP")

	// The fresh one is numbered from zero in its own space, and the adopted
	// ones keep theirs.
	assert.Contains(t, out, `resource "scaleway_dedibox_server" "example_prod_control_0"`)
	assert.Contains(t, out, `resource "scaleway_dedibox_server" "example_prod_control_existing_4"`)

	// Still no second RPN group: the platform already has one.
	assert.Equal(t, 0, countResource(out, "scaleway_dedibox_rpn_group"))
}

// TestScalewayTemplate_Greenfield_Unchanged: a platform with no existing nodes
// must render exactly what it rendered before any of this - every resource, and
// the RPN group that ties them together.
func TestScalewayTemplate_Greenfield_Unchanged(t *testing.T) {
	out := renderSCWCustom(t, ProviderConfig{
		EnvName:           "fresh-plat",
		ScalewayAccessKey: "AK",
		ScalewaySecretKey: "SK",
		ProjectID:         "project-uuid",
		Zone:              "fr-par-2",
		Image:             "debian12_64",
		Pools: []PoolSpec{
			{Name: "control", Zones: []string{"foundation"}, Machine: "EM-A410R-NVME", Count: 3},
		},
	})

	assert.Equal(t, 0, strings.Count(out, "\nimport {"))
	assert.Equal(t, 3, countResource(out, "scaleway_dedibox_server"))
	assert.Equal(t, 3, countResource(out, "scaleway_dedibox_server_install"))
	assert.Equal(t, 3, countResource(out, "scaleway_dedibox_failover_ip"))
	assert.Equal(t, 1, countResource(out, "scaleway_dedibox_rpn_group"))
	assert.NotContains(t, out, `"fresh_plat_control_existing_`,
		"no adopted address space; the template's comment names it, the HCL does not")
	assert.NotContains(t, out, "\n    ignore_changes",
		"no lifecycle guard on a greenfield platform")
}
