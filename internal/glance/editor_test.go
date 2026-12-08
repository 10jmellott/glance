package glance

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const editorTestMainConfig = `# keep this comment
editor:
  enabled: true
auth:
  secret-key: %SECRET%
  users:
    admin:
      password: supersecret
      admin: true
    viewer:
      password: supersecret
pages:
  - name: Home
    columns:
      - size: full
        widgets:
          - $include: widgets.yml
`

const editorTestWidgets = "- type: clock\n"

type editorTestEnv struct {
	t         *testing.T
	dir       string
	app       *application
	handler   http.Handler
	secret    []byte
	reloads   *atomic.Int32
	mainPath  string
	widgetsAt string
}

func newEditorTestEnv(t *testing.T) *editorTestEnv {
	t.Helper()

	secret, err := makeAuthSecretKey(AUTH_SECRET_KEY_LENGTH)
	if err != nil {
		t.Fatal(err)
	}
	secretBytes, _ := base64.StdEncoding.DecodeString(secret)

	dir := t.TempDir()
	mainPath := filepath.Join(dir, "glance.yml")
	widgetsPath := filepath.Join(dir, "widgets.yml")

	writeTestFile(t, mainPath, strings.Replace(editorTestMainConfig, "%SECRET%", secret, 1))
	writeTestFile(t, widgetsPath, editorTestWidgets)

	contents, _, err := parseYAMLIncludes(mainPath)
	if err != nil {
		t.Fatal(err)
	}

	config, err := newConfigFromYAML(contents)
	if err != nil {
		t.Fatal(err)
	}

	app, err := newApplication(config)
	if err != nil {
		t.Fatal(err)
	}

	reloads := &atomic.Int32{}
	app.configPath = mainPath
	app.triggerConfigReload = func() bool {
		reloads.Add(1)
		return true
	}

	mux := http.NewServeMux()
	app.registerEditorRoutes(mux)

	return &editorTestEnv{
		t:         t,
		dir:       dir,
		app:       app,
		handler:   mux,
		secret:    secretBytes,
		reloads:   reloads,
		mainPath:  mainPath,
		widgetsAt: widgetsPath,
	}
}

func writeTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (e *editorTestEnv) do(method, path, user string, body any, writeHeader bool) *httptest.ResponseRecorder {
	e.t.Helper()

	var reader *bytes.Reader
	if body != nil {
		encoded, _ := json.Marshal(body)
		reader = bytes.NewReader(encoded)
	} else {
		reader = bytes.NewReader(nil)
	}

	req := httptest.NewRequest(method, path, reader)
	if writeHeader {
		req.Header.Set(editorWriteHeader, "1")
	}

	if user != "" {
		token, err := generateSessionToken(user, e.secret, time.Now())
		if err != nil {
			e.t.Fatal(err)
		}
		req.AddCookie(&http.Cookie{Name: AUTH_SESSION_COOKIE_NAME, Value: token})
	}

	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func (e *editorTestEnv) load() map[string]editorFile {
	e.t.Helper()

	rec := e.do("GET", "/api/editor/config", "admin", nil, false)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("load: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp editorConfigResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		e.t.Fatal(err)
	}

	files := make(map[string]editorFile)
	for _, f := range resp.Files {
		files[f.Path] = f
	}
	return files
}

func TestEditorAccess(t *testing.T) {
	env := newEditorTestEnv(t)

	if rec := env.do("GET", "/api/editor/config", "", nil, false); rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous: expected 401, got %d", rec.Code)
	}

	if rec := env.do("GET", "/api/editor/config", "viewer", nil, false); rec.Code != http.StatusForbidden {
		t.Errorf("non-admin: expected 403, got %d", rec.Code)
	}

	if rec := env.do("GET", "/api/editor/config", "admin", nil, false); rec.Code != http.StatusOK {
		t.Errorf("admin: expected 200, got %d", rec.Code)
	}

	body := editorChangeRequest{Files: []editorFileChange{{Path: "glance.yml", Contents: "x"}}}
	if rec := env.do("PUT", "/api/editor/config", "admin", body, false); rec.Code != http.StatusForbidden {
		t.Errorf("missing write header: expected 403, got %d", rec.Code)
	}
}

func TestEditorLoadReturnsRawFiles(t *testing.T) {
	env := newEditorTestEnv(t)
	files := env.load()

	main, ok := files["glance.yml"]
	if !ok || !main.Main || !main.Editable {
		t.Fatalf("expected editable main file, got %+v", files)
	}

	if !strings.Contains(main.Contents, "# keep this comment") || !strings.Contains(main.Contents, "$include: widgets.yml") {
		t.Errorf("main file should be returned raw, got:\n%s", main.Contents)
	}

	widgets, ok := files["widgets.yml"]
	if !ok || widgets.Main || !widgets.Editable || widgets.Contents != editorTestWidgets {
		t.Errorf("expected included file, got %+v", widgets)
	}
}

