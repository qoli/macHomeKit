package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"time"

	"macHomeKit/internal/devices"
	hostRuntime "macHomeKit/internal/runtime"
)

const ProtocolVersion = 1

type Status struct {
	DeviceID        string `json:"device_id"`
	Adapter         string `json:"adapter"`
	Revision        string `json:"revision"`
	DeviceKey       string `json:"device_key"`
	State           string `json:"state"`
	PID             int    `json:"pid,omitempty"`
	Error           string `json:"error,omitempty"`
	LastObservation string `json:"last_observation,omitempty"`
}
type Manager struct {
	Dir      string
	opMu     sync.Mutex
	mu       sync.Mutex
	workers  map[string]*worker
	desired  map[string]devices.DeviceDefinition
	observer devices.Observer
}
type worker struct {
	mu          sync.Mutex
	writeMu     sync.Mutex
	ref         devices.SourceReference
	status      Status
	description devices.NativeDescription
	values      map[string]devices.Observation
	cmd         *exec.Cmd
	input       io.WriteCloser
	done        chan struct{}
	pending     map[uint64]chan packet
	next        uint64
	changed     func()
	event       func(devices.DeviceEvent)
}
type packet struct {
	ProtocolVersion int                        `json:"protocol_version"`
	ID              uint64                     `json:"id,omitempty"`
	Event           string                     `json:"event,omitempty"`
	Error           string                     `json:"error,omitempty"`
	Result          json.RawMessage            `json:"result,omitempty"`
	Description     *devices.NativeDescription `json:"description,omitempty"`
	Capability      string                     `json:"capability,omitempty"`
	Observation     *devices.Observation       `json:"observation,omitempty"`
	Value           *int                       `json:"value,omitempty"`
	Timestamp       string                     `json:"timestamp,omitempty"`
}

