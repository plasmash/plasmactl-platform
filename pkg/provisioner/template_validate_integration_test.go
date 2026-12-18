//go:build tofu_integration

package provisioner

// Stage 0 bis of the test plan: render every registered template and ask
// OpenTofu itself whether it is valid.
//
// This is the test that settles the question the resource-type allowlist can
// only approximate. The allowlist says "this type is in the provider's docs";
// `tofu validate` says "the provider's own schema accepts this configuration,
// including every argument name and type". It is what would have reported
//
//	Invalid resource type: The provider scaleway/scaleway does not support
//	resource type "scaleway_dedibox_server"
//
// five times over, the first time anyone ran it.
//
// Behind a build tag because it needs the network: `tofu init` downloads the
// provider (~150 MB the first time). It needs no credentials and touches no
// account — `validate` never calls an API, and `-backend=false` keeps init
// from wanting state.
//
//	TMPDIR=$HOME/.cache/plasma-local/tmp \
//	  go test -tags tofu_integration ./pkg/provisioner/ -run TestTofuValidate -v
//
// TF_PLUGIN_CACHE_DIR is set below so repeat runs do not re-download.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/opentofu/tofudl"
	pkgtofu "github.com/plasmash/plasmactl-platform/pkg/tofu"
	"github.com/stretchr/testify/require"
)

// resolveTofu finds or fetches the pinned OpenTofu, mirroring the plugin's
// three tiers so the test uses exactly the binary plasmactl would.
func resolveTofu(t *testing.T) string {
	t.Helper()
	if p, err := exec.LookPath("tofu"); err == nil {
		return p
	}
	cacheDir, err := os.UserCacheDir()
	require.NoError(t, err)
	dir := filepath.Join(cacheDir, "plasmactl", "tofu", pkgtofu.DefaultVersion)
	name := "tofu"
	if runtime.GOOS == "windows" {
		name = "tofu.exe"
	}
	binPath := filepath.Join(dir, name)
	if _, err := os.Stat(binPath); err == nil {
		return binPath
	}

	t.Logf("downloading OpenTofu %s", pkgtofu.DefaultVersion)
	dl, err := tofudl.New()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	bin, err := dl.Download(ctx, tofudl.DownloadOptVersion(tofudl.Version(pkgtofu.DefaultVersion)))
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(binPath, bin, 0o755))
	return binPath
}

func pluginCacheDir(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	// Not the host's /tmp: it is tmpfs, and a provider is 150 MB of RAM the
	// machine has better uses for.
	dir := filepath.Join(home, ".cache", "plasma-local", "tofu-plugins")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	return dir
}

func runTofu(t *testing.T, bin, dir string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"TF_PLUGIN_CACHE_DIR="+pluginCacheDir(t),
		"TF_IN_AUTOMATION=1",
		"CHECKPOINT_DISABLE=1",
	)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// validateShapes are the configurations each template is validated in. The
