package workloads

import (
	"sort"

	"wsfs-core-mount-blackbox/harness"
)

// All is populated by the platform specific workload files.
var All []harness.Workload

// List returns the registered workloads sorted by name.
func List() []harness.Workload {
	out := append([]harness.Workload(nil), All...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

// Lookup finds a workload by name.
func Lookup(name string) (harness.Workload, bool) {
	for _, w := range All {
		if w.Name() == name {
			return w, true
		}
	}
	return nil, false
}
