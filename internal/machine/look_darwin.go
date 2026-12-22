package machine

import (
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/nodememory"
)

// mach is the calls libSystem says what the processors and the memory are
// doing by. They are looked up and never linked against, since the release is
// built without cgo, as internal/procgroup's is.
type mach struct {
	// host is this machine's port, asked for once: each asking takes another
	// reference to it.
	host uint32
	// page is the bytes in a page the memory's figures count.
	page uint64

	statistics func(host uint32, flavor int32, info unsafe.Pointer, count *uint32) int32
}

// machHost looks them up once.
var machHost = sync.OnceValues(func() (*mach, error) {
	m := &mach{}
	var self func() uint32
	var pageSize func(host uint32, page *uint64) int32
	for name, call := range map[string]any{"mach_host_self": &self, "host_page_size": &pageSize,
		"host_statistics64": &m.statistics} {
		at, err := purego.Dlsym(purego.RTLD_DEFAULT, name)
		if err != nil {
			return nil, fmt.Errorf("machine: this macOS has no %s: %w", name, err)
		}
		purego.RegisterFunc(call, at)
	}
	m.host = self()
	if code := pageSize(m.host, &m.page); code != 0 || m.page == 0 {
		return nil, fmt.Errorf("machine: host_page_size answered %d", code)
	}
	return m, nil
})

// What host_statistics64 is asked for (<mach/host_info.h>): HOST_CPU_LOAD_INFO
// and HOST_VM_INFO64.
const (
	cpuLoadInfo = 3
	vmInfo64    = 4
)

// ask fills info, a C structure of whole 32-bit words, with flavor's figures,
// all of them or none: a macOS that fills fewer lays them out otherwise.
func ask[T any](m *mach, flavor int32, info *T) error {
	want := uint32(unsafe.Sizeof(*info) / unsafe.Sizeof(uint32(0)))
	words := want
	if code := m.statistics(m.host, flavor, unsafe.Pointer(info), &words); code != 0 || words != want {
		return fmt.Errorf("machine: host_statistics64 answered %d and %d words for figure %d, want 0 and %d",
			code, words, flavor, want)
	}
	return nil
}

// vmStatistics is <mach/vm_statistics.h>'s vm_statistics64, the figures
// nothing here reads left unnamed. Every one is a count of pages.
type vmStatistics struct {
	_          [3]uint32 // free, active, inactive
	wired      uint32
	_          [9]uint64 // faults, and pages moved for them
	purgeable  uint32
	_          uint32    // speculative
	_          [4]uint64 // compressions and swaps
	compressor uint32
	_          [2]uint32 // throttled, external
	internal   uint32
	_          uint64 // what the compressor holds, before it was compressed
}

// darwin reads the machine from what macOS answers.
type darwin struct {
	volumes *volumes

	// raw is the processors' ticks as last answered, 32 bits each and so
	// begun again every few weeks, and ticks the same counted on past that.
	raw   [4]uint32
	ticks cpuTicks
}

func newLook() func([]Dir) (look, error) {
	return (&darwin{volumes: newVolumes(StatVolume)}).look
}

// look reads every figure, each apart, and the volumes first, as the Linux reader
// does. A disk's traffic, the network and pressure are not measured here: macOS
// says the first two only through a framework (IOKit) or a table of every
// address, and counts no waiting at all.
func (d *darwin) look(dirs []Dir) (look, error) {
	l := look{}
	read, volumesErr := d.volumes.read(dirs)
	for _, v := range byVolume(dirs, read, func(st VolumeStat) (mount, disk string) { return st.Mount, "" }) {
		l.stands.Volumes = append(l.stands.Volumes, v.Volume)
	}
	host, err := machHost()
	errs := []error{volumesErr, err}
	l.stands.CPU = &CPU{Cores: float64(runtime.NumCPU())}
	if host != nil {
		errs = append(errs, d.cpu(host, &l), d.memory(host, &l))
	}
	load, err := loadAverage()
	l.stands.CPU.LoadAverage = load
	errs = append(errs, err, system(&l.stands.System))
	return l, errors.Join(errs...)
}

// cpu reads where the processors' time went.
func (d *darwin) cpu(host *mach, l *look) error {
	var now [4]uint32 // user, system, idle, nice
	if err := ask(host, cpuLoadInfo, &now); err != nil {
		return err
	}
	var more [4]uint64
	for i := range now {
		more[i] = uint64(now[i] - d.raw[i])
	}
	d.raw = now
	d.ticks.busy += more[0] + more[1] + more[3]
	d.ticks.idle += more[2]
	ticks := d.ticks
	l.ticks = &ticks
	return nil
}

// memory reads the machine's memory: used as Activity Monitor counts it, which
// is what processes hold and cannot be dropped, what the kernel does, and what
// is compressed. The rest is free or a file's copy.
func (d *darwin) memory(host *mach, l *look) error {
	total, err := nodememory.Read()
	if err != nil {
		return err
	}
	var vm vmStatistics
	if err := ask(host, vmInfo64, &vm); err != nil {
		return err
	}
	pages := uint64(vm.internal-min(vm.purgeable, vm.internal)) + uint64(vm.wired) + uint64(vm.compressor)
	used := int64(min(pages*host.page, uint64(total.Bytes)))
	m := &Memory{Total: total.Bytes, Used: used, Available: total.Bytes - used}
	l.stands.Memory = m
	// xsw_usage: total, available and used, 64 bits each.
	swap, err := unix.SysctlRaw("vm.swapusage")
	if err != nil || len(swap) < 24 {
		return errors.Join(err, short("vm.swapusage", len(swap), 24))
	}
	m.SwapTotal = new(int64(binary.LittleEndian.Uint64(swap)))
	m.SwapUsed = new(int64(binary.LittleEndian.Uint64(swap[16:])))
	return nil
}

// loadAverage is sysctl vm.loadavg's three figures: 32 bits each in units of a
// scale, 64 bits, that follows them at the next multiple of its own size.
func loadAverage() (*[3]float64, error) {
	raw, err := unix.SysctlRaw("vm.loadavg")
	if err != nil || len(raw) < 24 {
		return nil, errors.Join(err, short("vm.loadavg", len(raw), 24))
	}
	scale := float64(binary.LittleEndian.Uint64(raw[16:]))
	if scale == 0 {
		return nil, errors.New("machine: sysctl vm.loadavg answered no scale")
	}
	var out [3]float64
	for i := range out {
		out[i] = round(float64(binary.LittleEndian.Uint32(raw[4*i:]))/scale, 100)
	}
	return &out, nil
}

// short is a sysctl's answer cut off, nil for one of the bytes wanted.
func short(name string, got, want int) error {
	if got >= want {
		return nil
	}
	return fmt.Errorf("machine: sysctl %s answered %d bytes, want %d", name, got, want)
}

// system reads the release, the kernel and when it booted.
func system(s *System) error {
	s.Arch = runtime.GOARCH
	release, err := unix.Sysctl("kern.osproductversion")
	if err == nil {
		s.OS = "macOS " + release
	}
	kernel, kernelErr := unix.Sysctl("kern.osrelease")
	if kernelErr == nil {
		s.Kernel = "Darwin " + kernel
	}
	booted, bootErr := unix.SysctlTimeval("kern.boottime")
	if bootErr == nil {
		s.BootedAt = time.Unix(booted.Unix()).UTC().Truncate(time.Second)
	}
	return errors.Join(err, kernelErr, bootErr)
}
