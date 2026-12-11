package beichen

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/domain"
	security "github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
)

const (
	origin          = "https://api.beichenapi.com"
	dayLayout       = "2006-01-02"
	maxRate   int64 = 1_000_000_000_000
	// The predicate only matches spellings which the fixed-origin client can handle.
	beichenProvider = "lower(btrim(p.base_url)) IN ('https://api.beichenapi.com','https://api.beichenapi.com/','https://api.beichenapi.com/v1','https://api.beichenapi.com/v1/')"
)

var beijing = time.FixedZone("Asia/Shanghai", 8*60*60)

type Rates struct {
	Input      *int64 `json:"input"`
	Output     *int64 `json:"output"`
	CacheRead  *int64 `json:"cache_read"`
	CacheWrite *int64 `json:"cache_write"`
}

type PriceInput struct {
	Mode  string `json:"mode"`
	Rates *Rates `json:"rates,omitempty"`
}

type CredentialRef struct {
	CredentialID uuid.UUID `json:"credential_id"`
	Label        string    `json:"label"`
}

type Service struct {
	db             *sql.DB
	crypto         *security.Manager
	client         *http.Client
	probeClient    *http.Client
	now            func() time.Time
	panelToken     string
	panelFallback  string
	panelGroups    map[uuid.UUID]int64
	webAccount     *webSession
	webSessionErr  error
	localLogin     *LocalLoginStore
	sharedPanel    *LocalPanelConfig
	sharedPanelErr error
}

func New(db *sql.DB, crypto *security.Manager) *Service {
	return &Service{db: db, crypto: crypto, client: newClient(), probeClient: newProbeClient(), now: time.Now}
}

func invalid(message string) error {
	return domain.NewError(domain.CodeValidation, message)
}

func unavailable(message string, err error) error {
	return domain.WrapError(domain.CodeDependencyUnavailable, message, err)
}

func validModel(model string) bool {
	return model != "" && strings.TrimSpace(model) == model && utf8.ValidString(model) &&
		utf8.RuneCountInString(model) <= 256 && strings.IndexFunc(model, unicode.IsControl) == -1
}

func validRates(r *Rates) bool {
	if r == nil || r.Input == nil || r.Output == nil {
		return false
	}
	for _, rate := range []*int64{r.Input, r.Output, r.CacheRead, r.CacheWrite} {
		if rate != nil && (*rate < 0 || *rate > maxRate) {
			return false
		}
	}
	return true
}

func dayStart(day string) (time.Time, error) {
	t, err := time.ParseInLocation(dayLayout, day, beijing)
	if err != nil || t.Format(dayLayout) != day || t.Year() < 2000 {
		return time.Time{}, invalid("日期须为 YYYY-MM-DD，年份须为 2000 年或以后")
	}
	return t, nil
}

const lockCredentialSQL = `
SELECT c.id FROM provider_credentials c JOIN providers p ON p.id = c.provider_id
WHERE p.id = $1 AND c.id = $2 AND ` + beichenProvider + `
FOR SHARE OF p FOR NO KEY UPDATE OF c`

func (s *Service) lockCredential(ctx context.Context, tx *sql.Tx, providerID, credentialID uuid.UUID) error {
	err := tx.QueryRowContext(ctx, lockCredentialSQL, providerID, credentialID).Scan(&credentialID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NewError(domain.CodeNotFound, "北辰凭据不存在或不属于该供应商")
	}
	return err
}

func (s *Service) write(ctx context.Context, providerID, credentialID uuid.UUID, action func(*sql.Tx) error) error {
	if providerID == uuid.Nil || credentialID == uuid.Nil {
		return invalid("需要供应商和凭据 ID")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return unavailable("开启北辰数据事务失败", err)
	}
	defer tx.Rollback()
	if err = s.lockCredential(ctx, tx, providerID, credentialID); err == nil {
		err = action(tx)
	}
	if err == nil {
		err = tx.Commit()
	}
	var appErr *domain.Error
	if err != nil && !errors.As(err, &appErr) {
		return unavailable("保存北辰数据失败", err)
	}
	return err
}

// writeWithPrice runs a price change and then moves its effective timestamp
// past the commit. A price sampled before COMMIT is invisible to other
// sessions until COMMIT, so settlement could otherwise apply it to a request
// that started before the change. Staging after the transaction's deadline
// keeps the old price in force if immediate publication fails.
func (s *Service) writeWithPrice(ctx context.Context, providerID, credentialID uuid.UUID, action func(*sql.Tx, *[]int64) error) error {
	if providerID == uuid.Nil || credentialID == uuid.Nil {
		return invalid("需要供应商和凭据 ID")
	}
	tx, err := s.beginTeacherPriceTx(ctx)
	if err != nil {
		return unavailable("开启北辰数据事务失败", err)
	}
	defer tx.Rollback()
	var published []int64
	if err = s.lockCredential(ctx, tx, providerID, credentialID); err == nil {
		err = action(tx, &published)
	}
	if err == nil {
		err = tx.Commit()
	}
	var appErr *domain.Error
	if err != nil && !errors.As(err, &appErr) {
		return unavailable("保存北辰数据失败", err)
	}
	if err == nil {
		s.publishPriceVersions(ctx, published)
	}
	return err
}

