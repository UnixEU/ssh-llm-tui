package gpuinfo

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// sysfsSource reads the amdgpu driver's own files under
// <root>/class/drm/cardN/device. It needs no tool inside the container,
// only a readable /sys, and it is the source a stock container has.
//
//	mem_info_vram_total, mem_info_vram_used   dedicated VRAM, bytes
//	mem_info_gtt_total, mem_info_gtt_used     GTT pool in system RAM, bytes
//	gpu_busy_percent                          load
//	hwmon/hwmon*/temp1_input                  edge temperature, m°C
//	hwmon/hwmon*/power1_average|power1_input  power, µW
type sysfsSource struct {
	root    string
	unified string
}

const amdPCIVendor = "0x1002"

var cardDir = regexp.MustCompile(`^card(\d+)$`)

func (s *sysfsSource) name() string   { return "sysfs" }
func (s *sysfsSource) vendor() string { return VendorAMD }

func (s *sysfsSource) query(context.Context) ([]GPU, error) {
	entries, err := os.ReadDir(filepath.Join(s.root, "class", "drm"))
	if err != nil {
		return nil, errNotFound
	}
	type card struct {
		n   int
		dir string
	}
	var cards []card
	for _, e := range entries {
		m := cardDir.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		cards = append(cards, card{n, filepath.Join(s.root, "class", "drm", e.Name(), "device")})
	}
	sort.Slice(cards, func(i, j int) bool { return cards[i].n < cards[j].n })
	var devs []amdDev
	for _, c := range cards {
		if readTrim(filepath.Join(c.dir, "vendor")) != amdPCIVendor {
			continue
		}
		total, ok := readInt(filepath.Join(c.dir, "mem_info_vram_total"))
		if !ok || total <= 0 {
			continue
		}
		d := amdDev{index: len(devs), vramTotal: total}
		d.vramUsed, _ = readInt(filepath.Join(c.dir, "mem_info_vram_used"))
		gt, okT := readInt(filepath.Join(c.dir, "mem_info_gtt_total"))
		gu, okU := readInt(filepath.Join(c.dir, "mem_info_gtt_used"))
		d.gttTotal, d.gttUsed, d.hasGTT = gt, gu, okT && okU
		d.name = readTrim(filepath.Join(c.dir, "product_name"))
		if d.name == "" {
			d.name = "AMD GPU"
			if id := readTrim(filepath.Join(c.dir, "device")); id != "" {
				d.name += " " + id
			}
		}
		if v, ok := readInt(filepath.Join(c.dir, "gpu_busy_percent")); ok {
			d.util, d.utilOK = float64(v), true
		}
		readHwmon(c.dir, &d)
		devs = append(devs, d)
	}
	if len(devs) == 0 {
		return nil, errNotFound
	}
	return convert(devs, s.unified)
}

func readHwmon(dir string, d *amdDev) {
	hw, _ := filepath.Glob(filepath.Join(dir, "hwmon", "hwmon*"))
	sort.Strings(hw)
	for _, h := range hw {
		if n := readTrim(filepath.Join(h, "name")); n != "" && n != "amdgpu" {
			continue
		}
		if v, ok := readInt(filepath.Join(h, "temp1_input")); ok {
			d.temp, d.tempOK = float64(v)/1000, true
		}
		for _, f := range []string{"power1_average", "power1_input"} {
			if v, ok := readInt(filepath.Join(h, f)); ok {
				d.power, d.powerOK = float64(v)/1e6, true
				break
			}
		}
		return
	}
}

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readInt(path string) (int64, bool) {
	s := readTrim(path)
	if s == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}
