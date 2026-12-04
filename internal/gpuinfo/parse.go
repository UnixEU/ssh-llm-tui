// Package gpuinfo reads GPU memory and load. NVIDIA comes from nvidia-smi.
// AMD comes from amd-smi (JSON), then rocm-smi (JSON), then the amdgpu sysfs
// files. One poller serves every SSH session. When no source works the UI
// shows "GPU n/a" and says what it tried.
package gpuinfo

import (
	"bufio"
	"math"
	"strconv"
	"strings"
	"time"
)

// Vendor names for GPU.Vendor and Snapshot.Vendor.
const (
	VendorNVIDIA = "nvidia"
	VendorAMD    = "amd"
)

// GPU is one device.
type GPU struct {
	Index int
	// Vendor is VendorNVIDIA or VendorAMD.
	Vendor string
	// Shared is true for an AMD APU, whose memory is carved out of system
	// RAM. MemTotalMiB and MemUsedMiB then include the GTT pool (see
	// README "AMD GPUs").
	Shared      bool
	Name        string
	UUID        string
	MemUsedMiB  int
	MemTotalMiB int
	// MemFreeMiB is memory.free from the driver. When the column is
	// missing it is total minus used.
	MemFreeMiB int
	// TempC is the driver reading in degrees. nvidia-smi on some hosts
	// prints a fraction (60.06); the panel rounds it for display and
	// colours the raw value.
	TempC      float64
	TempKnown  bool
	PowerW     float64
	PowerKnown bool
	// UtilPct is utilization.gpu in percent; UtilKnown is false when the
	// driver does not report it.
	UtilPct   float64
	UtilKnown bool
	AppsMiB   int
}

// Snapshot is the latest sample.
type Snapshot struct {
	// Disabled is true when GPU_STATS=off.
	Disabled bool
	// OK is false when no source produced a reading.
	OK      bool
	Message string
	// Detail says why OK is false: what was tried and what to do. The
	// fit screen shows it in place of a bare "unknown".
	Detail string
	// Vendor and Source name where the readings came from (VendorNVIDIA,
	// VendorAMD; "nvidia-smi", "amd-smi", "rocm-smi", "sysfs").
	Vendor string
	Source string
	GPUs   []GPU
	At     time.Time
}

// ParseQuery reads the two nvidia-smi CSV blobs.
//
//	nvidia-smi --query-gpu=index,name,uuid,memory.used,memory.total,temperature.gpu,power.draw,memory.free,utilization.gpu --format=csv,noheader,nounits
//	nvidia-smi --query-compute-apps=gpu_uuid,used_memory --format=csv,noheader,nounits
func ParseQuery(gpusCSV, appsCSV string) (Snapshot, error) {
	snap := Snapshot{OK: true, At: time.Now()}
	sc := bufio.NewScanner(strings.NewReader(gpusCSV))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		cols := splitCSV(line)
		if len(cols) < 7 {
			continue
		}
		g := GPU{
			Index:       atoi(cols[0]),
			Name:        cols[1],
			UUID:        cols[2],
			MemUsedMiB:  atoiRounded(cols[3]),
			MemTotalMiB: atoiRounded(cols[4]),
		}
		if t, ok := atof(cols[5]); ok {
			g.TempC = t
			g.TempKnown = true
		}
		if w, ok := atof(cols[6]); ok {
			g.PowerW = w
			g.PowerKnown = true
		}
		g.MemFreeMiB = g.MemTotalMiB - g.MemUsedMiB
		if len(cols) >= 8 && !isNA(cols[7]) && strings.TrimSpace(cols[7]) != "" {
			g.MemFreeMiB = atoiRounded(cols[7])
		}
		if g.MemFreeMiB < 0 {
			g.MemFreeMiB = 0
		}
		if len(cols) >= 9 {
			if u, ok := atof(cols[8]); ok {
				g.UtilPct = u
				g.UtilKnown = true
			}
		}
		snap.GPUs = append(snap.GPUs, g)
	}
	apps := map[string]int{}
	sc = bufio.NewScanner(strings.NewReader(appsCSV))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		cols := splitCSV(line)
		if len(cols) < 2 {
			continue
		}
		apps[cols[0]] += atoiRounded(cols[1])
	}
	for i := range snap.GPUs {
		snap.GPUs[i].AppsMiB = apps[snap.GPUs[i].UUID]
	}
	if len(snap.GPUs) == 0 {
		snap.OK = false
		snap.Message = "GPU n/a"
	}
	return snap, nil
}

func splitCSV(line string) []string {
	parts := strings.Split(line, ",")
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = strings.TrimSpace(p)
	}
	return out
}

func atoi(s string) int {
	s = strings.TrimSpace(s)
	if s == "" || isNA(s) {
		return 0
	}
	n, _ := strconv.Atoi(s)
	return n
}

// atoiRounded accepts integer and fractional nvidia-smi fields. Atoi turns
// a fractional field such as "60.06" into 0.
func atoiRounded(s string) int {
	n, ok := atof(s)
	if !ok {
		return 0
	}
	return int(math.Round(n))
}

func isNA(s string) bool {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "[]")
	return strings.EqualFold(s, "N/A") || strings.EqualFold(s, "NA")
}

func atof(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" || isNA(s) {
		return 0, false
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}
