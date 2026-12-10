package sqlite

import (
	"context"
	"encoding/json"
	"fmt"
	"molr.ai/runtime/internal/persistence"
)

func migrateSandboxMethod(ctx context.Context, tx persistence.Tx) error {
	return migrateRows(ctx, tx, "sandbox.connections", func(row persistence.Record) error {
		var record map[string]json.RawMessage
		if err := json.Unmarshal(row.Data, &record); err != nil {
			return err
		}
		var view map[string]json.RawMessage
		if err := json.Unmarshal(record["View"], &view); err != nil {
			return err
		}
		if view == nil {
			return fmt.Errorf("invalid saved sandbox view")
		}
		view["Method"] = json.RawMessage(`"https"`)
		data, err := json.Marshal(view)
		if err != nil {
			return err
		}
		record["View"] = data
		return tx.Put(ctx, "sandbox.connections", row.Key, record)
	})
}
