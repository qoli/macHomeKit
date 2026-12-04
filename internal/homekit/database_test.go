package homekit

import (
	"encoding/json"
	"macHomeKit/internal/devices"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/brutella/hap"
	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/characteristic"
)

func TestDatabaseDiagnosticsOnlyCountAuthenticatedResponses(t *testing.T) {
	a := accessory.NewSwitch(accessory.Info{Name: "PC", Manufacturer: "Fixture", SerialNumber: "stable-pc"})
	a.Id = 17
	reads := 0
	for _, authorized := range []bool{false, true} {
		handler := databaseReadHandler(func(*http.Request) bool { return authorized }, []*accessory.A{a.A}, func(count int, raw json.RawMessage) {
			reads += count
			if len(raw) == 0 {
				t.Fatal("empty response diagnostic")
			}
		})
		response := httptest.NewRecorder()
		handler(response, httptest.NewRequest("GET", "/accessories", nil))
		if authorized {
			var body struct {
				Accessories []struct {
					ID uint64 `json:"aid"`
				} `json:"accessories"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || len(body.Accessories) != 1 || body.Accessories[0].ID != 17 || reads != 1 {
				t.Fatal("changed authenticated database", response.Body.String(), err, reads)
			}
		} else if response.Code == 200 || reads != 0 {
			t.Fatal("unauthorized response counted as controller acceptance")
		}
	}
}

func TestSimpleSwitchHasNamedServiceAndHostFirmware(t *testing.T) {
	p := &fakeProtocol{snapshot: devices.Snapshot{ID: "pc", Name: "PC", Profile: "switch.v1", Manufacturer: "Fixture", Model: "PC", Capabilities: []devices.Value{{Capability: devices.Capability{ID: "power", Label: "Power", Kind: "boolean", Writable: true}, Available: true, CanWrite: true, Value: true}}}}
	a, _, _, err := buildAccessory(p, p.snapshot, "persistent-pc")
	if err != nil {
		t.Fatal(err)
	}
	if a.Info.FirmwareRevision.Value() != hostFirmware {
		t.Fatal("firmware is not the host's numeric revision")
	}
	found := false
	for _, s := range a.Ss {
		if s.Type == "49" {
			for _, c := range s.Cs {
				if c.Type == "23" && c.Value() == "PC" {
					found = true
				}
			}
		}
	}
	if !found {
		t.Fatal("single switch omitted its service name")
	}
}

func TestSimpleSwitchWriteRespondsWithSourceState(t *testing.T) {
	p := &fakeProtocol{snapshot: devices.Snapshot{ID: "pc", Name: "PC", Profile: "switch.v1", Capabilities: []devices.Value{{Capability: devices.Capability{ID: "power", Label: "Power", Kind: "boolean", Writable: true}, Available: true, CanWrite: true, Value: false, Inferred: true}}}}
	a, ss, bs, err := buildAccessory(p, p.snapshot, "persistent-pc")
	if err != nil {
		t.Fatal(err)
	}
	a.Id = 17
	assignIIDs(ss, map[string]uint64{})
	c := bs[0].characteristic
	if !c.IsWriteResponse() {
		t.Fatal("switch did not advertise a source read after writing")
	}
	handler := observedWriteHandler(func(*http.Request) bool { return true }, map[[2]uint64]*characteristic.C{{a.Id, c.Id}: c}, map[*characteristic.C]bool{c: true})
	body, _ := json.Marshal(map[string]any{"characteristics": []any{map[string]any{"aid": a.Id, "iid": c.Id, "value": true, "r": true}}})
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest("PUT", "/characteristics", strings.NewReader(string(body))))
	var response struct {
		Characteristics []struct {
			Value  bool `json:"value"`
			Status int  `json:"status"`
		} `json:"characteristics"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != 207 || len(response.Characteristics) != 1 || response.Characteristics[0].Status != 0 || response.Characteristics[0].Value || !strings.Contains(w.Body.String(), `"value":false`) || c.Value() != false || len(p.commands) != 1 {
		t.Fatal("write echoed requested on instead of retained source off", w.Code, w.Body.String(), err)
	}
	body, _ = json.Marshal(map[string]any{"characteristics": []any{map[string]any{"aid": a.Id, "iid": c.Id, "ev": true}}})
	w = httptest.NewRecorder()
	handler(w, httptest.NewRequest("PUT", "/characteristics", strings.NewReader(string(body))))
	if w.Code != 204 || w.Body.Len() != 0 || len(p.commands) != 1 {
		t.Fatal("subscription produced a write response or command", w.Code, w.Body.String())
	}
}
func TestExplicitConfigurationRefreshPreservesIdentityStore(t *testing.T) {
	store := hap.NewMemStore()
	store.Set("version", []byte("14"))
	store.Set("keypair", []byte("private-test-key"))
	store.Set("controller.pairing", []byte("private-test-pairing"))
	b := &Bridge{store: store, published: []string{"pc"}}
	if err := b.advanceConfiguration(); err != nil {
		t.Fatal(err)
	}
	version, _ := store.Get("version")
	if string(version) != "15" {
		t.Fatal("configuration version did not advance")
	}
	for key, want := range map[string]string{"keypair": "private-test-key", "controller.pairing": "private-test-pairing"} {
		raw, err := store.Get(key)
		if err != nil || string(raw) != want {
			t.Fatal("refresh altered identity", key, err)
		}
	}
}
