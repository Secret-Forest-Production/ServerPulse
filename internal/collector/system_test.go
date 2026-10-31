package collector

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	psnet "github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/sensors"
)

type fakeSystem struct {
	cpu    []cpu.TimesStat
	net    []psnet.IOCountersStat
	parts  []disk.PartitionStat
	usage  map[string]*disk.UsageStat
	temps  []sensors.TemperatureStat
	memErr error
}

func (f *fakeSystem) CPUTimes(context.Context) ([]cpu.TimesStat, error) { return f.cpu, nil }
func (f *fakeSystem) LoadAvg(context.Context) (*load.AvgStat, error) {
	return &load.AvgStat{Load1: 1, Load5: 0.5, Load15: 0.25}, nil
}
func (f *fakeSystem) VirtualMemory(context.Context) (*mem.VirtualMemoryStat, error) {
	if f.memErr != nil {
		return nil, f.memErr
	}
	return &mem.VirtualMemoryStat{Total: 2000, Used: 500, UsedPercent: 25}, nil
}
func (f *fakeSystem) SwapMemory(context.Context) (*mem.SwapMemoryStat, error) {
	return &mem.SwapMemoryStat{Total: 100, Used: 10}, nil
}
func (f *fakeSystem) Partitions(context.Context) ([]disk.PartitionStat, error) { return f.parts, nil }
func (f *fakeSystem) DiskUsage(_ context.Context, p string) (*disk.UsageStat, error) {
	if u, ok := f.usage[p]; ok {
		return u, nil
	}
	return nil, errors.New("no usage")
}
func (f *fakeSystem) NetIOCounters(context.Context) ([]psnet.IOCountersStat, error) {
	return f.net, nil
}
func (f *fakeSystem) Uptime(context.Context) (uint64, error) { return 3600, nil }
func (f *fakeSystem) Temperatures(context.Context) ([]sensors.TemperatureStat, error) {
	return f.temps, nil
}
func (f *fakeSystem) HostInfo(context.Context) (*host.InfoStat, error) {
	return &host.InfoStat{Hostname: "stb1", Platform: "armbian", PlatformVersion: "24.5", KernelVersion: "6.1"}, nil
}

func TestCPUPercent(t *testing.T) {
	prev := []cpu.TimesStat{
		{User: 10, System: 10, Idle: 80},
		{User: 0, Idle: 100},
	}
	cur := []cpu.TimesStat{
		{User: 30, System: 20, Idle: 110, Guest: 999}, // +30 busy of +60 → 50%
		{User: 0, Idle: 200, Iowait: 0},               // +0 busy of +100 → 0%
	}
	total, per := cpuPercent(prev, cur)
	if per[0] != 50 || per[1] != 0 {
		t.Fatalf("per-core = %v, want [50 0]", per)
	}
	// 30 busy of 160 total.
	if want := 30.0 / 160 * 100; total != want {
		t.Fatalf("total = %v, want %v", total, want)
	}
}

func TestCPUPercentFirstSampleIsZero(t *testing.T) {
	total, per := cpuPercent(nil, []cpu.TimesStat{{User: 5, Idle: 5}})
	if total != 0 || len(per) != 1 || per[0] != 0 {
		t.Fatalf("got %v %v, want zeros", total, per)
	}
}

