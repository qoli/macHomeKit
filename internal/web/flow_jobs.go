package web

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"sync"
)

type flowJob struct {
	ID     string          `json:"id"`
	State  string          `json:"state"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// A submitted HA flow step can import every device before returning. Keep that
// operation independent of the browser connection, with a read-only status API.
type flowJobs struct {
	mu   sync.Mutex
	jobs map[string]flowJob
	ctx  context.Context
	call func(context.Context, map[string]any) (json.RawMessage, error)
}

func newFlowJobs(ctx context.Context, call func(context.Context, map[string]any) (json.RawMessage, error)) *flowJobs {
	return &flowJobs{jobs: make(map[string]flowJob), ctx: ctx, call: call}
}

func (j *flowJobs) start(params map[string]any) flowJob {
	job := flowJob{ID: rand.Text(), State: "running"}
	j.mu.Lock()
	j.jobs[job.ID] = job
	j.mu.Unlock()
	go func() {
		result, err := j.call(j.ctx, params)
		finished := flowJob{ID: job.ID, State: "done", Result: result}
		if err != nil {
			finished.State, finished.Error = "error", err.Error()
		}
		j.mu.Lock()
		j.jobs[job.ID] = finished
		j.mu.Unlock()
	}()
	return job
}

func (j *flowJobs) get(id string) (flowJob, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	job, ok := j.jobs[id]
	return job, ok
}
