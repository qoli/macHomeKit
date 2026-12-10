package homekit

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/brutella/hap"
	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/characteristic"
	"github.com/brutella/hap/service"
	"macHomeKit/internal/devices"
)

// Identity state is private and independent of the Agent-maintained definition.
// Legacy fields remain readable so existing AIDs, PIN and pairing keys survive.
type Config struct {
	PIN      string                       `json:"pin"`
	Entities []string                     `json:"entities,omitempty"`
	IDs      map[string]uint64            `json:"ids"`
	IIDs     map[string]map[string]uint64 `json:"iids,omitempty"`
	RootIIDs map[string]uint64            `json:"root_iids,omitempty"`
	Serials  map[string]string            `json:"serials,omitempty"`
	Types    map[string]string            `json:"types,omitempty"`
}

const hostFirmware = "0.4.0"

// HAP's signed integer wire format is "int". hap v0.0.35 calls it "int32";
// our bindings already convert integer observations and validate integer writes.
const formatSignedInt = "int"

type Bridge struct {
	mu                  sync.Mutex
	dir                 string
	config              Config
	store               hap.Store
	server              *hap.Server
	cancel              context.CancelFunc
	done                chan struct{}
	lastError           string
	published           []string
	standalone          string
	port                int
	writes              []*writeDebouncer
	OnChange            func()
	databaseReads       int
	databaseReadAt      string
	databaseAccessories int
}

func New(dir string) (*Bridge, error) {
	b := &Bridge{dir: dir, store: hap.NewFsStore(filepath.Join(dir, "homekit"))}
	data, err := os.ReadFile(filepath.Join(dir, "bridge.json"))
	if err == nil {
		if err = json.Unmarshal(data, &b.config); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if b.config.IDs == nil {
		b.config.IDs = map[string]uint64{}
	}
	if b.config.IIDs == nil {
		b.config.IIDs = map[string]map[string]uint64{}
	}
	if b.config.RootIIDs == nil {
		b.config.RootIIDs = map[string]uint64{}
	}
	if b.config.Serials == nil {
		b.config.Serials = map[string]string{}
	}
	if b.config.Types == nil {
		b.config.Types = map[string]string{}
	}
	if b.config.PIN == "" {
		for {
			var raw [4]byte
			if _, err = rand.Read(raw[:]); err != nil {
				return nil, err
			}
			b.config.PIN = fmt.Sprintf("%08d", binary.BigEndian.Uint32(raw[:])%100000000)
			if !hap.InvalidPins[b.config.PIN] {
				break
			}
		}
		if err = b.save(); err != nil {
			return nil, err
		}
	}
	if len(b.config.PIN) != 8 || hap.InvalidPins[b.config.PIN] {
		return nil, fmt.Errorf("invalid existing HomeKit PIN; pairing state was not changed")
	}
	return b, nil
}

func (b *Bridge) save() error {
	data, err := json.MarshalIndent(b.config, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(b.dir, "bridge.json")
	if err = os.WriteFile(p+".new", data, 0600); err != nil {
		return err
	}
	return os.Rename(p+".new", p)
}

func (b *Bridge) Status() map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.config.PIN
	paired, err := b.paired()
	status := map[string]any{"running": b.server != nil, "paired": paired, "pin": p[:3] + "-" + p[3:5] + "-" + p[5:], "devices": append([]string{}, b.published...), "error": b.lastError}
	status["database_reads"] = b.databaseReads
	status["database_read_at"] = b.databaseReadAt
	status["database_accessories"] = b.databaseAccessories
	var commandErrors []map[string]string
	for _, d := range b.writes {
		if failure := d.commandError(); failure != nil {
			commandErrors = append(commandErrors, failure)
		}
	}
	status["command_errors"] = commandErrors
	if err != nil {
		status["error"] = err.Error()
	}
	return status
}

func (b *Bridge) paired() (bool, error) {
	keys, err := b.store.KeysWithSuffix(".pairing")
	return len(keys) > 0, err
}

type bound struct {
	deviceID, capability string
	characteristic       *characteristic.C
	convert              func(any) (any, error)
	event                bool
	debouncer            *writeDebouncer
	validateWrite        func(any) error
	write                func(any, *http.Request) error
}
type namedService struct {
	key   string
	value *service.S
}

func (b *Bridge) Start(set *devices.Set) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.server != nil {
		return fmt.Errorf("HomeKit publisher is already running")
	}
	b.lastError = ""

	p, err := b.prepare(set)
	if err != nil {
		b.lastError = err.Error()
		return err
	}
	if len(p.published) == 0 {
		b.config = p.config
		b.published = nil
		return b.save()
	}

	s, err := hap.NewServer(b.store, p.root, p.accessories...)
	if err != nil {
		b.lastError = err.Error()
		return err
	}
	s.Pin = b.config.PIN
	port := b.port
	if port == 0 {
		port = 51826
	}
	s.Addr = fmt.Sprintf(":%d", port)
	b.databaseReads = 0
	b.databaseReadAt = ""
	b.databaseAccessories = 0
	installDatabaseReads(s, append([]*accessory.A{p.root}, p.accessories...), func(count int, raw json.RawMessage) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.server != s {
			return
		}
		b.databaseReads++
		b.databaseReadAt = time.Now().UTC().Format(time.RFC3339Nano)
		b.databaseAccessories = count
		// Keep the exact last response private, so acceptance investigations can
		// compare controller input with typed snapshots without exposing pairings.
		dir := filepath.Join(b.dir, "diagnostics")
		if err := os.MkdirAll(dir, 0700); err != nil {
			log.Printf("HomeKit database diagnostic: %v", err)
			return
		}
		if err := os.WriteFile(filepath.Join(dir, "homekit-database.json"), raw, 0600); err != nil {
			log.Printf("HomeKit database diagnostic: %v", err)
		}
	})
	b.config = p.config
	if err = b.save(); err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(context.Background())
	b.writes = installObservedWrites(runCtx, s, append([]*accessory.A{p.root}, p.accessories...), p.bindings)
	b.cancel = cancel
	b.server = s
	b.done = make(chan struct{})
	b.published = p.published
	changed, unsubscribe := set.Subscribe()
	events, unsubscribeEvents := set.SubscribeEvents()
	go func() {
		defer unsubscribe()
		defer unsubscribeEvents()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-changed:
				updateCharacteristics(set.Controller(), p.bindings)
			case event := <-events:
				for _, binding := range p.bindings {
					if binding.event && binding.deviceID == event.DeviceID && binding.capability == event.Capability {
						binding.characteristic.SetValueRequest(event.Value, nil)
					}
				}
			}
		}
	}()
	go func() {
		err := s.ListenAndServe(runCtx)
		cancel()
		b.mu.Lock()
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, http.ErrServerClosed) {
			b.lastError = err.Error()
		}
		b.server = nil
		b.cancel = nil
		close(b.done)
		onChange := b.OnChange
		b.mu.Unlock()
		if onChange != nil {
			onChange()
		}
	}()
	return nil
}

