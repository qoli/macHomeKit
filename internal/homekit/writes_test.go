package homekit

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/brutella/hap/characteristic"
	"macHomeKit/internal/devices"
)

func TestOutletBooleanWritesAcceptHAPNumbersWithoutOptimisticState(t *testing.T) {
	for _, test := range []struct {
		name  string
		input any
		want  any
	}{
		{"numeric off", 0, false},
		{"numeric on", 1, true},
		{"boolean off", false, false},
		{"boolean on", true, true},
		{"out of range", 2, nil},
		{"negative", -1, nil},
		{"fraction", 0.5, nil},
		{"string", "1", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := &fakeProtocol{snapshot: devices.Snapshot{
				ID: "outlet", Name: "Outlet", Profile: "accessory.v1",
				Capabilities: []devices.Value{
					{Capability: devices.Capability{ID: "relay.power", Kind: "boolean", Writable: true}, Available: true, CanWrite: true, Value: true},
					{Capability: devices.Capability{ID: "relay.in_use", Kind: "boolean"}, Available: true, Value: true},
				},
				Services: []devices.ServiceDescriptor{{ID: "relay", Name: "Power", Type: "outlet", Capabilities: map[string]string{"power": "relay.power", "in_use": "relay.in_use"}}},
			}}
			a, services, bindings, err := buildAccessory(p, p.snapshot, "stable-outlet")
			if err != nil {
				t.Fatal(err)
			}
			a.Id = 16
			assignIIDs(services, map[string]uint64{})
			power := bindings[0].characteristic
			notifications := 0
			power.OnCValueUpdate(func(*characteristic.C, any, any, *http.Request) { notifications++ })
			handler := observedWriteHandler(func(*http.Request) bool { return true }, map[[2]uint64]*characteristic.C{{a.Id, power.Id}: power}, map[*characteristic.C]bool{power: true})
			body, err := json.Marshal(map[string]any{"characteristics": []any{map[string]any{"aid": a.Id, "iid": power.Id, "value": test.input}}})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			handler(w, httptest.NewRequest(http.MethodPut, "/characteristics", strings.NewReader(string(body))))
			if test.want != nil {
				if w.Code != http.StatusNoContent || len(p.commands) != 1 || p.commands[0].Capability != "relay.power" || p.commands[0].Value != test.want {
					t.Fatalf("valid boolean write rejected or changed: status=%d body=%s commands=%+v", w.Code, w.Body.String(), p.commands)
				}
			} else if w.Code != http.StatusMultiStatus || !strings.Contains(w.Body.String(), `"status":-70410`) || len(p.commands) != 0 {
				t.Fatalf("invalid boolean write reached the device: status=%d body=%s commands=%+v", w.Code, w.Body.String(), p.commands)
			}
			if notifications != 0 || power.Value() != true {
				t.Fatal("write changed the observed characteristic before a source update")
			}
			if value, status := power.ValueRequest(nil); status != 0 || value != true {
				t.Fatal("read returned a requested value rather than the source observation")
			}
		})
	}
}
