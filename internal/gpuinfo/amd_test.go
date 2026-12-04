package gpuinfo

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

const (
	vram24k = int64(24560) * mibBytes
)

// amdSMIMetric is the shape of `amd-smi metric -m -u -t -p --json`.
const amdSMIMetric = `{
  "gpu_data": [
    {"gpu": 0,
     "mem_usage": {
       "total_vram": {"value": 24560, "unit": "MB"}, "used_vram": {"value": 260, "unit": "MB"},
       "free_vram": {"value": 24300, "unit": "MB"},
       "total_gtt": {"value": 31332, "unit": "MB"}, "used_gtt": {"value": 27, "unit": "MB"},
       "free_gtt": {"value": 31305, "unit": "MB"}},
     "usage": {"gfx_activity": {"value": 2, "unit": "%"}, "jpeg_activity": ["N/A", "N/A"]},
     "power": {"socket_power": {"value": 11, "unit": "W"}},
     "temperature": {"edge": {"value": 23, "unit": "C"}, "hotspot": {"value": 31, "unit": "C"}, "hbm_stacks": ["N/A"]}}
  ]
}`

const amdSMIStatic = `{"gpu_data": [{"gpu": 0,
  "asic": {"market_name": "AMD Radeon RX 7900 XTX", "vendor_id": "0x1002"},
  "vram": {"type": "GDDR6", "vendor": "SAMSUNG", "size": {"value": 24560, "unit": "MB"}}}]}`

// A second GPU that is an APU: 2 GiB carve-out, big GTT, system memory.
const amdSMIApuMetric = `[
  {"gpu": 0, "mem_usage": {
     "total_vram": {"value": 2048, "unit": "MB"}, "used_vram": {"value": 512, "unit": "MB"},
     "total_gtt": {"value": 30000, "unit": "MB"}, "used_gtt": {"value": 1000, "unit": "MB"}}}
]`

const amdSMIApuStatic = `[{"gpu": 0, "asic": {"market_name": "AMD Radeon 890M Graphics"}, "vram": {"type": "LPDDR5"}}]`

const rocmMem = `WARNING: AMD GPU device(s) is/are in a low-power state. Check power control/runtime_status
{"card0": {"VRAM Total Memory (B)": "25753026560", "VRAM Total Used Memory (B)": "273489920", "GTT Total Memory (B)": "32854970368", "GTT Total Used Memory (B)": "28327936"}}`

const rocmExtra = `{"card0": {"Card Series": "AMD Radeon RX 7900 XTX", "Card Model": "0x744c",
  "GPU use (%)": "4", "Temperature (Sensor edge) (C)": "24.0", "Temperature (Sensor junction) (C)": "31.0",
  "Current Socket Graphics Package Power (W)": "12.0"}, "system": {"Driver version": "x"}}`

func TestParseAMDSMIMetric(t *testing.T) {
	devs, err := parseAMDSMIMetric(amdSMIMetric)
	if err != nil || len(devs) != 1 {
		t.Fatalf("%v %v", devs, err)
	}
	d := devs[0]
	if d.vramTotal != vram24k || d.vramUsed != 260*mibBytes || !d.hasGTT || d.gttTotal != 31332*mibBytes {
		t.Fatalf("%+v", d)
	}
	if !d.utilOK || d.util != 2 || !d.tempOK || d.temp != 23 || !d.powerOK || d.power != 11 {
		t.Fatalf("%+v", d)
	}
}

func TestParseAMDSMIToleratesNoiseAndNA(t *testing.T) {
	doc := `{"gpu_data":[{"gpu":0,"mem_usage":{"total_vram":{"value":8192,"unit":"MB"},"used_vram":"N/A","total_gtt":"N/A"},"power":{"socket_power":"N/A"}}]}`
	devs, err := parseAMDSMIMetric("[WARNING] something {odd}\n" + doc)
	if err != nil {
		t.Fatal(err)
	}
	d := devs[0]
	if d.vramTotal != 8192*mibBytes || d.vramUsed != 0 || d.hasGTT || d.powerOK {
		t.Fatalf("%+v", d)
	}
	for _, bad := range []string{"not json", "", `{"gpu_data": []}`, "{broken"} {
		if _, err := parseAMDSMIMetric(bad); err == nil {
			t.Fatalf("%q should be an error", bad)
		}
	}
}

