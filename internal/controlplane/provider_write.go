package controlplane

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/starprince1234/Nebula-api/internal/beichen"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/provider"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/providercredential"
)

type ProviderCredentialChange struct {
	ID         *uuid.UUID `json:"id"`
	Remove     bool       `json:"remove"`
	Label      string     `json:"label"`
	GroupHint  *string    `json:"group_hint"`
	Credential *string    `json:"credential"`
	Status     *string    `json:"status"`
}

func providerWriteError(err error, message string) error {
	if ent.IsConstraintError(err) {
		return domain.NewError(domain.CodeNameConflict, message)
	}
	return domain.WrapError(domain.CodeDependencyUnavailable, message, err)
}

func providerDeleteError(err error, message string) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return domain.NewError(domain.CodeInvalidTransition, "供应商或 Key 有关联历史，请改为停用")
	}
	return domain.WrapError(domain.CodeDependencyUnavailable, message, err)
}

func lockProvider(ctx context.Context, client *ent.Client, id uuid.UUID) (*ent.Provider, error) {
	row, err := client.Provider.Query().Where(provider.IDEQ(id)).ForUpdate().Only(ctx)
	if ent.IsNotFound(err) {
		return nil, domain.NewError(domain.CodeNotFound, "provider not found")
	}
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "lock provider", err)
	}
	return row, nil
}

