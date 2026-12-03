package devices

import (
	"context"
	"encoding/json"
	"fmt"
)

type HA struct {
	Client  Caller
	IsReady func() bool
}

func (h HA) Ready() bool { return h.IsReady() }

func (h HA) Inventory(ctx context.Context) (Inventory, error) {
	var inventory Inventory
	for _, request := range []struct {
		method string
		target any
	}{
		{"entities", &inventory.Entities}, {"registry", &inventory.Registry}, {"services", &inventory.Services},
	} {
		data, err := h.Client.Call(ctx, request.method, nil)
		if err != nil {
			return inventory, err
		}
		if err = json.Unmarshal(data, request.target); err != nil {
			return inventory, fmt.Errorf("HA %s response: %w", request.method, err)
		}
	}
	return inventory, nil
}

func (h HA) Invoke(ctx context.Context, action Action) error {
	data, err := h.Client.Call(ctx, "action", action)
	if err != nil {
		return err
	}
	var result struct {
		Completed bool `json:"completed"`
	}
	if err = json.Unmarshal(data, &result); err != nil {
		return err
	}
	if !result.Completed {
		return fmt.Errorf("HA action did not acknowledge completion")
	}
	return nil
}
