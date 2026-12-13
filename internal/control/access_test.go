package control

import (
	"bytes"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ictusidera/mediatrix/internal/config"
)

func TestApplicationAuthorizationAndAudit(t *testing.T) {
	b := &mockBackend{}
	s := newTestServer(t, b)
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	path := filepath.Join(t.TempDir(), "app.token")
	token := strings.Repeat("x", 32)
	if err := os.WriteFile(path, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	app := config.Application{Name: "calculator", TokenFile: path, Services: []string{"service:add"}}
	if err := s.ConfigureApps([]config.Application{app, app}, logger); err == nil {
		t.Fatal("duplicate token accepted")
	}
	if err := s.ConfigureApps([]config.Application{app}, logger); err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string) int {
		r := request(method, path, body)
		r.Header.Set("Authorization", "Bearer "+token)
		if path == "/v1/files" {
			r.Header.Set("Content-Type", "application/octet-stream")
		}
		return execute(s, r).Code
	}
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/v1/node", ""}, {"PUT", "/v1/services", "{}"}, {"DELETE", "/v1/services?name=service:add", ""},
		{"POST", "/v1/call", `{"service":"service:admin","method":"secret-data","params":{}}`},
		{"POST", "/v1/files", "test"}, {"PUT", "/v1/files/access", "{}"}, {"POST", "/v1/fetch", "{}"},
		{"GET", "/v1/files/" + strings.Repeat("a", 64), ""}, {"GET", "/secret-data", ""},
	} {
		if code := call(tc.method, tc.path, tc.body); code != 403 {
			t.Errorf("%s status %d", tc.path, code)
		}
	}
	if b.calls.Load() != 0 {
		t.Fatal("unauthorized backend access")
	}
	if call("POST", "/v1/call", `{"service":"service:add","method":"add","params":"secret-data"}`) != 200 {
		t.Fatal("allowed service denied")
	}
	app.Upload = true
	app.ReadFiles = true
	if err := s.ConfigureApps([]config.Application{app}, logger); err != nil {
		t.Fatal(err)
	}
	if call("POST", "/v1/files", "test") != 201 || call("GET", "/v1/files/"+strings.Repeat("a", 64), "") != 200 {
		t.Fatal("file access denied")
	}
	if call("PUT", "/v1/files/access", "{}") != http.StatusForbidden {
		t.Fatal("ACL update allowed")
	}
	if strings.Contains(logs.String(), token) || strings.Contains(logs.String(), "secret-data") || !strings.Contains(logs.String(), `"status":403`) {
		t.Fatal("invalid audit data")
	}
}

func TestNarrowGrants(t *testing.T) {
	b := &mockBackend{}
	s := newTestServer(t, b)
	token := strings.Repeat("z", 32)
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	app := config.Application{Name: "reader", TokenFile: path, Methods: map[string][]string{"service:a": {"get"}}, FileKeys: []string{testKey}}
	if err := s.ConfigureApps([]config.Application{app}, slog.Default()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/v1/call", `{"service":"service:a","method":"delete","params":{}}`, 403},
		{"POST", "/v1/call", `{"service":"service:a","method":"get","params":{}}`, 200},
		{"POST", "/v1/fetch", `{"key":"file:sha256:` + strings.Repeat("b", 64) + `"}`, 403},
		{"GET", "/v1/files/" + strings.Repeat("b", 64), "", 403},
		{"POST", "/v1/fetch", `{"key":"` + testKey + `"}`, 200},
		{"GET", "/v1/files/" + strings.TrimPrefix(testKey, "file:sha256:"), "", 200},
	} {
		r := request(tc.method, tc.path, tc.body)
		r.Header.Set("Authorization", "Bearer "+token)
		if got := execute(s, r).Code; got != tc.want {
			t.Errorf("%s got %d want %d", tc.path, got, tc.want)
		}
	}
}
