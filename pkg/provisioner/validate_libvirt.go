package provisioner

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

func init() {
	RegisterValidator("libvirt", validateLibvirt)
}

// hostMemoryReserveMiB is left to the host no matter what the pools ask for.
// A machine provisioned down to the last megabyte takes its host with it.
const hostMemoryReserveMiB = 2048

// forwardedPorts are the host ports the libvirt template forwards into the
// first node. They are the template's defaults; a platform that overrides them
// through tfvars will have this check look at the wrong ones, which is worth
// fixing the day overriding them becomes a thing anyone does.
var forwardedPorts = []int{2222, 8080, 8443, 443}

// validateLibvirt reports every reason this host cannot provision, at once.
// It changes nothing.
func validateLibvirt(config ProviderConfig) error {
	var problems []string

	// 1. The tools. Two of these went missing on a clean machine and neither
	// failure named itself: without passt the domain has no network backend and
	// libvirt reports only "Child process ... unexpected exit status 1"; without
	// genisoimage there is no cloud-init seed, so the guest boots with no key in
	// it and the single symptom is a machine nobody can log into.
	for _, t := range []struct{ cmd, pkg string }{
		{"virsh", "libvirt-client"},
		{"qemu-img", "qemu-img"},
		{"qemu-system-x86_64", "qemu-system-x86"},
		{"passt", "passt"},
	} {
		if _, err := exec.LookPath(t.cmd); err != nil {
			problems = append(problems, fmt.Sprintf("%s is not installed (package %s)", t.cmd, t.pkg))
		}
	}

	// 2. /dev/kvm, or the guest runs under emulation and nothing finishes.
	if f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0); err != nil {
		problems = append(problems, "/dev/kvm is not readable and writable - check virtualisation in firmware, and the kvm group")
	} else {
		_ = f.Close()
	}

	// 3. libvirt itself answers. The session daemon is socket-activated, so it
	// is normal for it not to be running; connecting is what starts it, and that
	// is exactly what this asks.
	if _, err := exec.LookPath("virsh"); err == nil {
		cmd := exec.Command("virsh", "-c", libvirtURI(config), "version")
		cmd.Env = append(os.Environ(), "LC_ALL=C")
		if out, err := cmd.CombinedOutput(); err != nil {
			problems = append(problems, fmt.Sprintf("libvirt does not answer on %s: %s",
				libvirtURI(config), firstLine(string(out))))
		}
	}

	// 4. A base image to build overlays on. Not "a disk or a base image": a
	// provisioner always creates, so unlike booting a delivered platform it
	// genuinely needs the backing file.
	if config.Image == "" {
		problems = append(problems, "no base image configured - set infrastructure.image in platform.yaml")
	} else if st, err := os.Stat(config.Image); err != nil || st.IsDir() {
		problems = append(problems, fmt.Sprintf("base image is not a readable file: %s", config.Image))
	}

	// 5. The key cloud-init installs. Without it the machine comes up and
	// nothing can reach it, which is the hardest of these to diagnose after the
	// fact because libvirt is perfectly happy.
	if strings.TrimSpace(config.SSHKeyID) == "" {
		problems = append(problems, "no ssh key configured - set infrastructure.ssh_key_id in platform.yaml to the PUBLIC key cloud-init should install")
	}

	// 6. Memory and cpus, summed over every pool, against what the host has.
	wantMem, wantCPU := 0, 0
	for _, pool := range config.Pools {
		spec, err := parseLibvirtMachine(pool.Machine)
		if err != nil {
			problems = append(problems, fmt.Sprintf("pool %q: %s", pool.Name, err))
			continue
		}
		wantMem += spec.MemMiB * pool.Count
		wantCPU += spec.VCPU * pool.Count
	}
	if avail, err := availableMemoryMiB(); err != nil {
		problems = append(problems, fmt.Sprintf("cannot read available memory: %s", err))
	} else if wantMem > 0 && wantMem > avail-hostMemoryReserveMiB {
		problems = append(problems, fmt.Sprintf(
			"the pools want %d MiB and only %d MiB is available, keeping a %d MiB reserve for the host",
			wantMem, avail, hostMemoryReserveMiB))
	}
	if wantCPU > runtime.NumCPU() {
		problems = append(problems, fmt.Sprintf("the pools want %d vcpus and this host has %d", wantCPU, runtime.NumCPU()))
	}

	// 7. The forwarded ports. A bound one makes passt exit 1 and the domain
	// refuse to start, with the reason buried in a libvirt child-process
	// message - so it has to be said in words first.
	for _, p := range forwardedPorts {
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err != nil {
			problems = append(problems, fmt.Sprintf("host port %d is already in use, and the machine forwards it", p))
			continue
		}
		_ = l.Close()
	}

	return JoinProblems(problems)
}