// adoption shape matters most: an `import {}` block with a resource that
// declares the wrong arguments is exactly the kind of error that only shows
// up on the platform you were trying not to break.
func validateShapes() map[string]ProviderConfig {
	return map[string]ProviderConfig{
		"greenfield": {
			EnvName:           "vtest",
			Zone:              "fr-par-2",
			Region:            "fr-par",
			ProjectID:         "11111111-1111-1111-1111-111111111111",
			Image:             "Ubuntu:22.04",
			SSHKeyID:          "22222222-2222-2222-2222-222222222222",
			ScalewayAccessKey: "SCWXXXXXXXXXXXXXXXXX",
			ScalewaySecretKey: "33333333-3333-3333-3333-333333333333",
			OVHClientID:       "cid",
			OVHClientSecret:   "csec",
			OVHEndpoint:       "ovh-eu",
			APIToken:          "tok",
			Pools: []PoolSpec{
				{Name: "control", Zones: []string{"z"}, Machine: "EM-A210R-SATA", Count: 2},
			},
		},
		// A hypervisor's shape: a named interface, a declared MAC and
		// address, a storage pool the host already has. Only libvirt reads
		// these; the other providers render exactly as in "greenfield", so
		// the cost of the extra shape is one more validate per provider and
		// the gain is that the bridge-and-network branch is checked by the
		// provider's own schema rather than by a string comparison.
		"hypervisor": {
			EnvName:   "vtest",
			Zone:      "qemu+ssh://operator@203.0.113.9/system",
			Region:    "fr-par",
			ProjectID: "11111111-1111-1111-1111-111111111111",
			// Ubuntu:22.04 like the other shapes, NOT a qcow2 path: libvirt
			// treats Image as an opaque string, but elastic_metal feeds it to
			// scaleway_baremetal_os, which answered "invalid UUID:
			// /srv/images/base.qcow2". A shared shape has to render for every
			// registered template, not just the one it was written for.
			Image:     "Ubuntu:22.04",
			SSHKeyID:  "22222222-2222-2222-2222-222222222222",
			Pool:      "plasma",
			Interface: "network:default",
			// The other providers' credentials, so their own templates still
			// render their two-field branch.
			ScalewayAccessKey: "SCWXXXXXXXXXXXXXXXXX",
			ScalewaySecretKey: "33333333-3333-3333-3333-333333333333",
			OVHClientID:       "cid",
			OVHClientSecret:   "csec",
			OVHEndpoint:       "ovh-eu",
			APIToken:          "tok",
			Pools: []PoolSpec{
				{
					Name: "node", Zones: []string{"z"}, Machine: "8c-24576m-128g", Count: 1,
					MAC: "52:54:00:ab:cd:ef", IP: "203.0.113.42",
				},
			},
		},
		"adoption": {
			EnvName:           "vtest",
			Zone:              "fr-par-2",
			Region:            "fr-par",
			ProjectID:         "11111111-1111-1111-1111-111111111111",
			Image:             "Ubuntu:22.04",
			SSHKeyID:          "22222222-2222-2222-2222-222222222222",
			ScalewayAccessKey: "SCWXXXXXXXXXXXXXXXXX",
			ScalewaySecretKey: "33333333-3333-3333-3333-333333333333",
			OVHClientID:       "cid",
			OVHClientSecret:   "csec",
			OVHEndpoint:       "ovh-eu",
			APIToken:          "tok",
			Pools: []PoolSpec{
				{Name: "control", Zones: []string{"z"}, Machine: "EM-A210R-SATA", Count: 3},
			},
			ExistingNodes: []ExistingNode{
				{Pool: "control", Index: 0, ImportID: "44444444-4444-4444-4444-444444444444", Hostname: "vtest-control-001"},
				{Pool: "control", Index: 1, ImportID: "55555555-5555-5555-5555-555555555555", Hostname: "vtest-control-002"},
			},
		},
		// A hypervisor being RE-provisioned, which "adoption" above cannot
		// stand in for: libvirt's volume import ids are built from the pool's
		// target directory, and `region` there is "fr-par" rather than a path,
		// so the branch that matters would render a key no volume can have.
		// Here region is a real directory, so the three import blocks per node
		// - the domain by uuid, the disk and the seed by their keys - are what
		// the provider's own schema is asked to accept.
		"hypervisor adoption": {
			EnvName:           "vtest",
			Zone:              "qemu+ssh://operator@203.0.113.9/system",
			Region:            "/data/plasma/libvirt",
			ProjectID:         "11111111-1111-1111-1111-111111111111",
			Image:             "Ubuntu:22.04",
			SSHKeyID:          "22222222-2222-2222-2222-222222222222",
			Pool:              "plasma",
			Interface:         "network:default",
			ScalewayAccessKey: "SCWXXXXXXXXXXXXXXXXX",
			ScalewaySecretKey: "33333333-3333-3333-3333-333333333333",
			OVHClientID:       "cid",
			OVHClientSecret:   "csec",
			OVHEndpoint:       "ovh-eu",
			APIToken:          "tok",
			Pools: []PoolSpec{
				{
					Name: "node", Zones: []string{"z"}, Machine: "8c-24576m-128g", Count: 2,
					MAC: "52:54:00:ab:cd:ef", IP: "203.0.113.42",
				},
			},
			ExistingNodes: []ExistingNode{
				{Pool: "node", Index: 0, ImportID: "44444444-4444-4444-4444-444444444444", Hostname: "vtest-node-001"},
				{Pool: "node", Index: 1, ImportID: "55555555-5555-5555-5555-555555555555", Hostname: "vtest-node-002"},
			},
		},
	}
}

func TestTofuValidate(t *testing.T) {
	bin := resolveTofu(t)
	t.Logf("tofu: %s", bin)

	for provider := range providerTemplates {
		for shape, cfg := range validateShapes() {
			t.Run(provider+"/"+shape, func(t *testing.T) {
				cfg.Provider = provider
				hcl, err := renderOnly(provider, cfg)
				require.NoError(t, err)

				dir := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(dir, "main.tf"), []byte(hcl), 0o644))

				out, err := runTofu(t, bin, dir, "init", "-backend=false", "-input=false", "-no-color")
				require.NoError(t, err, "tofu init failed:\n%s", out)

				out, err = runTofu(t, bin, dir, "validate", "-no-color")
				require.NoError(t, err, "tofu validate failed:\n%s\n\n--- rendered HCL ---\n%s", out, hcl)
				t.Log(out)
			})
		}
	}
}
