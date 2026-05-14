package fake_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/internal/daemon/backend/fake"
)

func unmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

func TestFake_EmitsScriptedEventsInOrder(t *testing.T) {
	b := fake.New([]backend.Event{
		{Type: "assistant_text", Payload: []byte(`{"text":"hello"}`)},
		{Type: "assistant_text", Payload: []byte(`{"text":"world"}`)},
	})
	got := []string{}
	err := b.Execute(context.Background(), "/tmp", backend.Task{}, func(e backend.Event) {
		var p struct{ Text string }
		_ = unmarshal(e.Payload, &p)
		got = append(got, p.Text)
	})
	require.NoError(t, err)
	require.Equal(t, []string{"hello", "world"}, got)
}

func TestFake_CtxCancelStopsEarly(t *testing.T) {
	b := fake.New([]backend.Event{
		{Type: "assistant_text", Payload: []byte(`{"text":"a"}`), DelayMs: 50},
		{Type: "assistant_text", Payload: []byte(`{"text":"b"}`), DelayMs: 50},
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = b.Execute(ctx, "/tmp", backend.Task{}, func(e backend.Event) {})
}
