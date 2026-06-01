# 原始字节端点：asset / artifact blob 读取（BACKEND_GAPS #31）

> 日期：2026-06-01
> 范围：后端 `cmd/server/router.go`、`internal/handler/asset.go`、`internal/handler/artifact.go`、`internal/service/artifact.go`、`internal/blob/store.go`、`internal/blob/localfs.go`、`docs/API.md`
> 关联：`frontend/docs/BACKEND_GAPS.md` #31

## 问题

前端能列出 asset / artifact 行（`filename`、`mime_type`、`size_bytes`、`sha256`、`blob_key`），但拿不到真实字节，S6 的文件预览（图片 + PDF 首页）无法实现。

gap 文档要求两个面向用户的原始字节端点：`GET /api/v1/assets/{asset_id}/blob`、`GET /api/v1/artifacts/{artifact_id}/blob`，`Content-Type` 取自 `mime_type`，鉴权 = 任意工作区成员（否则 403/404），SHOULD 支持 Range 请求。

### 现状（ground-truth，按真实代码核对，与 gap 文档表述有出入）

这一项是**半实现**，asset 与 artifact 两半状态不同：

- **asset 半已经能用，只是路径不同。** `router.go:144` 注册了 `GET /api/v1/projects/{project_id}/assets/{asset_id} -> AssetHandler.Download`（在 `RequireSession` cookie 组内），`asset.go:78-93` 用 `io.Copy(w, rc)` 直接流式输出原始字节，`Content-Type` 取自 `row.MimeType`（`asset.go:91` → `writeAssetHeaders` `asset.go:124-127`），鉴权走 `service.Asset.Get`（`asset.go:84` `requireRole(... RoleOwner, RoleEditor, RoleViewer)`，即任意成员）。功能上完全满足 #31 对 asset 的要求，只是 URL 不是提案里的 `/assets/{aid}/blob`。
- **artifact 半对用户完全没实现。** `router.go:151` 唯一的用户级 artifact 路由是 `PATCH /artifacts/{artifact_id}`；唯一能取 artifact 字节的路由是 `router.go:222` 的 `GET /api/daemon/artifacts/{artifact_id} -> arth.DaemonDownload`，它在 `RequireRuntime` daemon 组内（`router.go:213-214`），浏览器 cookie 会话**够不到**。用户级 `service.Artifact.Get`（`artifact.go:78-99`）只返回元数据 `dbgen.Artifact`，**没有 `io.ReadCloser`**，所以 service 层目前根本无法把 artifact 字节流给用户；只有 daemon 级 `GetForDaemon`（`artifact.go:104-124`）会流字节。
- **没有任何 `/blob` 路由用于 asset/artifact。** 全后端非测试代码里 `/blob` 只命中 `router.go:223` 的 `/plugins/{ver_id}/blob`（daemon 级）。
- **任何路径都不支持 Range。** `ServeContent|Accept-Ranges|http.Range|ParseRange` 在非测试代码里**零命中**；`asset.go:92,116` 与 `artifact.go:86` 都是裸 `io.Copy`。`Content-Length` 与 `ETag` 已设，但端点不是 Range-capable。

### 根因

1. artifact 当初只为 daemon 回传场景设计（`GetForDaemon`），从未补面向用户的读字节路径——`Artifact.Get` 故意只返回元数据。
2. asset 的用户级下载早就有了，但落在 `/projects/{pid}/assets/{aid}` 而非 `/assets/{aid}/blob`，前端按 gap 文档去找 `/blob` 自然找不到。
3. blob 流式输出一直用 `io.Copy`，没接 `http.ServeContent`，所以 Range 一直缺。

## 设计

总体策略：**复用已有 asset 下载链路，给 artifact 补对称的用户级链路，并把两条链路统一切到 `http.ServeContent` 以获得 Range 支持**。不动数据库 schema、不加新表、不加新 SQL（`GetArtifact`/`GetAsset`/`GetProject`/`GetMemberRole` 全部已生成）。

### 数据形状 / migration

无。asset 行与 artifact 行均已携带 `BlobKey`/`MimeType`/`SizeBytes`/`Sha256`/`Filename`，不需要新列、新表或新查询，**因此本 spec 不含 migration，也不需要 `sqlc generate`**（除非选择决策点 B 之外的 Range 方案，见下）。

### 接口契约