func TestDiscreteCountsVRAMOnly(t *testing.T) {
	devs, _ := parseAMDSMIMetric(amdSMIMetric)
	devs[0].name, devs[0].memType = "AMD Radeon RX 7900 XTX", "GDDR6"
	g := devs[0].gpu("auto")
	if g.Shared || g.MemTotalMiB != 24560 || g.MemUsedMiB != 260 || g.MemFreeMiB != 24300 {
		t.Fatalf("%+v", g)
	}
	// "on" forces the GTT pool in; "off" keeps it out.
	if g := devs[0].gpu("on"); !g.Shared || g.MemTotalMiB != 24560+31332 {
		t.Fatalf("%+v", g)
	}
	// Without a memory type, a 24 GiB card is not mistaken for an APU.
	devs[0].memType = ""
	if g := devs[0].gpu("auto"); g.Shared {
		t.Fatalf("%+v", g)
	}
}

func TestAPUCountsVRAMPlusGTT(t *testing.T) {
	devs, _ := parseAMDSMIMetric(amdSMIApuMetric)
	st := parseAMDSMIStatic(amdSMIApuStatic)
	devs[0].memType = st[0].memType
	g := devs[0].gpu("auto")
	if !g.Shared || g.MemTotalMiB != 32048 || g.MemUsedMiB != 1512 || g.MemFreeMiB != 30536 {
		t.Fatalf("%+v", g)
	}
	if g := devs[0].gpu("off"); g.Shared || g.MemTotalMiB != 2048 || g.MemFreeMiB != 1536 {
		t.Fatalf("off: %+v", g)
	}
	// No memory type: a small carve-out with a large GTT is an APU.
	devs[0].memType = ""
	if g := devs[0].gpu("auto"); !g.Shared {
		t.Fatalf("heuristic: %+v", g)
	}
	// An 8 GiB card on a big-memory host is not.
	devs[0].vramTotal, devs[0].vramUsed = 8192*mibBytes, 0
	if g := devs[0].gpu("auto"); g.Shared {
		t.Fatalf("8 GiB card taken for an APU: %+v", g)
	}
	// A known GDDR type wins over the heuristic.
	devs[0].vramTotal, devs[0].memType = 2048*mibBytes, "GDDR6"
	if g := devs[0].gpu("auto"); g.Shared {
		t.Fatalf("GDDR taken for shared: %+v", g)
	}
}

func TestParseROCm(t *testing.T) {
	devs, err := parseROCmMem(rocmMem)
	if err != nil || len(devs) != 1 {
		t.Fatalf("%v %v", devs, err)
	}
	d := devs[0]
	if d.vramTotal != 25753026560 || d.vramUsed != 273489920 || !d.hasGTT || d.gttTotal != 32854970368 {
		t.Fatalf("%+v", d)
	}
	applyROCmExtra(devs, rocmExtra)
	if d.name != "AMD Radeon RX 7900 XTX" || !d.utilOK || d.util != 4 || d.temp != 24 || d.power != 12 {
		t.Fatalf("%+v", d)
	}
}

// writeFile makes dir/name with content, creating directories.
func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

type fakeCard struct {
	n                   int
	vendor              string
	vram, used, gtt, gu int64
	product             string
	busy                string
}

func makeSysfs(t *testing.T, cards ...fakeCard) string {
	t.Helper()
	root := t.TempDir()
	for _, c := range cards {
		d := filepath.Join(root, "class", "drm", "card"+itoa(c.n), "device")
		writeFile(t, d, "vendor", c.vendor)
		writeFile(t, d, "device", "0x744c")
		if c.vram > 0 {
			writeFile(t, d, "mem_info_vram_total", itoa64(c.vram))
			writeFile(t, d, "mem_info_vram_used", itoa64(c.used))
		}
		if c.gtt > 0 {
			writeFile(t, d, "mem_info_gtt_total", itoa64(c.gtt))
			writeFile(t, d, "mem_info_gtt_used", itoa64(c.gu))
		}
		if c.product != "" {
			writeFile(t, d, "product_name", c.product)
		}
		if c.busy != "" {
			writeFile(t, d, "gpu_busy_percent", c.busy)
			writeFile(t, d, "hwmon/hwmon3/name", "amdgpu")
			writeFile(t, d, "hwmon/hwmon3/temp1_input", "41000")
			writeFile(t, d, "hwmon/hwmon3/power1_average", "87500000")
		}
	}
	// Connector entries and a render node must be ignored.
	writeFile(t, root, "class/drm/card0-DP-1/status", "connected")
	writeFile(t, root, "class/drm/renderD128/dev", "226:128")
	return root
}

