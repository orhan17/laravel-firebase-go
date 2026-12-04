// Package firebase connects Laravel Go applications to Firebase. It is a port
// of kreait/laravel-firebase: it configures the official Admin SDK from the
// environment, for one project or several, and creates each service's client
// once. It adds an FCM notification channel and a middleware that
// authenticates requests with Firebase ID tokens.
package firebase

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"google.golang.org/api/option"

	"go.laravel.com"
	"go.laravel.com/config"
)

// DefaultProject is the name of the project the environment configures.
const DefaultProject = "app"

// emulatorHost is the variable that points the SDK at the Auth emulator.
const emulatorHost = "FIREBASE_AUTH_EMULATOR_HOST"

// Config is the package's configuration. Register fills it from the
// environment, then applies the functions passed to [New].
type Config struct {
	// Default is the project that Auth, Messaging and the other functions
	// use. FIREBASE_PROJECT sets it.
	Default string
	// Projects are the Firebase projects by name. The environment
	// configures the one named "app".
	Projects map[string]ProjectConfig
	// InvalidToken, when set, is called for each FCM registration token
	// that Firebase reports as no longer valid, so you can delete it.
	InvalidToken func(ctx context.Context, token string) error
	// CheckRevoked makes the Auth middleware also check that the user's
	// sessions weren't revoked, which costs a request to Firebase each time.
	CheckRevoked bool
}

// ProjectConfig configures one Firebase project.
type ProjectConfig struct {
	// Credentials is a service account key: the path of its JSON file,
	// relative to the application's root, or the JSON itself.
	// FIREBASE_CREDENTIALS sets it. Without it, the SDK uses Google's
	// Application Default Credentials, which GOOGLE_APPLICATION_CREDENTIALS
	// can point at any kind of credentials file, such as workload identity
	// federation's.
	Credentials string
	// ProjectID is the Firebase project's ID. It defaults to the one in
	// the credentials. FIREBASE_PROJECT_ID sets it.
	ProjectID string
	// DatabaseURL is the Realtime Database URL. FIREBASE_DATABASE_URL sets it.
	DatabaseURL string
	// StorageBucket is the default Cloud Storage bucket.
	// FIREBASE_STORAGE_DEFAULT_BUCKET sets it.
	StorageBucket string
	// TenantID makes the Auth middleware accept only users of this
	// Identity Platform tenant. FIREBASE_AUTH_TENANT_ID sets it.
	TenantID string
	// FirestoreDatabase is the Firestore database ID, when it isn't the
	// default one. FIREBASE_FIRESTORE_DATABASE sets it.
	FirestoreDatabase string
	// Options are more client options for the SDK, such as an HTTP client
	// with a proxy.
	Options []option.ClientOption
}

// Firebase is the package. Install it with laravel.Options.Packages.
type Firebase struct {
	configure []func(cfg *Config)
	cfg       Config
	projects  map[string]*Project
}

// New returns the package. Each configure function changes the settings that
// Register read from the environment.
func New(configure ...func(cfg *Config)) *Firebase {
	return &Firebase{configure: configure}
}

// Register reads the configuration and registers the fcm notification
// channel.
func (f *Firebase) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := Config{
		Default: env.String("FIREBASE_PROJECT", DefaultProject),
		Projects: map[string]ProjectConfig{
			DefaultProject: {
				Credentials:       env.String("FIREBASE_CREDENTIALS", ""),
				ProjectID:         env.String("FIREBASE_PROJECT_ID", ""),
				DatabaseURL:       env.String("FIREBASE_DATABASE_URL", ""),
				StorageBucket:     env.String("FIREBASE_STORAGE_DEFAULT_BUCKET", ""),
				TenantID:          env.String("FIREBASE_AUTH_TENANT_ID", ""),
				FirestoreDatabase: env.String("FIREBASE_FIRESTORE_DATABASE", ""),
			},
		},
	}
	for _, configure := range f.configure {
		configure(&cfg)
	}

	// With the emulator's address set, the SDK accepts unsigned ID tokens,
	// so a leaked variable would let anyone in as any user.
	if app.Config().App.Env == config.Production && (os.Getenv(emulatorHost) != "" || env.String(emulatorHost, "") != "") {
		return fmt.Errorf("firebase: %s is set in production, where it would accept unsigned ID tokens", emulatorHost)
	}

	if _, ok := cfg.Projects[cfg.Default]; !ok {
		return fmt.Errorf("firebase: the default project is %q, but the projects are %s", cfg.Default, strings.Join(slices.Sorted(maps.Keys(cfg.Projects)), ", "))
	}

	root := config.Root()
	f.cfg = cfg
	f.projects = make(map[string]*Project, len(cfg.Projects))
	for name, project := range cfg.Projects {
		f.projects[name] = &Project{name: name, cfg: project, root: root}
	}

	app.Services(f)
	app.NotificationChannels(Channel)

	return nil
}

// Config returns the configuration the package registered with.
func (f *Firebase) Config() Config {
	return f.cfg
}

func from(ctx context.Context) *Firebase {
	return laravel.ServicesOf[*Firebase](ctx)
}

var _ laravel.Package = (*Firebase)(nil)