func (s *Service) publishPriceVersions(ctx context.Context, ids []int64) {
	if len(ids) == 0 {
		return
	}
	status, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if _, err := s.db.ExecContext(status, `
WITH publish AS (SELECT clock_timestamp() AS at)
UPDATE beichen_price_versions pending
SET effective_at=COALESCE((
  SELECT min(newer.effective_at) FROM beichen_price_versions newer
  WHERE newer.credential_id=pending.credential_id AND newer.model=pending.model
    AND newer.track='school' AND newer.id>pending.id AND newer.effective_at<=publish.at
),publish.at)
FROM publish
WHERE pending.track='school' AND pending.effective_at>publish.at AND EXISTS (
  SELECT 1 FROM beichen_price_versions requested
  WHERE requested.id=ANY($1) AND requested.credential_id=pending.credential_id
    AND requested.model=pending.model AND requested.track='school' AND requested.id>=pending.id
)`, ids); err != nil {
		slog.Warn("北辰价格生效时间发布未完成", "error", err)
	}
}

func (s *Service) beginTeacherPriceTx(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	// Both deployment and the test database use PostgreSQL 17. Bound the
	// entire transaction, including lock waits, below the staging delay.
	if _, err := tx.ExecContext(ctx, "SET LOCAL transaction_timeout = '30s'"); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func stagedTeacherPriceTimestamp(ctx context.Context, tx *sql.Tx) (time.Time, error) {
	var effectiveAt time.Time
	err := tx.QueryRowContext(ctx, "SELECT clock_timestamp() + interval '1 minute'").Scan(&effectiveAt)
	return effectiveAt, err
}

func (s *Service) SetPrice(ctx context.Context, providerID, credentialID, actorID uuid.UUID, model string, input PriceInput) error {
	if actorID == uuid.Nil || !validModel(model) {
		return invalid("需要有效的教师 ID 和模型名")
	}
	if err := validatePriceInput(input); err != nil {
		return err
	}
	return s.writeWithPrice(ctx, providerID, credentialID, func(tx *sql.Tx, published *[]int64) error {
		var exists bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM provider_model_catalog WHERE credential_id = $1 AND model_id::text = $2
			UNION ALL SELECT 1 FROM beichen_price_versions WHERE credential_id = $1 AND model = $2
			UNION ALL SELECT 1 FROM beichen_daily_usage WHERE credential_id = $1 AND model = $2
		)`, credentialID, model).Scan(&exists)
		if err != nil {
			return err
		}
		if !exists {
			return domain.NewError(domain.CodeNotFound, "该北辰凭据下没有此模型")
		}
		var rates Rates
		if input.Rates != nil {
			rates = *input.Rates
		}
		effectiveAt, err := stagedTeacherPriceTimestamp(ctx, tx)
		if err != nil {
			return err
		}
		id, err := savePrice(ctx, tx, credentialID, model, "school", input.Mode, "teacher", &actorID, rates, effectiveAt)
		if err == nil && id != 0 {
			*published = append(*published, id)
		}
		return err
	})
}

func validatePriceInput(input PriceInput) error {
	switch input.Mode {
	case "follow":
		if input.Rates != nil {
			return invalid("跟随模式无须提交校内单价")
		}
	case "manual":
		if !validRates(input.Rates) {
			return invalid("手动单价必须包含非负整数输入价和输出价，单价上限为 1000000000000")
		}
	default:
		return invalid("价格模式须为 follow 或 manual")
	}
	return nil
}

type ModelPriceScope struct {
	Scope                  string      `json:"scope"`
	CredentialIDs          []uuid.UUID `json:"credential_ids"`
	ConfirmedCredentialIDs []uuid.UUID `json:"confirmed_credential_ids"`
}

type ModelPriceFailure struct {
	CredentialID uuid.UUID `json:"credential_id"`
	Code         string    `json:"code"`
	Message      string    `json:"message"`
}

func (s *Service) SetConfirmedModelPrice(ctx context.Context, provider, actor uuid.UUID, model string, input PriceInput, scope ModelPriceScope) (
	[]CredentialRef, []ModelPriceFailure, string, error) {
	if provider == uuid.Nil || actor == uuid.Nil || !validModel(model) || scope.Scope != "all" ||
		len(scope.CredentialIDs) != 0 || len(scope.ConfirmedCredentialIDs) == 0 || len(scope.ConfirmedCredentialIDs) > 200 {
		return nil, nil, "", invalid("请确认 1 至 200 把 Key 的全部定价范围")
	}
	if err := validatePriceInput(input); err != nil {
		return nil, nil, "", err
	}
	if err := checkProvider(ctx, s.db, provider); err != nil {
		return nil, nil, "", err
	}
	applied := []CredentialRef{}
	failures := []ModelPriceFailure{}
	seen := map[uuid.UUID]bool{}
	for _, id := range scope.ConfirmedCredentialIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		saved, err := s.SetModelPrice(ctx, provider, actor, model, input, ModelPriceScope{
			Scope: "credentials", CredentialIDs: []uuid.UUID{id},
		})
		if err != nil {
			var appErr *domain.Error
			if errors.As(err, &appErr) {
				failures = append(failures, ModelPriceFailure{id, appErr.Code, appErr.Message})
			} else {
				failures = append(failures, ModelPriceFailure{id, domain.CodeDependencyUnavailable, "保存此 Key 的价格失败"})
			}
			continue
		}
		applied = append(applied, saved...)
	}
	var inheritanceError string
	if len(applied) > 0 {
		var rates Rates
		if input.Rates != nil {
			rates = *input.Rates
		}
		_, err := s.db.ExecContext(ctx, `
INSERT INTO beichen_model_price_defaults(provider_id,model,actor_id,effective_at,mode,input_rate,output_rate,cache_read_rate,cache_write_rate)
VALUES($1,$2,$3,clock_timestamp(),$4,$5,$6,$7,$8)`, provider, model, actor, input.Mode,
			rates.Input, rates.Output, rates.CacheRead, rates.CacheWrite)
		if err != nil {
			inheritanceError = "已处理所选 Key。未来新增 Key 的定价规则保存失败，请重试。"
		}
	}
	return applied, failures, inheritanceError, nil
}

// SetModelPrice 按凭据 UUID 顺序加锁，以统一生效时间原子保存教师价格。
func (s *Service) SetModelPrice(ctx context.Context, provider, actor uuid.UUID, model string, input PriceInput, scopes ...ModelPriceScope) ([]CredentialRef, error) {
	if provider == uuid.Nil || actor == uuid.Nil || !validModel(model) {
		return nil, invalid("需要有效的供应商、教师 ID 和模型名")
	}
	if err := validatePriceInput(input); err != nil {
		return nil, err
	}
	var scope ModelPriceScope
	switch len(scopes) {
	case 0:
	case 1:
		scope = scopes[0]
	default:
		return nil, invalid("每次只能指定一个定价范围")
	}
	switch scope.Scope {
	case "", "all":
		if len(scope.CredentialIDs) > 0 {
			return nil, invalid("指定渠道时请选择 credentials 定价范围")
		}
	case "credentials":
		if len(scope.CredentialIDs) == 0 {
			return nil, invalid("请至少选择一条定价渠道")
		}
	default:
		return nil, invalid("定价范围须为 all 或 credentials")
	}
	var credentials []CredentialRef
	seen := make(map[uuid.UUID]bool)
	for _, id := range scope.CredentialIDs {
		if id == uuid.Nil {
			return nil, invalid("请指定有效的定价渠道 ID")
		}
		if !seen[id] {
			credentials = append(credentials, CredentialRef{CredentialID: id})
			seen[id] = true
		}
	}
	slices.SortFunc(credentials, func(a, b CredentialRef) int {
		return bytes.Compare(a.CredentialID[:], b.CredentialID[:])
	})

	tx, err := s.beginTeacherPriceTx(ctx)
	if err != nil {
		return nil, unavailable("开启北辰价格事务失败", err)
	}
	defer tx.Rollback()
	if scope.Scope != "credentials" {
		credentials, err = readModelPriceCredentials(ctx, tx, provider, model)
		if err != nil {
			return nil, unavailable("读取北辰模型凭据失败", err)
		}
		if len(credentials) == 0 {
			return nil, domain.NewError(domain.CodeNotFound, "当前北辰目录中没有此模型的凭据")
		}
	}
	lookup := `SELECT k.model_id::text,c.label::text FROM provider_model_catalog k
JOIN provider_credentials c ON c.id=k.credential_id AND c.provider_id=k.provider_id
WHERE k.provider_id=$1 AND k.credential_id=$2 AND k.model_id=$3::citext AND k.status='active'`
	if scope.Scope == "credentials" {
		// An active catalog entry is the candidate route used for initial
		// publication. It can be priced before a school binding is created.
		lookup += ` AND c.status='active' AND EXISTS (SELECT 1 FROM providers p WHERE p.id=k.provider_id AND p.status='active')`
	}
	names := make([]string, len(credentials))
	for i := range credentials {
		if err := s.lockCredential(ctx, tx, provider, credentials[i].CredentialID); err != nil {
			if domain.ErrorCode(err) == domain.CodeNotFound {
				return nil, err
			}
			return nil, unavailable("锁定北辰模型凭据失败", err)
		}
		// 同步也持有凭据锁；取得锁后复核目录，并使用目录中的原始大小写保存价格。
		err := tx.QueryRowContext(ctx, lookup, provider, credentials[i].CredentialID, model).
			Scan(&names[i], &credentials[i].Label)
		if errors.Is(err, sql.ErrNoRows) {
			message := "模型目录已变化，请刷新后重试"
			if scope.Scope == "credentials" {
				message = "所选渠道没有此模型的可用线路，请刷新后重试"
			}
			return nil, domain.NewError(domain.CodeNotFound, message)
		}
		if err != nil {
			return nil, unavailable("复核北辰模型目录失败", err)
		}
	}
	effectiveAt, err := stagedTeacherPriceTimestamp(ctx, tx)
	if err != nil {
		return nil, unavailable("读取北辰价格生效时间失败", err)
	}
	var rates Rates
	if input.Rates != nil {
		rates = *input.Rates
	}
	var published []int64
	for i, credential := range credentials {
		id, err := savePrice(ctx, tx, credential.CredentialID, names[i], "school", input.Mode, "teacher", &actor, rates, effectiveAt)
		if err != nil {
			return nil, unavailable("保存北辰模型价格失败", err)
		}
		if id != 0 {
			published = append(published, id)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, unavailable("保存北辰模型价格失败", err)
	}
	s.publishPriceVersions(ctx, published)
	return credentials, nil
}

func readModelPriceCredentials(ctx context.Context, tx *sql.Tx, provider uuid.UUID, model string) ([]CredentialRef, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.id,c.label::text
FROM provider_model_catalog k
JOIN provider_credentials c ON c.id=k.credential_id AND c.provider_id=k.provider_id
JOIN providers p ON p.id=c.provider_id
WHERE p.id=$1 AND `+beichenProvider+` AND k.status='active' AND k.model_id=$2::citext
ORDER BY c.id`, provider, model)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var credentials []CredentialRef
	for rows.Next() {
		var credential CredentialRef
		if err := rows.Scan(&credential.CredentialID, &credential.Label); err != nil {
			return nil, err
		}
		credentials = append(credentials, credential)
	}
	return credentials, rows.Err()
}

func priceTimestamp(ctx context.Context, tx *sql.Tx) (time.Time, error) {
	// Sample once after locking the credential, so overlapping writes are
	// versioned in lock order and all rows in this batch take effect together.
	var effectiveAt time.Time
	err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&effectiveAt)
	return effectiveAt, err
}