// libvirtMachineSpec is what a pool's `machine` string carries for libvirt.
// PoolSpec.Machine is provider-specific by contract, and libvirt has no
// catalogue of instance types to name, so it carries the size itself.
type libvirtMachineSpec struct {
	VCPU    int
	MemMiB  int
	DiskGiB int
}

// parseLibvirtMachine reads "4c-6144m-40g" - vcpus, MiB of memory, GiB of disk.
func parseLibvirtMachine(s string) (libvirtMachineSpec, error) {
	parts := strings.Split(s, "-")
	if len(parts) != 3 {
		return libvirtMachineSpec{}, fmt.Errorf("machine %q is not <vcpu>c-<memory>m-<disk>g, e.g. 4c-6144m-40g", s)
	}
	var out libvirtMachineSpec
	for i, f := range []struct {
		suffix string
		dst    *int
	}{
		{"c", &out.VCPU},
		{"m", &out.MemMiB},
		{"g", &out.DiskGiB},
	} {
		v := strings.TrimSuffix(parts[i], f.suffix)
		if v == parts[i] {
			return libvirtMachineSpec{}, fmt.Errorf("machine %q: field %d should end in %q", s, i+1, f.suffix)
		}
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return libvirtMachineSpec{}, fmt.Errorf("machine %q: field %d is not a positive number", s, i+1)
		}
		*f.dst = n
	}
	return out, nil
}

// libvirtURI is the connection the template will use. qemu:///session is the
// default because a local machine built rootless can be removed without
// touching the host it ran on. A remote hypervisor must be qemu+ssh://.../
// system: the session daemon is AUTOSPAWNED by libvirt's own client, so its
// socket does not exist between uses and nothing remote can forward to it.
func libvirtURI(config ProviderConfig) string {
	if u := strings.TrimSpace(config.Zone); strings.HasPrefix(u, "qemu") {
		return u
	}
	return "qemu:///session"
}

// libvirtNIC is what a platform's `interface` carries: a device, and the kind
// of thing that device is. A bridge and a libvirt network are attached by
// different XML, and a template cannot ask the hypervisor which it was given.
type libvirtNIC struct {
	Kind string // "bridge" or "network"
	Name string // the device or network name; empty means user-mode
}

// parseLibvirtInterface reads "bridge:br0", "network:default", or a bare name,
// which means a bridge - the spelling that predates this and the only one a
// platform had before networks were attachable.
func parseLibvirtInterface(s string) libvirtNIC {
	s = strings.TrimSpace(s)
	if s == "" {
		return libvirtNIC{}
	}
	if kind, name, found := strings.Cut(s, ":"); found {
		switch kind {
		case "bridge", "network":
			return libvirtNIC{Kind: kind, Name: strings.TrimSpace(name)}
		}
		// Not a kind we know: treat the whole string as a bridge name rather
		// than silently dropping half of it.
		return libvirtNIC{Kind: "bridge", Name: s}
	}
	return libvirtNIC{Kind: "bridge", Name: s}
}

// availableMemoryMiB reads MemAvailable, which is the kernel's own estimate of
// what can be handed out without swapping - not MemFree, which on a machine
// with a warm page cache reads as almost nothing.
func availableMemoryMiB() (int, error) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 && fields[0] == "MemAvailable:" {
			kb, err := strconv.Atoi(fields[1])
			if err != nil {
				return 0, err
			}
			return kb / 1024, nil
		}
	}
	return 0, fmt.Errorf("MemAvailable not found in /proc/meminfo")
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(s)
}
