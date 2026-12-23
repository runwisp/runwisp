// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package server

import (
	"encoding/binary"
	"syscall"
	"unsafe"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"golang.org/x/sys/unix"
)

// macOS has no /proc. Used memory is hw.memsize minus the reclaimable pages (free
// and inactive) from host_statistics64, the analog of Linux's MemAvailable. CPU is
// the 1-minute load average over the core count. x/sys/unix lacks the mach calls,
// so we reach them through libSystem the cgo-free way it does itself, which works
// because darwin always links libSystem dynamically.
// ponytail: free+inactive is a coarse "available" heuristic (ignores purgeable
// and file-backed reclaim); swap the formula if the number reads off vs
// Activity Monitor.

const (
	// From <mach/host_info.h>: the HOST_VM_INFO64 flavor and its size in int32
	// units (vm_statistics64_data_t is 152 bytes).
	hostVMInfo64      = 4
	hostVMInfo64Count = 38
)

func populatePlatformSample(s *model.MetricsSample) {
	total, err := unix.SysctlUint64("hw.memsize")
	if err != nil || total == 0 {
		populateFallbackSample(s)
		return
	}
	free, inactive, ok := vmPageCounts()
	if !ok {
		populateFallbackSample(s)
		return
	}

	pageSize := uint64(unix.Getpagesize())
	available := (free + inactive) * pageSize
	if available > total {
		available = total
	}
	s.MemTotal = total
	s.MemUsed = total - available
	s.MemUsage = float64(s.MemUsed) / float64(total) * 100
	s.HostMetrics = true
	// macOS's own verdict: 1 normal, 2 warning, 4 critical.
	if level, err := unix.SysctlUint32("kern.memorystatus_vm_pressure_level"); err == nil && level > 0 {
		high := level >= 2
		s.MemPressure = &high
	}

	s.Load1 = loadAvg1()
	s.CPUUsage = loadPercent(s.Load1)
}

// loadAvg1 reads vm.loadavg, a struct loadavg { fixpt_t ldavg[3]; long fscale; },
// little-endian on amd64 and arm64. The load is ldavg[0] / fscale.
func loadAvg1() float64 {
	raw, err := unix.SysctlRaw("vm.loadavg")
	if err != nil || len(raw) < 16 {
		return 0
	}
	ldavg0 := binary.LittleEndian.Uint32(raw[0:4])

	var fscale uint64
	switch {
	case len(raw) >= 24: // 64-bit long, 8-byte aligned after the uint32[3]
		fscale = binary.LittleEndian.Uint64(raw[16:24])
	default:
		fscale = uint64(binary.LittleEndian.Uint32(raw[12:16]))
	}
	if fscale == 0 {
		return 0
	}

	return float64(ldavg0) / float64(fscale)
}

// vmPageCounts' ok is false when the mach calls fail; the caller then falls back
// to the heap.
func vmPageCounts() (free, inactive uint64, ok bool) {
	host, _, _ := syscallSyscall6(machHostSelfTrampolineAddr, 0, 0, 0, 0, 0, 0)
	if host == 0 {
		return 0, 0, false
	}

	// vm_statistics64_data_t starts with uint32s: [0]=free_count,
	// [1]=active_count, [2]=inactive_count, [3]=wire_count. host_statistics64
	// writes the full flavor, so the buffer must have the full size.
	var stat [hostVMInfo64Count]uint32
	count := uint32(hostVMInfo64Count)
	ret, _, _ := syscallSyscall6(
		hostStatistics64TrampolineAddr,
		host,
		uintptr(hostVMInfo64),
		uintptr(unsafe.Pointer(&stat[0])),
		uintptr(unsafe.Pointer(&count)),
		0, 0,
	)
	if ret != 0 { // non-zero kern_return_t
		return 0, 0, false
	}
	return uint64(stat[0]), uint64(stat[2]), true
}

// libSystem bridge as in golang.org/x/sys/unix. The trampolines are in
// metrics_darwin.s.

//go:linkname syscallSyscall6 syscall.syscall6
func syscallSyscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err syscall.Errno)

//go:cgo_import_dynamic libc_host_statistics64 host_statistics64 "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic libc_mach_host_self mach_host_self "/usr/lib/libSystem.B.dylib"

var (
	hostStatistics64TrampolineAddr uintptr
	machHostSelfTrampolineAddr     uintptr
)
