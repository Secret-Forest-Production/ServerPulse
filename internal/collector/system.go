package collector

import (
	"context"
	"errors"
	"fmt"
	"path"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	psnet "github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/sensors"
	"google.golang.org/protobuf/proto"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
)

// virtualFSTypes are never reported as disks.
var virtualFSTypes = map[string]bool{
	"tmpfs": true, "devtmpfs": true, "overlay": true, "squashfs": true,
	"proc": true, "sysfs": true, "cgroup": true, "cgroup2": true,
	"autofs": true, "nsfs": true, "tracefs": true, "debugfs": true,
	"securityfs": true, "pstore": true, "bpf": true, "mqueue": true,
	"hugetlbfs": true, "fusectl": true, "configfs": true, "devpts": true,
	"ramfs": true, "binfmt_misc": true, "efivarfs": true, "zram": true,
}

// SystemOptions configures which disks and interfaces are reported.
type SystemOptions struct {
	// DiskMountInclude limits disks to these mountpoints. Empty = all
	// non-virtual filesystems.
	DiskMountInclude []string
	// NetInterfaceExclude holds glob patterns (path.Match syntax).
	NetInterfaceExclude []string
}

// System turns raw source data into SystemMetrics. CPU and network values
// are rates, so it keeps the previous sample; it is not safe for concurrent
// use and is meant to be driven by a single sampling loop.
type System struct {
	src  SystemSource
	opts SystemOptions
	now  func() time.Time

	prevCPU   []cpu.TimesStat
	prevNet   map[string]psnet.IOCountersStat
	prevNetAt time.Time
}

func NewSystem(src SystemSource, opts SystemOptions) *System {
	return &System{src: src, opts: opts, now: time.Now}
}

// Sample collects one SystemMetrics. Individual probe failures do not abort
// the sample: the affected fields stay zero and the errors are joined into
// the returned error alongside a usable result.
func (s *System) Sample(ctx context.Context) (*pulsev1.SystemMetrics, error) {
	m := &pulsev1.SystemMetrics{}
	var errs []error

	if times, err := s.src.CPUTimes(ctx); err != nil {
		errs = append(errs, fmt.Errorf("cpu: %w", err))
	} else {
		m.CpuPercent, m.CpuPerCorePercent = cpuPercent(s.prevCPU, times)
		s.prevCPU = times
	}

	if l, err := s.src.LoadAvg(ctx); err != nil {
		errs = append(errs, fmt.Errorf("load: %w", err))
	} else {
		m.Load1, m.Load5, m.Load15 = l.Load1, l.Load5, l.Load15
	}

	if vm, err := s.src.VirtualMemory(ctx); err != nil {
		errs = append(errs, fmt.Errorf("memory: %w", err))
	} else {
		m.MemTotalBytes, m.MemUsedBytes, m.MemPercent = vm.Total, vm.Used, vm.UsedPercent
	}

	if sw, err := s.src.SwapMemory(ctx); err != nil {
		errs = append(errs, fmt.Errorf("swap: %w", err))
	} else {
		m.SwapTotalBytes, m.SwapUsedBytes = sw.Total, sw.Used
	}

	disks, err := s.disks(ctx)
	if err != nil {
		errs = append(errs, fmt.Errorf("disk: %w", err))
	}
	m.Disks = disks

	if counters, err := s.src.NetIOCounters(ctx); err != nil {
		errs = append(errs, fmt.Errorf("net: %w", err))
	} else {
		at := s.now()
		m.Net = netRates(s.prevNet, counters, at.Sub(s.prevNetAt), s.opts.NetInterfaceExclude)
		s.prevNet = make(map[string]psnet.IOCountersStat, len(counters))
		for _, c := range counters {
			s.prevNet[c.Name] = c
		}
		s.prevNetAt = at
	}

	if up, err := s.src.Uptime(ctx); err != nil {
		errs = append(errs, fmt.Errorf("uptime: %w", err))
	} else {
		m.UptimeSeconds = up
	}

	// Temperature is optional (absent on most VPSes and on Windows), so a
	// failure here is not reported as an error.
	if temps, err := s.src.Temperatures(ctx); err == nil {
		if t, ok := pickTemperature(temps); ok {
			m.TemperatureCelsius = proto.Float64(t)
		}
	}

	return m, errors.Join(errs...)
}

// HostInfo is static for the agent's lifetime; collect it once at startup.
func (s *System) HostInfo(ctx context.Context, agentVersion string) (*pulsev1.HostInfo, string, error) {
	hi := &pulsev1.HostInfo{
		Arch:         runtime.GOARCH,
		CpuCores:     uint32(runtime.NumCPU()),
		AgentVersion: agentVersion,
	}
	info, err := s.src.HostInfo(ctx)
	if err != nil {
		return hi, "", err
	}
	hi.Os = strings.TrimSpace(info.Platform + " " + info.PlatformVersion)
	hi.Kernel = info.KernelVersion
	return hi, info.Hostname, nil
}