func NewManager(dir string) *Manager {
	return &Manager{Dir: dir, workers: map[string]*worker{}, desired: map[string]devices.DeviceDefinition{}}
}
func (m *Manager) Bind(o devices.Observer) { m.observer = o }
func (m *Manager) changed() {
	if m.observer.Changed != nil {
		m.observer.Changed()
	}
}
func (m *Manager) Describe(ref devices.SourceReference) (devices.NativeDescription, error) {
	p, err := Load(m.Dir, ref)
	return p.Description, err
}
func (m *Manager) State(id string) devices.NativeState {
	m.mu.Lock()
	w := m.workers[id]
	m.mu.Unlock()
	if w == nil {
		return devices.NativeState{Error: "Python adapter has not been started"}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	values := map[string]devices.Observation{}
	for id, value := range w.values {
		values[id] = value
	}
	return devices.NativeState{Ready: w.status.State == "ready", Error: w.status.Error, Values: values}
}
func (m *Manager) Status() []Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	statuses := make([]Status, 0, len(m.workers))
	for _, w := range m.workers {
		w.mu.Lock()
		statuses = append(statuses, w.status)
		w.mu.Unlock()
	}
	sort.Slice(statuses, func(i, j int) bool { return statuses[i].DeviceID < statuses[j].DeviceID })
	return statuses
}
func (m *Manager) Invoke(ctx context.Context, id string, c devices.Command) error {
	m.mu.Lock()
	w := m.workers[id]
	m.mu.Unlock()
	if w == nil {
		return fmt.Errorf("Python adapter %s is not running", id)
	}
	w.mu.Lock()
	state := w.status.State
	observation, exists := w.values[c.Capability]
	w.mu.Unlock()
	if state != "ready" || !exists || !observation.CanWrite {
		return fmt.Errorf("Python adapter command source is unavailable")
	}
	_, err := w.call(ctx, "execute", c)
	return err
}
func (m *Manager) Reconcile(ctx context.Context, defs []devices.DeviceDefinition) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	wanted := map[string]devices.DeviceDefinition{}
	for _, def := range defs {
		wanted[def.ID] = def
	}
	m.mu.Lock()
	old := map[string]*worker{}
	for id, w := range m.workers {
		old[id] = w
	}
	m.desired = wanted
	m.mu.Unlock()
	var errs []error
	for id, w := range old {
		def, ok := wanted[id]
		if ok && def.Source != nil && reflect.DeepEqual(w.ref, *def.Source) {
			continue
		}
		if err := w.stop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("stop %s: %w", id, err))
		}
		m.mu.Lock()
		delete(m.workers, id)
		m.mu.Unlock()
	}
	ids := make([]string, 0, len(wanted))
	for id := range wanted {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		m.mu.Lock()
		existing := m.workers[id]
		m.mu.Unlock()
		if existing != nil {
			continue
		}
		if err := m.start(wanted[id]); err != nil {
			errs = append(errs, fmt.Errorf("start %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}
func (m *Manager) Restart(ctx context.Context, id string) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.mu.Lock()
	def, exists := m.desired[id]
	w := m.workers[id]
	m.mu.Unlock()
	if !exists {
		return fmt.Errorf("%s is not an active Python device", id)
	}
	if w != nil {
		if err := w.stop(ctx); err != nil {
			return err
		}
	}
	return m.start(def)
}
func (m *Manager) Close(ctx context.Context) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.mu.Lock()
	workers := make([]*worker, 0, len(m.workers))
	for _, w := range m.workers {
		workers = append(workers, w)
	}
	m.mu.Unlock()
	var errs []error
	for _, w := range workers {
		if err := w.stop(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
func (m *Manager) start(def devices.DeviceDefinition) (result error) {
	ref := *def.Source
	w := &worker{ref: ref, status: Status{DeviceID: def.ID, Adapter: ref.Adapter, Revision: ref.Revision, DeviceKey: ref.DeviceKey, State: "starting"}, values: map[string]devices.Observation{}, pending: map[uint64]chan packet{}, done: make(chan struct{}), changed: m.changed}
	w.event = func(e devices.DeviceEvent) {
		if m.observer.Event != nil {
			m.observer.Event(e)
		}
	}
	m.mu.Lock()
	m.workers[def.ID] = w
	m.mu.Unlock()
	defer func() {
		if result != nil {
			w.fail(result)
			if w.cmd == nil {
				close(w.done)
			}
		}
	}()
	installed, err := Load(m.Dir, ref)
	if err != nil {
		return err
	}
	w.description = installed.Description
	configPath := filepath.Join(m.Dir, "adapter-config", ref.ConfigRef+".json")
	configRaw, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("read private adapter configuration: %w", err)
	}
	var config map[string]any
	if err = readJSON(configRaw, &config); err != nil {
		return fmt.Errorf("private adapter configuration: %w", err)
	}
	if config == nil {
		return fmt.Errorf("private adapter configuration must be an object")
	}
	dir := packageDir(m.Dir, ref.Adapter, ref.Revision)
	logs := filepath.Join(m.Dir, "adapter-logs")
	if err = os.MkdirAll(logs, 0700); err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(logs, devices.SourceKey(ref)+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	cmd := exec.Command(filepath.Join(dir, "venv", "bin", "python"), "-u", filepath.Join(dir, "host.py"), "--entrypoint", filepath.Join(dir, installed.Manifest.Entrypoint))
	cmd.Dir = dir
	cmd.Env = hostRuntime.NativeEnv()
	cmd.Stderr = log
	input, err := cmd.StdinPipe()
	if err != nil {
		log.Close()
		return err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		log.Close()
		return err
	}
	if err = cmd.Start(); err != nil {
		input.Close()
		log.Close()
		return err
	}
	w.mu.Lock()
	w.cmd = cmd
	w.input = input
	w.status.PID = cmd.Process.Pid
	w.mu.Unlock()
	go w.read(output, log)
	if err = w.send(map[string]any{"protocol_version": ProtocolVersion, "method": "initialize", "params": map[string]any{"config": config, "device_key": ref.DeviceKey}}); err != nil {
		cmd.Process.Kill()
		return err
	}
	m.changed()
	return nil
}
func (w *worker) send(value any) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	w.mu.Lock()
	input := w.input
	w.mu.Unlock()
	if input == nil {
		return fmt.Errorf("Python worker stdin is closed")
	}
	return json.NewEncoder(input).Encode(value)
}
func (w *worker) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	w.mu.Lock()
	if w.status.State != "ready" {
		status := w.status
		w.mu.Unlock()
		return nil, fmt.Errorf("Python adapter %s: %s", status.State, status.Error)
	}
	w.next++
	id := w.next
	response := make(chan packet, 1)
	w.pending[id] = response
	w.mu.Unlock()
	defer func() { w.mu.Lock(); delete(w.pending, id); w.mu.Unlock() }()
	if err := w.send(map[string]any{"protocol_version": ProtocolVersion, "id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	select {
	case p := <-response:
		if p.Error != "" {
			return nil, errors.New(p.Error)
		}
		var receipt struct {
			Accepted bool `json:"accepted"`
		}
		if err := readJSON(p.Result, &receipt); err != nil {
			return nil, err
		}
		if !receipt.Accepted {
			return nil, fmt.Errorf("Python adapter did not acknowledge command acceptance")
		}
		return p.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (w *worker) fail(err error) {
	w.mu.Lock()
	w.status.State = "fatal"
	w.status.Error = err.Error()
	w.values = map[string]devices.Observation{}
	for id, ch := range w.pending {
		ch <- packet{Error: err.Error()}
		delete(w.pending, id)
	}
	w.mu.Unlock()
	w.changed()
}
func (w *worker) read(out io.Reader, log *os.File) {
	defer log.Close()
	decoder := json.NewDecoder(out)
	decoder.DisallowUnknownFields()
	for {
		var p packet
		if err := decoder.Decode(&p); err != nil {
			if err != io.EOF {
				w.fail(fmt.Errorf("Python IPC decode: %w", err))
				w.cmd.Process.Kill()
			}
			break
		}
		if err := w.receive(p); err != nil {
			w.fail(err)
			w.cmd.Process.Kill()
			break
		}
	}
	err := w.cmd.Wait()
	w.mu.Lock()
	if w.status.State != "fatal" {
		if err != nil {
			w.status.State = "fatal"
			w.status.Error = err.Error()
		} else {
			w.status.State = "stopped"
			w.status.Error = "Python adapter stopped"
		}
	}
	w.status.PID = 0
	w.values = map[string]devices.Observation{}
	w.input = nil
	for id, ch := range w.pending {
		ch <- packet{Error: "Python worker exited before command acknowledgement"}
		delete(w.pending, id)
	}
	w.mu.Unlock()
	close(w.done)
	w.changed()
}
func (w *worker) receive(p packet) error {
	if p.ProtocolVersion != ProtocolVersion {
		return fmt.Errorf("unsupported Python IPC protocol_version %d", p.ProtocolVersion)
	}
	if p.ID != 0 {
		w.mu.Lock()
		response := w.pending[p.ID]
		delete(w.pending, p.ID)
		w.mu.Unlock()
		if response != nil {
			response <- p
		}
		return nil
	}
	switch p.Event {
	case "ready":
		if p.Description == nil || !reflect.DeepEqual(*p.Description, w.description) {
			return fmt.Errorf("Python worker description differs from installed revision")
		}
		w.mu.Lock()
		if w.status.State != "starting" {
			w.mu.Unlock()
			return fmt.Errorf("unexpected ready event")
		}
		w.status.State = "ready"
		w.status.Error = ""
		w.mu.Unlock()
	case "fatal":
		if p.Error == "" {
			return fmt.Errorf("Python worker fatal event has no error")
		}
		w.fail(errors.New(p.Error))
	case "observation", "button":
		var spec *devices.Capability
		for i := range w.description.Capabilities {
			if w.description.Capabilities[i].ID == p.Capability {
				spec = &w.description.Capabilities[i]
				break
			}
		}
		if spec == nil {
			return fmt.Errorf("Python worker reported unknown capability %q", p.Capability)
		}
		if p.Event == "button" {
			if spec.Kind != "event" || p.Value == nil || *p.Value < 0 || *p.Value > 2 {
				return fmt.Errorf("invalid Python button event")
			}
			if _, err := time.Parse(time.RFC3339Nano, p.Timestamp); err != nil {
				return fmt.Errorf("invalid Python event timestamp: %w", err)
			}
			w.mu.Lock()
			ready := w.status.State == "ready"
			if ready {
				w.values[p.Capability] = devices.Observation{Available: true, Value: p.Timestamp, UpdatedAt: p.Timestamp, EventValue: p.Value}
				w.status.LastObservation = p.Timestamp
			}
			w.mu.Unlock()
			if ready {
				w.event(devices.DeviceEvent{DeviceID: w.status.DeviceID, Capability: p.Capability, Value: *p.Value, Timestamp: p.Timestamp, SourceKey: devices.SourceKey(w.ref)})
			}
		} else {
			if p.Observation == nil || spec.Kind == "event" {
				return fmt.Errorf("invalid Python observation packet")
			}
			if err := devices.ValidateObservation(*spec, *p.Observation); err != nil {
				return err
			}
			w.mu.Lock()
			old, exists := w.values[p.Capability]
			before, _ := time.Parse(time.RFC3339Nano, old.UpdatedAt)
			after, _ := time.Parse(time.RFC3339Nano, p.Observation.UpdatedAt)
			if !exists || !before.After(after) {
				w.values[p.Capability] = *p.Observation
				w.status.LastObservation = p.Observation.UpdatedAt
			}
			w.mu.Unlock()
		}
	default:
		return fmt.Errorf("unknown Python worker event %q", p.Event)
	}
	w.changed()
	return nil
}
func (w *worker) stop(ctx context.Context) error {
	w.mu.Lock()
	input := w.input
	cmd := w.cmd
	w.mu.Unlock()
	if cmd == nil {
		return nil
	}
	w.writeMu.Lock()
	if input != nil {
		input.Close()
	}
	w.writeMu.Unlock()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		cmd.Process.Kill()
		<-w.done
		return ctx.Err()
	}
}
