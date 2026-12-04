package homekit

import (
	"encoding/json"
	"log"
	"net/http"

	"github.com/brutella/hap"
	"github.com/brutella/hap/accessory"
)

// Preserve HAP's authenticated response exactly, and expose only aggregate
// diagnostics. A running publisher alone does not prove a controller read its
// updated accessory database.
func installDatabaseReads(server *hap.Server, accessories []*accessory.A, record func(int, json.RawMessage)) {
	router := server.ServeMux().(interface {
		Get(string, http.HandlerFunc)
	})
	router.Get("/accessories", databaseReadHandler(server.IsAuthorized, accessories, record))
}
func databaseReadHandler(authorized func(*http.Request) bool, accessories []*accessory.A, record func(int, json.RawMessage)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", hap.HTTPContentTypeHAPJson)
		if !authorized(r) {
			hap.JsonError(w, hap.JsonStatusInsufficientPrivileges)
			return
		}
		body := struct {
			Accessories []*accessory.A `json:"accessories"`
		}{accessories}
		raw, err := json.Marshal(body)
		if err != nil {
			hap.JsonError(w, hap.JsonStatusServiceCommunicationFailure)
			return
		}
		if err := hap.JsonOK(w, json.RawMessage(raw)); err == nil {
			record(len(accessories), raw)
			log.Printf("HomeKit accessory database sent accessories=%d client=%s", len(accessories), r.RemoteAddr)
		}
	}
}