// Explicit database refresh changes only HAP configuration metadata. Identity,
// allocation and pairing stores remain intact.
func (b *Bridge) advanceConfiguration() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.published) == 0 {
		return nil
	}
	if b.server != nil {
		return fmt.Errorf("stop publisher before advancing configuration")
	}
	raw, err := b.store.Get("version")
	if err != nil {
		return err
	}
	version, err := strconv.ParseUint(string(raw), 10, 16)
	if err != nil {
		return err
	}
	version = (version + 1) & 65535
	if version == 0 {
		version = 1
	}
	return b.store.Set("version", []byte(strconv.FormatUint(version, 10)))
}

type publicationPlan struct {
	root        *accessory.A
	accessories []*accessory.A
	bindings    []bound
	published   []string
	config      Config
}

func (b *Bridge) Validate(set *devices.Set) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, err := b.prepare(set)
	return err
}

func (b *Bridge) prepare(set *devices.Set) (*publicationPlan, error) {
	config := b.config
	config.IDs = maps.Clone(config.IDs)
	config.RootIIDs = maps.Clone(config.RootIIDs)
	config.Serials = maps.Clone(config.Serials)
	config.Types = maps.Clone(config.Types)
	config.IIDs = maps.Clone(config.IIDs)
	for id, iids := range config.IIDs {
		config.IIDs[id] = maps.Clone(iids)
	}
	paired, err := b.paired()
	if err != nil {
		return nil, err
	}
	root := accessory.NewBridge(accessory.Info{Name: "macHomeKit", Manufacturer: "macHomeKit", Model: "Monterey Prototype", SerialNumber: "macHomeKit-bridge-1", Firmware: hostFirmware})
	root.Id = 1
	assignIIDs([]namedService{{"information", root.Info.S}}, config.RootIIDs)
	var accessories []*accessory.A
	var bindings []bound
	var published []string
	seen := map[uint64]bool{1: true}
	for _, def := range set.Definition().Devices {
		if b.standalone == "" && def.HomeKit.Mode != "bridge" || b.standalone != "" && (def.ID != b.standalone || def.HomeKit.Mode != "accessory") {
			continue
		}
		id := config.IDs[def.ID]
		if b.standalone != "" {
			id = 1
			config.IDs[def.ID] = id
		}
		if id == 0 {
			if def.HomeKit.LegacyEntityID != "" {
				id = config.IDs[def.HomeKit.LegacyEntityID]
				if id == 0 {
					return nil, fmt.Errorf("%s: legacy accessory identity %s does not exist", def.ID, def.HomeKit.LegacyEntityID)
				}
				config.Serials[def.ID] = def.HomeKit.LegacyEntityID
				if def.Profile == "fan.v1" && paired {
					return nil, fmt.Errorf("%s: Fan-to-FanV2 migration needs an explicit paired-accessory migration; existing pairings were preserved", def.ID)
				}
			} else {
				id = nextID(config.IDs)
			}
			config.IDs[def.ID] = id
		}
		if seen[id] && b.standalone == "" {
			return nil, fmt.Errorf("%s: accessory ID %d is assigned twice", def.ID, id)
		}
		seen[id] = true
		serial := config.Serials[def.ID]
		if serial == "" {
			serial = def.ID
			config.Serials[def.ID] = serial
		}
		snapshot, err := set.Get(def.ID)
		if err != nil {
			return nil, err
		}
		a, ss, cs, err := buildAccessory(set.Controller(), snapshot, serial)
		if err != nil {
			return nil, err
		}
		primaryType := ss[1].value.Type
		if old := config.Types[def.ID]; old != "" && old != primaryType && paired {
			return nil, fmt.Errorf("%s: changing a paired primary service type requires an explicit migration", def.ID)
		}
		config.Types[def.ID] = primaryType
		a.Id = id
		if config.IIDs[def.ID] == nil {
			config.IIDs[def.ID] = map[string]uint64{}
		}
		assignIIDs(ss, config.IIDs[def.ID])
		accessories = append(accessories, a)
		bindings = append(bindings, cs...)
		published = append(published, def.ID)
	}
	if b.standalone != "" {
		if len(accessories) != 1 {
			return nil, fmt.Errorf("standalone device %s is missing", b.standalone)
		}
		return &publicationPlan{accessories[0], nil, bindings, published, config}, nil
	}
	return &publicationPlan{root.A, accessories, bindings, published, config}, nil
}

