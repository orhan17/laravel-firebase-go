package firebase_test

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/api/option"

	laravel "go.laravel.com"
	laravelauth "go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/notification"
	"go.laravel.com/routing"
	"go.laravel.com/schema"
	"go.laravel.com/web"

	firebase "github.com/orhan17/laravel-firebase-go"
)

// projectID is the Firebase project the tests configure.
const projectID = "demo-project"

// User is the application's user, found by its Firebase UID.
type User struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	FirebaseUID string    `json:"firebase_uid"`
	Password    string    `json:"password"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// AuthIdentifier, AuthPassword and AuthRememberToken implement auth.Authenticatable.
func (u User) AuthIdentifier() string    { return strconv.FormatInt(u.ID, 10) }
func (u User) AuthPassword() string      { return u.Password }
func (u User) AuthRememberToken() string { return "" }

func createUsersTable(ctx context.Context) error {
	return schema.Create(ctx, "users", func(table *schema.Blueprint) {
		table.ID()
		table.String("name")
		table.String("firebase_uid").Unique()
		table.String("password").Default("")
		table.Timestamps()
	})
}

// Phone is a notifiable with FCM registration tokens.
type Phone struct {
	Tokens []string
}

func (p *Phone) FCMTokens() []string { return p.Tokens }

// Push is a notification with one FCM message.
type Push struct {
	Message firebase.Message
}

func (p Push) Messages(context.Context, *Phone) (notification.Messages, error) {
	return notification.Messages{Channels: []any{p.Message}}, nil
}

// Broadcast is Push for an on-demand notification.
type Broadcast struct {
	Message firebase.Message
}

func (b Broadcast) Messages(context.Context, notification.Routes) (notification.Messages, error) {
	return notification.Messages{Channels: []any{b.Message}}, nil
}

// me answers with the user and the UID of the token that authenticated them.
func me(r *web.Request) *web.Response {
	uid := "none"
	if token := firebase.IDToken(r); token != nil {
		uid = token.UID
	}

	return web.Text(fmt.Sprintf("%s, token %s", r.User[User]().Name, uid))
}

// login signs the first user in with the session.
func login(r *web.Request) *web.Response {
	user, err := model.Query[User]().First(r)
	if err != nil {
		return web.Fail(err)
	}
	if err := laravelauth.Login(r, &user, false); err != nil {
		return web.Fail(err)
	}

	return web.Text("signed in")
}

// fakeFirebase stands in for FCM and the Auth emulator.
type fakeFirebase struct {
	*httptest.Server

	mu       sync.Mutex
	messages []map[string]any
	// answers are FCM's answers by the token's or topic's prefix.
	answers map[string]func(w http.ResponseWriter)
	// validSince is when the users' sessions were last revoked.
	validSince time.Time
	disabled   bool
	// down makes the Auth emulator fail.
	down bool
}

func newFakeFirebase(t testing.TB) *fakeFirebase {
	t.Helper()

	f := &fakeFirebase{answers: map[string]func(w http.ResponseWriter){}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)

	// The Auth emulator verifies ID tokens without signatures and asks it,
	// not Google, about users.
	t.Setenv("FIREBASE_AUTH_EMULATOR_HOST", strings.TrimPrefix(f.URL, "http://"))

	return f
}

func (f *fakeFirebase) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)

	switch {
	case r.URL.Path == "/projects/"+projectID+"/messages:send":
		var request struct {
			Message map[string]any `json:"message"`
		}
		if err := json.Unmarshal(body, &request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		f.mu.Lock()
		f.messages = append(f.messages, request.Message)
		f.mu.Unlock()

		recipient, _ := request.Message["token"].(string)
		if topic, ok := request.Message["topic"].(string); ok {
			recipient = topic
		}
		for prefix, answer := range f.answers {
			if strings.HasPrefix(recipient, prefix) {
				answer(w)
				return
			}
		}
		fmt.Fprintf(w, `{"name":"projects/%s/messages/1"}`, projectID)

	case strings.HasSuffix(r.URL.Path, "/accounts:lookup") && f.down:
		http.Error(w, `{"error":{"code":500,"message":"INTERNAL","status":"INTERNAL"}}`, http.StatusInternalServerError)

	case strings.HasSuffix(r.URL.Path, "/accounts:lookup"):
		fmt.Fprintf(w, `{"users":[{"localId":"uid-taylor","disabled":%v,"validSince":"%d"}]}`, f.disabled, f.validSince.Unix())

	default:
		http.NotFound(w, r)
	}
}

// fcmError answers as FCM does when it refuses a message.
func fcmError(status int, code, errorCode string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"error":{"code":%d,"message":"refused","status":%q,"details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":%q}]}}`, status, code, errorCode)
	}
}

// sent returns the messages FCM received, by token or topic.
func (f *fakeFirebase) sent() map[string]map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()

	sent := map[string]map[string]any{}
	for _, message := range f.messages {
		recipient, _ := message["token"].(string)
		if topic, ok := message["topic"].(string); ok {
			recipient = "/topics/" + topic
		}
		sent[recipient] = message
	}

	return sent
}

// project configures a project that talks to the fake.
func (f *fakeFirebase) project() firebase.ProjectConfig {
	return firebase.ProjectConfig{
		ProjectID: projectID,
		Options:   []option.ClientOption{option.WithEndpoint(f.URL), option.WithoutAuthentication()},
	}
}

func newApp(t testing.TB, f *fakeFirebase, configure ...func(cfg *firebase.Config)) *laraveltest.Client {
	t.Helper()

	configure = append([]func(cfg *firebase.Config){func(cfg *firebase.Config) {
		cfg.Projects[firebase.DefaultProject] = f.project()
	}}, configure...)

	return laraveltest.New(t, laravel.Options{
		Drivers:    []db.Driver{sqlite.Driver},
		Packages:   []laravel.Package{firebase.New(configure...)},
		Migrations: []db.Migration{{Name: "0001_01_01_000000_create_users_table", Run: createUsersTable}},
		Routes: laravel.Routes{
			API: func(route *routing.Router, _ *config.Config) {
				route.Middleware(firebase.Authenticate(firebase.ByUID[User]("firebase_uid"))).Get("/me", me)
			},
			Web: func(route *routing.Router, _ *config.Config) {
				route.Middleware(laravelauth.Session[User]{}).Group(func(route *routing.Router) {
					route.Get("/login", login)
					route.Middleware(firebase.Authenticate(firebase.ByUID[User]("firebase_uid"))).Get("/me", me)
				})
			},
		},
	}, laraveltest.Env(map[string]string{
		"DATABASE_URL":     "sqlite::memory:",
		"QUEUE_CONNECTION": "sync",
	}), laraveltest.RefreshDatabase)
}

// idToken is an unsigned ID token of uid, which the Auth emulator accepts.
func idToken(uid string, claims map[string]any) string {
	now := time.Now()
	payload := map[string]any{
		"iss":       "https://securetoken.google.com/" + projectID,
		"aud":       projectID,
		"auth_time": now.Unix(),
		"iat":       now.Unix(),
		"exp":       now.Add(time.Hour).Unix(),
		"sub":       uid,
		"user_id":   uid,
		"firebase":  map[string]any{"sign_in_provider": "password"},
	}
	for name, value := range claims {
		payload[name] = value
	}

	header, _ := json.Marshal(map[string]any{"alg": "none", "typ": "JWT"})
	body, _ := json.Marshal(payload)

	return base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(body) + "."
}
