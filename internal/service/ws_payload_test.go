//go:build integration

package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/wire"
)

// TestMessage_AppendUser_WSPayloadDecoded locks in the fix for BACKEND_GAPS #30:
// the bus event for message.appended must carry a decoded MessageView so
// content/metadata are real objects (not base64 from raw dbgen.Message).
func TestMessage_AppendUser_WSPayloadDecoded(t *testing.T) {
	f := newPromoteFixture(t)
	ctx := context.Background()
	writer := f.makeAgent(t, "ws-writer")

	bus := events.NewBus()
	f.msg.WithBus(bus)
	stop := make(chan struct{})
	defer close(stop)
	ch := bus.Subscribe(stop)

	_, _, err := f.msg.AppendUser(ctx, f.owner.ID, f.card.ID, "@ws-writer hi",
		[]string{writer.ID.String()})
	require.NoError(t, err)

	select {
	case ev := <-ch:
		require.Equal(t, events.MessageAppended, ev.Type)
		mv, ok := ev.Payload["message"].(wire.MessageView)
		require.True(t, ok, "message must be wire.MessageView, got %T", ev.Payload["message"])
		require.Equal(t, "@ws-writer hi", mv.Content["text"], "content.text must be decoded")
	case <-time.After(2 * time.Second):
		t.Fatal("no WS event published")
	}
}

// TestRun_AppendAgentMessage_WSPayloadDecoded guards the existing agent-message
// publish path (#30 follow-up). The payload uses a Go map for content already,
// so this is a regression-prevention test.
func TestRun_AppendAgentMessage_WSPayloadDecoded(t *testing.T) {
	f := newPromoteFixture(t)
	ctx := context.Background()
	writer := f.makeAgent(t, "ws-w2")

	_, runs, err := f.msg.AppendUser(ctx, f.owner.ID, f.card.ID, "@ws-w2 go",
		[]string{writer.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)

	bus := events.NewBus()
	f.run.WithBus(bus)
	stop := make(chan struct{})
	defer close(stop)
	ch := bus.Subscribe(stop)

	_, err = f.run.AppendAgentMessage(ctx, f.rtRow.ID, runs[0].RunID, 1,
		map[string]any{"text": "hello"})
	require.NoError(t, err)

	select {
	case ev := <-ch:
		require.Equal(t, events.MessageAppended, ev.Type)
		content, ok := ev.Payload["content"].(map[string]any)
		require.True(t, ok, "content must be map[string]any, got %T", ev.Payload["content"])
		require.Equal(t, "hello", content["text"])
	case <-time.After(2 * time.Second):
		t.Fatal("no WS event published")
	}
}
