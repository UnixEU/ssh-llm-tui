package gpuinfo

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	mibBytes = 1 << 20
	gibBytes = 1 << 30
	// amdToolTimeout is longer than the nvidia-smi one: amd-smi and
	// rocm-smi are Python programs and start slowly on a busy host.
	amdToolTimeout = 10 * time.Second
	// apuMaxCarveOut is the largest dedicated VRAM, with no memory type to
	// go by, at which a GPU whose GTT pool is at least twice as large is
	// taken for an APU. BIOS carve-outs on APUs are usually 0.5-4 GiB;
	// discrete cards with 4 GiB or less are too small to run a model. A
	// larger carve-out (a big-memory APU) is treated as dedicated, which
	// counts VRAM only and so errs on the small side.
	apuMaxCarveOut = 4 * gibBytes
)

// amdDev is one AMD GPU as read from any AMD source, in bytes.
type amdDev struct {
	index   int
	name    string
	memType string

	vramTotal, vramUsed int64
	gttTotal, gttUsed   int64
	hasGTT              bool

	util, temp, power       float64
	utilOK, tempOK, powerOK bool
}

// shared reports whether the GPU's memory is system RAM, which makes the
// GTT pool part of what a model can use. mode is "auto", "on" or "off".
//
// In auto mode a known memory type decides: DDR and LPDDR are system
// memory, GDDR and HBM are not. Without one, a small VRAM carve-out beside
// a GTT pool at least twice its size marks an APU.
func (d amdDev) shared(mode string) bool {
	switch mode {
	case "off":
		return false
	case "on":
		return true
	}
	if !d.hasGTT {
		return false
	}
	if unified, known := memTypeUnified(d.memType); known {
		return unified
	}
	return d.vramTotal > 0 && d.vramTotal <= apuMaxCarveOut && d.gttTotal >= 2*d.vramTotal
}

func memTypeUnified(t string) (unified, known bool) {
	t = strings.ToUpper(strings.TrimSpace(t))
	switch {
	case strings.HasPrefix(t, "GDDR"), strings.HasPrefix(t, "HBM"):
		return false, true
	case strings.HasPrefix(t, "DDR"), strings.HasPrefix(t, "LPDDR"):
		return true, true
	}
	return false, false
}

// gpu converts to the shared GPU type. A dedicated card counts VRAM only: a
// ROCm or Vulkan build does not place model weights in its GTT pool. A
// shared one counts VRAM + GTT, the pool llama.cpp's Vulkan backend reports
// for an integrated GPU.
func (d amdDev) gpu(mode string) GPU {
	g := GPU{Index: d.index, Name: d.name}
	if g.Name == "" {
		g.Name = "AMD GPU"
	}
	total, used := d.vramTotal, d.vramUsed
	if d.shared(mode) {
		g.Shared = true
		if d.hasGTT {
			total += d.gttTotal
			used += d.gttUsed
		}
	}
	free := total - used
	if free < 0 {
		free = 0
	}
	g.MemTotalMiB = toMiB(total)
	g.MemUsedMiB = toMiB(used)
	g.MemFreeMiB = toMiB(free)
	g.UtilPct, g.UtilKnown = d.util, d.utilOK
	g.TempC, g.TempKnown = d.temp, d.tempOK
	g.PowerW, g.PowerKnown = d.power, d.powerOK
	return g
}

func toMiB(b int64) int { return int(math.Round(float64(b) / mibBytes)) }

func convert(devs []amdDev, mode string) ([]GPU, error) {
	var out []GPU
	for _, d := range devs {
		if d.vramTotal <= 0 {
			continue
		}
		out = append(out, d.gpu(mode))
	}
	if len(out) == 0 {
		return nil, errNotFound
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Index < out[j].Index })
	return out, nil
}

// ---- amd-smi ----------------------------------------------------------

// amdSMISource runs amd-smi with --json.
//
//	amd-smi metric -m -u -t -p --json   memory, activity, temperature, power
//	amd-smi static --asic --vram --json name and memory type (read once)
type amdSMISource struct {
	bin     string
	unified string

	mu     sync.Mutex
	static map[int]amdStatic
}

type amdStatic struct{ name, memType string }

func (s *amdSMISource) name() string   { return "amd-smi" }
func (s *amdSMISource) vendor() string { return VendorAMD }

