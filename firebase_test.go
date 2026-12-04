package firebase_test

import (
	"net/http"
	"strings"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"

	firebase "github.com/orhan17/laravel-firebase-go"
)

func TestTheEnvironmentConfiguresTheAppProject(t *testing.T) {
	pkg := firebase.New()
	laraveltest.New(t, laravel.Options{Packages: []laravel.Package{pkg}}, laraveltest.Env(map[string]string{
		"FIREBASE_CREDENTIALS":            "storage/firebase.json",
		"FIREBASE_PROJECT_ID":             "acme",
		"FIREBASE_DATABASE_URL":           "https://acme.firebaseio.com",
		"FIREBASE_STORAGE_DEFAULT_BUCKET": "acme.appspot.com",
		"FIREBASE_AUTH_TENANT_ID":         "customers-a1b2",
		"FIREBASE_FIRESTORE_DATABASE":     "eu",
	}))

	cfg := pkg.Config()
	want := firebase.ProjectConfig{
		Credentials:       "storage/firebase.json",
		ProjectID:         "acme",
		DatabaseURL:       "https://acme.firebaseio.com",
		StorageBucket:     "acme.appspot.com",
		TenantID:          "customers-a1b2",
		FirestoreDatabase: "eu",
	}
	if cfg.Default != firebase.DefaultProject || len(cfg.Projects) != 1 {
		t.Fatalf("got %+v", cfg)
	}
	got := cfg.Projects[firebase.DefaultProject]
	got.Options = nil
	if got.Credentials != want.Credentials || got.ProjectID != want.ProjectID || got.DatabaseURL != want.DatabaseURL ||
		got.StorageBucket != want.StorageBucket || got.TenantID != want.TenantID || got.FirestoreDatabase != want.FirestoreDatabase {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// GOOGLE_APPLICATION_CREDENTIALS is left to the SDK, which accepts any kind
// of credentials there, not only a service account key.
func TestGoogleApplicationCredentialsIsLeftToTheSDK(t *testing.T) {
	pkg := firebase.New()
	laraveltest.New(t, laravel.Options{Packages: []laravel.Package{pkg}}, laraveltest.Env(map[string]string{
		"GOOGLE_APPLICATION_CREDENTIALS": "/etc/gcp/key.json",
	}))

	if got := pkg.Config().Projects[firebase.DefaultProject].Credentials; got != "" {
		t.Errorf("got %q", got)
	}
}

func TestTheDefaultProjectMustBeConfigured(t *testing.T) {
	_, err := laravel.New(laravel.Options{Packages: []laravel.Package{
		firebase.New(func(cfg *firebase.Config) { cfg.Default = "marketing" }),
	}})
	if err == nil || !strings.Contains(err.Error(), `"marketing"`) {
		t.Errorf("want an error naming the missing project, got %v", err)
	}
}

func TestProjectsAreFoundByName(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f, func(cfg *firebase.Config) { cfg.Projects["marketing"] = f.project() })

	for name, want := range map[string]string{"": firebase.DefaultProject, "marketing": "marketing"} {
		project, err := firebase.ProjectNamed(client.Context(), name)
		if err != nil || project.Name() != want {
			t.Errorf("%q: got %v, %v", name, project, err)
		}
	}
	if _, err := firebase.ProjectNamed(client.Context(), "billing"); err == nil {
		t.Error("want an error for a project that isn't configured")
	}
}

func TestAProjectKeepsItsClients(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f)

	first, err := firebase.Messaging(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	second, _ := firebase.Messaging(client.Context())
	auth, err := firebase.Auth(client.Context())
	if first != second || err != nil || auth == nil {
		t.Errorf("want one Messaging client and an Auth client, got %p, %p, %v", first, second, err)
	}
}

func TestFirebaseOutOfReachIsAnErrorNotAGuest(t *testing.T) {
	f := newFakeFirebase(t)
	client := newApp(t, f)
	createUser(t, client, "Taylor", "uid-taylor")
	f.down = true

	client.WithToken(idToken("uid-taylor", nil)).GetJSON("/api/me").AssertStatus(http.StatusInternalServerError)
}
