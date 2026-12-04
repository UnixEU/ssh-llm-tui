package backend

import (
	"errors"
	"time"
)

// ErrRunnerBusy means the backend refused a configuration change because
// the model is serving a request in another session.
var ErrRunnerBusy = errors.New("the model is busy in another session")

// ConfigureRequest is a per-model runtime configuration: the context size
// and llama.cpp runtime flags to use for the next load.
type ConfigureRequest struct {
	Model        string
	ContextSize  *int32
	RuntimeFlags []string
}

// ModelConfig is a runtime configuration the backend currently holds for a
// model.
type ModelConfig struct {
	Backend      string
	Model        string
	ContextSize  int
	RuntimeFlags []string
}

// Runner is one model the backend has loaded.
type Runner struct {
	Backend  string
	Model    string
	Mode     string
	LastUsed time.Time
	InUse    bool
	Loading  bool
}

// PullProgress is the state of a model download after one progress update.
type PullProgress struct {
	Done    int64 // bytes downloaded over all layers seen so far
	Total   int64 // bytes of all layers seen so far, or the reported total
	Message string
}
