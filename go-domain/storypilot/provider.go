package storypilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
)

const (
	textModel        = "gpt-6-luna"
	vectorModel      = "text-embedding-3-small"
	vectorDimensions = 1536
	maxWireBytes     = 2 << 20
)

var (
	errInput  = errors.New("invalid pilot request")
	errWire   = errors.New("pilot provider result unavailable")
	errConfig = errors.New("pilot provider configuration unavailable")
)

// Provider resolves credentials and reserves a durable budget before each call.
// Costs use billionths of a US dollar. No retries or cross-provider fallback.
type Provider struct {
	Key     func(context.Context) (string, error)
	Reserve func(ctx context.Context, kind string, maxNano int64) (int64, error)
	Finish  func(ctx context.Context, id int64, usedNano int64, inputTokens, outputTokens int64, unknown bool) error
	// Uncertain optionally persists the reason for an unpriced attempt.
	Uncertain func(context.Context, int64, string) error
	transport http.RoundTripper
}

type providerUsage struct {
	Prompt  int64 `json:"prompt_tokens"`
	Input   int64 `json:"input_tokens"`
	Output  int64 `json:"output_tokens"`
	Total   int64 `json:"total_tokens"`
	Details *struct {
		Read         int64 `json:"cached_tokens"`
		Write        int64 `json:"cache_write_tokens"`
		WriteDetails struct {
			Long int64 `json:"ttl_12h_tokens"`
		} `json:"cache_write_tokens_details"`
	} `json:"input_tokens_details"`
}

type providerResult struct {
	failure  string
	rejected bool
	Tier     string          `json:"service_tier"`
	Model    string          `json:"model"`
	Status   string          `json:"status"`
	Usage    providerUsage   `json:"usage"`
	Data     json.RawMessage `json:"data"`
	Output   json.RawMessage `json:"output"`
}

func (r providerResult) cost(model string, maxInput, maxOutput int64) (nano, input, output int64, ok bool) {
	if model == textModel && r.Tier != "default" {
		return
	}
	if r.Model != model {
		version, matches := strings.CutPrefix(r.Model, model+"-")
		if _, err := time.Parse("2006-01-02", version); !matches || err != nil {
			return
		}
	}
	u := r.Usage
	if model == vectorModel {
		if u.Prompt <= 0 || u.Prompt > maxInput || u.Prompt != u.Total {
			return
		}
		return 20 * u.Prompt, u.Prompt, 0, true
	}
	if model != textModel || u.Input <= 0 || u.Input > maxInput || u.Output < 0 || u.Output > maxOutput || u.Total != u.Input+u.Output || u.Details == nil {
		return
	}
	d := u.Details
	if d.Read < 0 || d.Read > u.Input || d.Write < 0 || d.Write > u.Input-d.Read || d.WriteDetails.Long != 0 {
		return
	}
	return (u.Input-d.Read-d.Write)*100 + d.Read*10 + d.Write*125 + u.Output*500, u.Input, u.Output, true
}

func (p *Provider) send(ctx context.Context, model string, payload any, maxTokens int) (providerResult, error) {
	var empty providerResult
	if p == nil || p.Key == nil || p.Reserve == nil || p.Finish == nil {
		return empty, errConfig
	}
	body, err := json.Marshal(payload)
	if err != nil || len(body) > 128<<10 {
		return empty, errInput
	}
	// Even byte-level tokenization, framing and all cache writes fit the hold.
	inputBound := int64(len(body) + 512)
	kind, rate := "responses", int64(125)
	if model == vectorModel {
		kind, rate = "embeddings", 20
	}
	hold := inputBound*rate + int64(maxTokens)*500
	callCtx, cancel := context.WithTimeout(ctx, 100*time.Second)
	defer cancel()
	key, err := p.Key(callCtx)
	if err != nil || strings.TrimSpace(key) == "" || strings.ContainsAny(key, "\r\n") {
		return empty, errConfig
	}
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, "https://api.openai.com/v1/"+kind, bytes.NewReader(body))
	if err != nil {
		return empty, errInput
	}
	req.GetBody = nil // Do not offer the transport a replayable request body.
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Transport: p.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	id, err := p.Reserve(callCtx, kind, hold)
	if err != nil {
		return empty, err
	}
	result := callOnce(&client, req)
	nano, in, out, known := result.cost(model, inputBound, int64(maxTokens))
	if !known {
		nano = hold
	}
	// Persist uncertainty even if the HTTP request reached its deadline.
	settle, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	if result.rejected {
		if err = p.Finish(settle, id, 0, 0, 0, false); err != nil {
			return empty, err
		}
		return empty, errConfig
	}
	if !known && p.Uncertain != nil {
		code := result.failure
		if code == "" {
			code = "usage"
		}
		if err = p.Uncertain(settle, id, code); err != nil {
			return empty, err
		}
		return empty, errWire
	}
	if err = p.Finish(settle, id, nano, in, out, !known); err != nil {
		return empty, err
	}
	if !known {
		return empty, errWire
	}
	return result, nil
}

