package airuntime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"
)

func TestDigestIdentityAndDeadline(t *testing.T) {
	deadline := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond).Format(time.RFC3339Nano)
	input := digestInput{Operation: "summary_status", OperationID: "00000000-0000-0000-0000-000000000003", DomainInstanceID: "00000000-0000-0000-0000-000000000004", Envelope: digestEnvelope{Version: 1, JobID: "00000000-0000-0000-0000-000000000001", Attempt: 1, OwnerID: "00000000-0000-0000-0000-000000000002", Generation: 1, BackendPID: 1, ExecutorID: "00000000-0000-0000-0000-000000000005", Deadline: deadline}, Fingerprint: "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", Input: json.RawMessage(`{}`), Kind: "news_digest", Payload: json.RawMessage(`{}`), ExecutorBackendPID: 2}
	if _, ok := validDigest(input); !ok {
		t.Fatal("valid identity rejected")
	}
	original := input
	for _, invalidate := range []func(*digestInput){
		func(v *digestInput) { v.DomainInstanceID = "bad" },
		func(v *digestInput) { v.Fingerprint = "different" },
		func(v *digestInput) {
			v.Envelope.Deadline = time.Now().Add(25 * time.Hour).UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
		},
	} {
		v := original
		invalidate(&v)
		if _, ok := validDigest(v); ok {
			t.Fatal("invalid identity or deadline accepted")
		}
	}
}

func TestDigestPublishAcceptsOnlyOptionalBoundedSerbianMarker(t *testing.T) {
	deadline := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond).Format(time.RFC3339Nano)
	v := digestInput{Operation: "digest_publish", OperationID: "00000000-0000-0000-0000-000000000003", DomainInstanceID: "00000000-0000-0000-0000-000000000004", Envelope: digestEnvelope{Version: 1, JobID: "00000000-0000-0000-0000-000000000001", Attempt: 1, OwnerID: "00000000-0000-0000-0000-000000000002", Generation: 1, BackendPID: 1, ExecutorID: "00000000-0000-0000-0000-000000000005", Deadline: deadline}, Kind: "telegram_digest", Payload: json.RawMessage(`{}`), ExecutorBackendPID: 2}
	for _, tc := range []struct {
		input string
		valid bool
	}{
		{`{"prepared_token":"10000000-0000-4000-8000-000000000001"}`, true},
		{`{"prepared_token":"10000000-0000-4000-8000-000000000001","serbian_incomplete_code":""}`, true},
		{`{"prepared_token":"10000000-0000-4000-8000-000000000001","serbian_incomplete_code":"serbian_category_translation_missing"}`, true},
		{`{"prepared_token":"10000000-0000-4000-8000-000000000001","serbian_incomplete_code":"raw error"}`, false},
		{`{"prepared_token":"10000000-0000-4000-8000-000000000001","extra":"value"}`, false},
	} {
		v.Input = json.RawMessage(tc.input)
		var canonical map[string]any
		if err := json.Unmarshal(v.Input, &canonical); err != nil {
			t.Fatal(err)
		}
		compact, err := json.Marshal(canonical)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(compact)
		v.Fingerprint = hex.EncodeToString(sum[:])
		_, valid := validDigest(v)
		if valid != tc.valid {
			t.Errorf("input %s valid=%v want %v", tc.input, valid, tc.valid)
		}
	}
}

func TestSerbianDigestRetryOnlyAcceptsEditionIdentity(t *testing.T) {
	deadline := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond).Format(time.RFC3339Nano)
	v := digestInput{Operation: "serbian_digest_retry", OperationID: "00000000-0000-0000-0000-000000000003", DomainInstanceID: "00000000-0000-0000-0000-000000000004", Envelope: digestEnvelope{Version: 1, JobID: "00000000-0000-0000-0000-000000000001", Attempt: 1, OwnerID: "00000000-0000-0000-0000-000000000002", Generation: 1, BackendPID: 1, ExecutorID: "00000000-0000-0000-0000-000000000005", Deadline: deadline}, Fingerprint: "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", Input: json.RawMessage(`{}`), Kind: "serbian_digest_retry", Payload: json.RawMessage(`{"russian_edition_id":"10000000-0000-4000-8000-000000000001"}`), ExecutorBackendPID: 2}
	if _, ok := validDigest(v); !ok {
		t.Fatal("valid retry identity rejected")
	}
	for _, payload := range []string{`{}`, `{"russian_edition_id":"bad"}`, `{"russian_edition_id":"10000000-0000-4000-8000-000000000001","destination":"untrusted"}`} {
		v.Payload = json.RawMessage(payload)
		if _, ok := validDigest(v); ok {
			t.Fatal("invalid retry identity accepted")
		}
	}
}
