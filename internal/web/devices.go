package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"sync"

	"macHomeKit/internal/devices"
)

type publisher interface {
	Validate(*devices.Set) error
	Start(*devices.Set) error
	Stop() error
	Status() map[string]any
}

// Serializes configuration application and publisher lifecycle. Candidate
// definitions are fully resolved before touching the current configuration.
type deviceController struct {
	mu         sync.Mutex
	runtime    *devices.Runtime
	publisher  publisher
	definition devices.Definition
	path       string
	lastError  string
}

func newDeviceController(dir string, runtime *devices.Runtime, p publisher) (*deviceController, error) {
	path := filepath.Join(dir, "devices.json")
	d, err := devices.ReadDefinition(path)
	if err != nil {
		return nil, err
	}
	return &deviceController{runtime: runtime, publisher: p, definition: d, path: path}, nil
}

func (c *deviceController) initialize(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	set, err := c.runtime.Prepare(ctx, c.definition)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		if c.publisher.Status()["running"] == true {
			err = c.publisher.Stop()
		}
		c.runtime.Activate(set)
		if err == nil {
			err = c.publisher.Start(set)
		}
	}
	c.record(err)
}

func (c *deviceController) record(err error) {
	c.lastError = ""
	if err != nil {
		c.lastError = err.Error()
		log.Printf("Device configuration failed: %v", err)
	}
	c.runtime.Changed()
}

func (c *deviceController) status() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return map[string]any{"revision": c.definition.Revision(), "error": c.lastError}
}

func (c *deviceController) apply(ctx context.Context, d devices.Definition) (any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	set, err := c.runtime.Prepare(ctx, d)
	if err != nil {
		return nil, err
	}
	if err = c.publisher.Validate(set); err != nil {
		return nil, &devices.Error{Code: "invalid_definition", Message: err.Error()}
	}
	if current, e := c.runtime.Current(); e == nil && current.Revision() == set.Revision() {
		return map[string]any{"applied": true, "changed": false, "revision": set.Revision()}, nil
	}
	if err = devices.WriteDefinition(c.path, d); err != nil {
		return nil, err
	}
	c.definition = d
	log.Printf("Device definition saved revision=%s devices=%d", set.Revision(), len(d.Devices))
	if c.publisher.Status()["running"] == true {
		err = c.publisher.Stop()
	}
	c.runtime.Activate(set)
	if err == nil {
		err = c.publisher.Start(set)
	}
	c.record(err)
	if err != nil {
		return nil, &devices.Error{Code: "publication_failed", Message: "devices.json was saved and activated, but HomeKit publication failed: " + err.Error()}
	}
	return map[string]any{"applied": true, "changed": true, "revision": set.Revision()}, nil
}

func (c *deviceController) start() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	set, err := c.runtime.Current()
	if err == nil {
		err = c.publisher.Start(set)
	}
	c.record(err)
	return err
}

func (c *deviceController) stop() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	err := c.publisher.Stop()
	c.record(err)
	return err
}

func (c *deviceController) routes(mux *http.ServeMux, backend devices.Backend) {
	mux.HandleFunc("GET /api/v1/devices", func(w http.ResponseWriter, r *http.Request) {
		v, err := c.runtime.List()
		deviceResponse(w, map[string]any{"protocol_version": devices.Version, "devices": v}, err)
	})
	mux.HandleFunc("GET /api/v1/devices/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, err := c.runtime.Get(r.PathValue("id"))
		deviceResponse(w, v, err)
	})
	mux.HandleFunc("POST /api/v1/devices/{id}/commands", func(w http.ResponseWriter, r *http.Request) {
		var command devices.Command
		if err := decodeJSON(r.Body, &command); err != nil {
			deviceResponse(w, nil, err)
			return
		}
		v, err := c.runtime.Execute(r.Context(), r.PathValue("id"), command)
		deviceResponse(w, v, err)
	})
	mux.HandleFunc("GET /api/v1/events", c.events)
	mux.HandleFunc("GET /api/v1/configuration", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		deviceResponse(w, c.definition, nil)
	})
	mux.HandleFunc("GET /api/v1/profiles", func(w http.ResponseWriter, r *http.Request) { deviceResponse(w, devices.Profiles(), nil) })
	mux.HandleFunc("GET /api/v1/schema", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/schema+json")
		w.Write(devices.Schema)
	})
	mux.HandleFunc("GET /api/v1/ha/inventory", func(w http.ResponseWriter, r *http.Request) {
		if !backend.Ready() {
			deviceResponse(w, nil, &devices.Error{Code: "not_ready", Message: "HA runtime is not ready"})
			return
		}
		v, err := backend.Inventory(r.Context())
		deviceResponse(w, v, err)
	})
	for _, action := range []string{"validate", "apply"} {
		mux.HandleFunc("POST /api/v1/configuration/"+action, func(w http.ResponseWriter, r *http.Request) {
			data, err := io.ReadAll(r.Body)
			if err != nil {
				deviceResponse(w, nil, err)
				return
			}
			d, err := devices.Parse(data)
			if err != nil {
				deviceResponse(w, nil, err)
				return
			}
			if action == "apply" {
				v, err := c.apply(r.Context(), d)
				deviceResponse(w, v, err)
				return
			}
			set, err := c.runtime.Prepare(r.Context(), d)
			if err != nil {
				deviceResponse(w, nil, err)
				return
			}
			if err = c.publisher.Validate(set); err != nil {
				deviceResponse(w, nil, &devices.Error{Code: "invalid_definition", Message: err.Error()})
				return
			}
			list, err := set.List()
			c.mu.Lock()
			diff := c.definition.Diff(d)
			c.mu.Unlock()
			deviceResponse(w, map[string]any{"valid": true, "revision": set.Revision(), "diff": diff, "devices": list}, err)
		})
	}
}

func (c *deviceController) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		deviceResponse(w, nil, fmt.Errorf("streaming is unavailable"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	changed, cancel := c.runtime.Subscribe()
	defer cancel()
	for {
		list, err := c.runtime.List()
		payload := map[string]any{"protocol_version": devices.Version, "devices": list, "configuration": c.status(), "homekit": c.publisher.Status()}
		if err != nil {
			payload["error"] = protocolError(err)
		}
		data, err := json.Marshal(payload)
		if err != nil {
			return
		}
		if _, err = fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", data); err != nil {
			return
		}
		flusher.Flush()
		select {
		case <-r.Context().Done():
			return
		case <-changed:
		}
	}
}

func decodeJSON(reader io.Reader, target any) error {
	d := json.NewDecoder(reader)
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		return &devices.Error{Code: "invalid_request", Message: err.Error()}
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return &devices.Error{Code: "invalid_request", Message: "expected one JSON object"}
	}
	return nil
}

func protocolError(err error) *devices.Error {
	var typed *devices.Error
	if errors.As(err, &typed) {
		return typed
	}
	return &devices.Error{Code: "internal_error", Message: err.Error()}
}

func deviceResponse(w http.ResponseWriter, value any, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		e := protocolError(err)
		status := http.StatusBadRequest
		switch e.Code {
		case "unknown_device", "unknown_capability":
			status = http.StatusNotFound
		case "not_ready", "source_unavailable":
			status = http.StatusServiceUnavailable
		case "backend_error":
			status = http.StatusBadGateway
		case "internal_error", "publication_failed":
			status = http.StatusInternalServerError
		}
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{"error": e})
		return
	}
	json.NewEncoder(w).Encode(value)
}
