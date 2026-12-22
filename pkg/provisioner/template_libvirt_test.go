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

// The ignition resource takes a name and content and nothing else in v0.9.9 -
// no pool, exactly as cloudinit_disk had none. Assigning one is what tofu
// validate rejected as "Unsupported argument"; this keeps it from coming back
// without needing the provider downloaded.
//
// And cloud-init must stay gone: a Plasma node runs Flatcar, which reads only
// Ignition, so a NoCloud seed would boot a guest with no key and say nothing.
func TestLibvirtIgnitionTakesNoPool(t *testing.T) {
	out, err := renderOnly("libvirt", ProviderConfig{
		EnvName: "t",
		Pools:   []PoolSpec{{Name: "node", Machine: "8c-24576m-128g", Count: 1}},
	})
	require.NoError(t, err)

	// The RESOURCES, not the word: the comments still name both to record why
	// they went, and an assertion that cannot tell a declaration from an
	// explanation fails on its own documentation.
	assert.NotContains(t, out, `resource "libvirt_cloudinit_disk"`,
		"Flatcar carries no cloud-init, so nothing here may render a NoCloud seed")
	assert.Contains(t, out, `version = "3.4.0"`,
		"the Ignition spec version Flatcar stable consumes")
	assert.Contains(t, out, `name = "opt/org.flatcar-linux/config"`,
		"the fw_cfg key Flatcar reads its Ignition from")

	block := out[strings.Index(out, `resource "libvirt_ignition"`):]
	block = block[:strings.Index(block, "\n}\n")]
	assert.NotContains(t, block, "pool =",
		"the ignition resource has no pool argument in v0.9.9")
}

