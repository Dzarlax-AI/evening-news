package storypilot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type pilotTransport func(*http.Request) (*http.Response, error)

func (f pilotTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type pilotBill struct {
	requests, reserves, settlements int
	kind                            string
	hold, cost, in, out             int64
	unknown                         bool
}

func mockProvider(t *testing.T, handler http.HandlerFunc) (*Provider, *pilotBill) {
	t.Helper()
	b := new(pilotBill)
	p := &Provider{
		Key: func(context.Context) (string, error) { return "synthetic", nil },
		Reserve: func(_ context.Context, kind string, maxNano int64) (int64, error) {
			b.kind = kind
			b.hold = maxNano
			b.reserves++
			return 71, nil
		},
		Finish: func(ctx context.Context, id, usedNano, in, out int64, unknown bool) error {
			if ctx.Err() != nil || id != 71 || usedNano < 0 || usedNano > b.hold {
				t.Fatal("invalid settlement")
			}
			b.settlements++
			b.cost, b.in, b.out, b.unknown = usedNano, in, out, unknown
			return nil
		},
		transport: pilotTransport(func(r *http.Request) (*http.Response, error) {
			b.requests++
			defer r.Body.Close()
			if b.reserves != 1 || b.requests != 1 || r.URL.String() != "https://api.openai.com/v1/"+b.kind || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer synthetic" {
				t.Fatal("request outside reserved endpoint")
			}
			if _, ok := r.Context().Deadline(); !ok {
				t.Fatal("missing time limit")
			}
			w := httptest.NewRecorder()
			handler(w, r)
			return w.Result(), nil
		}),
	}
	return p, b
}

const pilotResponse = `{"service_tier":"default","model":"gpt-6-luna-2026-12-01","status":"completed","usage":{"input_tokens":120,"output_tokens":12,"total_tokens":132,"input_tokens_details":{"cached_tokens":10,"cache_write_tokens":15}},"output":[{"type":"reasoning"},{"type":"message","content":[{"type":"output_text","text":"{\"id\":7}"}]}]}`

func mockAsk(p *Provider, out any) error {
	schema := map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "integer"}}, "additionalProperties": false, "required": []string{"id"}}
	return p.Ask(context.Background(), "edit", []int{7}, schema, out, 100)
}

func TestUnauthorized(t *testing.T) {
	p, b := mockProvider(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })
	if mockAsk(p, new(map[string]int)) != errConfig || b.settlements != 1 || b.unknown || b.cost != 0 {
		t.Fatal("misclassified authentication rejection")
	}
}
func TestPilotProviderUsage(t *testing.T) {
	p, b := mockProvider(t, func(w http.ResponseWriter, r *http.Request) {
		var v struct {
			Model, Input string
			Tier         string `json:"service_tier"`
			Store        *bool
			Text         struct {
				Format struct {
					Type   string
					Strict bool
				}
			}
		}
		if json.NewDecoder(r.Body).Decode(&v) != nil || v.Tier != "default" || v.Model != textModel || v.Store == nil || *v.Store || v.Input != "[7]" || v.Text.Format.Type != "json_schema" || !v.Text.Format.Strict {
			t.Fatal("invalid response request")
		}
		io.WriteString(w, pilotResponse)
	})
	var out struct{ ID int }
	if mockAsk(p, &out) != nil || out.ID != 7 || b.settlements != 1 || b.cost != 95*100+10*10+15*125+12*500 || b.in != 120 || b.out != 12 || b.unknown || b.kind != "responses" {
		t.Fatal("unexpected result or price")
	}
}

func TestPilotProviderFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		code       int
		unknown    bool
	}{
		{"redirect", "", 307, true},
		{"rate limited", "not-public", 429, true},
		{"malformed", "{", 200, true},
		{"overlong", pilotResponse + strings.Repeat(" ", maxWireBytes), 200, true},
		{"unexpected tier", strings.ReplaceAll(pilotResponse, "default", "priority"), 200, true},
		{"unpriced model", strings.ReplaceAll(pilotResponse, "gpt-6-luna", "other"), 200, true},
		{"inconsistent usage", strings.ReplaceAll(pilotResponse, "132", "1000"), 200, true},
		{"cache count", strings.ReplaceAll(pilotResponse, "15", "118"), 200, true},
		{"cache duration", strings.ReplaceAll(pilotResponse, `"cached_tokens":10`, `"cached_tokens":10,"cache_write_tokens_details":{"ttl_12h_tokens":1}`), 200, true},
		{"missing required", strings.ReplaceAll(pilotResponse, `{\"id\":7}`, `{}`), 200, false},
		{"null field", strings.ReplaceAll(pilotResponse, `{\"id\":7}`, `{\"id\":null}`), 200, false},
		{"refusal", strings.ReplaceAll(pilotResponse, "output_text", "refusal"), 200, false},
		{"incomplete", strings.ReplaceAll(pilotResponse, "completed", "incomplete"), 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, b := mockProvider(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.code == 307 {
					w.Header().Set("Location", "https://example.invalid/not-public")
				}
				w.WriteHeader(tc.code)
				io.WriteString(w, tc.body)
			})
			err := mockAsk(p, new(struct{ ID int }))
			if !errors.Is(err, errWire) || b.requests != 1 || b.settlements != 1 || b.unknown != tc.unknown || tc.unknown != (b.cost == b.hold) {
				t.Fatal("expected safe failure and correct settlement")
			}
		})
	}
}