func (s *Service) writeProvider(ctx context.Context, id uuid.UUID, input ProviderInput, materialize bool) (ProviderView, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if input.Credential != nil && input.Credentials != nil {
		return ProviderView{}, domain.NewError(domain.CodeValidation, "credential 和 credentials 只能提交一种")
	}
	tx, err := s.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return ProviderView{}, domain.WrapError(domain.CodeDependencyUnavailable, "start provider write", err)
	}
	defer tx.Rollback()
	client := ent.ClientForSQLTx(tx)
	var before *ent.Provider
	var keys []*ent.ProviderCredential
	if id != uuid.Nil {
		before, err = lockProvider(ctx, client, id)
		if err != nil {
			return ProviderView{}, err
		}
		keys, err = before.QueryCredentials().Order(ent.Asc(providercredential.FieldLabel)).All(ctx)
		if err != nil {
			return ProviderView{}, domain.WrapError(domain.CodeDependencyUnavailable, "list provider credentials", err)
		}
	}
	name, baseURL, status, err := providerFields(before, input)
	if err != nil {
		return ProviderView{}, err
	}
	north := catalog.IsBeichenBaseURL(baseURL)
	if before != nil && catalog.IsBeichenBaseURL(before.BaseURL) != north && len(keys) > 0 {
		return ProviderView{}, domain.NewError(domain.CodeInvalidTransition, "已有凭据的供应商不能切换到或离开北辰地址")
	}
	if north && (input.Credentials != nil || before != nil && input.Credential != nil) {
		return ProviderView{}, domain.NewError(domain.CodeInvalidTransition, "请在北辰渠道向导登记或更换 Key")
	}
	changes := input.Credentials
	if input.Credential != nil {
		change := ProviderCredentialChange{Label: "default", Credential: input.Credential}
		if before != nil {
			if len(keys) != 1 {
				return ProviderView{}, domain.NewError(domain.CodeValidation, "请用 credentials 指定需要更换的 Key")
			}
			change.ID, change.Label = &keys[0].ID, ""
		}
		changes = []ProviderCredentialChange{change}
	}
	if (before == nil || input.Credentials != nil) && len(changes) == 0 && len(keys) == 0 {
		return ProviderView{}, domain.NewError(domain.CodeValidation, "provider must keep at least one key")
	}
	hostChanged := before != nil && providerOrigin(before.BaseURL) != providerOrigin(baseURL)
	if err := validateProviderCredentialChanges(keys, changes, hostChanged); err != nil {
		return ProviderView{}, err
	}
	if hostChanged {
		oldSecrets := make(map[string]bool, len(keys))
		for _, key := range keys {
			if plain, err := s.security.DecryptCredential(key.CredentialCiphertext); err == nil {
				oldSecrets[strings.TrimSpace(plain)] = true
			}
		}
		for _, change := range changes {
			if change.Credential != nil && oldSecrets[strings.TrimSpace(*change.Credential)] {
				return ProviderView{}, domain.NewError(domain.CodeValidation, "新主机须使用新密钥，不能沿用原主机的 Key")
			}
		}
	}
	var protected []*ent.Model
	if before != nil && before.Status == provider.StatusActive &&
		(status == provider.StatusInactive || before.BaseURL != baseURL || len(changes) > 0) {
		protected, err = s.lockProviderDispatchableModels(ctx, client, id)
		if err != nil {
			return ProviderView{}, err
		}
	}
	row := before
	switch {
	case before == nil:
		row, err = client.Provider.Create().SetName(name).SetBaseURL(baseURL).SetStatus(status).Save(ctx)
	case name != before.Name || baseURL != before.BaseURL || status != before.Status:
		row, err = before.Update().SetName(name).SetBaseURL(baseURL).SetStatus(status).Save(ctx)
	}
	if err != nil {
		return ProviderView{}, providerWriteError(err, "provider name already exists")
	}
	for _, change := range changes {
		if change.Remove {
			if err := deleteProviderKey(ctx, client, *change.ID); err != nil {
				return ProviderView{}, err
			}
		}
	}
	changed := make(map[uuid.UUID]bool)
	for _, change := range changes {
		if change.Remove {
			continue
		}
		key, err := s.writeProviderKey(ctx, client, row.ID, change)
		if err != nil {
			return ProviderView{}, err
		}
		changed[key.ID] = true
	}
	rows, err := row.QueryCredentials().Order(ent.Asc(providercredential.FieldLabel)).All(ctx)
	if err != nil {
		return ProviderView{}, domain.WrapError(domain.CodeDependencyUnavailable, "read saved provider credentials", err)
	}
	view := providerViewWithCredentials(row, rows)
	var total int
	var scanned bool
	scanAt := s.now().UTC()
	refreshAll := shouldSyncProviderCatalog(before, row, input)
	for _, key := range rows {
		if key.Status == providercredential.StatusInactive && changed[key.ID] {
			if err := catalog.DeactivateCredentialCatalog(ctx, client, key.ID); err != nil {
				return ProviderView{}, domain.WrapError(domain.CodeDependencyUnavailable, "deactivate provider catalog", err)
			}
		}
		if north || status != provider.StatusActive || key.Status != providercredential.StatusActive ||
			(!refreshAll && !changed[key.ID]) {
			continue
		}
		entries, err := s.readOrdinaryProviderCatalog(ctx, baseURL, key, false)
		if err != nil {
			return ProviderView{}, err
		}
		count, err := catalog.ReplaceCredentialEntries(ctx, tx, row.ID, key.ID, entries, scanAt)
		if err == nil {
			err = catalog.RecordOrdinaryCatalogSuccess(ctx, tx, key.ID, scanAt)
		}
		if err == nil && materialize {
			err = catalog.MaterializeCredentialModels(ctx, client, row.ID, key.ID, entries, false, true)
		}
		if err != nil {
			return ProviderView{}, domain.WrapError(domain.CodeDependencyUnavailable, "store provider catalog", err)
		}
		total += count
		scanned = true
	}
	if err := s.requireRemainingModelRoutes(ctx, client, protected); err != nil {
		return ProviderView{}, err
	}
	if len(keys) > 0 && len(rows) == 0 {
		return ProviderView{}, domain.NewError(domain.CodeValidation, "provider must keep at least one key")
	}
	if err := tx.Commit(); err != nil {
		return ProviderView{}, domain.WrapError(domain.CodeDependencyUnavailable, "commit provider write", err)
	}
	if scanned {
		view.LastCatalogSync = &ProviderCatalogSyncView{
			ProviderID: row.ID.String(), Provider: name, Synced: total, SyncedAt: scanAt.Format(time.RFC3339),
		}
	}
	return view, nil
}

func providerFields(before *ent.Provider, input ProviderInput) (string, string, provider.Status, error) {
	name, baseURL, state := input.Name, input.BaseURL, string(provider.StatusActive)
	if before != nil {
		if name == "" {
			name = before.Name
		}
		if baseURL == "" {
			baseURL = before.BaseURL
		}
		state = string(before.Status)
	}
	name, err := ValidateName(name, 128)
	if err != nil {
		return "", "", "", err
	}
	if before == nil || input.BaseURL != "" {
		baseURL, err = ValidateBaseURL(baseURL)
		if err != nil {
			return "", "", "", err
		}
		if before != nil && catalog.IsBeichenBaseURL(before.BaseURL) && catalog.IsBeichenBaseURL(baseURL) {
			baseURL = before.BaseURL
		}
	}
	state, err = resourceStatus(input.Status, state)
	return name, baseURL, provider.Status(state), err
}

