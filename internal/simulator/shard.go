package simulator

import (
	"fmt"
	"strconv"
	"strings"
)

// ParseOrdinal extracts the StatefulSet ordinal from POD_NAME: the integer
// after the last '-' ("simulator-0" -> 0, "a-b-3" -> 3). An empty POD_NAME is
// accepted only with a single replica (local run). A name without a numeric
// suffix, a negative ordinal or an ordinal >= replicas is an error.
func ParseOrdinal(podName string, replicas int) (int, error) {
	if replicas < 1 {
		return 0, fmt.Errorf("simulator: SIM_REPLICAS must be >= 1, got %d", replicas)
	}
	if podName == "" {
		if replicas == 1 {
			return 0, nil
		}
		return 0, fmt.Errorf("simulator: POD_NAME is required when SIM_REPLICAS=%d", replicas)
	}
	idx := strings.LastIndexByte(podName, '-')
	if idx < 0 || idx == len(podName)-1 {
		return 0, fmt.Errorf("simulator: invalid POD_NAME %q: missing ordinal suffix", podName)
	}
	ordinal, err := strconv.Atoi(podName[idx+1:])
	if err != nil || ordinal < 0 {
		return 0, fmt.Errorf("simulator: invalid POD_NAME %q: ordinal is not a non-negative integer", podName)
	}
	if ordinal >= replicas {
		return 0, fmt.Errorf("simulator: POD_NAME %q: ordinal %d >= SIM_REPLICAS %d", podName, ordinal, replicas)
	}
	return ordinal, nil
}

// Owns reports whether this pod owns the entity with the given id. The single
// rule of the whole project is id % replicas == ordinal (CHANGES.md C22);
// ids start at 1, so with 3 replicas pod 0 owns 3, 6, 9...
func Owns(id, replicas, ordinal int) bool {
	if replicas < 1 || id < 1 {
		return false
	}
	return id%replicas == ordinal
}

// OwnedIDs returns, in increasing order, the ids in [1, max] owned by the pod.
func OwnedIDs(max, replicas, ordinal int) []int {
	if max <= 0 || replicas < 1 {
		return nil
	}
	ids := make([]int, 0, max/replicas+1)
	for id := 1; id <= max; id++ {
		if Owns(id, replicas, ordinal) {
			ids = append(ids, id)
		}
	}
	return ids
}