func TestEditorSave(t *testing.T) {
	env := newEditorTestEnv(t)
	files := env.load()

	newWidgets := "- type: clock\n  title: Edited\n"
	body := editorChangeRequest{Files: []editorFileChange{
		{Path: "widgets.yml", Contents: newWidgets, Hash: files["widgets.yml"].Hash},
	}}

	rec := env.do("PUT", "/api/editor/config", "admin", body, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	if got, _ := os.ReadFile(env.widgetsAt); string(got) != newWidgets {
		t.Errorf("file not written, got %q", got)
	}

	if got, _ := os.ReadFile(env.widgetsAt + ".bak"); string(got) != editorTestWidgets {
		t.Errorf("backup not written, got %q", got)
	}

	if got, _ := os.ReadFile(env.mainPath); !strings.Contains(string(got), "# keep this comment") {
		t.Error("untouched main file should not change")
	}

	deadline := time.Now().Add(2 * time.Second)
	for env.reloads.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if env.reloads.Load() != 1 {
		t.Errorf("expected 1 reload, got %d", env.reloads.Load())
	}

	// saving again with the old hash must conflict
	rec = env.do("PUT", "/api/editor/config", "admin", body, true)
	if rec.Code != http.StatusConflict {
		t.Errorf("stale hash: expected 409, got %d", rec.Code)
	}
}

func TestEditorRejectsInvalidConfig(t *testing.T) {
	env := newEditorTestEnv(t)
	files := env.load()

	cases := map[string]string{
		"invalid yaml":        "- type: clock\n bad: [",
		"unknown widget type": "- type: not-a-widget\n",
	}

	for name, contents := range cases {
		body := editorChangeRequest{Files: []editorFileChange{
			{Path: "widgets.yml", Contents: contents, Hash: files["widgets.yml"].Hash},
		}}

		if rec := env.do("POST", "/api/editor/validate", "admin", body, true); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: validate expected 422, got %d", name, rec.Code)
		}

		if rec := env.do("PUT", "/api/editor/config", "admin", body, true); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: save expected 422, got %d", name, rec.Code)
		}
	}

	if got, _ := os.ReadFile(env.widgetsAt); string(got) != editorTestWidgets {
		t.Errorf("invalid save must not write, got %q", got)
	}
}

func TestEditorLockoutGuard(t *testing.T) {
	env := newEditorTestEnv(t)
	files := env.load()

	main := strings.Replace(files["glance.yml"].Contents, "      admin: true\n", "", 1)
	body := editorChangeRequest{Files: []editorFileChange{
		{Path: "glance.yml", Contents: main, Hash: files["glance.yml"].Hash},
	}}

	rec := env.do("PUT", "/api/editor/config", "admin", body, true)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "admin") {
		t.Errorf("removing the last admin: expected 422 about admin, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestEditorPathConfinement(t *testing.T) {
	env := newEditorTestEnv(t)
	files := env.load()

	outside := filepath.Join(t.TempDir(), "outside.yml")
	writeTestFile(t, outside, editorTestWidgets)

	// unknown and traversal paths
	for _, path := range []string{"../outside.yml", outside, "other.yml"} {
		body := editorChangeRequest{Files: []editorFileChange{{Path: path, Contents: "x", Hash: "x"}}}
		if rec := env.do("PUT", "/api/editor/config", "admin", body, true); rec.Code != http.StatusBadRequest {
			t.Errorf("path %q: expected 400, got %d", path, rec.Code)
		}
	}

	// introducing a new include outside the config directory
	main := strings.Replace(files["glance.yml"].Contents, "$include: widgets.yml", "$include: "+outside, 1)
	body := editorChangeRequest{Files: []editorFileChange{
		{Path: "glance.yml", Contents: main, Hash: files["glance.yml"].Hash},
	}}
	rec := env.do("POST", "/api/editor/validate", "admin", body, true)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "inside the config directory") {
		t.Errorf("new outside include: expected 422, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestEditorConfigValidation(t *testing.T) {
	base := "pages:\n  - name: Home\n    columns:\n      - size: full\n        widgets: []\n"

	cases := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{"enabled without auth", "editor:\n  enabled: true\n" + base, "allow-unauthenticated"},
		{"enabled without auth, allowed", "editor:\n  enabled: true\n  allow-unauthenticated: true\n" + base, ""},
		{"disabled", base, ""},
	}

	for _, c := range cases {
		_, err := newConfigFromYAML([]byte(c.yaml))
		if c.wantErr == "" && err != nil {
			t.Errorf("%s: unexpected error %v", c.name, err)
		}
		if c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
			t.Errorf("%s: expected error containing %q, got %v", c.name, c.wantErr, err)
		}
	}
}

func TestIsPathInsideDir(t *testing.T) {
	dir := filepath.FromSlash("/app/config")
	cases := map[string]bool{
		"/app/config/glance.yml":        true,
		"/app/config/sub/widgets.yml":   true,
		"/app/config/../secrets.yml":    false,
		"/app/configuration/glance.yml": false,
		"/etc/passwd":                   false,
		"/app/config/..hidden/file.yml": true,
	}

	for path, want := range cases {
		if got := isPathInsideDir(filepath.FromSlash(path), dir); got != want {
			t.Errorf("%s: expected %v, got %v", path, want, got)
		}
	}
}
