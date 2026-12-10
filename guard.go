package firebase

import (
	"context"
	"database/sql"
	"errors"

	"firebase.google.com/go/v4/auth"

	laravelauth "go.laravel.com/auth"
	"go.laravel.com/model"
	"go.laravel.com/web"
)

// FindUser returns the application's user that a verified Firebase ID token
// belongs to, or nil when there is none.
type FindUser[U laravelauth.Authenticatable] func(ctx context.Context, token *auth.Token) (*U, error)

// ByUID finds the user whose column holds the token's Firebase UID:
//
//	firebase.Authenticate(firebase.ByUID[models.User]("firebase_uid"))
func ByUID[U laravelauth.Authenticatable](column string) FindUser[U] {
	return func(ctx context.Context, token *auth.Token) (*U, error) {
		user, err := model.Query[U]().WhereEq(column, token.UID).First(ctx)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}

		return &user, nil
	}
}

// Authenticate returns a middleware that authenticates requests whose
// Authorization header holds a Firebase ID token, as a mobile app signed in
// with Firebase sends it:
//
//	route.Middleware(firebase.Authenticate(firebase.ByUID[models.User]("firebase_uid"))).Group(...)
//
// A request with a session user passes as it is. A request without a valid
// token, or whose token belongs to no user, gets a 401. After it, r.User
// returns the user and [IDToken] the verified token with its claims.
func Authenticate[U laravelauth.Authenticatable](find FindUser[U]) web.Middleware {
	return authenticate[U]{find: find}
}

type authenticate[U laravelauth.Authenticatable] struct {
	find FindUser[U]
}

func (a authenticate[U]) Handle(r *web.Request, next web.Next) *web.Response {
	if laravelauth.ID(r) != "" {
		return next(r)
	}

	user, token, err := a.user(r)
	if err != nil {
		return web.Fail(err)
	}
	if token != nil {
		r = r.WithContext(context.WithValue(r.Context(), tokenKey{}, token))
	}

	return laravelauth.Via(func(*web.Request) (*U, error) { return user, nil }).Handle(r, next)
}

// user returns the user and the verified token of the request's bearer
// token, or nils when there is no valid token.
func (a authenticate[U]) user(r *web.Request) (*U, *auth.Token, error) {
	idToken := r.BearerToken()
	if idToken == "" {
		return nil, nil, nil
	}

	project, err := ProjectNamed(r, "")
	if err != nil {
		return nil, nil, err
	}
	verifier, err := project.tokenVerifier(r)
	if err != nil {
		return nil, nil, err
	}

	var token *auth.Token
	if from(r).cfg.CheckRevoked {
		token, err = verifier.VerifyIDTokenAndCheckRevoked(r, idToken)
	} else {
		token, err = verifier.VerifyIDToken(r, idToken)
	}
	if err != nil {
		// An invalid, expired, revoked or disabled user's token is a
		// guest's request; anything else, such as Firebase being out
		// of reach, is an error.
		if auth.IsIDTokenInvalid(err) || auth.IsIDTokenExpired(err) || auth.IsIDTokenRevoked(err) ||
			auth.IsUserDisabled(err) || auth.IsTenantIDMismatch(err) || auth.IsUserNotFound(err) {
			return nil, nil, nil
		}

		return nil, nil, err
	}

	user, err := a.find(r, token)
	if err != nil || user == nil {
		return nil, nil, err
	}

	return user, token, nil
}

type tokenKey struct{}

// IDToken returns the verified Firebase ID token of the request in ctx, with
// the user's UID and claims, or nil when no token authenticated it.
func IDToken(ctx context.Context) *auth.Token {
	token, _ := ctx.Value(tokenKey{}).(*auth.Token)

	return token
}

// tokenVerifier verifies ID tokens: the project's Auth client, or its
// tenant's when TenantID is set, which also rejects other tenants' users.
type tokenVerifier interface {
	VerifyIDToken(ctx context.Context, idToken string) (*auth.Token, error)
	VerifyIDTokenAndCheckRevoked(ctx context.Context, idToken string) (*auth.Token, error)
}

func (p *Project) tokenVerifier(ctx context.Context) (tokenVerifier, error) {
	if p.cfg.TenantID != "" {
		return p.TenantAuth(ctx)
	}

	return p.Auth(ctx)
}