// Flatcar ships no Python and has no package manager to add one, and every
// Ansible module is Python: without an interpreter the first play dies at
// platform.builders.state, a custom module that runs ON the node. So the
// Ignition has to bring one, and it has to land where the platform looks -
// ansible_python_interpreter resolves to python_binaries ~ "/python", and
// python_binaries is /opt/bin.
//
// The pin is the same one foundation/services/os_flatcar/defaults/main.yaml
// carries for the metal path. This test is what notices if only one of the two
// ever moves.
func TestLibvirtIgnitionBringsAPython(t *testing.T) {
	out, err := renderOnly("libvirt", ProviderConfig{
		EnvName: "t",
		Pools:   []PoolSpec{{Name: "node", Machine: "8c-24576m-128g", Count: 1}},
	})
	require.NoError(t, err)

	assert.Contains(t, out, "PYPY_RELEASE=7.3.9")
	assert.Contains(t, out,
		"PYPY_DOWNLOAD_CHECKSUM=46818cb3d74b96b34787548343d266e2562b531ddbaf330383ba930ff1930ed5",
		"an unverified download is not a bootstrap")
	assert.Contains(t, out, "PYTHON_BIN=/opt/bin",
		"where ansible_python_interpreter looks")
	assert.Contains(t, out, `path      = "/opt/bootstrap-python"`)
	assert.Contains(t, out, `ExecStart=/opt/bootstrap-python`)

	// Ignition writes files and declares units; it runs no commands. The unit
	// is what runs this, and it needs the network to be up first.
	assert.Contains(t, out, "After=network-online.target")
	assert.Contains(t, out, "ConditionPathExists=!/opt/bin/python",
		"a reboot must not re-download it")
	assert.Contains(t, out, `name     = "plasma-python.service"`)
	assert.Contains(t, out, "enabled  = true",
		"a unit nobody enables never runs")

	// No backtick anywhere in the script: the template lives in a Go raw string
	// literal, which a backtick terminates. This cost one build.
	block := out[strings.Index(out, "python_bootstrap = "):]
	block = block[:strings.Index(block, "EOT")]
	assert.NotContains(t, block, "\x60", "a backtick would close the Go raw literal")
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

	// qcow2 on the volume, on its backing store, AND on the domain's disk
	// driver. The third is separate: the first two govern how the volume is
	// created, the third how qemu opens it. Without it libvirt wrote
	// <driver name='qemu' type='raw'/> over a qcow2 and the guest never
	// booted, with no error anywhere.
	assert.Equal(t, 3, strings.Count(out, `type = "qcow2"`),
		"the volume, its backing store and the domain's disk driver each declare qcow2")
	assert.Contains(t, out, `driver = { name = "qemu", type = "qcow2" }`)
	// The configuration is no longer a disk at all: fw_cfg replaces the vdb
	// seed, so the domain carries ONE disk and a raw driver has nothing left
	// to describe.
	assert.NotContains(t, out, `driver   = { name = "qemu", type = "raw" }`,
		"the seed is not a disk any more, so nothing declares a raw driver")

	assert.Contains(t, out, "running     = true", "a domain nobody starts is not a node")
	assert.Contains(t, out, "autostart   = true", "and it must come back after a host reboot")

	assert.Contains(t, out, "server_id   = libvirt_domain.t_node_0.uuid")
	assert.NotContains(t, out, "server_id   = libvirt_domain.t_node_0.id")

	// The disk is attached by path, and the configuration reaches the guest
	// through fw_cfg pointing at the UPLOADED volume - never at the ignition
	// resource itself, whose path is local to whoever runs tofu and invisible
	// to a remote hypervisor.
	assert.Contains(t, out, "file = libvirt_volume.t_node_0.path")
	// NOT through qemu_commandline. A file named only there is outside the
	// private mount namespace libvirt starts qemu in, so the domain fails with
	//   can't load ...: Failed to open file: Permission denied
	// even at 0644 on a host running neither SELinux nor AppArmor. Measured
	// 2026-12-21 on the Dedibox, twice - once at 0600 and once at 0644.
	// The ASSIGNMENT, not the word: the comment above it names
	// qemu_commandline to record why that route went.
	assert.NotContains(t, out, "qemu_commandline = {",
		"libvirt must know the configuration, so it goes through sysinfo")
	assert.Contains(t, out, "sys_info = [",
		"libvirt must know the file, so it reaches qemu through sysinfo")
	assert.Contains(t, out, "file = libvirt_volume.t_node_0_seed.path",
		"the UPLOADED volume, whose path exists on the hypervisor")
	// And a FILE, not an inline value. libvirt renders an inline value as
	// "-fw_cfg name=...,string=<blob>" and qemu splits that blob on its
	// commas, of which JSON has many:
	//   Invalid parameter '"passwd":{"users":[{"name":"core"'
	// Measured 2026-12-21 on the Dedibox.
	assert.Contains(t, out, `value = ""`,
		"an inline value cannot carry JSON through qemu's option parser")
	assert.Contains(t, out, `url = "file://${libvirt_ignition.t_node_0.path}"`,
		"the configuration reaches a remote pool only by being uploaded")
	assert.Contains(t, out, `mode = "0644"`,
		"the storage API creates a volume root:root 0600, and qemu is not root")
}

// The shape the architecture asks for: a named interface, a declared MAC, a
// declared address, a console log, and no storage pool of our own. Each of
// those replaces something the laptop-shaped template did that cannot work
// against a hypervisor that is not this machine.
func TestLibvirtRemoteShape(t *testing.T) {
	cfg := ProviderConfig{
		EnvName:   "t",
		Pool:      "plasma",
		Interface: "br0",
		Pools: []PoolSpec{{
			Name: "node", Machine: "8c-24576m-128g", Count: 1,
			MAC: "52:54:00:ab:cd:ef", IP: "203.0.113.42",
		}},
	}
	out, err := renderOnly("libvirt", cfg)
	require.NoError(t, err)

	assert.Contains(t, out, `default     = "plasma"`, "the pool is named, not created")
	assert.NotContains(t, out, `resource "libvirt_pool"`,
		"a pool belongs to the host and orphans itself when rendered here")

	assert.Contains(t, out, "source = { bridge = { bridge = var.node_interface } }")
	assert.Contains(t, out, `default     = "br0"`, "the kind prefix must not reach the device name")
	assert.Contains(t, out, `mac    = { address = "52:54:00:ab:cd:ef" }`)
	assert.Contains(t, out, `public_ip   = "203.0.113.42"`)
	assert.Contains(t, out, `private_mac = "52:54:00:ab:cd:ef"`)
	assert.Contains(t, out, "-console.log")

	// passt and its loopback forwards are gone for good. Asserted on the HCL
	// construct, not on the word: the template names passt in a comment
	// explaining why it left, and an assertion on the word would fail on its
	// own explanation.
	assert.NotContains(t, out, `backend = { type = "passt" }`)
	assert.NotContains(t, out, "port_forward")
	assert.NotContains(t, out, `public_ip   = "127.0.0.1"`)

	// With nothing declared it still renders, on user-mode networking.
	bare, err := renderOnly("libvirt", ProviderConfig{
		EnvName: "t",
		Pools:   []PoolSpec{{Name: "node", Machine: "8c-24576m-128g", Count: 1}},
	})
	require.NoError(t, err)
	assert.Contains(t, bare, "source = { user = {} }")
	assert.Contains(t, bare, `public_ip   = ""`)
}

