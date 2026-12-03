package devices

import "reflect"

type Changes struct {
	PreviousRevision string   `json:"previous_revision"`
	Revision         string   `json:"revision"`
	Changed          bool     `json:"changed"`
	Added            []string `json:"added"`
	Modified         []string `json:"modified"`
	Removed          []string `json:"removed"`
}

func (d Definition) Diff(next Definition) Changes {
	change := Changes{PreviousRevision: d.Revision(), Revision: next.Revision(), Added: []string{}, Modified: []string{}, Removed: []string{}}
	change.Changed = change.PreviousRevision != change.Revision
	old := map[string]DeviceDefinition{}
	for _, device := range d.Devices {
		old[device.ID] = device
	}
	seen := map[string]bool{}
	for _, device := range next.Devices {
		seen[device.ID] = true
		previous, exists := old[device.ID]
		if !exists {
			change.Added = append(change.Added, device.ID)
		} else if !reflect.DeepEqual(previous, device) {
			change.Modified = append(change.Modified, device.ID)
		}
	}
	for _, device := range d.Devices {
		if !seen[device.ID] {
			change.Removed = append(change.Removed, device.ID)
		}
	}
	return change
}
