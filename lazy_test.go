package firebase

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestAFailedClientIsCreatedAgainOnTheNextCall(t *testing.T) {
	root := t.TempDir()
	p := &Project{name: "app", root: root, cfg: ProjectConfig{Credentials: "firebase.json"}}

	// The key's file is mounted a moment after the app starts.
	if _, err := p.Messaging(context.Background()); err == nil {
		t.Fatal("want an error without the key")
	}

	if err := os.WriteFile(filepath.Join(root, "firebase.json"), serviceAccountKey(t), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := p.Messaging(context.Background())
	if err != nil {
		t.Fatalf("want the client once the key is there, got %v", err)
	}

	// Once created, the client is kept.
	if err := os.Remove(filepath.Join(root, "firebase.json")); err != nil {
		t.Fatal(err)
	}
	if again, err := p.Messaging(context.Background()); err != nil || again != first {
		t.Errorf("want the same client, got %p, %v", again, err)
	}
}

func TestALazyValueKeepsOnlySuccesses(t *testing.T) {
	var l lazy[int]
	calls := 0
	create := func(fail bool) func() (int, error) {
		return func() (int, error) {
			calls++
			if fail {
				return 0, errors.New("blip")
			}

			return calls, nil
		}
	}

	if _, err := l.get(create(true)); err == nil {
		t.Fatal("want the error")
	}
	if v, err := l.get(create(false)); err != nil || v != 2 {
		t.Fatalf("got %d, %v", v, err)
	}
	if v, err := l.get(create(true)); err != nil || v != 2 || calls != 2 {
		t.Errorf("want the kept value 2 after 2 calls, got %d, %v after %d", v, err, calls)
	}
}

type ctxKey struct{}

func TestClientsDontKeepTheFirstRequestsValues(t *testing.T) {
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), ctxKey{}, "request scope"))
	defer cancel()

	if got := clientContext(ctx).Value(ctxKey{}); got != nil {
		t.Errorf("the clients' context keeps %v", got)
	}
	cancel()
	if err := clientContext(ctx).Err(); err != nil {
		t.Errorf("the clients' context ends with the request: %v", err)
	}
}

func serviceAccountKey(t *testing.T) []byte {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]string{
		"type":           "service_account",
		"project_id":     "from-the-key",
		"private_key_id": "1",
		"private_key":    string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email":   "sdk@from-the-key.iam.gserviceaccount.com",
		"client_id":      "1",
		"token_uri":      "https://oauth2.googleapis.com/token",
	})
	if err != nil {
		t.Fatal(err)
	}

	return data
}
