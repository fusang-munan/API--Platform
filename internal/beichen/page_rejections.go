package beichen

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
)

const (
	pageStageArchive = "archive"
	pageStageReceipt = "receipt"
)

type pageRejectionStore interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// A malformed website row is recorded without preventing valid rows on the
// same page from being archived or matched. A later valid version resolves it.
func recordPageRows(ctx context.Context, db pageRejectionStore, credential uuid.UUID, stage string, page int,
	data receiptPage) error {
	type validRow struct {
		ID     int64 `json:"id"`
		UserID int64 `json:"user_id"`
		KeyID  int64 `json:"key_id"`
	}
	valid := make([]validRow, 0, len(data.PageRows))
	for _, row := range data.PageRows {
		if row.Valid {
			valid = append(valid, validRow{row.Row.ID, row.Row.UserID, row.Row.KeyID})
		}
	}
	if len(valid) > 0 {
		encoded, err := json.Marshal(valid)
		if err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `
UPDATE beichen_page_rejections rejected SET resolved_at=clock_timestamp()
FROM jsonb_to_recordset($3::jsonb) AS valid(id bigint,user_id bigint,key_id bigint)
WHERE rejected.stage=$1 AND rejected.credential_id=$2 AND rejected.resolved_at IS NULL
  AND rejected.row_id=valid.id AND rejected.upstream_user_id=valid.user_id
  AND rejected.upstream_key_id=valid.key_id`,
			stage, credential, string(encoded)); err != nil {
			return err
		}
	}
	for _, rejection := range data.Rejections {
		row := rejection.Row
		result, err := db.ExecContext(ctx, `
INSERT INTO beichen_page_rejections AS prior
 (stage,provider_id,credential_id,upstream_user_id,upstream_key_id,row_id,page,item_index,model,occurred_at,
  reason_code,row_digest)
SELECT $1,c.provider_id,c.id,$2,$3,NULLIF($4::bigint,0),$5,$6,NULLIF($7,''),$8::timestamptz,
  $9,$10
FROM provider_credentials c WHERE c.id=$11
ON CONFLICT (stage,credential_id,upstream_key_id,upstream_user_id,row_digest) DO UPDATE SET
 page=EXCLUDED.page,item_index=EXCLUDED.item_index,model=EXCLUDED.model,occurred_at=EXCLUDED.occurred_at,
 reason_code=EXCLUDED.reason_code,attempts=prior.attempts+1,last_seen_at=clock_timestamp(),
 next_attempt=clock_timestamp()+interval '1 minute',resolved_at=NULL`,
			stage, row.UserID, row.KeyID, row.ID, page, rejection.Index, row.Model, row.CreatedAt,
			rejection.ReasonCode, rejection.Digest[:], credential)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return errors.New("北辰坏行所属凭据不存在")
		}
	}
	return nil
}

func unresolvedPageRejections(ctx context.Context, db pageRejectionStore, credential uuid.UUID,
	stage string) (int64, string, error) {
	var count int64
	var reasons string
	err := db.QueryRowContext(ctx, `
SELECT count(*),COALESCE(string_agg(DISTINCT reason_code,',' ORDER BY reason_code),'')
FROM beichen_page_rejections
WHERE credential_id=$1 AND stage=$2 AND resolved_at IS NULL`, credential, stage).Scan(&count, &reasons)
	return count, reasons, err
}