两个新增的用户级路由，均在 `/api/v1` 的 `RequireSession`（cookie）组内：

| 方法 | 路径 | 鉴权 | 成功 | 失败 |
|---|---|---|---|---|
| GET | `/api/v1/assets/{asset_id}/blob` | 任意工作区成员 | 200（或 206） + 字节流 | 400 / 401 / 403 / 404 |
| GET | `/api/v1/artifacts/{artifact_id}/blob` | 任意工作区成员 | 200（或 206） + 字节流 | 400 / 401 / 403 / 404 |

请求：无 body。可选请求头 `Range: bytes=<start>-<end>`、`If-None-Match: "<sha256>"`（条件请求由 `http.ServeContent` 内置处理）。

响应头（两端点一致，由 `writeAssetHeaders` + `http.ServeContent` 共同设置）：

- `Content-Type`：来自行的 `mime_type`，空则 `application/octet-stream`
- `Content-Disposition: inline; filename="<filename>"`（让浏览器尝试内联渲染，满足 S6 预览）
- `ETag: "<sha256>"`（带引号，RFC 7232）
- `Accept-Ranges: bytes`（由 `ServeContent` 设置）
- `Content-Length` / `Content-Range`：由 `ServeContent` 按是否 Range 自动设置（**不要再手动 `Set("Content-Length")`**，否则与 206 冲突）

状态码：

- `200 OK`：完整响应（无 Range 或 Range 不可满足时退化为全量）
- `206 Partial Content`：合法 Range 命中（由 `ServeContent` 产出）
- `304 Not Modified`：`If-None-Match` 命中 ETag（由 `ServeContent` 产出）
- `416 Range Not Satisfiable`：Range 越界（由 `ServeContent` 产出）
- `400`：`asset_id`/`artifact_id` 不是合法 uuid
- `401`：无有效会话（`RequireSession` 中间件拦截，到不了 handler）
- `403`：登录用户但非该资源所属工作区成员
- `404`：资源不存在

> **决策点 A — asset 是否保留老路径？**
> 推荐：**两条都保留**。新增 `/assets/{aid}/blob` 走与 `/projects/{pid}/assets/{aid}` 同一个 `AssetHandler.Download`（service 层 `Asset.Get` 本来就只用 `asset_id` 定位、不校验 `project_id` 与 `asset_id` 是否匹配，见 `asset.go:76` 注释），老路径继续给 desktop/Electron 用，不破坏现有调用方。前端预览统一切到 `/blob`。一行 route 复用同一 handler，零额外成本。

> **决策点 B — Range 支持方案。**
> 推荐：**接 `http.ServeContent`，并把 `blob.BlobStore.Get` 的返回类型从 `io.ReadCloser` 收紧为同时实现 `io.ReadSeeker` 的 `ReadSeekCloser`**。理由：`localfs.Get` 已经返回 `*os.File`（`localfs.go:48-53`），它天然实现 `io.ReadSeeker`，零额外工作即可 seek。`http.ServeContent(w, r, name, modtime, content io.ReadSeeker)` 会自动解析 `Range`、产出 206/416/304、设置 `Accept-Ranges`/`Content-Range`/`Content-Length`，正是 #31 的 SHOULD。这是 S6 PDF 首页预览（浏览器 PDF viewer 会发 Range 拉取 xref 表尾部）的硬需求，值得现在就上。
> 备选（若不想动 `BlobStore` 接口）：保持 `io.ReadCloser`，在 handler 里 `io.ReadAll` 进内存再 `bytes.NewReader` 喂 `ServeContent`。asset/artifact 多为图片/PDF（量级 MB），内存可接受，但大文件会爆内存——**不推荐作为长期方案**，仅作为接口收紧前的临时退路。本 spec 按推荐方案（收紧接口）写改动点。

### 改动点

#### 1. `internal/blob/store.go` — 收紧 `Get` 返回类型（决策点 B）

```go
// ReadSeekCloser is io.ReadCloser plus Seek, so handlers can hand the blob
// straight to http.ServeContent for Range support.
type ReadSeekCloser interface {
	io.ReadSeekCloser
}

type BlobStore interface {
	Put(ctx context.Context, filename, mimeType string, src io.Reader) (key string, err error)
	Get(ctx context.Context, key string) (io.ReadSeekCloser, error) // was io.ReadCloser
	Delete(ctx context.Context, key string) error
}
```

