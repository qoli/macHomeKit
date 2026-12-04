package runtime

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
)

//go:embed worker.py
var worker []byte

//go:embed webos.py
var webos []byte

type Message struct {
	ID         uint64          `json:"id,omitempty"`
	Event      string          `json:"event,omitempty"`
	Error      string          `json:"error,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
	EntityID   string          `json:"entity_id,omitempty"`
	State      json.RawMessage `json:"state,omitempty"`
	HAVersion  string          `json:"ha_version,omitempty"`
	Python     string          `json:"python,omitempty"`
	Platform   string          `json:"platform,omitempty"`
	PID        int             `json:"pid,omitempty"`
	Components []string        `json:"components,omitempty"`
}

type Manager struct {
	Dir     string
	mu      sync.Mutex
	writeMu sync.Mutex
	cmd     *exec.Cmd
	input   io.WriteCloser
	pending map[uint64]chan Message
	next    atomic.Uint64
	status  Message
	OnEvent func(Message)
	done    chan struct{}
}

func NewManager(dir string) *Manager {
	return &Manager{Dir: dir, pending: make(map[uint64]chan Message), status: Message{Event: "stopped"}}
}
func (m *Manager) Status() Message { m.mu.Lock(); defer m.mu.Unlock(); return m.status }
func (m *Manager) Start() (result error) {
	m.mu.Lock()
	defer func() {
		if result != nil && m.cmd == nil {
			m.status = Message{Event: "fatal", Error: result.Error()}
		}
		m.mu.Unlock()
	}()
	if m.cmd != nil {
		return errors.New("runtime already running")
	}
	if err := os.WriteFile(filepath.Join(m.Dir, "worker.py"), worker, 0600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(m.Dir, "webos.py"), webos, 0600); err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(m.Dir, "runtime.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	cmd := exec.Command(filepath.Join(m.Dir, "venv", "bin", "python"), "-u", filepath.Join(m.Dir, "worker.py"), "--config", filepath.Join(m.Dir, "ha"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = append(nativeEnv(), "PYTHONUNBUFFERED=1")
	cmd.Stderr = log
	input, err := cmd.StdinPipe()
	if err != nil {
		log.Close()
		return err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		log.Close()
		return err
	}
	if err = cmd.Start(); err != nil {
		log.Close()
		return err
	}
	m.cmd = cmd
	m.input = input
	m.done = make(chan struct{})
	m.status = Message{Event: "starting", PID: cmd.Process.Pid}
	go m.read(cmd, output, log)
	return nil
}

func (m *Manager) read(cmd *exec.Cmd, out io.Reader, log *os.File) {
	defer log.Close()
	decoder := json.NewDecoder(out)
	for {
		var msg Message
		if err := decoder.Decode(&msg); err != nil {
			if err != io.EOF {
				fmt.Fprintln(log, "Protocol decode error:", err)
			}
			break
		}
		m.mu.Lock()
		if msg.Event == "ready" || msg.Event == "fatal" {
			m.status = msg
		}
		response := m.pending[msg.ID]
		if response != nil {
			delete(m.pending, msg.ID)
		}
		onEvent := m.OnEvent
		m.mu.Unlock()
		if response != nil {
			response <- msg
		} else if onEvent != nil {
			onEvent(msg)
		}
	}
	err := cmd.Wait()
	m.mu.Lock()
	if err != nil {
		if m.status.Event != "fatal" {
			m.status = Message{Event: "fatal", Error: err.Error()}
		}
	} else {
		m.status = Message{Event: "stopped"}
	}
	for id, c := range m.pending {
		c <- Message{Error: "Python runtime exited"}
		delete(m.pending, id)
	}
	m.cmd = nil
	m.input = nil
	close(m.done)
	status, onEvent := m.status, m.OnEvent
	m.mu.Unlock()
	if onEvent != nil {
		onEvent(status)
	}
}

func (m *Manager) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	m.mu.Lock()
	if m.status.Event != "ready" {
		s := m.status
		m.mu.Unlock()
		return nil, fmt.Errorf("runtime %s: %s", s.Event, s.Error)
	}
	id := m.next.Add(1)
	response := make(chan Message, 1)
	m.pending[id] = response
	input := m.input
	m.mu.Unlock()
	m.writeMu.Lock()
	err := json.NewEncoder(input).Encode(map[string]any{"id": id, "method": method, "params": params})
	m.writeMu.Unlock()
	if err != nil {
		m.mu.Lock()
		delete(m.pending, id)
		m.mu.Unlock()
		return nil, err
	}
	select {
	case msg := <-response:
		if msg.Error != "" {
			return nil, errors.New(msg.Error)
		}
		return msg.Result, nil
	case <-ctx.Done():
		m.mu.Lock()
		delete(m.pending, id)
		m.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (m *Manager) Stop() error {
	m.mu.Lock()
	if m.cmd == nil {
		m.mu.Unlock()
		return errors.New("runtime is not running")
	}
	input := m.input
	done := m.done
	starting := m.status.Event == "starting"
	pid := m.cmd.Process.Pid
	m.mu.Unlock()
	if starting {
		if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil {
			return err
		}
		<-done
		return nil
	}
	if err := input.Close(); err != nil {
		return err
	}
	<-done
	return nil
}
