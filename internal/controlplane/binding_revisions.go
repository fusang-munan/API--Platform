package controlplane

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"slices"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
)

// bindingRevisions includes inactive rows so that a change to a replacement
// line also invalidates a save based on an older view of that adapter.
func bindingRevisions(bindings []*ent.ModelBinding) map[string]string {
	ordered := slices.Clone(bindings)
	slices.SortFunc(ordered, func(a, b *ent.ModelBinding) int { return bytes.Compare(a.ID[:], b.ID[:]) })
	digests := make(map[string]hash.Hash)
	for _, row := range ordered {
		key := string(row.Adapter)
		digest := digests[key]
		if digest == nil {
			digest = sha256.New()
			digests[key] = digest
		}
		fmt.Fprintf(digest, "%s %d %s %v %q %d\n", row.ID, row.UpdatedAt.UnixNano(),
			row.Status, row.CredentialID, row.UpstreamModelName, row.Priority)
	}
	revisions := make(map[string]string, len(digests))
	for adapter, digest := range digests {
		revisions[adapter] = hex.EncodeToString(digest.Sum(nil))
	}
	return revisions
}

func readBindingRevisions(ctx context.Context, client *ent.Client, modelID uuid.UUID, expected map[string]string) (map[string]string, error) {
	if expected != nil {
		for adapter, revision := range expected {
			if _, err := hex.DecodeString(revision); !validBindingAdapter(adapter) || len(revision) != 2*sha256.Size || err != nil {
				return nil, domain.NewError(domain.CodeValidation, "invalid expected_binding_revisions")
			}
		}
		return expected, nil
	}
	bindings, err := client.ModelBinding.Query().Where(modelbinding.ModelIDEQ(modelID)).All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "read model binding revisions", err)
	}
	return bindingRevisions(bindings), nil
}

// checkBindingRevisions must run with the model row locked. Comparing only
// adapters this write can change lets unrelated protocol edits proceed.
func checkBindingRevisions(ctx context.Context, client *ent.Client, modelID uuid.UUID, expected map[string]string, adapters ...modelbinding.Adapter) error {
	current, err := readBindingRevisions(ctx, client, modelID, nil)
	if err != nil {
		return err
	}
	for _, adapter := range adapters {
		if current[string(adapter)] != expected[string(adapter)] {
			return domain.NewError(domain.CodeInvalidTransition, "模型线路已变化，请刷新模型配置后重试")
		}
	}
	return nil
}