`localfs.go:48` 的 `Get` 返回 `*os.File`，已满足 `io.ReadSeekCloser`，只需把返回类型签名从 `(io.ReadCloser, error)` 改成 `(io.ReadSeekCloser, error)`：

```go
func (l *LocalFS) Get(ctx context.Context, key string) (io.ReadSeekCloser, error) {
	f, err := os.Open(l.pathFor(key))
	if err != nil {
		return nil, fmt.Errorf("blob.Get: %w", err)
	}
	return f, nil // *os.File implements io.ReadSeekCloser
}
```

> 连带影响：所有 `bs.Get` 的调用方（`Asset.Get`、`Asset.GetForDaemon`、`Artifact.GetForDaemon`、`plugin` 下载）的局部变量类型从 `io.ReadCloser` 变为 `io.ReadSeekCloser`——这是**协变收紧**，对现有 `io.Copy(w, rc)` 用法完全兼容（`ReadSeekCloser` 仍是 `Reader`+`Closer`），无需改这些调用方的逻辑，编译即过。若某个 mock blob store 只实现了 `io.ReadCloser`，需要补一个 `Seek`（测试 fixture 用 `bytes.Reader` 包一层即可）。

#### 2. `internal/service/artifact.go` — 新增用户级 `GetWithBlob`

复用 `Get` 的鉴权（`GetMemberRole`，任意成员）+ `GetForDaemon` 的流式 body，得到用户级的「校验成员 + 返回 ReadSeekCloser」：

```go
// GetWithBlob is the user-scoped streaming counterpart to Get: it runs the
// same any-member role check as Get, then opens the blob. Mirrors Asset.Get.
// Returns "artifact not found" (→404) for unknown IDs and ErrForbidden (→403)
// for non-members.
func (a *Artifact) GetWithBlob(ctx context.Context, caller, artifactID uuid.UUID) (dbgen.Artifact, io.ReadSeekCloser, error) {
	art, err := a.q.GetArtifact(ctx, artifactID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.Artifact{}, nil, errors.New("artifact not found")
		}
		return dbgen.Artifact{}, nil, err
	}
	proj, err := a.q.GetProject(ctx, art.ProjectID)
	if err != nil {
		return dbgen.Artifact{}, nil, err
	}
	if _, err := a.q.GetMemberRole(ctx, dbgen.GetMemberRoleParams{
		WorkspaceID: proj.WorkspaceID, UserID: caller,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.Artifact{}, nil, ErrForbidden
		}
		return dbgen.Artifact{}, nil, err
	}
	rc, err := a.bs.Get(ctx, art.BlobKey)
	if err != nil {
		return dbgen.Artifact{}, nil, err
	}
	return art, rc, nil
}
```

service 已持有 blob store（`artifact.go:22` `bs blob.BlobStore`），无需新接线。

> **决策点 C — excluded artifact 是否可读？**
> 推荐：**可读，正常 200/206**。`excluded` 只控制它是否出现在列表/是否被 daemon 当输入注入，不是访问控制。前端若拿到了一个 `excluded` artifact 的 id（例如从历史消息里），预览它是合理的；返回 410 反而让 S6 预览出现莫名其妙的「已下架」。`GetWithBlob` 不读 `art.Excluded`。（与 #32 archived workspace 的 410 语义区分开：那是工作区级软删，这是单文件的列表可见性。）

#### 3. `internal/service/asset.go` — 无需改 service

`Asset.Get`（`asset.go:75-92`）已经返回 `(dbgen.Asset, io.ReadCloser, error)`，鉴权已是任意成员。决策点 B 收紧 blob 接口后，把它的返回类型同步成 `io.ReadSeekCloser`：

```go
func (a *Asset) Get(ctx context.Context, caller, assetID uuid.UUID) (dbgen.Asset, io.ReadSeekCloser, error) {
	// ... body 不变，a.bs.Get 现在返回 io.ReadSeekCloser ...
}
```

#### 4. `internal/handler/asset.go` — `Download` 切到 `ServeContent`

复用同一个 `AssetHandler.Download` 给新老两条路由。改 body 用 `http.ServeContent`：