func transportFailure(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "lost_response"
	default:
		return "blocked"
	}
}

func callOnce(client *http.Client, req *http.Request) providerResult {
	resp, err := client.Do(req)
	if err != nil {
		return providerResult{failure: transportFailure(err)}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return providerResult{rejected: true}
	}
	switch resp.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return providerResult{failure: "gateway"}
	}
	if resp.StatusCode != http.StatusOK {
		return providerResult{failure: "blocked"}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxWireBytes+1))
	var result providerResult
	if err != nil {
		return providerResult{failure: transportFailure(err)}
	}
	if len(b) > maxWireBytes || json.Unmarshal(b, &result) != nil {
		return providerResult{failure: "blocked"}
	}
	return result
}

func (p *Provider) Ask(ctx context.Context, instruction string, input any, schema map[string]any, output any, maxTokens int) error {
	data, err := json.Marshal(input)
	if err != nil || output == nil || strings.TrimSpace(instruction) == "" || schema["type"] != "object" || schema["additionalProperties"] != false || maxTokens < 16 || maxTokens > 8000 {
		return errInput
	}
	format := map[string]any{"type": "json_schema", "name": "story", "strict": true, "schema": schema}
	result, err := p.send(ctx, textModel, map[string]any{
		"model": textModel, "service_tier": "default", "store": false, "instructions": instruction, "input": string(data),
		"max_output_tokens": maxTokens, "text": map[string]any{"format": format},
	}, maxTokens)
	if err != nil {
		return err
	}
	var messages []struct {
		Type    string                        `json:"type"`
		Content []struct{ Type, Text string } `json:"content"`
	}
	if result.Status != "completed" || json.Unmarshal(result.Output, &messages) != nil {
		return errWire
	}
	var answer string
	for _, m := range messages {
		if m.Type == "reasoning" {
			continue
		}
		if m.Type != "message" || len(m.Content) != 1 || m.Content[0].Type != "output_text" || answer != "" {
			return errWire
		}
		answer = m.Content[0].Text
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(answer), &fields) != nil || fields == nil {
		return errWire
	}
	// Structured outputs require every declared field. Enforce the top-level
	// contract locally too, before any decision can affect the timeline.
	required, err := json.Marshal(schema["required"])
	var keys []string
	if err != nil || json.Unmarshal(required, &keys) != nil || len(keys) == 0 || len(keys) != len(fields) {
		return errWire
	}
	for _, k := range keys {
		if len(fields[k]) == 0 || string(fields[k]) == "null" {
			return errWire
		}
	}
	decoder := json.NewDecoder(strings.NewReader(answer))
	decoder.DisallowUnknownFields()
	if decoder.Decode(output) != nil {
		return errWire
	}
	return nil
}

func (p *Provider) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 || len(texts) > 32 {
		return nil, errInput
	}
	for _, text := range texts {
		if strings.TrimSpace(text) == "" || len(text) > 8191 {
			return nil, errInput
		}
	}
	result, err := p.send(ctx, vectorModel, map[string]any{"model": vectorModel, "input": texts, "dimensions": vectorDimensions, "encoding_format": "float"}, 0)
	if err != nil {
		return nil, err
	}
	var data []struct {
		Index     *int      `json:"index"`
		Embedding []float32 `json:"embedding"`
	}
	if json.Unmarshal(result.Data, &data) != nil || len(data) != len(texts) {
		return nil, errWire
	}
	vec := make([][]float32, len(texts))
	for _, d := range data {
		if d.Index == nil || *d.Index < 0 || *d.Index >= len(vec) || vec[*d.Index] != nil || len(d.Embedding) != vectorDimensions {
			return nil, errWire
		}
		norm := 0.0
		for _, v := range d.Embedding {
			norm += float64(v) * float64(v)
		}
		if math.IsNaN(norm) || math.Abs(norm-1) > 0.01 {
			return nil, errWire
		}
		vec[*d.Index] = d.Embedding
	}
	return vec, nil
}
