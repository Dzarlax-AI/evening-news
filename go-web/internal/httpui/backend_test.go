package httpui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"github.com/Dzarlax-AI/evening-news/go-web/internal/auth"
	"github.com/Dzarlax-AI/evening-news/go-web/internal/backend"
	"github.com/Dzarlax-AI/evening-news/go-web/internal/transport"
)

type fakeBackendOps struct {
	calls            int
	raw              json.RawMessage
	err              error
	download         *backend.Download
	uploadReaderType string
}
type fakePushOps struct {
	*fakeBackendOps
	capability, clientIP, operation string
	body                            json.RawMessage
	method                          string
	status                          int
}

func (f *fakePushOps) Push(_ context.Context, method, operation, capability, clientIP string, body json.RawMessage) (json.RawMessage, int, error) {
	f.method = method
	f.operation = operation
	f.capability = capability
	f.clientIP = clientIP
	f.body = body
	return f.raw, f.status, nil
}

func (f *fakeBackendOps) result() (json.RawMessage, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return f.raw, nil
}
func (f *fakeBackendOps) AnalyzeCategories(context.Context, backend.CategoryAnalysisRequest) (json.RawMessage, error) {
	return f.result()
}
func (f *fakeBackendOps) InvalidateCategoryCache(context.Context) error { f.calls++; return f.err }
func (f *fakeBackendOps) TelegramConfiguration(context.Context) (json.RawMessage, error) {
	return f.result()
}
func (f *fakeBackendOps) TestTelegram(context.Context) (json.RawMessage, error) { return f.result() }
func (f *fakeBackendOps) TelegramSettingsUpdated(context.Context) error         { f.calls++; return f.err }
func (f *fakeBackendOps) ListBackups(context.Context) (json.RawMessage, error)  { return f.result() }
func (f *fakeBackendOps) DownloadBackup(context.Context, string) (*backend.Download, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	if f.download != nil {
		return f.download, nil
	}
	return &backend.Download{Body: io.NopCloser(strings.NewReader("archive")), ContentType: "application/gzip", Filename: "db.tar.gz", Size: 7}, nil
}
func (f *fakeBackendOps) UploadBackup(_ context.Context, _ string, data io.Reader, _ int64) (json.RawMessage, error) {
	f.uploadReaderType = fmt.Sprintf("%T", data)
	return f.result()
}
func (f *fakeBackendOps) RestoreBackup(context.Context, string) (json.RawMessage, error) {
	return f.result()
}
func (f *fakeBackendOps) CleanupBackups(context.Context, int) (json.RawMessage, error) {
	return f.result()
}
func (f *fakeBackendOps) BackupSchedule(context.Context) (json.RawMessage, error) { return f.result() }
func (f *fakeBackendOps) UpdateBackupSchedule(context.Context, backend.BackupScheduleRequest) (json.RawMessage, error) {
	return f.result()
}
func (f *fakeBackendOps) ProcessMonitor(context.Context) (json.RawMessage, error) { return f.result() }
func (f *fakeBackendOps) CleanupProcesses(context.Context) (json.RawMessage, error) {
	return f.result()
}
func (f *fakeBackendOps) RunMigrations(context.Context) (json.RawMessage, error) { return f.result() }

func TestBackendRoutesRequireAdminBeforeCallingOperation(t *testing.T) {
	service := auth.New(auth.Config{Username: "admin", Password: "secret", JWTSecret: "test-signing-key"})
	ops := &fakeBackendOps{raw: json.RawMessage(`{"success":true}`)}
	mux := http.NewServeMux()
	RegisterBackend(mux, service, ops)
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/api/v1/telegram/test", nil))
	if resp.Code != http.StatusUnauthorized || ops.calls != 0 {
		t.Fatalf("status=%d backend calls=%d", resp.Code, ops.calls)
	}
}

