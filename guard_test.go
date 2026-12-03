package firebase_test

import (
	"testing"
	"time"

	"go.laravel.com/laraveltest"
	"go.laravel.com/model"

	firebase "github.com/orhan17/laravel-firebase-go"
)

func createUser(t testing.TB, client *laraveltest.Client, name, uid string) User {
	t.Helper()

	user := User{Name: name, FirebaseUID: uid}
	if err := model.Create(client.Context(), &user); err != nil {
		t.Fatal(err)
	}

	return user
}

func TestAnIDTokenAuthenticatesItsUser(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f)
	createUser(t, client, "Taylor", "uid-taylor")

	client.WithToken(idToken("uid-taylor", nil)).GetJSON("/api/me").AssertOK().AssertSee("Taylor, token uid-taylor")
}

func TestRequestsWithoutAValidIDTokenAreUnauthorized(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f)
	createUser(t, client, "Taylor", "uid-taylor")

	client.GetJSON("/api/me").AssertUnauthorized()
	client.WithToken("not-a-token").GetJSON("/api/me").AssertUnauthorized()
	client.WithToken(idToken("uid-taylor", map[string]any{"exp": time.Now().Add(-time.Hour).Unix()})).GetJSON("/api/me").AssertUnauthorized()
	client.WithToken(idToken("uid-taylor", map[string]any{"aud": "another-project"})).GetJSON("/api/me").AssertUnauthorized()
}

func TestATokenOfAnUnknownUserIsUnauthorized(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f)
	createUser(t, client, "Taylor", "uid-taylor")

	client.WithToken(idToken("uid-someone-else", nil)).GetJSON("/api/me").AssertUnauthorized()
}

func TestASessionUserNeedsNoToken(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f)
	user := createUser(t, client, "Taylor", "uid-taylor")

	client.ActingAs(&user).GetJSON("/api/me").AssertOK().AssertSee("Taylor, token none")
}

func TestASessionUserOnAWebRouteNeedsNoToken(t *testing.T) {
	f := newFakeFirebase(t)
	browser := newApp(t, f).NewBrowser()
	createUser(t, browser, "Taylor", "uid-taylor")

	browser.Get("/me").AssertUnauthorized()
	browser.Get("/login").AssertOK()
	browser.Get("/me").AssertOK().AssertSee("Taylor, token none")
}

// The Auth emulator always checks for revocation, so these tests can't tell
// that a token stays valid after a revocation without CheckRevoked.

func TestCheckRevokedRefusesTokensIssuedBeforeARevocation(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f, func(cfg *firebase.Config) { cfg.CheckRevoked = true })
	createUser(t, client, "Taylor", "uid-taylor")
	token := idToken("uid-taylor", map[string]any{"iat": time.Now().Add(-time.Hour).Unix(), "auth_time": time.Now().Add(-time.Hour).Unix()})

	f.validSince = time.Now().Add(-2 * time.Hour)
	client.WithToken(token).GetJSON("/api/me").AssertOK()

	f.validSince = time.Now().Add(-time.Minute)
	client.WithToken(token).GetJSON("/api/me").AssertUnauthorized()
}

func TestCheckRevokedRefusesDisabledUsers(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f, func(cfg *firebase.Config) { cfg.CheckRevoked = true })
	createUser(t, client, "Taylor", "uid-taylor")

	f.disabled = true
	client.WithToken(idToken("uid-taylor", nil)).GetJSON("/api/me").AssertUnauthorized()
}

func TestATenantAcceptsOnlyItsOwnUsers(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f, func(cfg *firebase.Config) {
		project := cfg.Projects[firebase.DefaultProject]
		project.TenantID = "customers-a1b2"
		cfg.Projects[firebase.DefaultProject] = project
	})
	createUser(t, client, "Taylor", "uid-taylor")

	tenant := func(id string) map[string]any {
		return map[string]any{"firebase": map[string]any{"sign_in_provider": "password", "tenant": id}}
	}
	client.WithToken(idToken("uid-taylor", tenant("customers-a1b2"))).GetJSON("/api/me").AssertOK()
	client.WithToken(idToken("uid-taylor", tenant("staff-c3d4"))).GetJSON("/api/me").AssertUnauthorized()
	client.WithToken(idToken("uid-taylor", nil)).GetJSON("/api/me").AssertUnauthorized()
}
