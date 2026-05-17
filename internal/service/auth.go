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
)

const sessionTTL = 30 * 24 * time.Hour

// User is the public view of an app_user row. JSON tags are snake_case to
// match the rest of the API schema (see docs/BACKEND_GAPS.md #3).
type User struct {
	ID    uuid.UUID `json:"id"`
	Email string    `json:"email"`
	Name  string    `json:"name"`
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
