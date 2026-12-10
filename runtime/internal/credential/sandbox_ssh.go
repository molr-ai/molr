package credential

import (
	"context"
	"molr.ai/runtime/internal/catalog"
	"molr.ai/runtime/internal/core"
	"molr.ai/runtime/internal/persistence"
)

// WithSandboxSSH checks the persisted node, credential and host identity before
// passing login material to the trusted node transport.
func (v *Vault) WithSandboxSSH(ctx context.Context, node, id core.ID, binding string, use func(core.Secret) error) error {
	if node.Validate() != nil || id.Validate() != nil || binding == "" || use == nil || v.options.CheckSandboxSSH == nil {
		return core.NewError(core.Forbidden, "invalid sandbox SSH binding")
	}
	var encrypted EncryptedValue
	err := v.store.Read(ctx, func(ctx context.Context, _ persistence.Tx) error {
		if err := v.options.CheckSandboxSSH(ctx, node, id, binding); err != nil {
			return err
		}
		var err error
		encrypted, err = v.repo.Get(ctx, catalog.Scope, id)
		if err != nil {
			return err
		}
		if encrypted.Metadata.Provider != "sandbox-ssh" || encrypted.Metadata.OwnerID != catalog.Scope {
			return core.NewError(core.Forbidden, "SSH credential required")
		}
		return nil
	})
	if err != nil {
		return err
	}
	secret, err := v.decrypt(encrypted)
	if err != nil {
		return err
	}
	return use(secret)
}

// TestSandboxSSH is the administrator-session-only path for verifying a proposed
// replacement before committing it. The adapter enforces the pinned host identity.
func (v *Vault) TestSandboxSSH(ctx context.Context, p core.Principal, id core.ID, use func(core.Secret) error) error {
	return v.withOwnerSecret(ctx, p, id, "sandbox-ssh", use)
}