// A bridge and a libvirt network are attached by different XML, so the
// platform says which it means. A libvirt network is the route that needs no
// change to the host's own interface at all: libvirt builds virbr0 out of
// nothing, enslaving no physical card, so the host's address, route and lease
// are untouched - which is what makes it safe to do over the very link one is
// connected through.
func TestLibvirtInterfaceKinds(t *testing.T) {
	for name, tc := range map[string]struct {
		declared string
		wantName string
		wantSrc  string
	}{
		"a libvirt network": {
			declared: "network:default",
			wantName: `default     = "default"`,
			wantSrc:  "source = { network = { network = var.node_interface } }",
		},
		"a bridge, spelled out": {
			declared: "bridge:br0",
			wantName: `default     = "br0"`,
			wantSrc:  "source = { bridge = { bridge = var.node_interface } }",
		},
		"a bare name is a bridge, as it was before": {
			declared: "br0",
			wantName: `default     = "br0"`,
			wantSrc:  "source = { bridge = { bridge = var.node_interface } }",
		},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := renderOnly("libvirt", ProviderConfig{
				EnvName:   "t",
				Interface: tc.declared,
				Pools:     []PoolSpec{{Name: "node", Machine: "8c-24576m-128g", Count: 1}},
			})
			require.NoError(t, err)
			assert.Contains(t, out, tc.wantName)
			assert.Contains(t, out, tc.wantSrc)
		})
	}
}

// The import block, and the defect its absence is: the engine wipes
// terraform.tfstate before every run, so an existing node is known to tofu
// only through an `import {}`. aws, hetzner, ovh and elastic_metal all emit
// one; libvirt emitted none, so a second `node:provision` on a libvirt
// platform planned a CREATION for a domain that was already running.
//
// Keyed on provider_metadata.server_id, which for libvirt is the domain's
// uuid - read-only in dmacvicar/libvirt, hence the only field adoption can
// rely on.
func TestLibvirtImportsExistingDomains(t *testing.T) {
	out, err := renderOnly("libvirt", ProviderConfig{
		EnvName:   "vm",
		Pool:      "plasma",
		Interface: "network:default",
		Pools: []PoolSpec{{
			Name: "node", Machine: "8c-24576m-128g", Count: 2,
			MAC: "52:54:00:ab:cd:ef", IP: "192.168.122.10",
		}},
		ExistingNodes: []ExistingNode{
			{Pool: "node", Index: 0, ImportID: "44444444-4444-4444-4444-444444444444", Hostname: "vm-node-001"},
			{Pool: "node", Index: 1, ImportID: "55555555-5555-5555-5555-555555555555", Hostname: "vm-node-002"},
		},
	})
	require.NoError(t, err)

	assert.Equal(t, 2, strings.Count(out, "\nimport {"),
		"one import block per existing node, no more")
	assert.Contains(t, out, "to = libvirt_domain.vm_node_0")
	assert.Contains(t, out, `id = "44444444-4444-4444-4444-444444444444"`)
	assert.Contains(t, out, "to = libvirt_domain.vm_node_1")
	assert.Contains(t, out, `id = "55555555-5555-5555-5555-555555555555"`)

	// The address the import targets must be an address the template actually
	// declares, or tofu answers "Configuration for import target does not
	// exist". That is the whole failure mode of a hand-written import block.
	assert.Contains(t, out, `resource "libvirt_domain" "vm_node_0"`)
	assert.Contains(t, out, `resource "libvirt_domain" "vm_node_1"`)

	// The uuid is what adoption reads back, so the two halves agree.
	assert.Contains(t, out, "server_id   = libvirt_domain.vm_node_0.uuid")
}

