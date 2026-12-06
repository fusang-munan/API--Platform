package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/starprince1234/Nebula-api/internal/config"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db"
)

type options struct {
	email string
	id    uuid.UUID
	apply bool
	force bool
}

func parseOptions(args []string, diagnostics io.Writer) (options, error) {
	flags := flag.NewFlagSet("nebula-retire-test-accounts", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	email := flags.String("email", "", "exact account email")
	id := flags.String("user-id", "", "exact account UUID")
	apply := flags.Bool("apply", false, "disable the account and its profiles, and invalidate old sessions")
	dryRun := flags.Bool("dry-run", false, "read-only report (default)")
	force := flags.Bool("force", false, "allow retirement that leaves active projects without a mentor; the projects are recorded in the audit")
	if err := flags.Parse(args); err != nil {
		return options{}, err
	}
	if flags.NArg() != 0 || (*email == "") == (*id == "") {
		return options{}, errors.New("provide exactly one of --email or --user-id")
	}
	if *apply && *dryRun {
		return options{}, errors.New("--apply and --dry-run are mutually exclusive")
	}
	if *force && !*apply {
		return options{}, errors.New("--force requires --apply")
	}
	target := options{apply: *apply, force: *force}
	if *email != "" {
		var err error
		target.email, err = controlplane.NormalizeEmail(*email)
		if err != nil {
			return options{}, errors.New("--email requires an exact email address")
		}
	} else {
		var err error
		target.id, err = uuid.Parse(*id)
		if err != nil || target.id == uuid.Nil {
			return options{}, errors.New("--user-id requires a nonzero UUID")
		}
	}
	return target, nil
}

type accountState struct {
	ID                   uuid.UUID `json:"id"`
	Email                string    `json:"email"`
	Name                 string    `json:"name"`
	Role                 string    `json:"role"`
	Status               string    `json:"status"`
	AuthVersion          int64     `json:"auth_version"`
	StudentProfileStatus *string   `json:"student_profile_status"`
	MentorProfileStatus  *string   `json:"mentor_profile_status"`
}

type report struct {
	Mode                  string                    `json:"mode"`
	Before                accountState              `json:"before"`
	After                 accountState              `json:"after"`
	References            map[string]int64          `json:"references"`
	QuotaAdjustments      quotaAdjustmentReferences `json:"quota_adjustments"`
	OpenRecords           openRecords               `json:"open_records"`
	ProjectHandoff        []projectHandoff          `json:"project_handoff"`
	ProjectsWithoutMentor []blockedProject          `json:"projects_without_mentor_after_retirement"`
	Changed               bool                      `json:"changed"`
	Forced                bool                      `json:"forced"`
	AuditAuthVersion      *int64                    `json:"audit_auth_version,omitempty"`
	Sessions              string                    `json:"sessions"`
}

type blockedProject struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, output, diagnostics io.Writer) error {
	target, err := parseOptions(args, diagnostics)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	dsn, err := config.LoadDatabaseURL()
	if err != nil {
		return err
	}
	client, database, err := db.Open(ctx, dsn)
	if err != nil {
		return dbFailure("connect to DATABASE_URL", err)
	}
	defer client.Close()
	if err := db.VerifyMigrations(ctx, database); err != nil {
		return dbFailure("verify schema; deploy the matching migrations before using this command", err)
	}
	result, err := retire(ctx, database, target)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(result); err != nil {
		if target.apply {
			return errors.New("could not write the report after commit; check the account and its retirement audit before retrying")
		}
		return errors.New("could not write the report")
	}
	return nil
}

