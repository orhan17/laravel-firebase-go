package firebase

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const serviceAccount = `{"type": "service_account", "project_id": "from-the-key", "client_email": "sdk@from-the-key.iam.gserviceaccount.com"}`

func TestCredentialsAreTheJSONItself(t *testing.T) {
	p := &Project{name: "app", cfg: ProjectConfig{Credentials: "  " + serviceAccount + "\n"}}

	options, projectID, err := p.options()
	if err != nil {
		t.Fatal(err)
	}
	if projectID != "from-the-key" || len(options) != 1 {
		t.Errorf("got project %q and %d options", projectID, len(options))
	}
}

func TestCredentialsAreAPathRelativeToTheRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "storage"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "storage", "firebase.json"), []byte(serviceAccount), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"storage/firebase.json", filepath.Join(root, "storage", "firebase.json")} {
		p := &Project{name: "app", root: root, cfg: ProjectConfig{Credentials: path}}
		if _, projectID, err := p.options(); err != nil || projectID != "from-the-key" {
			t.Errorf("%s: got %q, %v", path, projectID, err)
		}
	}
}

func TestTheConfiguredProjectIDWinsOverTheKeys(t *testing.T) {
	p := &Project{name: "app", cfg: ProjectConfig{Credentials: serviceAccount, ProjectID: "configured"}}

	if _, projectID, _ := p.options(); projectID != "configured" {
		t.Errorf("got %q", projectID)
	}
}

func TestOnlyAServiceAccountKeyIsAccepted(t *testing.T) {
	for name, credentials := range map[string]string{
		"external account": `{"type": "external_account", "credential_source": {"url": "http://169.254.169.254/token"}}`,
		"user":             `{"type": "authorized_user"}`,
		"no type":          `{"project_id": "x"}`,
	} {
		p := &Project{name: "app", cfg: ProjectConfig{Credentials: credentials}}
		if _, _, err := p.options(); err == nil || !strings.Contains(err.Error(), "service account") {
			t.Errorf("%s: want a service account error, got %v", name, err)
		}
	}
}

func TestUnreadableCredentialsNameTheProject(t *testing.T) {
	for _, credentials := range []string{"missing.json", "{not json"} {
		p := &Project{name: "marketing", root: t.TempDir(), cfg: ProjectConfig{Credentials: credentials}}
		if _, _, err := p.options(); err == nil || !strings.Contains(err.Error(), "marketing") {
			t.Errorf("%s: want an error naming the project, got %v", credentials, err)
		}
	}
}

func TestWithoutCredentialsTheSDKFindsThem(t *testing.T) {
	p := &Project{name: "app", cfg: ProjectConfig{ProjectID: "configured"}}

	options, projectID, err := p.options()
	if err != nil || projectID != "configured" || len(options) != 0 {
		t.Errorf("got %q, %d options, %v", projectID, len(options), err)
	}
}
