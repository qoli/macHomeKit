package web

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/brutella/dnssd"
	"macHomeKit/internal/devices"
	"macHomeKit/internal/homekit"
	runtime "macHomeKit/internal/runtime"
)

//go:embed index.html
var index []byte

func Serve(ctx context.Context, dir string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m := runtime.NewManager(dir)
	b, err := homekit.NewPublisher(dir)
	if err != nil {
		return err
	}
	backend := &devices.HA{Client: m, IsReady: func() bool { return m.Status().Event == "ready" }}
	deviceRuntime := devices.New(backend)
	b.OnChange = deviceRuntime.Changed
	controller, err := newDeviceController(dir, deviceRuntime, b)
	if err != nil {
		return err
	}
	m.OnEvent = func(msg runtime.Message) {
		switch msg.Event {
		case "state":
			if string(msg.State) == "null" {
				deviceRuntime.Remove(msg.EntityID)
				return
			}
			var e devices.Entity
			if err := json.Unmarshal(msg.State, &e); err != nil {
				log.Printf("Device state decode: %v", err)
				return
			}
			deviceRuntime.Update(e)
		case "ready":
			go controller.initialize(ctx)
		case "fatal", "stopped":
			deviceRuntime.Suspend()
		}
	}
	mux := http.NewServeMux()
	controller.routes(mux, backend)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(index)
	})
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		respond(w, map[string]any{"runtime": m.Status(), "homekit": b.Status(), "configuration": controller.status()}, nil)
	})
	for _, method := range []string{"entities", "entries"} {
		mux.HandleFunc("GET /api/"+method, func(w http.ResponseWriter, r *http.Request) {
			v, e := m.Call(r.Context(), method, nil)
			respond(w, v, e)
		})
	}
	for _, method := range []string{"flow.start", "flow.configure", "flow.abort", "entry.reload", "action"} {
		mux.HandleFunc("POST /api/"+method, func(w http.ResponseWriter, r *http.Request) {
			var p map[string]any
			if e := json.NewDecoder(r.Body).Decode(&p); e != nil {
				respond(w, nil, e)
				return
			}
			v, e := m.Call(r.Context(), method, p)
			respond(w, v, e)
		})
	}
	jobs := newFlowJobs(ctx, func(ctx context.Context, params map[string]any) (json.RawMessage, error) {
		return m.Call(ctx, "flow.configure", params)
	})
	mux.HandleFunc("POST /api/flow.submit", func(w http.ResponseWriter, r *http.Request) {
		var params map[string]any
		if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
			respond(w, nil, err)
			return
		}
		respond(w, jobs.start(params), nil)
	})
	mux.HandleFunc("GET /api/flow.jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		job, ok := jobs.get(r.PathValue("id"))
		if !ok {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": "找不到這個設定工作，請查看帳戶狀態。"})
			return
		}
		respond(w, job, nil)
	})
	mux.HandleFunc("POST /api/runtime/start", func(w http.ResponseWriter, r *http.Request) { respond(w, map[string]bool{"starting": true}, m.Start()) })
	mux.HandleFunc("POST /api/runtime/stop", func(w http.ResponseWriter, r *http.Request) { respond(w, map[string]bool{"stopped": true}, m.Stop()) })
	mux.HandleFunc("POST /api/homekit/start", func(w http.ResponseWriter, r *http.Request) {
		err := controller.start()
		respond(w, b.Status(), err)
	})
	mux.HandleFunc("POST /api/homekit/stop", func(w http.ResponseWriter, r *http.Request) { respond(w, nil, controller.stop()) })
	mux.HandleFunc("GET /api/log", func(w http.ResponseWriter, r *http.Request) {
		data, e := os.ReadFile(filepath.Join(dir, "runtime.log"))
		if e != nil {
			respond(w, nil, e)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write(data)
	})
	ui := &http.Server{Addr: "0.0.0.0:18124", Handler: originGuard(mux)}
	defer ui.Close()
	// Xiaomi OAuth permits this callback host and port. Only webhook paths are public.
	upstream, _ := url.Parse("http://127.0.0.1:18123")
	proxy := callbackProxy(upstream)
	callbackMux := http.NewServeMux()
	callbackMux.Handle("/api/webhook/", proxy)
	callback := &http.Server{Addr: ":8123", Handler: callbackMux}
	defer callback.Close()
	errorsCh := make(chan error, 3)
	go func() { errorsCh <- ui.ListenAndServe() }()
	go func() { errorsCh <- callback.ListenAndServe() }()
	if err = m.Start(); err != nil {
		return err
	}
	defer func() {
		cancel()
		controller.mu.Lock()
		if b.Status()["running"] == true {
			b.Stop()
		}
		controller.mu.Unlock()
		if m.Status().Event == "ready" || m.Status().Event == "starting" {
			m.Stop()
		}
	}()
	responder, err := dnssd.NewResponder()
	if err != nil {
		return err
	}
	service, err := dnssd.NewService(dnssd.Config{Name: "macHomeKit Setup", Type: "_http._tcp", Host: "homeassistant", Port: 8123})
	if err != nil {
		return err
	}
	if _, err = responder.Add(service); err != nil {
		return err
	}
	go func() { errorsCh <- responder.Respond(ctx) }()
	fmt.Fprintln(os.Stdout, "Web settings listening on 0.0.0.0:18124")
	select {
	case <-ctx.Done():
		err = nil
	case err = <-errorsCh:
		if errors.Is(err, http.ErrServerClosed) || errors.Is(err, context.Canceled) {
			err = nil
		}
	}
	return err
}

func callbackProxy(upstream *url.URL) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(upstream)
			r.Out.Host = r.In.Host
			// Rewrite removes client-supplied forwarding headers; build a fresh
			// chain for the loopback proxy trusted by our private HA listener.
			r.SetXForwarded()
		},
		ModifyResponse: func(r *http.Response) error {
			// OAuth query strings contain one-use credentials. Log only status.
			log.Printf("Xiaomi callback upstream status=%d", r.StatusCode)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			log.Printf("Xiaomi callback upstream failed (%T)", err)
			http.Error(w, "The integration runtime could not receive the callback", http.StatusBadGateway)
		},
	}
}

func respond(w http.ResponseWriter, value any, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	json.NewEncoder(w).Encode(value)
}
func originGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if net.ParseIP(host) == nil && host != "localhost" && host != "homeassistant.local" {
			http.Error(w, "Settings require an IP address, localhost or homeassistant.local", http.StatusForbidden)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			if origin := r.Header.Get("Origin"); origin != "" {
				u, e := url.Parse(origin)
				if e != nil || !strings.EqualFold(u.Host, r.Host) {
					http.Error(w, "Origin mismatch", http.StatusForbidden)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}