// A hyphenated env or pool name reaches the import block through the same
// `replace "-" "_"` the resource address uses, or the two drift and the import
// names an address that does not exist.
func TestLibvirtImportAddressMatchesHyphenatedNames(t *testing.T) {
	out, err := renderOnly("libvirt", ProviderConfig{
		EnvName: "local-platform",
		Pools:   []PoolSpec{{Name: "worker-pool", Machine: "4c-6144m-40g", Count: 1}},
		ExistingNodes: []ExistingNode{
			{Pool: "worker-pool", Index: 0, ImportID: "66666666-6666-6666-6666-666666666666"},
		},
	})
	require.NoError(t, err)
	assert.Contains(t, out, "to = libvirt_domain.local_platform_worker_pool_0")
	assert.Contains(t, out, `resource "libvirt_domain" "local_platform_worker_pool_0"`)
}

// A first provision has no node file and so no ExistingNodes: nothing may be
// imported, or tofu refuses the run outright on an id it cannot read.
func TestLibvirtFirstProvisionEmitsNoImport(t *testing.T) {
	out, err := renderOnly("libvirt", ProviderConfig{
		EnvName: "vm",
		Pools:   []PoolSpec{{Name: "node", Machine: "8c-24576m-128g", Count: 1}},
	})
	require.NoError(t, err)
	assert.NotContains(t, out, "\nimport {",
		"a greenfield provision must emit no import block")
	assert.Contains(t, out, `resource "libvirt_domain" "vm_node_0"`)
}

// The two volumes are adopted too, and their import id is NOT the domain's
// kind of id. Established from dmacvicar/libvirt v0.9.9's own source:
// VolumeResource.ImportState passes the id to path.Root("id") AND
// path.Root("key"), and Read() resolves it with StorageVolLookupByKey, so the
// id is the volume's KEY. For a dir pool the key is the file's absolute path -
// measured on this workstation's qemu:///system, where vol-key and vol-path
// both answer /var/lib/libvirt/images/local-node-001.qcow2.
//
// The directory comes from platform.yaml's `region`, the same overload `zone`
// already carries the connection URI, and reaches the template as
// ProviderConfig.Region. It is a variable of its own rather than folded into
// pool_name: a pool's NAME and its TARGET DIRECTORY are different facts and
// both are needed - the name to create a volume, the path to adopt one.
func TestLibvirtImportsExistingVolumes(t *testing.T) {
	out, err := renderOnly("libvirt", ProviderConfig{
		EnvName:   "vm",
		Region:    "/data/plasma/libvirt",
		Pool:      "plasma",
		Interface: "network:default",
		Pools: []PoolSpec{{
			Name: "node", Machine: "8c-24576m-128g", Count: 2,
			MAC: "52:54:00:ab:cd:ef", IP: "192.168.122.10",
		}},
		ExistingNodes: []ExistingNode{
			{Pool: "node", Index: 0, ImportID: "44444444-4444-4444-4444-444444444444", Hostname: "vm-node-001"},
			{Pool: "node", Index: 1, ImportID: "55555555-5555-5555-5555-555555555555", Hostname: "vm-node-002"},
		},
	})
	require.NoError(t, err)

	// The pool's directory is declared once, as its own variable, beside the
	// name rather than instead of it.
	assert.Contains(t, out, `variable "pool_path"`)
	assert.Contains(t, out, `default     = "/data/plasma/libvirt"`)
	assert.Contains(t, out, `variable "pool_name"`)
	assert.Contains(t, out, `default     = "plasma"`)

	// Two resources adopted per node, not three: the configuration is inline
	// in sysinfo now, so there is no second volume to adopt.
	assert.Equal(t, 6, strings.Count(out, "\nimport {"),
		"domain plus two volumes for each of the two nodes")

	for _, want := range []string{
		"to = libvirt_volume.vm_node_0\n  id = \"${var.pool_path}/vm-node-001.qcow2\"",
		"to = libvirt_volume.vm_node_0_seed\n  id = \"${var.pool_path}/vm-node-001-ignition.json\"",
		"to = libvirt_volume.vm_node_1\n  id = \"${var.pool_path}/vm-node-002.qcow2\"",
		"to = libvirt_volume.vm_node_1_seed\n  id = \"${var.pool_path}/vm-node-002-ignition.json\"",
	} {
		assert.Contains(t, out, want)
	}

	// Every import target must be an address the template declares, or tofu
	// answers "Configuration for import target does not exist".
	for _, decl := range []string{
		`resource "libvirt_volume" "vm_node_0"`,
		`resource "libvirt_volume" "vm_node_0_seed"`,
		`resource "libvirt_volume" "vm_node_1"`,
		`resource "libvirt_volume" "vm_node_1_seed"`,
	} {
		assert.Contains(t, out, decl)
	}

	// libvirt_ignition has NO importable identity in v0.9.9 - its
	// resource asserts only resource.Resource, never ResourceWithImportState -
	// so an import block aimed at it would be refused outright.
	assert.NotContains(t, out, "to = libvirt_ignition.")
}

