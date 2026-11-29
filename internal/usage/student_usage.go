package usage

import (
	"context"
	"database/sql"
	"math/big"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/domain"
)

type StudentTokens struct {
	Input      *string `json:"input"`
	Output     *string `json:"output"`
	CacheRead  *string `json:"cache_read"`
	CacheWrite *string `json:"cache_write"`
	Total      *string `json:"total"`
}

type StudentTokenCoverage struct {
	Calls              int64   `json:"calls"`
	KnownCalls         int64   `json:"known_calls"`
	CompleteCalls      int64   `json:"complete_calls"`
	UnclassifiedTokens *string `json:"unclassified_tokens"`
}

type StudentCacheHitCoverage struct {
	SampleCalls              int64   `json:"sample_calls"`
	CacheReadTokens          *string `json:"cache_read_tokens"`
	InputWithCacheReadTokens *string `json:"input_with_cache_read_tokens"`
}

type StudentUsageMetrics struct {
	Tokens               StudentTokens           `json:"tokens"`
	Completeness         string                  `json:"completeness"`
	TokenCoverage        StudentTokenCoverage    `json:"token_coverage"`
	CacheHitRate         *float64                `json:"cache_hit_rate"`
	CacheHitCoverage     StudentCacheHitCoverage `json:"cache_hit_coverage"`
	PendingReviewCalls   int64                   `json:"pending_review_calls"`
	PendingReviewCredits string                  `json:"pending_review_credits"`
}

type StudentModelUsage struct {
	UsageSlice
	StudentUsageMetrics
}

type StudentUsageTotals struct {
	Credits                string  `json:"credits"`
	Calls                  int64   `json:"calls"`
	LegacyAggregateGap     string  `json:"legacy_aggregate_gap"`
	LegacyAggregateGapNote *string `json:"legacy_aggregate_gap_note,omitempty"`
	StudentUsageMetrics
}

type KeyUsage struct {
	ID                     string              `json:"id"`
	Name                   string              `json:"name"`
	Status                 string              `json:"status"`
	Used                   string              `json:"used"`
	Pending                string              `json:"pending"`
	Available              string              `json:"available,omitempty"`
	AvailableEffective     string              `json:"available_effective"`
	ProjectMemberAvailable string              `json:"project_member_available"`
	PendingReview          bool                `json:"pending_review,omitempty"`
	InFlightCredits        string              `json:"in_flight_credits"`
	Calls                  int64               `json:"calls"`
	PendingCalls           int64               `json:"pending_calls"`
	Models                 []StudentModelUsage `json:"models"`
	StudentUsageMetrics
}

type StudentProjectUsage struct {
	ProjectID              string     `json:"project_id"`
	ProjectName            string     `json:"project_name"`
	Quota                  string     `json:"quota"`
	Used                   string     `json:"used"`
	LegacyAggregateGap     string     `json:"legacy_aggregate_gap"`
	LegacyAggregateGapNote *string    `json:"legacy_aggregate_gap_note,omitempty"`
	Pending                string     `json:"pending"`
	Available              string     `json:"available"`
	PendingReview          bool       `json:"pending_review,omitempty"`
	InFlightCredits        string     `json:"in_flight_credits"`
	Calls                  int64      `json:"calls"`
	Keys                   []KeyUsage `json:"keys"`
	StudentUsageMetrics
}

type StudentUsage struct {
	Month    string                `json:"month"`
	Projects []StudentProjectUsage `json:"projects"`
	Totals   StudentUsageTotals    `json:"totals"`
	Models   []StudentModelUsage   `json:"models"`
}

func (s *Store) StudentUsage(ctx context.Context, userID uuid.UUID, month time.Time) (StudentUsage, error) {
	if Month(month).Equal(Month(time.Now())) {
		if err := s.EnsureCurrentBuckets(ctx); err != nil {
			return StudentUsage{}, err
		}
	}
	return s.AggregateStudentUsage(ctx, userID, month)
}

