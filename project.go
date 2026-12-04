package firebase

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"cloud.google.com/go/firestore"
	sdk "firebase.google.com/go/v4"
	"firebase.google.com/go/v4/appcheck"
	"firebase.google.com/go/v4/auth"
	"firebase.google.com/go/v4/db"
	"firebase.google.com/go/v4/messaging"
	"firebase.google.com/go/v4/remoteconfig"
	"firebase.google.com/go/v4/storage"
	"google.golang.org/api/option"
)

// Project is one Firebase project. It creates each service's client the
// first time you ask for it and keeps it for the application's lifetime.
type Project struct {
	name string
	cfg  ProjectConfig
	root string

	app          lazy[*sdk.App]
	auth         lazy[*auth.Client]
	tenantAuth   lazy[*auth.TenantClient]
	messaging    lazy[*messaging.Client]
	firestore    lazy[*firestore.Client]
	database     lazy[*db.Client]
	storage      lazy[*storage.Client]
	appCheck     lazy[*appcheck.Client]
	remoteConfig lazy[*remoteconfig.Client]
}

// lazy is a value created on first use. A failed creation isn't kept, so a
// credentials file mounted late or a network blip doesn't break the client
// until the app restarts: the next call tries again.
type lazy[T any] struct {
	mu    sync.Mutex
	value T
	ok    bool
}

func (l *lazy[T]) get(create func() (T, error)) (T, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.ok {
		value, err := create()
		if err != nil {
			return value, err
		}
		l.value, l.ok = value, true
	}

	return l.value, nil
}

// ProjectNamed returns the project configured under name, or the default
// project when name is empty.
func ProjectNamed(ctx context.Context, name string) (*Project, error) {
	f := from(ctx)
	if name == "" {
		name = f.cfg.Default
	}

	project, ok := f.projects[name]
	if !ok {
		return nil, fmt.Errorf("firebase: no project is configured as %q", name)
	}

	return project, nil
}

// Name returns the name the project is configured under.
func (p *Project) Name() string {
	return p.name
}

// App returns the project's Admin SDK app.
func (p *Project) App(ctx context.Context) (*sdk.App, error) {
	return p.app.get(func() (*sdk.App, error) {
		options, projectID, err := p.options()
		if err != nil {
			return nil, err
		}

		return sdk.NewApp(clientContext(ctx), &sdk.Config{
			ProjectID:     projectID,
			DatabaseURL:   p.cfg.DatabaseURL,
			StorageBucket: p.cfg.StorageBucket,
		}, options...)
	})
}

// Auth returns the project's Firebase Authentication client.
func (p *Project) Auth(ctx context.Context) (*auth.Client, error) {
	return component(ctx, p, &p.auth, (*sdk.App).Auth)
}

// TenantAuth returns the Authentication client of the configured tenant.
func (p *Project) TenantAuth(ctx context.Context) (*auth.TenantClient, error) {
	if p.cfg.TenantID == "" {
		return nil, fmt.Errorf("firebase: the %s project has no TenantID", p.name)
	}

	return p.tenantAuth.get(func() (*auth.TenantClient, error) {
		client, err := p.Auth(ctx)
		if err != nil {
			return nil, err
		}

		return client.TenantManager.AuthForTenant(p.cfg.TenantID)
	})
}

// Messaging returns the project's Cloud Messaging client.
func (p *Project) Messaging(ctx context.Context) (*messaging.Client, error) {
	return component(ctx, p, &p.messaging, (*sdk.App).Messaging)
}

// Firestore returns the project's Firestore client, for FirestoreDatabase
// when it is set.
func (p *Project) Firestore(ctx context.Context) (*firestore.Client, error) {
	return component(ctx, p, &p.firestore, func(app *sdk.App, ctx context.Context) (*firestore.Client, error) {
		if p.cfg.FirestoreDatabase != "" {
			return app.FirestoreWithDatabaseID(ctx, p.cfg.FirestoreDatabase)
		}

		return app.Firestore(ctx)
	})
}

// Database returns the project's Realtime Database client.
func (p *Project) Database(ctx context.Context) (*db.Client, error) {
	return component(ctx, p, &p.database, (*sdk.App).Database)
}

// Storage returns the project's Cloud Storage client.
func (p *Project) Storage(ctx context.Context) (*storage.Client, error) {
	return component(ctx, p, &p.storage, (*sdk.App).Storage)
}

