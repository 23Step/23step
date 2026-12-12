package tenant

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestUserQuestionsLifecycleExpiryAndIsolation(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()

	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatalf("PrincipalForEmail: %v", err)
	}

	// Strictly opt-in: disabled by default until toggled in member UI prefs.
	if db.UserAskIn23stepEnabled(ctx, owner.OrgID, owner.Email) {
		t.Fatal("expected askIn23step to default to false")
	}
	if err := db.SetMemberUIPrefs(ctx, owner, `{"askIn23step":true}`); err != nil {
		t.Fatalf("SetMemberUIPrefs: %v", err)
	}
	if !db.UserAskIn23stepEnabled(ctx, owner.OrgID, owner.Email) {
		t.Fatal("expected askIn23step to be true after saving ui_prefs")
	}

	// Create a pending question.
	rec, err := db.CreateUserQuestion(ctx, contract.UserQuestionRecord{
		OrgID:     owner.OrgID,
		RunID:     "run_uq_1",
		ShareID:   "share_uq_1",
		SessionID: "sess_uq_1",
		Harness:   "claude-code",
		UserEmail: owner.Email,
		Title:     "Pick deployment mode",
		Questions: []contract.UserQuestionItem{{
			ID:         "q1",
			Question:   "Which option should we implement?",
			Options:    []string{"Option 1", "Option 2"},
			AllowOther: true,
		}},
	})
	if err != nil {
		t.Fatalf("CreateUserQuestion: %v", err)
	}
	if !contract.ValidUserQuestionID(rec.ID) {
		t.Fatalf("unexpected generated id %q", rec.ID)
	}
	if rec.Status != contract.UserQuestionStatusPending {
		t.Fatalf("status = %q, want pending", rec.Status)
	}
	if rec.OpenURL != "/s/share_uq_1" {
		t.Fatalf("OpenURL = %q, want /s/share_uq_1", rec.OpenURL)
	}

	// Visible in ListLiveUserQuestions & ListRunUserQuestions for owning org, invisible to another org.
	live, err := db.ListLiveUserQuestions(ctx, owner.OrgID, time.Now().UTC().Unix())
	if err != nil || len(live) != 1 || live[0].ID != rec.ID {
		t.Fatalf("ListLiveUserQuestions = %+v, err = %v", live, err)
	}
	if _, err := db.GetUserQuestion(ctx, "org_other", rec.ID); !errors.Is(err, ErrUserQuestionNotFound) {
		t.Fatalf("cross-org GetUserQuestion err = %v, want ErrUserQuestionNotFound", err)
	}

	// Resolve atomically.
	resolved, err := db.ResolveUserQuestion(ctx, owner, rec.ID, []contract.UserQuestionAnswer{{
		QuestionID: "q1",
		Selected:   []string{"Option 2"},
	}}, false)
	if err != nil {
		t.Fatalf("ResolveUserQuestion: %v", err)
	}
	if resolved.Status != contract.UserQuestionStatusAnswered || len(resolved.Answers) != 1 || resolved.Answers[0].Selected[0] != "Option 2" {
		t.Fatalf("resolved = %+v", resolved)
	}
	if resolved.AnsweredBy != owner.Email {
		t.Fatalf("AnsweredBy = %q, want %q", resolved.AnsweredBy, owner.Email)
	}

	// Second resolution must fail with ErrUserQuestionResolved.
	if _, err := db.ResolveUserQuestion(ctx, owner, rec.ID, nil, true); !errors.Is(err, ErrUserQuestionResolved) {
		t.Fatalf("duplicate resolve err = %v, want ErrUserQuestionResolved", err)
	}

	// Resolved question leaves live list but remains in run history.
	live, err = db.ListLiveUserQuestions(ctx, owner.OrgID, time.Now().UTC().Unix())
	if err != nil || len(live) != 0 {
		t.Fatalf("expected empty live list after answer, got %+v err=%v", live, err)
	}
	runQs, err := db.ListRunUserQuestions(ctx, owner.OrgID, "run_uq_1")
	if err != nil || len(runQs) != 1 || runQs[0].Status != contract.UserQuestionStatusAnswered {
		t.Fatalf("ListRunUserQuestions = %+v err=%v", runQs, err)
	}

	// Overdue pending question transitions automatically to timed_out.
	expiredRec, err := db.CreateUserQuestion(ctx, contract.UserQuestionRecord{
		OrgID:       owner.OrgID,
		RunID:       "run_uq_1",
		UserEmail:   owner.Email,
		ExpiresUnix: time.Now().UTC().Add(-2 * time.Second).Unix(),
		Questions: []contract.UserQuestionItem{{
			ID:       "q1",
			Question: "Already expired?",
		}},
	})
	if err != nil {
		t.Fatalf("CreateUserQuestion expired: %v", err)
	}
	gotExpired, err := db.GetUserQuestion(ctx, owner.OrgID, expiredRec.ID)
	if err != nil {
		t.Fatalf("GetUserQuestion expired: %v", err)
	}
	if gotExpired.Status != contract.UserQuestionStatusTimedOut {
		t.Fatalf("expired status = %q, want timed_out", gotExpired.Status)
	}
	if _, err := db.ResolveUserQuestion(ctx, owner, expiredRec.ID, nil, true); !errors.Is(err, ErrUserQuestionResolved) {
		t.Fatalf("resolve expired err = %v, want ErrUserQuestionResolved", err)
	}
}
