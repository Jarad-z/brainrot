package fake_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/internal/daemon/backend/fake"
)

func TestFake_PermissionRequest_RecordsDecision(t *testing.T) {
	b := fake.New([]backend.Event{
		{Type: "permission_request", Payload: []byte(`{"tool_name":"Bash","tool_use_id":"tu1","input":{}}`)},
	})
	rec := b.WithApprovalRecorder()

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	err := b.Execute(ctx, t.TempDir(), backend.Task{}, func(e backend.Event) {
		if e.Type == "permission_request" {
			b.WriteApproval("tu1", backend.ApprovalApproved)
		}
	})
	require.NoError(t, err)
	require.Len(t, rec.Got, 1)
	require.Equal(t, "approved", rec.Got[0].Decision)
}