// AppCheck returns the project's App Check client.
func (p *Project) AppCheck(ctx context.Context) (*appcheck.Client, error) {
	return component(ctx, p, &p.appCheck, (*sdk.App).AppCheck)
}

// RemoteConfig returns the project's Remote Config client.
func (p *Project) RemoteConfig(ctx context.Context) (*remoteconfig.Client, error) {
	return component(ctx, p, &p.remoteConfig, (*sdk.App).RemoteConfig)
}

// component creates a service's client from the project's app once.
func component[T any](ctx context.Context, p *Project, l *lazy[T], create func(app *sdk.App, ctx context.Context) (T, error)) (T, error) {
	return l.get(func() (T, error) {
		var zero T
		app, err := p.App(ctx)
		if err != nil {
			return zero, err
		}

		client, err := create(app, clientContext(ctx))
		if err != nil {
			return zero, fmt.Errorf("firebase: the %s project: %w", p.name, err)
		}

		return client, nil
	})
}

// options returns the SDK's client options and the project ID, read from
// the credentials when the configuration doesn't name it.
func (p *Project) options() ([]option.ClientOption, string, error) {
	projectID := p.cfg.ProjectID
	options := p.cfg.Options
	if p.cfg.Credentials == "" {
		return options, projectID, nil
	}

	key, err := p.credentials()
	if err != nil {
		return nil, "", err
	}

	var account struct {
		Type      string `json:"type"`
		ProjectID string `json:"project_id"`
	}
	if err := json.Unmarshal(key, &account); err != nil {
		return nil, "", fmt.Errorf("firebase: the %s project's credentials are not JSON: %w", p.name, err)
	}
	// Other kinds of credential files can make the SDK fetch tokens from
	// URLs the file names, so only a service account key is accepted.
	if account.Type != "service_account" {
		return nil, "", fmt.Errorf("firebase: the %s project's credentials are a %q, but they must be a service account key", p.name, account.Type)
	}

	if projectID == "" {
		projectID = account.ProjectID
	}

	return append([]option.ClientOption{option.WithAuthCredentialsJSON(option.ServiceAccount, key)}, options...), projectID, nil
}

// credentials returns the service account key, which Credentials holds
// itself or names the file of.
func (p *Project) credentials() ([]byte, error) {
	credentials := strings.TrimSpace(p.cfg.Credentials)
	if strings.HasPrefix(credentials, "{") {
		return []byte(credentials), nil
	}

	path := credentials
	if !filepath.IsAbs(path) {
		path = filepath.Join(p.root, path)
	}

	key, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("firebase: the %s project's credentials can't be read: %w", p.name, err)
	}

	return key, nil
}

// The default project's clients.

// Auth returns the default project's Firebase Authentication client.
func Auth(ctx context.Context) (*auth.Client, error) {
	return withDefault(ctx, (*Project).Auth)
}

// Messaging returns the default project's Cloud Messaging client.
func Messaging(ctx context.Context) (*messaging.Client, error) {
	return withDefault(ctx, (*Project).Messaging)
}

// Firestore returns the default project's Firestore client.
func Firestore(ctx context.Context) (*firestore.Client, error) {
	return withDefault(ctx, (*Project).Firestore)
}

// Database returns the default project's Realtime Database client.
func Database(ctx context.Context) (*db.Client, error) {
	return withDefault(ctx, (*Project).Database)
}

// Storage returns the default project's Cloud Storage client.
func Storage(ctx context.Context) (*storage.Client, error) {
	return withDefault(ctx, (*Project).Storage)
}

// AppCheck returns the default project's App Check client.
func AppCheck(ctx context.Context) (*appcheck.Client, error) {
	return withDefault(ctx, (*Project).AppCheck)
}

// RemoteConfig returns the default project's Remote Config client.
func RemoteConfig(ctx context.Context) (*remoteconfig.Client, error) {
	return withDefault(ctx, (*Project).RemoteConfig)
}

func withDefault[T any](ctx context.Context, get func(p *Project, ctx context.Context) (T, error)) (T, error) {
	project, err := ProjectNamed(ctx, "")
	if err != nil {
		var zero T
		return zero, err
	}

	return get(project, ctx)
}

// clientContext is the context the SDK's clients are created with. They
// outlive the request that first asks for them and refresh their tokens
// with it, so it has neither the request's cancellation nor its values,
// such as its trace span or the request scope.
func clientContext(context.Context) context.Context {
	return context.Background()
}