func (b *Bridge) Stop() error {
	b.mu.Lock()
	if b.cancel == nil {
		b.mu.Unlock()
		return fmt.Errorf("HomeKit publisher is not running")
	}
	b.cancel()
	done := b.done
	b.mu.Unlock()
	<-done
	return nil
}

func nextID(ids map[string]uint64) uint64 {
	next := uint64(2)
	for _, id := range ids {
		if id >= next {
			next = id + 1
		}
	}
	return next
}
func instanceID(ids map[string]uint64, key string) uint64 {
	if id := ids[key]; id != 0 {
		return id
	}
	next := uint64(1)
	for _, id := range ids {
		if id >= next {
			next = id + 1
		}
	}
	ids[key] = next
	return next
}
func assignIIDs(ss []namedService, ids map[string]uint64) {
	for _, s := range ss {
		s.value.Id = instanceID(ids, s.key)
		for _, c := range s.value.Cs {
			c.Id = instanceID(ids, s.key+"/"+c.Type)
		}
	}
}

func buildAccessory(protocol devices.Protocol, snapshot devices.Snapshot, serial string) (*accessory.A, []namedService, []bound, error) {
	info := accessory.Info{Name: snapshot.Name, Manufacturer: snapshot.Manufacturer, Model: snapshot.Model, SerialNumber: serial, Firmware: hostFirmware}
	var a *accessory.A
	var services []namedService
	var bindings []bound
	debouncers := map[string]*writeDebouncer{}
	bind := func(c *characteristic.C, capability string, to, from func(any) (any, error)) {
		if c.Format == characteristic.FormatInt32 {
			c.Format = formatSignedInt
		}
		meta, _ := snapshot.Capability(capability)
		if c.Format == characteristic.FormatFloat {
			if meta.Min != nil {
				c.MinVal = *meta.Min
			}
			if meta.Max != nil {
				c.MaxVal = *meta.Max
			}
			if meta.Step != nil {
				c.StepVal = *meta.Step
			}
		}
		item := bound{deviceID: snapshot.ID, capability: capability, characteristic: c, convert: to}
		if from != nil && meta.Kind == "number" {
			item.debouncer = debouncers[capability]
			if item.debouncer == nil {
				item.debouncer = &writeDebouncer{deviceID: snapshot.ID, capability: capability}
				debouncers[capability] = item.debouncer
			}
			item.validateWrite = func(value any) error {
				normalized, err := from(value)
				if err != nil {
					return err
				}
				return devices.ValidateValue(meta.Capability, normalized)
			}
			item.write = func(value any, request *http.Request) error {
				normalized, err := from(value)
				if err == nil {
					_, err = protocol.Execute(request.Context(), snapshot.ID, devices.Command{Capability: capability, Value: normalized})
				}
				if err != nil {
					log.Printf("HomeKit command %s/%s failed: %v", snapshot.ID, capability, err)
					return err
				}
				log.Printf("HomeKit command accepted device=%s capability=%s value=%v client=%s", snapshot.ID, capability, normalized, request.RemoteAddr)
				return nil
			}
		}
		bindings = append(bindings, item)
		c.ValueRequestFunc = func(_ *http.Request) (any, int) { return readCharacteristic(protocol, item) }
		if from != nil {
			c.SetValueRequestFunc = func(value any, request *http.Request) (any, int) {
				if item.write != nil {
					if err := item.write(value, request); err != nil {
						return nil, -70402
					}
					return nil, 0
				}
				normalized, err := from(value)
				// Turning an enum option off cannot unset a selection. Action
				// switches similarly have no persistent on/off state.
				if err == nil && (normalized == nil || meta.Kind == "action" && normalized == false) {
					return nil, 0
				}
				if err == nil {
					_, err = protocol.Execute(request.Context(), snapshot.ID, devices.Command{Capability: capability, Value: normalized})
				}
				if err != nil {
					log.Printf("HomeKit command %s/%s failed: %v", snapshot.ID, capability, err)
					return nil, -70402
				}
				if (meta.Kind == "action" || meta.Kind == "enum_action") && c.Format == characteristic.FormatBool {
					c.SetValueRequest(true, nil)
					c.SetValueRequest(false, nil)
				}
				log.Printf("HomeKit command accepted device=%s capability=%s value=%v client=%s", snapshot.ID, capability, normalized, request.RemoteAddr)
				return nil, 0
			}
		}
		if value, status := readCharacteristic(protocol, item); c.IsReadable() && status == 0 {
			c.SetValueRequest(value, nil)
		} else {
			// A never-observed value is null in HAP metadata, not a fabricated
			// zero or an out-of-range constructor default (e.g. RGB light CT).
			c.Val = nil
		}
	}
	identity := func(v any) (any, error) { return v, nil }
	boolToInt := func(v any) (any, error) {
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("expected boolean")
		}
		if b {
			return 1, nil
		}
		return 0, nil
	}
	intToBool := func(v any) (any, error) {
		n, ok := v.(int)
		if !ok || n < 0 || n > 1 {
			return nil, fmt.Errorf("expected 0 or 1")
		}
		return n == 1, nil
	}
	switch snapshot.Profile {
	case "air_purifier.v1":
		a = accessory.New(info, accessory.TypeAirPurifier)
		purifier := service.NewAirPurifier()
		purifier.Primary = true
		a.AddS(purifier.S)
		services = []namedService{{"information", a.Info.S}, {"primary", purifier.S}}
		bind(purifier.Active.C, "power", boolToInt, intToBool)
		bind(purifier.CurrentAirPurifierState.C, "power", func(v any) (any, error) {
			n, err := boolToInt(v)
			if err != nil {
				return nil, err
			}
			if n == 1 {
				return characteristic.CurrentAirPurifierStatePurifyingAir, nil
			}
			return characteristic.CurrentAirPurifierStateInactive, nil
		}, nil)
		if _, ok := snapshot.Capability("automatic"); ok {
			bind(purifier.TargetAirPurifierState.C, "automatic", boolToInt, intToBool)
		} else {
			// A manual-only purifier has one supported target mode. This is
			// configuration metadata, like a non-chargeable battery's charging mode.
			purifier.TargetAirPurifierState.ValidVals = []int{0}
			purifier.TargetAirPurifierState.MaxVal = 0
			purifier.TargetAirPurifierState.SetValue(0)
		}
		if _, ok := snapshot.Capability("speed"); ok {
			speed := characteristic.NewRotationSpeed()
			purifier.AddC(speed.C)
			bind(speed.C, "speed", identity, identity)
		}
	case "fan.v1":
		a = accessory.New(info, accessory.TypeFan)
		fan := service.NewFanV2()
		fan.Primary = true
		a.AddS(fan.S)
		services = []namedService{{"information", a.Info.S}, {"primary", fan.S}}
		bind(fan.Active.C, "power", boolToInt, intToBool)
		if _, ok := snapshot.Capability("speed"); ok {
			speed := characteristic.NewRotationSpeed()
			fan.AddC(speed.C)
			bind(speed.C, "speed", identity, identity)
		}
		if _, ok := snapshot.Capability("oscillation"); ok {
			swing := characteristic.NewSwingMode()
			swing.ValidVals = []int{0, 1}
			fan.AddC(swing.C)
			bind(swing.C, "oscillation", boolToInt, intToBool)
		}
		if _, ok := snapshot.Capability("controls_locked"); ok {
			lock := characteristic.NewLockPhysicalControls()
			lock.ValidVals = []int{0, 1}
			fan.AddC(lock.C)
			bind(lock.C, "controls_locked", boolToInt, intToBool)
		}
	case "climate.v1":
		var err error
		a, services, err = buildClimate(protocol, snapshot, info, bind)
		if err != nil {
			return nil, nil, nil, err
		}
	case "switch.v1":
		s := accessory.NewSwitch(info)
		// A command can be accepted before its physical state changes. Require
		// a source read in the write response instead of echoing the request.
		s.Switch.On.Permissions = append(s.Switch.On.Permissions, characteristic.PermissionWriteResponse)
		a = s.A
		s.Switch.Primary = true
		name := characteristic.NewName()
		name.SetValue(snapshot.Name)
		s.Switch.AddC(name.C)
		services = []namedService{{"information", a.Info.S}, {"primary", s.Switch.S}}
		bind(s.Switch.On.C, "power", identity, identity)
	case "accessory.v1":
		a = accessory.New(info, accessory.TypeOther)
		services = []namedService{{"information", a.Info.S}}
	case "television.v1":
		var err error
		a, services, err = buildTelevision(protocol, snapshot, info, bind)
		if err != nil {
			return nil, nil, nil, err
		}
	default:
		return nil, nil, nil, fmt.Errorf("unsupported publication profile %s", snapshot.Profile)
	}
	if _, ok := snapshot.Capability("temperature"); ok && snapshot.Profile != "climate.v1" {
		s := service.NewTemperatureSensor()
		a.AddS(s.S)
		services = append(services, namedService{"temperature", s.S})
		bind(s.CurrentTemperature.C, "temperature", identity, nil)
	}
	if _, ok := snapshot.Capability("humidity"); ok && !climateHasDehumidifier(snapshot) {
		s := service.NewHumiditySensor()
		a.AddS(s.S)
		services = append(services, namedService{"humidity", s.S})
		bind(s.CurrentRelativeHumidity.C, "humidity", identity, nil)
	}
	extra, eventBindings, err := buildServices(a, snapshot, bind)
	if err != nil {
		return nil, nil, nil, err
	}
	services = append(services, extra...)
	bindings = append(bindings, eventBindings...)
	if snapshot.Profile == "accessory.v1" && len(services) > 1 {
		services[1].value.Primary = true
	}
	return a, services, bindings, nil
}

func readCharacteristic(protocol devices.Protocol, binding bound) (any, int) {
	s, err := protocol.Get(binding.deviceID)
	if err != nil {
		return nil, -70402
	}
	value, ok := s.Capability(binding.capability)
	if !ok || !value.Available {
		return nil, -70402
	}
	converted, err := binding.convert(value.Value)
	if err != nil {
		return nil, -70402
	}
	return converted, 0
}
func updateCharacteristics(protocol devices.Protocol, bindings []bound) {
	for _, binding := range bindings {
		if binding.event || !binding.characteristic.IsReadable() {
			continue
		}
		if value, status := readCharacteristic(protocol, binding); status == 0 {
			binding.characteristic.SetValueRequest(value, nil)
		}
	}
}
