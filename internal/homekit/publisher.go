package homekit

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/brutella/hap"
	"macHomeKit/internal/devices"
)

// Publisher keeps the existing bridge identity and gives each television an
// independent accessory root, store, port and pairing. Both use one Device Set.
type Publisher struct {
	mu          sync.Mutex
	dir         string
	bridge      *Bridge
	accessories map[string]*Bridge
	OnChange    func()
}

func NewPublisher(dir string) (*Publisher, error) {
	b, err := New(dir)
	if err != nil {
		return nil, err
	}
	p := &Publisher{dir: dir, bridge: b, accessories: map[string]*Bridge{}}
	b.OnChange = func() {
		if p.OnChange != nil {
			p.OnChange()
		}
	}
	return p, nil
}

func (p *Publisher) accessoryDir(id string) string {
	return filepath.Join(p.dir, "homekit-accessories", fmt.Sprintf("%x", sha256.Sum256([]byte(id))))
}

func (p *Publisher) validate(set *devices.Set) error {
	if err := p.bridge.Validate(set); err != nil {
		return err
	}
	for _, d := range set.Definition().Devices {
		if d.HomeKit.Mode != "accessory" {
			continue
		}
		b := p.accessories[d.ID]
		if b == nil {
			dir := p.accessoryDir(d.ID)
			// Validation must not mint or save an identity. Read a persisted
			// identity when present; a new accessory is prepared in memory.
			b = &Bridge{dir: dir, store: hap.NewMemStore(), config: Config{IDs: map[string]uint64{}, IIDs: map[string]map[string]uint64{}, RootIIDs: map[string]uint64{}, Serials: map[string]string{}, Types: map[string]string{}}}
			if _, err := os.Stat(filepath.Join(dir, "bridge.json")); err == nil {
				b, err = New(dir)
				if err != nil {
					return err
				}
			} else if !os.IsNotExist(err) {
				return err
			}
		}
		b.standalone = d.ID
		if err := b.Validate(set); err != nil {
			return err
		}
	}
	return nil
}

func (p *Publisher) Validate(set *devices.Set) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.validate(set)
}

func (p *Publisher) Start(set *devices.Set) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.validate(set); err != nil {
		return err
	}
	for _, d := range set.Definition().Devices {
		if d.HomeKit.Mode != "accessory" {
			continue
		}
		b := p.accessories[d.ID]
		if b == nil {
			dir := p.accessoryDir(d.ID)
			if err := os.MkdirAll(dir, 0700); err != nil {
				return err
			}
			var err error
			b, err = New(dir)
			if err != nil {
				return err
			}
			b.standalone = d.ID
			b.OnChange = func() {
				if p.OnChange != nil {
					p.OnChange()
				}
			}
			p.accessories[d.ID] = b
		}
		b.port = d.HomeKit.Port
	}
	// Failures remain visible; do not roll back or reset any store.
	if err := p.bridge.Start(set); err != nil {
		return err
	}
	for _, d := range set.Definition().Devices {
		if d.HomeKit.Mode == "accessory" {
			if err := p.accessories[d.ID].Start(set); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *Publisher) Stop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	var errs []error
	if p.bridge.Status()["running"] == true {
		errs = append(errs, p.bridge.Stop())
	}
	for _, b := range p.accessories {
		if b.Status()["running"] == true {
			errs = append(errs, b.Stop())
		}
	}
	return errors.Join(errs...)
}

// Refresh is an explicit operator request to invalidate controller database
// caches. It neither repairs identities nor changes any physical device state.
func (p *Publisher) Refresh(set *devices.Set) error {
	if err := p.Stop(); err != nil {
		return err
	}
	p.mu.Lock()
	err := p.bridge.advanceConfiguration()
	if err == nil {
		for _, def := range set.Definition().Devices {
			if def.HomeKit.Mode != "accessory" {
				continue
			}
			b := p.accessories[def.ID]
			if b != nil {
				err = b.advanceConfiguration()
			}
			if err != nil {
				break
			}
		}
	}
	p.mu.Unlock()
	if err != nil {
		return err
	}
	return p.Start(set)
}

func (p *Publisher) Status() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	status := p.bridge.Status()
	var accessories []map[string]any
	for id, b := range p.accessories {
		s := b.Status()
		s["device_id"] = id
		s["port"] = b.port
		accessories = append(accessories, s)
		if s["running"] == true {
			status["running"] = true
		}
		if s["error"] != "" {
			status["error"] = s["error"]
		}
	}
	status["accessories"] = accessories
	return status
}