// AggregateStudentUsage reads one student's Beijing ledger month. Callers
// authorize access to userID. The two batched reads share a snapshot with
// each other so a concurrent settlement cannot split the view across states.
func (s *Store) AggregateStudentUsage(ctx context.Context, userID uuid.UUID, month time.Time) (StudentUsage, error) {
	month = Month(month)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return StudentUsage{}, err
	}
	defer func() { _ = tx.Rollback() }()

	view := StudentUsage{
		Month: month.In(shanghai).Format("2006-01"), Projects: []StudentProjectUsage{}, Models: []StudentModelUsage{},
	}
	rollups, err := view.loadRollups(ctx, tx, userID, month)
	if err != nil {
		return StudentUsage{}, err
	}
	currentMonth := month.Equal(Month(time.Now()))
	if err := view.loadBalances(ctx, tx, userID, month, currentMonth, rollups); err != nil {
		return StudentUsage{}, err
	}
	if err := tx.Commit(); err != nil {
		return StudentUsage{}, err
	}
	return view, nil
}

// Use the stored ledger month, which is pinned during admission even when
// the call is dispatched or settled in a later month. Both facts are first
// reduced to one row per project/key/model for this student.
const studentUsageRollupsSQL = `
WITH owned_keys AS (
 SELECT k.id,k.project_id FROM api_keys k WHERE k.owner_user_id=$1
 UNION
 SELECT c.api_key_id,c.project_id FROM monthly_usage_cube c WHERE c.user_id=$1 AND c.month=$2
 UNION
 SELECT c.api_key_id,c.project_id FROM gateway_calls c WHERE c.user_id=$1 AND c.month=$2
), ledger AS (
 SELECT c.project_id,c.api_key_id,c.model_id,c.model_name,
   c.charged_milli+c.charged_milli_remainder AS milli,c.charged_count+c.zero_cost_count AS calls
 FROM monthly_usage_cube c JOIN owned_keys k ON k.id=c.api_key_id AND k.project_id=c.project_id
 WHERE c.user_id=$1 AND c.month=$2
), observations AS (
 SELECT c.project_id,c.api_key_id,c.model_id,max(c.model_name) AS model_name,` + studentUsageObservationStatsSQL + `
 FROM gateway_calls c JOIN owned_keys k ON k.id=c.api_key_id AND k.project_id=c.project_id
` + studentTokenEvidenceSQL + `
 WHERE c.user_id=$1 AND c.month=$2 AND ` + studentUsageObservationFilterSQL + `
 GROUP BY c.project_id,c.api_key_id,c.model_id
), leaves AS (
 SELECT project_id,api_key_id,model_id,COALESCE(l.model_name,o.model_name) AS name,` + studentUsageLeafStatsSQL + `
 FROM ledger l FULL JOIN observations o USING (project_id,api_key_id,model_id)
), rollups AS (
 SELECT project_id,api_key_id,model_id,max(name) AS name,` + studentUsageSumsSQL + `
 FROM leaves
 GROUP BY GROUPING SETS ((project_id,api_key_id,model_id),(project_id,api_key_id),(project_id),(model_id),())
)
SELECT r.project_id,r.api_key_id,r.model_id,COALESCE(m.model_id,r.model_id::text,''),COALESCE(r.name,m.display_name,'') AS name,
` + studentUsageTotalsSQL + `
FROM rollups r LEFT JOIN models m ON m.id=r.model_id
ORDER BY r.milli DESC,name,r.model_id`

type studentRollups struct {
	projects map[uuid.UUID]StudentUsageTotals
	keys     map[uuid.UUID]StudentUsageTotals
	models   map[uuid.UUID][]StudentModelUsage
}

func (v *StudentUsage) loadRollups(ctx context.Context, tx *sql.Tx, userID uuid.UUID, month time.Time) (studentRollups, error) {
	rows, err := tx.QueryContext(ctx, studentUsageRollupsSQL, userID, month)
	if err != nil {
		return studentRollups{}, err
	}
	defer rows.Close()

	rollups := studentRollups{
		projects: make(map[uuid.UUID]StudentUsageTotals), keys: make(map[uuid.UUID]StudentUsageTotals),
		models: make(map[uuid.UUID][]StudentModelUsage),
	}
	for rows.Next() {
		var projectID, keyID, modelID uuid.NullUUID
		var id, name string
		var usage StudentUsageTotals
		if err := rows.Scan(append([]any{&projectID, &keyID, &modelID, &id, &name}, usage.scanFields()...)...); err != nil {
			return studentRollups{}, err
		}
		usage.formatForDisplay()
		switch {
		case modelID.Valid:
			model := StudentModelUsage{UsageSlice: UsageSlice{ID: id, Name: name, Credits: usage.Credits, Calls: usage.Calls},
				StudentUsageMetrics: usage.StudentUsageMetrics}
			if keyID.Valid {
				rollups.models[keyID.UUID] = append(rollups.models[keyID.UUID], model)
			} else {
				v.Models = append(v.Models, model)
			}
		case keyID.Valid:
			rollups.keys[keyID.UUID] = usage
		case projectID.Valid:
			rollups.projects[projectID.UUID] = usage
		default:
			v.Totals = usage
		}
	}
	return rollups, rows.Err()
}