func TestPublicPushForwardsOnlyCapabilityAndTrustedCanonicalIP(t *testing.T) {
	_, proxy, _ := net.ParseCIDR("10.0.0.0/8")
	ops := &fakePushOps{fakeBackendOps: &fakeBackendOps{raw: json.RawMessage(`{"installation_id":"11111111-1111-4111-8111-111111111111","state":"pending","subscription_version":1}`)}, status: http.StatusAccepted}
	mux := http.NewServeMux()
	RegisterBackend(mux, auth.New(auth.Config{Username: "admin", Password: "secret", JWTSecret: "test-signing-key"}), ops, []string{"10.0.0.0/8"})
	wrapped, err := (transport.Policy{TrustedProxies: []*net.IPNet{proxy}, PublicOrigin: "https://news.test", Development: true}).Wrap(mux)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"installation_id":"11111111-1111-4111-8111-111111111111","device_token":"aabb","locale":"ru","environment":"sandbox"}`
	req := httptest.NewRequest(http.MethodPost, "https://news.test/api/public/push/installations", strings.NewReader(body))
	req.RemoteAddr = "10.0.0.3:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-For", "198.51.100.8")
	req.Header.Set("Authorization", "Bearer AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
	req.Header.Set("X-Push-Capability", "spoofed")
	req.Header.Set("X-Canonical-Client-IP", "192.0.2.1")
	resp := httptest.NewRecorder()
	wrapped.ServeHTTP(resp, req)
	if resp.Code != http.StatusAccepted || ops.capability != "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" || ops.clientIP != "198.51.100.8" || ops.operation != "/push/installations" || ops.method != http.MethodPost || string(ops.body) != body {
		t.Fatalf("status=%d cap=%q ip=%q op=%q body=%s", resp.Code, ops.capability, ops.clientIP, ops.operation, ops.body)
	}
}

func TestPublicPushRejectsMalformedRegistrationBeforePrivateCall(t *testing.T) {
	ops := &fakePushOps{fakeBackendOps: &fakeBackendOps{raw: json.RawMessage(`{}`)}}
	mux := http.NewServeMux()
	RegisterBackend(mux, auth.New(auth.Config{Username: "a", Password: "b", JWTSecret: "signing-key"}), ops)
	req := httptest.NewRequest(http.MethodPost, "https://news.test/api/public/push/installations", strings.NewReader(`{"installation_id":null,"device_token":"aabb","locale":"ru","environment":"sandbox"}`))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Authorization", "Bearer AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
	wrapped, err := (transport.Policy{Development: true}).Wrap(mux)
	if err != nil {
		t.Fatal(err)
	}
	resp := httptest.NewRecorder()
	wrapped.ServeHTTP(resp, req)
	if resp.Code != 400 || ops.method != "" {
		t.Fatalf("status=%d backend method=%q", resp.Code, ops.method)
	}
}

func TestPublicPushReconcilesSafeConflictThroughRealPrivateClient(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	privateStatus := http.StatusConflict
	privateBody := `{"installation_id":"` + id + `","state":"active","subscription_version":2}`
	private := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/web/v1/push/installations/"+id || r.Method != http.MethodPut || r.Header.Get("Authorization") != "Bearer web-backend-secret" || r.Header.Get("X-Push-Capability") != "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" || r.Header.Get("X-Canonical-Client-IP") != "127.0.0.1" {
			t.Errorf("private request %s %s headers=%v", r.Method, r.URL.Path, r.Header)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(privateStatus)
		_, _ = io.WriteString(w, privateBody)
	}))
	defer private.Close()
	client, err := backend.NewClient(backend.Config{BaseURL: private.URL, Token: "web-backend-secret"})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	RegisterBackend(mux, auth.New(auth.Config{Username: "admin", Password: "secret", JWTSecret: "test-signing-key"}), client)
	wrapped, err := (transport.Policy{Development: true}).Wrap(mux)
	if err != nil {
		t.Fatal(err)
	}
	call := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "https://news.test/api/public/push/installations/"+id, strings.NewReader(`{"expected_version":1,"device_token":"aabb","locale":"ru","environment":"sandbox"}`))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("Authorization", "Bearer AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
		w := httptest.NewRecorder()
		wrapped.ServeHTTP(w, req)
		return w
	}
	resp := call()
	if resp.Code != http.StatusConflict || !strings.Contains(resp.Body.String(), `"subscription_version":2`) || !strings.Contains(resp.Body.String(), `"state":"active"`) {
		t.Fatalf("safe conflict not forwarded: %d %s", resp.Code, resp.Body.String())
	}
	privateStatus = http.StatusUnauthorized
	privateBody = `{"installation_id":"` + id + `","state":"active","subscription_version":2}`
	resp = call()
	if resp.Code != http.StatusUnauthorized || strings.Contains(resp.Body.String(), `"subscription_version"`) || strings.Contains(resp.Body.String(), `"state"`) {
		t.Fatalf("unauthorized private response leaked state: %d %s", resp.Code, resp.Body.String())
	}
	privateStatus = http.StatusConflict
	privateBody = `{"installation_id":"22222222-2222-4222-8222-222222222222","state":"active","subscription_version":2}`
	resp = call()
	if resp.Code != http.StatusConflict || strings.Contains(resp.Body.String(), `"subscription_version"`) || strings.Contains(resp.Body.String(), `"state"`) {
		t.Fatalf("mismatched private status was not hidden: %d %s", resp.Code, resp.Body.String())
	}
}

func TestTelegramDiagnosticDelegatesOnceAndPreservesBackendStatus(t *testing.T) {
	service := auth.New(auth.Config{Username: "admin", Password: "secret", JWTSecret: "test-signing-key"})
	token, err := service.Mint("admin", auth.LevelAdmin)
	if err != nil {
		t.Fatal(err)
	}
	ops := &fakeBackendOps{raw: json.RawMessage(`{"success":true}`)}
	mux := http.NewServeMux()
	RegisterBackend(mux, service, ops)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/telegram/test", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, req)
	if resp.Code != 200 || ops.calls != 1 || resp.Body.String() != `{"success":true}` {
		t.Fatalf("status=%d calls=%d body=%q", resp.Code, ops.calls, resp.Body.String())
	}

	ops.err = &backend.APIError{Status: http.StatusConflict, Detail: "operation conflict"}
	req = httptest.NewRequest(http.MethodPost, "/api/v1/telegram/test", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp = httptest.NewRecorder()
	mux.ServeHTTP(resp, req)
	if resp.Code != http.StatusConflict || strings.Contains(resp.Body.String(), "traceback") {
		t.Fatalf("status=%d body=%q", resp.Code, resp.Body.String())
	}
}

func TestWorkerModeBackendConflictsPreserveAnalysisAndCleanupContracts(t *testing.T) {
	service := auth.New(auth.Config{Username: "admin", Password: "secret", JWTSecret: "test-signing-key"})
	token, err := service.Mint("admin", auth.LevelAdmin)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, method, path, body string
	}{
		{"AI category analysis is unavailable in queue-only mode", http.MethodPost, "/api/v1/categories/ai-category-analysis", `{}`},
		{"process cleanup remains owned by collector", http.MethodPost, "/api/v1/system/process-monitor/cleanup", ``},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ops := &fakeBackendOps{err: &backend.APIError{Status: http.StatusConflict, Detail: "operation is not supported in worker mode"}}
			mux := http.NewServeMux()
			RegisterBackend(mux, service, ops)
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			req.Header.Set("Authorization", "Bearer "+token)
			resp := httptest.NewRecorder()
			mux.ServeHTTP(resp, req)
			if resp.Code != http.StatusConflict || ops.calls != 1 || !strings.Contains(resp.Body.String(), "operation is not supported") {
				t.Fatalf("status=%d calls=%d body=%q", resp.Code, ops.calls, resp.Body.String())
			}
		})
	}
}

func TestBackupDownloadAndUnsafeFilename(t *testing.T) {
	service := auth.New(auth.Config{Username: "admin", Password: "secret", JWTSecret: "test-signing-key"})
	token, _ := service.Mint("admin", auth.LevelAdmin)
	ops := &fakeBackendOps{}
	mux := http.NewServeMux()
	RegisterBackend(mux, service, ops)
	call := func(uri string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, uri, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	resp := call("/api/v1/backup/download/db.tar.gz")
	if resp.Code != 200 || resp.Body.String() != "archive" || resp.Header().Get("Content-Type") != "application/gzip" {
		t.Fatalf("status=%d body=%q headers=%v", resp.Code, resp.Body.String(), resp.Header())
	}
	resp = call("/api/v1/backup/download/%2e%2e%2fsecret.tar.gz")
	if resp.Code != http.StatusBadRequest || ops.calls != 1 {
		t.Fatalf("status=%d backend calls=%d", resp.Code, ops.calls)
	}
}

type observedReader struct {
	remaining int
	readBytes int
}

func (r *observedReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	if len(p) > 1024 {
		p = p[:1024]
	}
	if len(p) > r.remaining {
		p = p[:r.remaining]
	}
	for i := range p {
		p[i] = 'x'
	}
	r.remaining -= len(p)
	r.readBytes += len(p)
	return len(p), nil
}

type observingWriter struct {
	header         http.Header
	status         int
	reader         *observedReader
	wroteBeforeEOF bool
}

func (w *observingWriter) Header() http.Header  { return w.header }
func (w *observingWriter) WriteHeader(code int) { w.status = code }
func (w *observingWriter) Write(p []byte) (int, error) {
	if w.reader.remaining > 0 {
		w.wroteBeforeEOF = true
	}
	return len(p), nil
}

func TestBackupDownloadStreamsAndRejectsUnknownLength(t *testing.T) {
	service := auth.New(auth.Config{Username: "admin", Password: "secret", JWTSecret: "test-signing-key"})
	token, _ := service.Mint("admin", auth.LevelAdmin)
	reader := &observedReader{remaining: 8 << 20}
	ops := &fakeBackendOps{download: &backend.Download{Body: io.NopCloser(reader), ContentType: "application/gzip", Filename: "db.tar.gz", Size: int64(reader.remaining)}}
	h := &backendHandler{ops: ops}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/backup/download/db.tar.gz", nil)
	req.SetPathValue("filename", "db.tar.gz")
	req.Header.Set("Authorization", "Bearer "+token)
	w := &observingWriter{header: make(http.Header), reader: reader}
	h.downloadBackup(w, req)
	if w.status != http.StatusOK || !w.wroteBeforeEOF || reader.remaining != 0 {
		t.Fatalf("status=%d streamed-before-eof=%t remaining=%d", w.status, w.wroteBeforeEOF, reader.remaining)
	}
	if got := w.header.Get("Content-Length"); got != "8388608" {
		t.Fatalf("content length = %q", got)
	}

	ops.download = &backend.Download{Body: io.NopCloser(strings.NewReader("archive")), ContentType: "application/gzip", Filename: "db.tar.gz", Size: -1}
	req = httptest.NewRequest(http.MethodGet, "/api/v1/backup/download/db.tar.gz", nil)
	req.SetPathValue("filename", "db.tar.gz")
	w2 := httptest.NewRecorder()
	h.downloadBackup(w2, req)
	if w2.Code != http.StatusBadGateway {
		t.Fatalf("unknown length status=%d", w2.Code)
	}
}

func TestBackendUnavailableIs503(t *testing.T) {
	service := auth.New(auth.Config{Username: "admin", Password: "secret", JWTSecret: "test-signing-key"})
	token, _ := service.Mint("admin", auth.LevelAdmin)
	mux := http.NewServeMux()
	RegisterBackend(mux, service, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/process-monitor", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestUnsafeBackupUploadIsRejectedBeforeBackend(t *testing.T) {
	service := auth.New(auth.Config{Username: "admin", Password: "secret", JWTSecret: "test-signing-key"})
	token, _ := service.Mint("admin", auth.LevelAdmin)
	ops := &fakeBackendOps{raw: json.RawMessage(`{"success":true}`)}
	mux := http.NewServeMux()
	RegisterBackend(mux, service, ops)
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="../backup.tar.gz"`},
		"Content-Type":        {"application/gzip"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(part, "fixture")
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/backup/upload", &body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", form.FormDataContentType())
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, req)
	if resp.Code != http.StatusBadRequest || ops.calls != 0 {
		t.Fatalf("status=%d backend calls=%d body=%s", resp.Code, ops.calls, resp.Body.String())
	}
}

