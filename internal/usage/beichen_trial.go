package usage

import (
	"context"
	"database/sql"
	"errors"
	"math/big"
	"time"

	"github.com/google/uuid"
)

// BeichenTrialModel is the dispatch-time quote total for one credential and
// upstream model. Credits include the school multiplier and precede any cap.
type BeichenTrialModel struct {
	CredentialID uuid.UUID
	Model        string
	Calls        int64
	Unpriced     int64
	Credits      *big.Rat
}

// BeichenTrialCredits prices every call in the window with the same evaluator
// that books receipts, settlements and previews. A recorded base is reused;
// otherwise the call's stored counters are evaluated against its dispatch
// quote. Calls that cannot be priced are counted, never shown as zero.
func BeichenTrialCredits(ctx context.Context, tx *sql.Tx, providerID uuid.UUID, start, end time.Time) ([]BeichenTrialModel, error) {
	return beichenTrialCredits(ctx, tx, providerID, start, end, nil)
}

// BeichenTrialCreditsInDates restricts the same dispatch quote evaluation to
// the given Beijing ledger days. Reconciliation uses this for a comparable
// subset without inventing a second price path.
func BeichenTrialCreditsInDates(ctx context.Context, tx *sql.Tx, providerID uuid.UUID, start, end time.Time, dates []string) ([]BeichenTrialModel, error) {
	return beichenTrialCredits(ctx, tx, providerID, start, end, dates)
}

func beichenTrialCredits(ctx context.Context, tx *sql.Tx, providerID uuid.UUID, start, end time.Time, dates []string) ([]BeichenTrialModel, error) {
	var provider any
	if providerID != uuid.Nil {
		provider = providerID
	}
	var dateArg any
	if len(dates) != 0 {
		dateArg = dates
	}
	rows, err := tx.QueryContext(ctx, `SELECT c.id,
		COALESCE(c.beichen_dispatch_credential_id,c.provider_credential_id),
		COALESCE(c.beichen_dispatch_model,c.upstream_model_name),
		c.prompt_tokens,c.completion_tokens,c.total_tokens,c.cache_hit_tokens,c.cache_miss_tokens,
		c.cache_write_tokens,c.reasoning_tokens,c.tool_prompt_tokens,c.usage_state,COALESCE(c.usage_reason,''),
		COALESCE(c.beichen_base_credits,(c.pricing_detail->>'base_credits')::numeric)::text,
		COALESCE(c.beichen_school_multiplier,1)::text,
		CASE WHEN COALESCE(c.pricing_detail->>'cache_write_5m_tokens','') ~ '^[0-9]+$'
		  THEN (c.pricing_detail->>'cache_write_5m_tokens')::bigint END,
		CASE WHEN COALESCE(c.pricing_detail->>'cache_write_1h_tokens','') ~ '^[0-9]+$'
		  THEN (c.pricing_detail->>'cache_write_1h_tokens')::bigint END
		FROM gateway_calls c
		WHERE COALESCE(c.beichen_dispatch_credential_id,c.provider_credential_id) IS NOT NULL
		  AND COALESCE(c.beichen_dispatch_model,c.upstream_model_name) <> ''
		  AND (c.beichen_dispatch_kind='beichen' OR c.binding_id IS NOT NULL)
		  AND COALESCE(c.beichen_price_at,c.beichen_dispatch_at,c.sent_at) >= $2
		  AND COALESCE(c.beichen_price_at,c.beichen_dispatch_at,c.sent_at) < $3
		  AND ($4::text[] IS NULL OR (COALESCE(c.beichen_price_at,c.beichen_dispatch_at,c.sent_at)
		    AT TIME ZONE 'Asia/Shanghai')::date = ANY($4::text[]::date[]))
		  AND c.outcome <> 'pending'
		  AND ($1::uuid IS NULL OR c.provider_id=$1 OR EXISTS (SELECT 1 FROM provider_credentials pc
		    WHERE pc.id=COALESCE(c.beichen_dispatch_credential_id,c.provider_credential_id) AND pc.provider_id=$1))
		ORDER BY c.id`, provider, start, end, dateArg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type key struct {
		credential uuid.UUID
		model      string
	}
	type trialCall struct {
		id               uuid.UUID
		credential       uuid.UUID
		model            string
		metrics          CallMetrics
		stored           sql.NullString
		schoolMultiplier string
	}
	var calls []trialCall
	for rows.Next() {
		var call trialCall
		var usageReason string
		var usageState sql.NullString
		if err := rows.Scan(&call.id, &call.credential, &call.model,
			&call.metrics.PromptTokens, &call.metrics.CompletionTokens, &call.metrics.TotalTokens,
			&call.metrics.CacheHitTokens, &call.metrics.CacheMissTokens, &call.metrics.CacheWriteTokens,
			&call.metrics.ReasoningTokens, &call.metrics.ToolPromptTokens, &usageState, &usageReason,
			&call.stored, &call.schoolMultiplier,
			&call.metrics.cacheWrite5m, &call.metrics.cacheWrite1h); err != nil {
			return nil, err
		}
		call.metrics.State, call.metrics.UsageReason = UsageState(usageState.String), usageReason
		calls = append(calls, call)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	items := map[key]*BeichenTrialModel{}
	order := []key{}
	for _, call := range calls {
		k := key{call.credential, call.model}
		item := items[k]
		if item == nil {
			item = &BeichenTrialModel{CredentialID: call.credential, Model: call.model}
			items[k] = item
			order = append(order, k)
		}
		item.Calls++
		var base string
		if call.stored.Valid {
			base = call.stored.String
		} else {
			charge, _, _, err := quoteBeichenCall(ctx, tx, call.id, call.metrics, false)
			if errors.Is(err, sql.ErrNoRows) {
				item.Unpriced++
				continue
			}
			if err != nil {
				return nil, err
			}
			base = charge.base
		}
		if base == "" {
			item.Unpriced++
			continue
		}
		value, ok := new(big.Rat).SetString(base)
		school, schoolOK := new(big.Rat).SetString(call.schoolMultiplier)
		if !ok || !schoolOK {
			item.Unpriced++
			continue
		}
		if item.Credits == nil {
			item.Credits = new(big.Rat)
		}
		item.Credits.Add(item.Credits, value.Mul(value, school))
	}
	result := make([]BeichenTrialModel, 0, len(order))
	for _, k := range order {
		result = append(result, *items[k])
	}
	return result, nil
}