```go
func (h *AssetHandler) Download(w http.ResponseWriter, r *http.Request) {
	aid, err := uuid.Parse(chi.URLParam(r, "asset_id"))
	if err != nil {
		http.Error(w, "bad asset_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	row, rc, err := h.Svc.Get(r.Context(), caller, aid)
	if err != nil {
		writeBlobError(w, err) // 新的精细映射，见改动点 6
		return
	}
	defer rc.Close()
	serveBlob(w, r, row.MimeType, row.Sha256, row.Filename, rc)
}
```

新增共享 helper（放 `asset.go`，artifact handler 复用）：

```go
// serveBlob streams a blob with Range/conditional support via http.ServeContent.
// ServeContent sets Content-Type when empty, but we set it explicitly from the
// row's mime_type so we don't let it sniff. It also sets Accept-Ranges,
// Content-Range, Content-Length, and handles If-None-Match / Range / 206 / 416 / 304.
func serveBlob(w http.ResponseWriter, r *http.Request, mime, sha256, filename string, rc io.ReadSeekCloser) {
	if mime == "" {
		mime = "application/octet-stream"
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("ETag", fmt.Sprintf("%q", sha256))
	w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", filename))
	// modtime zero → ServeContent skips Last-Modified; ETag drives conditionals.
	http.ServeContent(w, r, filename, time.Time{}, rc)
}
```

> 注意：`serveBlob` **不再手动设 `Content-Length`**——`ServeContent` 会根据全量/部分自己设。原 `writeAssetHeaders` 里的 `Content-Length` 行要从 blob 路径移除（`writeAssetHeaders` 若别处还有引用则保留，但 `Download`/`DaemonDownload` 改走 `serveBlob`）。`DaemonDownload`（`asset.go:98-117`）也一并切到 `serveBlob`，让 daemon 也免费获得 Range（daemon 拉大 asset 时同样受益）。

#### 5. `internal/handler/artifact.go` — 新增用户级 `Download`

对称地补一个用户级 handler，复用 `serveBlob`：

```go
// Download streams an artifact's bytes to a logged-in workspace member.
// Auth + role check live in service.Artifact.GetWithBlob (any member).
func (h *ArtifactHandler) Download(w http.ResponseWriter, r *http.Request) {
	aid, err := uuid.Parse(chi.URLParam(r, "artifact_id"))
	if err != nil {
		http.Error(w, "bad artifact_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	row, rc, err := h.Svc.GetWithBlob(r.Context(), caller, aid)
	if err != nil {
		writeBlobError(w, err)
		return
	}
	defer rc.Close()
	serveBlob(w, r, row.MimeType, row.Sha256, row.Filename, rc)
}
```

`DaemonDownload`（`artifact.go:61-87`）同样切到 `serveBlob` 以统一行为并获得 Range。

#### 6. 共享错误映射 `writeBlobError`（修复现状的「一切皆 403」缺陷）

现状 `Download` 把所有 service 错误都映射成 403（`asset.go:87`），导致「不存在」也返回 403。新增精细映射，让契约里的 403 vs 404 成立：

```go
// writeBlobError maps service errors to the documented blob status codes.
func writeBlobError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrForbidden), errors.Is(err, service.ErrNotMember):
		http.Error(w, err.Error(), http.StatusForbidden)
	case strings.Contains(err.Error(), "not found"),
		errors.Is(err, pgx.ErrNoRows):
		http.Error(w, err.Error(), http.StatusNotFound)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
```

> 与现有 `ArtifactHandler.PatchExcluded`（`artifact.go:44-54`）的 switch 一致，复用同一约定（`ErrForbidden`/`ErrNotMember`→403，含 "not found"→404，其余→500）。
> 边界：`Asset.Get` 当前对未知 asset 直接把 `GetAsset` 的 `pgx.ErrNoRows` 透传（`asset.go:77`，不包装），所以 `writeBlobError` 用 `errors.Is(err, pgx.ErrNoRows)` 兜住 asset 的 404；artifact 侧 `GetWithBlob` 已包装成 `"artifact not found"`，走 `strings.Contains`。两路都落 404。

#### 7. `cmd/server/router.go` — 注册两条路由

在 `RequireSession` 组内（与 `router.go:144` 同组）追加：

```go
r.Get("/assets/{asset_id}/blob", asth.Download)        // 复用现有 handler（决策点 A）
r.Get("/artifacts/{artifact_id}/blob", arth.Download)  // 新 handler
```

