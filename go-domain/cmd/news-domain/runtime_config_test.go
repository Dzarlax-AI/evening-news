package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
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

func TestOperatorCommandsExposeOnlyUpgradeGuidance(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime.json")
	t.Setenv("NEWS_RUNTIME_FILE", path)
	for key, want := range map[string]error{
		"NEWS_AI_TOKEN":          runtimeconfig.ErrRetiredAI,
		"NEWS_AI_DB_MAX_CONNS":   runtimeconfig.ErrRetiredPool,
		"NEWS_TOPIC_SHADOW_MODE": runtimeconfig.ErrRetiredTopic,
		"CATEGORIZATION_MODEL":   runtimeconfig.ErrRetiredExecutor,
	} {
		data, err := json.Marshal(runtimeconfig.Manifest{Version: runtimeconfig.Version, Service: "domain", InstallationID: "fixture", Values: map[string]string{key: "private-value"}})
		if err != nil || os.WriteFile(path, data, 0600) != nil {
			t.Fatal("could not prepare command fixture")
		}
		if topicShadowReport(nil, io.Discard) != want || operatorError(initializeSemanticCollection(), "failed") != want || operatorError(checkHealth(nil), "failed") != want {
			t.Errorf("missing safe migration guidance for %s", key)
		}
		if operatorError(fmt.Errorf("private-value: %w", want), "failed") != want {
			t.Error("unsafe error wrapper exposed")
		}
	}
	if operatorError(fmt.Errorf("private-value"), "failed").Error() != "failed" {
		t.Fatal("unexpected diagnostic exposed")
	}
}