// An adopted volume must never be reconciled, and that is forced rather than
// chosen: VolumeResource.Update() only ever returns "Storage volumes cannot be
// updated. All changes require replacement.", so any difference on a volume is
// a destroy of the running node's disk. The provider's own acceptance test has
// to ignore capacity_unit, type and four more on import because they do not
// round-trip, so a freshly adopted volume differs on fields nobody touched.
func TestLibvirtVolumesAreDescribedNotReconciled(t *testing.T) {
	out, err := renderOnly("libvirt", ProviderConfig{
		EnvName: "vm",
		Region:  "/data/plasma/libvirt",
		Pools:   []PoolSpec{{Name: "node", Machine: "8c-24576m-128g", Count: 1}},
	})
	require.NoError(t, err)
	assert.Equal(t, 2, strings.Count(out, "ignore_changes = all"),
		"the disk and the configuration each freeze, and nothing else does")

	// The domain is NOT frozen: growing a node is a legitimate redefine and
	// reconciling it in place is the whole point of re-provisioning.
	domain := out[strings.Index(out, `resource "libvirt_domain"`):]
	assert.NotContains(t, domain, "ignore_changes",
		"a domain is reconciled, only its volumes are described")
}

// With no region there is no directory, so no volume key can be built. The
// domain is still adopted - its id needs nothing but the uuid - and nothing is
// emitted for the volumes rather than a key of "/vm-node-001.qcow2", which
// would match no volume and only fail at apply.
func TestLibvirtNoRegionImportsTheDomainAlone(t *testing.T) {
	out, err := renderOnly("libvirt", ProviderConfig{
		EnvName: "vm",
		Pools:   []PoolSpec{{Name: "node", Machine: "8c-24576m-128g", Count: 1}},
		ExistingNodes: []ExistingNode{
			{Pool: "node", Index: 0, ImportID: "44444444-4444-4444-4444-444444444444", Hostname: "vm-node-001"},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(out, "\nimport {"))
	assert.Contains(t, out, "to = libvirt_domain.vm_node_0")
	assert.NotContains(t, out, "to = libvirt_volume.")
	assert.Contains(t, out, `default     = ""`, "pool_path renders empty rather than absent")
}

// A trailing slash on the region would make the key ".../images//x.qcow2",
// which matches no volume - libvirt stores the key as a clean absolute path.
// Trimmed where the default is rendered, so the import ids below cannot carry
// it however the platform spells the directory.
func TestLibvirtPoolPathIsNormalised(t *testing.T) {
	for _, declared := range []string{"/data/plasma/libvirt/", "/data/plasma/libvirt//", " /data/plasma/libvirt "} {
		out, err := renderOnly("libvirt", ProviderConfig{
			EnvName: "vm",
			Region:  declared,
			Pools:   []PoolSpec{{Name: "node", Machine: "8c-24576m-128g", Count: 1}},
		})
		require.NoError(t, err)
		assert.Contains(t, out, `default     = "/data/plasma/libvirt"`,
			"region %q must normalise", declared)
	}
}

// The volume files are named after the DOMAIN, and a node file's hostname is
// that name. The generated form is only the fallback, for a node file that has
// not been through plasmactl-node: ExistingNode.Index is positional by sorted
// server id, so with more than one node in a pool it need not agree with the
// -001/-002 order, and the hostname is the fact that does.
func TestLibvirtVolumeImportPrefersTheHostname(t *testing.T) {
	withHost, err := renderOnly("libvirt", ProviderConfig{
		EnvName: "vm",
		Region:  "/data/plasma/libvirt",
		Pools:   []PoolSpec{{Name: "node", Machine: "8c-24576m-128g", Count: 1}},
		ExistingNodes: []ExistingNode{
			{Pool: "node", Index: 0, ImportID: "4444", Hostname: "renamed-by-hand"},
		},
	})
	require.NoError(t, err)
	assert.Contains(t, withHost, `id = "${var.pool_path}/renamed-by-hand.qcow2"`)
	assert.Contains(t, withHost, `id = "${var.pool_path}/renamed-by-hand-ignition.json"`)

	noHost, err := renderOnly("libvirt", ProviderConfig{
		EnvName: "vm",
		Region:  "/data/plasma/libvirt",
		Pools:   []PoolSpec{{Name: "node", Machine: "8c-24576m-128g", Count: 1}},
		ExistingNodes: []ExistingNode{
			{Pool: "node", Index: 0, ImportID: "4444"},
		},
	})
	require.NoError(t, err)
	assert.Contains(t, noHost, `id = "${var.pool_path}/vm-node-001.qcow2"`,
		"the fallback is the name the template itself gives the resource")
}

// The node file must say WHICH hypervisor built the machine. Until 2026-12-22
// the libvirt template emitted zone = "" and region = "", while every other
// provider's template filled both - so nothing in a libvirt node file said
// where it lived, and the route to it was re-declared by hand in the domain,
// in six files. These two fields are that link.
func TestLibvirtNodeFileRecordsItsHypervisor(t *testing.T) {
	out, err := renderOnly("libvirt", ProviderConfig{
		EnvName: "t",
		Pools:   []PoolSpec{{Name: "node", Machine: "8c-24576m-128g", Count: 1}},
		Zone:    "qemu+ssh://skilld@198.51.100.7/system?keyfile=/home/someone/.secrets/id_ed25519",
		Region:  "/data/plasma/libvirt/",
	})
	require.NoError(t, err)

	// RESOLVED, and without the query. The credential path belongs to one
	// workstation; the node file is tracked by git and travels in a bundle.
	assert.Contains(t, out, `zone        = "qemu+ssh://skilld@198.51.100.7/system"`)
	// Scoped to the RECORDED line on purpose: the rendered HCL legitimately
	// carries the query in variable "libvirt_uri", which is the connection and
	// needs it. Asserting on the whole output would forbid that too - it did,
	// on the first run of this test.
	assert.NotContains(t, out,
		`zone        = "qemu+ssh://skilld@198.51.100.7/system?keyfile=`,
		"a node file must not publish one workstation's key path")

	// Trailing slash trimmed, like every other consumer of Region: the value
	// is joined with a filename to form a volume key.
	assert.Contains(t, out, `region      = "/data/plasma/libvirt"`)
}

// A zone that names no hypervisor still records what was actually used, so the
// node file does not lie. libvirtURI falls back to qemu:///session; the refusal
// to provision on an unnamed hypervisor belongs to the preflight, not here.
func TestLibvirtRecordedZoneIsTheResolvedOne(t *testing.T) {
	out, err := renderOnly("libvirt", ProviderConfig{
		EnvName: "t",
		Pools:   []PoolSpec{{Name: "node", Machine: "4c-8192m-64g", Count: 1}},
	})
	require.NoError(t, err)

	assert.Contains(t, out, `zone        = "qemu:///session"`,
		"the recorded zone is what was connected to, never the raw field")
}