func (m StudentUsageMetrics) forDisplay() StudentUsageMetrics {
	switch {
	case m.TokenCoverage.KnownCalls == 0:
		m.Completeness = "unknown"
	case m.TokenCoverage.CompleteCalls == m.TokenCoverage.Calls:
		m.Completeness = "complete"
	default:
		m.Completeness = "partial"
	}
	if m.PendingReviewCredits == "" {
		m.PendingReviewCredits = "0"
	}
	m.PendingReviewCredits = displayCredits(m.PendingReviewCredits)
	return m
}

// Reserve refreshes the current member bucket's quota from project_members.
// Historical balances keep the quota recorded for that month.
const studentUsageBalancesSQL = `
WITH history_keys AS (
 SELECT h.project_id,h.user_id,h.api_key_id,max(h.project_name) AS project_name,max(h.api_key_name) AS api_key_name
 FROM (
   SELECT project_id,user_id,api_key_id,project_name,api_key_name
   FROM monthly_usage_cube WHERE user_id=$1 AND month=$2
   UNION ALL
   SELECT project_id,user_id,api_key_id,project_name,api_key_name
   FROM gateway_calls WHERE user_id=$1 AND month=$2
 ) h
 GROUP BY h.project_id,h.user_id,h.api_key_id
), scope AS (
 SELECT pm.project_id,pm.user_id,p.name AS project_name,pm.monthly_credit_quota_milli,pm.created_at AS member_created_at,
   k.id AS key_id,k.name AS key_name,k.status AS key_status,k.created_at AS key_created_at
 FROM project_members pm JOIN projects p ON p.id=pm.project_id
 LEFT JOIN api_keys k ON k.project_id=p.id AND k.owner_user_id=pm.user_id
 WHERE pm.user_id=$1
 UNION ALL
 SELECT h.project_id,h.user_id,COALESCE(p.name,h.project_name),pm.monthly_credit_quota_milli,pm.created_at,
   h.api_key_id,COALESCE(k.name,h.api_key_name),COALESCE(k.status,'unknown'),k.created_at
 FROM history_keys h
 LEFT JOIN projects p ON p.id=h.project_id
 LEFT JOIN project_members pm ON pm.project_id=h.project_id AND pm.user_id=h.user_id
 LEFT JOIN api_keys k ON k.id=h.api_key_id AND k.project_id=h.project_id AND k.owner_user_id=h.user_id
 WHERE NOT EXISTS (
   SELECT 1 FROM project_members current_member
   JOIN api_keys current_key ON current_key.project_id=current_member.project_id AND current_key.owner_user_id=current_member.user_id
   WHERE current_member.project_id=h.project_id AND current_member.user_id=h.user_id AND current_key.id=h.api_key_id
 )
)
SELECT s.project_id,COALESCE(s.project_name,''),quota.member_milli,COALESCE(mb.pending_milli,0),
   trim_scale((COALESCE(mb.charged_milli,0)+COALESCE(mb.charged_milli_remainder,0))*0.001)::text,
   trim_scale(((COALESCE(mb.charged_milli,0)+COALESCE(mb.charged_milli_remainder,0))-COALESCE(detail.milli,0))*0.001)::text,
   trim_scale(GREATEST(0,balance.member_milli)*0.001)::text,
   trim_scale(GREATEST(0,CASE WHEN b.id IS NOT NULL OR key_eligibility.approved_month <= date_trunc('month',$2 AT TIME ZONE 'Asia/Shanghai')::date
     THEN LEAST(balance.member_milli,balance.project_milli) ELSE 0 END)*0.001)::text,
   trim_scale(GREATEST(0,CASE WHEN b.id IS NOT NULL OR key_eligibility.approved_month <= date_trunc('month',$2 AT TIME ZONE 'Asia/Shanghai')::date
     THEN balance.member_milli ELSE 0 END)*0.001)::text,
   quota.member_milli>0 OR mb.id IS NOT NULL,
   key_visibility.eligible,
   s.key_id,COALESCE(k.name,s.key_name,''),COALESCE(k.status,s.key_status,'unknown'),COALESCE(b.pending_milli,0),
   trim_scale((COALESCE(b.charged_milli,0)+COALESCE(b.charged_milli_remainder,0))*0.001)::text,
   CASE WHEN b.id IS NOT NULL THEN
     trim_scale(GREATEST(0,b.quota_milli::numeric-b.charged_milli-b.pending_milli-b.charged_milli_remainder)*0.001)::text END
FROM scope s
LEFT JOIN projects p ON p.id=s.project_id
LEFT JOIN project_member_month_credit_buckets mb ON mb.project_id=s.project_id AND mb.user_id=s.user_id AND mb.month=$2
LEFT JOIN project_month_credit_buckets pb ON pb.project_id=s.project_id AND pb.month=$2
LEFT JOIN LATERAL (
 SELECT COALESCE(sum(u.charged_milli+u.charged_milli_remainder),0) AS milli
 FROM monthly_usage_cube u WHERE u.project_id=s.project_id AND u.user_id=s.user_id AND u.month=$2
) detail ON true
LEFT JOIN api_keys k ON k.id=s.key_id AND k.project_id=s.project_id AND k.owner_user_id=s.user_id
LEFT JOIN api_key_month_credit_buckets b ON b.api_key_id=s.key_id AND b.month=$2
LEFT JOIN LATERAL (
 SELECT min(a.created_at) FILTER (WHERE a.action IN ('mentor_approved','teacher_approved')) AS approved_at
 FROM api_key_audits a WHERE a.api_key_id=s.key_id
) approval ON true
CROSS JOIN LATERAL (
 SELECT date_trunc('month',COALESCE(approval.approved_at,s.key_created_at) AT TIME ZONE 'Asia/Shanghai')::date AS approved_month
) key_eligibility
CROSS JOIN LATERAL (
 SELECT $3::boolean OR COALESCE(
   s.member_created_at IS NOT NULL AND s.key_created_at IS NOT NULL
   AND date_trunc('month',s.member_created_at AT TIME ZONE 'Asia/Shanghai')::date <= date_trunc('month',$2 AT TIME ZONE 'Asia/Shanghai')::date
   AND key_eligibility.approved_month <= date_trunc('month',$2 AT TIME ZONE 'Asia/Shanghai')::date,
   false) AS eligible
) key_visibility
CROSS JOIN LATERAL (
 SELECT CASE WHEN $3::boolean THEN COALESCE(s.monthly_credit_quota_milli,0)
   ELSE COALESCE(mb.quota_milli,CASE
     WHEN date_trunc('month',s.member_created_at AT TIME ZONE 'Asia/Shanghai') <= date_trunc('month',$2 AT TIME ZONE 'Asia/Shanghai')
       THEN COALESCE(s.monthly_credit_quota_milli,0) ELSE 0 END) END AS member_milli
) quota
CROSS JOIN LATERAL (
 SELECT quota.member_milli::numeric-COALESCE(mb.charged_milli,0)-COALESCE(mb.pending_milli,0)
   -COALESCE(mb.charged_milli_remainder,0) AS member_milli,
   COALESCE(pb.quota_milli,CASE WHEN date_trunc('month',s.member_created_at AT TIME ZONE 'Asia/Shanghai')
     <= date_trunc('month',$2 AT TIME ZONE 'Asia/Shanghai') THEN COALESCE(p.monthly_credit_quota_milli,0) ELSE 0 END)::numeric-COALESCE(pb.charged_milli,0)
   -COALESCE(pb.pending_milli,0)-COALESCE(pb.charged_milli_remainder,0) AS project_milli
) balance
WHERE s.user_id=$1
ORDER BY s.project_name,s.project_id,s.key_created_at DESC,s.key_id`