func TestNetRates(t *testing.T) {
	prev := map[string]psnet.IOCountersStat{
		"eth0":  {Name: "eth0", BytesRecv: 1000, BytesSent: 500},
		"wlan0": {Name: "wlan0", BytesRecv: 5000, BytesSent: 5000},
	}
	cur := []psnet.IOCountersStat{
		{Name: "eth0", BytesRecv: 3000, BytesSent: 900},
		{Name: "wlan0", BytesRecv: 100, BytesSent: 100},    // counter reset
		{Name: "veth123", BytesRecv: 1, BytesSent: 1},      // excluded
		{Name: "tailscale0", BytesRecv: 10, BytesSent: 10}, // new: no rate yet
	}
	got := netRates(prev, cur, 2*time.Second, []string{"lo", "veth*"})
	if len(got) != 3 {
		t.Fatalf("got %d interfaces, want 3: %v", len(got), got)
	}
	byName := map[string][2]uint64{}
	for _, n := range got {
		byName[n.Name] = [2]uint64{n.RxBytesPerSec, n.TxBytesPerSec}
	}
	if byName["eth0"] != [2]uint64{1000, 200} {
		t.Errorf("eth0 = %v, want [1000 200]", byName["eth0"])
	}
	if byName["wlan0"] != [2]uint64{0, 0} {
		t.Errorf("wlan0 after reset = %v, want zeros", byName["wlan0"])
	}
	if byName["tailscale0"] != [2]uint64{0, 0} {
		t.Errorf("new interface = %v, want zeros", byName["tailscale0"])
	}
}

func TestFilterPartitions(t *testing.T) {
	parts := []disk.PartitionStat{
		{Device: "/dev/mmcblk2p2", Mountpoint: "/", Fstype: "ext4"},
		{Device: "/dev/mmcblk2p2", Mountpoint: "/var/lib/docker/volumes/x", Fstype: "ext4"}, // bind mount
		{Device: "/dev/sda1", Mountpoint: "/mnt/hdd", Fstype: "ext4"},
		{Device: "tmpfs", Mountpoint: "/run", Fstype: "tmpfs"},
		{Device: "overlay", Mountpoint: "/var/lib/docker/overlay2/a/merged", Fstype: "overlay"},
	}
	got := filterPartitions(parts, nil)
	if len(got) != 2 || got[0].Mountpoint != "/" || got[1].Mountpoint != "/mnt/hdd" {
		t.Fatalf("got %+v, want / and /mnt/hdd", got)
	}

	got = filterPartitions(parts, []string{"/mnt/hdd"})
	if len(got) != 1 || got[0].Mountpoint != "/mnt/hdd" {
		t.Fatalf("with include: got %+v, want /mnt/hdd", got)
	}
}

func TestPickTemperature(t *testing.T) {
	tests := []struct {
		name  string
		temps []sensors.TemperatureStat
		want  float64
		ok    bool
	}{
		{"none", nil, 0, false},
		{"prefers cpu over hotter other", []sensors.TemperatureStat{{SensorKey: "ddr", Temperature: 70}, {SensorKey: "cpu_thermal", Temperature: 55}}, 55, true},
		{"hottest when no cpu", []sensors.TemperatureStat{{SensorKey: "a", Temperature: 40}, {SensorKey: "b", Temperature: 48}}, 48, true},
		{"ignores zero", []sensors.TemperatureStat{{SensorKey: "soc", Temperature: 0}}, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := pickTemperature(tt.temps)
			if got != tt.want || ok != tt.ok {
				t.Fatalf("got %v,%v want %v,%v", got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestSamplePartialFailure(t *testing.T) {
	src := &fakeSystem{
		cpu:    []cpu.TimesStat{{User: 1, Idle: 1}},
		parts:  []disk.PartitionStat{{Device: "/dev/a", Mountpoint: "/", Fstype: "ext4"}},
		usage:  map[string]*disk.UsageStat{"/": {Total: 100, Used: 40, UsedPercent: 40}},
		temps:  []sensors.TemperatureStat{{SensorKey: "soc_thermal", Temperature: 52}},
		memErr: errors.New("boom"),
	}
	s := NewSystem(src, SystemOptions{})
	m, err := s.Sample(context.Background())
	if err == nil {
		t.Fatal("expected memory error to be reported")
	}
	if m.MemTotalBytes != 0 {
		t.Errorf("memory should be zero on failure, got %d", m.MemTotalBytes)
	}
	if m.Load1 != 1 || m.UptimeSeconds != 3600 || len(m.Disks) != 1 {
		t.Errorf("other fields should still be filled: %+v", m)
	}
	if m.TemperatureCelsius == nil || *m.TemperatureCelsius != 52 {
		t.Errorf("temperature = %v, want 52", m.TemperatureCelsius)
	}
}
