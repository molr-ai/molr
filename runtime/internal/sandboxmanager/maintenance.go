package sandboxmanager

import (
	"context"
	"molr.ai/runtime/internal/core"
)

type maintenanceRequest struct {
	ID     core.ID
	Action string
}

func (m *Manager) maintain(ctx context.Context, q maintenanceRequest) (int, error) {
	if q.ID.Validate() != nil {
		return 0, core.Invalid("id", "valid maintenance ID required")
	}
	m.mu.Lock()
	if q.Action == "status" {
		count := len(m.active)
		m.mu.Unlock()
		return count, nil
	}
	if m.maintenance != "" && m.maintenance != string(q.ID) {
		m.mu.Unlock()
		return 0, core.NewError(core.Conflict, "different maintenance operation in progress")
	}
	switch q.Action {
	case "release":
		m.maintenance = ""
		m.mu.Unlock()
		return 0, nil
	case "drain", "stop", "wait":
	default:
		m.mu.Unlock()
		return 0, core.Invalid("action", "invalid maintenance action")
	}
	m.maintenance = string(q.ID)
	count := len(m.active)
	var cancel []Identity
	if q.Action == "stop" {
		for _, a := range m.active {
			cancel = append(cancel, a.identity)
			a.cancel()
		}
	}
	if count > 0 && m.idle == nil {
		m.idle = make(chan struct{})
	}
	idle := m.idle
	m.mu.Unlock()
	for _, id := range cancel {
		if err := m.Backend.Cancel(ctx, id); err != nil {
			return count, err
		}
	}
	if q.Action == "wait" && idle != nil {
		select {
		case <-idle:
			return 0, nil
		case <-ctx.Done():
			return count, ctx.Err()
		case <-m.closing:
			return count, core.NewError(core.Unavailable, "node stopping")
		}
	}
	return count, nil
}

func (c *Client) Maintain(ctx context.Context, id core.ID, action string) (int, error) {
	var out int
	err := c.call(ctx, "maintenance", maintenanceRequest{id, action}, &out)
	return out, err
}