func retire(ctx context.Context, database *sql.DB, target options) (report, error) {
	txOptions := &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}
	result := report{Mode: "dry-run", Sessions: "read-only; no session changes"}
	if target.apply {
		txOptions = nil
		result.Mode = "apply"
		if target.force {
			result.Mode = "apply-forced"
		}
		result.Sessions = "account disabled; prior sessions are invalid, Redis records expire by TTL"
	}
	tx, err := database.BeginTx(ctx, txOptions)
	if err != nil {
		return report{}, dbFailure("begin retirement transaction", err)
	}
	defer tx.Rollback()
	var id uuid.UUID
	var role string
	query := "SELECT id,role FROM users WHERE id=$1"
	var selector any = target.id
	if target.email != "" {
		query, selector = "SELECT id,role FROM users WHERE email=$1", target.email
	}
	if target.apply {
		query += " FOR NO KEY UPDATE"
	}
	err = tx.QueryRowContext(ctx, query, selector).Scan(&id, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return report{}, errors.New("no account matches the exact selector")
	}
	if err != nil {
		return report{}, dbFailure("find exact target", err)
	}
	if role != "student" && role != "mentor" {
		return report{}, errors.New("only student or mentor accounts can be retired by this command")
	}
	result.Before, err = readState(ctx, tx, id)
	if err != nil {
		return report{}, err
	}
	result.After = result.Before
	result.References, err = countReferences(ctx, tx, id)
	if err != nil {
		return report{}, err
	}
	result.QuotaAdjustments, err = countQuotaAdjustments(ctx, tx, id)
	if err != nil {
		return report{}, err
	}
	result.OpenRecords, result.ProjectHandoff, err = readHandoffs(ctx, tx, id)
	if err != nil {
		return report{}, err
	}
	targetEffectiveMentor := result.Before.Status == "active" && result.Before.MentorProfileStatus != nil &&
		*result.Before.MentorProfileStatus == "active"
	if !target.apply && targetEffectiveMentor {
		for _, project := range result.ProjectHandoff {
			if project.Active && project.Assigned && project.OtherActiveMentors == 0 {
				result.ProjectsWithoutMentor = append(result.ProjectsWithoutMentor, blockedProject{ID: project.ID, Name: project.Name})
			}
		}
	}
	if target.apply {
		var audit sql.NullInt64
		var affectedText sql.NullString
		rows, err := tx.QueryContext(ctx, `SELECT changed_auth_version,affected_projects::text
			FROM retire_test_account($1,'explicit',$2)`, id, target.force)
		if err != nil {
			return report{}, dbFailure("disable account and record audit", err)
		}
		if rows.Next() {
			if err := rows.Scan(&audit, &affectedText); err != nil {
				rows.Close()
				return report{}, dbFailure("read retirement result", err)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return report{}, dbFailure("read retirement result", err)
		}
		if audit.Valid {
			result.Changed, result.AuditAuthVersion = true, &audit.Int64
			affected, err := parseUUIDArray(affectedText.String)
			if err != nil {
				return report{}, err
			}
			result.ProjectsWithoutMentor, err = readBlockedProjects(ctx, tx, affected)
			if err != nil {
				return report{}, err
			}
			result.Forced = target.force && len(result.ProjectsWithoutMentor) > 0
			result.After, err = readState(ctx, tx, id)
			if err != nil {
				return report{}, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return report{}, dbFailure("confirm transaction commit; verify account and audit before retrying", err)
	}
	return result, nil
}

func parseUUIDArray(value string) ([]uuid.UUID, error) {
	value = strings.TrimSpace(value)
	if value == "" || value == "{}" {
		return []uuid.UUID{}, nil
	}
	if len(value) < 2 || value[0] != '{' || value[len(value)-1] != '}' {
		return nil, errors.New("invalid project UUID array from retirement function")
	}
	items := strings.Split(value[1:len(value)-1], ",")
	ids := make([]uuid.UUID, 0, len(items))
	for _, item := range items {
		parsed, err := uuid.Parse(strings.Trim(strings.TrimSpace(item), "\""))
		if err != nil {
			return nil, errors.New("invalid project UUID from retirement function")
		}
		ids = append(ids, parsed)
	}
	return ids, nil
}

func readState(ctx context.Context, tx *sql.Tx, id uuid.UUID) (accountState, error) {
	var state accountState
	err := tx.QueryRowContext(ctx, `SELECT u.id,u.email,u.name,u.role,u.status,u.auth_version,sp.status,mp.status
		FROM users u LEFT JOIN student_profiles sp ON sp.user_id=u.id
		LEFT JOIN mentor_profiles mp ON mp.user_id=u.id WHERE u.id=$1`, id).
		Scan(&state.ID, &state.Email, &state.Name, &state.Role, &state.Status, &state.AuthVersion,
			&state.StudentProfileStatus, &state.MentorProfileStatus)
	if err != nil {
		return accountState{}, dbFailure("read account status", err)
	}
	return state, nil
}

func dbFailure(operation string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if pgErr.Code == "P0001" && strings.HasPrefix(pgErr.Message, "retirement would leave active projects without a mentor") {
			return fmt.Errorf("%s: %s", operation, pgErr.Message)
		}
		return fmt.Errorf("%s (PostgreSQL SQLSTATE %s)", operation, pgErr.Code)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s: timed out", operation)
	}
	// Connection and SQL errors can include DSNs or database values.
	return errors.New(operation + " failed")
}
