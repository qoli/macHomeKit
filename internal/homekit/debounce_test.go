package homekit

import (
	"context"
	"errors"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/brutella/hap"
	"macHomeKit/internal/devices"
)

type debounceTestProtocol struct {
	*fakeProtocol
	mu      sync.Mutex
	failure error
}

func (p *debounceTestProtocol) Execute(ctx context.Context, id string, c devices.Command) (devices.Receipt, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failure != nil {
		return devices.Receipt{}, p.failure
	}
	return p.fakeProtocol.Execute(ctx, id, c)
}

func (p *debounceTestProtocol) sentCommands() []devices.Command {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.commands)
}

func TestDebounceSendsOnlyTheLastValueAfterThreeQuietSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &writeDebouncer{ctx: t.Context(), deviceID: "ac", capability: "target_humidity"}
		type dispatched struct {
			value int
			at    time.Duration
		}
		start := time.Now()
		sent := make(chan dispatched, 10)
		queue := func(value int) {
			t.Helper()
			if err := d.schedule(t.Context(), value, func(context.Context) error {
				sent <- dispatched{value, time.Since(start)}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		queue(50)
		// Continuous input longer than the delay must never send periodically.
		for value := 51; value <= 60; value++ {
			time.Sleep(time.Second)
			queue(value)
			select {
			case command := <-sent:
				t.Fatal("sent a leading/periodic/intermediate value", command)
			default:
			}
		}
		time.Sleep(homeKitWriteDelay - time.Nanosecond)
		synctest.Wait()
		select {
		case command := <-sent:
			t.Fatal("did not restart the full countdown", command)
		default:
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		if command := <-sent; command != (dispatched{60, 13 * time.Second}) {
			t.Fatal("wrong final value or time", command)
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if len(sent) != 0 {
			t.Fatal("replayed a completed command")
		}
		queue(60) // A later explicit same-value request still executes after 3s.
		time.Sleep(homeKitWriteDelay)
		synctest.Wait()
		if command := <-sent; command != (dispatched{60, 26 * time.Second}) {
			t.Fatal("skipped a same-value command", command)
		}
	})
}

func TestDebounceRetainsBackendFailureWithoutRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &writeDebouncer{ctx: t.Context(), deviceID: "ac", capability: "target_humidity"}
		backendError := errors.New("provider rejected target humidity")
		calls := make(chan struct{}, 2)
		if err := d.schedule(t.Context(), 60, func(context.Context) error { calls <- struct{}{}; return backendError }); err != nil {
			t.Fatal(err)
		}
		if d.commandError() != nil || len(calls) != 0 {
			t.Fatal("queued write was treated as backend completion")
		}
		time.Sleep(homeKitWriteDelay)
		synctest.Wait()
		failure := d.commandError()
		if failure["error"] != backendError.Error() || failure["capability"] != "target_humidity" || failure["at"] == "" {
			t.Fatal("lost original backend failure", failure)
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if len(calls) != 1 {
			t.Fatal("retried a failed write", len(calls))
		}
		if err := d.schedule(t.Context(), 65, func(context.Context) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if d.commandError() == nil {
			t.Fatal("scheduling hid the previous failure before a successful dispatch")
		}
		time.Sleep(homeKitWriteDelay)
		synctest.Wait()
		if d.commandError() != nil {
			t.Fatal("later successful dispatch did not clear the command failure")
		}
	})
}

func TestDebounceOwnsAcknowledgedWorkAndCancelsWithPublication(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		publisher, stop := context.WithCancel(t.Context())
		defer stop()
		d := &writeDebouncer{ctx: publisher}
		request, cancel := context.WithCancel(t.Context())
		sent := make(chan struct{}, 2)
		send := func(context.Context) error { sent <- struct{}{}; return nil }
		if err := d.schedule(request, 60, send); err != nil {
			t.Fatal(err)
		}
		cancel() // net/http cancels request.Context after the queued HAP response.
		time.Sleep(homeKitWriteDelay)
		synctest.Wait()
		if len(sent) != 1 {
			t.Fatal("lost an already acknowledged queued value")
		}
		if err := d.schedule(request, 65, send); !errors.Is(err, context.Canceled) {
			t.Fatal("accepted an already canceled request", err)
		}
		if err := d.schedule(t.Context(), 65, send); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		stop()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if len(sent) != 1 {
			t.Fatal("sent a pending command after publication stopped")
		}
	})
	// Publication stop also cancels the context of an in-flight backend call.
	synctest.Test(t, func(t *testing.T) {
		publisher, stop := context.WithCancel(t.Context())
		d := &writeDebouncer{ctx: publisher}
		canceled := make(chan error, 1)
		if err := d.schedule(t.Context(), 60, func(ctx context.Context) error {
			<-ctx.Done()
			canceled <- ctx.Err()
			return ctx.Err()
		}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(homeKitWriteDelay)
		synctest.Wait()
		stop()
		if err := <-canceled; !errors.Is(err, context.Canceled) {
			t.Fatal("backend call survived publication stop", err)
		}
	})
}

func TestDebounceDoesNotOverlapInFlightWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &writeDebouncer{ctx: t.Context()}
		release := make(chan struct{})
		if err := d.schedule(t.Context(), 55, func(context.Context) error { <-release; return nil }); err != nil {
			t.Fatal(err)
		}
		time.Sleep(homeKitWriteDelay)
		synctest.Wait()
		sent := make(chan struct{}, 1)
		if err := d.schedule(t.Context(), 60, func(context.Context) error { sent <- struct{}{}; return nil }); err != nil {
			t.Fatal(err)
		}
		time.Sleep(4 * time.Second)
		synctest.Wait()
		if len(sent) != 0 {
			t.Fatal("overlapped an in-flight backend command")
		}
		close(release)
		synctest.Wait()
		if len(sent) != 1 {
			t.Fatal("did not send the latest value after the quiet period and previous call")
		}
	})
}

func TestHAPDebounceKeepsControlsIndependentAndObservationsUnchanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &debounceTestProtocol{fakeProtocol: climateProtocol()}
		_, _, bindings, err := buildAccessory(p, p.snapshot, "serial")
		if err != nil {
			t.Fatal(err)
		}
		installDebouncedWrites(t.Context(), bindings)
		byID := map[string]bound{}
		for _, b := range bindings {
			byID[b.capability] = b
		}
		write := func(id string, value any) int {
			_, code := byID[id].characteristic.SetValueRequestFunc(value, httptest.NewRequest("PUT", "/characteristics", nil))
			return code
		}
		if write("target_humidity", float64(60)) != 0 || len(p.sentCommands()) != 0 {
			t.Fatal("did not acknowledge scheduling immediately, or sent a leading write")
		}
		if write("mode", 1) != 0 || len(p.sentCommands()) != 1 {
			t.Fatal("delayed an immediate discrete control")
		}
		time.Sleep(time.Second)
		if write("target_temperature", float64(25)) != 0 {
			t.Fatal("temperature request failed")
		}
		if write("target_humidity", float64(101)) == 0 {
			t.Fatal("invalid value replaced valid pending humidity")
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		commands := p.sentCommands()
		if len(commands) != 2 || commands[1].Capability != "target_humidity" {
			t.Fatal("invalid/different-capability write reset the humidity timer", commands)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		commands = p.sentCommands()
		if len(commands) != 3 || commands[2].Capability != "target_temperature" {
			t.Fatal("independent capability was not debounced separately", commands)
		}
		humidity := byID["target_humidity"].characteristic
		if value, code := humidity.ValueRequest(nil); code != 0 || !reflect.DeepEqual(value, float64(55)) || humidity.Value() != float64(55) {
			t.Fatal("queued/accepted write became a physical observation", value, code)
		}
	})
}

func TestHAPDeferredFailureIsExposedInPublisherStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backendError := errors.New("HA humidity source is unavailable")
		p := &debounceTestProtocol{fakeProtocol: climateProtocol(), failure: backendError}
		_, _, bindings, err := buildAccessory(p, p.snapshot, "serial")
		if err != nil {
			t.Fatal(err)
		}
		debouncers := installDebouncedWrites(t.Context(), bindings)
		bridge := &Bridge{store: hap.NewMemStore(), config: Config{PIN: "92746183"}, writes: debouncers}
		for _, b := range bindings {
			if b.capability == "target_humidity" {
				if _, code := b.characteristic.SetValueRequestFunc(float64(60), httptest.NewRequest("PUT", "/characteristics", nil)); code != 0 {
					t.Fatal("scheduling was rejected", code)
				}
			}
		}
		time.Sleep(homeKitWriteDelay)
		synctest.Wait()
		failures := bridge.Status()["command_errors"].([]map[string]string)
		if len(failures) != 1 || failures[0]["error"] != backendError.Error() || failures[0]["device_id"] != "ac" || failures[0]["capability"] != "target_humidity" {
			t.Fatal("deferred failure was hidden or changed", failures)
		}
	})
}