func providerOrigin(value string) string {
	u, err := url.Parse(value)
	if err != nil {
		return value
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

func shouldSyncProviderCatalog(before, after *ent.Provider, input ProviderInput) bool {
	return after.Status == provider.StatusActive && (before == nil || before.Status != provider.StatusActive ||
		input.BaseURL != "" && before.BaseURL != after.BaseURL)
}

func validateProviderCredentialChanges(keys []*ent.ProviderCredential, changes []ProviderCredentialChange, hostChanged bool) error {
	known := make(map[uuid.UUID]bool, len(keys))
	for _, key := range keys {
		known[key.ID] = true
	}
	replaced := 0
	for _, change := range changes {
		if change.ID == nil {
			if change.Remove || change.Credential == nil || change.Label == "" {
				return domain.NewError(domain.CodeValidation, "新 Key 需要名称和密钥")
			}
			continue
		}
		if !known[*change.ID] {
			return domain.NewError(domain.CodeValidation, "Key 不属于当前供应商或重复提交")
		}
		delete(known, *change.ID)
		if change.Remove {
			if change.Label != "" || change.GroupHint != nil || change.Credential != nil || change.Status != nil {
				return domain.NewError(domain.CodeValidation, "同一 Key 不能同时删除和修改")
			}
		}
		if change.Remove || change.Credential != nil {
			replaced++
		}
	}
	if hostChanged && replaced != len(keys) {
		return domain.NewError(domain.CodeValidation, "更换供应商主机时，请为每把保留的 Key 填写新密钥，或移除旧 Key")
	}
	return nil
}

func (s *Service) writeProviderKey(ctx context.Context, client *ent.Client, owner uuid.UUID, change ProviderCredentialChange) (*ent.ProviderCredential, error) {
	label := change.Label
	var err error
	if label != "" {
		label, err = ValidateName(label, 128)
		if err != nil {
			return nil, err
		}
	}
	status, err := resourceStatus(change.Status, string(providercredential.StatusActive))
	if err != nil {
		return nil, err
	}
	var ciphertext []byte
	if change.Credential != nil {
		ciphertext, err = s.security.EncryptCredential(*change.Credential)
		if err != nil {
			return nil, domain.NewError(domain.CodeValidation, err.Error())
		}
	}
	var group *string
	if change.GroupHint != nil {
		clean := strings.TrimSpace(*change.GroupHint)
		if len([]rune(clean)) > 128 {
			return nil, domain.NewError(domain.CodeValidation, "渠道分组提示最多 128 个字符")
		}
		if clean != "" {
			group = &clean
		}
	}
	var key *ent.ProviderCredential
	if change.ID == nil {
		key, err = client.ProviderCredential.Create().SetProviderID(owner).SetLabel(label).
			SetCredentialCiphertext(ciphertext).SetNillableGroupHint(group).SetStatus(providercredential.Status(status)).Save(ctx)
	} else {
		update := client.ProviderCredential.UpdateOneID(*change.ID)
		if label != "" {
			update.SetLabel(label)
		}
		if change.GroupHint != nil {
			update.ClearGroupHint().SetNillableGroupHint(group)
		}
		if change.Status != nil {
			update.SetStatus(providercredential.Status(status))
		}
		if change.Credential != nil {
			update.SetCredentialCiphertext(ciphertext)
		}
		key, err = update.Save(ctx)
	}
	if err != nil {
		return nil, providerWriteError(err, "credential label already exists for this provider")
	}
	return key, nil
}

func deleteProviderKey(ctx context.Context, client *ent.Client, key uuid.UUID) error {
	if _, err := client.ModelBinding.Delete().Where(modelbinding.CredentialIDEQ(key)).Exec(ctx); err != nil {
		return providerDeleteError(err, "delete credential bindings")
	}
	if err := client.ProviderCredential.DeleteOneID(key).Exec(ctx); err != nil {
		return providerDeleteError(err, "delete provider credential")
	}
	return nil
}

func retireBeichenCredential(ctx context.Context, tx *sql.Tx, key uuid.UUID) error {
	_, err := tx.ExecContext(ctx, `UPDATE provider_credentials
SET status='inactive',retired_at=statement_timestamp(),updated_at=statement_timestamp()
WHERE id=$1 AND status='active'`, key)
	if err == nil {
		err = beichen.RetireCredentialCatalogTx(ctx, tx, key)
	}
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "停用北辰 Key 失败", err)
	}
	return nil
}
