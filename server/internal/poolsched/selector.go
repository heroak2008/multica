package poolsched

import (
	"encoding/json"
	"fmt"
	"strings"
)

// DefaultPool is the pool every runtime lives in unless the daemon pins one.
// It duplicates daemon.DefaultPool's value on purpose: server-side code must
// not import the daemon package (the daemon binary links far heavier
// dependencies), and the string is a stable contract both sides hardcode.
const DefaultPool = "default"

// ParseRuntimeSelector decodes agent_task_queue.runtime_selector. nil, empty
// and all-whitespace input yield the zero RuntimeSelector ("any default-pool
// online runtime"), not an error — a NULL column is the normal pre-pool state
// of every existing task. Any other decoding failure is an error; the caller
// fails the claim rather than guessing at a constraint set.
func ParseRuntimeSelector(raw []byte) (RuntimeSelector, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return RuntimeSelector{}, nil
	}
	var sel RuntimeSelector
	if err := json.Unmarshal([]byte(trimmed), &sel); err != nil {
		return RuntimeSelector{}, fmt.Errorf("poolsched: invalid runtime_selector: %w", err)
	}
	return sel, nil
}

// SelectorPool returns the pool a selector addresses, normalizing empty to
// DefaultPool — identical to agent_task_queue.pool's column default, so a
// selector and the denormalized column always agree.
func SelectorPool(sel RuntimeSelector) string {
	if sel.Pool == "" {
		return DefaultPool
	}
	return sel.Pool
}