func itoa(n int) string     { return strconv.Itoa(n) }
func itoa64(n int64) string { return strconv.FormatInt(n, 10) }

func TestSysfsDiscrete(t *testing.T) {
	root := makeSysfs(t, fakeCard{n: 1, vendor: "0x1002", vram: 25753026560, used: 273489920, gtt: 32854970368, gu: 28327936, product: "Radeon RX 7900 XTX", busy: "37"})
	gpus, err := (&sysfsSource{root: root, unified: "auto"}).query(context.Background())
	if err != nil || len(gpus) != 1 {
		t.Fatalf("%v %v", gpus, err)
	}
	g := gpus[0]
	if g.Index != 0 || g.Name != "Radeon RX 7900 XTX" || g.Shared || g.MemTotalMiB != 24560 || g.MemUsedMiB != 261 || g.MemFreeMiB != 24299 {
		t.Fatalf("%+v", g)
	}
	if !g.UtilKnown || g.UtilPct != 37 || !g.TempKnown || g.TempC != 41 || !g.PowerKnown || g.PowerW != 87.5 {
		t.Fatalf("%+v", g)
	}
}

func TestSysfsAPUIsShared(t *testing.T) {
	root := makeSysfs(t, fakeCard{n: 0, vendor: "0x1002", vram: 2 << 30, used: 512 << 20, gtt: 30 << 30, gu: 1 << 30})
	gpus, err := (&sysfsSource{root: root, unified: "auto"}).query(context.Background())
	if err != nil || len(gpus) != 1 {
		t.Fatalf("%v %v", gpus, err)
	}
	g := gpus[0]
	if !g.Shared || g.MemTotalMiB != 32*1024 || g.MemUsedMiB != 1536 || g.MemFreeMiB != 32*1024-1536 {
		t.Fatalf("%+v", g)
	}
	if g.Name != "AMD GPU 0x744c" || g.UtilKnown || g.TempKnown || g.PowerKnown {
		t.Fatalf("%+v", g)
	}
}

func TestSysfsMultiGPUSkipsOtherVendorsAndGaps(t *testing.T) {
	root := makeSysfs(t,
		fakeCard{n: 0, vendor: "0x8086", vram: 1 << 30, used: 0},        // not AMD
		fakeCard{n: 2, vendor: "0x1002", vram: 16 << 30, used: 1 << 30}, // first AMD
		fakeCard{n: 5, vendor: "0x1002", vram: 24 << 30, used: 2 << 30}, // second AMD
		fakeCard{n: 7, vendor: "0x1002"},                                // no memory files
	)
	gpus, err := (&sysfsSource{root: root, unified: "auto"}).query(context.Background())
	if err != nil || len(gpus) != 2 {
		t.Fatalf("%v %v", gpus, err)
	}
	if gpus[0].Index != 0 || gpus[0].MemTotalMiB != 16384 || gpus[1].Index != 1 || gpus[1].MemFreeMiB != 22*1024 {
		t.Fatalf("%+v", gpus)
	}
	if gpus[0].Shared || gpus[1].Shared {
		t.Fatalf("no GTT files: not shared")
	}
}

func TestSysfsMissing(t *testing.T) {
	for name, root := range map[string]string{
		"no tree":   filepath.Join(t.TempDir(), "absent"),
		"empty":     t.TempDir(),
		"nvidia":    makeSysfs(t, fakeCard{n: 0, vendor: "0x10de", vram: 1 << 30}),
		"no memory": makeSysfs(t, fakeCard{n: 0, vendor: "0x1002"}),
	} {
		if _, err := (&sysfsSource{root: root}).query(context.Background()); err == nil {
			t.Fatalf("%s: expected an error", name)
		}
	}
}