// cpuPercent computes busy percentage per core and overall from two
// consecutive per-core time samples. The first sample (no prev) yields zeros.
func cpuPercent(prev, cur []cpu.TimesStat) (float64, []float64) {
	perCore := make([]float64, len(cur))
	if len(prev) != len(cur) {
		return 0, perCore
	}
	var busySum, totalSum float64
	for i := range cur {
		busy, total := cpuBusyTotal(cur[i])
		pBusy, pTotal := cpuBusyTotal(prev[i])
		dBusy, dTotal := busy-pBusy, total-pTotal
		if dTotal <= 0 || dBusy < 0 {
			continue
		}
		perCore[i] = clampPercent(dBusy / dTotal * 100)
		busySum += dBusy
		totalSum += dTotal
	}
	if totalSum <= 0 {
		return 0, perCore
	}
	return clampPercent(busySum / totalSum * 100), perCore
}

// cpuBusyTotal excludes Guest/GuestNice because Linux already counts them
// inside User/Nice.
func cpuBusyTotal(t cpu.TimesStat) (busy, total float64) {
	total = t.User + t.System + t.Idle + t.Nice + t.Iowait + t.Irq + t.Softirq + t.Steal
	busy = total - t.Idle - t.Iowait
	return busy, total
}

func clampPercent(v float64) float64 {
	return min(max(v, 0), 100)
}

func (s *System) disks(ctx context.Context) ([]*pulsev1.DiskUsage, error) {
	parts, err := s.src.Partitions(ctx)
	if err != nil {
		return nil, err
	}
	var errs []error
	var out []*pulsev1.DiskUsage
	for _, p := range filterPartitions(parts, s.opts.DiskMountInclude) {
		u, err := s.src.DiskUsage(ctx, p.Mountpoint)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.Mountpoint, err))
			continue
		}
		if u.Total == 0 {
			continue
		}
		out = append(out, &pulsev1.DiskUsage{
			Mountpoint:  p.Mountpoint,
			Device:      p.Device,
			Fstype:      p.Fstype,
			TotalBytes:  u.Total,
			UsedBytes:   u.Used,
			UsedPercent: u.UsedPercent,
		})
	}
	return out, errors.Join(errs...)
}

// filterPartitions drops virtual filesystems, applies the include list and
// keeps one mountpoint per device (the shortest), so bind mounts such as
// Docker volumes do not show up as extra disks.
func filterPartitions(parts []disk.PartitionStat, include []string) []disk.PartitionStat {
	byDevice := map[string]disk.PartitionStat{}
	for _, p := range parts {
		if virtualFSTypes[p.Fstype] {
			continue
		}
		if len(include) > 0 && !slices.Contains(include, p.Mountpoint) {
			continue
		}
		key := p.Device
		if key == "" || key == "none" {
			key = p.Mountpoint
		}
		if cur, ok := byDevice[key]; !ok || len(p.Mountpoint) < len(cur.Mountpoint) {
			byDevice[key] = p
		}
	}
	out := make([]disk.PartitionStat, 0, len(byDevice))
	for _, p := range byDevice {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b disk.PartitionStat) int { return strings.Compare(a.Mountpoint, b.Mountpoint) })
	return out
}

// netRates converts cumulative counters into bytes/s. Interfaces seen for the
// first time, or whose counters went backwards (reset), report a rate of 0.
func netRates(prev map[string]psnet.IOCountersStat, cur []psnet.IOCountersStat, elapsed time.Duration, exclude []string) []*pulsev1.NetInterface {
	var out []*pulsev1.NetInterface
	secs := elapsed.Seconds()
	for _, c := range cur {
		if matchesAny(c.Name, exclude) {
			continue
		}
		ni := &pulsev1.NetInterface{
			Name:         c.Name,
			RxBytesTotal: c.BytesRecv,
			TxBytesTotal: c.BytesSent,
		}
		if p, ok := prev[c.Name]; ok && secs > 0 {
			ni.RxBytesPerSec = rate(p.BytesRecv, c.BytesRecv, secs)
			ni.TxBytesPerSec = rate(p.BytesSent, c.BytesSent, secs)
		}
		out = append(out, ni)
	}
	slices.SortFunc(out, func(a, b *pulsev1.NetInterface) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func rate(prev, cur uint64, secs float64) uint64 {
	if cur < prev {
		return 0
	}
	return uint64(float64(cur-prev) / secs)
}

func matchesAny(name string, patterns []string) bool {
	for _, p := range patterns {
		if ok, _ := path.Match(p, name); ok {
			return true
		}
	}
	return false
}

// pickTemperature prefers a CPU/SoC sensor; otherwise it returns the hottest
// reading, since the hottest zone is what matters for an overheating STB.
func pickTemperature(temps []sensors.TemperatureStat) (float64, bool) {
	var best float64
	var found, preferred bool
	for _, t := range temps {
		if t.Temperature <= 0 {
			continue
		}
		key := strings.ToLower(t.SensorKey)
		isCPU := strings.Contains(key, "cpu") || strings.Contains(key, "soc")
		switch {
		case isCPU && (!preferred || t.Temperature > best):
			best, found, preferred = t.Temperature, true, true
		case !preferred && t.Temperature > best:
			best, found = t.Temperature, true
		}
	}
	return best, found
}
