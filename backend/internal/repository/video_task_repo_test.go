package repository

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestVideoTaskListFiltersEmailAndStatus(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	query := `FROM video_tasks v WHERE EXISTS (SELECT 1 FROM users u WHERE u.id=v.user_id AND u.email ILIKE $1) AND status = $2`
	const emailPattern = `%a\_b\%@Example.com%`
	status := service.VideoTaskSucceeded
	submittedAt := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT count(*) `+query)+"$").
		WithArgs(emailPattern, status).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))
	mock.ExpectQuery(regexp.QuoteMeta(`CASE WHEN v.submitted_at > now()-interval '30 days' AND v.detail <> 'null'::jsonb THEN true ELSE false END `+
		query+` ORDER BY submitted_at DESC,id DESC LIMIT $3 OFFSET $4`)+"$").
		WithArgs(emailPattern, status, 10, 0).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "user_id", "owner_name", "api_key_id", "account_id", "group_id", "group_name", "subscription_id", "model", "platform",
			"task_id", "task_key", "billing_id", "status", "progress", "submitted_at", "finished_at", "estimated_cost", "actual_cost",
			"detail", "billing_snapshot", "next_poll_at", "has_retained_detail",
		}).
			AddRow(2, 3, "owner", 4, 5, nil, "", nil, "sora", service.PlatformSora, "second", "sora:second", "", status, nil, submittedAt, nil, nil, nil, nil, nil, nil, true).
			AddRow(1, 3, "owner", 4, 5, nil, "", nil, "sora", service.PlatformSora, "first", "sora:first", "", status, nil, submittedAt, nil, nil, nil, nil, nil, nil, false))

	tasks, total, err := NewVideoTaskRepository(db).List(context.Background(), service.VideoTaskFilter{
		UserEmail: "a_b%@Example.com",
		Status:    status,
		Limit:     10,
	})
	require.NoError(t, err)
	require.EqualValues(t, 2, total)
	require.Len(t, tasks, 2)
	require.True(t, tasks[0].CanDownload)
	require.Nil(t, tasks[0].Detail)
	require.False(t, tasks[1].CanDownload)
	require.NoError(t, mock.ExpectationsWereMet())
}