func (s *amdSMISource) query(ctx context.Context) ([]GPU, error) {
	out, err := runTool(ctx, amdToolTimeout, s.bin, "metric", "-m", "-u", "-t", "-p", "--json")
	if errors.Is(err, errNotFound) {
		return nil, err
	}
	if err != nil {
		// An older amd-smi may reject one of the extra metric flags.
		var err2 error
		if out, err2 = runTool(ctx, amdToolTimeout, s.bin, "metric", "-m", "--json"); err2 != nil {
			return nil, err
		}
	}
	devs, err := parseAMDSMIMetric(out)
	if err != nil {
		return nil, err
	}
	st := s.statics(ctx)
	for i := range devs {
		devs[i].name = st[devs[i].index].name
		devs[i].memType = st[devs[i].index].memType
	}
	return convert(devs, s.unified)
}

// statics returns the cached name and memory type per GPU, reading them
// once. A failed read is retried on the next poll.
func (s *amdSMISource) statics(ctx context.Context) map[int]amdStatic {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.static != nil {
		return s.static
	}
	out, err := runTool(ctx, amdToolTimeout, s.bin, "static", "--asic", "--vram", "--json")
	if err != nil {
		return nil
	}
	m := parseAMDSMIStatic(out)
	if len(m) > 0 {
		s.static = m
	}
	return m
}

// jsonValue decodes the first JSON document in out that starts a line.
// amd-smi and rocm-smi can print warnings before it, even bracketed ones.
func jsonValue(out string) (any, error) {
	for off := 0; off < len(out); {
		line := out[off:]
		end := strings.IndexByte(line, '\n')
		if end < 0 {
			end = len(line)
		}
		trimmed := strings.TrimLeft(line[:end], " \t")
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			var v any
			if err := json.NewDecoder(strings.NewReader(line)).Decode(&v); err == nil {
				return v, nil
			}
		}
		off += end + 1
	}
	return nil, errors.New("no JSON in output")
}

