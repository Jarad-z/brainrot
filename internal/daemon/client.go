package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/pkg/protocol"
)

type Client struct {
	BaseURL   string
	RuntimeID uuid.UUID
	Secret    string
	HTTP      *http.Client
}

func NewClient(baseURL string, runtimeID uuid.UUID, secret string) *Client {
	return &Client{
		BaseURL:   baseURL,
		RuntimeID: runtimeID,
		Secret:    secret,
		HTTP:      &http.Client{Timeout: 30 * time.Second},
	}
}

func (c *Client) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Runtime-Id", c.RuntimeID.String())
	req.Header.Set("Authorization", "Bearer "+c.Secret)
	return c.HTTP.Do(req)
}

func (c *Client) Register(ctx context.Context, installToken, host, osName, arch, name string) (uuid.UUID, string, error) {
	body := map[string]string{
		"install_token": installToken,
		"host":          host, "os": osName, "arch": arch, "name": name,
	}
	b, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(ctx, "POST", c.BaseURL+"/api/daemon/register", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return uuid.Nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		return uuid.Nil, "", fmt.Errorf("register: %d %s", resp.StatusCode, string(body))
	}
	var out struct {
		RuntimeID     uuid.UUID `json:"runtime_id"`
		RuntimeSecret string    `json:"runtime_secret"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out.RuntimeID, out.RuntimeSecret, nil
}

func (c *Client) Heartbeat(ctx context.Context, online bool, active int, capacity *int32, reason string) error {
	body := map[string]any{"online": online, "active_tasks": active, "reason": reason}
	if capacity != nil {
		body["capacity"] = *capacity
	}
	resp, err := c.do(ctx, "POST", "/api/daemon/heartbeat", body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("heartbeat: %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) Claim(ctx context.Context, max int32) ([]protocol.ClaimedTask, error) {
	resp, err := c.do(ctx, "POST", "/api/daemon/claim", map[string]int32{"max": max})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("claim: %d", resp.StatusCode)
	}
	var out struct {
		Tasks []protocol.ClaimedTask `json:"tasks"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out.Tasks, nil
}

// DownloadAsset streams a single project asset by id. Caller MUST Close the
// returned ReadCloser. Used by reconcileProjectAssets when the local cache
// is missing or stale.
func (c *Client) DownloadAsset(ctx context.Context, projectID, assetID uuid.UUID) (io.ReadCloser, error) {
	path := "/api/daemon/projects/" + projectID.String() + "/assets/" + assetID.String()
	return c.downloadStream(ctx, path, "asset", assetID)
}

// DownloadArtifact streams a single project artifact by id. Same auth +
// caller-closes contract as DownloadAsset; the bytes come from any task
// card's run within the runtime's workspace (workspace containment is
// checked server-side in service.Artifact.GetForDaemon).
func (c *Client) DownloadArtifact(ctx context.Context, artifactID uuid.UUID) (io.ReadCloser, error) {
	path := "/api/daemon/artifacts/" + artifactID.String()
	return c.downloadStream(ctx, path, "artifact", artifactID)
}

// DownloadPluginVersion streams the zip bytes of a plugin version. Used by
// the daemon's plugin overlay step to materialize a plugin as loose files
// into the card workdir's .claude/{skills,commands,agents}/ tree. Same
// caller-closes + auth contract.
func (c *Client) DownloadPluginVersion(ctx context.Context, versionID uuid.UUID) (io.ReadCloser, error) {
	path := "/api/daemon/plugins/" + versionID.String() + "/blob"
	return c.downloadStream(ctx, path, "plugin-version", versionID)
}

func (c *Client) downloadStream(ctx context.Context, path, kind string, id uuid.UUID) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.BaseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Runtime-Id", c.RuntimeID.String())
	req.Header.Set("Authorization", "Bearer "+c.Secret)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, fmt.Errorf("download %s %s: %d %s", kind, id, resp.StatusCode, body)
	}
	return resp.Body, nil
}