type repeatByteReader struct{ remaining int64 }

func (r *repeatByteReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	for i := range p {
		p[i] = 'x'
	}
	r.remaining -= int64(len(p))
	return len(p), nil
}

func TestOversizedBackupUploadIsRejectedBeforeBackend(t *testing.T) {
	service := auth.New(auth.Config{Username: "admin", Password: "secret", JWTSecret: "test-signing-key"})
	token, _ := service.Mint("admin", auth.LevelAdmin)
	ops := &fakeBackendOps{raw: json.RawMessage(`{"success":true}`)}
	mux := http.NewServeMux()
	RegisterBackend(mux, service, ops)
	boundary := "oversized-boundary"
	prefix := "--" + boundary + "\r\nContent-Disposition: form-data; name=\"file\"; filename=\"large.tar.gz\"\r\nContent-Type: application/gzip\r\n\r\n"
	body := io.MultiReader(strings.NewReader(prefix), &repeatByteReader{remaining: maxBackupUpload + (128 << 10) + 1})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/backup/upload", body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, req)
	if resp.Code != http.StatusRequestEntityTooLarge || ops.calls != 0 {
		t.Fatalf("status=%d backend calls=%d", resp.Code, ops.calls)
	}
}

func TestBackupUploadUsesDiskBackedMultipartSpool(t *testing.T) {
	service := auth.New(auth.Config{Username: "admin", Password: "secret", JWTSecret: "test-signing-key"})
	token, _ := service.Mint("admin", auth.LevelAdmin)
	ops := &fakeBackendOps{raw: json.RawMessage(`{"success":true}`)}
	mux := http.NewServeMux()
	RegisterBackend(mux, service, ops)
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", "backup.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	// Above ParseMultipartForm's 1 MiB memory budget, the handler must pass a
	// disk-backed file to the streaming backend client.
	_, _ = io.Copy(part, &repeatByteReader{remaining: (2 << 20)})
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/backup/upload", &body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", form.FormDataContentType())
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK || ops.calls != 1 {
		t.Fatalf("status=%d backend calls=%d body=%s", resp.Code, ops.calls, resp.Body.String())
	}
	// Multipart FormFile returns an *os.File when the request exceeds the
	// memory budget; upload handling can then stream it without an extra copy.
	if ops.uploadReaderType != "*os.File" {
		t.Fatalf("upload reader type = %q, want *os.File", ops.uploadReaderType)
	}
}