// smiEntries returns the per-GPU objects of an amd-smi document: the
// {"gpu_data": [...]} wrapper of current releases, a bare list, or one
// object.
func smiEntries(v any) []map[string]any {
	var list []any
	switch t := v.(type) {
	case []any:
		list = t
	case map[string]any:
		if d, ok := t["gpu_data"].([]any); ok {
			list = d
		} else if _, ok := t["gpu"]; ok {
			list = []any{t}
		}
	}
	var out []map[string]any
	for _, e := range list {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func parseAMDSMIMetric(out string) ([]amdDev, error) {
	v, err := jsonValue(out)
	if err != nil {
		return nil, err
	}
	var devs []amdDev
	for n, e := range smiEntries(v) {
		d := amdDev{index: n}
		if f, ok := number(e["gpu"]); ok {
			d.index = int(f)
		}
		mem, _ := e["mem_usage"].(map[string]any)
		d.vramTotal, _ = memBytes(mem["total_vram"])
		d.vramUsed, _ = memBytes(mem["used_vram"])
		var okT, okU bool
		d.gttTotal, okT = memBytes(mem["total_gtt"])
		d.gttUsed, okU = memBytes(mem["used_gtt"])
		d.hasGTT = okT && okU
		if usage, ok := e["usage"].(map[string]any); ok {
			d.util, d.utilOK = number(usage["gfx_activity"])
		}
		if temp, ok := e["temperature"].(map[string]any); ok {
			for _, k := range []string{"edge", "hotspot", "junction"} {
				if d.temp, d.tempOK = number(temp[k]); d.tempOK {
					break
				}
			}
		}
		if pw, ok := e["power"].(map[string]any); ok {
			for _, k := range []string{"socket_power", "average_socket_power", "current_socket_power"} {
				if d.power, d.powerOK = number(pw[k]); d.powerOK {
					break
				}
			}
		}
		devs = append(devs, d)
	}
	if len(devs) == 0 {
		return nil, errors.New("amd-smi listed no GPUs")
	}
	return devs, nil
}

func parseAMDSMIStatic(out string) map[int]amdStatic {
	v, err := jsonValue(out)
	if err != nil {
		return nil
	}
	m := map[int]amdStatic{}
	for n, e := range smiEntries(v) {
		idx := n
		if f, ok := number(e["gpu"]); ok {
			idx = int(f)
		}
		var st amdStatic
		if asic, ok := e["asic"].(map[string]any); ok {
			st.name, _ = asic["market_name"].(string)
		}
		if vram, ok := e["vram"].(map[string]any); ok {
			st.memType, _ = vram["type"].(string)
		}
		if isNA(st.name) {
			st.name = ""
		}
		m[idx] = st
	}
	return m
}

// number reads {"value": 12, "unit": "W"}, a bare number or a numeric
// string. "N/A" and anything else is not a reading.
func number(v any) (float64, bool) {
	switch t := v.(type) {
	case map[string]any:
		return number(t["value"])
	case float64:
		return t, true
	case string:
		return atof(t)
	}
	return 0, false
}

// memBytes reads a memory quantity. amd-smi labels mebibytes "MB"; a
// quantity with no unit is taken as that too.
func memBytes(v any) (int64, bool) {
	f, ok := number(v)
	if !ok || f < 0 {
		return 0, false
	}
	unit := ""
	if m, isMap := v.(map[string]any); isMap {
		unit, _ = m["unit"].(string)
	}
	mult := float64(mibBytes)
	switch strings.ToUpper(strings.TrimSpace(unit)) {
	case "B":
		mult = 1
	case "KB", "KIB":
		mult = 1 << 10
	case "GB", "GIB":
		mult = gibBytes
	}
	return int64(math.Round(f * mult)), true
}

// ---- rocm-smi ---------------------------------------------------------

// rocmSMISource runs rocm-smi with --json.
//
//	rocm-smi --showmeminfo vram gtt --json
//	rocm-smi --showproductname --showuse --showtemp --showpower --json
//
// rocm-smi prints a deprecation warning before the JSON on current ROCm.
type rocmSMISource struct {
	bin     string
	unified string
}

func (s *rocmSMISource) name() string   { return "rocm-smi" }
func (s *rocmSMISource) vendor() string { return VendorAMD }

func (s *rocmSMISource) query(ctx context.Context) ([]GPU, error) {
	out, err := runTool(ctx, amdToolTimeout, s.bin, "--showmeminfo", "vram", "gtt", "--json")
	if err != nil {
		return nil, err
	}
	devs, err := parseROCmMem(out)
	if err != nil {
		return nil, err
	}
	if extra, err := runTool(ctx, amdToolTimeout, s.bin, "--showproductname", "--showuse", "--showtemp", "--showpower", "--json"); err == nil {
		applyROCmExtra(devs, extra)
	}
	list := make([]amdDev, 0, len(devs))
	for _, d := range devs {
		list = append(list, *d)
	}
	return convert(list, s.unified)
}

// rocmCards returns the "cardN" objects of a rocm-smi document by N.
func rocmCards(out string) (map[int]map[string]any, error) {
	v, err := jsonValue(out)
	if err != nil {
		return nil, err
	}
	top, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("unexpected rocm-smi JSON")
	}
	cards := map[int]map[string]any{}
	for k, val := range top {
		rest, ok := strings.CutPrefix(k, "card")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(rest)
		if err != nil {
			continue
		}
		if m, ok := val.(map[string]any); ok {
			cards[n] = m
		}
	}
	return cards, nil
}

func parseROCmMem(out string) (map[int]*amdDev, error) {
	cards, err := rocmCards(out)
	if err != nil {
		return nil, err
	}
	devs := map[int]*amdDev{}
	for n, c := range cards {
		d := &amdDev{index: n}
		var okT, okU bool
		d.vramTotal, _ = rocmBytes(c, "VRAM Total Memory (B)")
		d.vramUsed, _ = rocmBytes(c, "VRAM Total Used Memory (B)")
		d.gttTotal, okT = rocmBytes(c, "GTT Total Memory (B)")
		d.gttUsed, okU = rocmBytes(c, "GTT Total Used Memory (B)")
		d.hasGTT = okT && okU
		devs[n] = d
	}
	if len(devs) == 0 {
		return nil, errors.New("rocm-smi listed no GPUs")
	}
	return devs, nil
}

func rocmBytes(c map[string]any, key string) (int64, bool) {
	f, ok := number(c[key])
	if !ok || f < 0 {
		return 0, false
	}
	return int64(f), true
}

// applyROCmExtra adds the name, load, temperature and power. Key names
// differ between ROCm releases, so it matches on the parts that stay.
func applyROCmExtra(devs map[int]*amdDev, out string) {
	cards, err := rocmCards(out)
	if err != nil {
		return
	}
	for n, c := range cards {
		d := devs[n]
		if d == nil {
			continue
		}
		keys := make([]string, 0, len(c))
		for k := range c {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			val := c[k]
			lk := strings.ToLower(k)
			switch {
			case lk == "card series":
				if s, ok := val.(string); ok && !isNA(s) {
					d.name = strings.TrimSpace(s)
				}
			case strings.HasPrefix(lk, "gpu use"):
				d.util, d.utilOK = number(val)
			case strings.HasPrefix(lk, "temperature (sensor edge)"):
				d.temp, d.tempOK = number(val)
			case strings.Contains(lk, "power (w)") && !d.powerOK:
				d.power, d.powerOK = number(val)
			}
		}
		if !d.tempOK {
			for _, k := range keys {
				if strings.HasPrefix(strings.ToLower(k), "temperature (sensor junction)") {
					d.temp, d.tempOK = number(c[k])
				}
			}
		}
	}
}