func (c *Client) ReportMessageWithRetry(ctx context.Context, runID uuid.UUID, mr protocol.MessageReport) error {
	delays := []time.Duration{0, time.Second, 2 * time.Second, 4 * time.Second}
	var lastErr error
	for _, d := range delays {
		if d > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
			}
		}
		err := c.ReportMessage(ctx, runID, mr)
		if err == nil {
			return nil
		}
		lastErr = err
	}
	return lastErr
}

func (c *Client) ReportMessage(ctx context.Context, runID uuid.UUID, mr protocol.MessageReport) error {
	resp, err := c.do(ctx, "POST", "/api/daemon/runs/"+runID.String()+"/messages", mr)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("messages: %d %s", resp.StatusCode, body)
	}
	return nil
}

func (c *Client) Complete(ctx context.Context, runID uuid.UUID, req protocol.CompleteReq) error {
	resp, err := c.do(ctx, "POST", "/api/daemon/runs/"+runID.String()+"/complete", req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("complete: %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) UploadArtifact(ctx context.Context, runID uuid.UUID, path string) (uuid.UUID, error) {
	f, err := os.Open(path)
	if err != nil {
		return uuid.Nil, err
	}
	defer f.Close()
	body := &bytes.Buffer{}
	mw := multipart.NewWriter(body)
	// multipart.CreateFormFile hardcodes the part Content-Type to
	// application/octet-stream, which the server stores verbatim as the artifact's
	// mime_type — so every agent output (mp4, png, …) lands as octet-stream and the
	// frontend can't classify it as media for preview. Build the part by hand with
	// a Content-Type detected from the file extension instead.
	filename := filepath.Base(path)
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition",
		fmt.Sprintf(`form-data; name="file"; filename=%q`, escapeQuotes(filename)))
	h.Set("Content-Type", detectMIME(filename))
	part, err := mw.CreatePart(h)
	if err != nil {
		return uuid.Nil, err
	}
	if _, err := io.Copy(part, f); err != nil {
		return uuid.Nil, err
	}
	mw.Close()

	req, _ := http.NewRequestWithContext(ctx, "POST",
		c.BaseURL+"/api/daemon/runs/"+runID.String()+"/artifacts", body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Runtime-Id", c.RuntimeID.String())
	req.Header.Set("Authorization", "Bearer "+c.Secret)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return uuid.Nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(resp.Body)
		return uuid.Nil, fmt.Errorf("upload artifact: %d %s", resp.StatusCode, b)
	}
	var out struct {
		ArtifactID uuid.UUID `json:"artifact_id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out.ArtifactID, nil
}

// mediaMIME pins the Content-Type for the media extensions the frontend previews
// inline, so classification + <video>/<img> playback never depends on the host's
// MIME registry (mime.TypeByExtension returns "" for .mp4 / .webp on a bare
// Windows box, which is exactly the daemon environment here).
var mediaMIME = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
	".avif": "image/avif",
	".mp4":  "video/mp4",
	".webm": "video/webm",
	".mov":  "video/quicktime",
	".m4v":  "video/x-m4v",
}

// detectMIME picks a Content-Type for an uploaded artifact from its extension.
// Pinned media types win first (deterministic across hosts), then the system
// registry, then octet-stream as the last resort.
func detectMIME(filename string) string {
	ext := strings.ToLower(filepath.Ext(filename))
	if m, ok := mediaMIME[ext]; ok {
		return m
	}
	if m := mime.TypeByExtension(ext); m != "" {
		return m
	}
	return "application/octet-stream"
}

// escapeQuotes matches mime/multipart's internal quoting for the filename in the
// Content-Disposition header (CreatePart, unlike CreateFormFile, doesn't do it).
func escapeQuotes(s string) string {
	return strings.NewReplacer("\\", "\\\\", `"`, "\\\"").Replace(s)
}

func (c *Client) ReportApproval(ctx context.Context, runID uuid.UUID, req protocol.ApprovalReq) (uuid.UUID, error) {
	resp, err := c.do(ctx, "POST", "/api/daemon/runs/"+runID.String()+"/approvals", req)
	if err != nil {
		return uuid.Nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return uuid.Nil, fmt.Errorf("approvals: %d", resp.StatusCode)
	}
	var out protocol.ApprovalResp
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return uuid.Nil, err
	}
	return out.ApprovalID, nil
}
