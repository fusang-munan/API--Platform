package usage

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// RecordUpstreamRouteRejection saves a gateway-observed pre-generation
// rejection in the same probe evidence the Beichen route gate reads. A 401 or
// 403 immediately blocks that Key/model/protocol combination on the next
// dispatch, while the requested sweep re-verifies it through the normal probe
// runner. The write is intentionally separate from call finalization so a
// health failure can never change the client-visible outcome or the charge.
func (s *Store) RecordUpstreamRouteRejection(ctx context.Context, providerID, credentialID uuid.UUID, model, protocol string, status int, duration time.Duration) error {
	if s == nil || s.db == nil {
		return errors.New("usage store is not configured")
	}
	model = strings.TrimSpace(model)
	protocol = strings.TrimSpace(protocol)
	if providerID == uuid.Nil || credentialID == uuid.Nil || model == "" || len([]rune(model)) > 256 || protocol == "" {
		return errors.New("upstream route identity is incomplete")
	}
	if status < 100 || status > 599 {
		return errors.New("upstream status is out of range")
	}
	failure := "model_not_found"
	if status == 401 || status == 403 {
		failure = "credential_invalid"
	}
	millis := duration.Milliseconds()
	if millis < 0 {
		millis = 0
	}
	if _, err := s.db.ExecContext(ctx, `
INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,error_code,duration_ms,checked_at,detail)
VALUES($1,$2,$3,$4,$5,'http_error',$6,clock_timestamp(),
  jsonb_build_object('failure_code',$7::text,'gateway_rejected',true))
ON CONFLICT (provider_id,credential_id,model,protocol) DO UPDATE SET
  status_code=EXCLUDED.status_code,error_code=EXCLUDED.error_code,
  duration_ms=EXCLUDED.duration_ms,checked_at=EXCLUDED.checked_at,detail=EXCLUDED.detail
WHERE upstream_probes.checked_at<EXCLUDED.checked_at`,
		providerID, credentialID, model, protocol, status, millis, failure); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO beichen_probe_jobs AS job(provider_id,requested_at)
VALUES($1,clock_timestamp())
ON CONFLICT (provider_id) DO UPDATE SET requested_at=COALESCE(job.requested_at,clock_timestamp())`, providerID)
	return err
}
