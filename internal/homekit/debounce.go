package homekit

import (
	"context"
	"log"
	"net/http"
	"sync"
	"time"
)

const homeKitWriteDelay = 3 * time.Second

// Numeric HAP writes acknowledge scheduling, not source completion. Every new
// value replaces the pending write and restarts the full quiet period. The
// publisher owns accepted work after the HTTP request has finished.
type writeDebouncer struct {
	mu                   sync.Mutex
	ctx                  context.Context
	deviceID, capability string
	wake                 chan struct{}
	send                 func(context.Context) error
	deadline             time.Time
	running              bool
	superseded           int
	lastError            string
	errorAt              string
}

func (d *writeDebouncer) schedule(ctx context.Context, value any, send func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.ctx.Err(); err != nil {
		return err
	}
	if d.wake == nil {
		d.wake = make(chan struct{}, 1)
	}
	if d.send != nil {
		d.superseded++
	}
	d.send = send
	d.deadline = time.Now().Add(homeKitWriteDelay)
	log.Printf("HomeKit command queued device=%s capability=%s value=%v due_at=%s", d.deviceID, d.capability, value, d.deadline.UTC().Format(time.RFC3339Nano))
	if !d.running {
		d.running = true
		go d.run()
	}
	select {
	case d.wake <- struct{}{}:
	default:
	}
	return nil
}

func (d *writeDebouncer) run() {
	for {
		d.mu.Lock()
		if d.send == nil || d.ctx.Err() != nil {
			d.send = nil
			d.superseded = 0
			d.running = false
			d.mu.Unlock()
			return
		}
		wait := time.Until(d.deadline)
		if wait > 0 {
			d.mu.Unlock()
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-d.wake:
				timer.Stop()
			case <-d.ctx.Done():
				timer.Stop()
			}
			// Recheck the latest deadline under the lock even if an old timer
			// fires concurrently with a new value. It cannot dispatch early.
			continue
		}
		send, superseded := d.send, d.superseded
		d.send = nil
		d.superseded = 0
		d.mu.Unlock()

		log.Printf("HomeKit command dispatch device=%s capability=%s superseded=%d at=%s", d.deviceID, d.capability, superseded, time.Now().UTC().Format(time.RFC3339Nano))
		err := d.ctx.Err()
		if err == nil {
			err = send(d.ctx)
		}
		d.mu.Lock()
		d.lastError, d.errorAt = "", ""
		if err != nil {
			d.lastError = err.Error()
			d.errorAt = time.Now().UTC().Format(time.RFC3339Nano)
			log.Printf("HomeKit queued command %s/%s failed: %v", d.deviceID, d.capability, err)
		}
		d.mu.Unlock()
	}
}

func (d *writeDebouncer) commandError() map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lastError == "" {
		return nil
	}
	return map[string]string{"device_id": d.deviceID, "capability": d.capability, "error": d.lastError, "at": d.errorAt}
}

func installDebouncedWrites(ctx context.Context, bindings []bound) []*writeDebouncer {
	var debouncers []*writeDebouncer
	seen := map[*writeDebouncer]bool{}
	for _, b := range bindings {
		if b.debouncer == nil {
			continue
		}
		d := b.debouncer
		d.ctx = ctx
		if !seen[d] {
			seen[d] = true
			debouncers = append(debouncers, d)
		}
		b.characteristic.SetValueRequestFunc = func(value any, r *http.Request) (any, int) {
			if err := b.validateWrite(value); err != nil {
				log.Printf("HomeKit command %s/%s failed: %v", b.deviceID, b.capability, err)
				return nil, -70402
			}
			err := d.schedule(r.Context(), value, func(ctx context.Context) error {
				return b.write(value, r.WithContext(ctx))
			})
			if err != nil {
				log.Printf("HomeKit command %s/%s could not be queued: %v", b.deviceID, b.capability, err)
				return nil, -70402
			}
			return nil, 0
		}
	}
	return debouncers
}