func TestPilotProviderGuardFailures(t *testing.T) {
	p, b := mockProvider(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, pilotResponse) })
	out := new(struct{ ID int })
	denied := errors.New("budget")
	p.Finish = func(context.Context, int64, int64, int64, int64, bool) error { return denied }
	if !errors.Is(mockAsk(p, out), denied) || out.ID != 0 {
		t.Fatal("used unsettled result")
	}
	p.Reserve = func(context.Context, string, int64) (int64, error) { return 0, denied }
	if !errors.Is(mockAsk(p, out), denied) || b.requests != 1 {
		t.Fatal("reservation bypassed")
	}
	p.Key = func(context.Context) (string, error) { return "", errors.New("not-public") }
	if !errors.Is(mockAsk(p, out), errConfig) || b.requests != 1 {
		t.Fatal("key failure did not stop request")
	}
	if _, err := p.Embed(t.Context(), make([]string, 33)); !errors.Is(err, errInput) {
		t.Fatal("oversize batch accepted")
	}
}

func TestPilotProviderEmbedding(t *testing.T) {
	for _, mode := range []string{"valid", "duplicate", "short", "zero"} {
		t.Run(mode, func(t *testing.T) {
			p, b := mockProvider(t, func(w http.ResponseWriter, r *http.Request) {
				var payload struct {
					Model      string
					Dimensions int
					Input      []string
				}
				if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.Model != vectorModel || payload.Dimensions != 1536 || len(payload.Input) != 2 {
					t.Fatal("embedding request invalid")
				}
				x, y := make([]float32, 1536), make([]float32, 1536)
				x[0], y[1] = 1, 1
				second := 1
				switch mode {
				case "duplicate":
					second = 0
				case "short":
					x = x[:5]
				case "zero":
					x[0] = 0
				}
				json.NewEncoder(w).Encode(map[string]any{"model": vectorModel, "usage": map[string]int{"prompt_tokens": 17, "total_tokens": 17}, "data": []any{map[string]any{"index": second, "embedding": y}, map[string]any{"index": 0, "embedding": x}}})
			})
			vec, err := p.Embed(t.Context(), []string{"one", "two"})
			if b.cost != 340 || b.kind != "embeddings" || b.unknown || b.settlements != 1 {
				t.Fatal("embedding price incorrect")
			}
			if mode != "valid" {
				if err == nil || vec != nil {
					t.Fatal("invalid embeddings accepted")
				}
			} else if err != nil || len(vec) != 2 || vec[0][0] != 1 || vec[1][1] != 1 {
				t.Fatal("embedding index mapping failed")
			}
		})
	}
}

func TestPilotProviderTimeoutReservesInFull(t *testing.T) {
	p, b := mockProvider(t, nil)
	p.transport = pilotTransport(func(req *http.Request) (*http.Response, error) {
		b.requests++
		if req.GetBody != nil {
			t.Fatal("replayable POST")
		}
		return nil, context.DeadlineExceeded
	})
	err := mockAsk(p, new(struct{ ID int }))
	if !errors.Is(err, errWire) || b.requests != 1 || b.settlements != 1 || !b.unknown || b.cost != b.hold || b.in != 0 || b.out != 0 {
		t.Fatal("ambiguous timeout was not charged exactly once")
	}
}

func TestLibraryUncertainCodes(t *testing.T) {
	for status, want := range map[int]string{502: "gateway", 503: "gateway", 504: "gateway", 403: "blocked", 429: "blocked", 200: "usage"} {
		p, b := mockProvider(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status); _, _ = io.WriteString(w, "{}") })
		var got string
		p.Uncertain = func(_ context.Context, _ int64, code string) error { got = code; return errWire }
		if !errors.Is(mockAsk(p, &struct{}{}), errWire) || got != want || b.requests != 1 || b.settlements != 0 {
			t.Fatal(status, got)
		}
	}
	if transportFailure(io.ErrUnexpectedEOF) != "lost_response" || transportFailure(context.DeadlineExceeded) != "timeout" || transportFailure(context.Canceled) != "blocked" {
		t.Fatal("transport classification")
	}
}
