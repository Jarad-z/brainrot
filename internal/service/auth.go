package service

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/auth"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

var (
	ErrEmailTaken         = errors.New("auth: email already registered")
	ErrInvalidCredentials = errors.New("auth: invalid credentials")
	ErrSessionInvalid     = errors.New("auth: session invalid or expired")
	ErrPATInvalid         = errors.New("auth: PAT invalid, expired, or revoked")
	ErrPATNotFound        = errors.New("auth: PAT not found")
)

const sessionTTL = 30 * 24 * time.Hour

// User is the public view of an app_user row. JSON tags are snake_case to
// match the rest of the API schema (see docs/BACKEND_GAPS.md #3).
type User struct {
	ID    uuid.UUID `json:"id"`
	Email string    `json:"email"`
	Name  string    `json:"name"`
	// RunProjectID is set ONLY when the request authenticated with a per-run
	// agent PAT scoped to a project (see runtime.ClaimTasks). nil for human
	// sessions and unscoped PATs. Carries the scope from auth → handlers.
	RunProjectID *uuid.UUID `json:"-"`
}

type Auth struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
}

func NewAuth(pool *pgxpool.Pool, q *dbgen.Queries) *Auth {
	return &Auth{pool: pool, q: q}
}

func (a *Auth) Register(ctx context.Context, email, name, plainPassword string) (User, error) {
	hash, err := auth.HashPassword(plainPassword)
	if err != nil {
		return User{}, err
	}
	row, err := a.q.CreateUser(ctx, dbgen.CreateUserParams{
		Email:        email,
		Name:         name,
		PasswordHash: hash,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return User{}, ErrEmailTaken
		}
		return User{}, err
	}
	return User{ID: row.ID, Email: row.Email, Name: row.Name}, nil
}

// Login returns (token, expiresAt, err). Token must be set as cookie.
func (a *Auth) Login(ctx context.Context, email, plainPassword string) (string, time.Time, error) {
	u, err := a.q.GetUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", time.Time{}, ErrInvalidCredentials
		}
		return "", time.Time{}, err
	}
	if err := auth.VerifyPassword(u.PasswordHash, plainPassword); err != nil {
		return "", time.Time{}, ErrInvalidCredentials
	}
	token, err := auth.GenerateSessionToken()
	if err != nil {
		return "", time.Time{}, err
	}
	exp := time.Now().Add(sessionTTL)
	if _, err := a.q.CreateSession(ctx, dbgen.CreateSessionParams{
		TokenHash: auth.HashSessionToken(token),
		UserID:    u.ID,
		ExpiresAt: exp,
	}); err != nil {
		return "", time.Time{}, err
	}
	return token, exp, nil
}

func (a *Auth) Logout(ctx context.Context, token string) error {
	return a.q.DeleteSession(ctx, auth.HashSessionToken(token))
}

func (a *Auth) ValidateSession(ctx context.Context, token string) (User, error) {
	row, err := a.q.GetSessionByTokenHash(ctx, auth.HashSessionToken(token))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return User{}, ErrSessionInvalid
		}
		return User{}, err
	}
	return User{ID: row.UserIDRet, Email: row.Email}, nil
}

// PATSummary is the public view of an auth_token row (never includes the
// plaintext token or hash). Returned by listings and PAT creation responses
// (the latter additionally returns Token, the only place plaintext appears).
type PATSummary struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// CreatePATResult is the once-only payload returned to the caller of
// CreatePAT. After this method returns, the plaintext token is unrecoverable.
type CreatePATResult struct {
	PATSummary
	Token string `json:"token"` // plaintext "brp_..." — show once.
}

// CreatePAT mints a new Personal Access Token owned by userID. `name` is a
// human label for listings ("laptop CLI", "ci runner"). `expiresAt` is
// optional — nil means never. `runProjectID` is optional — non-nil scopes the
// token to a single project (per-run agent PATs); nil mints an unscoped
// human/CLI token. Returns the plaintext token in the result exactly once.
func (a *Auth) CreatePAT(ctx context.Context, userID uuid.UUID, name string, expiresAt *time.Time, runProjectID *uuid.UUID) (CreatePATResult, error) {
	token, hash, err := auth.GeneratePAT()
	if err != nil {
		return CreatePATResult{}, err
	}
	row, err := a.q.CreateAuthToken(ctx, dbgen.CreateAuthTokenParams{
		UserID:       userID,
		Name:         name,
		TokenHash:    hash,
		Prefix:       auth.PATPublicIdent(token),
		ExpiresAt:    expiresAt,
		RunProjectID: runProjectID,
	})
	if err != nil {
		return CreatePATResult{}, err
	}
	return CreatePATResult{
		PATSummary: PATSummary{
			ID:         row.ID,
			Name:       row.Name,
			Prefix:     row.Prefix,
			ExpiresAt:  row.ExpiresAt,
			RevokedAt:  row.RevokedAt,
			LastUsedAt: row.LastUsedAt,
			CreatedAt:  row.CreatedAt,
		},
		Token: token,
	}, nil
}

// ListPATs returns every PAT (active and revoked) owned by userID, newest first.
func (a *Auth) ListPATs(ctx context.Context, userID uuid.UUID) ([]PATSummary, error) {
	rows, err := a.q.ListAuthTokensByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]PATSummary, len(rows))
	for i, r := range rows {
		out[i] = PATSummary{
			ID:         r.ID,
			Name:       r.Name,
			Prefix:     r.Prefix,
			ExpiresAt:  r.ExpiresAt,
			RevokedAt:  r.RevokedAt,
			LastUsedAt: r.LastUsedAt,
			CreatedAt:  r.CreatedAt,
		}
	}
	return out, nil
}

// RevokePAT marks the PAT revoked. Returns ErrPATNotFound when the row
// either doesn't exist or doesn't belong to userID (we don't distinguish,
// to avoid letting a probe enumerate token ids across users). Idempotency:
// revoking an already-revoked PAT also returns ErrPATNotFound since the
// query filters on `revoked_at IS NULL` — callers wanting "is it gone"
// idempotence should treat 404 as success after a successful first call.
func (a *Auth) RevokePAT(ctx context.Context, userID, tokenID uuid.UUID) error {
	n, err := a.q.RevokeAuthToken(ctx, dbgen.RevokeAuthTokenParams{
		ID:     tokenID,
		UserID: userID,
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrPATNotFound
	}
	return nil
}

// ValidatePAT looks up the user behind a plaintext PAT. Returns ErrPATInvalid
// for any failure mode (not found / revoked / expired). On success, the
// PAT's last_used_at is bumped asynchronously — the caller's context is
// not blocked on the write.
func (a *Auth) ValidatePAT(ctx context.Context, token string) (User, error) {
	row, err := a.q.GetAuthTokenByHash(ctx, auth.HashPAT(token))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return User{}, ErrPATInvalid
		}
		return User{}, err
	}
	u, err := a.q.GetUserByID(ctx, row.UserID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return User{}, ErrPATInvalid
		}
		return User{}, err
	}
	// Best-effort last_used update on a context detached from the request:
	// short-lived endpoints frequently return before the touch query lands,
	// which would otherwise either block the response OR get cancelled
	// silently. Fire-and-forget keeps the auth path's tail latency tight
	// and still lets the touch complete on its own.
	bgCtx := context.WithoutCancel(ctx)
	go func() {
		_ = a.q.TouchAuthTokenLastUsed(bgCtx, row.ID)
	}()
	return User{ID: u.ID, Email: u.Email, Name: u.Name, RunProjectID: row.RunProjectID}, nil
}
