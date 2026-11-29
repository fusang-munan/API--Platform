package usage

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/domain"
)

func TestStudentCallReceiptJSON(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := NewStore(db)
	student := uuid.New()
	requestID := uuid.Must(uuid.NewV7()).String()
	createdAt := time.Date(2026, 11, 23, 18, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name, state   string
		credits, cost *string
		applied       *bool
	}{
		{name: "pending", state: "pending_review"},
		{name: "precise", state: "charged", credits: ptrReceiptField("0.0000000000000000123456"),
			cost: ptrReceiptField("0.000000000000000000123456"), applied: ptrReceiptField(true)},
		{name: "only associated", state: "charged", credits: ptrReceiptField("0"),
			cost: ptrReceiptField("0.0000123456"), applied: ptrReceiptField(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var input, output, read, write, total, reason any
			var pending, settlementSource any
			settlementState, recheck := "charged", "completed"
			switch tc.name {
			case "pending":
				total, reason = "140", "incomplete_token_breakdown"
				pending, settlementState, recheck = "7.000", "pending_review", "automatic"
			case "precise":
				input, output, read, write, total = "80", "40", "20", "0", "140"
				settlementSource = "receipt_actual_cost"
			}
			mock.ExpectQuery(studentCallReceiptSQL).WithArgs(student.String(), requestID).
				WillReturnRows(sqlmock.NewRows([]string{"request_id", "model_id", "model_name", "created_at", "state",
					"credits", "pending", "cost", "applied", "settlement_state", "settlement_source", "reason_code", "recheck_state",
					"base", "source", "factor", "usage_state", "amount_source", "usage_reason",
					"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens", "total_tokens"}).
					AddRow(requestID, "public-model", "Historical model name", createdAt, tc.state,
						tc.credits, pending, tc.cost, tc.applied, settlementState, settlementSource, reason, recheck,
						tc.credits, nil, "1", nil, nil, reason,
						input, output, read, write, total))
			receipt, err := store.StudentCallReceipt(context.Background(), student, requestID)
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(receipt)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			want := map[string]any{
				"request_id": requestID, "model_id": "public-model", "channel": "北辰", "billing_state": tc.state,
				"model_name": "Historical model name", "created_at": "2026-11-23T18:00:00Z",
				"charged_credits": nil, "actual_cost": nil, "receipt_applied": nil,
				"base_credits": nil, "base_source": nil, "school_multiplier": "1",
				"usage_reason": reason, "input_tokens": input, "output_tokens": output,
				"cache_read_tokens": read, "cache_write_tokens": write, "total_tokens": total,
				"pending_credits": pending, "settlement_state": settlementState,
				"settlement_source": settlementSource, "reason_code": reason, "recheck_state": recheck,
			}
			if tc.credits != nil {
				want["base_credits"] = *tc.credits
				want["charged_credits"], want["actual_cost"], want["receipt_applied"] = *tc.credits, *tc.cost, *tc.applied
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("unexpected receipt JSON: %s", body)
			}
		})
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestStudentCallReceiptRejectsInvalidIDs(t *testing.T) {
	store := &Store{}
	for _, id := range []string{"", strings.Repeat("a", 129), "a/b", "a\\b", ".", "..", "a\x00b", " a", "a ", "\xff"} {
		_, err := store.StudentCallReceipt(context.Background(), uuid.New(), id)
		if domain.ErrorCode(err) != domain.CodeNotFound {
			t.Errorf("%q: want not found, got %v", id, err)
		}
	}
}

func ptrReceiptField[T any](value T) *T { return &value }