type pilotOps struct{ *fakeBackendOps }

func (f *pilotOps) StoryPilot(context.Context) (json.RawMessage, error) { return f.result() }

func TestStoryPilotAdminReadOnly(t *testing.T) {
	mux := http.NewServeMux()
	ops := &pilotOps{&fakeBackendOps{raw: json.RawMessage(`{"state":"running","topics":[]}`)}}
	RegisterBackend(mux, adminTestService(), ops)
	for _, tc := range []struct {
		method, query, auth string
		want                int
	}{
		{"GET", "", "", 401},
		{"GET", "", "Basic dXNlcjpwYXNz", 401},
		{"GET", "?override=1", adminBasicHeader(), 422},
		{"POST", "", adminBasicHeader(), 405},
		{"GET", "", adminBasicHeader(), 200},
	} {
		r := httptest.NewRequest(tc.method, "/api/v1/topics/pilot"+tc.query, nil)
		r.Header.Set("Authorization", tc.auth)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s %s got %d, want %d", tc.method, tc.query, w.Code, tc.want)
		}
		if tc.want == 200 && (w.Body.String() != string(ops.raw) || !strings.Contains(w.Header().Get("Cache-Control"), "no-store")) {
			t.Error("unexpected pilot response or cache policy")
		}
	}
	if ops.calls != 1 {
		t.Fatalf("pilot reads %d", ops.calls)
	}
}