> `asth.Download` 用 `chi.URLParam(r, "asset_id")` 取参，新路由的占位符同名 `{asset_id}`，无需改 handler。老路由 `/projects/{project_id}/assets/{asset_id}` 保留。

#### 8. `docs/API.md` — 补两端点的契约

按本 spec 的「接口契约」表补 `GET /assets/{asset_id}/blob`、`GET /artifacts/{artifact_id}/blob`，标注 `Accept-Ranges: bytes`、`Content-Disposition: inline`、ETag=sha256、403/404 语义。

## 鉴权

| 角色 / 主体 | `/assets/{id}/blob` | `/artifacts/{id}/blob` |
|---|---|---|
| 工作区 Owner | 200/206 | 200/206 |
| 工作区 Editor | 200/206 | 200/206 |
| 工作区 Viewer | 200/206 | 200/206 |
| 已登录但非该工作区成员 | 403 | 403 |
| 未登录（无会话 cookie） | 401（`RequireSession` 拦截） | 401 |
| 资源不存在 | 404 | 404 |
| `id` 非合法 uuid | 400 | 400 |

关键点：

- **read 是任意成员**：asset 走 `requireRole(... Owner, Editor, Viewer)`（`asset.go:84`），artifact 走 `GetMemberRole` 仅判存在与否（`GetWithBlob`，不卡角色）。两者对「任意成员可读」一致。
- **401 vs 403**：未登录在中间件层就被挡（401），到不了 handler；403 专指「登录了但不是这个工作区的人」。
- **404 vs 403 的顺序**：service 先 `GetArtifact`/`GetAsset`，行不存在直接 404，**不泄露**「这个 id 存在但你无权」——因为根本没查到行就返回 not found。对存在的行才做成员检查→403。这避免用 403/404 差异探测 id 是否存在。
- daemon 路由（`/api/daemon/...`）不受影响，仍走 `RequireRuntime` + workspace-containment。

## 行为示例

**场景 1 — Viewer 预览图片**
```
GET /api/v1/assets/<png-id>/blob   (cookie=viewer of ws)
→ Asset.Get: requireRole 命中 Viewer → 放行
→ serveBlob: Content-Type: image/png, Accept-Ranges: bytes, ETag:"<sha>"
→ 200 全量字节  ✅ S6 <img> 直接渲染
```

**场景 2 — 浏览器 PDF viewer 发 Range**
```
GET /api/v1/artifacts/<pdf-id>/blob
Range: bytes=1048576-2097151
→ Artifact.GetWithBlob: 成员校验通过，返回 *os.File
→ http.ServeContent 解析 Range，seek 到 1MB
→ 206 Partial Content, Content-Range: bytes 1048576-2097151/<size>  ✅ PDF 首页可懒加载
```

**场景 3 — 非成员探测**
```
GET /api/v1/artifacts/<id-in-another-ws>/blob  (cookie=user not in that ws)
→ GetArtifact 命中（行存在）→ GetMemberRole ErrNoRows → ErrForbidden
→ 403  （行存在但你不是成员）
```

**场景 4 — 不存在的 id**
```
GET /api/v1/assets/<random-uuid>/blob
→ GetAsset → pgx.ErrNoRows → writeBlobError → 404
```

**场景 5 — 条件请求命中缓存**
```
GET /api/v1/assets/<id>/blob
If-None-Match: "<sha256>"
→ serveBlob 设 ETag → ServeContent 比对命中 → 304 Not Modified（零字节）  ✅ 预览复用缓存
```

**场景 6 — excluded artifact 仍可预览（决策点 C）**
```
GET /api/v1/artifacts/<excluded-id>/blob
→ GetWithBlob 不读 excluded → 成员校验通过 → 200/206  ✅ 不返回 410
```

## 错误处理

- **`uuid.Parse` 失败** → 400 `"bad asset_id"` / `"bad artifact_id"`（handler 层，先于 service）。
- **行不存在** → 404（asset 透传 `pgx.ErrNoRows`，artifact 包装 `"artifact not found"`，`writeBlobError` 两路都落 404）。
- **非成员** → 403（`ErrForbidden`/`ErrNotMember`）。
- **`GetProject` / `GetMemberRole` 的非 ErrNoRows DB 错误** → 500（`writeBlobError` default 分支）。
- **`bs.Get` 失败**（blob 文件丢失/IO 错误）→ 当前会从 service 透传，落 `writeBlobError` default → 500。这是真异常（DB 有行但磁盘没文件），500 合理。
- **`ServeContent` 写到一半客户端断开** → 与现状 `io.Copy` 一致，写错误被忽略（无法再改 header）；不需要额外处理。
- **响应已开始写后才出错**：`serveBlob` 在调用 `ServeContent` 前已设好所有 header 且 `rc` 已就绪，`ServeContent` 内部出错只影响 body 截断，不会出现「先 200 再想改 404」的问题。