func (v *StudentUsage) loadBalances(ctx context.Context, tx *sql.Tx, userID uuid.UUID, month time.Time, currentMonth bool, rollups studentRollups) error {
	rows, err := tx.QueryContext(ctx, studentUsageBalancesSQL, userID, month, currentMonth)
	if err != nil {
		return err
	}
	defer rows.Close()

	var project StudentProjectUsage
	var showProject bool
	for rows.Next() {
		var projectID uuid.UUID
		var keyID uuid.NullUUID
		var projectName, projectUsed, projectGap, memberAvailable, availableEffective, keyMemberAvailable, keyUsed string
		var keyName, keyStatus, keyAvailable sql.NullString
		var projectQuota, projectPending, keyPending int64
		var hasProjectQuota, keyEligible bool
		if err := rows.Scan(&projectID, &projectName, &projectQuota, &projectPending, &projectUsed, &projectGap, &memberAvailable, &availableEffective, &keyMemberAvailable,
			&hasProjectQuota, &keyEligible, &keyID, &keyName, &keyStatus, &keyPending, &keyUsed, &keyAvailable); err != nil {
			return err
		}
		if project.ProjectID != projectID.String() {
			if showProject {
				v.Projects = append(v.Projects, project)
			}
			stats := rollups.projects[projectID]
			project = StudentProjectUsage{
				ProjectID: projectID.String(), ProjectName: projectName,
				Quota: domain.FormatCredits(projectQuota), Used: displayCredits(projectUsed), Available: displayCredits(memberAvailable),
				LegacyAggregateGap: displayCredits(projectGap),
				Pending:            domain.FormatCredits(projectPending), InFlightCredits: domain.FormatCredits(projectPending),
				Calls: stats.Calls, PendingReview: stats.PendingReviewCalls > 0, Keys: []KeyUsage{},
				StudentUsageMetrics: stats.StudentUsageMetrics.forDisplay(),
			}
			if gap, ok := new(big.Rat).SetString(project.LegacyAggregateGap); ok {
				project.LegacyAggregateGapNote = legacyGapNote(gap)
			}
			showProject = hasProjectQuota
		}
		if !keyID.Valid {
			continue
		}
		status := keyStatus.String
		stats, hasHistory := rollups.keys[keyID.UUID]
		active := status == "approved" || status == "active"
		hasRecordedUse := keyPending > 0
		if amount, ok := new(big.Rat).SetString(keyUsed); ok && amount.Sign() != 0 {
			hasRecordedUse = true
		}
		visible := active || hasHistory || hasRecordedUse || status == "inactive"
		// A historical month must not borrow a Key approved or joined later.
		// A ledger row from that month remains visible so old evidence is kept.
		if !currentMonth && !keyEligible && !hasHistory && !hasRecordedUse {
			visible = false
		}
		showProject = showProject || visible
		if !visible {
			continue
		}
		// Match the model breakdown's ledger even when the Key's quota bucket
		// is absent. The bucket still supplies availability and in-flight use.
		used := stats.Credits
		if !hasHistory {
			used = "0.000"
		}
		key := KeyUsage{
			ID: keyID.UUID.String(), Name: keyName.String, Status: status,
			AvailableEffective: displayCredits(availableEffective), ProjectMemberAvailable: displayCredits(keyMemberAvailable),
			Used: used, Pending: domain.FormatCredits(keyPending), InFlightCredits: domain.FormatCredits(keyPending),
			Calls: stats.Calls, PendingCalls: stats.PendingReviewCalls, PendingReview: stats.PendingReviewCalls > 0,
			Models: rollups.models[keyID.UUID], StudentUsageMetrics: stats.StudentUsageMetrics.forDisplay(),
		}
		if keyAvailable.Valid {
			key.Available = displayCredits(keyAvailable.String)
		}
		if key.Models == nil {
			key.Models = []StudentModelUsage{}
		}
		project.Keys = append(project.Keys, key)
	}
	if showProject {
		v.Projects = append(v.Projects, project)
	}
	var gapTotal big.Rat
	for _, project := range v.Projects {
		if value, ok := new(big.Rat).SetString(project.LegacyAggregateGap); ok {
			gapTotal.Add(&gapTotal, value)
		}
	}
	v.Totals.LegacyAggregateGap = displayCredits(beichenDecimalString(&gapTotal))
	v.Totals.LegacyAggregateGapNote = legacyGapNote(&gapTotal)
	return rows.Err()
}

func legacyGapNote(gap *big.Rat) *string {
	if gap == nil || gap.Sign() == 0 {
		return nil
	}
	note := "历史汇总缺明细"
	if gap.Sign() < 0 {
		note = "逐笔明细高于成员桶"
	}
	return &note
}