// fakeTool writes an executable that prints the file named by its first
// matching argument rule: args containing a key print that file.
func fakeTool(t *testing.T, outputs map[string]string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\n"
	for key, out := range outputs {
		f := filepath.Join(dir, "out-"+key)
		if err := os.WriteFile(f, []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
		script += `case " $* " in *" ` + key + ` "*) cat '` + f + `'; exit 0;; esac` + "\n"
	}
	script += "exit 1\n"
	bin := filepath.Join(dir, "tool")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestAMDSMISource(t *testing.T) {
	bin := fakeTool(t, map[string]string{"metric": amdSMIMetric, "static": amdSMIStatic})
	s := &amdSMISource{bin: bin, unified: "auto"}
	gpus, err := s.query(context.Background())
	if err != nil || len(gpus) != 1 {
		t.Fatalf("%v %v", gpus, err)
	}
	g := gpus[0]
	if g.Name != "AMD Radeon RX 7900 XTX" || g.Shared || g.MemTotalMiB != 24560 || g.MemFreeMiB != 24300 || g.TempC != 23 {
		t.Fatalf("%+v", g)
	}
}

func TestAMDSMIAPUFromMemoryType(t *testing.T) {
	bin := fakeTool(t, map[string]string{"metric": amdSMIApuMetric, "static": amdSMIApuStatic})
	gpus, err := (&amdSMISource{bin: bin, unified: "auto"}).query(context.Background())
	if err != nil || len(gpus) != 1 || !gpus[0].Shared || gpus[0].MemTotalMiB != 32048 {
		t.Fatalf("%+v %v", gpus, err)
	}
}

func TestROCmSMISource(t *testing.T) {
	bin := fakeTool(t, map[string]string{"--showmeminfo": rocmMem, "--showproductname": rocmExtra})
	gpus, err := (&rocmSMISource{bin: bin, unified: "auto"}).query(context.Background())
	if err != nil || len(gpus) != 1 {
		t.Fatalf("%v %v", gpus, err)
	}
	g := gpus[0]
	if g.Name != "AMD Radeon RX 7900 XTX" || g.MemTotalMiB != 24560 || g.UtilPct != 4 {
		t.Fatalf("%+v", g)
	}
}

func TestPollerSourceOrderAndFallback(t *testing.T) {
	ctx := context.Background()
	sys := makeSysfs(t, fakeCard{n: 0, vendor: "0x1002", vram: 16 << 30, used: 1 << 30})
	amd := fakeTool(t, map[string]string{"metric": amdSMIMetric, "static": amdSMIStatic})
	rocm := fakeTool(t, map[string]string{"--showmeminfo": rocmMem})
	missing := filepath.Join(t.TempDir(), "absent")

	snap := New(Options{NvidiaSMI: missing, AMDSMI: amd, ROCmSMI: rocm, SysfsRoot: sys}).query(ctx)
	if !snap.OK || snap.Source != "amd-smi" || snap.Vendor != VendorAMD || snap.GPUs[0].Vendor != VendorAMD {
		t.Fatalf("amd-smi first: %+v", snap)
	}
	snap = New(Options{NvidiaSMI: missing, AMDSMI: missing, ROCmSMI: rocm, SysfsRoot: sys}).query(ctx)
	if !snap.OK || snap.Source != "rocm-smi" {
		t.Fatalf("rocm-smi second: %+v", snap)
	}
	snap = New(Options{NvidiaSMI: missing, AMDSMI: missing, ROCmSMI: missing, SysfsRoot: sys}).query(ctx)
	if !snap.OK || snap.Source != "sysfs" || snap.GPUs[0].MemTotalMiB != 16384 {
		t.Fatalf("sysfs last: %+v", snap)
	}
	// A tool that fails does not stop the next source.
	broken := fakeTool(t, map[string]string{"nothing": ""})
	snap = New(Options{NvidiaSMI: missing, AMDSMI: broken, ROCmSMI: missing, SysfsRoot: sys}).query(ctx)
	if !snap.OK || snap.Source != "sysfs" {
		t.Fatalf("broken amd-smi: %+v", snap)
	}
}

func TestPollerNoSourceSaysWhy(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	snap := New(Options{NvidiaSMI: missing, AMDSMI: missing, ROCmSMI: missing, SysfsRoot: missing}).query(context.Background())
	if snap.OK || snap.Message != "GPU n/a" {
		t.Fatalf("%+v", snap)
	}
	for _, want := range []string{"no GPU memory source found", "amd-smi", "rocm-smi", "/sys", "nvidia-smi: not found"} {
		if !strings.Contains(snap.Detail, want) {
			t.Fatalf("detail %q lacks %q", snap.Detail, want)
		}
	}
}

func TestPollerLogsSourceChangesOnce(t *testing.T) {
	var lines []string
	sys := makeSysfs(t, fakeCard{n: 0, vendor: "0x1002", vram: 16 << 30})
	missing := filepath.Join(t.TempDir(), "absent")
	p := New(Options{NvidiaSMI: missing, AMDSMI: missing, ROCmSMI: missing, SysfsRoot: sys,
		Logf: func(f string, a ...any) { lines = append(lines, f) }})
	p.sample(context.Background())
	p.sample(context.Background())
	if len(lines) != 1 {
		t.Fatalf("logged %d lines", len(lines))
	}
}