## 测试覆盖

新增 `internal/handler/asset_blob_test.go` 与 `internal/handler/artifact_blob_test.go`（或合并到现有 handler 测试），用真 postgres（沿用项目 e2e 风格，不 mock blob store；用 `localfs` 临时目录）。

| Case | 端点 | 场景 | 期望 |
|---|---|---|---|
| A | asset `/blob` | Owner 全量 GET | 200，Content-Type=mime，body == 原字节，ETag=`"<sha>"` |
| B | asset `/blob` | Viewer 全量 GET | 200（验证 viewer 可读）|
| C | asset `/blob` | 非成员 GET | 403 |
| D | asset `/blob` | 未登录（无 cookie）| 401 |
| E | asset `/blob` | 未知 uuid | 404 |
| F | asset `/blob` | 非法 uuid | 400 |
| G | asset `/blob` | `Range: bytes=0-3` | 206，Content-Range，body == 前 4 字节 |
| H | asset `/blob` | `If-None-Match` 命中 sha256 | 304，零 body |
| I | asset `/blob` | `Range` 越界 | 416 |
| J | artifact `/blob` | 成员 GET（来自 daemon UploadArtifact 的真 artifact）| 200，body == 原字节 |
| K | artifact `/blob` | 非成员 GET | 403 |
| L | artifact `/blob` | 未知 artifact uuid | 404 |
| M | artifact `/blob` | `Range` 请求 | 206 |
| N | artifact `/blob` | `excluded=true` 的 artifact（决策点 C）| 200（不是 410）|
| O | 兼容 | 老路由 `/projects/{pid}/assets/{aid}` | 仍 200，行为不退化 |
| P | daemon | `/api/daemon/artifacts/{id}` 切 serveBlob 后 | 仍 200，daemon 鉴权不变 |

`Accept-Ranges: bytes` 应在 A/J 的 200 响应里出现（`ServeContent` 自动设）。

## 范围边界

不在本次：

- **不改 schema、不加表、不加 SQL**（只收紧 `BlobStore.Get` 的返回类型）。
- **不做 blob 缓存层 / CDN / 签名 URL**——直连 service + localfs。
- **不删老的 `/projects/{pid}/assets/{aid}` 路由**（desktop 仍在用，决策点 A）。
- **不改 daemon 鉴权模型**（daemon 路由仍 `RequireRuntime` + workspace containment）。
- **不实现服务端缩略图 / PDF 首页栅格化**——S6 的「PDF 首页」由前端 PDF.js 借 Range 拉取实现，后端只负责把字节（含部分字节）交出去。
- **不改 #33 的 `include_excluded` 列表行为**（那是独立 gap；本 spec 只让单个 excluded artifact 的字节可读）。
- **大文件的内存退路方案**（决策点 B 备选）不实现——直接上 `ServeContent` + ReadSeeker。

## 验收

- 新增 `GET /api/v1/assets/{asset_id}/blob`、`GET /api/v1/artifacts/{artifact_id}/blob` 两端点，任意工作区成员可读，非成员 403，未知 id 404，非法 uuid 400。
- `Content-Type` 来自行的 `mime_type`，`Content-Disposition: inline`，`ETag` = 带引号 sha256。
- Range 请求返回 206 + `Content-Range`，`Accept-Ranges: bytes` 出现在全量响应；`If-None-Match` 命中返回 304；越界返回 416。
- 测试表 A–P 全绿，`go test -short ./...` 不退化（含 blob 接口收紧后的全调用方编译通过）。
- `docs/API.md` 补齐两端点契约；`frontend/docs/BACKEND_GAPS.md` #31 标记可关闭（asset 老路径保留、artifact 新增、Range 落地）。
- daemon 侧 asset/artifact 下载切到 `serveBlob` 后行为不退化（O/P 验证）。
