package homekit

import (
	"context"
	"encoding/json"
	"log"
	"math"
	"net/http"

	"github.com/brutella/hap"
	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/characteristic"
)

type characteristicWrite struct {
	AID      uint64 `json:"aid"`
	IID      uint64 `json:"iid"`
	Value    any    `json:"value"`
	Events   *bool  `json:"ev"`
	Response *bool  `json:"r"`
}

// hap v0.0.35 updates its cache and broadcasts a requested value immediately
// after a successful write. Device commands acknowledge acceptance; only
// source observations may change these characteristics. Override PUT through HAP's
// router extension, retaining its authorization, subscriptions and local
// characteristics (Identify/display units). No profile uses timed writes.
func installObservedWrites(ctx context.Context, server *hap.Server, accessories []*accessory.A, bindings []bound) []*writeDebouncer {
	debouncers := installDebouncedWrites(ctx, bindings)
	chars := map[[2]uint64]*characteristic.C{}
	observed := map[*characteristic.C]bool{}
	for _, b := range bindings {
		if !b.event {
			observed[b.characteristic] = true
		}
	}
	for _, a := range accessories {
		for _, s := range a.Ss {
			for _, c := range s.Cs {
				chars[[2]uint64{a.Id, c.Id}] = c
			}
		}
	}
	router := server.ServeMux().(interface {
		Put(string, http.HandlerFunc)
	})
	router.Put("/characteristics", observedWriteHandler(server.IsAuthorized, chars, observed))
	return debouncers
}

func observedWriteHandler(authorized func(*http.Request) bool, chars map[[2]uint64]*characteristic.C, observed map[*characteristic.C]bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", hap.HTTPContentTypeHAPJson)
		if !authorized(r) {
			hap.JsonError(w, hap.JsonStatusInsufficientPrivileges)
			return
		}
		var request struct {
			Characteristics []characteristicWrite `json:"characteristics"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			hap.JsonError(w, hap.JsonStatusInvalidValueInRequest)
			return
		}
		purifierPowerBeforeMode(request.Characteristics, chars)
		var result []map[string]any
		for _, item := range request.Characteristics {
			entry := map[string]any{"aid": item.AID, "iid": item.IID}
			code := 0
			c := chars[[2]uint64{item.AID, item.IID}]
			if c == nil {
				code = -70409
			} else {
				if item.Value != nil {
					if !c.IsWritable() {
						code = -70404
					} else if observed[c] {
						value, valid := hapInput(c, item.Value)
						if !valid {
							code = -70410
						} else {
							_, code = c.SetValueRequestFunc(value, r)
						}
					} else {
						_, code = c.SetValueRequest(item.Value, r)
					}
				}
				if item.Events != nil {
					if !c.IsObservable() {
						code = -70406
					} else {
						c.SetEvent(r.RemoteAddr, *item.Events)
					}
				}
				if code == 0 && (item.Response != nil && *item.Response || item.Value != nil && c.IsWriteResponse()) {
					entry["value"], code = c.ValueRequest(r)
					if c.IsWriteResponse() {
						log.Printf("HomeKit source write response aid=%d iid=%d value=%v status=%d client=%s", item.AID, item.IID, entry["value"], code, r.RemoteAddr)
					}
				}
			}
			if code != 0 {
				format := "unknown"
				if c != nil {
					format = c.Format
				}
				log.Printf("HomeKit characteristic request failed aid=%d iid=%d format=%s value_type=%T write=%t events=%t status=%d client=%s", item.AID, item.IID, format, item.Value, item.Value != nil, item.Events != nil, code, r.RemoteAddr)
			}
			if code != 0 || entry["value"] != nil {
				entry["status"] = code
				result = append(result, entry)
			}
		}
		if len(result) == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusMultiStatus)
		json.NewEncoder(w).Encode(map[string]any{"characteristics": result})
	}
}

// A purifier power-on can select a hardware preset. When Home requests both
// Active=1 and a target mode in one transaction, apply power first so that the
// requested mode survives that preset. This neither adds nor repeats a command;
// observations still come exclusively from the source.
func purifierPowerBeforeMode(items []characteristicWrite, chars map[[2]uint64]*characteristic.C) {
	for i, item := range items {
		c := chars[[2]uint64{item.AID, item.IID}]
		if c == nil || c.Type != characteristic.TypeTargetAirPurifierState || item.Value == nil {
			continue
		}
		for j := i + 1; j < len(items); j++ {
			power := items[j]
			p := chars[[2]uint64{power.AID, power.IID}]
			if power.AID == item.AID && p != nil && p.Type == characteristic.TypeActive && power.Value == float64(1) {
				copy(items[i+1:j+1], items[i:j])
				items[i] = power
				log.Printf("HomeKit purifier batch applies power before target mode aid=%d", item.AID)
				break
			}
		}
	}
}

func hapInput(c *characteristic.C, value any) (any, bool) {
	switch c.Format {
	case characteristic.FormatUInt8, characteristic.FormatUInt16, characteristic.FormatUInt32, characteristic.FormatUInt64, characteristic.FormatInt32, formatSignedInt:
		n, ok := value.(float64)
		if !ok || math.IsNaN(n) || math.IsInf(n, 0) || n != math.Trunc(n) {
			return nil, false
		}
		v := int(n)
		if len(c.ValidVals) > 0 {
			for _, valid := range c.ValidVals {
				if v == valid {
					return v, true
				}
			}
			return nil, false
		}
		if min, ok := c.MinVal.(int); ok && v < min {
			return nil, false
		}
		if max, ok := c.MaxVal.(int); ok && v > max {
			return nil, false
		}
		return v, true
	case characteristic.FormatFloat:
		n, ok := value.(float64)
		return n, ok && !math.IsNaN(n) && !math.IsInf(n, 0)
	case characteristic.FormatBool:
		switch v := value.(type) {
		case bool:
			return v, true
		case float64:
			// HAP controllers also encode booleans as the JSON numbers 0/1.
			if v == 0 || v == 1 {
				return v == 1, true
			}
		}
	}
	return nil, false
}
