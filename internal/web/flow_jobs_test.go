package web

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func awaitJob(t *testing.T, jobs *flowJobs, id string) flowJob {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		job, _ := jobs.get(id)
		if job.State != "running" {
			return job
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatal("setup operation did not finish")
		}
	}
}

func TestFlowJobKeepsRunningWithoutTheBrowserRequest(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	jobs := newFlowJobs(context.Background(), func(ctx context.Context, params map[string]any) (json.RawMessage, error) {
		calls.Add(1)
		close(started)
		<-release
		return json.RawMessage(`{"type":"create_entry","entry_id":"test-entry"}`), ctx.Err()
	})
	job := jobs.start(map[string]any{"flow_id": "test-flow"})
	<-started
	if status, _ := jobs.get(job.ID); status.State != "running" {
		t.Fatalf("long import did not expose running status: %s", status.State)
	}
	// The initial HTTP response can finish while the import is still running.
	close(release)
	finished := awaitJob(t, jobs, job.ID)
	if finished.State != "done" || string(finished.Result) != `{"type":"create_entry","entry_id":"test-entry"}` {
		t.Fatalf("setup result was lost: %+v", finished)
	}
	for range 3 {
		if status, ok := jobs.get(job.ID); !ok || status.State != "done" {
			t.Fatal("completed result must remain readable")
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("status reads resubmitted the operation: %d calls", calls.Load())
	}
}

func TestFlowJobPreservesOriginalErrorWithoutRetry(t *testing.T) {
	var calls atomic.Int32
	jobs := newFlowJobs(context.Background(), func(context.Context, map[string]any) (json.RawMessage, error) {
		calls.Add(1)
		return nil, errors.New("original device setup error")
	})
	job := jobs.start(nil)
	finished := awaitJob(t, jobs, job.ID)
	if finished.State != "error" || finished.Error != "original device setup error" || calls.Load() != 1 {
		t.Fatalf("operation error changed or was retried: %+v calls=%d", finished, calls.Load())
	}
}
