package provisioner

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The defect these cover, and why it survived: the template hardcoded
// qemu:///session while libvirtURI() read infrastructure.zone, so the two
// halves of the convention never met. A platform naming a remote hypervisor
// was planned against the operator's own session and died on
//
//	failed to dial libvirt: dial unix /run/user/1000/libvirt/libvirt-sock:
//	connect: no such file or directory
//
// Neither the resource-type allowlist nor `tofu validate` can see it: the HCL
// is valid either way, and only a real plan against a real host disagrees.
// So the assertion has to be on the rendered text.

func TestLibvirtURIReachesTheRenderedHCL(t *testing.T) {
	for name, tc := range map[string]struct {
		zone string
		want string
	}{
		"remote over ssh": {
			zone: "qemu+ssh://skilld@203.0.113.9/session",
			want: `default     = "qemu+ssh://skilld@203.0.113.9/session"`,
		},
		"system on the same host": {
			zone: "qemu:///system",
			want: `default     = "qemu:///system"`,
		},
		"empty falls back to the rootless session": {
			zone: "",
			want: `default     = "qemu:///session"`,
		},
		"a cloud zone is not a URI and must not become one": {
			zone: "fr-par-2",
			want: `default     = "qemu:///session"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := renderOnly("libvirt", ProviderConfig{
				EnvName: "t",
				Zone:    tc.zone,
				Pools:   []PoolSpec{{Name: "node", Machine: "8c-24576m-128g", Count: 1}},
			})
			require.NoError(t, err)
			assert.Contains(t, out, tc.want)
		})
	}
}

// A pool's `machine` carries the size for libvirt, there being no catalogue to
// look an instance type up in. The template used to split it by hand and
// `index $spec 1` PANICKED the renderer on anything that was not
// <n>c-<n>m-<n>g - which TestRenderedTemplatesAreBalanced found with its bare
// shape, Machine: "m". It renders zeros now; validateLibvirt is what rejects a
// malformed value, naming the expected form.
func TestLibvirtMachineReachesTheRenderedHCL(t *testing.T) {
	out, err := renderOnly("libvirt", ProviderConfig{
		EnvName: "t",
		Pools:   []PoolSpec{{Name: "node", Machine: "8c-24576m-128g", Count: 1}},
	})
	require.NoError(t, err)
	assert.Contains(t, out, "vcpu        = 8")
	assert.Contains(t, out, "memory      = 24576")
	assert.Contains(t, out, "capacity      = 128")

	for _, bad := range []string{"", "m", "8c-24576m", "8-24576-128", "big"} {
		out, err := renderOnly("libvirt", ProviderConfig{
			EnvName: "t",
			Pools:   []PoolSpec{{Name: "node", Machine: bad, Count: 1}},
		})
		require.NoError(t, err, "machine %q must render rather than panic", bad)
		assert.Contains(t, out, "vcpu        = 0", "machine %q should render zeros", bad)
	}
}

// cloudinit_disk lost its pool argument in v0.9.9 and keeps only name,
// meta_data, user_data and network_config. Assigning a pool is what tofu
// validate rejected as "Unsupported argument"; this keeps it from coming back
// without needing the provider downloaded.
func TestLibvirtCloudinitDiskTakesNoPool(t *testing.T) {
	out, err := renderOnly("libvirt", ProviderConfig{
		EnvName: "t",
		Pools:   []PoolSpec{{Name: "node", Machine: "8c-24576m-128g", Count: 1}},
	})
	require.NoError(t, err)

	block := out[strings.Index(out, `resource "libvirt_cloudinit_disk"`):]
	block = block[:strings.Index(block, "\n}\n")]
	assert.NotContains(t, block, "pool =",
		"cloudinit_disk has no pool argument in v0.9.9")
}

// os.boot_devices is an Attributes List whose element has a required dev, not
// a list of strings. boot_devices = ["hd"] was rejected as "Incorrect
// attribute value type".
func TestLibvirtBootDevicesAreObjects(t *testing.T) {
	out, err := renderOnly("libvirt", ProviderConfig{
		EnvName: "t",
		Pools:   []PoolSpec{{Name: "node", Machine: "8c-24576m-128g", Count: 1}},
	})
	require.NoError(t, err)
	assert.Contains(t, out, `boot_devices = [{ dev = "hd" }]`)
	// No NotContains on the list-of-strings form: the template names it in a
	// comment on purpose, so that a grep for the broken spelling lands on the
	// explanation rather than on nothing.
}

// The four findings that only a real `tofu apply` against a real libvirt
// could produce - the HCL is valid without any of them, so neither the
// resource-type allowlist nor `tofu validate` says a word:
//
//   - no target.format makes the volume RAW, and a raw volume cannot have a
//     backing store: "backing storage not supported for raw volumes"
//   - libvirt_domain.id is the RUNTIME domain id, null while shut off, so
//     server_id rendered as tonumber(null) and adoption had nothing to read
//   - without running the domain is defined and never started, while the
//     apply reports success
//   - a cloudinit_disk's id is the checksum of its content, not a path:
//     "Cannot access storage file '14ac7ca895413d6d'"
//
// Measured 2026-12-10 on a Dedibox over qemu+ssh, provider v0.9.9.
func TestLibvirtApplyTimeFindingsStayFixed(t *testing.T) {
	out, err := renderOnly("libvirt", ProviderConfig{
		EnvName: "t",
		Pools:   []PoolSpec{{Name: "node", Machine: "8c-24576m-128g", Count: 1}},
	})
	require.NoError(t, err)

	// qcow2 on the volume AND on its backing store.
	assert.Equal(t, 2, strings.Count(out, `type = "qcow2"`),
		"both the volume target and its backing store must declare qcow2")

	assert.Contains(t, out, "running     = true", "a domain nobody starts is not a node")
	assert.Contains(t, out, "autostart   = true", "and it must come back after a host reboot")

	assert.Contains(t, out, "server_id   = libvirt_domain.t_node_0.uuid")
	assert.NotContains(t, out, "server_id   = libvirt_domain.t_node_0.id")

	// Disks are attached by path on both resources.
	assert.Contains(t, out, "file = libvirt_volume.t_node_0.path")
	assert.Contains(t, out, "file = libvirt_cloudinit_disk.t_node_0.path")
	assert.NotContains(t, out, "file = libvirt_cloudinit_disk.t_node_0.id")
}