func savePrice(ctx context.Context, tx *sql.Tx, credentialID uuid.UUID, model, track, basis, source string, actor *uuid.UUID, rates Rates, effectiveAt time.Time) (int64, error) {
	// The credential row is locked by the caller. Identical observations do not
	// generate versions, but a teacher or source change is retained in the history.
	var id int64
	err := tx.QueryRowContext(ctx, `
INSERT INTO beichen_price_versions (credential_id, model, track, basis, source, actor_id, input_rate, output_rate, cache_read_rate, cache_write_rate, effective_at)
SELECT $1::uuid, $2::text, $3::text, $4::text, $5::text, $6::uuid,
  $7::bigint, $8::bigint, $9::bigint, $10::bigint, $11::timestamptz
WHERE NOT EXISTS (
  SELECT 1 FROM (
    SELECT basis, source, actor_id, input_rate, output_rate, cache_read_rate, cache_write_rate
    FROM beichen_price_versions WHERE credential_id = $1::uuid AND model = $2::text AND track = $3::text
    ORDER BY CASE WHEN $3::text='school' THEN id END DESC, effective_at DESC, id DESC LIMIT 1
  ) previous
  WHERE ROW(previous.basis, previous.source, previous.actor_id, previous.input_rate, previous.output_rate, previous.cache_read_rate, previous.cache_write_rate)
    IS NOT DISTINCT FROM ROW($4::text, $5::text, $6::uuid, $7::bigint, $8::bigint, $9::bigint, $10::bigint)
) RETURNING id`, credentialID, model, track, basis, source, actor, rates.Input, rates.Output, rates.CacheRead, rates.CacheWrite, effectiveAt).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}