type archiveOps struct {
	*fakeBackendOps
	query string
}

func (f *archiveOps) StoryArchive(_ context.Context, q string) (json.RawMessage, error) {
	f.query = q
	return f.result()
}

func TestStoryArchiveAdminReadOnly(t *testing.T) {
	mux := http.NewServeMux()
	ops := &archiveOps{fakeBackendOps: &fakeBackendOps{raw: json.RawMessage(`{"state":"running","topics":[]}`)}}
	RegisterBackend(mux, adminTestService(), ops)
	for _, tc := range []struct {
		method, query, auth string
		want                int
		forward             string
	}{
		{"GET", "", "", 401, ""},
		{"GET", "", "Basic dXNlcjpwYXNz", 401, ""},
		{"POST", "", adminBasicHeader(), 405, ""},
		{"GET", "?state=ready", adminBasicHeader(), 422, ""},
		{"GET", "?q=a%26b&offset=25&group=forming", adminBasicHeader(), 200, "group=forming&offset=25&q=a%26b"},
		{"GET", "?id=94&offset=400&group=ready&q=x", adminBasicHeader(), 200, "id=94"},
		{"GET", "", adminBasicHeader(), 200, ""},
	} {
		r := httptest.NewRequest(tc.method, "/api/v1/topics/archive"+tc.query, nil)
		r.Header.Set("Authorization", tc.auth)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s %s got %d, want %d", tc.method, tc.query, w.Code, tc.want)
		}
		if tc.want == 200 && (ops.query != tc.forward || w.Body.String() != string(ops.raw) || !strings.Contains(w.Header().Get("Cache-Control"), "no-store")) {
			t.Error("unexpected archive request, response or cache policy")
		}
	}
	if ops.calls != 3 {
		t.Fatalf("archive reads %d", ops.calls)
	}
}

