package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-tools/runtimeconfig"
	"golang.org/x/sys/unix"
)

func TestReadSemanticSecretRejectsFIFOWithoutWaiting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "qdrant-key")
	if err := os.WriteFile(path, []byte("fixture-key\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if key, err := readSemanticSecret(path); err != nil || key != "fixture-key" {
		t.Fatalf("regular key file did not load: %v", err)
	}
	fifo := path + ".fifo"
	if err := unix.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := readSemanticSecret(fifo)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("FIFO accepted as a credential file")
		}
	case <-time.After(time.Second):
		t.Fatal("reading a FIFO blocked startup")
	}
}

func TestManagedSourceFailsClosedAndDoesNotInheritEnv(t *testing.T) {
	t.Setenv("DATABASE_URL", "legacy-secret")
	path := filepath.Join(t.TempDir(), "state.json")
	t.Setenv("NEWS_RUNTIME_FILE", path)
	if _, err := loadSource(); err == nil {
		t.Fatal("missing file accepted")
	}
	values := map[string]string{"DATABASE_URL": "managed-db", "JOB_EXECUTOR_TOKEN": "1234567890123456", "ARTICLE_AI_TOKEN": "1234567890123456", "EXTRACTION_SERVICE_URL": "http://extractor", "EXTRACTION_SERVICE_TOKEN": "1234567890123456", "WEB_BACKEND_TOKEN": "1234567890123456", "NEWS_CREDENTIAL_KEY": base64.RawStdEncoding.EncodeToString(make([]byte, 32)), "NEWS_CREDENTIAL_KEY_ID": "fixture"}
	data, err := json.Marshal(runtimeconfig.Manifest{Version: 1, Service: "domain", InstallationID: "fixture", Values: values})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	source, err := loadSource()
	if err != nil {
		t.Fatal(err)
	}
	if !source.managed || source.get("DATABASE_URL") != "managed-db" || source.get("GEMINI_API_KEY") != "" {
		t.Fatal("unexpected managed lookup")
	}
	values["GEMINI_API_KEY"] = "disallowed"
	data, _ = json.Marshal(runtimeconfig.Manifest{Version: 1, Service: "domain", InstallationID: "fixture", Values: values})
	os.WriteFile(path, data, 0600)
	if _, err = loadSource(); err == nil {
		t.Fatal("provider key accepted in role file")
	}
}
