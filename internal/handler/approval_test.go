//go:build integration

package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemonws"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestApproval_RequestDecideRoundTrip(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	dHub := daemonws.NewHub()
	notifier := &daemonws.Notifier{Hub: dHub}

	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS).WithBus(bus)
	_ = tkS
	apS := service.NewApproval(pool, q).WithBus(bus).WithNotifier(notifier)

	r := chi.NewRouter()
	dh := &handler.DaemonHandler{Svc: rtS, Approval: apS}
	dwsh := &handler.DaemonWSHandler{Hub: dHub, Svc: rtS}

	r.Route("/api/daemon", func(r chi.Router) {
		r.Get("/ws", dwsh.Serve)
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireRuntime(rtS))
			r.Post("/runs/{run_id}/approvals", dh.RequestApproval)
		})
	})

	s := httptest.NewServer(r)
	defer s.Close()

	ctx := context.Background()
	owner, _ := authS.Register(ctx, "owner@y", "Y", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wap2")
	tok, _, _ := rtS.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	rt, secret, _ := rtS.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agS.Create(ctx, owner.ID, service.AgentInput{WorkspaceID: w.ID, RuntimeID: rt.ID, Handle: "ap", Name: "Ap"})
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	card, _ := tkS.Create(ctx, owner.ID, p.ID, "T", "", 0)

	var runID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx,
		`INSERT INTO agent_task_queue (workspace_id, task_card_id, agent_id, runtime_id, agent_snapshot)
		 VALUES ($1,$2,$3,$4,'{}') RETURNING id`,
		w.ID, card.ID, ag.ID, rt.ID).Scan(&runID))

	u, _ := url.Parse(s.URL)
	wsURL := "ws://" + u.Host + "/api/daemon/ws"
	h := http.Header{}
	h.Set("X-Runtime-Id", rt.ID.String())
	h.Set("X-Runtime-Secret", secret)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, h)
	require.NoError(t, err)
	defer conn.Close()
	time.Sleep(100 * time.Millisecond)

	body, _ := json.Marshal(map[string]any{
		"tool_name":          "Bash",
		"tool_input":         map[string]string{"command": "ls"},
		"expires_in_seconds": 3600,
	})
	req, _ := http.NewRequest("POST", s.URL+"/api/daemon/runs/"+runID.String()+"/approvals", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Runtime-Id", rt.ID.String())
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.Equal(t, 201, resp.StatusCode)
	var ar struct {
		ApprovalID uuid.UUID `json:"approval_id"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&ar))
	resp.Body.Close()

	run, _ := q.GetRun(ctx, runID)
	require.Equal(t, "awaiting_approval", run.Status)

	_, err = apS.Decide(ctx, ar.ApprovalID, owner.ID, "approved", "")
	require.NoError(t, err)

	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := conn.ReadMessage()
	require.NoError(t, err)
	require.Contains(t, string(data), "approval_decided")
	require.Contains(t, string(data), "approved")
}