func TestStoryArchiveQuery(t *testing.T) {
	for _, q := range []string{"as_of=2026-12-13", "group=revived", "q=one&q=two", "q=%FF", "q=bad%", "q=a%00b", "q=" + strings.Repeat("я", 201), "group=", "group=all", "group=ready&group=review", "offset=-1", "offset=NaN", "id=0", "id=-12", "id=409&limit=50", "id=9223372036854775808"} {
		if _, ok := storyArchiveQuery(q); ok {
			t.Errorf("accepted malformed query %q", q)
		}
	}
	for _, q := range []string{"q=" + strings.Repeat("%D1%8F", 200), "id=1", "offset=0", "group=single", "group=ready", "group=merged", "group=review", "group=forming"} {
		if _, ok := storyArchiveQuery(q); !ok {
			t.Errorf("rejected valid query %q", q)
		}
	}
}

type libraryOps struct {
	*fakeBackendOps
	id     int64
	query  string
	review backend.StoryReview
}

func (f *libraryOps) StoryLibrary(_ context.Context, id int64, q string) (json.RawMessage, error) {
	f.id, f.query = id, q
	return f.result()
}
func (f *libraryOps) ReviewStory(_ context.Context, id int64, in backend.StoryReview) (json.RawMessage, error) {
	f.id, f.review = id, in
	return f.result()
}
func TestStoryLibraryAdmin(t *testing.T) {
	mux := http.NewServeMux()
	svc := adminTestService()
	token, _ := svc.Mint("admin", auth.LevelAdmin)
	reader, _ := svc.Mint("reader", auth.LevelAPIRead)
	ops := &libraryOps{fakeBackendOps: &fakeBackendOps{raw: json.RawMessage(`{"ok":true}`)}}
	RegisterBackend(mux, svc, ops)
	const review = `{"run_id":4,"action":"detach","revision":8,"article_id":72}`
	for _, tc := range []struct {
		path, body, token, origin string
		want                      int
	}{
		{"?group=proposals", "", "", "", 401},
		{"?group=proposals", "", reader, "", 403},
		{"?group=proposals", "", token, "", 200},
		{"?group=proposals&q=x", "", token, "", 422},
		{"/9?group=proposals", "", token, "", 422},
		{"", "", "", "", 401}, {"/9", "", "", "", 401}, {"/9/review", review, "", "", 401},
		{"", "", reader, "", 403}, {"/9/review", review, reader, "", 403},
		{"/9/review", review, token, "https://other.example", 403},
		{"/9/review?as_of=2026-01-01", review, token, "", 422},
		{"/9/review", review + review, token, "", 422},
		{"/9/review", strings.Replace(review, "detach", "merge", 1), token, "", 422},
		{"/9/review", strings.Replace(review, "72", "0", 1), token, "", 422},
		{"/9/review", strings.Replace(review, "8", "-1", 1), token, "", 422},
		{"/9/review", strings.Replace(review, "72", "72, \"extra\":1", 1), token, "", 422},
		{"/9?offset=0", "", token, "", 422}, {"/0", "", token, "", 422}, {"/-1", "", token, "", 422},
		{"?as_of=2026-01-01&from=2026-01-02", "", token, "", 422},
		{"/9/review", strings.Replace(review, "4", "0", 1), token, "", 422},
		{"?as_of=2026-02-29", "", token, "", 422}, {"?from=2026-03-01&to=2026-01-01", "", token, "", 422},
		{"?as_of=2026-03-01&as_of=2026-01-01", "", token, "", 422}, {"?id=9", "", token, "", 422},
		{"?q=a%26b&group=revived&offset=25&from=2026-01-01&to=2026-02-01", "", token, "", 200},
		{"/9?as_of=2026-03-01", "", token, "", 200},
		{"/9/review", review, token, "https://news.example", 200},
	} {
		method := "GET"
		if tc.body != "" {
			method = "POST"
		}
		r := httptest.NewRequest(method, "https://news.example/api/v1/topics/library"+tc.path, strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", tc.origin)
		if tc.token != "" {
			r.AddCookie(&http.Cookie{Name: auth.AdminCookie, Value: tc.token})
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s %s got %d, want %d", method, tc.path, w.Code, tc.want)
		}
		if w.Code != 200 {
			continue
		}
		if !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Error("cacheable library")
		}
		if method == "POST" {
			if ops.id != 9 || ops.review != (backend.StoryReview{RunID: 4, ArticleID: 72, Revision: 8, Action: "detach"}) {
				t.Error("wrong review")
			}
		} else if strings.HasPrefix(tc.path, "/9") {
			if ops.id != 9 || ops.query != "as_of=2026-03-01" {
				t.Error("wrong snapshot")
			}
		} else if tc.path == "?group=proposals" {
			if ops.id != 0 || ops.query != "group=proposals" {
				t.Fatal("wrong proposals")
			}
		} else if ops.id != 0 || ops.query != "from=2026-01-01&group=revived&offset=25&q=a%26b&to=2026-02-01" {
			t.Error("wrong search")
		}
	}
	if ops.calls != 4 {
		t.Fatalf("unexpected calls %d", ops.calls)
	}
}

