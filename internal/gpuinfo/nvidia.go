package gpuinfo

import (
	"context"
	"time"
)

// nvidiaSource runs nvidia-smi. The NVIDIA container toolkit injects the
// binary into the container.
type nvidiaSource struct{ bin string }

func (s *nvidiaSource) name() string   { return "nvidia-smi" }
func (s *nvidiaSource) vendor() string { return VendorNVIDIA }

func (s *nvidiaSource) query(ctx context.Context) ([]GPU, error) {
	gpus, err := runTool(ctx, 3*time.Second, s.bin, "--query-gpu=index,name,uuid,memory.used,memory.total,temperature.gpu,power.draw,memory.free,utilization.gpu", "--format=csv,noheader,nounits")
	if err != nil {
		return nil, err
	}
	apps, err := runTool(ctx, 3*time.Second, s.bin, "--query-compute-apps=gpu_uuid,used_memory", "--format=csv,noheader,nounits")
	if err != nil {
		apps = ""
	}
	snap, err := ParseQuery(gpus, apps)
	if err != nil {
		return nil, err
	}
	if !snap.OK {
		return nil, errNotFound
	}
	return snap.GPUs, nil
}