func TestPublicPushStoryRoutesValidateAndForward(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	const capability = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	ops := &fakePushOps{fakeBackendOps: &fakeBackendOps{raw: json.RawMessage(`{"key":7}`)}, status: http.StatusOK}
	mux := http.NewServeMux()
	RegisterBackend(mux, auth.New(auth.Config{Username: "a", Password: "b", JWTSecret: "signing-key"}), ops)
	wrapped, err := (transport.Policy{Development: true}).Wrap(mux)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body, scheme string) *httptest.ResponseRecorder {
		ops.method, ops.operation = "", ""
		req := httptest.NewRequest(method, scheme+"://news.test/api/public/push/installations/"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("Authorization", "Bearer "+capability)
		w := httptest.NewRecorder()
		wrapped.ServeHTTP(w, req)
		return w
	}
	ok := []struct{ method, path, op string }{
		{http.MethodPut, id + "/stories/7", "/push/installations/" + id + "/stories/7"},
		{http.MethodDelete, id + "/stories/9223372036854775807", "/push/installations/" + id + "/stories/9223372036854775807"},
		{http.MethodGet, id + "/stories", "/push/installations/" + id + "/stories"},
	}
	for _, tc := range ok {
		ops.status = http.StatusOK
		w := call(tc.method, tc.path, "", "https")
		if w.Code != 200 || ops.method != tc.method || ops.operation != tc.op || ops.capability != capability || ops.clientIP != "127.0.0.1" || len(ops.body) != 0 {
			t.Fatalf("%s %s: status=%d method=%q op=%q body=%q", tc.method, tc.path, w.Code, ops.method, ops.operation, ops.body)
		}
	}
	ops.status = http.StatusNoContent
	if w := call(http.MethodDelete, id+"/stories/7", "", "https"); w.Code != 204 {
		t.Fatalf("delete status=%d", w.Code)
	}
	bad := []struct{ method, path, body string }{
		{http.MethodPut, id + "/stories/0", ""},
		{http.MethodPut, id + "/stories/007", ""},
		{http.MethodPut, id + "/stories/-5", ""},
		{http.MethodPut, id + "/stories/%2B5", ""},
		{http.MethodPut, id + "/stories/9223372036854775808", ""},
		{http.MethodPut, id + "/stories/12345678901234567890", ""},
		{http.MethodPut, id + "/stories/abc", ""},
		{http.MethodPut, "NOT-AN-ID/stories/7", ""},
		{http.MethodPut, "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA/stories/7", ""},
		{http.MethodPut, id + "/stories/7", `{}`},
		{http.MethodGet, id + "/stories", `{}`},
	}
	for _, tc := range bad {
		if w := call(tc.method, tc.path, tc.body, "https"); w.Code != 400 || ops.method != "" {
			t.Fatalf("%s %s %q: status=%d forwarded=%q", tc.method, tc.path, tc.body, w.Code, ops.method)
		}
	}
	if w := call(http.MethodPost, id+"/stories/7", "", "https"); w.Code == 200 || ops.method != "" {
		t.Fatalf("POST story route accepted: %d", w.Code)
	}
	// Missing capability is rejected before any backend call.
	req := httptest.NewRequest(http.MethodGet, "https://news.test/api/public/push/installations/"+id+"/stories", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	w := httptest.NewRecorder()
	wrapped.ServeHTTP(w, req)
	if w.Code != 401 || ops.method != "" {
		t.Fatalf("no capability: status=%d forwarded=%q", w.Code, ops.method)
	}
}

func TestPublicPushDigestFieldAcceptedAndNullRejected(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	ops := &fakePushOps{fakeBackendOps: &fakeBackendOps{raw: json.RawMessage(`{}`)}, status: http.StatusOK}
	mux := http.NewServeMux()
	RegisterBackend(mux, auth.New(auth.Config{Username: "a", Password: "b", JWTSecret: "signing-key"}), ops)
	wrapped, _ := (transport.Policy{Development: true}).Wrap(mux)
	call := func(method, path, body string) int {
		ops.method = ""
		req := httptest.NewRequest(method, "https://news.test/api/public/push/installations"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("Authorization", "Bearer AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
		w := httptest.NewRecorder()
		wrapped.ServeHTTP(w, req)
		return w.Code
	}
	put := `"expected_version":1,"device_token":"aabb","locale":"ru","environment":"sandbox"`
	post := `"installation_id":"` + id + `","device_token":"aabb","locale":"ru","environment":"sandbox"`
	if c := call(http.MethodPut, "/"+id, `{`+put+`,"digest":false}`); c != 200 || ops.method != http.MethodPut {
		t.Fatalf("PUT digest=false: %d", c)
	}
	if c := call(http.MethodPost, "", `{`+post+`,"digest":false}`); c != 200 || ops.method != http.MethodPost {
		t.Fatalf("POST digest=false: %d", c)
	}
	for _, body := range []string{`{` + put + `,"digest":null}`, `{` + put + `,"digest":"no"}`, `{` + put + `,"digest":true,"digest":false}`} {
		if c := call(http.MethodPut, "/"+id, body); c != 400 || ops.method != "" {
			t.Fatalf("%s: %d", body, c)
		}
	}
}
